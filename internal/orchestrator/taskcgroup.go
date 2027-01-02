package orchestrator

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
)

// Without a systemd user manager (Delta Agent's own container image has none)
// a run is bounded by what the machine offers instead
// (taskBoundOn):
//
//   - A cgroup of Delta Agent's own. When the cgroup v2 folder above this
//     process's own cgroup is delegated to its user and holds a tasks
//     folder with the memory controller on, the wrapper makes
//     <tasks>/delta-agent-task-<task>-<run>.scope, writes [task_scope]'s
//     memory.high, memory.max and memory.swap.max there, moves itself in
//     and execs the agent. Everything the agent starts stays in that
//     cgroup, whatever its process tree, and the kernel throttles and
//     OOM-kills inside it as in a systemd scope with OOMPolicy=continue:
//     memory.oom.group stays 0, so only the process it picks dies. The
//     rank keeper ranks it as it ranks a scope and removes it once it is
//     empty; sweepTaskCgroups removes what a keeper left. The image's
//     entrypoint makes that layout (deploy/entrypoint.sh) when the
//     container may write its own cgroup: everything already running in
//     platform/server, runs and checks in platform/tasks.
//   - OOM ranks alone. On any other Linux machine the agent runs at 0 and
//     the keeper raises its descendants, found by parent pid, to
//     oom_score_adjust. Nothing caps one task, but when the container's
//     (or the machine's) memory runs out the kernel kills a task's build
//     or browser before an agent or the server. A process that leaves the
//     tree before the keeper first sees it (a double fork within one
//     tick) keeps the agent's rank.
//
// Either way the wrapper falls back rather than fail the start: a cgroup it
// cannot make, limit or join is removed and the run is ranked by tree. A
// project check gets the same, a cgroup beside the runs' or its processes
// at oom_score_adjust (checkscope.go).

// taskBoundKind is what bounds the runs on a machine.
type taskBoundKind string

const (
	boundNone    taskBoundKind = ""
	boundSystemd taskBoundKind = "systemd"
	boundCgroup  taskBoundKind = "cgroup"
	boundRanks   taskBoundKind = "ranks"
)

// taskBound is what bounds a run on one machine.
type taskBound struct {
	kind taskBoundKind
	// systemdRun is systemd-run (boundSystemd).
	systemdRun string
	// cgroupDir is the cgroup v2 folder each run's and check's own cgroup
	// is made in (boundCgroup), and nested the same folder as
	// /proc/<pid>/cgroup names it, below the cgroup v2 mount.
	cgroupDir string
	nested    string
	// cpus caps the processors of a run's own cgroup, "" for no cap.
	cpus string
}

// taskWrappedEnv is set by a wrapper without a systemd scope for the agent
// and everything it starts, to the run's unit. A nested call (a subagent,
// or `opencode api` from the agent's shell) then runs in place at the
// descendants' rank instead of starting a second keeper that would rank it
// as an agent. The value is compared with the run's own unit: a server
// restarted from a task's pane hands its panes another run's value.
const taskWrappedEnv = "DELTA_AGENT_TASK_WRAPPED"

// taskBoundProc and taskBoundCgroupRoot are the proc and cgroup v2 file
// systems the probe reads; a test points them at a fake tree.
var (
	taskBoundProc       = "/proc"
	taskBoundCgroupRoot = "/sys/fs/cgroup"
)

// taskBoundProbeTimeout bounds the probe.
const taskBoundProbeTimeout = 10 * time.Second

// taskCgroupKeepAge is how old an empty cgroup must be before the sweep
// removes it: a wrapper makes its cgroup a moment before it moves in.
const taskCgroupKeepAge = time.Minute

// taskBoundOn is what bounds a run of task taskID on the machine h: a
// systemd scope when its user manager runs, else a cgroup of Delta Agent's own
// or OOM ranks (probeTaskBound), nothing with task scopes off.
func (o *Orchestrator) taskBoundOn(ctx context.Context, h *host, taskID string) taskBound {
	if systemdRun := o.taskScopeRunnerOn(ctx, h, taskID); systemdRun != "" {
		return taskBound{kind: boundSystemd, systemdRun: systemdRun}
	}
	if !o.conf().TaskScope.TaskScopeEnabled() {
		return taskBound{}
	}
	return probeTaskBound(ctx, h)
}

