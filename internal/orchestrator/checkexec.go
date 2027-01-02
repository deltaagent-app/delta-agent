package orchestrator

import (
	"context"
	"regexp"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

const (
	// checkKillGrace is how long a terminated check's process group gets to
	// exit after SIGTERM before it is killed.
	checkKillGrace = checkrun.KillGrace
	// checkWaitDelay bounds how long Wait waits for output pipes a stray
	// background process keeps open after the command itself exited.
	checkWaitDelay = checkrun.WaitDelay
)

// checkKillWait bounds how long a killed check is waited for. SIGKILL to the
// server's own process group always lands; a check run as the agent user is
// killed through sudo (checkagent.go), which can fail. A test shortens it.
var checkKillWait = checkWaitDelay + 5*time.Second

// checkResult is the outcome of one command execution.
type checkResult struct {
	status    model.CheckRunStatus
	exitCode  *int
	output    string
	truncated bool
	reason    string
	duration  time.Duration
	// commit and tree are what it ran on: model.CheckRun's Commit and Tree.
	commit, tree string
}

var fullCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// knownTree drops what a runner reports about the folder unless it is a whole
// commit in a state this build knows: the result is about no commit then.
func (r checkResult) knownTree() checkResult {
	switch r.tree {
	case model.TreeClean, model.TreeDirty, model.TreeMoved:
	default:
		r.tree = ""
	}
	if !fullCommit.MatchString(r.commit) {
		r.commit, r.tree = "", ""
	}
	return r
}

// checkProcess is how one check's process starts: on the host, sh -c as
// the server's user (hostCheckProcess); with [container] on, the engine's
// client running the command in a one-shot container (checkcontainer.go);
// with [agent_user] set, sudo running it as the agent user (checkagent.go).
// A host or agent-user check runs in a transient systemd scope of its own
// when task scopes are on (checkscope.go).
type checkProcess struct {
	// argv is the program and its arguments, env its whole environment and
	// cwd its working directory (empty: the server's).
	argv []string
	env  []string
	cwd  string
	// cleanup, when set, runs once the process has ended, however it ended.
	// A check in a container removes its container there: killing the
	// engine's client does not stop the container it started.
	cleanup func()
	// signal, when set, replaces the server signalling the process group:
	// it sends SIGTERM, or SIGKILL when kill is set, to everything the check
	// started as pid (which leads its process group). exited says pid has
	// ended and been reaped: only what is left of its group, and what an
	// earlier call found, is signalled. A check run as the agent user needs
	// it, because the server's user cannot signal that account's processes.
	signal func(pid int, kill, exited bool) error
	// session starts the process in a session of its own, with no
	// controlling terminal, instead of only a process group of its own
	// (checkrun.SetSession). A check run as the agent user needs it.
	session bool
	// scopeUnit is the transient scope argv starts the check in
	// (scopeCheck), or "". Its first process reports the scope's cgroup on
	// fd 3, and a SIGKILL goes to that cgroup's cgroup.kill first.
	scopeUnit string
	// scopeRemove says the scope is a cgroup of Delta Agent's own, removed
	// once the check has ended (checkCgroupPrelude).
	scopeRemove bool
	// limits, when set, bound the check's scope in place of [task_scope]'s: a
	// sandboxed run's recipe has its own.
	limits *model.SandboxLimits
	// note, when set, is what goes below the output once it has ended.
	note func() string
}

// hostCheckProcess runs command with sh -c in dir, as the server's user.
func hostCheckProcess(dir, command string) checkProcess {
	return checkProcess{argv: []string{"sh", "-c", command}, env: checkEnv(), cwd: dir}
}

// checkDirResult is the result of a check whose working directory is
// missing: no command runs, on the host or in a container.
func checkDirResult(dir string) (checkResult, bool) {
	res, bad := checkrun.DirResult(dir)
	return checkResult{status: res.Status, reason: res.Reason}, bad
}

// runCheck runs one queued check where the task's agent runs: on its remote
// runner (runnerID) as the runner's user (runRunnerCheck); in a one-shot
// container like the task's when [container] is on (containerCheckProcess),
// in the sandbox of its run when that had one (sandbox_check.go), as the agent user
// when [agent_user] is set (agentCheckProcess), else with
// sh -c on the host as the server's user. A check that cannot start in its
// container or as the agent user fails with the reason; it never runs as
// the server's user instead. A host or agent-user check runs in a systemd
// scope with [task_scope]'s limits when a run would (scopeCheck). The folder
// is read right before and right after it, which says what the result is about.
func (o *Orchestrator) runCheck(ctx context.Context, runnerID string, row model.CheckRun, timeout time.Duration) checkResult {
	if runnerID != "" {
		return o.runRunnerCheck(ctx, runnerID, row, timeout)
	}
	if res, bad := checkDirResult(row.Dir); bad {
		return res
	}
	ranOn := worktree.WatchTree(ctx, row.Dir)
	res := o.runCheckHere(ctx, row, timeout)
	res.commit, res.tree = ranOn(ctx)
	return res
}

// runCheckHere is runCheck for a check on this machine, in a folder that is
// there.
func (o *Orchestrator) runCheckHere(ctx context.Context, row model.CheckRun, timeout time.Duration) checkResult {
	run, err := o.sandboxedCheckRun(ctx, row)
	switch {
	case ctx.Err() != nil:
		return checkResult{status: model.CheckCancelled}
	case err != nil:
		return checkResult{status: model.CheckError, reason: err.Error()}
	case run != nil:
		// What the run kept from the host, its checks do too.
		return runIsolatedCheck(ctx, timeout, sandboxCheckWhere, sandboxCheckNever,
			func(ctx context.Context) (checkProcess, error) {
				if o.containerEnabled() {
					return o.sandboxCheckContainer(ctx, row, *run)
				}
				return o.sandboxCheckBox(ctx, row, *run)
			})
	}
	if o.containerEnabled() {
		return runIsolatedCheck(ctx, timeout, "in a container",
			"with [container] on, checks never run on the host",
			func(ctx context.Context) (checkProcess, error) { return o.containerCheckProcess(ctx, row) })
	}
	if !o.conf().AgentUser.Enabled() {
		return runCheckProcess(ctx, o.scopeCheck(ctx, row, hostCheckProcess(row.Dir, row.Command)), timeout)
	}
	return runIsolatedCheck(ctx, timeout, "as the agent user",
		"with [agent_user] set, checks never run as the server's user",
		func(ctx context.Context) (checkProcess, error) {
			p, err := o.agentCheckProcess(ctx, row)
			if err != nil {
				return p, err
			}
			return o.scopeCheck(ctx, row, p), nil
		})
}

// runIsolatedCheck prepares a check's process with prepare and runs it. A
// preparation that fails is the check's error, saying where it could not
// start (where) and that it does not run elsewhere (never).
func runIsolatedCheck(ctx context.Context, timeout time.Duration, where, never string,
	prepare func(context.Context) (checkProcess, error)) checkResult {
	if ctx.Err() != nil {
		return checkResult{status: model.CheckCancelled}
	}
	start := time.Now()
	p, err := prepare(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return checkResult{status: model.CheckCancelled, duration: time.Since(start)}
		}
		return checkResult{status: model.CheckError, duration: time.Since(start),
			reason: "cannot start " + where + ": " + err.Error() + " (" + never + ")"}
	}
	return runCheckProcess(ctx, p, timeout)
}

