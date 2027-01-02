package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// Container isolation for a run on a runner. The server keeps the
// policy and writes the run wrapper; the runner finds its engine, resolves
// and builds the image from its own checkout, serves the run's gateway and
// runs the probes (runnerapi/container.go, internal/runner/container.go).
// On an engine in a VM the runner's gateway listens on TCP and a relay
// container serves its socket, as on this machine; the refused
// destinations reach the timeline at once on the runner's event stream
// (runner_events.go).

const (
	// runnerContainerPrepareTimeout bounds preparing a run's container on
	// a runner: finding the engine and reading the devcontainer.
	runnerContainerPrepareTimeout = 2 * time.Minute
	// runnerContainerImageTimeout bounds an image build on a runner, which
	// the runner bounds by containerProjectBuildTimeout itself.
	runnerContainerImageTimeout = containerProjectBuildTimeout + 5*time.Minute
)

// runnerContainers reports whether runner h serves the container
// operations.
func runnerContainers(h *host) bool {
	return h != nil && h.rc != nil && h.rc.hello.Has(runnerapi.FeatureContainer)
}

// runnerContainerPolicy is [container] and [task_scope] as the runner h
// applies them: the container home on its machine.
func (o *Orchestrator) runnerContainerPolicy(h *host) runnerapi.ContainerPolicy {
	cfg := o.conf()
	p := runnerapi.ContainerPolicy{
		Runtime:      cfg.Container.Runtime,
		DefaultImage: cfg.Container.Image,
		Home:         h.rebase(cfg.Container.Home),
		Network:      cfg.Container.Network,
		Allow:        cfg.Container.Allow,
		AgentKinds:   cfg.AgentKinds(),
		CPUs:         cfg.Container.CPUs,
		Instance:     containerInstance(cfg.Storage.DataDir),
		OpenListener: cfg.Server.Token == "" && cfg.Server.TokenSHA256 == "",
	}
	if strings.TrimSpace(cfg.Container.Home) == "" {
		// config's default, on the runner.
		p.Home = filepath.Join(h.dataDir(), "container-home")
	}
	var limits container.Spec
	containerLimits(&limits, cfg.TaskScope)
	p.Memory, p.MemoryReservation, p.MemorySwap = limits.Memory, limits.MemoryReservation, limits.MemorySwap
	return p
}

// runnerRecipePolicy is runnerContainerPolicy for a run that started from
// recipe: its network, hosts and limits. A nil
// recipe changes nothing.
func (o *Orchestrator) runnerRecipePolicy(h *host, recipe *model.SandboxRecipe) runnerapi.ContainerPolicy {
	p := o.runnerContainerPolicy(h)
	if recipe == nil {
		return p
	}
	var limits container.Spec
	recipeLimits(&limits, recipe)
	p.Network, _ = recipeNetwork(recipe)
	p.Allow, p.CPUs = recipe.Hosts.List, limits.CPUs
	p.Memory, p.MemoryReservation, p.MemorySwap = limits.Memory, limits.MemoryReservation, limits.MemorySwap
	return p
}

// runnerContainerImage names task's project image on its runner: the
// project's settings and the task's checkout there.
func (o *Orchestrator) runnerContainerImage(ctx context.Context, task model.Task) (runnerapi.ContainerImage, error) {
	if task.ProjectID == "" || o.st == nil {
		return runnerapi.ContainerImage{}, nil
	}
	p, err := o.st.GetProject(ctx, task.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return runnerapi.ContainerImage{}, nil
	}
	if err != nil {
		return runnerapi.ContainerImage{}, err
	}
	return runnerapi.ContainerImage{
		ProjectID: p.ID, Source: p.ContainerImageSource, Image: p.ContainerImage, ProjectDir: task.RepoPath,
	}, nil
}

