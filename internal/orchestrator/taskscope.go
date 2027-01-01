package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// Herdr types "<kind> <args>" into the pane's interactive shell and offers no
// way to choose that command line, so Delta Agent cannot ask it to start the
// agent through systemd-run. Instead a run gets a private bin directory with a
// wrapper named after the agent binary, and that directory is put first on the
// shell's PATH before agent.start. The wrapper starts the real binary inside a
// transient systemd scope of its own: the agent and everything it starts
// (turbo, tsc, Playwright, ffmpeg, a render) are then throttled by
// memory.high, killed inside that cgroup at memory.max, and preferred by the
// kernel OOM killer at a raised oom_score_adj. An OOM kill takes only the
// process it picked: the scope runs with OOMPolicy=continue (or on a systemd
// that knows no such property for a scope, and does the same), so the agent
// survives a killed child and reports it. The session scope that holds the
// desktop is never limited.
//
// The scope is per run, not per session: stopping one task cannot take the
// terminal with it. A host without a systemd user manager runs without a
// scope: the wrapper gives the run a cgroup of Delta Agent's own when the
// machine delegates one, else ranks its descendants for the OOM killer
// (taskcgroup.go). The start is never failed because of it.

// taskScopeOOMPolicy is the scope's OOMPolicy. It is not configurable: stop
// (systemd's default for a scope) and kill both end the agent with the child
// that was killed, which is the failure this setting exists to prevent.
const taskScopeOOMPolicy = "continue"

// taskScopeAgentOOMScoreAdjust is the rank of the agent process itself inside
// its own scope. It is deliberately below every descendant (OOMScoreAdjust,
// 500 by default): a memcg OOM weighs oom_score_adj by the scope's limit, so a
// process at 500 gets a bonus of half of memory.max, and when a killed
// allocator's pages are still charged the agent would otherwise be the largest
// remaining process at the same rank and be killed too. The value is
// not configurable: any value at or above the descendants' rank recreates the
// failure this exists to prevent.
const taskScopeAgentOOMScoreAdjust = 0

// taskScopeKeeperName is the rank keeper beside the agent wrapper. The dot
// keeps it out of the way of an agent binary on PATH.
const taskScopeKeeperName = ".oomwatch"

// taskScopeLookPath is exec.LookPath behind a variable so a test can supply
// systemd-run on a host that has no systemd user manager.
var taskScopeLookPath = exec.LookPath

// systemdRunProbeTimeout bounds each probe of systemdRunSupportOn.
const systemdRunProbeTimeout = 10 * time.Second

// taskScope is one run's wrapper directory and the transient unit it starts.
type taskScope struct {
	// Dir is put first on PATH in the pane's shell.
	Dir string
	// Unit is the transient scope's unit name (…​.scope), or the name of
	// the cgroup of Delta Agent's own the wrapper makes (taskcgroup.go).
	Unit string
	// Bound is what bounds the run: a systemd scope, Delta Agent's own
	// cgroup, OOM ranks alone, or nothing.
	Bound taskBoundKind
	// Binary is the executable name the wrapper shadows ("claude", "opencode").
	Binary string
	// Agent is the separate user the wrapper starts the agent as, or nil.
	// Unit is empty when such a wrapper runs without a systemd scope.
	Agent *agentIdentity
	// Container is the container the wrapper starts the agent in, or nil
	// (container.go). Such a run has no systemd scope: the engine bounds it.
	Container *containerLaunch
	// Box is the bubblewrap sandbox the wrapper starts the agent in, or nil
	// (sandbox_bwrap.go).
	Box *boxLaunch
}

// failClosed reports a wrapper that is the run's isolation: without it on
// PATH the agent would run as the operator, on the host. A start that
// cannot install it must fail instead.
func (s *taskScope) failClosed() bool {
	return s != nil && (s.Agent != nil || s.Container != nil || s.Box != nil)
}

// PathEnv is the PATH value for the workspace shell: the wrapper directory
// first, then the inherited PATH. Installing the same directory again from the
// pane's shell after its rc files ran is what makes the wrapper win over a
// PATH prepend such as ~/.zshrc's `export PATH=$HOME/.opencode/bin:$PATH`.
//
// Another run's wrapper directory is dropped from inherited. It gets there
// when the server itself was restarted from a task's pane (its shell has that
// run's wrapper first on PATH), and a shell that found it would start the
// other task's scope. serve already scrubs its own PATH
// (ScrubTaskScopePath); this keeps a caller's PATH honest too.
func (s *taskScope) PathEnv(inherited string) string {
	inherited = withoutTaskScopeDirs(inherited)
	if strings.TrimSpace(inherited) == "" {
		return s.Dir
	}
	return s.Dir + string(os.PathListSeparator) + inherited
}

// ScrubTaskScopePath removes run wrapper directories (…/task-scope/<task>/bin)
// from this process's PATH and returns the ones it removed. A server started
// from a task's pane (scripts/restart.sh run by an agent) inherits that run's
// wrapper directory first on PATH. Every agent binary the server then runs
// itself (`opencode api session.create`, `claude --version`, `codex
// app-server`) and every process it starts (herdr, the built-in host, the
// panes) would find the other run's wrapper instead of the agent: on 1-2 Dec
// 2026 every OpenCode run went through another task's wrapper.
// serve calls it before anything reads PATH.
func ScrubTaskScopePath() []string {
	path := os.Getenv("PATH")
	var dropped []string
	for _, dir := range filepath.SplitList(path) {
		if isTaskScopeDir(dir) {
			dropped = append(dropped, dir)
		}
	}
	if len(dropped) > 0 {
		_ = os.Setenv("PATH", withoutTaskScopeDirs(path))
	}
	return dropped
}

