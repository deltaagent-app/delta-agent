package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// The fixtures under testdata/oom are representative Linux kernel OOM kill
// logs in journalctl -k -o json format (MESSAGE and __REALTIME_TIMESTAMP),
// with synthetic task/run IDs and PIDs:
//
//   - memcg-agent-killed: a memcg OOM killed a python3 child, then the claude
//     agent inside the task scope.
//   - memcg-child-killed: a memcg OOM killed two python3 children while the
//     claude agent (pid 6388, oom_score_adj 0) survived.
//   - global-server-killed: a system-wide OOM killed an opencode server inside
//     its task scope.
const (
	unitAgentKilled  = "delta-agent-task-tsk_demo1-run_demo1.scope"
	unitChildKilled  = "delta-agent-task-tsk_demo2-run_demo2.scope"
	unitServerKilled = "delta-agent-task-tsk_demo3-run_demo3.scope"
	tasksSlice       = "/user.slice/user-1000.slice/user@1000.service/deltaagent.slice/deltaagent-tasks.slice/"
)

func readOOMFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "oom", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// journalLine is one journalctl -o json line.
func journalLine(at time.Time, msg string) string {
	b, _ := json.Marshal(map[string]string{
		"__REALTIME_TIMESTAMP": fmt.Sprint(at.UnixMicro()),
		"MESSAGE":              msg,
	})
	return string(b) + "\n"
}

// memcgKill is the kernel's two lines for a kill in unit at its own limit,
// with the dump lines that come before them.
func memcgKill(at time.Time, unit string, pid int, comm string, adj int, anonKB int) string {
	cg := tasksSlice + unit
	return journalLine(at, fmt.Sprintf("%s invoked oom-killer: gfp_mask=0xcc0(GFP_KERNEL), order=0, oom_score_adj=%d", comm, adj)) +
		journalLine(at, "Tasks state (memory values in pages):") +
		journalLine(at, fmt.Sprintf("oom-kill:constraint=CONSTRAINT_MEMCG,nodemask=(null),cpuset=user.slice,mems_allowed=0,oom_memcg=%s,task_memcg=%s,task=%s,pid=%d,uid=1000", cg, cg, comm, pid)) +
		journalLine(at, fmt.Sprintf("Memory cgroup out of memory: Killed process %d (%s) total-vm:%dkB, anon-rss:%dkB, file-rss:6572kB, shmem-rss:0kB, UID:1000 pgtables:708kB oom_score_adj:%d", pid, comm, anonKB*2, anonKB, adj)) +
		journalLine(at.Add(time.Millisecond), fmt.Sprintf("oom_reaper: reaped process %d (%s), now anon-rss:0kB, file-rss:0kB, shmem-rss:0kB", pid, comm))
}

