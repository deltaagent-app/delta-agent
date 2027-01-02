package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
)

// With [container] enabled every task agent runs in a Docker or Podman
// container instead of on the host. The run's wrapper (the same PATH
// mechanism as the task scope, taskscope.go) starts `<engine> run` with:
//
//   - the workspace and the repository's git directory bind-mounted at their
//     own paths, read/write, with the git directory's hooks and config
//     read-only: a hook or core.fsmonitor the agent wrote there would
//     otherwise run on the host the next time Delta Agent or the operator runs
//     git;
//   - a home of its own (config.ContainerConfig.Home) mounted at its host
//     path and set as $HOME. The agents sign in there once (`platform
//     container login`), unless Delta Agent holds the Claude account's sign-in
//     (agent_logins.go), and write their transcripts there, which the server
//     reads like the agent user's home view;
//   - the run's environment passed by name (DELTA_AGENT_AGENT_ENV), never by
//     value, so a secret never reaches the engine's command line;
//   - [task_scope]'s memory limits and [container] cpus;
//   - the image the task's project uses (containerPlan): its repository's
//     devcontainer (an image, a Dockerfile or a Compose service, with its
//     features installed) or the image its settings name, with the agent
//     CLIs added, else the instance's default image
//     (container/project_image.go);
//   - for a run whose agent runs its commands in its own bubblewrap sandbox
//     (cliSandboxed: Claude in Sandboxed, Codex in every mode but Full
//     auto), a seccomp profile that lets bubblewrap create namespaces and an
//     unmasked /proc (container.NestedSandboxOptions). Before the agent is
//     typed, a probe container with the same options proves the sandbox
//     runs (ensureContainerSandbox); otherwise the start fails with
//     bubblewrap's reason instead of every command failing later.
//
// The engine runs under a link named after the agent (<wrapper dir>/
// .container/claude -> docker): herdr and the built-in host recognise an
// agent by the name of the pane's foreground process, which would otherwise
// be "docker". Docker and Podman ignore the name they run under.
//
// The start fails closed: when the container cannot be prepared, the task
// fails with the reason instead of running the agent on the host.

// containerProbeTTL is how long a found runtime is trusted before Find asks
// the engine again. A failure is never cached.
const containerProbeTTL = 5 * time.Minute

// containerBuildTimeout bounds building the built-in image or pulling a
// custom one during a start.
const containerBuildTimeout = 20 * time.Minute

// containerProjectBuildTimeout bounds making a project's image: the
// built-in image when missing, the devcontainer's own build, the agent
// layer.
const containerProjectBuildTimeout = 60 * time.Minute

// containerNamePrefix starts the name of every task container; the run id
// follows it, so the sweep can tell which run a container belongs to.
const containerNamePrefix = "platform-"

// containerLabelInstance marks the containers of this Delta Agent instance (its
// data directory), so two instances on one machine never sweep each other's.
const containerLabelInstance = "dev.platform.instance"

// containerFind is container.Find behind a variable for tests.
var containerFind = container.Find

// containerState caches the runtime and serialises image builds.
type containerState struct {
	mu    sync.Mutex
	rt    container.Runtime
	found time.Time
	key   string
	// build is held while the image is checked and built or pulled, so
	// concurrent starts build it once.
	build sync.Mutex
	// sweeping is set while a container sweep runs.
	sweeping atomic.Bool
	// sandboxOK holds when a probe last passed: a nested sandbox by engine,
	// image and agent (ensureContainerSandbox), a gateway by engine, image
	// and mode (ensureContainerGateway); guarded by mu. A failure is never
	// cached.
	sandboxOK map[string]time.Time
	// api builds the API handler a run's gateway serves (SetContainerAPI);
	// gateways are the open gateways by run id (container_gateway.go). Both
	// guarded by mu.
	api      func(taskID string) http.Handler
	gateways map[string]*runGateway
	// checks names the check containers this process is running
	// (checkcontainer.go); guarded by mu. The sweep removes any other.
	checks map[string]struct{}
}

// containerLaunch is what one run's container is.
type containerLaunch struct {
	Runtime container.Runtime
	Name    string
	// Plan is the image the container starts from and how it is made.
	Plan container.ImagePlan
	// ProjectID is the project Plan is for: the registry logins that reach
	// it download its private features. Empty for the instance's image.
	ProjectID string
	// SandboxProfile is set when the agent runs its commands in its own
	// bubblewrap sandbox: the container's seccomp profile. Agent and Binary
	// then say which probe proves the sandbox runs.
	SandboxProfile string
	Agent          string
	Binary         string
	// Gateway is the run's gateway on the full and allowlist networks
	// (container_gateway.go); APIURL is DELTA_AGENT_URL inside the container
	// then. Both empty on the host network.
	Gateway *runGateway
	APIURL  string
	// Runner is the runner the container runs on (runner_container.go),
	// nil for this machine; RunnerImage names its image there,
	// RunnerGateway is set when the runner serves the run a gateway, and
	// RunnerRelay names the run's relay container there when the gateway
	// takes the relay transport.
	Runner        *host
	RunnerImage   runnerapi.ContainerImage
	RunnerGateway bool
	RunnerRelay   string
	// Recipe is the sandbox recipe the container starts from, nil in a
	// project without the switch (sandbox_recipe.go).
	Recipe *model.SandboxRecipe
}

// containerEnabled reports whether agents run in containers.
func (o *Orchestrator) containerEnabled() bool { return o.conf().Container.Enabled }

