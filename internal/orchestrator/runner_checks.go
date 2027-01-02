package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// runnerCheckSlack is how much longer than a check's own timeout the server
// waits for its runner's answer: the runner's SIGTERM grace and its wait for
// a killed check, and the way back.
const runnerCheckSlack = checkKillGrace + checkWaitDelay + 30*time.Second

// checkIsolation says where a check must run when it may not run as
// Delta Agent's own user, and why ("" when it may): in a container with
// [container] on, as the agent user with [agent_user] set.
func (o *Orchestrator) checkIsolation() (where, never string) {
	switch {
	case o.containerEnabled():
		return "in a container", "with [container] on, checks never run on the host"
	case o.conf().AgentUser.Enabled():
		return "as the agent user", "with [agent_user] set, checks never run as Delta Agent's own user"
	}
	return "", ""
}

// runRunnerCheck runs one queued check of a runner's task in the task's
// checkout there, isolated as a check here is: in a
// one-shot container like the task's with [container] on
// (runnerContainerCheck), as the runner's agent user with [agent_user] set
// (runnerAgentCheck), else with sh -c as the runner's user; an agent-user
// or plain check in a delta-agent-check-<task>-<check run>.scope with
// [task_scope]'s limits when a run there would get a scope
// (runnerScopeCheck). The server prepares it with the same code as for its
// own checks, through the runner's machine and container operations; the
// runner runs and stops it (internal/runner's checkRun, with checkrun).
//
// The call lasts as long as the check. When ctx ends (a new turn, a stop, a
// newer run of the checks, shutdown) the call is cancelled, and the runner
// stops the check as a timeout does: its process group, its scope's
// cgroup.kill or, as the agent user, kill through sudo, and its container
// is removed. A dropped connection stops it too. The runner never sees the
// server's environment: the check gets the runner's own, without Delta Agent
// credentials (as the agent user, only its terminal and locale variables
// and PATH).
//
// A check that cannot start where it must (a runner of an older build, an
// agent user the runner lacks, a container that cannot be prepared) fails
// with the reason; it never runs unconfined there instead.
func (o *Orchestrator) runRunnerCheck(ctx context.Context, runnerID string, row model.CheckRun, timeout time.Duration) checkResult {
	start := time.Now()
	if ctx.Err() != nil {
		return checkResult{status: model.CheckCancelled}
	}
	rc, err := o.reviewRunner(runnerID, "running checks")
	if err != nil {
		return checkResult{status: model.CheckError, reason: err.Error()}
	}
	name := func() string { return o.runnerName(context.Background(), runnerID) }
	where, never := o.checkIsolation()
	run, err := o.sandboxedCheckRun(ctx, row)
	switch {
	case ctx.Err() != nil:
		return checkResult{status: model.CheckCancelled}
	case err != nil:
		return checkResult{status: model.CheckError, reason: err.Error()}
	case run != nil:
		where, never = sandboxCheckWhere, sandboxCheckNever
	}
	cannot := func(why any) checkResult {
		return checkResult{status: model.CheckError, duration: time.Since(start),
			reason: fmt.Sprintf("cannot start %s on runner %s: %v (%s)", where, name(), why, never)}
	}
	// The runner's machine, when it runs a check as the server prepares it.
	var h *host
	switch {
	case !rc.hello.Has(runnerapi.FeatureCheckIsolation):
		if where != "" {
			return cannot("the runner runs checks only as its own user; update Delta Agent there and restart the runner")
		}
	case rc.facts == nil:
		if where != "" {
			return cannot("the runner did not describe its machine when it connected; restart the runner")
		}
	default:
		h = &host{o: o, rc: rc}
	}
	req := runnerapi.CheckRunRequest{
		Dir: row.Dir, Command: row.Command, TimeoutMS: timeout.Milliseconds(), MaxOutput: maxCheckOutput,
	}
	limit := timeout + runnerCheckSlack
	if h != nil {
		var err error
		switch {
		case run != nil || o.containerEnabled():
			err = o.runnerContainerCheck(ctx, h, row, run, &req)
			// The runner prepares the container before the check's timer.
			limit += runnerContainerPrepareTimeout
		case o.conf().AgentUser.Enabled():
			err = o.runnerAgentCheck(ctx, h, row, &req)
		default:
			o.runnerScopeCheck(ctx, h, row, &req)
		}
		if err != nil {
			if ctx.Err() != nil {
				return checkResult{status: model.CheckCancelled, duration: time.Since(start)}
			}
			return cannot(err)
		}
	}
	if req.Container != nil {
		// The sweep leaves a check's container on its runner alone while
		// this call runs; the runner removes it when the check ends.
		o.trackCheckContainer(req.Container.Name)
		defer o.untrackCheckContainer(req.Container.Name)
	}
	var resp runnerapi.CheckRunResponse
	err = rc.callWithin(ctx, limit, runnerapi.PathCheckRun, req, &resp)
	if err != nil {
		res := checkResult{status: model.CheckError, duration: time.Since(start)}
		var refused *runnerapi.Error
		switch {
		case ctx.Err() != nil:
			res.status = model.CheckCancelled
		case runnerapi.IsCode(err, runnerapi.CodeCheckStart) && errors.As(err, &refused):
			return cannot(refused.Message)
		case rc.ctx.Err() != nil:
			res.reason = fmt.Sprintf("the connection to runner %s ended during the check, which stopped it there", name())
		default:
			res.reason = "runner " + name() + ": " + err.Error()
		}
		return res
	}
	status := model.CheckRunStatus(resp.Status)
	switch status {
	case model.CheckPassed, model.CheckFailed, model.CheckTimeout, model.CheckError, model.CheckCancelled:
	default:
		return checkResult{status: model.CheckError, duration: time.Since(start),
			reason: fmt.Sprintf("runner %s answered with an unknown check status %q", name(), resp.Status)}
	}
	return checkResult{
		status: status, exitCode: resp.ExitCode, output: resp.Output, truncated: resp.Truncated,
		reason: resp.Reason, duration: time.Duration(resp.DurationMS) * time.Millisecond,
		commit: resp.Commit, tree: resp.Tree,
	}.knownTree()
}

