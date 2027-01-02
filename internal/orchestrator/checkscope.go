package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"unicode"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// With [task_scope] on and a systemd user manager running, a project check
// that runs on the host (hostCheckProcess) or as the agent user
// (agentCheckProcess) runs in a transient systemd scope of its own, with a
// task agent's limits (taskscope.go): memory.high, memory.max and
// memory.swap.max from [task_scope], OOMPolicy=continue, and every process
// at oom_score_adjust, so the kernel picks the check before a desktop
// renderer. A check such as `npm test`, a Playwright run or a large
// `go test ./...` is then throttled and OOM-killed inside its own cgroup
// instead of pushing the desktop session into a global OOM. A
// check in a container gets the same limits from the engine instead
// (containerLimits).
//
// The check's process becomes
//
//	systemd-run --user --scope --quiet --collect [--expand-environment=no]
//	    --slice <slice> --unit delta-agent-check-<task>-<check run>.scope
//	    --description … -p MemoryHigh=… -p MemoryMax=… [-p MemorySwapMax=…]
//	    [-p OOMPolicy=continue] -- /bin/sh -c <prelude> platform-check-scope <argv>…
//
// systemd-run moves itself into the scope and execs the prelude in place,
// so the process the server started, with its process group or session, is
// still the check's. The prelude sets its own oom_score_adj, which every
// process of the check inherits (sudo and the agent user's processes
// included, so no rank keeper is needed: a check has no agent to rank
// below its children), writes /proc/self/cgroup to fd 3, closes fd 3 and
// execs the check's own argv. A check as the agent user gets
// XDG_RUNTIME_DIR for systemd-run only: the prelude unsets it before sudo.
//
// systemd 254 and later expand ${VAR}, a word that is only $VAR, and $$ in
// a scope's command line, which would rewrite a check's command; the switch
// that turns it off is passed whenever systemd-run accepts it, probed per
// check (systemdRunSupportOn, shared with the run wrapper). Older systemd-run
// does not expand in scope mode and does not know the switch. The same probe
// leaves OOMPolicy= out for a systemd-run that refuses it. The prelude
// itself holds none of those forms, so it reaches the shell intact either
// way.
//
// Stopping (checkrun's scope.go, on the machine the check runs on): the
// server, or the runner, reads the scope's cgroup from fd 3 (the path must
// end in the check's own unit, else it is ignored) and, when a timeout or a
// cancel comes to SIGKILL, writes 1 to the cgroup's cgroup.kill (cgroup v2,
// Linux 5.14+). The kernel kills every process in it, whatever its uid,
// process group or session, and a process cannot leave a cgroup its user
// does not own: the agent user's processes are reached without sudo, and
// so is a process that left both the check's process tree and its group
// (setsid), which the process-group and /proc kills miss. After a normal
// exit the same write kills what the check left behind. The old stop stays
// as the fallback when the cgroup is unknown, has no cgroup.kill or refuses
// the write; a host check's process group is also killed as before, since
// the server's own processes can move themselves into another cgroup of
// the user manager (a check that runs systemd-run itself).
//
// A check of a runner's task gets its scope from the runner's own systemd
// user manager and systemd-run (checkScopeOn with the runner as the
// machine), as a run there does.
//
// Without a systemd user manager a check is bounded as a run is there
// (taskcgroup.go): in a cgroup of Delta Agent's own beside the runs',
// delta-agent-check-<task>-<check run>.scope with the same limits, which its sh
// prelude makes and joins before it reports the cgroup on fd 3 (the stop is
// the same, and removes the cgroup afterwards: Process.ScopeRemove), or,
// where runs are only ranked, with every process at oom_score_adjust. With
// task scopes off, or where nothing bounds a run (not Linux), a check runs
// exactly as before. A systemd-run that fails at the start fails the check
// with its message, as it fails a run's agent start; the check is never
// rerun without a scope.

// checkScopeProc and checkCgroupRoot are the proc and cgroup v2 file
// systems the prelude and the stop (checkrun's scope.go) use; a test points
// them at a fake tree. A runner stops a check with its own.
var (
	checkScopeProc  = checkrun.DefaultProcRoot
	checkCgroupRoot = checkrun.DefaultCgroupRoot
)

const (
	// checkScopeName is the prelude's $0.
	checkScopeName = "platform-check-scope"
	// checkScopeRuntimeVar is what systemd-run needs to reach the user
	// manager ($XDG_RUNTIME_DIR/systemd/private).
	checkScopeRuntimeVar = "XDG_RUNTIME_DIR"
)