// refuseOpenListener fails a container on the full network that would
// reach Delta Agent's own listener while that takes no token: an agent there
// could drive Delta Agent as the operator, past its container and its run
// token. An engine in a VM forwards host.docker.internal (or
// host.containers.internal) to this machine's loopback, and a listener
// beyond the loopback is reached through the engine's gateway address. The
// allowlist network has no network to reach it with, and the host network
// shares this machine's by the operator's choice.
//
// network is the one the container gets, as [container] network names it.
func (o *Orchestrator) refuseOpenListener(rt container.Runtime, network string) error {
	cfg := o.conf()
	if network != config.ContainerNetworkFull || cfg.Server.Token != "" || cfg.Server.TokenSHA256 != "" {
		return nil
	}
	how, reached := container.ListenerReach(rt, cfg.Server.Addr)
	if !reached {
		return nil
	}
	return fmt.Errorf("a container on the full network reaches Delta Agent's own listener %s (%s), "+
		"which takes no token, so an agent there could use Delta Agent as you: "+
		"set [server] token (or token_sha256), or use [container] network = \"allowlist\"", cfg.Server.Addr, i18n.Render(how))
}

// containerRuntime is the configured engine, asked again after
// containerProbeTTL.
func (o *Orchestrator) containerRuntime(ctx context.Context) (container.Runtime, error) {
	preferred := o.conf().Container.Runtime
	o.ctr.mu.Lock()
	if o.ctr.key == preferred && !o.ctr.found.IsZero() && time.Since(o.ctr.found) < containerProbeTTL {
		rt := o.ctr.rt
		o.ctr.mu.Unlock()
		return rt, nil
	}
	o.ctr.mu.Unlock()
	rt, err := containerFind(ctx, preferred)
	if err != nil {
		return container.Runtime{}, err
	}
	o.ctr.mu.Lock()
	o.ctr.rt, o.ctr.found, o.ctr.key = rt, time.Now(), preferred
	o.ctr.mu.Unlock()
	return rt, nil
}

// containerDefaultPlan is the instance's image: [container] image, else
// Delta Agent's built-in one. Tasks without a project run in it, and so do the
// one-off agent calls (opencode api, codex --help), whose CLIs a project
// image copies from the built-in image.
func (o *Orchestrator) containerDefaultPlan() container.ImagePlan {
	return container.DefaultPlan(o.conf().Container.Image)
}

// containerPlan is the image a project's task containers run in, decided
// by its settings and its repository's devcontainer. A task without a
// project runs in the default image. An error (a broken definition, an
// image that is not a reference) fails the start: the task must not run in
// an image without the project's toolchain as if nothing were wrong.
func (o *Orchestrator) containerPlan(ctx context.Context, projectID string, rt container.Runtime) (container.ImagePlan, error) {
	if projectID == "" || o.st == nil {
		return o.containerDefaultPlan(), nil
	}
	p, err := o.st.GetProject(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		return o.containerDefaultPlan(), nil
	}
	if err != nil {
		return container.ImagePlan{}, err
	}
	plan, err := container.ResolveImage(ctx, projectImageRequest(*p, o.conf().Container, rt))
	if err != nil {
		return container.ImagePlan{}, fmt.Errorf("%w (fix it, or choose another container image in the project's settings)", err)
	}
	return plan, nil
}

// containerPlanForTask is containerPlan for the task's project, and that
// project.
func (o *Orchestrator) containerPlanForTask(ctx context.Context, taskID string, rt container.Runtime) (container.ImagePlan, string, error) {
	if taskID == "" || o.st == nil {
		return o.containerDefaultPlan(), "", nil
	}
	task, err := o.st.GetTask(ctx, taskID)
	if errors.Is(err, store.ErrNotFound) {
		return o.containerDefaultPlan(), "", nil
	}
	if err != nil {
		return container.ImagePlan{}, "", err
	}
	plan, err := o.containerPlan(ctx, task.ProjectID, rt)
	return plan, task.ProjectID, err
}

// projectImageRequest is what decides p's image under [container] c. The
// agent runs as the server's uid (or as the container's root under a
// rootless Docker), so a layered image names that user with the groups of
// the user the image is made for, the container home as its home, and
// chowns that user's files to it.
func projectImageRequest(p model.Project, c config.ContainerConfig, rt container.Runtime) container.ImageRequest {
	return container.ImageRequest{
		Source: p.ContainerImageSource, Image: p.ContainerImage,
		ProjectDir: p.Path, DefaultImage: c.Image,
		UID: os.Getuid(), GID: os.Getgid(), AgentRoot: rt.AgentIsRoot(), Home: c.Home,
	}
}

