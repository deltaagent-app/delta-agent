package checkrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Process is how one check's process starts and stops, on any machine: sh -c
// in the checkout as this process's user (Run), or what a caller prepared
// around the command: the engine's client running it in a one-shot
// container, sudo running it as the agent user, either of the last two in a
// transient systemd scope (internal/orchestrator's checkexec.go builds them
// for the server's own checks, and for a runner's, which the runner runs
// with RunProcess).
type Process struct {
	// Argv is the program and its arguments, Env its whole environment (nil
	// is an empty one, never this process's) and Cwd its working directory
	// (empty: this process's).
	Argv []string
	Env  []string
	Cwd  string
	// Cleanup, when set, runs once the process has ended, however it ended.
	// A check in a container removes its container there: killing the
	// engine's client does not stop the container it started.
	Cleanup func()
	// Note, when set, is asked once the process has ended, before Cleanup, for
	// what goes below its output: the hosts a sandbox refused it.
	Note func() string
	// Signal, when set, replaces signalling the process group: it sends
	// SIGTERM, or SIGKILL when kill is set, to everything the check started
	// as pid (which leads its process group). exited says pid has ended and
	// been reaped: only what is left of its group, and what an earlier call
	// found, is signalled. A check run as the agent user needs it
	// (AgentStop), because this process's user cannot signal that account's
	// processes.
	Signal func(pid int, kill, exited bool) error
	// Session starts the process in a session of its own, with no
	// controlling terminal, instead of only a process group of its own
	// (SetSession). A check run as the agent user needs it.
	Session bool
	// ScopeUnit is the transient scope Argv starts the check in, or "". Its
	// first process reports the scope's cgroup on fd 3, and a SIGKILL goes
	// to that cgroup's cgroup.kill first.
	ScopeUnit string
	// ScopeRemove says the scope is a cgroup of Delta Agent's own, which no
	// systemd collects (a machine without a systemd user manager): once the
	// check has ended and the cgroup is empty, it is removed.
	ScopeRemove bool
	// CgroupRoot is the cgroup v2 mount the reported cgroup is under; empty
	// is DefaultCgroupRoot. A test points it at a fake tree.
	CgroupRoot string
	// KillWait bounds how long a killed check is waited for after its
	// SIGKILL; zero is the default (WaitDelay and 5 s more).
	KillWait time.Duration
}