// checkScopePrefix starts every project check's transient scope name.
const checkScopePrefix = "delta-agent-check-"

// checkScopeUnit names a check execution's transient scope. It never
// matches the run wrapper's delta-agent-task-*.scope pattern.
func checkScopeUnit(taskID, checkRunID string) string {
	return checkScopePrefix + unitSafe(taskID) + "-" + unitSafe(checkRunID) + ".scope"
}

// ParseCheckScopeUnit reads the task and check run ids checkScopeUnit named
// unit after. ok is false for any other unit name or one whose ids are empty.
func ParseCheckScopeUnit(unit string) (taskID, checkRunID string, ok bool) {
	ids, found := strings.CutPrefix(unit, checkScopePrefix)
	if !found {
		return "", "", false
	}
	if ids, found = strings.CutSuffix(ids, ".scope"); !found {
		return "", "", false
	}
	taskID, checkRunID, ok = strings.Cut(ids, "-")
	return taskID, checkRunID, ok && taskID != "" && checkRunID != ""
}

// scopeCheck returns p started in a transient systemd scope of its own when
// a run of the same task would get one (task scopes on, a systemd user
// manager running, systemd-run found), else p unchanged.
func (o *Orchestrator) scopeCheck(ctx context.Context, row model.CheckRun, p checkProcess) checkProcess {
	var unset []string
	if !envHas(p.env, checkScopeRuntimeVar) {
		// taskScopeRunner found the user manager through this variable.
		unset = []string{checkScopeRuntimeVar}
	}
	scope := o.checkScopeOn(ctx, o.localHost(), row, unset, p.limits)
	if scope == nil {
		return p
	}
	if scope.systemd && len(unset) > 0 {
		p.env = append(slices.Clip(p.env), checkScopeRuntimeVar+"="+os.Getenv(checkScopeRuntimeVar))
	}
	p.argv = append(scope.argv, p.argv...)
	p.scopeUnit = scope.unit
	p.scopeRemove = scope.remove
	return p
}

// checkScope is the transient scope a check starts in on one machine: the
// systemd-run line that starts the check's own argv in it (which follows
// argv), and the scope's unit. Without a systemd user manager it is the sh
// prelude that puts the check in a cgroup of Delta Agent's own (remove: the
// stop removes the cgroup once it is empty, as systemd would collect a
// scope) or only ranks it (no unit), as a run is (taskcgroup.go).
type checkScope struct {
	argv    []string
	unit    string
	systemd bool
	remove  bool
}

// checkScopeOn is the scope a check of row starts in on the machine h (this
// one, or a runner), nil when a run of the same task there would
// get none. unset are the variables given to systemd-run only, which the
// prelude drops before the check's argv runs. limits replace [task_scope]'s
// when set.
func (o *Orchestrator) checkScopeOn(ctx context.Context, h *host, row model.CheckRun, unset []string, limits *model.SandboxLimits) *checkScope {
	cfg := o.conf()
	if strings.TrimSpace(cfg.Storage.DataDir) == "" {
		// Like prepareTaskScope: a config that never went through
		// config.finalize (tests build one from config.Defaults) gets no
		// scope, so a test does not start units in the developer's session.
		return nil
	}
	bound := o.taskBoundOn(ctx, h, row.TaskID)
	ts, cpus := cfg.TaskScope, ""
	if limits != nil {
		ts.MemoryMax, ts.MemoryHigh, ts.MemorySwapMax, cpus = limits.MemoryMax, limits.MemoryHigh, limits.SwapMax, limits.CPUs
	}
	unit := checkScopeUnit(row.TaskID, row.ID)
	switch bound.kind {
	case boundNone:
		return nil
	case boundCgroup:
		argv := []string{"/bin/sh", "-c", checkCgroupPrelude(ts, cpus, path.Join(bound.cgroupDir, unit)), checkScopeName}
		return &checkScope{argv: argv, unit: unit, remove: true}
	case boundRanks:
		argv := []string{"/bin/sh", "-c", checkRanksPrelude(ts.OOMScoreAdjust), checkScopeName}
		return &checkScope{argv: argv}
	}
	systemdRun := bound.systemdRun
	argv := []string{systemdRun, "--user", "--scope", "--quiet", "--collect"}
	support := systemdRunSupportOn(ctx, h, systemdRun)
	if support.noExpand {
		argv = append(argv, "--expand-environment=no")
	}
	argv = append(argv, "--slice", ts.Slice, "--unit", unit,
		"--description", checkScopeDescription(row))
	for _, prop := range taskScopeProperties(ts, support) {
		argv = append(argv, "-p", prop)
	}
	if quota := cpuQuota(cpus); quota != "" {
		argv = append(argv, "-p", "CPUQuota="+quota)
	}
	argv = append(argv, "--", "/bin/sh", "-c", checkScopePrelude(ts.OOMScoreAdjust, unset), checkScopeName)
	return &checkScope{argv: argv, unit: unit, systemd: true}
}