// ProjectContainerImage reports the image the project's task containers
// run in: what it is, where it comes from, what of a devcontainer is not
// used, and, with isolation on, whether the engine has it.
func (o *Orchestrator) ProjectContainerImage(ctx context.Context, id string) (*model.ProjectContainerImage, error) {
	p, err := o.st.GetProject(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	cfg := o.conf()
	out := &model.ProjectContainerImage{Enabled: cfg.Container.Enabled, Source: p.ContainerImageSource}
	if p.ContainerImageSource == model.ContainerImageNamed {
		out.Base = p.ContainerImage
	}
	var rt container.Runtime
	var rtErr error
	if cfg.Container.Enabled {
		rt, rtErr = o.containerRuntime(ctx)
	}
	plan, err := container.ResolveImage(ctx, projectImageRequest(*p, cfg.Container, rt))
	if err != nil {
		out.Error = err.Error()
		return out, nil
	}
	out.Image, out.Kind, out.Base = plan.Image, plan.Kind, plan.Base
	out.Definition, out.Dockerfile = plan.Definition, plan.Dockerfile
	out.Notes, out.NotesMsg = plan.Notes, plan.NotesMsg
	out.ComposeFiles, out.Service = plan.ComposeFiles, plan.Service
	for _, ref := range plan.Features {
		out.Features = append(out.Features, model.ContainerFeature{Ref: ref})
	}
	if !out.Enabled {
		return out, nil
	}
	if rtErr != nil {
		out.Status, out.StatusError = "unknown", rtErr.Error()
		return out, nil
	}
	out.Runtime = rt.Name
	status, err := container.ImageStatus(ctx, rt, plan)
	if err != nil {
		out.Status, out.StatusError = "unknown", err.Error()
		return out, nil
	}
	out.Status = status
	if plan.FeaturesImage != "" && status != container.StatusMissing {
		// What the built image installed: versions, digests, dependencies.
		if rec, err := container.ImageFeatures(ctx, rt, plan.FeaturesImage); err == nil && rec != nil {
			out.Features = installedFeatures(rec)
			if len(rec.NotesMsg) > 0 {
				for len(out.NotesMsg) < len(out.Notes) {
					out.NotesMsg = append(out.NotesMsg, nil)
				}
				out.NotesMsg = append(out.NotesMsg, rec.NotesMsg...)
			}
			out.Notes = append(out.Notes, rec.Notes...)
		}
	}
	return out, nil
}

// installedFeatures is a features image's record as the API reports it.
func installedFeatures(rec *container.FeatureRecord) []model.ContainerFeature {
	out := make([]model.ContainerFeature, 0, len(rec.Features))
	for _, f := range rec.Features {
		out = append(out, model.ContainerFeature{
			Ref: f.Ref, ID: f.ID, Version: f.Version, Resolved: f.Resolved, Dependency: f.Dependency,
		})
	}
	return out
}

// containerInstance labels this instance's containers.
func containerInstance(dataDir string) string { return container.Instance(dataDir) }

// containerName is the container of one run.
func containerName(runID string) string {
	return containerNamePrefix + unitSafe(runID)
}

// prepareRunScope writes the run's wrapper: a container launch when
// [container] is enabled, otherwise the task scope (or agent user) wrapper.
// A run with a sandbox recipe starts in a container, in bubblewrap or not at
// all.
func (o *Orchestrator) prepareRunScope(ctx context.Context, h *host, task model.Task, run model.Run) (*taskScope, error) {
	scope, err := o.makeRunScope(ctx, h, task, run)
	if err == nil && run.Sandbox.OwnGit() {
		task.RunnerID = h.runnerID()
		o.offerSubtaskBranches(ctx, task)
	}
	return scope, err
}

// makeRunScope is prepareRunScope without the subtasks' branches.
func (o *Orchestrator) makeRunScope(ctx context.Context, h *host, task model.Task, run model.Run) (*taskScope, error) {
	if run.Sandbox != nil {
		if h == nil {
			return nil, errSandboxOldRunner
		}
		bwrap, err := o.sandboxBubblewrap(ctx, h.runnerID())
		if err != nil {
			return nil, err
		}
		if bwrap != "" {
			scope, err := o.prepareBoxScope(ctx, bwrap, task, run)
			if err != nil {
				return nil, fmt.Errorf("sandbox: %w", err)
			}
			return scope, nil
		}
	}
	if h == nil {
		// A runner of an older build starts its agents without a wrapper:
		// no task scope. A container or agent user was refused before the
		// start (refuseRunnerStart).
		return nil, nil
	}
	if o.containerEnabled() {
		var (
			scope *taskScope
			err   error
		)
		if h.remote() {
			scope, err = o.prepareRunnerContainerScope(ctx, h, task, run)
		} else {
			scope, err = o.prepareContainerScope(ctx, h, task, run)
		}
		if err != nil {
			return nil, fmt.Errorf("container: %w", err)
		}
		return scope, nil
	}
	// An agent without the sandbox works in the repository itself: what an
	// earlier run left in a Git folder of its own comes in, and that goes.
	if _, err := o.taskGitSpec(ctx, h, task, run); err != nil {
		return nil, err
	}
	return o.prepareTaskScopeOn(ctx, h, task, run)
}

// prepareContainerScope writes the wrapper that starts run's agent in its
// container. Every failure is returned: the agent must not run on the host.
func (o *Orchestrator) prepareContainerScope(ctx context.Context, h *host, task model.Task, run model.Run) (*taskScope, error) {
	cfg := o.conf()
	dataDir := strings.TrimSpace(cfg.Storage.DataDir)
	if dataDir == "" {
		return nil, errors.New("no data directory")
	}
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		return nil, err
	}
	// A recipe's run has no network but its gateway, or the direct one its
	// project chose, whatever [container] network says.
	recipe := run.Sandbox
	gwMode, network, named := o.containerGatewayMode(), o.containerSpecNetwork(), cfg.Container.Network
	if recipe != nil {
		gwMode, network = recipeNetwork(recipe)
		named = gwMode
	}
	if err := o.refuseOpenListener(rt, named); err != nil {
		return nil, err
	}
	home, homeMounts, err := o.containerRunHome(ctx, h, task, run)
	if err != nil {
		return nil, err
	}
	cwd := filepath.Clean(workspaceCwd(task, run))
	own, err := o.taskGitSpec(ctx, o.localHost(), task, run)
	if err != nil {
		return nil, err
	}
	defer o.lockTaskGit(task.ID)()
	mounts, err := o.containerMounts(ctx, cwd, own)
	if err != nil {
		return nil, err
	}
	if recipe != nil {
		if mounts, err = sandbox.Mounts(recipe, mounts, cwd); err != nil {
			return nil, err
		}
	}
	mounts = append(mounts, homeMounts...)
	if recipe != nil {
		over, err := o.overSharedHome(home)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, over...)
	}
	plan, err := o.containerPlan(ctx, task.ProjectID, rt)
	if err != nil {
		return nil, fmt.Errorf("image: %w", err)
	}
	if recipe.ApartHome() && plan.AgentGroups() {
		// The image's passwd names the home every container shares, which is
		// the run's here.
		mounts = append(mounts, container.Mount{Source: home, Target: cfg.Container.Home})
	}
	// The run's gateway serves Delta Agent's API to the agent and, on the
	// allowlist network, is its only way out.
	var gw *runGateway
	if gwMode != "" {
		if recipe != nil {
			gw, err = o.openRecipeGateway(task.ID, run.ID, recipe, container.Transport(rt))
		} else {
			gw, err = o.openRunGateway(task.ID, run.ID, run.AgentKind, gwMode, container.Transport(rt))
		}
		if err != nil {
			return nil, fmt.Errorf("container gateway: %w", err)
		}
		mounts = append(mounts, o.gatewayMount(gw))
	}
	name := containerName(run.ID)
	spec := container.Spec{
		Name: name,
		Labels: map[string]string{
			containerLabelInstance: containerInstance(dataDir),
			"dev.platform.task":    task.ID,
			"dev.platform.run":     run.ID,
			"dev.platform.agent":   run.AgentKind,
		},
		TTY:     run.Transport == "",
		Stdin:   run.Transport != "",
		Workdir: cwd,
		Home:    home,
		Env:     containerEnv(rt),
		Mounts:  mounts,
		Network: network,
		UID:     os.Getuid(),
		GID:     os.Getgid(),
		CPUs:    cfg.Container.CPUs,
		// A project image names the agent's groups; the engine gives
		// them only to a container run as the bare uid.
		AgentGroups: plan.AgentGroups(),
	}
	if gw != nil && gw.mode == gatewayAllowlist {
		spec.Env = append(spec.Env, container.ProxyEnv()...)
	}
	if task.ProjectID != "" {
		spec.Labels["dev.platform.project"] = task.ProjectID
	}
	if o.runCLISandboxed(run) {
		profile, err := container.WriteSandboxProfile(filepath.Join(dataDir, "container"))
		if err != nil {
			return nil, err
		}
		spec.SandboxProfile = profile
	}
	if recipe != nil {
		recipeLimits(&spec, recipe)
	} else {
		containerLimits(&spec, cfg.TaskScope)
	}
	if rt.NeedsPasswd() {
		userFile, groupFile, err := container.WriteUserFiles(taskhome.PasswdDir(home, filepath.Join(dataDir, "container")), home)
		if err != nil {
			return nil, err
		}
		spec.UserFile, spec.GroupFile = userFile, groupFile
	}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return nil, err
	}

	binary := filepath.Base(o.agentBinary(run.AgentKind))
	if binary == "" || binary == "." || binary == string(os.PathSeparator) {
		return nil, fmt.Errorf("agent binary %q has no name", o.agentBinary(run.AgentKind))
	}
	dir := filepath.Join(dataDir, "task-scope", fsSafe(task.ID), "bin")
	linkDir := filepath.Join(dir, ".container")
	if err := os.MkdirAll(linkDir, 0o700); err != nil {
		return nil, fmt.Errorf("create wrapper directory: %w", err)
	}
	link := filepath.Join(linkDir, binary)
	if err := replaceSymlink(rt.Binary, link); err != nil {
		return nil, fmt.Errorf("link the container runtime as %s: %w", binary, err)
	}
	body := containerWrapperScript(rt.Name, link, opts, plan.Image, binary, gw != nil, container.EngineEnv())
	for _, wrapperName := range agentWrapperNames(run.AgentKind, o.agentBinary(run.AgentKind), o.localHost().typesKind()) {
		if err := writeTaskScopeFile(filepath.Join(dir, wrapperName), body); err != nil {
			return nil, fmt.Errorf("install wrapper: %w", err)
		}
	}
	launch := &containerLaunch{
		Runtime: rt, Name: name, Plan: plan, ProjectID: task.ProjectID,
		SandboxProfile: spec.SandboxProfile, Agent: run.AgentKind, Binary: binary,
		Gateway: gw, Recipe: recipe,
	}
	if gw != nil {
		launch.APIURL = container.GatewayURL()
	}
	return &taskScope{Dir: dir, Binary: binary, Container: launch}, nil
}