// RunProcess runs p with stdin closed and stdout and stderr combined into a
// bounded tail of maxOutput bytes, in a process group (or session) of its
// own. The group is terminated (SIGTERM, then SIGKILL after KillGrace) on
// timeout or when ctx ends, and killed after a normal exit so a check never
// leaves background processes behind; p.Signal, when set, does the
// signalling. In a scope (p.ScopeUnit) the SIGKILL, and the kill after a
// normal exit, go to the scope's cgroup.kill first, which reaches every
// process in it. p.Cleanup runs after that. An ended ctx yields status
// cancelled; the caller decides the reason. A check that does not end within
// p.KillWait of its SIGKILL is given up on, and the reason says so.
func RunProcess(ctx context.Context, p Process, timeout time.Duration, maxOutput int) Result {
	if p.Cleanup != nil {
		defer p.Cleanup()
	}
	start := time.Now()
	if ctx.Err() != nil {
		return Result{Status: model.CheckCancelled}
	}
	if len(p.Argv) == 0 || p.Argv[0] == "" {
		return Result{Status: model.CheckError, Reason: "start: no command"}
	}
	out := NewTailBuffer(max(maxOutput, 1))
	cmd := exec.Command(p.Argv[0], p.Argv[1:]...)
	cmd.Dir = p.Cwd
	cmd.Env = append([]string{}, p.Env...)
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.WaitDelay = WaitDelay
	if p.Session {
		SetSession(cmd)
	} else {
		SetProcessGroup(cmd)
	}
	var report *os.File
	if p.ScopeUnit != "" {
		// The scope's first process writes its cgroup to fd 3.
		r, w, err := os.Pipe()
		if err != nil {
			return Result{Status: model.CheckError, Reason: "start: " + err.Error(), Duration: time.Since(start)}
		}
		defer r.Close()
		report = r
		cmd.ExtraFiles = []*os.File{w}
	}
	err := cmd.Start()
	for _, f := range cmd.ExtraFiles {
		// Only the child holds the write end now: the report ends when it
		// closes fd 3 or exits.
		_ = f.Close()
	}
	if err != nil {
		return Result{Status: model.CheckError, Reason: "start: " + err.Error(), Duration: time.Since(start)}
	}
	var scope *scopeWatch
	if report != nil {
		scope = watchScope(p.ScopeUnit, report, p.CgroupRoot)
	}
	signal := func(kill, exited bool) error {
		var scopeErr error
		if kill && scope != nil {
			if exited {
				scope.reported(ScopeReportWait)
			}
			handled, err := scope.killAll()
			if handled && p.Signal != nil {
				// The agent user's processes cannot leave the scope: moving
				// one needs write access to cgroups this process's user
				// owns, and sudo's pam_systemd starts no session for a
				// process already in a user slice (as for a run's agent).
				return nil
			}
			scopeErr = err
		}
		if p.Signal != nil {
			return errors.Join(scopeErr, p.Signal(cmd.Process.Pid, kill, exited))
		}
		// This user's own processes can move to another cgroup of the user
		// manager, so the group is killed as well; it costs one syscall.
		SignalGroup(cmd, kill)
		return scopeErr
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	killWait := p.KillWait
	if killWait <= 0 {
		killWait = defaultKillWait
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var (
		waitErr error
		stuck   error
		stopped string
	)
	select {
	case waitErr = <-waitCh:
		// A normal exit can still leave background children in the group.
		_ = signal(true, true)
	case <-timer.C:
		stopped = "timeout"
		waitErr, stuck = stopProcess(waitCh, signal, killWait)
	case <-ctx.Done():
		stopped = "cancel"
		waitErr, stuck = stopProcess(waitCh, signal, killWait)
	}
	if scope != nil && p.ScopeRemove && stuck == nil {
		scope.remove(ScopeRemoveWait)
	}
	res := Result{Duration: time.Since(start)}
	res.Output, res.Truncated = out.Result()
	if p.Note != nil {
		if note := p.Note(); note != "" {
			res.Output = strings.TrimLeft(strings.TrimRight(res.Output, "\n")+"\n\n"+note+"\n", "\n")
		}
	}
	// A check given up on (stuck) has not been reaped: Wait still runs and
	// writes ProcessState once the process ends.
	if stuck == nil && cmd.ProcessState != nil {
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			res.ExitCode = &code
		}
	}
	switch {
	case stopped == "timeout":
		res.Status = model.CheckTimeout
		res.Reason = fmt.Sprintf("timed out after %s", timeout)
	case stopped == "cancel":
		res.Status = model.CheckCancelled
	case res.ExitCode != nil && *res.ExitCode == 0:
		res.Status = model.CheckPassed
	case res.ExitCode != nil:
		res.Status = model.CheckFailed
	default:
		res.Status = model.CheckError
		res.Reason = "the command did not exit normally"
		if waitErr != nil && !errors.Is(waitErr, exec.ErrWaitDelay) {
			res.Reason = waitErr.Error()
		}
	}
	if stuck != nil {
		// A cancelled check's reason is its caller's, which this note
		// follows.
		note := "the check could not be stopped and may still be running: " + stuck.Error()
		if res.Reason != "" {
			note = res.Reason + "; " + note
		}
		res.Reason = note
	}
	return res
}

// stopProcess terminates the check through signal and waits for it:
// SIGTERM, then SIGKILL after KillGrace. It stops waiting killWait after the
// SIGKILL and then returns why the check did not end as stuck.
func stopProcess(waitCh <-chan error, signal func(kill, exited bool) error, killWait time.Duration) (waitErr, stuck error) {
	termErr := signal(false, false)
	select {
	case err := <-waitCh:
		_ = signal(true, true)
		return err, nil
	case <-time.After(KillGrace):
	}
	killErr := signal(true, false)
	select {
	case err := <-waitCh:
		return err, nil
	case <-time.After(killWait):
	}
	switch {
	case killErr != nil:
		return nil, killErr
	case termErr != nil:
		return nil, termErr
	}
	return nil, fmt.Errorf("its process did not exit within %s of SIGKILL", killWait)
}
