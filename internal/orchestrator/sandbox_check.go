package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// What runs beside the agent of a run with a sandbox recipe runs code that
// agent may have written, so it gets that recipe too and never more:
//
//   - the folders with the access the recipe gives, and of Git only the task's
//     own folder, read-only. In Read only the workspace is read-only as well: a
//     check that builds into the checkout fails there;
//   - the recipe's limits;
//   - the recipe's hosts and no other network. A check has a gateway of its
//     own, without Delta Agent's API, which asks nobody. What a person opened
//     while the run was going counts, as the agent had it;
//   - a check has a home of its own (taskhome.CheckDir), never the agent's,
//     where a sign-in can be.
//
// A check that cannot run so fails with the reason. The commands OpenCode
// answers a start with (runWithOpenCodeOn) go through the run's own home and
// gateway. Containers that see no workspace (the engine's probes, `agy
// models`, --help) run nothing of the agent's and stay as they are.

const (
	sandboxCheckWhere = "in the sandbox"
	sandboxCheckNever = "a check of a sandboxed run never runs outside it"
)

// errSandboxCheckOldRunner refuses what a runner would run with more than the
// run's recipe allows.
var errSandboxCheckOldRunner = runnerUnsupported("the checks of a sandboxed task on a runner of an older build: update the runner")

// taskView names the Git folder that a check of run gets: the task's own,
// read-only, or for a run from before tasks had one the repository, read-only.
func taskView(run model.Run) gitguard.TaskSpec {
	own := gitguard.TaskSpec{View: true}
	if run.Sandbox.OwnGit() {
		own.Key = run.TaskID
	}
	return own
}

// shotView is taskView for a command a start asks before its agent runs, which
// may come before the task has its folder: nothing of an agent's ran then.
func (o *Orchestrator) shotView(run model.Run) gitguard.TaskSpec {
	own := taskView(run)
	if own.Key != "" && !o.guard.HasTask(own.Key) {
		own.Key = ""
	}
	return own
}

// sandboxShotSpec is oneShotSpec for a run with a recipe, without its
// gateway: dir is the workspace, or "" for none, and own its Git folder.
func (o *Orchestrator) sandboxShotSpec(ctx context.Context, rt container.Runtime, run model.Run, own gitguard.TaskSpec, home, dir string) (container.Spec, error) {
	named, network := recipeNetwork(run.Sandbox)
	if err := o.refuseOpenListener(rt, named); err != nil {
		return container.Spec{}, err
	}
	if err := container.EnsureHome(home); err != nil {
		return container.Spec{}, err
	}
	spec := container.Spec{
		Workdir: home, Home: home, Mounts: []container.Mount{{Source: home}},
		Network: network, UID: os.Getuid(), GID: os.Getgid(),
	}
	over, err := o.overSharedHome(home)
	if err != nil {
		return container.Spec{}, err
	}
	spec.Mounts = append(spec.Mounts, over...)
	if dir != "" {
		dir = filepath.Clean(dir)
		mounts, err := o.containerMounts(ctx, dir, own)
		if err != nil {
			return container.Spec{}, err
		}
		if mounts, err = sandbox.Mounts(run.Sandbox, sandbox.ReadOnlyGit(mounts, dir), dir); err != nil {
			return container.Spec{}, err
		}
		spec.Workdir, spec.Mounts = dir, append(mounts, spec.Mounts...)
	}
	recipeLimits(&spec, run.Sandbox)
	if rt.NeedsPasswd() {
		shared := filepath.Join(o.conf().Storage.DataDir, "container")
		userFile, groupFile, err := container.WriteUserFiles(taskhome.PasswdDir(home, shared), home)
		if err != nil {
			return container.Spec{}, err
		}
		spec.UserFile, spec.GroupFile = userFile, groupFile
	}
	return spec, nil
}

// joinGateway gives spec the way out through gw.
func (o *Orchestrator) joinGateway(ctx context.Context, rt container.Runtime, spec *container.Spec, gw *runGateway) error {
	if err := o.ensureGatewayRelay(ctx, rt, gw); err != nil {
		return fmt.Errorf("container gateway: %w", err)
	}
	spec.Mounts = append(spec.Mounts, o.gatewayMount(gw))
	if gw.mode == gatewayAllowlist {
		spec.Env = append(spec.Env, container.ProxyEnv()...)
	}
	return nil
}

// checkGateway is the way out of one check of a sandboxed run.
type checkGateway struct {
	*runGateway
	refused *egress.Refusals
	close   func()
}