// runCLISandboxed reports whether run's agent runs its commands in its own
// bubblewrap sandbox. A custom agent has no mode mapping and never does, and a
// run with a recipe has Delta Agent's sandbox instead.
func (o *Orchestrator) runCLISandboxed(run model.Run) bool {
	if startsUnchecked(run) {
		return false
	}
	if _, custom := o.conf().CustomAgent(run.AgentKind); custom {
		return false
	}
	mode := run.PermissionMode
	if mode == "" {
		mode = model.PermissionCLI
	}
	return cliSandboxed(run.AgentKind, mode)
}

// containerSandboxProfilePath is where WriteSandboxProfile puts the profile.
func (o *Orchestrator) containerSandboxProfilePath() string {
	return filepath.Join(o.conf().Storage.DataDir, "container", container.SandboxProfileName)
}

// containerRuntimeGuess names the engine without asking it: the one last
// found, else the configured one, else podman when installed, else docker,
// which is the order containerRuntime finds them in. For display only.
func (o *Orchestrator) containerRuntimeGuess() container.Runtime {
	o.ctr.mu.Lock()
	found := o.ctr.rt
	o.ctr.mu.Unlock()
	if found.Name != "" {
		return found
	}
	if name := o.conf().Container.Runtime; name != "" {
		return container.Runtime{Name: name}
	}
	if _, err := exec.LookPath(container.Podman); err == nil {
		return container.Runtime{Name: container.Podman}
	}
	return container.Runtime{Name: container.Docker}
}

