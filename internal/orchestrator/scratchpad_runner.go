package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/scratchpad"
)

// A Claude run on a remote runner keeps its session scratchpad in the
// runner's /tmp, and the processes that may still use it run there, so the
// runner audits and removes it with the same cleaner: the runner's
// own tree first, then, with [agent_user] set, that account's tree through
// the runner's sudo rule, running the runner's own binary as the account as
// this server does with its own. The reference scan reads the checkout on
// the runner. A runner that is away keeps the scratchpad and says so on the
// timeline; one of an older build is a silent no-op, like an unsupported
// platform here.

// cleanRunnerScratchpad cleans one session's scratchpad on runner runnerID.
// Every outcome is a Result.
func (o *Orchestrator) cleanRunnerScratchpad(ctx context.Context, runnerID string, req scratchpad.Request) scratchpad.Result {
	rc := o.runnerConn(runnerID)
	switch {
	case rc == nil:
		return scratchpad.Result{Status: scratchpad.StatusError,
			Err: fmt.Errorf("the scratchpad is on runner %s, which is not connected", o.runnerName(ctx, runnerID))}
	case !rc.hello.Has(runnerapi.FeatureUpkeep) || rc.facts == nil:
		return scratchpad.Result{Status: scratchpad.StatusUnsupported, Err: errors.New("the runner is of an older build")}
	}
	in := runnerapi.ScratchpadCleanRequest{
		Workdir: req.Workdir, RepoPath: req.RepoPath, SessionID: req.SessionID, FirstRunAt: req.FirstRunAt,
	}
	result := cleanOnRunner(ctx, rc, in)
	if result.Status != scratchpad.StatusMissing || !o.conf().AgentUser.Enabled() {
		return result
	}
	// Not in the runner's own tree: the agent user's, as on this machine.
	h := &host{o: o, rc: rc}
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		return scratchpad.Result{Status: scratchpad.StatusError, Err: err}
	}
	if id == nil {
		return result
	}
	if rc.facts.Executable == "" {
		return scratchpad.Result{Status: scratchpad.StatusError, Err: errors.New("the runner does not name its binary")}
	}
	// The agent user must reach the runner's binary, as a workspace start
	// grants it the checkout.
	if err := grantAgentTraverseOn(ctx, h, id, filepath.Dir(rc.facts.Executable)); err != nil {
		return scratchpad.Result{Status: scratchpad.StatusError, Err: err}
	}
	in.Agent = &runnerapi.ScratchpadAgent{Name: id.Name, UID: id.UID, Sudo: id.Sudo}
	return cleanOnRunner(ctx, rc, in)
}

// cleanOnRunner asks the runner for one cleanup and reads its answer as the
// agent-side cleaner's: an unknown status is an error.
func cleanOnRunner(ctx context.Context, rc *runnerConn, in runnerapi.ScratchpadCleanRequest) scratchpad.Result {
	var out runnerapi.ScratchpadCleanResponse
	if err := rc.callWithin(ctx, scratchpadCleanupTimeout, runnerapi.PathScratchpadClean, in, &out); err != nil {
		return scratchpad.Result{Status: scratchpad.StatusError, Err: err}
	}
	return scratchpad.RemoteResult{
		Status: scratchpad.Status(out.Status), Path: out.Path, BytesFreed: out.BytesFreed,
		Processes: out.Processes, Error: out.Error,
	}.Result()
}
