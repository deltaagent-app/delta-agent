package scratchpad

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Agent is the separate account an agent ran as ([agent_user]), whose
// owner-only /tmp/claude-<uid> tree only that account can audit and clean.
type Agent struct {
	Name string
	UID  int
	// Sudo is the sudo binary that runs Executable as the account, through
	// the rule the agent launch uses.
	Sudo string
	// Executable is the Delta Agent binary the account runs (`platform
	// scratchpad-clean`), its links resolved. The account must be able to
	// reach it.
	Executable string
}

// AgentRun runs `<Executable> scratchpad-clean` as the account with payload
// on its stdin and returns its stdout.
type AgentRun func(ctx context.Context, a Agent, payload []byte) ([]byte, error)

// agentWaitDelay bounds how long a cancelled agent-side cleaner may take to
// exit after SIGTERM.
const agentWaitDelay = 5 * time.Second

// CleanAsAgent cleans one session's scratchpad in a's tree: the reference
// scan of req.RepoPath here, the audit and removal by a itself through run.
// Every outcome, a failure to reach the account included, is a Result.
func CleanAsAgent(ctx context.Context, a Agent, req Request, run AgentRun) Result {
	dir, err := Cleaner{TempRoot: "/tmp", UID: a.UID}.Directory(req.Workdir, req.SessionID)
	if err != nil {
		return Result{Path: dir, Status: StatusError, Err: err}
	}
	fail := func(err error) Result {
		return Result{Path: dir, Status: StatusError, Err: err}
	}
	remote := RemoteRequest{
		Workdir: req.Workdir, SessionID: req.SessionID, FirstRunAt: req.FirstRunAt, Path: dir,
	}
	if req.RepoPath != "" {
		referenced, err := HasReference(ctx, req.RepoPath, dir)
		if err != nil {
			remote.ReferenceError = err.Error()
		}
		remote.Referenced = referenced
	}
	payload, err := json.Marshal(remote)
	if err != nil {
		return fail(err)
	}
	out, err := run(ctx, a, payload)
	if err != nil {
		return fail(err)
	}
	result, err := DecodeRemoteResult(out)
	if err != nil {
		return fail(err)
	}
	if result.Path != "" && result.Path != dir {
		return fail(fmt.Errorf("agent-side cleanup reported %s, expected %s", result.Path, dir))
	}
	result.Path = dir
	return result
}

// RunAsAgent runs `<Executable> scratchpad-clean` as the account through
// `sudo -n -u`. sudo keeps the caller's working directory, which the agent
// usually cannot enter, so the child starts from /.
func RunAsAgent(ctx context.Context, a Agent, payload []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, a.Sudo, "-n", "-u", a.Name, "--",
		"/bin/sh", "-c", `cd / && exec "$0" "$@"`, a.Executable, "scratchpad-clean")
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// sudo relays SIGTERM to the child, which then stops between checks;
	// SIGKILL would orphan it.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = agentWaitDelay
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 500 {
			msg = msg[:500] + "…"
		}
		return nil, fmt.Errorf("agent user %s: run %s scratchpad-clean: %v: %s", a.Name, a.Executable, err, msg)
	}
	return stdout.Bytes(), nil
}