// prepareRunnerContainerScope writes the wrapper that starts run's agent in
// a container on its runner h: the runner prepares the container (engine,
// home, mounts, image plan, gateway) and answers the engine's options.
func (o *Orchestrator) prepareRunnerContainerScope(ctx context.Context, h *host, task model.Task, run model.Run) (*taskScope, error) {
	if !runnerContainers(h) {
		return nil, runnerUnsupported("container isolation on a runner of an older build: update the runner")
	}
	if run.Sandbox != nil && !runnerSandbox(h.rc.hello) {
		return nil, errSandboxOldRunner
	}
	if !runnerMakesHome(h.rc.hello, run.Sandbox.HomeShared()) {
		return nil, errTaskHomeOldRunner
	}
	if !runnerHoldsSearch(h.rc.hello.Has, run.AgentKind, run.Sandbox) {
		return nil, errSandboxSearchOldRunner
	}
	binary := filepath.Base(o.agentBinary(run.AgentKind))
	if binary == "" || binary == "." || binary == string(os.PathSeparator) {
		return nil, fmt.Errorf("agent binary %q has no name", o.agentBinary(run.AgentKind))
	}
	img, err := o.runnerContainerImage(ctx, task)
	if err != nil {
		return nil, err
	}
	own, err := o.taskGitSpec(ctx, h, task, run)
	if err != nil {
		return nil, err
	}
	defer o.lockTaskGit(task.ID)()
	policy := o.runnerRecipePolicy(h, run.Sandbox)
	name := containerName(run.ID)
	req := runnerapi.ContainerPrepareRequest{
		Policy: policy, Image: img, TaskID: task.ID, RunID: run.ID, AgentKind: run.AgentKind,
		Account: sandboxAccount(task, run), Cwd: filepath.Clean(workspaceCwd(task, run)), Name: name,
		Labels: map[string]string{
			containerLabelInstance: policy.Instance,
			"dev.platform.task":    task.ID,
			"dev.platform.run":     run.ID,
			"dev.platform.agent":   run.AgentKind,
			"dev.platform.runner":  h.runnerID(),
		},
		Env:       append(append([]string(nil), agentKeepEnv...), "CLAUDE_CODE_TMPDIR=/var/tmp"),
		Sandboxed: o.runCLISandboxed(run),
		Recipe:    run.Sandbox, TargetBranch: own.Target,
		StdinOnly: run.Transport != "",
	}
	if task.ProjectID != "" {
		req.Labels["dev.platform.project"] = task.ProjectID
	}
	var out runnerapi.ContainerPrepareResponse
	if err := h.call(ctx, runnerContainerPrepareTimeout, runnerapi.PathContainerPrepare, req, &out); err != nil {
		return nil, err
	}
	if run.Sandbox.ApartHome() && filepath.Clean(out.Home) != h.home {
		// The server would read and write another home than the agent's.
		return nil, fmt.Errorf("the runner made the task's home at %q, not at %q", out.Home, h.home)
	}
	o.notePersonalSkipped(ctx, task.ID, run.ID, out.PersonalSkipped)
	dir := filepath.Join(h.dataDir(), taskScopeRootName, fsSafe(task.ID), "bin")
	linkDir := filepath.Join(dir, ".container")
	if err := h.mkdirAll(ctx, linkDir, 0o700); err != nil {
		return nil, fmt.Errorf("create wrapper directory: %w", err)
	}
	link := filepath.Join(linkDir, binary)
	if err := h.symlink(ctx, out.Engine.Binary, link); err != nil {
		return nil, fmt.Errorf("link the container runtime as %s: %w", binary, err)
	}
	body := containerWrapperScript(out.Engine.Name, link, out.Opts, out.Plan.Image, binary, out.Gateway, out.EngineEnv)
	for _, wrapperName := range agentWrapperNames(run.AgentKind, o.agentBinary(run.AgentKind), h.typesKind()) {
		if err := h.writeScript(ctx, filepath.Join(dir, wrapperName), body); err != nil {
			return nil, fmt.Errorf("install wrapper: %w", err)
		}
	}
	launch := &containerLaunch{
		Runtime:   container.Runtime{Name: out.Engine.Name, Binary: out.Engine.Binary, Rootless: out.Engine.Rootless, Version: out.Engine.Version},
		Name:      name,
		Plan:      imagePlanOf(out.Plan),
		ProjectID: task.ProjectID, SandboxProfile: out.SandboxProfile, Agent: run.AgentKind, Binary: binary,
		Runner: h, RunnerImage: img, RunnerGateway: out.Gateway, RunnerRelay: out.Relay,
		Recipe: run.Sandbox,
	}
	if run.Sandbox != nil && !out.Gateway {
		return nil, errors.New("the runner opened no gateway for the sandbox")
	}
	if out.Gateway {
		launch.APIURL = container.GatewayURL()
	}
	return &taskScope{Dir: dir, Binary: binary, Container: launch}, nil
}