// PathWithoutTaskScopes is path without the wrapper directories of task
// scopes: the PATH `delta-agent service install` gives the login service, which
// a shell in a task's pane has with that run's wrapper first.
func PathWithoutTaskScopes(path string) string { return withoutTaskScopeDirs(path) }

// withoutTaskScopeDirs is a PATH value without the wrapper directories of
// task scopes (…/task-scope/<task>/bin), whichever data directory they are in.
func withoutTaskScopeDirs(path string) string {
	if path == "" {
		return path
	}
	kept := make([]string, 0, 8)
	for _, dir := range filepath.SplitList(path) {
		if isTaskScopeDir(dir) {
			continue
		}
		kept = append(kept, dir)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

// isTaskScopeDir reports whether dir is laid out like a run's wrapper
// directory: <data dir>/task-scope/<task>/bin.
func isTaskScopeDir(dir string) bool {
	if dir == "" {
		return false
	}
	clean := filepath.Clean(dir)
	return filepath.Base(clean) == "bin" && filepath.Base(filepath.Dir(filepath.Dir(clean))) == "task-scope"
}

// taskScopeHeader is the second line of every generated wrapper and keeper.
// lookAgentBinary uses it to tell a wrapper from the real agent.
const taskScopeHeader = "# Generated by Delta Agent. Do not edit; the next run replaces this file.\n"

// taskCgroupReadSh puts this process's cgroup v2 path in $cg, without its
// leading slash, using shell builtins only. A wrapper may run with a PATH
// that has no cat: one did when a doctor check ran it under a minimal PATH,
// and the failed read skipped the nested-call branch and started a keeper
// inside the run's own scope.
const taskCgroupReadSh = `cg=
while IFS= read -r line; do
  case "$line" in 0::*) cg=${line#0::}; cg=${cg#/};; esac
done 2>/dev/null </proc/self/cgroup
`

// lookAgentBinary is the real agent binary on the server's PATH, for the
// wrapper to start. A wrapper of another run is never the answer: the
// server's PATH holds one when the server was restarted from a task's pane,
// and on 1-2 Dec 2026 every OpenCode run then went through another task's
// wrapper, whose "already inside a task scope" branch ran the agent at the
// children's rank. Directories laid out like a wrapper directory
// and files that start like a generated script are skipped.
func lookAgentBinary(binary string) (string, error) {
	if strings.Contains(binary, "/") {
		return taskScopeLookPath(binary)
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || !filepath.IsAbs(dir) || isTaskScopeDir(dir) {
			continue
		}
		path := filepath.Join(dir, binary)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		if isGeneratedScript(path) {
			continue
		}
		return path, nil
	}
	return "", &exec.Error{Name: binary, Err: exec.ErrNotFound}
}

// isGeneratedScript reports whether path starts like a wrapper or keeper
// Delta Agent wrote.
func isGeneratedScript(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 128)
	n, _ := io.ReadFull(f, head)
	return generatedScriptHeader(string(head[:n]))
}

func generatedScriptHeader(head string) bool {
	return strings.HasPrefix(head, "#!/bin/sh\n"+taskScopeHeader)
}

// prepareTaskScope writes the wrapper for run and returns its scope, or nil
// when there is nothing to wrap: the scope is off, nothing bounds a run on
// the machine (not Linux, neither a systemd user manager nor a way to rank
// processes, taskBoundOn), or the agent binary is not found, and agents run
// as the server's own user. Without a systemd user manager the wrapper
// gives the run a cgroup of Delta Agent's own or OOM ranks (taskcgroup.go). Without an agent user it never fails a start: a nil
// scope means the run proceeds exactly as before. With [agent_user] set the
// wrapper is what switches users, so any failure to write it is returned and
// must fail the start rather than let the agent run as the operator.
func (o *Orchestrator) prepareTaskScope(ctx context.Context, task model.Task, run model.Run) (*taskScope, error) {
	return o.prepareTaskScopeOn(ctx, o.localHost(), task, run)
}

// prepareTaskScopeOn is prepareTaskScope on the machine h the agent runs
// on: the wrapper goes into h's data directory, around h's own agent binary
// and systemd user manager.
func (o *Orchestrator) prepareTaskScopeOn(ctx context.Context, h *host, task model.Task, run model.Run) (*taskScope, error) {
	cfg := o.conf()
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		return nil, err
	}
	fail := func(format string, args ...any) (*taskScope, error) {
		err := fmt.Errorf(format, args...)
		if id != nil {
			return nil, fmt.Errorf("agent user wrapper: %w", err)
		}
		o.log.Warn("task scope: "+err.Error(), "task", task.ID)
		return nil, nil
	}
	dataDir := h.dataDir()
	if dataDir == "" {
		// A config that never went through config.finalize has no data dir
		// (tests construct one from config.Defaults). Do not write wrappers
		// into the developer's real state directory.
		if id != nil {
			return nil, errors.New("agent user wrapper: no data directory")
		}
		return nil, nil
	}
	bound := o.taskBoundOn(ctx, h, task.ID)
	binary := o.agentBinary(run.AgentKind)
	name := filepath.Base(binary)
	if name == "" || name == "." || name == string(os.PathSeparator) {
		return fail("agent binary %q has no name", binary)
	}
	var target string
	if id != nil {
		target = agentLaunchSnippet(id, agentBinaryName(binary))
	} else {
		if bound.kind == boundNone {
			return nil, nil
		}
		real, err := h.lookAgentBinary(ctx, binary)
		if err != nil {
			// agent.start would fail on its own; leave the diagnosis to it.
			return nil, nil
		}
		target = shellQuote(real)
	}
	dir := filepath.Join(dataDir, taskScopeRootName, fsSafe(task.ID), "bin")
	if err := h.mkdirAll(ctx, dir, 0o700); err != nil {
		return fail("create wrapper directory: %v", err)
	}
	body, unit := o.boundWrapper(ctx, h, dir, task, run, wrapped{ts: cfg.TaskScope, bound: bound, id: id, target: target})
	for _, wrapperName := range agentWrapperNames(run.AgentKind, binary, h.typesKind()) {
		if err := h.writeScript(ctx, filepath.Join(dir, wrapperName), body); err != nil {
			return fail("install wrapper: %v", err)
		}
	}
	scope := &taskScope{Dir: dir, Binary: name, Agent: id, Bound: bound.kind}
	if bound.kind == boundSystemd || bound.kind == boundCgroup {
		// OOM ranks alone have no unit to name.
		scope.Unit = unit
		o.markScope(ctx, h, task.ID, unit)
	}
	return scope, nil
}

