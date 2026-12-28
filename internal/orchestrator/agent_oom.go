package orchestrator

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
)

// A run's task scope ranks its agent below everything the agent starts, so a
// memcg OOM inside the scope takes a child first. An agent that keeps
// allocating after its children are gone is still the scope's only candidate,
// and a system-wide OOM can pick it too. The runtime then stops listing the
// agent and the sweep ended the run failed/agent_exited, which reads like a
// crash or a normal exit.
//
// On Linux, the kernel names every victim in two lines:
//
//	oom-kill:constraint=CONSTRAINT_MEMCG,…,oom_memcg=<cgroup>,task_memcg=<cgroup>,task=<comm>,pid=<pid>,uid=<uid>
//	Memory cgroup out of memory: Killed process <pid> (<comm>) total-vm:…, anon-rss:<n>kB, … oom_score_adj:<n>
//
// (a system-wide OOM says constraint=CONSTRAINT_NONE,…,global_oom,… and
// "Out of memory: Killed process …"). The scope's memory.events counts kills
// but names no process, and the scope is usually gone by the time the sweep
// notices. So the sweep records the pid of every live local run's agent
// (trackAgents), and when a local agent leaves its pane this machine's kernel
// log is read back (agentOOMKilled): a kill of that pid ends the run
// failed/agent_oom_killed with the victim, its rank and memory, what ran out
// and how many other processes of the scope went before it, plus an
// agent.oom_killed timeline event. A kill of any other process (a build, a
// helper, a test's allocator) changes nothing: a live agent is never looked
// at here, and an agent that exits otherwise still ends agent_exited.
//
// Runs on remote runners are skipped so this machine's /proc and kernel log
// are never matched against a runner's pids. On systems without /proc or a
// readable systemd journal, exits stay agent_exited.
//
// The check only reads (the runtime's process information, /proc and
// journalctl). It never signals, limits or restarts a run.

var (
	// agentOOMFallbackWindow is how recent a kill must be to stand in for
	// the agent when its pid was never recorded (the agent died before the
	// first sweep pass saw it, or the runtime could not say): only a kill
	// this close to the agent leaving its pane, in the run's own scope, of a
	// process with the agent's name at the agent's own rank, counts.
	agentOOMFallbackWindow = 2 * time.Minute
	// kernelLogTimeout bounds one journalctl read.
	kernelLogTimeout = 5 * time.Second
	// journalctlPath is the journal reader; a test points it at a stub.
	journalctlPath = "journalctl"
)

// kernelOOMPattern selects the OOM killer's two lines per kill.
const kernelOOMPattern = "oom-kill:|Killed process"

// agentProc is the sweep's record of one local run's agent process.
type agentProc struct {
	runID string
	pid   int
	// start is field 22 of /proc/<pid>/stat; it tells a reused pid from the
	// agent.
	start string
}

// trackAgents records the agent pid of every live local run in runs. A pid
// seen before and still running is kept without asking the runtime again;
// otherwise the runtime's process information names it (agentproc.FindAgent).
// When the agent is not found, because it just left or the runtime cannot
// say, the earlier record stays: that is the pid an OOM kill would name.
// Records of runs that ended are dropped.
func (o *Orchestrator) trackAgents(ctx context.Context, runs []sweepRun) {
	if _, err := os.Stat(agentProcRoot); err != nil {
		// No /proc: there is no pid to check against either.
		return
	}
	probe, ok := o.paneProbe()
	if !ok {
		return
	}
	if o.agentProcs == nil {
		o.agentProcs = make(map[string]*agentProc)
	}
	for _, r := range runs {
		if r.runnerID != "" {
			continue
		}
		a := o.agentProcs[r.taskID]
		if a == nil || a.runID != r.runID {
			a = &agentProc{runID: r.runID}
			o.agentProcs[r.taskID] = a
		}
		if a.pid > 0 && a.start != "" && agentproc.Start(agentProcRoot, a.pid) == a.start {
			continue
		}
		binary := filepath.Base(o.agentBinary(r.agentKind))
		info, err := probe.processInfo(ctx, r.paneID)
		if err != nil {
			continue
		}
		if pid := agentproc.FindAgent(agentProcRoot, info, binary, agentServerCommand(r.agentKind)); pid > 0 {
			a.pid, a.start = pid, agentproc.Start(agentProcRoot, pid)
		}
	}
	for id, a := range o.agentProcs {
		if !o.runStillActive(id, a.runID) {
			delete(o.agentProcs, id)
		}
	}
}