// runCheckProcess runs p on this machine with checkrun.RunProcess: in its
// own process group (or session), with stdin closed and stdout/stderr
// combined into a bounded tail. The group is terminated (SIGTERM, then
// SIGKILL after checkKillGrace) on timeout or when ctx is cancelled, and
// killed after a normal exit so a check never leaves background processes
// behind; p.signal, when set, does the signalling. In a scope (p.scopeUnit)
// the SIGKILL, and the kill after a normal exit, go to the scope's
// cgroup.kill first, which reaches every process in it. p.cleanup runs after
// that. A cancelled ctx yields status cancelled; the caller decides the
// reason. A check that does not end within checkKillWait of its SIGKILL is
// given up on, and the reason says so.
func runCheckProcess(ctx context.Context, p checkProcess, timeout time.Duration) checkResult {
	return checkResultOf(checkrun.RunProcess(ctx, checkrun.Process{
		Argv: p.argv, Env: p.env, Cwd: p.cwd, Cleanup: p.cleanup, Note: p.note, Signal: p.signal,
		Session: p.session, ScopeUnit: p.scopeUnit, ScopeRemove: p.scopeRemove, CgroupRoot: checkCgroupRoot,
		KillWait: checkKillWait,
	}, timeout, maxCheckOutput))
}

// checkResultOf is a checkrun result as the server records it.
func checkResultOf(res checkrun.Result) checkResult {
	return checkResult{status: res.Status, exitCode: res.ExitCode, output: res.Output,
		truncated: res.Truncated, reason: res.Reason, duration: res.Duration}
}

// checkEnv is the environment a check runs with: the server's own, without
// Delta Agent's API token. A check is operator configuration, but its command
// may run code from the task's working directory, which an agent wrote.
func checkEnv() []string { return checkrun.Environ(envPlatformToken) }