// wrapped is what a run's wrapper starts, and what bounds it.
type wrapped struct {
	ts    config.TaskScopeConfig
	bound taskBound
	// id is the agent user that target switches to, or nil.
	id *agentIdentity
	// target is the quoted command that starts the agent.
	target string
	// cpus caps the run's processors, "" for no cap.
	cpus string
	// around are the programs target puts around the agent: bubblewrap and
	// Delta Agent's own. They keep the agent's rank.
	around []string
}

// boundWrapper is the source of the wrapper in dir that runs w's target
// within what bounds a run on the machine h, and the run's unit, "" when
// nothing does. It writes the rank keeper the wrapper starts.
func (o *Orchestrator) boundWrapper(ctx context.Context, h *host, dir string, task model.Task, run model.Run, w wrapped) (body, unit string) {
	keeper := ""
	var support systemdRunSupport
	if w.bound.kind != boundNone {
		unit = taskScopeUnit(task.ID, run.ID)
		if w.bound.kind == boundSystemd {
			support = systemdRunSupportOn(ctx, h, w.bound.systemdRun)
			// The scope goes into the task slice: give it its limit for
			// all runs together, and set it again after a lift
			// (taskslice.go).
			o.applySliceLimitAt(ctx, h, task.ID)
		}
		// The rank keeper is best effort: without it the whole scope
		// inherits the descendants' rank instead of failing the run. An
		// agent-user run starts it as the agent user
		// (taskScopeKeeperCommand).
		path := filepath.Join(dir, taskScopeKeeperName)
		if err := h.writeScript(ctx, path, taskScopeKeeperScript()); err != nil {
			o.log.Warn("task scope: write OOM rank keeper", "task", task.ID, "err", err)
		} else {
			keeper = taskScopeKeeperCommand(path, unit, w.ts.OOMScoreAdjust, w.id, w.bound.keeperMode(w.around...))
		}
	}
	prelude := ""
	if w.id != nil {
		prelude = agentKeepPrelude()
	}
	switch w.bound.kind {
	case boundCgroup, boundRanks:
		w.bound.cpus = w.cpus
		body = taskOwnWrapperScript(w.ts, w.bound, unit, prelude, w.target, keeper)
	default:
		var props []string
		if quota := cpuQuota(w.cpus); quota != "" {
			props = append(props, "CPUQuota="+quota)
		}
		body = taskWrapperScript(w.ts, w.bound.systemdRun, unit,
			fmt.Sprintf("Delta Agent task %s run %s (%s)", task.ID, run.ID, run.AgentKind), prelude, w.target, keeper, support, props...)
	}
	return body, unit
}

// taskScopeRunnerOn is taskScopeRunner on the machine h: a runner's own
// systemd user manager and systemd-run.
func (o *Orchestrator) taskScopeRunnerOn(ctx context.Context, h *host, taskID string) string {
	if !h.remote() {
		return o.taskScopeRunner(taskID)
	}
	if !o.conf().TaskScope.TaskScopeEnabled() {
		return ""
	}
	systemdRun, why := hostTaskScopeRunner(ctx, h)
	if systemdRun == "" {
		o.log.Debug("task scope: "+why.Text(nil)+", running without a scope", "task", taskID, "runner", h.runnerID())
	}
	return systemdRun
}

// hostTaskScopeRunner is TaskScopeRunner on the machine h.
func hostTaskScopeRunner(ctx context.Context, h *host) (string, i18n.Message) {
	if !h.remote() {
		return TaskScopeRunner()
	}
	runtimeDir := strings.TrimSpace(h.getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return "", msgScopeNoRuntimeDir
	}
	if st, err := h.stat(ctx, filepath.Join(runtimeDir, "systemd", "private")); err != nil || !st.exists || st.mode&os.ModeSocket == 0 {
		return "", msgScopeNoUserManager
	}
	systemdRun, err := h.lookPath(ctx, "systemd-run", taskScopeLookPath)
	if err != nil {
		return "", msgScopeNoSystemdRun
	}
	return systemdRun, i18n.Message{}
}

// systemdRunSupport is what a machine's systemd-run accepts of what a scope
// is given where it can. systemd-run refuses to start anything when it is
// given a switch or property it does not know.
type systemdRunSupport struct {
	noExpand  bool // --expand-environment=no (systemdRunNoExpand)
	oomPolicy bool // OOMPolicy= on a scope (systemdRunOOMPolicy)
}

// systemdRunSupportOn probes systemdRun on the machine h. The run wrapper
// (taskWrapperScript), a check's scope (checkScopeOn) and an Agent reply
// (runClaudeTurn) build their systemd-run line from it. Distributions
// backport (Debian 12's 252 takes OOMPolicy= on a scope, which came with
// 253), so neither answer is read off the version.
func systemdRunSupportOn(ctx context.Context, h *host, systemdRun string) systemdRunSupport {
	return systemdRunSupport{
		noExpand:  systemdRunNoExpand(ctx, h, systemdRun),
		oomPolicy: systemdRunOOMPolicy(ctx, h, systemdRun),
	}
}