// runnerScopeCheck starts req's check in a transient scope of its own on
// the runner h when a run of the task there would get one, as scopeCheck
// does here: systemd-run around the agent user's sudo line (which then gets
// XDG_RUNTIME_DIR for systemd-run only), or around sh -c in the checkout.
func (o *Orchestrator) runnerScopeCheck(ctx context.Context, h *host, row model.CheckRun, req *runnerapi.CheckRunRequest) {
	var unset []string
	if len(req.EnvKeep) > 0 && !slices.Contains(req.EnvKeep, checkScopeRuntimeVar) {
		// The runner's own environment, which a plain check gets, holds
		// the variable: hostTaskScopeRunner found its user manager there.
		unset = []string{checkScopeRuntimeVar}
	}
	scope := o.checkScopeOn(ctx, h, row, unset, nil)
	if scope == nil {
		return
	}
	if len(req.Argv) == 0 {
		req.Argv, req.Cwd = []string{"sh", "-c", req.Command}, req.Dir
	}
	if scope.systemd && len(unset) > 0 {
		req.EnvKeep = append(slices.Clip(req.EnvKeep), checkScopeRuntimeVar)
	}
	req.Argv = append(scope.argv, req.Argv...)
	req.ScopeUnit = scope.unit
	req.ScopeRemove = scope.remove
}

// runnerAgentCheck makes req run the check as the runner's agent user, as
// agentCheckProcess does here: the account is resolved and the directory
// granted there (prepareAgentCheck), a probe through the runner proves
// sudo starts the account's login shell in it, then the same sudo line
// runs the command, in a session of its own with only the terminal and
// locale variables and PATH of the runner's environment, stopped by kill
// run as the account, in a scope when a run there would get one.
func (o *Orchestrator) runnerAgentCheck(ctx context.Context, h *host, row model.CheckRun, req *runnerapi.CheckRunRequest) error {
	id, dir, err := o.prepareAgentCheck(ctx, h, row)
	if err != nil {
		return err
	}
	names := agentCheckEnvNames()
	agent := &runnerapi.CheckAgentUser{User: id.Name, Sudo: id.Sudo, EnvKeep: names}
	if err := probeRunnerAgentCheck(ctx, h, id, dir, agent); err != nil {
		return err
	}
	// sudo starts from /: the runner's own working directory is not the
	// agent's to enter, and the shell changes into dir as the agent.
	req.Argv, req.Cwd, req.EnvKeep = agentCheckArgv(id, dir, row.Command), "/", names
	req.Session, req.AgentUser = true, agent
	o.runnerScopeCheck(ctx, h, row, req)
	return nil
}