// imagePlanOf is the plan a runner summarised.
func imagePlanOf(p runnerapi.ContainerPlan) container.ImagePlan {
	return container.ImagePlan{
		Image: p.Image, Kind: p.Kind, Base: p.Base, Definition: p.Definition,
		Service: p.Service, Features: p.Features,
	}
}

// runnerRegistryCredentials are the registry logins that reach projectID,
// opened for a build on a runner. One that cannot be opened is sent as its
// error, which the build reports if it needs that registry.
func (o *Orchestrator) runnerRegistryCredentials(ctx context.Context, projectID string) ([]runnerapi.RegistryCredential, error) {
	if o.st == nil {
		return nil, nil
	}
	records, err := o.st.ListRegistryLogins(ctx)
	if err != nil {
		return nil, err
	}
	lookup := o.registryLoginsFor(projectID)
	var out []runnerapi.RegistryCredential
	for _, r := range records {
		login, err := lookup(ctx, r.Registry)
		switch {
		case err != nil:
			out = append(out, runnerapi.RegistryCredential{Registry: r.Registry, Error: err.Error()})
		case login != nil:
			out = append(out, runnerapi.RegistryCredential{Registry: r.Registry, Username: login.Username, Password: login.Password})
		}
	}
	return out, nil
}

// ensureRunnerContainerImage is ensureContainerImage on the run's runner: it
// asks whether the image is there, names a build on the timeline, then has
// the runner build or pull it with the registry logins that reach the
// project.
func (o *Orchestrator) ensureRunnerContainerImage(ctx context.Context, taskID, runID string, l *containerLaunch) error {
	h := l.Runner
	req := runnerapi.ContainerImageRequest{Policy: o.runnerContainerPolicy(h), Image: l.RunnerImage, Check: true}
	var check runnerapi.ContainerImageResponse
	if err := h.call(ctx, runnerContainerPrepareTimeout, runnerapi.PathContainerImage, req, &check); err != nil {
		return err
	}
	if check.Status == container.StatusReady {
		return nil
	}
	// A check's container (runnerContainerCheck) knows its image and engine
	// only from the runner's answer.
	plan, runtime := l.Plan, l.Runtime.Name
	if plan.Image == "" {
		plan = imagePlanOf(check.Plan)
	}
	if runtime == "" {
		runtime = check.Engine
	}
	verb := "build"
	if plan.Kind == container.KindConfigured {
		verb = "pull"
	}
	if taskID != "" {
		payload := map[string]any{
			"image": plan.Image, "runtime": runtime, "source": plan.Kind, "runner": h.runnerID(),
		}
		if plan.Base != "" {
			payload["base"] = plan.Base
		}
		if plan.Definition != "" {
			payload["devcontainer"] = plan.Definition
		}
		if plan.Service != "" {
			payload["service"] = plan.Service
		}
		if len(plan.Features) > 0 {
			payload["features"] = plan.Features
		}
		if check.Status == container.StatusOutdated {
			payload["outdated"] = true
		}
		o.timeline(ctx, taskID, runID, "container.image_"+verb, payload)
	}
	logins, err := o.runnerRegistryCredentials(ctx, l.ProjectID)
	if err != nil {
		return err
	}
	req.Check, req.Logins = false, logins
	var out runnerapi.ContainerImageResponse
	if err := h.call(ctx, runnerContainerImageTimeout, runnerapi.PathContainerImage, req, &out); err != nil {
		return err
	}
	if taskID != "" {
		o.timeline(ctx, taskID, runID, "container.image_ready", map[string]any{
			"image": plan.Image, "seconds": int(out.Took.Seconds()), "runner": h.runnerID(),
		})
	}
	return nil
}