// writeScript installs a generated script on the machine: owner-only and
// executable, atomically (writeTaskScopeFile).
func (h *host) writeScript(ctx context.Context, path, body string) error {
	if !h.remote() {
		return writeTaskScopeFile(path, body)
	}
	return h.writeFile(ctx, path, []byte(body), 0o700)
}

// taskScopeRunner is systemd-run when runs get a transient scope (enabled,
// and a systemd user manager is running), otherwise "".
func (o *Orchestrator) taskScopeRunner(taskID string) string {
	if !o.conf().TaskScope.TaskScopeEnabled() {
		return ""
	}
	systemdRun, why := TaskScopeRunner()
	if systemdRun == "" {
		o.log.Debug("task scope: "+why.Text(nil)+", running without a scope", "task", taskID)
	}
	return systemdRun
}

// Why runs go without a scope, for TaskScopeRunner: Settings › Health
// words the reason inside its finding. XDG_RUNTIME_DIR, systemd and
// systemd-run are names.
var (
	msgScopeNoRuntimeDir = i18n.Define("server.health.security.taskScope.reason.noRuntimeDir", "no XDG_RUNTIME_DIR",
		"Settings › Health: why tasks run without memory limits. XDG_RUNTIME_DIR is an environment variable: keep it.")
	msgScopeNoUserManager = i18n.Define("server.health.security.taskScope.reason.noUserManager", "no systemd user manager",
		"Settings › Health: why tasks run without memory limits. The systemd user manager is the service manager of the server's login session.")
	msgScopeNoSystemdRun = i18n.Define("server.health.security.taskScope.reason.noSystemdRun", "systemd-run not found",
		"Settings › Health: why tasks run without memory limits. systemd-run is a program: keep its name.")
)

// TaskScopeRunner finds what gives a run its transient scope: systemd-run
// with a systemd user manager to talk to. It returns "" and the reason when
// runs would go without one. [task_scope] enabled is the caller's to check.
func TaskScopeRunner() (systemdRun string, why i18n.Message) {
	runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return "", msgScopeNoRuntimeDir
	}
	if info, err := os.Stat(filepath.Join(runtimeDir, "systemd", "private")); err != nil || info.Mode()&os.ModeSocket == 0 {
		return "", msgScopeNoUserManager
	}
	systemdRun, err := taskScopeLookPath("systemd-run")
	if err != nil {
		return "", msgScopeNoSystemdRun
	}
	return systemdRun, i18n.Message{}
}

// systemdRunNoExpand reports whether systemdRun on the machine h accepts
// --expand-environment=no: --version after it exits 0 only when the switch
// parsed. systemd 254 and later expand ${VAR}, $$ and a word that is only
// $VAR in a scope's command line (an unset lone $VAR word disappears), so
// without the switch an agent's arguments or a check's command would be
// rewritten; older systemd-run neither expands in scope mode nor knows the
// switch.
func systemdRunNoExpand(ctx context.Context, h *host, systemdRun string) bool {
	_, _, err := h.run(ctx, hostCmd{argv: []string{systemdRun, "--expand-environment=no", "--version"}, timeout: systemdRunProbeTimeout})
	return err == nil
}

// systemdRunOOMPolicy reports whether systemdRun on the machine h accepts
// OOMPolicy= on a scope. --version does not look at properties, so the probe
// starts a scope around an empty command; it takes some milliseconds and
// leaves no unit. Only an answer that names the property is a refusal
// ("Unknown assignment: OOMPolicy=continue" on Ubuntu 22.04's 249). After any
// other failure the property stays: leaving it out where systemd knows it
// would let systemd's default, stop, end the agent with a killed child.
//
// A systemd without the property needs none: it logs an OOM kill inside a
// scope and leaves the scope running (checked on 249.11), which is what
// continue asks for.
func systemdRunOOMPolicy(ctx context.Context, h *host, systemdRun string) bool {
	_, stderr, err := h.run(ctx, hostCmd{
		argv: []string{systemdRun, "--user", "--scope", "--quiet", "--collect",
			"--description", "Delta Agent systemd-run probe",
			"-p", "OOMPolicy=" + taskScopeOOMPolicy, "--", "/bin/sh", "-c", ":"},
		timeout: systemdRunProbeTimeout,
	})
	return err == nil || !strings.Contains(string(stderr), "OOMPolicy")
}

// taskScopeScript is the wrapper's POSIX sh source for a scoped run of
// binary as the server's own user, with the rank keeper at keeper.
func taskScopeScript(ts config.TaskScopeConfig, systemdRun, binary, keeper, unit, description string, support systemdRunSupport) string {
	cmd := ""
	if keeper != "" {
		cmd = taskScopeKeeperCommand(keeper, unit, ts.OOMScoreAdjust, nil, "")
	}
	return taskWrapperScript(ts, systemdRun, unit, description, "", shellQuote(binary), cmd, support)
}

// taskScopeKeeperCommand is the wrapper's command line that starts the rank
// keeper installed at path for unit, redirections included. As the server's
// own user the keeper runs directly. For an agent user it runs as that user,
// through the sudo rule that starts the agent (`delta-agent agent-user setup`
// lets the operator run any command as the agent user): this account cannot
// write the oom_score_adj of the agent user's processes, but their owner can
// raise them. The file stays owner-only in the data directory, which the
// agent user cannot read, so sudo's shell gets the script on stdin.
func taskScopeKeeperCommand(path, unit string, adj int, id *agentIdentity, mode string) string {
	args := fmt.Sprintf(" \"$$\" %s %d%s", shellQuote(unit), adj, mode)
	if id == nil {
		return shellQuote(path) + args + " </dev/null >/dev/null 2>&1"
	}
	return shellQuote(id.Sudo) + " -n -u " + shellQuote(id.Name) + " -- /bin/sh -s" + args +
		" <" + shellQuote(path) + " >/dev/null 2>&1"
}