// checkScopeDescription is the scope's description: the check's name, task
// and execution, without control characters.
func checkScopeDescription(row model.CheckRun) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, row.Name)
	return fmt.Sprintf("Delta Agent check %q for task %s (%s)", strings.TrimSpace(name), row.TaskID, row.ID)
}

// checkScopePrelude is the scope's first process: rank every process of the
// check at adj, report the scope's cgroup on fd 3, close it so the check
// never holds it, drop the variables in unset (given to systemd-run only),
// and exec the check's argv. It holds no ${, $$ or word that is only $NAME,
// so it reaches the shell intact even from a systemd-run that expands (a
// systemd 254+ whose probe failed).
func checkScopePrelude(adj int, unset []string) string {
	proc := shellQuote(checkScopeProc)
	var b strings.Builder
	fmt.Fprintf(&b, "printf '%%s' %d >%s/self/oom_score_adj 2>/dev/null || true\n", adj, proc)
	fmt.Fprintf(&b, "while IFS= read -r l; do printf '%%s\\n' \"$l\"; done 2>/dev/null <%s/self/cgroup >&3\n", proc)
	b.WriteString("exec 3>&-\n")
	if len(unset) > 0 {
		b.WriteString("unset " + strings.Join(unset, " ") + "\n")
	}
	b.WriteString("exec \"$@\"\n")
	return b.String()
}

// checkCgroupPrelude is a check's first process on a machine whose runs get
// a cgroup of Delta Agent's own: make the cgroup cg with ts's limits
// (taskCgroupMake) and cpus, and move in, rank every process of the check at
// oom_score_adjust, report its cgroup on fd 3 for the stop, close fd 3 and
// exec the check's argv. A cgroup that cannot be made, limited or joined is
// removed again and the check runs ranked in the server's cgroup: its report
// then names that cgroup, which is not the check's unit, so the stop kills
// its process group as before (checkrun's scopeCgroupKill).
func checkCgroupPrelude(ts config.TaskScopeConfig, cpus, cg string) string {
	proc := shellQuote(checkScopeProc)
	var b strings.Builder
	b.WriteString("cg=" + shellQuote(cg) + "\n")
	b.WriteString(taskCgroupMake(ts))
	b.WriteString(taskCgroupCPUs(cpus))
	b.WriteString("if [ \"$keep\" = cgroup ] && ! printf '%s' \"$$\" 2>/dev/null >\"$cg/cgroup.procs\"; then\n")
	b.WriteString("  rmdir \"$cg\" 2>/dev/null\n")
	b.WriteString("fi\n")
	b.WriteString("unset cg keep\n")
	fmt.Fprintf(&b, "printf '%%s' %d >%s/self/oom_score_adj 2>/dev/null || true\n", ts.OOMScoreAdjust, proc)
	fmt.Fprintf(&b, "while IFS= read -r l; do printf '%%s\\n' \"$l\"; done 2>/dev/null <%s/self/cgroup >&3\n", proc)
	b.WriteString("exec 3>&-\n")
	b.WriteString("exec \"$@\"\n")
	return b.String()
}

// checkRanksPrelude is a check's first process on a machine whose runs are
// only ranked: every process of the check at adj, so a check that runs away
// is the OOM killer's choice before an agent or the server, then the check's
// argv.
func checkRanksPrelude(adj int) string {
	return fmt.Sprintf("printf '%%s' %d >%s/self/oom_score_adj 2>/dev/null || true\nexec \"$@\"\n",
		adj, shellQuote(checkScopeProc))
}

// envHas reports whether env sets name.
func envHas(env []string, name string) bool {
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && k == name {
			return true
		}
	}
	return false
}