// runInRunnerContainer is runInContainer on the runner h: argv once in a
// container of the instance's image, dir mounted when set.
func (o *Orchestrator) runInRunnerContainer(ctx context.Context, h *host, dir string, argv ...string) ([]byte, error) {
	if !runnerContainers(h) {
		return nil, runnerUnsupported("container isolation on a runner of an older build: update the runner")
	}
	req := runnerapi.ContainerRunRequest{Dir: dir, Argv: argv}
	if h.home != "" {
		req.Policy = o.runnerContainerPolicy(h)
		req.Policy.Home = h.home
	}
	return o.runnerContainerOnce(ctx, h, req, opencodeContainerAPITimeout)
}

// runnerContainerOnce runs req on the runner h within limit, with the
// logins its image may need, and the server's policy unless req has one.
func (o *Orchestrator) runnerContainerOnce(ctx context.Context, h *host, req runnerapi.ContainerRunRequest, limit time.Duration) ([]byte, error) {
	if req.Policy.Home == "" {
		req.Policy = o.runnerContainerPolicy(h)
	}
	req.TimeoutMS = limit.Milliseconds()
	if req.Image.ProjectID != "" {
		logins, err := o.runnerRegistryCredentials(ctx, req.Image.ProjectID)
		if err != nil {
			return nil, err
		}
		req.Logins = logins
	}
	var out runnerapi.ContainerRunResponse
	// The image may be built first.
	if err := h.call(ctx, runnerContainerImageTimeout+limit, runnerapi.PathContainerRun, req, &out); err != nil {
		return nil, err
	}
	return out.Stdout, nil
}

// ensureRunnerContainerSandbox is ensureContainerSandbox's probe on the
// run's runner.
func (o *Orchestrator) runRunnerSandboxProbe(ctx context.Context, l *containerLaunch, argv []string) error {
	_, err := o.runnerContainerOnce(ctx, l.Runner, runnerapi.ContainerRunRequest{
		Image: l.RunnerImage, Argv: argv, Sandboxed: true,
	}, sandboxProbeTimeout)
	return err
}

// ensureRunnerContainerGateway is ensureContainerGateway on the run's
// runner: a container like the run's must reach the run's gateway there.
// On the relay transport the probe starts the run's relay container first,
// and every run is probed, since each has its own; otherwise a pass is
// trusted for containerProbeTTL per runner, engine, image and network.
func (o *Orchestrator) ensureRunnerContainerGateway(ctx context.Context, taskID, runID string, l *containerLaunch) error {
	if !l.RunnerGateway {
		return nil
	}
	policy := o.runnerRecipePolicy(l.Runner, l.Recipe)
	network := policy.Network
	relay := l.RunnerRelay != ""
	key := "gateway\x00" + l.Runner.runnerID() + "\x00" + l.Runtime.Binary + "\x00" + l.Plan.Image + "\x00" + network
	if !relay {
		o.ctr.mu.Lock()
		passed := o.ctr.sandboxOK[key]
		o.ctr.mu.Unlock()
		if !passed.IsZero() && time.Since(passed) < containerProbeTTL {
			return nil
		}
	}
	// The call's bound leaves room for an image build, which the relay's
	// (the instance's image) may need first.
	_, err := o.runnerContainerOnce(ctx, l.Runner, runnerapi.ContainerRunRequest{
		Policy: policy, Image: l.RunnerImage, Argv: container.GatewayProbe(), GatewayRun: runID,
	}, gatewayProbeTimeout)
	if err == nil {
		if !relay {
			o.ctr.mu.Lock()
			if o.ctr.sandboxOK == nil {
				o.ctr.sandboxOK = map[string]time.Time{}
			}
			o.ctr.sandboxOK[key] = time.Now()
			o.ctr.mu.Unlock()
		}
		return nil
	}
	if network == gatewayAllowlist {
		return fmt.Errorf("the allowlist network reaches the internet only through Delta Agent's gateway, "+
			"which this container cannot reach: %w", err)
	}
	o.log.Warn("container gateway unreachable on the runner; the agent starts without Delta Agent's API", "task", taskID, "err", err)
	o.timeline(ctx, taskID, runID, "container.api_unavailable", map[string]any{"reason": err.Error(), "runner": l.Runner.runnerID()})
	o.appendRunStatus(ctx, taskID, runID, msgContainerNoAPI, i18n.Args{"error": err})
	return nil
}