// taskWrapperScript is the wrapper's POSIX sh source. target is the already
// quoted command that starts the agent (the real binary, or sudo to the agent
// user); prelude runs before it; keeper is the command that starts the rank
// keeper (taskScopeKeeperCommand), or "". With systemdRun empty there is no
// scope and the wrapper only runs target. The oom adjustments are written to
// /proc/self/oom_score_adj instead of passed to systemd-run: OOMScoreAdjust
// is a service property, not a scope property (systemd-run answers "Unknown
// assignment" for `--scope -p OOMScoreAdjust=`), but every process the scope
// starts inherits the value from the wrapper.
//
// OOMPolicy=continue keeps the scope, and with it the agent, running when the
// OOM killer takes one of its processes. systemd's default for a scope is
// stop: one OOM-killed child (a Whisper run, a build, a Playwright browser)
// made systemd stop the whole scope and the run ended agent_exited without a
// report. With continue only the killed process dies, at memory.max
// or in a global OOM, and the agent sees its child fail and can say so.
// support.oomPolicy leaves it out for a systemd-run that refuses it
// (systemdRunOOMPolicy).
//
// With a keeper the agent ranks below its own descendants. The wrapper's
// process becomes the agent: systemd-run --scope execs the command in place,
// so before that exec the wrapper sets the agent's own rank, starts the rank
// keeper outside the scope, and leaves the descendants to be raised by the
// keeper. A child forked from the agent inherits the agent's rank, but the
// keeper raises it within a tick; the agent pid itself is skipped, so the
// kernel's memcg OOM killer prefers any child, even a small one, over the
// agent. For an agent user the wrapper's process becomes sudo and
// the agent is sudo's child; the keeper, running as the agent user, finds it
// (taskScopeKeeperScript). Without a keeper (one that could not be written)
// the whole scope inherits the descendants' rank.
//
// support.noExpand passes --expand-environment=no, for a systemdRun that knows it
// (systemdRunNoExpand): systemd 254 and later would otherwise rewrite every
// ${VAR}, $$ and lone $VAR word in the agent's arguments, such as a custom
// agent's [agents] args or a path under a data dir whose name holds a $.
// The wrapper's own shell expands only "$@" there, which keeps
// each argument as it was given. props are properties on top of ts's.
func taskWrapperScript(ts config.TaskScopeConfig, systemdRun, unit, description, prelude, target, keeper string, support systemdRunSupport, props ...string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString(taskScopeHeader)
	if systemdRun != "" {
		b.WriteString("# Starts the agent in its own transient systemd scope so this task,\n")
		b.WriteString("# and everything it starts, is memory-bounded and is the OOM killer's\n")
		b.WriteString("# preferred victim instead of the desktop session.\n")
		if keeper == "" {
			fmt.Fprintf(&b, "printf '%%s' %d >/proc/self/oom_score_adj 2>/dev/null || true\n", ts.OOMScoreAdjust)
		}
	}
	if prelude != "" {
		b.WriteString("# Runs the agent as the dedicated agent user, never as this account.\n")
		b.WriteString(prelude)
	}
	if systemdRun == "" {
		b.WriteString("exec " + target + " \"$@\"\n")
		return b.String()
	}
	// A nested call (a subagent or an `opencode api` command run from the
	// agent's shell) is already inside the task scope. Starting a second scope
	// with the same unit name would fail; run the binary in the existing
	// cgroup instead, at the descendants' rank. The shell may be in its first
	// tick, before the keeper has raised it, so set the rank here too. Reading
	// the cgroup with builtins matters: a call with a stripped PATH has no
	// cat, and a missed nesting starts a keeper inside the scope it watches.
	b.WriteString(taskCgroupReadSh)
	b.WriteString("case \"$cg\" in\n")
	b.WriteString("  *" + ts.Slice + "/delta-agent-task-*.scope*)\n")
	if keeper != "" {
		fmt.Fprintf(&b, "    printf '%%s' %d >/proc/self/oom_score_adj 2>/dev/null || true\n", ts.OOMScoreAdjust)
	}
	b.WriteString("    exec ")
	b.WriteString(target)
	b.WriteString(" \"$@\";;\n")
	b.WriteString("esac\n")
	// The agent itself sits below everything it starts. The keeper is started
	// before systemd-run moves this process into the scope, so it stays in the
	// pane's cgroup and an OOM inside the scope cannot kill it. The extra
	// subshell detaches it and the wait reaps that subshell, not the keeper,
	// so the agent never inherits a zombie it did not create.
	if keeper != "" {
		fmt.Fprintf(&b, "printf '%%s' %d >/proc/self/oom_score_adj 2>/dev/null || true\n", taskScopeAgentOOMScoreAdjust)
		b.WriteString("( " + keeper + " & ) &\n")
		b.WriteString("wait \"$!\" 2>/dev/null || true\n")
	}
	b.WriteString("exec ")
	b.WriteString(shellQuote(systemdRun))
	b.WriteString(" --user --scope --quiet --collect")
	if support.noExpand {
		b.WriteString(" --expand-environment=no")
	}
	b.WriteString(" --slice " + shellQuote(ts.Slice))
	b.WriteString(" --unit " + shellQuote(unit))
	b.WriteString(" --description " + shellQuote(description))
	for _, prop := range append(taskScopeProperties(ts, support), props...) {
		b.WriteString(" -p " + shellQuote(prop))
	}
	b.WriteString(" -- ")
	b.WriteString(target)
	b.WriteString(" \"$@\"\n")
	return b.String()
}