// taskBoundProbeScript prints what bounds a run on the machine it runs on
// when there is no systemd user manager: "cgroup <folder>" for a delegated
// cgroup v2 folder (below the mount) that runs' cgroups can be made in,
// "ranks" where processes can at least be ranked, nothing otherwise. Its
// arguments are the proc and cgroup v2 mounts.
//
// The folder is the tasks folder beside the probe's own cgroup, the
// server's or the runner's (and their panes'): moving the wrapper from
// there into a run's cgroup needs write access to the cgroup.procs of the
// two cgroups' common parent, and making it needs the folder itself, with
// the memory controller on for its children.
const taskBoundProbeScript = `proc=$1
cgroot=$2
cg=
while IFS= read -r line; do
  case "$line" in 0::/?*) cg=${line#0::};; esac
done 2>/dev/null <"$proc/self/cgroup"
if [ -n "$cg" ]; then
  up=${cg%/*}
  ctl=
  read -r ctl 2>/dev/null <"$cgroot$up/tasks/cgroup.subtree_control"
  case " $ctl " in
  *" memory "*)
    if [ -w "$cgroot$up/tasks" ] && [ -w "$cgroot$up/cgroup.procs" ]; then
      printf 'cgroup %s\n' "$up/tasks"
      exit 0
    fi;;
  esac
fi
if [ -w "$proc/self/oom_score_adj" ] && command -v awk >/dev/null 2>&1; then
  printf 'ranks\n'
fi
`

// probeTaskBound runs taskBoundProbeScript on the machine h. Linux only:
// both ways read /proc and cgroup v2.
func probeTaskBound(ctx context.Context, h *host) taskBound {
	if h.goos() != "linux" {
		return taskBound{}
	}
	out, _, err := h.run(ctx, hostCmd{
		argv:    []string{"/bin/sh", "-c", taskBoundProbeScript, "platform-task-bound", taskBoundProc, taskBoundCgroupRoot},
		timeout: taskBoundProbeTimeout,
	})
	if err != nil {
		return taskBound{}
	}
	return parseTaskBound(string(out), taskBoundCgroupRoot)
}

// parseTaskBound reads the probe's answer; root is the cgroup v2 mount.
func parseTaskBound(out, root string) taskBound {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	kind, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
	switch kind {
	case "cgroup":
		nested := path.Clean("/" + strings.TrimSpace(rest))
		if nested == "/" || strings.ContainsAny(nested, "\n'") {
			return taskBound{}
		}
		return taskBound{kind: boundCgroup, cgroupDir: path.Join(root, nested), nested: nested}
	case "ranks":
		return taskBound{kind: boundRanks}
	}
	return taskBound{}
}

// TaskBoundWithoutSystemd is what bounds a run on this machine when no
// systemd user manager can give it a scope, for delta-agent doctor: the cgroup
// v2 folder each run gets a cgroup of its own in, or ranks when the agents'
// descendants are only ranked for the OOM killer.
func TaskBoundWithoutSystemd(ctx context.Context) (cgroupDir string, ranks bool) {
	b := probeTaskBound(ctx, thisMachine)
	return b.cgroupDir, b.kind == boundRanks
}

// keeperMode is what the wrapper passes the rank keeper after its rank: the
// keeper's mode and, for Delta Agent's own cgroup, the cgroup, both decided
// by the wrapper as it runs ($keep and $cg, taskOwnWrapperScript). A
// systemd scope passes nothing. around are the programs around the agent
// (wrapped.around), which go last.
func (b taskBound) keeperMode(around ...string) string {
	mode, dir := "", ""
	switch b.kind {
	case boundCgroup:
		mode, dir = ` "$keep"`, ` "$cg"`
	case boundRanks:
		mode = " tree"
	}
	if len(around) == 0 {
		return mode + dir
	}
	if mode == "" {
		mode = " scope"
	}
	if dir == "" {
		dir = " ''"
	}
	for _, p := range around {
		dir += " " + shellQuote(p)
	}
	return mode + dir
}

// cpuQuota is a number of processors as systemd's CPUQuota= takes it, ""
// for none.
func cpuQuota(cpus string) string {
	n, err := strconv.ParseFloat(cpus, 64)
	if err != nil || n <= 0 {
		return ""
	}
	return strconv.Itoa(max(1, int(n*100))) + "%"
}