func TestParseOOMKills(t *testing.T) {
	kills := parseOOMKills(readOOMFixture(t, "memcg-agent-killed.jsonl"))
	if len(kills) != 2 {
		t.Fatalf("kills = %+v, want 2", kills)
	}
	py, cc := kills[0], kills[1]
	if py.pid != 10005 || py.comm != "python3" || py.adj != 500 || !py.hasAdj || py.anonKB != 1305448 {
		t.Errorf("first kill = %+v", py)
	}
	if cc.pid != 10001 || cc.comm != "claude" || cc.adj != 500 || cc.anonKB != 205648 {
		t.Errorf("second kill = %+v", cc)
	}
	if !cc.memcg || cc.global || cc.constraint != "CONSTRAINT_MEMCG" ||
		cc.oomMemcg != tasksSlice+unitAgentKilled || cc.taskMemcg != tasksSlice+unitAgentKilled {
		t.Errorf("second kill's cgroups = %+v", cc)
	}
	if got := cc.at.UTC().Format("15:04:05.000000"); got != "17:28:30.873917" {
		t.Errorf("second kill at %s, want 17:28:30.873917 UTC (the Killed process line)", got)
	}
	if !cc.inScope(unitAgentKilled) || cc.inScope(unitChildKilled) || !cc.inTaskScope() {
		t.Errorf("scope tests wrong for %+v", cc)
	}

	g := parseOOMKills(readOOMFixture(t, "global-server-killed.jsonl"))
	if len(g) != 1 {
		t.Fatalf("global kills = %+v, want 1", g)
	}
	if k := g[0]; k.pid != 20010 || k.comm != "opencode" || !k.global || k.memcg || k.oomMemcg != "" ||
		k.constraint != "CONSTRAINT_NONE" || !k.inScope(unitServerKilled) {
		t.Errorf("global kill = %+v", k)
	}

	if c := parseOOMKills(readOOMFixture(t, "memcg-child-killed.jsonl")); len(c) != 2 || c[0].pid != 7442 || c[1].pid != 7251 {
		t.Errorf("child kills = %+v, want python3 7442 and 7251", c)
	}

	// An older kernel's lone Killed process line, a MESSAGE that came as
	// bytes, and lines that are not JSON or not about a kill.
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	raw, _ := json.Marshal(map[string]any{
		"__REALTIME_TIMESTAMP": fmt.Sprint(at.UnixMicro()),
		"MESSAGE":              []int{'O', 'u', 't', ' ', 'o', 'f', ' ', 'm', 'e', 'm', 'o', 'r', 'y', ':', ' ', 'K', 'i', 'l', 'l', 'e', 'd', ' ', 'p', 'r', 'o', 'c', 'e', 's', 's', ' ', '9', ' ', '(', 'x', ')', 0xff},
	})
	mixed := "not json\n" + journalLine(at, "usb 1-4: Product: Sample Device") +
		journalLine(at, "Out of memory: Killed process 77 (claude) total-vm:10kB, anon-rss:5kB, file-rss:0kB") +
		string(raw) + "\n"
	m := parseOOMKills([]byte(mixed))
	if len(m) != 2 {
		t.Fatalf("mixed kills = %+v, want 2", m)
	}
	if m[0].pid != 77 || m[0].comm != "claude" || !m[0].global || m[0].hasAdj || m[0].anonKB != 5 {
		t.Errorf("lone line = %+v", m[0])
	}
	if m[1].pid != 9 || m[1].comm != "x" {
		t.Errorf("byte MESSAGE = %+v", m[1])
	}
}

func TestMatchAgentOOMKill(t *testing.T) {
	agentKilled := parseOOMKills(readOOMFixture(t, "memcg-agent-killed.jsonl"))
	runStart := time.Date(2026, 12, 1, 17, 28, 15, 0, time.UTC)
	after := runStart.Add(time.Minute)

	got, ok := matchAgentOOMKill(agentKilled, unitAgentKilled, 10001, "claude", runStart, after)
	if !ok {
		t.Fatal("the recorded agent pid's kill was not found")
	}
	want := "claude (pid 10001, oom_score_adj 500, 201 MiB) was killed by the kernel's OOM killer at its task scope's memory limit at 17:28:30 UTC; 1 other process in the scope (python3, pid 10005) was killed before it"
	if got.evidence != "pid" || got.detail() != want {
		t.Errorf("detail = %q (evidence %s)\nwant     %q", got.detail(), got.evidence, want)
	}
	p := got.payload("pane_1")
	if p["agent_pid"] != 10001 || p["oom_score_adj"] != 500 || p["other_kills"] != 1 || p["scope"] != unitAgentKilled ||
		p["evidence"] != "pid" || p["constraint"] != "CONSTRAINT_MEMCG" || p["global"] != false {
		t.Errorf("payload = %+v", p)
	}
	if others, _ := p["others"].([]map[string]any); len(others) != 1 || others[0]["pid"] != 10005 {
		t.Errorf("payload others = %+v", p["others"])
	}

	for _, c := range []struct {
		name  string
		kills []oomKill
		unit  string
		pid   int
		since time.Time
	}{
		{"only children were killed", parseOOMKills(readOOMFixture(t, "memcg-child-killed.jsonl")), unitChildKilled, 6388, runStart},
		{"the pid was killed in another run's scope", agentKilled, unitChildKilled, 10001, runStart},
		{"the kill was before this run started", agentKilled, unitAgentKilled, 10001, after},
		{"a child's pid is not the agent's", agentKilled, unitAgentKilled, 1234, runStart},
	} {
		if got, ok := matchAgentOOMKill(c.kills, c.unit, c.pid, "claude", c.since, after); ok {
			t.Errorf("%s: matched %+v", c.name, got.kill)
		}
	}

	g, ok := matchAgentOOMKill(parseOOMKills(readOOMFixture(t, "global-server-killed.jsonl")),
		unitServerKilled, 20010, "opencode", time.Date(2026, 12, 2, 9, 54, 40, 0, time.UTC), time.Date(2026, 12, 2, 9, 57, 0, 0, time.UTC))
	if !ok || !strings.Contains(g.detail(), "was killed by the kernel's OOM killer in a system-wide out-of-memory at 09:56:01 UTC") {
		t.Errorf("global kill: %v %q", ok, g.detail())
	}

	// A run without a task scope: the agent is in the terminal's own cgroup.
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	plain := strings.ReplaceAll(memcgKill(at, "terminal-4202-0.scope", 500, "claude", 0, 300000), tasksSlice, "/user.slice/user-1000.slice/")
	if u, ok := matchAgentOOMKill(parseOOMKills([]byte(plain)), "delta-agent-task-tsk_u-run_u.scope", 500, "claude", at.Add(-time.Hour), at); !ok || len(u.others) != 0 {
		t.Errorf("unscoped run: %v %+v", ok, u)
	} else if !strings.Contains(u.detail(), "at the memory limit of terminal-4202-0.scope") {
		t.Errorf("unscoped detail = %q", u.detail())
	}
}