// openCheckGateway opens the gateway of the check named name. It is nil on a
// direct network, which needs none.
func (o *Orchestrator) openCheckGateway(ctx context.Context, name string, run model.Run, rt container.Runtime, transport string) (*checkGateway, error) {
	opened, err := o.openedHosts(ctx, run.ID)
	if err != nil {
		return nil, fmt.Errorf("read the hosts opened for the run: %w", err)
	}
	policy, err := sandbox.CheckPolicy(run.Sandbox, opened)
	if err != nil || policy == nil {
		return nil, err
	}
	key := container.CheckGatewayKey(name)
	gw, err := o.openGateway(key, "", "", gatewayAllowlist, transport, false, policy, nil)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	return &checkGateway{runGateway: gw, refused: &gw.refused, close: func() {
		o.closeGateway(key, true)
		if transport != container.TransportRelay {
			return
		}
		// What stays behind here goes with the next sweep.
		relay := o.gatewayRelayName(key)
		if err := errors.Join(container.Remove(context.Background(), rt, relay),
			container.RemoveVolume(context.Background(), rt, relay)); err != nil {
			o.log.Debug("checks: remove the gateway's relay", "container", relay, "err", err)
		}
	}}, nil
}

// checkGatewayLive reports whether key is the gateway of a check that runs
// now, here or on a runner.
func (o *Orchestrator) checkGatewayLive(key string) bool {
	o.ctr.mu.Lock()
	defer o.ctr.mu.Unlock()
	if o.ctr.gateways[key] != nil {
		return true
	}
	for name := range o.ctr.checks {
		if container.CheckGatewayKey(name) == key {
			return true
		}
	}
	return false
}

// sandboxCheckContainer is containerCheckProcess for a check of run, which
// has a recipe.
func (o *Orchestrator) sandboxCheckContainer(ctx context.Context, row model.CheckRun, run model.Run) (_ checkProcess, err error) {
	dataDir := strings.TrimSpace(o.conf().Storage.DataDir)
	if dataDir == "" {
		return checkProcess{}, errors.New("no data directory")
	}
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		return checkProcess{}, err
	}
	home, err := taskhome.MakeCheckHome(dataDir, row.TaskID)
	if err != nil {
		return checkProcess{}, err
	}
	spec, err := o.sandboxShotSpec(ctx, rt, run, taskView(run), home, row.Dir)
	if err != nil {
		return checkProcess{}, err
	}
	name := checkContainerName(row.ID)
	spec.Name, spec.Labels = name, checkContainerLabels(containerInstance(dataDir), row)
	spec.Env = containerEnv(rt)
	plan, projectID, err := o.containerPlanForTask(ctx, row.TaskID, rt)
	if err != nil {
		return checkProcess{}, fmt.Errorf("image: %w", err)
	}
	if spec.AgentGroups = plan.AgentGroups(); spec.AgentGroups {
		// The image's passwd names the home every container shares.
		spec.Mounts = append(spec.Mounts, container.Mount{Source: home, Target: o.conf().Container.Home})
	}
	if err := o.ensureContainerImage(ctx, row.TaskID, row.RunID,
		&containerLaunch{Runtime: rt, Plan: plan, ProjectID: projectID}); err != nil {
		return checkProcess{}, err
	}
	command := []string{"/bin/sh", "-c", row.Command}
	gw, err := o.openCheckGateway(ctx, name, run, rt, container.Transport(rt))
	if err != nil {
		return checkProcess{}, err
	}
	p := checkProcess{env: checkEnv(), cleanup: func() { o.removeCheckContainer(rt, name) }}
	if gw != nil {
		defer func() {
			if err != nil {
				gw.close()
			}
		}()
		if err := o.joinGateway(ctx, rt, &spec, gw.runGateway); err != nil {
			return checkProcess{}, err
		}
		command = container.RelayArgv(command...)
		p.note = gw.refused.String
		p.cleanup = func() {
			o.removeCheckContainer(rt, name)
			gw.close()
		}
	}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return checkProcess{}, err
	}
	p.argv = append(append(append([]string{rt.Binary}, opts...), plan.Image), command...)
	o.trackCheckContainer(name)
	return p, nil
}