// taskCgroupCPUs is sh that caps the processors of the cgroup "$cg". One the
// machine refuses is left out.
func taskCgroupCPUs(cpus string) string {
	n, err := strconv.ParseFloat(cpus, 64)
	if err != nil || n <= 0 {
		return ""
	}
	return fmt.Sprintf("[ \"$keep\" = cgroup ] && printf '%d 100000' 2>/dev/null >\"$cg/cpu.max\"\n", max(1000, int(n*100000)))
}

// taskCgroupLimits are a cgroup's memory files and [task_scope]'s values
// for them, in bytes: memory.high, memory.max and, unless the swap limit is
// empty, memory.swap.max. The sizes are validated by config, so the bytes
// are always known; a value that is not (a config that skipped finalize)
// is left out, and the wrapper refuses a cgroup without memory.max.
func taskCgroupLimits(ts config.TaskScopeConfig) [][2]string {
	var out [][2]string
	add := func(file, size string) {
		if n, ok := config.SizeBytes(strings.TrimSpace(size)); ok {
			out = append(out, [2]string{file, strconv.FormatUint(n, 10)})
		}
	}
	add("memory.high", ts.MemoryHigh)
	add("memory.max", ts.MemoryMax)
	if strings.TrimSpace(ts.MemorySwapMax) != "" {
		add("memory.swap.max", ts.MemorySwapMax)
	}
	return out
}

// taskCgroupMake is sh that makes the cgroup "$cg" with ts's limits and
// sets $keep to cgroup, or removes it again when a limit is refused and
// leaves $keep at tree. A memory.swap.max that is not there (swap
// accounting off) is skipped; one that refuses its value is not.
func taskCgroupMake(ts config.TaskScopeConfig) string {
	limits := taskCgroupLimits(ts)
	hasMax := false
	var conds []string
	for _, l := range limits {
		write := fmt.Sprintf("printf '%%s' %s 2>/dev/null >\"$cg/%s\"", l[1], l[0])
		if l[0] == "memory.max" {
			hasMax = true
		}
		if l[0] == "memory.swap.max" {
			write = fmt.Sprintf("{ [ ! -e \"$cg/%s\" ] || %s; }", l[0], write)
		}
		conds = append(conds, write)
	}
	if !hasMax {
		// Without its hard line the cgroup would bound nothing.
		conds = []string{"false"}
	}
	var b strings.Builder
	b.WriteString("keep=tree\n")
	b.WriteString("if mkdir \"$cg\" 2>/dev/null; then\n")
	b.WriteString("  if " + strings.Join(conds, " &&\n     ") + "; then\n")
	b.WriteString("    keep=cgroup\n")
	b.WriteString("  else\n")
	b.WriteString("    rmdir \"$cg\" 2>/dev/null\n")
	b.WriteString("  fi\n")
	b.WriteString("fi\n")
	return b.String()
}