// taskScopeProperties are the -p assignments of a task scope: [task_scope]'s
// memory limits, and OOMPolicy where systemd-run accepts it. A run's wrapper,
// a project check's scope (checkscope.go) and an Agent reply
// (thread_claude.go) pass the same list.
func taskScopeProperties(ts config.TaskScopeConfig, support systemdRunSupport) []string {
	props := []string{"MemoryHigh=" + ts.MemoryHigh, "MemoryMax=" + ts.MemoryMax}
	if strings.TrimSpace(ts.MemorySwapMax) != "" {
		props = append(props, "MemorySwapMax="+ts.MemorySwapMax)
	}
	if support.oomPolicy {
		props = append(props, "OOMPolicy="+taskScopeOOMPolicy)
	}
	return props
}

// taskScopeKeeperScript is the rank keeper the wrapper starts outside the
// scope. It follows the agent's pid into its cgroup, then raises every other
// process there to the descendants' rank. The agent keeps the lower rank, so
// the kernel's memcg OOM killer prefers a child: when a killed allocator's
// pages are still charged, the agent is no longer the largest remaining
// process at the same rank and survives to report the child.
//
// A direct child of the agent that runs the agent's own executable is part
// of the agent and keeps its rank too: OpenCode's TUI starts its server as
// `opencode serve --stdio`, and when a global OOM took that server at 500 on
// 2 Dec 2026 the TUI showed "Connection lost" and never exited. The
// test compares the executables (`-ef` on /proc/<pid>/exe), so a shell, a
// build or opencode-pty is raised as before, and so is the same binary run
// further down the tree (`opencode api` from the agent's shell).
//
// The loop is outside the scope on purpose: an OOM inside the scope must not
// be able to kill the process that maintains the ranking. It exits when the
// scope's cgroup is gone, when its wrapper/agent pid is gone in scope mode,
// when only the keeper and its descendants remain (so a keeper that somehow
// started inside its scope cannot hold it open), or after 60 s if the scope
// never appears; the agent then runs without a keeper, as it did before,
// instead of the start failing. A keeper that finds itself already in the
// cgroup it watches exits at once.
//
// The agent is the first process, from the wrapper's pid down through each
// one's child, that runs as the keeper's own user. As the server's user that
// is the wrapper's pid itself (systemd-run execs the agent in place). As an
// agent user (taskScopeKeeperCommand) it is sudo's child: sudo stays in the
// scope as the agent's root-owned parent, and the keeper can write neither
// sudo's rank nor anyone else's but the agent user's. A keeper that cannot
// tell the agent within 60 s skips only the wrapper's pid, the order used
// before, for that run.
//
// Without a systemd scope (taskOwnWrapperScript) the wrapper passes
// a mode after the rank. "cgroup <folder>" is Delta Agent's own cgroup: the
// keeper waits for the agent there as for a scope, ranks by tree instead
// when the folder goes first (the wrapper could not join it), and removes
// the cgroup once it is empty, which systemd would have collected. "tree"
// has no cgroup at all: the processes it ranks are the wrapper pid's
// descendants by parent pid, read with awk from /proc every 0.2 s, and it
// exits once the wrapper's pid is gone (its start time tells a reused pid).
func taskScopeKeeperScript() string {
	return taskScopeKeeperScriptAt("/proc", "/sys/fs/cgroup")
}

// taskScopeKeeperScriptAt is the keeper reading processes under procRoot and
// cgroups under cgroupRoot; a test points them at a fake tree.
func taskScopeKeeperScriptAt(procRoot, cgroupRoot string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString(taskScopeHeader)
	b.WriteString("# Keeps a task agent's descendants ranked above the agent in its scope's\n")
	b.WriteString("# OOM order. The wrapper starts this before systemd-run takes\n")
	b.WriteString("# over its process, so this loop stays outside the scope.\n")
	b.WriteString("pid=$1\n")
	b.WriteString("unit=$2\n")
	b.WriteString("adj=$3\n")
	b.WriteString("mode=${4:-scope}\n")
	b.WriteString("dir=${5-}\n")
	b.WriteString("box=${6-}\n")
	b.WriteString("launcher=${7-}\n")
	b.WriteString("proc=" + shellQuote(procRoot) + "\n")
	b.WriteString("cgroot=" + shellQuote(cgroupRoot) + "\n")
	// Ctrl-C in the pane reaches the whole foreground group, this keeper
	// included when sudo started it.
	b.WriteString("trap '' INT QUIT\n")
	fmt.Fprintf(&b, "printf '%%s' %d >\"$proc/self/oom_score_adj\" 2>/dev/null || true\n", taskScopeAgentOOMScoreAdjust)
	b.WriteString(taskScopeKeeperBody)
	return b.String()
}