// oomKill is one kill by the kernel's OOM killer, from its two log lines.
type oomKill struct {
	at   time.Time
	pid  int
	comm string
	// adj is the victim's oom_score_adj; hasAdj is false when the line had
	// none (an older kernel).
	adj    int
	hasAdj bool
	anonKB int64
	// constraint is the summary's constraint (CONSTRAINT_MEMCG,
	// CONSTRAINT_NONE, …); global marks a system-wide OOM; memcg a kill at a
	// cgroup's limit, from either line.
	constraint string
	global     bool
	memcg      bool
	// oomMemcg is the cgroup whose limit was hit, taskMemcg the victim's
	// own cgroup (both "/user.slice/…").
	oomMemcg  string
	taskMemcg string
}

// inScope reports whether the victim was in the scope unit.
func (k oomKill) inScope(unit string) bool {
	return k.taskMemcg != "" && strings.HasSuffix(k.taskMemcg, "/"+unit)
}

// inTaskScope reports whether the victim was in some run's task scope.
func (k oomKill) inTaskScope() bool {
	return strings.HasPrefix(path.Base(k.taskMemcg), taskScopePrefix)
}

var (
	killedProcessRE = regexp.MustCompile(`Killed process (\d+) \((.*)\)`)
	anonRSSRE       = regexp.MustCompile(`anon-rss:(\d+)kB`)
	oomScoreAdjRE   = regexp.MustCompile(`oom_score_adj:(-?\d+)`)
)

// parseOOMKills reads journalctl's JSON output (one entry per line, MESSAGE
// and __REALTIME_TIMESTAMP) and returns the kills it records, in log order.
// Lines it does not know are skipped: the parser never fails.
func parseOOMKills(out []byte) []oomKill {
	var (
		kills   []oomKill
		pending = map[int]oomKill{}
	)
	s := bufio.NewScanner(bytes.NewReader(out))
	s.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for s.Scan() {
		msg, at, ok := journalMessage(s.Bytes())
		if !ok {
			continue
		}
		if rest, ok := strings.CutPrefix(msg, "oom-kill:"); ok {
			if k, ok := parseOOMSummary(rest, at); ok {
				pending[k.pid] = k
			}
			continue
		}
		m := killedProcessRE.FindStringSubmatch(msg)
		if m == nil {
			continue
		}
		pid, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		k, ok := pending[pid]
		if ok {
			delete(pending, pid)
		} else {
			k = oomKill{at: at, pid: pid}
		}
		// The Killed process line is the kill itself; its time wins.
		if !at.IsZero() {
			k.at = at
		}
		comm := m[2]
		if i := strings.Index(comm, ") total-vm:"); i >= 0 {
			comm = comm[:i]
		}
		k.comm = comm
		if a := anonRSSRE.FindStringSubmatch(msg); a != nil {
			k.anonKB, _ = strconv.ParseInt(a[1], 10, 64)
		}
		if a := oomScoreAdjRE.FindStringSubmatch(msg); a != nil {
			if n, err := strconv.Atoi(a[1]); err == nil {
				k.adj, k.hasAdj = n, true
			}
		}
		switch {
		case strings.HasPrefix(msg, "Memory cgroup out of memory"):
			k.memcg = true
		case strings.HasPrefix(msg, "Out of memory") && k.constraint == "":
			k.global = true
		}
		kills = append(kills, k)
	}
	return kills
}

// journalMessage is one journalctl -o json line's MESSAGE and time. A
// MESSAGE that is not valid UTF-8 comes as an array of bytes.
func journalMessage(line []byte) (string, time.Time, bool) {
	var e struct {
		Message  json.RawMessage `json:"MESSAGE"`
		Realtime string          `json:"__REALTIME_TIMESTAMP"`
	}
	if err := json.Unmarshal(line, &e); err != nil || len(e.Message) == 0 {
		return "", time.Time{}, false
	}
	var msg string
	if err := json.Unmarshal(e.Message, &msg); err != nil {
		var nums []int
		if err := json.Unmarshal(e.Message, &nums); err != nil {
			return "", time.Time{}, false
		}
		raw := make([]byte, 0, len(nums))
		for _, n := range nums {
			raw = append(raw, byte(n))
		}
		msg = string(raw)
	}
	var at time.Time
	if us, err := strconv.ParseInt(e.Realtime, 10, 64); err == nil {
		at = time.UnixMicro(us)
	}
	return msg, at, true
}