// Without a recorded pid only a recent kill in the run's own scope of a
// process named like the agent at the agent's own rank (0) stands in for it:
// a nested `claude` at the descendants' rank never does.
func TestMatchAgentOOMKillWithoutPID(t *testing.T) {
	const unit = "delta-agent-task-tsk_f-run_f.scope"
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	start := at.Add(-time.Hour)
	log := memcgKill(at.Add(-2*time.Second), unit, 601, "python3", 500, 900000) +
		memcgKill(at.Add(-time.Second), unit, 602, "claude", 500, 200000) +
		memcgKill(at, unit, 600, "claude", 0, 150000)
	kills := parseOOMKills([]byte(log))

	got, ok := matchAgentOOMKill(kills, unit, 0, "claude", start, at.Add(20*time.Second))
	if !ok || got.kill.pid != 600 || got.evidence != "rank" || len(got.others) != 2 {
		t.Fatalf("fallback = %v %+v", ok, got)
	}
	want := "claude (pid 600, oom_score_adj 0, 146 MiB) was killed by the kernel's OOM killer at its task scope's memory limit at 12:00:00 UTC; 2 other processes in the scope were killed before it (named by binary and rank: the agent's pid was not recorded)"
	if got.detail() != want {
		t.Errorf("detail = %q\nwant     %q", got.detail(), want)
	}

	if _, ok := matchAgentOOMKill(kills, unit, 0, "claude", start, at.Add(agentOOMFallbackWindow+time.Second)); ok {
		t.Error("a kill older than the fallback window stood in for the agent")
	}
	if _, ok := matchAgentOOMKill(kills[:2], unit, 0, "claude", start, at); ok {
		t.Error("a nested claude at the descendants' rank stood in for the agent")
	}
	if _, ok := matchAgentOOMKill(kills, unit, 0, "opencode", start, at); ok {
		t.Error("a process of another binary stood in for the agent")
	}
	if _, ok := matchAgentOOMKill(kills, unit, 0, "", start, at); ok {
		t.Error("an empty binary stood in for the agent")
	}
	if _, ok := matchAgentOOMKill(kills, unit, 0, ".", start, at); ok {
		t.Error("a dot binary stood in for the agent")
	}
	// A pid that was recorded is the only evidence: a rank match is not
	// used when the recorded agent was not the one killed.
	if _, ok := matchAgentOOMKill(kills, unit, 999, "claude", start, at); ok {
		t.Error("fallback ran when a pid was recorded")
	}
}

// agentOOMRun puts a running claude task with pane pane_1 in o's memory and
// the store, as a started run would be.
func agentOOMRun(t *testing.T, o *Orchestrator, id string, started time.Time) sweepRun {
	t.Helper()
	ctx := context.Background()
	createTestTask(t, o.st, id, model.TaskRunning)
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		PaneID: "pane_1", WorkspaceID: "ws_1",
		Status: model.RunRunning, StartedAt: started, LastActivityAt: started,
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[id] = &activeRun{task: *task, run: run, lastStatus: "working"}
	o.byPane[run.PaneID] = id
	o.mu.Unlock()
	return sweepRun{taskID: id, runID: run.ID, paneID: run.PaneID, workspaceID: run.WorkspaceID,
		agentKind: "claude", startedAt: started, taskStatus: model.TaskRunning, lastStatus: "working"}
}

// kernelLogStub serves a fixed kernel log and counts its reads.
type kernelLogStub struct {
	mu    sync.Mutex
	log   string
	err   error
	reads int
	since time.Time
}