// sandboxProbeTimeout bounds one nested-sandbox probe container.
const sandboxProbeTimeout = 60 * time.Second

// ensureContainerSandbox proves, before the agent is typed, that the agent's
// own sandbox runs in a container like the run's: Claude Code's needs
// bubblewrap and socat and a bubblewrap that can set up its namespaces;
// Codex's is checked by `codex sandbox -- true`, which runs Codex's own
// sandbox (its bundled bubblewrap when the image has none). A pass is
// trusted for containerProbeTTL per engine, image and agent. A failure
// returns bubblewrap's reason: without the check, Claude would start and
// then fail every command, and Codex too.
func (o *Orchestrator) ensureContainerSandbox(ctx context.Context, l *containerLaunch) error {
	if l == nil || l.SandboxProfile == "" {
		return nil
	}
	key := l.Runtime.Binary + "\x00" + l.Plan.Image + "\x00" + l.Agent
	if l.Runner != nil {
		key = l.Runner.runnerID() + "\x00" + key
	}
	o.ctr.mu.Lock()
	passed := o.ctr.sandboxOK[key]
	o.ctr.mu.Unlock()
	if !passed.IsZero() && time.Since(passed) < containerProbeTTL {
		return nil
	}
	argv := container.SandboxProbe()
	if l.Agent == transcript.AgentCodex {
		argv = []string{l.Binary, "sandbox", "--", "true"}
	}
	pctx, cancel := context.WithTimeout(ctx, sandboxProbeTimeout)
	defer cancel()
	var err error
	if l.Runner != nil {
		err = o.runRunnerSandboxProbe(pctx, l, argv)
	} else {
		_, err = o.runContainerOnce(pctx, "", "", l, argv...)
	}
	if err != nil {
		label := l.Agent
		if spec, ok := agentSpecFor(l.Agent); ok {
			label = spec.Label
		}
		return fmt.Errorf("%s runs its commands in its own sandbox (bubblewrap) in this permission mode, "+
			"and that sandbox cannot run in this container (`delta-agent doctor` checks it): %w", label, err)
	}
	o.ctr.mu.Lock()
	if o.ctr.sandboxOK == nil {
		o.ctr.sandboxOK = map[string]time.Time{}
	}
	o.ctr.sandboxOK[key] = time.Now()
	o.ctr.mu.Unlock()
	return nil
}

// containerEnv are the variables every task container of rt gets: the
// terminal and locale names a TUI needs, copied from the pane, and Claude
// Code's temporary folder moved out of /tmp. A mount below /tmp/claude-<uid>
// (a project in an agent's scratchpad) makes the engine create that folder
// owned by root, and Claude Code then refuses to start.
//
// Under a rootless Docker the agent is the container's root, and Claude Code
// refuses Full auto (bypassPermissions) to root unless IS_SANDBOX says it
// runs in a sandbox, which a container whose root is the operator is.
func containerEnv(rt container.Runtime) []string {
	env := append(append([]string(nil), agentKeepEnv...), "CLAUDE_CODE_TMPDIR=/var/tmp")
	if rt.AgentIsRoot() {
		env = append(env, "IS_SANDBOX=1")
	}
	return env
}

// containerLimits copies [task_scope]'s memory limits into spec: memory_max
// is the hard limit, memory_high the soft reservation, and swap the limit
// plus memory_swap_max. With the task scope off there are none.
func containerLimits(spec *container.Spec, ts config.TaskScopeConfig) {
	if !ts.TaskScopeEnabled() || ts.MemoryMax == "" {
		return
	}
	spec.Memory = ts.MemoryMax
	max, ok := config.SizeBytes(ts.MemoryMax)
	if !ok {
		return
	}
	if high, ok := config.SizeBytes(ts.MemoryHigh); ok && high > 0 && high <= max {
		spec.MemoryReservation = ts.MemoryHigh
	}
	if swap, ok := config.SizeBytes(ts.MemorySwapMax); ok {
		spec.MemorySwap = strconv.FormatUint(max+swap, 10)
	}
}