// admitRunnerGatewayToken tells the run's gateway on its runner which run
// token its API admits, once the token is issued.
func (o *Orchestrator) admitRunnerGatewayToken(ctx context.Context, task model.Task, run model.Run, l *containerLaunch, token string) error {
	if l == nil || l.Runner == nil || !l.RunnerGateway {
		return nil
	}
	opened, err := o.openedHosts(ctx, run.ID)
	if err != nil {
		return err
	}
	req := runnerapi.ContainerGatewayRequest{
		Policy: o.runnerRecipePolicy(l.Runner, run.Sandbox), TaskID: task.ID, RunID: run.ID,
		AgentKind: run.AgentKind, TokenSHA256: hashRunToken(token), Recipe: run.Sandbox, Opened: opened,
	}
	return l.Runner.call(ctx, runnerCallTimeout, runnerapi.PathContainerGateway, req, nil)
}

// removeRunnerRunContainer removes a stopped runner run's container and
// closes its gateway, on its own goroutine like removeRunContainer.
func (o *Orchestrator) removeRunnerRunContainer(run model.Run) {
	rc := o.runnerConn(run.RunnerID)
	if rc == nil || !rc.hello.Has(runnerapi.FeatureContainer) {
		return
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return
	}
	o.containerRemoveWG.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.containerRemoveWG.Done()
		ctx, cancel := context.WithTimeout(o.schedCtx, sweepPassTimeout)
		defer cancel()
		h := &host{o: o, rc: rc}
		req := runnerapi.ContainerRemoveRequest{
			Policy: o.runnerContainerPolicy(h), Names: []string{containerName(run.ID)}, Gateways: []string{run.ID},
		}
		if err := h.call(ctx, sweepPassTimeout, runnerapi.PathContainerRemove, req, nil); err != nil {
			o.log.Warn("container: remove a stopped run's container on its runner; the sweep retries", "run", run.ID, "err", err)
		}
	}()
}

// sweepRunnerContainers is sweepContainers and sweepContainerGateways for
// every connected runner that serves containers: the containers and
// gateways of ended runs go, the gateways of live runs are reopened (after
// the runner restarted) with the token they admit, and the destinations
// they refused are noted on the run's timeline.
func (o *Orchestrator) sweepRunnerContainers(ctx context.Context) {
	if o.st == nil {
		return
	}
	for _, rc := range o.connectedRunners() {
		if ctx.Err() != nil {
			return
		}
		if rc.facts == nil || !rc.hello.Has(runnerapi.FeatureContainer) {
			continue
		}
		o.sweepRunnerContainersOn(ctx, &host{o: o, rc: rc})
	}
}