// probeRunnerAgentCheck is probeAgentCheck on the runner h: the check's sudo
// line with an empty command, run there as a check is.
func probeRunnerAgentCheck(ctx context.Context, h *host, id *agentIdentity, dir string, agent *runnerapi.CheckAgentUser) error {
	req := runnerapi.CheckRunRequest{
		Dir: dir, Command: ":", TimeoutMS: agentCheckProbeTimeout.Milliseconds(), MaxOutput: 4 << 10,
		Argv: agentCheckArgv(id, dir, ":"), Cwd: "/", EnvKeep: agent.EnvKeep, Session: true, AgentUser: agent,
	}
	var resp runnerapi.CheckRunResponse
	if err := h.call(ctx, agentCheckProbeTimeout+runnerCheckSlack, runnerapi.PathCheckRun, req, &resp); err != nil {
		return err
	}
	switch model.CheckRunStatus(resp.Status) {
	case model.CheckPassed:
		return nil
	case model.CheckTimeout:
		return fmt.Errorf("sudo -n -u %s did not start a shell within %s", id.Name, agentCheckProbeTimeout)
	case model.CheckCancelled:
		return context.Canceled
	}
	what := resp.Reason
	if resp.ExitCode != nil {
		what = fmt.Sprintf("exit status %d", *resp.ExitCode)
	}
	if msg := checkrun.ClipOutput([]byte(resp.Output)); msg != "" {
		return fmt.Errorf("sudo -n -u %s: %s: %s", id.Name, what, msg)
	}
	return fmt.Errorf("sudo -n -u %s: %s", id.Name, what)
}

// runnerContainerCheck makes req run the check in a one-shot container like
// the task's on the runner h, as containerCheckProcess does here: the image
// of the task's project from its checkout there, made available first (a
// build or pull is on the task's timeline), the policy's network and
// limits, the terminal and locale variables by name, never the run's own.
// The runner prepares the container and removes it once the check ends. run is
// set when that has a sandbox recipe, which the check then gets.
func (o *Orchestrator) runnerContainerCheck(ctx context.Context, h *host, row model.CheckRun, run *model.Run, req *runnerapi.CheckRunRequest) error {
	policy := o.runnerContainerPolicy(h)
	var shot *runnerapi.SandboxShot
	if run != nil {
		var err error
		if shot, err = o.runnerSandboxShot(ctx, h, *run); err != nil {
			return err
		}
		policy = o.runnerRecipePolicy(h, run.Sandbox)
	}
	if !runnerContainers(h) {
		return runnerUnsupported("container isolation on a runner of an older build: update the runner")
	}
	task, err := o.st.GetTask(ctx, row.TaskID)
	if err != nil {
		return err
	}
	img, err := o.runnerContainerImage(ctx, *task)
	if err != nil {
		return fmt.Errorf("image: %w", err)
	}
	if err := o.ensureRunnerContainerImage(ctx, row.TaskID, row.RunID, &containerLaunch{Runner: h, RunnerImage: img}); err != nil {
		return err
	}
	// The logins the image, or the relay of the shared gateway on an engine
	// in a VM, may need, as for any one-shot container there.
	var logins []runnerapi.RegistryCredential
	if img.ProjectID != "" {
		if logins, err = o.runnerRegistryCredentials(ctx, img.ProjectID); err != nil {
			return err
		}
	}
	req.Container = &runnerapi.CheckContainer{
		Policy: policy, Image: img, Logins: logins, Name: checkContainerName(row.ID), Sandbox: shot,
		Labels: map[string]string{
			containerLabelInstance:   policy.Instance,
			"dev.platform.task":      row.TaskID,
			"dev.platform.check":     row.CheckID,
			"dev.platform.check_run": row.ID,
			"dev.platform.runner":    h.runnerID(),
		},
		Env: append(append([]string(nil), agentKeepEnv...), "CLAUDE_CODE_TMPDIR=/var/tmp"),
	}
	return nil
}
