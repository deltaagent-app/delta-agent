package orchestrator

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/scratchpad"
)

// With [agent_user] set, Claude runs as the agent account and keeps its
// session scratchpad in that account's owner-only /tmp/claude-<agent uid>
// tree. The server can neither see into that tree nor read the agent's
// processes' open files, so it cannot judge or remove such a scratchpad
// itself. It scans the project for references (the agent cannot read the
// checkout), then runs `delta-agent scratchpad-clean` as the agent through the
// sudo rule the agent launch already uses; that child keeps every other
// check of the local cleaner: no links, no live process using the session.

// scratchpadExecutable is the binary the agent user runs; a seam for tests.
var scratchpadExecutable = os.Executable

// scratchpadAgentRun starts the agent-side cleaner and returns its stdout; a
// seam for tests.
var scratchpadAgentRun = runScratchpadAgent

// scratchpadCleaner is the cleaner for a terminal task's Claude sessions.
// Without an agent user it is the local cleaner. With one it tries the
// server's own tree first, which holds the scratchpads of runs from before
// the agent user was set, and the agent's tree when that reports missing.
func (o *Orchestrator) scratchpadCleaner() func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
	if o.scratchpadClean != nil {
		return o.scratchpadClean
	}
	local := scratchpad.DefaultCleaner().Clean
	if !o.conf().AgentUser.Enabled() {
		return local
	}
	id, idErr := o.agentUser()
	return func(ctx context.Context, req scratchpad.Request) (scratchpad.Result, error) {
		result, err := local(ctx, req)
		if err != nil || result.Status != scratchpad.StatusMissing {
			return result, err
		}
		if idErr != nil {
			return scratchpad.Result{Status: scratchpad.StatusError, Err: idErr}, nil
		}
		return cleanAgentScratchpad(ctx, id, req), nil
	}
}

// cleanAgentScratchpad cleans one session's scratchpad in the agent user's
// tree. Every outcome, including a failure to reach the agent, is a Result.
func cleanAgentScratchpad(ctx context.Context, id *agentIdentity, req scratchpad.Request) scratchpad.Result {
	dir, err := scratchpad.Cleaner{TempRoot: "/tmp", UID: id.UID}.Directory(req.Workdir, req.SessionID)
	fail := func(err error) scratchpad.Result {
		return scratchpad.Result{Path: dir, Status: scratchpad.StatusError, Err: err}
	}
	if err != nil {
		return fail(err)
	}
	exe, err := scratchpadExecutable()
	if err != nil {
		return fail(fmt.Errorf("agent user %s: locate the delta-agent binary: %w", id.Name, err))
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return fail(fmt.Errorf("agent user %s: locate the delta-agent binary: %w", id.Name, err))
	}
	// The agent user must reach the binary. Grant traverse on its folder and
	// the parents the server's user owns, as a workspace start does.
	if err := grantAgentTraverse(ctx, id, filepath.Dir(exe)); err != nil {
		return fail(err)
	}
	agent := scratchpad.Agent{Name: id.Name, UID: id.UID, Sudo: id.Sudo, Executable: exe}
	return scratchpad.CleanAsAgent(ctx, agent, req, func(ctx context.Context, a scratchpad.Agent, payload []byte) ([]byte, error) {
		return scratchpadAgentRun(ctx, id, a.Executable, payload)
	})
}

// runScratchpadAgent runs `delta-agent scratchpad-clean` as the agent user.
func runScratchpadAgent(ctx context.Context, id *agentIdentity, exe string, payload []byte) ([]byte, error) {
	return scratchpad.RunAsAgent(ctx, scratchpad.Agent{Name: id.Name, UID: id.UID, Sudo: id.Sudo, Executable: exe}, payload)
}