func (k *kernelLogStub) read(_ context.Context, since time.Time) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.reads++
	k.since = since
	return []byte(k.log), k.err
}

func (k *kernelLogStub) set(log string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.log = log
}

func (k *kernelLogStub) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.reads
}

func timelineEvent(t *testing.T, o *Orchestrator, taskID, typ string) *model.TimelineEvent {
	t.Helper()
	evs, err := o.st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range evs {
		if evs[i].Type == typ {
			return &evs[i]
		}
	}
	return nil
}

// End to end through the sweep and a fake runtime: the sweep records the
// agent's pid while it is listed; a child killed inside the scope changes
// nothing and the kernel log is not even read; once the agent itself is
// killed and stops being listed, the run ends failed/agent_oom_killed with
// the usual failure notification and the kill on the timeline.
func TestSweepEndsAnOOMKilledAgent(t *testing.T) {
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	fake.setStatus("working")
	f := newFakeProcTree(t)
	f.add(4242, 4000, "5000", "/home/u/.local/bin/claude", "--session-id", "s")
	f.add(4243, 4242, "5001", "/usr/bin/zsh", "-c", "python3 hog.py")
	probe := &stubProbe{pgid: 4242, fg: []herdr.Process{{PID: 4242, Name: "claude", Argv: []string{"/home/u/.local/bin/claude", "--session-id", "s"}}}}
	o.serverProbe = probe.probe()
	klog := &kernelLogStub{}
	o.kernelLog = klog.read

	const id = "tsk_oomagent"
	started := time.Now().Add(-10 * time.Minute)
	agentOOMRun(t, o, id, started)
	unit := taskScopeUnit(id, "run_"+id)

	o.sweep(ctx)
	if a := o.agentProcs[id]; a == nil || a.pid != 4242 || a.start != "5000" {
		t.Fatalf("agent record after the first pass = %+v, want pid 4242", a)
	}

	// The scope's OOM killer takes the hog: the agent is still listed.
	now := time.Now()
	klog.set(memcgKill(now.Add(-3*time.Second), unit, 4243, "python3", 500, 900000))
	f.kill(4243, 4242)
	o.sweep(ctx)
	if view, _ := o.GetTask(ctx, id); view.Status != model.TaskRunning || view.Error != "" {
		t.Fatalf("after the child kill: %s %q, want running", view.Status, view.Error)
	}
	if n := klog.count(); n != 0 {
		t.Errorf("kernel log read %d times while the agent was listed", n)
	}

	// Then the agent itself.
	klog.set(memcgKill(now.Add(-3*time.Second), unit, 4243, "python3", 500, 900000) +
		memcgKill(now.Add(-time.Second), unit, 4242, "claude", 0, 310000))
	f.kill(4242, 4000)
	probe.mu.Lock()
	probe.fg = []herdr.Process{{PID: 4000, Name: "zsh", Argv: []string{"/usr/bin/zsh"}}}
	probe.pgid = 4000
	probe.mu.Unlock()
	fake.mu.Lock()
	fake.gone = true
	fake.mu.Unlock()
	o.sweep(ctx)

	view, err := o.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.TaskFailed || !strings.HasPrefix(view.Error,
		"agent_oom_killed: claude (pid 4242, oom_score_adj 0, 303 MiB) was killed by the kernel's OOM killer at its task scope's memory limit at ") ||
		!strings.HasSuffix(view.Error, "; 1 other process in the scope (python3, pid 4243) was killed before it") {
		t.Fatalf("task = %s %q, want failed with agent_oom_killed", view.Status, view.Error)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if last := runs[len(runs)-1]; last.Status != model.RunEnded || last.ExitReason != view.Error {
		t.Errorf("run = %s %q, want ended with the task's reason", last.Status, last.ExitReason)
	}
	if klog.count() != 1 || klog.since.After(started) || started.Sub(klog.since) > 2*time.Second {
		t.Errorf("kernel log reads %d since %s, want 1 since the run's start %s", klog.count(), klog.since, started)
	}
	ev := timelineEvent(t, o, id, "agent.oom_killed")
	if ev == nil {
		t.Fatal("no agent.oom_killed event")
	}
	if fmt.Sprint(ev.Payload["agent_pid"]) != "4242" || ev.Payload["evidence"] != "pid" ||
		fmt.Sprint(ev.Payload["other_kills"]) != "1" || ev.Payload["scope"] != unit || ev.Payload["comm"] != "claude" {
		t.Errorf("agent.oom_killed payload = %+v", ev.Payload)
	}
	if timelineEvent(t, o, id, "agent.disappeared") == nil {
		t.Error("no agent.disappeared event")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var body string
		for _, n := range fake.notificationCalls() {
			if strings.HasPrefix(n.Body, "Task failed: agent_oom_killed: claude (pid 4242") {
				body = n.Body
			}
		}
		if body != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no agent_oom_killed failure notification: %+v", fake.notificationCalls())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(o.agentProcs) != 0 {
		t.Errorf("agent records left after the run ended: %+v", o.agentProcs)
	}
}

// An agent that leaves its pane any other way still ends agent_exited: only
// a child was OOM-killed, the log cannot be read, or it holds nothing; and a
// remote runner's run never reads this machine's kernel log.
func TestFailMissingPaneKeepsAgentExited(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name      string
		runnerID  string
		log       string
		err       error
		wantReads int
	}{
		{"a child was killed", "", memcgKill(now.Add(-time.Second), taskScopeUnit("tsk_x", "run_tsk_x"), 4243, "python3", 500, 900000), nil, 1},
		{"the log is unreadable", "", "", errors.New("journalctl: exit status 1: No journal files were found"), 1},
		{"no kill at all", "", "", nil, 1},
		{"remote runner skips local journal", "runr_1", memcgKill(now.Add(-time.Second), taskScopeUnit("tsk_x", "run_tsk_x"), 4242, "claude", 0, 300000), nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			o, _ := newTestOrchestrator(t)
			klog := &kernelLogStub{log: c.log, err: c.err}
			o.kernelLog = klog.read
			r := agentOOMRun(t, o, "tsk_x", now.Add(-time.Minute))
			r.runnerID = c.runnerID
			o.agentProcs = map[string]*agentProc{"tsk_x": {runID: r.runID, pid: 4242, start: "5000"}}
			o.failMissingPane(context.Background(), r)
			view, err := o.GetTask(context.Background(), "tsk_x")
			if err != nil {
				t.Fatal(err)
			}
			if view.Status != model.TaskFailed || view.Error != "agent_exited" {
				t.Errorf("task = %s %q, want failed agent_exited", view.Status, view.Error)
			}
			if timelineEvent(t, o, "tsk_x", "agent.oom_killed") != nil {
				t.Error("agent.oom_killed recorded")
			}
			if klog.count() != c.wantReads {
				t.Errorf("kernel log reads = %d, want %d", klog.count(), c.wantReads)
			}
		})
	}
}