// sandboxCheckBox starts a check of run, which has a recipe, in bubblewrap.
func (o *Orchestrator) sandboxCheckBox(ctx context.Context, row model.CheckRun, run model.Run) (_ checkProcess, err error) {
	// What ran out of the recipe's limits before must not run without them.
	if held := o.heldLimits(ctx, row.TaskID, run.Sandbox.Limits); held != run.Sandbox.Limits {
		return checkProcess{}, errors.New("this machine no longer holds the processor and memory limits its run had: " +
			"switch [task_scope] on again, or start the task again")
	}
	home, err := taskhome.MakeCheckHome(strings.TrimSpace(o.conf().Storage.DataDir), row.TaskID)
	if err != nil {
		return checkProcess{}, err
	}
	box, err := o.newBox(ctx, home, row.Dir, run.Sandbox, taskView(run))
	if err != nil {
		return checkProcess{}, err
	}
	gw, err := o.openCheckGateway(ctx, checkContainerName(row.ID), run, container.Runtime{}, container.TransportSocket)
	if err != nil {
		return checkProcess{}, err
	}
	if gw == nil {
		return checkProcess{}, errSandboxDirectBox
	}
	box.Gateway = gw.dir
	argv, done, err := o.boxArgv(ctx, box, nil, "/bin/sh", "-c", row.Command)
	if err != nil {
		gw.close()
		return checkProcess{}, err
	}
	return o.scopeCheck(ctx, row, checkProcess{
		argv: argv, env: checkrun.EnvironOnly(agentCheckEnvNames()...), cwd: "/", session: true,
		limits: &run.Sandbox.Limits, note: gw.refused.String,
		cleanup: func() { done(); gw.close() },
	}), nil
}

// sandboxedCheckRun is the run a check is about when that has a recipe, else
// nil. A run that should be there and is not is an error: nothing says then
// what its check may reach.
func (o *Orchestrator) sandboxedCheckRun(ctx context.Context, row model.CheckRun) (*model.Run, error) {
	run, err := o.checkRunOf(ctx, row)
	if err != nil {
		return nil, fmt.Errorf("read the run it checks: %w", err)
	}
	if run == nil || run.Sandbox == nil {
		return nil, nil
	}
	return run, nil
}

// runInRunSandbox runs argv once in a container with the recipe, home and
// gateway of run, on the machine h: in the workspace dir, or in the home with
// "".
func (o *Orchestrator) runInRunSandbox(ctx context.Context, h *host, run model.Run, dir string, argv ...string) ([]byte, error) {
	if h.remote() {
		shot, err := o.runnerSandboxShot(ctx, h, run)
		if err != nil {
			return nil, err
		}
		shot.RunID, shot.AgentKind = run.ID, run.AgentKind
		policy := o.runnerRecipePolicy(h, run.Sandbox)
		policy.Home = h.home
		return o.runnerContainerOnce(ctx, h, runnerapi.ContainerRunRequest{
			Policy: policy, Dir: dir, Argv: argv, Sandbox: shot,
		}, opencodeContainerAPITimeout)
	}
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		return nil, err
	}
	spec, err := o.sandboxShotSpec(ctx, rt, run, o.shotView(run), h.home, dir)
	if err != nil {
		return nil, err
	}
	gw, err := o.openRecipeGateway(run.TaskID, run.ID, run.Sandbox, container.Transport(rt))
	if err != nil {
		return nil, fmt.Errorf("container gateway: %w", err)
	}
	if err := o.joinGateway(ctx, rt, &spec, gw); err != nil {
		return nil, err
	}
	if gw.mode == gatewayAllowlist {
		argv = container.RelayArgv(argv...)
	}
	spec.Labels = map[string]string{containerLabelInstance + ".api": containerInstance(o.conf().Storage.DataDir)}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return nil, err
	}
	plan := o.containerDefaultPlan()
	if err := o.ensureContainerImage(ctx, "", "", &containerLaunch{Runtime: rt, Plan: plan}); err != nil {
		return nil, err
	}
	return containerOutput(ctx, rt.Binary, append(append(opts, plan.Image), argv...)...)
}

// runnerSandboxShot is what the runner h needs to carry out run's recipe for
// something beside its agent.
func (o *Orchestrator) runnerSandboxShot(ctx context.Context, h *host, run model.Run) (*runnerapi.SandboxShot, error) {
	if !o.containerEnabled() {
		return nil, errSandboxRunnerEngine
	}
	if !h.rc.hello.Has(runnerapi.FeatureSandboxCheck) || !runnerSandbox(h.rc.hello) {
		return nil, errSandboxCheckOldRunner
	}
	opened, err := o.openedHosts(ctx, run.ID)
	if err != nil {
		return nil, fmt.Errorf("read the hosts opened for the run: %w", err)
	}
	return &runnerapi.SandboxShot{Recipe: run.Sandbox, TaskID: run.TaskID, Opened: opened}, nil
}