// taskScopeKeeperBody is the keeper after its arguments and roots.
const taskScopeKeeperBody = `# euid PID: the process's effective uid in $u, empty when it is gone.
euid() {
  u=
  while read -r key real u rest; do
    [ "$key" = Uid: ] && return 0
  done 2>/dev/null <"$proc/$1/status"
  u=
}
# parent PID: the process's parent pid in $pp, empty when it is gone. The
# command name in the stat line may hold spaces and ") ": cut at the last.
parent() {
  pp=
  IFS= read -r pp 2>/dev/null <"$proc/$1/stat"
  pp=${pp##*") "}
  pp=${pp#* }
  pp=${pp%% *}
}
# started PID: the process's start time in $st, empty when it is gone.
started() {
  st=
  IFS= read -r st 2>/dev/null <"$proc/$1/stat"
  [ -n "$st" ] || return 0
  st=${st##*") "}
  set -f
  set -- $st
  set +f
  st=${20-}
}
# The pids below PID by parent pid, one read of every /proc/<pid>/stat
# (getline: a process gone meanwhile is skipped, never an error).
below='BEGIN {
  for (i = 1; i < ARGC; i++) {
    if ((getline line < ARGV[i]) <= 0) continue
    close(ARGV[i])
    p = line
    sub(/ .*/, "", p)
    sub(/.*\) /, "", line)
    split(line, f, " ")
    up[p] = f[2]
  }
  in_[root] = 1
  do {
    more = 0
    for (p in up) if (!(p in in_) && (up[p] in in_)) { in_[p] = 1; more = 1 }
  } while (more)
  for (p in in_) if (p != root) print p
  exit
}'
# around PID: the process is part of what a bubblewrap sandbox puts around the
# agent: bubblewrap, or Delta Agent's own program before it becomes the agent.
around() {
  [ -n "$box" ] || return 1
  [ "$proc/$1/exe" -ef "$box" ] || [ "$proc/$1/exe" -ef "$launcher" ]
}
# members: the processes to rank in $list: the scope's cgroup.procs, or in
# tree mode the wrapper pid's descendants.
members() {
  list=
  if [ "$mode" = tree ]; then
    list=$(awk -v root="$pid" "$below" "$proc"/[0-9]*/stat 2>/dev/null)
    return 0
  fi
  while IFS= read -r p; do
    list="$list $p"
  done 2>/dev/null <"$procs"
}
# mine PID: the process is the keeper or one of its descendants.
mine() {
  q=$1
  while [ -n "$q" ]; do
    [ "$q" = "$$" ] && return 0
    parent "$q"
    q=$pp
  done
  return 1
}
# other: the cgroup holds a process besides the keeper and its descendants.
other() {
  for p in $list; do
    mine "$p" || return 0
  done
  return 1
}
# watched: the wrapper/agent process is still the one this keeper started
# for (its pid was not reused).
watched() {
  started "$pid"
  [ -n "$st" ] && [ "$st" = "$start" ]
}
# alive: there is still something to rank, and the keeper is not itself what
# keeps the cgroup alive. In scope mode it ends with the agent; in cgroup
# mode it stays long enough to remove the empty cgroup. A keeper that finds
# only itself and its children in the cgroup exits, so it can never hold a
# scope open.
alive() {
  if [ "$mode" = tree ]; then
    watched
    return
  fi
  [ -r "$procs" ] || return 1
  if [ "$mode" = scope ] && ! watched; then
    return 1
  fi
  members
  if [ "$mode" = cgroup ] && [ -z "$list" ]; then
    return 0
  fi
  other
}
# Wait for systemd-run, or the wrapper, to move the agent into its cgroup.
scope=
procs=
started "$pid"
start=$st
[ -n "$start" ] || exit 0
if [ "$mode" != tree ]; then
  i=0
  while [ "$i" -lt 600 ] && watched; do
    cg=
    while IFS= read -r line; do
      case "$line" in 0::*) cg=${line#0::}; cg=${cg#/};; esac
    done 2>/dev/null <"$proc/$pid/cgroup"
    case "/$cg" in */"$unit") scope="$cgroot/$cg"; break;; esac
    # Delta Agent's own cgroup that the wrapper could not join is gone.
    [ "$mode" = cgroup ] && [ ! -d "$dir" ] && break
    i=$((i + 1))
    sleep 0.1
  done
  if [ -n "$scope" ]; then
    # The keeper must stay outside the scope it watches: inside, its own
    # process would keep the scope alive forever.
    self=
    while IFS= read -r line; do
      case "$line" in 0::*) self=${line#0::}; self=${self#/};; esac
    done 2>/dev/null <"$proc/self/cgroup"
    if [ -n "$self" ] && [ "$scope" = "$cgroot/$self" ]; then
      exit 0
    fi
    procs=$scope/cgroup.procs
  elif [ "$mode" = cgroup ]; then
    mode=tree
  else
    exit 0
  fi
fi
tick=0.1
if [ "$mode" = tree ]; then
  tick=0.2
fi
# Find the agent: from $pid down through each one's child, the first process
# that runs as this keeper's user. $pid itself as the server's user; sudo's
# child as an agent user. In a bubblewrap sandbox it is the first that is not
# bubblewrap's own: those on the way keep their rank.
euid self
me=$u
agent=
skip=
i=0
while [ -z "$agent" ] && [ -n "$me" ] && [ "$i" -lt 600 ] && alive; do
  members
  cur=$pid
  skip=" "
  while [ -n "$cur" ]; do
    euid "$cur"
    if [ "$u" = "$me" ] && ! around "$cur"; then agent=$cur; break; fi
    skip="$skip$cur "
    next=
    for p in $list; do
      parent "$p"
      if [ "$pp" = "$cur" ]; then next=$p; break; fi
    done
    cur=$next
  done
  [ -n "$agent" ] && break
  i=$((i + 1))
  sleep "$tick"
done
# own PID: the process is part of the agent itself, a direct child of the
# agent that runs the agent's own executable, such as OpenCode's
# 'opencode serve' backend. It keeps the agent's rank: without it the agent
# cannot go on, and its TUI waits for it forever. So does the relay of a
# bubblewrap sandbox, the agent's only way to its model.
own() {
  [ -n "$agent" ] || return 1
  parent "$1"
  [ "$pp" = "$agent" ] || return 1
  [ "$proc/$1/exe" -ef "$proc/$agent/exe" ] && return 0
  [ -n "$launcher" ] && [ "$proc/$1/exe" -ef "$launcher" ]
}
empty=0
while alive; do
  members
  if [ "$mode" = cgroup ] && [ -z "$list" ]; then
    # Everything in Delta Agent's own cgroup has ended: remove it, as systemd
    # collects a scope. A process that ended but is not reaped yet still
    # holds it for a moment, so try for a few seconds. An agent user's
    # keeper cannot remove it at all; the sweep does.
    if rmdir "$scope" 2>/dev/null || [ ! -d "$scope" ] || [ "$empty" -ge 50 ]; then
      exit 0
    fi
    empty=$((empty + 1))
    sleep "$tick"
    continue
  fi
  empty=0
  for p in $list; do
    [ -n "$box" ] && case "$skip" in *" $p "*) continue;; esac
    [ "$p" = "$pid" ] || [ "$p" = "$agent" ] || own "$p" || printf '%s' "$adj" 2>/dev/null >"$proc/$p/oom_score_adj"
  done
  sleep "$tick"
done
`