// The tracker asks the runtime once per local run and keeps the pid while the
// agent runs; it skips remote runners, keeps the last pid when the agent is
// gone (that is the pid a kill names), looks again when the pid was reused,
// shares its answer with the OpenCode server watch and forgets a run that
// ended.
func TestTrackAgents(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	f := newFakeProcTree(t)
	f.add(300, 50, "3000", "/home/u/.local/bin/claude", "--session-id", "s")
	p := &stubProbe{pgid: 300, fg: []herdr.Process{{PID: 300, Name: "claude", Argv: []string{"/home/u/.local/bin/claude", "--session-id", "s"}}}}
	o.serverProbe = p.probe()
	ctx := context.Background()
	r := agentOOMRun(t, o, "tsk_t", time.Now())

	// Remote runner runs are skipped.
	remoteRun := r
	remoteRun.taskID, remoteRun.runnerID = "tsk_remote", "runr_1"
	o.trackAgents(ctx, []sweepRun{remoteRun})
	if len(o.agentProcs) != 0 || p.infoCalls != 0 {
		t.Fatalf("remote runner was tracked locally: procs=%+v calls=%d", o.agentProcs, p.infoCalls)
	}

	o.trackAgents(ctx, []sweepRun{r})
	o.trackAgents(ctx, []sweepRun{r})
	if a := o.agentProcs["tsk_t"]; a == nil || a.pid != 300 || p.infoCalls != 1 {
		t.Fatalf("record %+v after %d process_info calls, want pid 300 after 1", a, p.infoCalls)
	}

	// The agent is gone; the runtime shows the shell. The record stays.
	f.kill(300, 50)
	p.mu.Lock()
	p.fg, p.pgid = []herdr.Process{{PID: 50, Name: "zsh", Argv: []string{"/usr/bin/zsh"}}}, 50
	p.mu.Unlock()
	o.trackAgents(ctx, []sweepRun{r})
	if a := o.agentProcs["tsk_t"]; a == nil || a.pid != 300 {
		t.Fatalf("record after the agent left = %+v, want pid 300 kept", a)
	}

	// The pid now runs another agent process (started again in the pane).
	f.add(300, 50, "9999", "/home/u/.local/bin/claude")
	p.mu.Lock()
	p.fg, p.pgid = []herdr.Process{{PID: 300, Name: "claude", Argv: []string{"/home/u/.local/bin/claude"}}}, 300
	p.mu.Unlock()
	o.trackAgents(ctx, []sweepRun{r})
	if a := o.agentProcs["tsk_t"]; a.start != "9999" {
		t.Errorf("reused pid: start %q, want 9999", a.start)
	}

	// The run ends: its record goes.
	if err := o.transition("tsk_t", model.TaskFailed, model.RunEnded, "agent_exited"); err != nil {
		t.Fatal(err)
	}
	o.trackAgents(ctx, nil)
	if len(o.agentProcs) != 0 {
		t.Errorf("records after the run ended: %+v", o.agentProcs)
	}

	// An OpenCode run: the tracker finds the TUI, not its server, and the
	// server watch starts from that answer without asking the runtime again.
	_, oc := openCodeTree(t)
	o.serverProbe = oc.probe()
	rc := agentOOMRun(t, o, "tsk_oc", time.Now())
	rc.agentKind = "opencode"
	o.trackAgents(ctx, []sweepRun{rc})
	o.watchAgentServers(ctx, []sweepRun{rc}, time.Now())
	if a := o.agentProcs["tsk_oc"]; a == nil || a.pid != 100 {
		t.Fatalf("OpenCode record = %+v, want the TUI 100", a)
	}
	if w := o.serverWatches["tsk_oc"]; w == nil || w.agentPID != 100 || w.serverPID != 101 {
		t.Errorf("server watch = %+v, want TUI 100 and server 101", w)
	}
	if oc.infoCalls != 1 {
		t.Errorf("process_info calls = %d, want 1 shared by the tracker and the server watch", oc.infoCalls)
	}
}