// sweepRunnerContainersOn is sweepRunnerContainers for the runner h.
func (o *Orchestrator) sweepRunnerContainersOn(ctx context.Context, h *host) {
	policy := o.runnerContainerPolicy(h)
	var list runnerapi.ContainerListResponse
	if err := h.call(ctx, sweepPassTimeout, runnerapi.PathContainerList, runnerapi.ContainerListRequest{Policy: policy}, &list); err != nil {
		o.log.Debug("container sweep: list on runner", "runner", h.runnerID(), "err", err)
		return
	}
	ended := func(runID string) (*model.Run, bool) {
		run, err := o.st.GetRun(ctx, runID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, false
		}
		return run, run == nil || run.EndedAt != nil
	}
	var stale runnerapi.ContainerRemoveRequest
	stale.Policy = policy
	for _, name := range list.Names {
		if strings.HasPrefix(name, checkContainerPrefix) {
			// A check's container lives as long as its check's call to the
			// runner; one a crash left behind runs unseen.
			if !o.checkContainerLive(name) {
				stale.Names = append(stale.Names, name)
			}
			continue
		}
		runID, ok := strings.CutPrefix(name, containerNamePrefix)
		if !ok || runID == "" {
			continue
		}
		if _, relay := gatewayRelayKey(name); relay {
			// The runner removes a relay with its gateway.
			continue
		}
		if _, gone := ended(runID); gone {
			stale.Names = append(stale.Names, name)
		}
	}
	for _, key := range list.Gateways {
		if key == sharedGatewayKey {
			if o.containerGatewayMode() != gatewayAllowlist {
				stale.Gateways = append(stale.Gateways, key)
			}
			continue
		}
		if container.IsCheckGatewayKey(key) {
			if !o.checkGatewayLive(key) {
				stale.Gateways = append(stale.Gateways, key)
			}
			continue
		}
		run, gone := ended(key)
		if gone {
			stale.Gateways = append(stale.Gateways, key)
			continue
		}
		if run == nil || run.RunnerID != h.runnerID() {
			continue
		}
		hash, err := o.st.RunAPITokenHash(ctx, run.ID)
		if err != nil {
			o.log.Warn("container gateway: read the run token's hash to reopen on the runner", "run", run.ID, "runner", h.runnerID(), "err", err)
			continue
		}
		opened, err := o.openedHosts(ctx, run.ID)
		if err != nil {
			o.log.Warn("container gateway: read the hosts opened for a run on the runner", "run", run.ID, "runner", h.runnerID(), "err", err)
			continue
		}
		var gw runnerapi.ContainerGatewayResponse
		err = h.call(ctx, runnerCallTimeout, runnerapi.PathContainerGateway, runnerapi.ContainerGatewayRequest{
			Policy: o.runnerRecipePolicy(h, run.Sandbox), TaskID: run.TaskID, RunID: run.ID, AgentKind: run.AgentKind,
			TokenSHA256: hash, Recipe: run.Sandbox, Opened: opened,
		}, &gw)
		if err != nil {
			o.log.Warn("container gateway: reopen on the runner for a live run", "run", run.ID, "err", err)
			continue
		}
		for _, b := range gw.Blocked {
			o.noteRunnerEgressBlocked(ctx, *run, b)
		}
	}
	if len(stale.Names) == 0 && len(stale.Gateways) == 0 {
		return
	}
	if err := h.call(ctx, sweepPassTimeout, runnerapi.PathContainerRemove, stale, nil); err != nil {
		o.log.Warn("container sweep: remove on runner", "runner", h.runnerID(), "err", err)
		return
	}
	if len(stale.Names) > 0 {
		o.log.Info("container sweep: removed containers of ended runs and checks on a runner", "runner", h.runnerID(), "containers", stale.Names)
	}
}

// noteRunnerEgressBlocked records a destination a runner's gateway refused
// (the runner reports each once, and at most maxEgressBlockNotes), on its
// event stream or answering the sweep's gateway call.
func (o *Orchestrator) noteRunnerEgressBlocked(ctx context.Context, run model.Run, b runnerapi.EgressBlock) {
	b.Host, b.Reason = truncateRunes(b.Host, 255), truncateRunes(b.Reason, 300)
	key := net.JoinHostPort(b.Host, strconv.Itoa(b.Port))
	o.log.Info("container egress refused", "task", run.TaskID, "run", run.ID, "runner", run.RunnerID, "host", b.Host, "port", b.Port, "reason", b.Reason)
	o.timeline(ctx, run.TaskID, run.ID, "container.egress_blocked", map[string]any{
		"host": b.Host, "port": b.Port, "reason": b.Reason, "runner": run.RunnerID,
	})
	o.appendRunStatus(ctx, run.TaskID, run.ID, msgEgressRefused, i18n.Args{"destination": key, "reason": b.Reason})
}