// containerMounts are the workspace and the repository's git directory at
// their own paths, with what only the host may change in it on top: .git
// itself, the hooks and the config (gitguard.Repo). It refuses a workspace
// whose repository is not the one recorded for it, and one that would show the
// container Delta Agent's own state.
//
// A task with a key gets a Git folder of its own instead (gitguard.TaskRepo).
// It lies in the data directory; its agent sees that one folder of it.
func (o *Orchestrator) containerMounts(ctx context.Context, cwd string, own gitguard.TaskSpec) ([]container.Mount, error) {
	if !filepath.IsAbs(cwd) || !isDir(cwd) {
		return nil, fmt.Errorf("workspace %s is not a folder", cwd)
	}
	repo, err := o.guard.Mounts(ctx, cwd, own)
	if err != nil {
		return nil, err
	}
	trees := []string{cwd}
	if repo.Outside {
		trees = append(trees, repo.CommonDir)
	}
	if err := o.refuseStateExposure("a container", trees); err != nil {
		return nil, err
	}
	mounts := make([]container.Mount, 0, len(trees)+len(repo.Mounts))
	for _, t := range trees {
		mounts = append(mounts, container.Mount{Source: t})
	}
	for _, m := range repo.Mounts {
		mounts = append(mounts, container.Mount{Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	return mounts, nil
}

// refuseStateExposure fails a start whose mounted or granted trees would
// reach the server's own state: a workspace or git directory that contains
// the data directory, the database or the secrets key. who names what would
// get them in the message.
func (o *Orchestrator) refuseStateExposure(who string, trees []string) error {
	return o.refuseStateExposureOn(context.Background(), o.localHost(), who, trees)
}

// refuseStateExposureOn is refuseStateExposure on the machine h: on a
// runner its state is the runner's data directory.
func (o *Orchestrator) refuseStateExposureOn(ctx context.Context, h *host, who string, trees []string) error {
	state := o.statePaths()
	if h.remote() {
		state = []string{h.dataDir()}
	}
	for _, tree := range trees {
		for _, p := range state {
			if strings.TrimSpace(p) == "" {
				continue
			}
			if within(h.resolve(ctx, p), h.resolve(ctx, tree)) {
				if h.remote() {
					return fmt.Errorf("%s: workspace %s contains the runner's data directory (%s); "+
						"use a project folder that does not hold it", who, tree, p)
				}
				return fmt.Errorf("%s: workspace %s contains the server's state (%s); "+
					"use a project folder that does not hold Delta Agent's data directory, database or secrets key", who, tree, p)
			}
		}
	}
	return nil
}

// statePaths are the server's own state: the data directory, the database
// and the secrets key. No container mount or image build context may hold
// them.
func (o *Orchestrator) statePaths() []string {
	cfg := o.conf()
	state := []string{cfg.Storage.DataDir, cfg.Server.DB}
	if key, err := o.keyPath(); err == nil {
		state = append(state, key)
	}
	return state
}

// replaceSymlink points link at target, replacing whatever is there.
func replaceSymlink(target, link string) error {
	if cur, err := os.Readlink(link); err == nil && cur == target {
		return nil
	}
	tmp := link + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// containerWrapperScript is the wrapper's POSIX sh source. It first sets
// the variables that choose the engine as engineEnv says the server has
// them (container.EngineEnv: "NAME=value" set, "NAME" unset): the pane's
// environment, or a rc file, may name another engine than the one the
// server probed, which would run the container there, and as another user
// (a rootful Docker's root for a rootless one's). It then adds an --env
// option for every variable DELTA_AGENT_AGENT_ENV names but those (the names
// were checked when the list was made and are checked again here), and
// execs the engine through link with opts, image and the agent's own
// arguments. relay starts the gateway relay in the container before the
// agent (container.RelayArgv).
func containerWrapperScript(engine, link string, opts []string, image, binary string, relay bool, engineEnv []string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString(taskScopeHeader)
	b.WriteString("# Runs the agent in a " + engine + " container that sees only this task's\n")
	b.WriteString("# workspace, the repository's git directory and the container home. The\n")
	b.WriteString("# engine runs under a link named after the agent, so the pane's foreground\n")
	b.WriteString("# process carries the agent's name.\n")
	b.WriteString("set -f\n")
	var unset, names []string
	for _, e := range engineEnv {
		name, value, set := strings.Cut(e, "=")
		if !envNameOK(name) {
			continue
		}
		names = append(names, name)
		if set {
			b.WriteString(name + "=" + shellQuote(value) + "; export " + name + "\n")
		} else {
			unset = append(unset, name)
		}
	}
	if len(unset) > 0 {
		b.WriteString("unset " + strings.Join(unset, " ") + "\n")
	}
	b.WriteString("platform_e=\n")
	b.WriteString("IFS=,\n")
	b.WriteString("for platform_v in ${" + envPlatformAgentEnv + ":-}; do\n")
	b.WriteString("  case \"$platform_v\" in ''|*[!A-Za-z0-9_]*) continue;; esac\n")
	if len(names) > 0 {
		b.WriteString("  case \"$platform_v\" in " + strings.Join(names, "|") + ") continue;; esac\n")
	}
	b.WriteString("  platform_e=\"$platform_e --env $platform_v\"\n")
	b.WriteString("done\n")
	b.WriteString("unset IFS\n")
	b.WriteString("exec " + shellQuote(link))
	for _, a := range opts {
		b.WriteString(" " + shellQuote(a))
	}
	b.WriteString(" $platform_e " + shellQuote(image))
	command := []string{binary}
	if relay {
		command = container.RelayArgv(binary)
	}
	for _, a := range command {
		b.WriteString(" " + shellQuote(a))
	}
	b.WriteString(" \"$@\"\n")
	return b.String()
}

// ensureContainerImage makes the run's image available before the agent
// starts: Delta Agent's own image is built (minutes, once per image version),
// a configured one pulled, and a project's image built from its
// devcontainer or named image with the agents added (container.EnsureImage).
// Concurrent starts wait for one build. The engine's output goes to
// <data dir>/container/build.log.
func (o *Orchestrator) ensureContainerImage(ctx context.Context, taskID, runID string, l *containerLaunch) error {
	if l.Runner != nil {
		return o.ensureRunnerContainerImage(ctx, taskID, runID, l)
	}
	o.ctr.build.Lock()
	defer o.ctr.build.Unlock()
	plan := l.Plan
	status, err := container.ImageStatus(ctx, l.Runtime, plan)
	if err != nil {
		return fmt.Errorf("inspect image %s: %w", plan.Image, err)
	}
	if status == container.StatusReady {
		return nil
	}
	dir := filepath.Join(o.conf().Storage.DataDir, "container")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(dir, "build.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	timeout := containerBuildTimeout
	if plan.Layered() {
		timeout = containerProjectBuildTimeout
	}
	bctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	verb := "build"
	if plan.Kind == container.KindConfigured {
		verb = "pull"
	}
	if taskID != "" {
		payload := map[string]any{
			"image": plan.Image, "runtime": l.Runtime.Name, "log": logPath, "source": plan.Kind,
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
		if status == container.StatusOutdated {
			payload["outdated"] = true
		}
		o.timeline(ctx, taskID, runID, "container.image_"+verb, payload)
	}
	o.log.Info("container: "+verb+" image", "image", plan.Image, "source", plan.Kind, "task", taskID)
	err = container.EnsureImage(bctx, l.Runtime, plan, container.BuildOptions{
		Out: logFile, ScratchDir: filepath.Join(dir, "build"), Protected: o.statePaths(),
		Logins: o.registryLoginsFor(l.ProjectID),
	})
	if err != nil {
		return fmt.Errorf("%w (see %s)", err, logPath)
	}
	if taskID != "" {
		o.timeline(ctx, taskID, runID, "container.image_ready", map[string]any{
			"image": plan.Image, "seconds": int(time.Since(start).Seconds()),
		})
	}
	return nil
}

// removeRunContainer removes a stopped run's container now instead of at the
// next sweep. Closing the pane hangs up the engine's client, which leaves a
// Podman container running (and a Docker one whose agent ignores the
// hang-up): its agent would go on working for up to a sweep interval after
// the task was stopped. The removal runs on its own goroutine, which Close
// waits for, so an engine that hangs does not hold up the stop; one that
// fails leaves the container to the sweep.
func (o *Orchestrator) removeRunContainer(runID string) {
	o.removeRunContainerOf(model.Run{ID: runID})
}

// removeRunContainerOf is removeRunContainer for run on the machine it ran
// on.
func (o *Orchestrator) removeRunContainerOf(run model.Run) {
	runID := run.ID
	if !o.containerEnabled() || runID == "" {
		return
	}
	if run.RunnerID != "" {
		o.removeRunnerRunContainer(run)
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
		rt, err := o.containerRuntime(ctx)
		if err != nil {
			o.log.Debug("container: remove a stopped run's container: no runtime", "run", runID, "err", err)
			return
		}
		name := containerName(runID)
		if err := container.Remove(ctx, rt, name); err != nil {
			o.log.Warn("container: remove a stopped run's container; the sweep retries", "container", name, "err", err)
			return
		}
		o.log.Debug("container: removed a stopped run's container", "container", name)
	}()
}

// startContainerSweep runs sweepContainers on its own goroutine, one pass
// at a time: an engine that hangs (a stopped Docker Desktop) must not hold
// up the sweep of the runs themselves.
func (o *Orchestrator) startContainerSweep(ctx context.Context) {
	if !o.containerEnabled() || !o.ctr.sweeping.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer o.ctr.sweeping.Store(false)
		ctx, cancel := context.WithTimeout(ctx, sweepPassTimeout)
		defer cancel()
		o.sweepContainers(ctx)
		o.sweepRunnerContainers(ctx)
	}()
}

// sweepContainers removes this instance's task containers whose run has
// ended, and check containers no check of this process is running. Closing
// a pane hangs up the engine's client, which ends a container whose agent
// exits on SIGHUP; one that ignores it would run on unseen, across server
// restarts too. On the relay transport it also removes the relay
// containers and volumes of ended runs and starts again those of live runs
// (sweepGatewayRelays).
func (o *Orchestrator) sweepContainers(ctx context.Context) {
	if !o.containerEnabled() || o.st == nil {
		return
	}
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		o.log.Debug("container sweep: no runtime", "err", err)
		return
	}
	dataDir := strings.TrimSpace(o.conf().Storage.DataDir)
	if dataDir == "" {
		return
	}
	names, err := container.Names(ctx, rt, containerLabelInstance+"="+containerInstance(dataDir))
	if err != nil {
		o.log.Debug("container sweep: list", "err", err)
		return
	}
	// Relay containers of ended runs go with the others; those of live
	// runs are started again when they are gone.
	stale := o.sweepGatewayRelays(ctx, rt, names)
	for _, name := range names {
		if _, relay := gatewayRelayKey(name); relay {
			continue
		}
		if strings.HasPrefix(name, checkContainerPrefix) {
			// A check's container lives as long as its check runs here;
			// one a previous process left behind runs unseen.
			if !o.checkContainerLive(name) {
				stale = append(stale, name)
			}
			continue
		}
		runID, ok := strings.CutPrefix(name, containerNamePrefix)
		if !ok || runID == "" {
			continue
		}
		run, err := o.st.GetRun(ctx, runID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if run == nil || run.EndedAt != nil {
			stale = append(stale, name)
		}
	}
	if len(stale) > 0 {
		if err := container.Remove(ctx, rt, stale...); err != nil {
			o.log.Warn("container sweep: remove", "containers", stale, "err", err)
			return
		}
		o.log.Info("container sweep: removed containers of ended runs", "containers", stale)
	}
	if container.Transport(rt) == container.TransportRelay {
		o.sweepGatewayVolumes(ctx, rt, containerLabelInstance+"="+containerInstance(dataDir))
	}
}

// runInContainer runs argv once in a container like a task's (no terminal):
// dir mounted with its git directory when set, else the container home as
// the working directory. It returns stdout.
func (o *Orchestrator) runInContainer(ctx context.Context, dir string, argv ...string) ([]byte, error) {
	return o.runContainerOnce(ctx, "", dir, nil, argv...)
}

// runContainerOnce is runInContainer in like's image, in a container that
// lets a CLI's own sandbox run inside it when like has a SandboxProfile.
// A nil like takes the configured image and the engine's defaults. home is a
// task's own home, "" for the one all tasks share.
func (o *Orchestrator) runContainerOnce(ctx context.Context, home, dir string, like *containerLaunch, argv ...string) ([]byte, error) {
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		return nil, err
	}
	spec, relay, err := o.oneShotSpec(ctx, rt, home, dir)
	if err != nil {
		return nil, err
	}
	spec.Labels = map[string]string{containerLabelInstance + ".api": containerInstance(o.conf().Storage.DataDir)}
	if relay {
		argv = container.RelayArgv(argv...)
	}
	if like != nil {
		spec.SandboxProfile = like.SandboxProfile
		spec.AgentGroups = like.Plan.AgentGroups()
	}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return nil, err
	}
	launch := &containerLaunch{Runtime: rt, Plan: o.containerDefaultPlan()}
	if like != nil {
		launch.Plan, launch.ProjectID = like.Plan, like.ProjectID
	}
	plan := launch.Plan
	if err := o.ensureContainerImage(ctx, "", "", launch); err != nil {
		return nil, err
	}
	args := append(append(opts, plan.Image), argv...)
	return containerOutput(ctx, rt.Binary, args...)
}

// oneShotSpec is a container like a task's without a terminal: dir mounted
// with its git directory (containerMounts) as the working directory when
// set, else the home; home as $HOME, or the container home when it is "";
// the configured network; the operator's ids. On the allowlist network it has
// no network but the shared gateway (sharedGateway), mounted with the proxy
// variables set, and relay is true: the caller runs its command through
// container.RelayArgv. Name, labels, other environment, limits and sandbox
// options are the caller's.
func (o *Orchestrator) oneShotSpec(ctx context.Context, rt container.Runtime, home, dir string) (spec container.Spec, relay bool, err error) {
	spec, err = o.baseOneShotSpec(ctx, rt, home, dir)
	if err != nil {
		return container.Spec{}, false, err
	}
	if o.containerGatewayMode() == gatewayAllowlist {
		gw, err := o.sharedGateway(container.Transport(rt))
		if err != nil {
			return container.Spec{}, false, fmt.Errorf("container gateway: %w", err)
		}
		if err := o.ensureGatewayRelay(ctx, rt, gw); err != nil {
			return container.Spec{}, false, fmt.Errorf("container gateway: %w", err)
		}
		spec.Mounts = append(spec.Mounts, o.gatewayMount(gw))
		spec.Env = append(spec.Env, container.ProxyEnv()...)
		relay = true
	}
	return spec, relay, nil
}

// baseOneShotSpec is oneShotSpec without a gateway: the caller mounts its
// own, or none.
func (o *Orchestrator) baseOneShotSpec(ctx context.Context, rt container.Runtime, home, dir string) (container.Spec, error) {
	if err := o.refuseOpenListener(rt, o.conf().Container.Network); err != nil {
		return container.Spec{}, err
	}
	cfg := o.conf()
	home = cmp.Or(home, cfg.Container.Home)
	if err := container.EnsureHome(home); err != nil {
		return container.Spec{}, err
	}
	spec := container.Spec{
		Workdir: home,
		Home:    home,
		Mounts:  []container.Mount{{Source: home}},
		Network: o.containerSpecNetwork(),
		UID:     os.Getuid(),
		GID:     os.Getgid(),
	}
	if dir != "" {
		dir = filepath.Clean(dir)
		mounts, err := o.containerMounts(ctx, dir, gitguard.TaskSpec{})
		if err != nil {
			return container.Spec{}, err
		}
		if o.guard.TaskIn(dir) {
			mounts = sandbox.ReadOnlyGit(mounts, dir)
		}
		spec.Workdir = dir
		spec.Mounts = append(mounts, spec.Mounts...)
	}
	if rt.NeedsPasswd() {
		userFile, groupFile, err := container.WriteUserFiles(taskhome.PasswdDir(home, filepath.Join(cfg.Storage.DataDir, "container")), home)
		if err != nil {
			return container.Spec{}, err
		}
		spec.UserFile, spec.GroupFile = userFile, groupFile
	}
	return spec, nil
}

// containerOutput runs the engine and returns stdout; stderr goes into the
// error. A seam for tests.
var containerOutput = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		if msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return []byte(stdout.String()), nil
}