// writeTaskScopeFile installs a generated script atomically: a shell may
// already be executing the old copy when a retry replaces it, and it must
// never read half a file.
func writeTaskScopeFile(path, body string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o700); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// taskScopePathLine makes dir the first PATH entry in the pane's shell, after
// the shell's rc files have had their chance to move it. hash -r drops the
// command paths (zsh and bash remember the real binary from rc-time lookups).
func taskScopePathLine(shell, dir string) string {
	quoted := shellQuote(dir)
	switch shell {
	case "bash", "zsh", "sh", "dash", "ksh", "mksh", "yash":
		return " export PATH=" + quoted + ":\"$PATH\"; hash -r 2>/dev/null"
	case "fish":
		return " set -gx PATH " + quoted + " $PATH"
	case "csh", "tcsh":
		return " setenv PATH " + quoted + ":$PATH; rehash"
	}
	return ""
}

// installTaskScopePath puts the wrapper directory first on the pane shell's
// PATH. When herdr cannot name the shell, the PATH from workspace.create still
// applies; a rc file that prepends the real binary's directory wins, so a
// scoped run continues without a scope. The error lets an agent-user run,
// where the wrapper is the user switch, fail instead.
func (o *Orchestrator) installTaskScopePath(ctx context.Context, taskID, paneID, dir string) error {
	shell, ok := o.paneShell(ctx, paneID)
	if !ok {
		o.log.Warn("task scope: pane shell unknown, PATH not refreshed", "task", taskID, "pane", paneID)
		return errors.New("pane shell unknown, PATH not refreshed")
	}
	line := taskScopePathLine(shell, dir)
	if line == "" {
		o.log.Warn("task scope: unsupported shell, PATH not refreshed", "task", taskID, "shell", shell)
		return fmt.Errorf("unsupported shell %q, PATH not refreshed", shell)
	}
	if err := o.client().PaneRun(ctx, paneID, line); err != nil {
		o.log.Warn("task scope: set PATH", "task", taskID, "pane", paneID, "err", err)
		return fmt.Errorf("set PATH: %w", err)
	}
	return nil
}

// taskScopePrefix starts every run's scope name.
const taskScopePrefix = "delta-agent-task-"

// taskScopeUnit names the transient scope. The run id makes it unique even
// when a task retries or resumes into a second run while a stale scope is
// still being collected. Shared with whatever reads the scope for evidence.
func taskScopeUnit(taskID, runID string) string {
	return taskScopePrefix + unitSafe(taskID) + "-" + unitSafe(runID) + ".scope"
}

// unitSafe keeps a systemd unit-name character set: letters, digits, ':', '_',
// '.', '-' and '\\'. Identifiers generated by Delta Agent already fit; the
// replacement is for ids read back from an old database.
func unitSafe(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ':' || r == '_' || r == '.' || r == '-' || r == '\\':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "unknown"
	}
	return out
}

// herdrCanonicalExecutables are the herdr 0.9.5 agent kinds whose canonical
// executable is not the kind itself. A newer herdr may add kinds; a custom
// agent whose binary is the canonical executable still works under its
// basename, and one whose binary differs is shadowed through its kind when
// herdr types the kind.
var herdrCanonicalExecutables = map[string]string{
	"cursor": "cursor-agent",
	"kiro":   "kiro-cli",
}

// agentWrapperNames are the executable names a run's wrapper shadows: the
// configured binary's basename, which the built-in host types (the wrapper
// name), and, when the machine's runtime types the kind (herdr), the kind and
// herdr's canonical executable for it. Herdr types the kind's canonical
// executable: the kind for most supported agents, cursor-agent for cursor and
// kiro-cli for kiro. Shadowing all of them lets either runtime reach the
// configured binary inside the wrapper.
func agentWrapperNames(kind, binary string, kindTyped bool) []string {
	name := filepath.Base(binary)
	names := []string{name}
	if !kindTyped {
		return names
	}
	add := func(candidate string) {
		if candidate == "" || candidate == "." || candidate == ".." || strings.ContainsAny(candidate, "/\\\x00") {
			return
		}
		for _, existing := range names {
			if existing == candidate {
				return
			}
		}
		names = append(names, candidate)
	}
	add(kind)
	add(herdrCanonicalExecutables[kind])
	return names
}

// fsSafe keeps one path element from an id: no separators and no traversal.
func fsSafe(s string) string {
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '_' || r == '-' || r == '.':
			return r
		default:
			return '-'
		}
	}, s)
	out = strings.Trim(out, ".")
	if out == "" {
		return "unknown"
	}
	return out
}

// shellQuote wraps s in single quotes for POSIX sh and fish. The embedded
// quote is the usual '\” dance, so a path with a space or quote stays one
// argument.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