// readKernelOOMLog asks journalctl for the OOM lines since a time, takes
// --grep's silent exit 1 as no entries, and reads unfiltered when the
// journalctl has no pattern matching.
func TestReadKernelOOMLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell stub")
	}
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	script := filepath.Join(dir, "journalctl")
	body := `#!/bin/sh
printf '%s\n' "$*" >>'` + args + `'
case "$*" in
*--grep*)
  case "$MODE" in
  match) printf '{"MESSAGE":"Out of memory: Killed process 5 (claude)","__REALTIME_TIMESTAMP":"1"}\n'; exit 0;;
  none) exit 1;;
  nogrep) echo "Compiled without pattern matching support" >&2; exit 1;;
  esac;;
esac
[ "$MODE" = broken ] && { echo "No journal files were found." >&2; exit 1; }
printf '{"MESSAGE":"usb 1-4","__REALTIME_TIMESTAMP":"1"}\n{"MESSAGE":"Out of memory: Killed process 6 (claude)","__REALTIME_TIMESTAMP":"2"}\n'
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	setVar(t, &journalctlPath, script)
	since := time.Unix(1796484442, 0)
	ctx := context.Background()

	t.Setenv("MODE", "match")
	out, err := readKernelOOMLog(ctx, since)
	if err != nil || len(parseOOMKills(out)) != 1 {
		t.Fatalf("match: %q %v", out, err)
	}
	b, _ := os.ReadFile(args)
	if got := strings.TrimSpace(string(b)); got != "-k -q --no-pager -o json --output-fields=MESSAGE --since @1796484442 --grep oom-kill:|Killed process" {
		t.Errorf("journalctl args = %q", got)
	}

	t.Setenv("MODE", "none")
	if out, err := readKernelOOMLog(ctx, since); err != nil || len(out) != 0 {
		t.Errorf("no entries: %q %v, want nothing and no error", out, err)
	}

	t.Setenv("MODE", "nogrep")
	out, err = readKernelOOMLog(ctx, since)
	if k := parseOOMKills(out); err != nil || len(k) != 1 || k[0].pid != 6 {
		t.Errorf("without --grep: %q %v", out, err)
	}

	t.Setenv("MODE", "broken")
	if _, err := readKernelOOMLog(ctx, since); err == nil || !strings.Contains(err.Error(), "No journal files") {
		t.Errorf("broken journal: err = %v", err)
	}
}