// parseOOMSummary reads the oom-kill: line after its prefix:
// constraint=…,nodemask=…,cpuset=…,mems_allowed=…[,global_oom][,oom_memcg=…],task_memcg=…,task=<comm>,pid=<pid>,uid=<uid>.
// The comm may hold commas, so the fields after task_memcg are cut from the
// end.
func parseOOMSummary(rest string, at time.Time) (oomKill, bool) {
	k := oomKill{at: at}
	if v, ok := strings.CutPrefix(rest, "constraint="); ok {
		k.constraint, _, _ = strings.Cut(v, ",")
	}
	k.global = strings.Contains(","+rest+",", ",global_oom,")
	k.memcg = k.constraint == "CONSTRAINT_MEMCG"
	pidAt := strings.LastIndex(rest, ",pid=")
	uidAt := strings.LastIndex(rest, ",uid=")
	if pidAt < 0 || uidAt < pidAt {
		return oomKill{}, false
	}
	pid, err := strconv.Atoi(rest[pidAt+len(",pid=") : uidAt])
	if err != nil {
		return oomKill{}, false
	}
	k.pid = pid
	head := rest[:pidAt]
	if i := strings.Index(head, ",task_memcg="); i >= 0 {
		memcg := head[i+len(",task_memcg="):]
		if j := strings.Index(memcg, ",task="); j >= 0 {
			k.taskMemcg, k.comm = memcg[:j], memcg[j+len(",task="):]
		}
		if j := strings.Index(head[:i], ",oom_memcg="); j >= 0 {
			k.oomMemcg = head[j+len(",oom_memcg=") : i]
		}
	}
	return k, true
}

// agentOOMKill is an OOM kill of a run's agent, with the scope's other kills.
type agentOOMKill struct {
	kill oomKill
	// unit is the run's scope.
	unit string
	// evidence is "pid" (the recorded agent pid) or "rank" (no pid was
	// recorded; the victim had the agent's name and rank).
	evidence string
	// others are the scope's other kills since the run started, up to the
	// agent's, oldest first.
	others []oomKill
}

// commName is the kernel's name for a process running binary: its first 15
// bytes (TASK_COMM_LEN).
func commName(binary string) string {
	if len(binary) > 15 {
		return binary[:15]
	}
	return binary
}

// matchAgentOOMKill finds the kill of a run's agent among kills, logged since
// the run started. With the agent's pid known it is the kill of that pid,
// in the run's scope unit or outside any task scope (a run without one).
// Without it, it is the latest kill in unit, within agentOOMFallbackWindow of
// now, of a process named like binary at the agent's own rank: nested calls
// and every child run at the descendants' rank.
func matchAgentOOMKill(kills []oomKill, unit string, agentPID int, binary string, since, now time.Time) (agentOOMKill, bool) {
	victim := -1
	evidence := ""
	for i, k := range kills {
		if k.at.Before(since) {
			continue
		}
		if agentPID > 0 {
			if k.pid == agentPID && (k.inScope(unit) || !k.inTaskScope()) {
				victim, evidence = i, "pid"
			}
			continue
		}
		if binary == "" || binary == "." {
			continue
		}
		if k.inScope(unit) && k.hasAdj && k.adj == taskScopeAgentOOMScoreAdjust &&
			k.comm == commName(binary) && now.Sub(k.at) <= agentOOMFallbackWindow {
			victim, evidence = i, "rank"
		}
	}
	if victim < 0 {
		return agentOOMKill{}, false
	}
	got := agentOOMKill{kill: kills[victim], unit: unit, evidence: evidence}
	for _, k := range kills[:victim] {
		if !k.at.Before(since) && k.inScope(unit) {
			got.others = append(got.others, k)
		}
	}
	return got, true
}

// cause is what ran out, for the reason's text.
func (a agentOOMKill) cause() string {
	k := a.kill
	switch {
	case k.global:
		return "in a system-wide out-of-memory"
	case k.oomMemcg != "" && strings.HasSuffix(k.oomMemcg, "/"+a.unit):
		return "at its task scope's memory limit"
	case k.oomMemcg != "":
		return "at the memory limit of " + path.Base(k.oomMemcg)
	case k.memcg:
		return "at a memory cgroup's limit"
	}
	return ""
}

// detail is the reason's text after "agent_oom_killed: ". It leads with what
// a notification has room for.
func (a agentOOMKill) detail() string {
	k := a.kill
	var b strings.Builder
	name := k.comm
	if name == "" {
		name = "the agent"
	}
	fmt.Fprintf(&b, "%s (pid %d", name, k.pid)
	if k.hasAdj {
		fmt.Fprintf(&b, ", oom_score_adj %d", k.adj)
	}
	if k.anonKB > 0 {
		fmt.Fprintf(&b, ", %d MiB", (k.anonKB+512)/1024)
	}
	b.WriteString(") was killed by the kernel's OOM killer")
	if c := a.cause(); c != "" {
		b.WriteString(" " + c)
	}
	if !k.at.IsZero() {
		fmt.Fprintf(&b, " at %s UTC", k.at.UTC().Format("15:04:05"))
	}
	switch n := len(a.others); {
	case n == 1:
		fmt.Fprintf(&b, "; 1 other process in the scope (%s, pid %d) was killed before it", a.others[0].comm, a.others[0].pid)
	case n > 1:
		fmt.Fprintf(&b, "; %d other processes in the scope were killed before it", n)
	}
	if a.evidence == "rank" {
		b.WriteString(" (named by binary and rank: the agent's pid was not recorded)")
	}
	return b.String()
}