// taskOwnWrapperScript is the wrapper's POSIX sh source on a machine
// without a systemd user manager: b is a cgroup of Delta Agent's own or OOM
// ranks alone (taskBoundOn), unit the run's cgroup name, and prelude,
// target and keeper are as for taskWrapperScript (keeper started with
// b.keeperMode()).
//
// A nested call runs target in place at the descendants' rank: one under
// this run's wrapper ($DELTA_AGENT_TASK_WRAPPED names its unit) or, with a
// cgroup, any process already in a run's cgroup. Otherwise the wrapper
// makes the run's cgroup and writes its limits (taskCgroupMake), sets the
// agent's rank, starts the keeper outside the cgroup, moves itself in and
// execs target, as systemd-run --scope does. A cgroup that cannot be made,
// limited or joined is removed again and the keeper ranks by tree: the
// wrapper never fails the start. Without a keeper (one that could not be
// written) the whole tree inherits the descendants' rank.
func taskOwnWrapperScript(ts config.TaskScopeConfig, b taskBound, unit, prelude, target, keeper string) string {
	var w strings.Builder
	w.WriteString("#!/bin/sh\n")
	w.WriteString(taskScopeHeader)
	if b.kind == boundCgroup {
		w.WriteString("# Starts the agent in a cgroup of its own (no systemd here: Delta Agent makes\n")
		w.WriteString("# it) so this task, and everything it starts, is memory-bounded and is the\n")
		w.WriteString("# OOM killer's preferred victim instead of another task or the server.\n")
	} else {
		w.WriteString("# Ranks everything the agent starts above the agent, other tasks' agents\n")
		w.WriteString("# and the server for the OOM killer (no systemd or cgroup to bound it here).\n")
	}
	adj := fmt.Sprintf("printf '%%s' %d >/proc/self/oom_score_adj 2>/dev/null || true\n", ts.OOMScoreAdjust)
	if keeper == "" {
		w.WriteString(adj)
	}
	if prelude != "" {
		w.WriteString("# Runs the agent as the dedicated agent user, never as this account.\n")
		w.WriteString(prelude)
	}
	nested := func(open string) {
		w.WriteString(open)
		if keeper != "" {
			w.WriteString("    " + adj)
		}
		w.WriteString("    exec " + target + " \"$@\";;\n")
		w.WriteString("esac\n")
	}
	nested("case \"${" + taskWrappedEnv + "-}\" in\n  " + shellQuote(unit) + ")\n")
	if b.kind == boundCgroup {
		w.WriteString(taskCgroupReadSh)
		nested("case \"$cg\" in\n  *" + shellQuote(b.nested+"/delta-agent-task-") + "*.scope*)\n")
		w.WriteString("cg=" + shellQuote(path.Join(b.cgroupDir, unit)) + "\n")
		w.WriteString(taskCgroupMake(ts))
		w.WriteString(taskCgroupCPUs(b.cpus))
	}
	w.WriteString(taskWrappedEnv + "=" + shellQuote(unit) + "; export " + taskWrappedEnv + "\n")
	if keeper != "" {
		fmt.Fprintf(&w, "printf '%%s' %d >/proc/self/oom_score_adj 2>/dev/null || true\n", taskScopeAgentOOMScoreAdjust)
		start := keeper
		if b.kind == boundCgroup && prelude == "" {
			// This keeper removes the cgroup once the run has ended, so it
			// leaves the pane's process group, which the pane's hangup and
			// its later SIGTERM and SIGKILL reach. Without setsid it ends
			// with the agent and the sweep removes the cgroup.
			w.WriteString("ss=\ncommand -v setsid >/dev/null 2>&1 && ss=setsid\n")
			start = "$ss " + keeper
		}
		w.WriteString("( " + start + " & ) &\n")
		w.WriteString("wait \"$!\" 2>/dev/null || true\n")
	}
	if b.kind == boundCgroup {
		// The keeper, started before this, stays outside the cgroup. One
		// that cannot be joined goes, which tells the keeper to rank by
		// tree.
		w.WriteString("if [ \"$keep\" = cgroup ] && ! printf '%s' \"$$\" 2>/dev/null >\"$cg/cgroup.procs\"; then\n")
		w.WriteString("  rmdir \"$cg\" 2>/dev/null\n")
		w.WriteString("fi\n")
	}
	w.WriteString("exec " + target + " \"$@\"\n")
	return w.String()
}

// sweepTaskCgroupsOn removes the empty cgroups of ended runs and checks
// from the machine h's tasks folder: those a keeper did not remove (none
// was written, it ran as the agent user, which cannot remove the operator's
// cgroup, or it was killed) and a check's that was not removed after it.
// The kernel refuses to remove a cgroup that still holds a process; a
// cgroup younger than taskCgroupKeepAge is left alone, since a wrapper
// makes its cgroup a moment before it moves in.
func (o *Orchestrator) sweepTaskCgroupsOn(ctx context.Context, h *host) {
	if !o.conf().TaskScope.TaskScopeEnabled() || strings.TrimSpace(h.dataDir()) == "" {
		// Like prepareTaskScope: a config that never went through
		// config.finalize (tests build one from config.Defaults) has made
		// no cgroups.
		return
	}
	b := probeTaskBound(ctx, h)
	if b.kind != boundCgroup {
		return
	}
	entries, err := h.readDir(ctx, b.cgroupDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			return
		}
		if !e.dir || !strings.HasSuffix(e.name, ".scope") ||
			!(strings.HasPrefix(e.name, taskScopePrefix) || strings.HasPrefix(e.name, checkScopePrefix) || strings.HasPrefix(e.name, toolScopePrefix)) {
			continue
		}
		if !e.modTime.IsZero() && time.Since(e.modTime) < taskCgroupKeepAge {
			continue
		}
		// rmdir: a cgroup that still holds a process is refused (EBUSY).
		if err := h.remove(ctx, path.Join(b.cgroupDir, e.name), false); err == nil {
			o.log.Debug("removed an ended run's cgroup", "cgroup", e.name, "runner", h.runnerID())
		}
	}
}