// payload is the agent.oom_killed timeline event's payload.
func (a agentOOMKill) payload(paneID string) map[string]any {
	k := a.kill
	p := map[string]any{
		"pane":        paneID,
		"evidence":    a.evidence,
		"agent_pid":   k.pid,
		"comm":        k.comm,
		"scope":       a.unit,
		"global":      k.global,
		"other_kills": len(a.others),
	}
	if k.hasAdj {
		p["oom_score_adj"] = k.adj
	}
	if k.anonKB > 0 {
		p["anon_rss_kb"] = k.anonKB
	}
	if !k.at.IsZero() {
		p["at"] = k.at.UTC().Format(time.RFC3339Nano)
	}
	if k.constraint != "" {
		p["constraint"] = k.constraint
	}
	if k.oomMemcg != "" {
		p["oom_memcg"] = k.oomMemcg
	}
	if k.taskMemcg != "" {
		p["task_memcg"] = k.taskMemcg
	}
	if len(a.others) > 0 {
		const keep = 5
		others := a.others
		if len(others) > keep {
			others = others[len(others)-keep:]
		}
		list := make([]map[string]any, 0, len(others))
		for _, o := range others {
			e := map[string]any{"pid": o.pid, "comm": o.comm}
			if o.hasAdj {
				e["oom_score_adj"] = o.adj
			}
			if !o.at.IsZero() {
				e["at"] = o.at.UTC().Format(time.RFC3339Nano)
			}
			list = append(list, e)
		}
		p["others"] = list
	}
	return p
}

// agentOOMKilled reports whether the agent of r, a local run whose agent has
// left its pane, was taken by the kernel's OOM killer, from the kernel log
// since the run started. An unreadable log says no: the run then ends as it
// did before this check.
func (o *Orchestrator) agentOOMKilled(ctx context.Context, r sweepRun, now time.Time) (agentOOMKill, bool) {
	if r.runnerID != "" {
		return agentOOMKill{}, false
	}
	read := o.kernelLog
	if read == nil {
		read = readKernelOOMLog
	}
	since := r.startedAt
	if since.IsZero() || since.After(now) {
		since = now.Add(-agentOOMFallbackWindow)
	}
	// The journal reads whole seconds; keep the second the run started in.
	since = since.Add(-time.Second)
	readCtx, cancel := context.WithTimeout(ctx, kernelLogTimeout)
	out, err := read(readCtx, since)
	cancel()
	if err != nil {
		o.log.Debug("sweep: read kernel log for OOM kills", "task", r.taskID, "err", err)
		return agentOOMKill{}, false
	}
	pid := 0
	if a := o.agentProcs[r.taskID]; a != nil && a.runID == r.runID {
		pid = a.pid
	}
	binary := filepath.Base(o.agentBinary(r.agentKind))
	return matchAgentOOMKill(parseOOMKills(out), taskScopeUnit(r.taskID, r.runID), pid, binary, since, now)
}

// readKernelOOMLog reads the OOM killer's lines from the current boot's
// kernel log since since, as journalctl JSON lines. Reading the kernel's
// messages needs the server's user to be allowed the system journal (the
// systemd-journal, adm or wheel group); otherwise journalctl shows none and
// every agent exit stays agent_exited.
func readKernelOOMLog(ctx context.Context, since time.Time) ([]byte, error) {
	args := []string{"-k", "-q", "--no-pager", "-o", "json", "--output-fields=MESSAGE",
		"--since", "@" + strconv.FormatInt(since.Unix(), 10)}
	out, stderr, err := runJournalctl(ctx, append(args, "--grep", kernelOOMPattern)...)
	if err == nil {
		return out, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(bytes.TrimSpace(out)) == 0 && len(bytes.TrimSpace(stderr)) == 0 {
		// --grep exits 1 with nothing to say when no entry matched.
		return nil, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// A journalctl built without pattern matching refuses --grep: read the
	// kernel lines unfiltered; the parser skips what is not an OOM kill.
	out, stderr2, err2 := runJournalctl(ctx, args...)
	if err2 != nil {
		return nil, fmt.Errorf("journalctl: %w: %s", err2, strings.TrimSpace(string(stderr)+" "+string(stderr2)))
	}
	return out, nil
}

// runJournalctl runs the journal reader with args.
func runJournalctl(ctx context.Context, args ...string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, journalctlPath, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	return out.Bytes(), errb.Bytes(), err
}
