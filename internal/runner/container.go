package runner

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// Container isolation on this runner (runnerapi.FeatureContainer): the
// engine work the server does for its own containers, done here with the
// same library, for the server's policy (runnerapi/container.go).
//
// A run's gateway reaches its container by the engine's transport
// (container.Transport), as on the server (orchestrator/container_gateway.go):
// on an engine that runs containers on this machine's kernel the gateway
// listens on a Unix socket in a folder the container mounts; on one that
// runs them in a VM (Docker Desktop, a Podman machine), which such a socket
// does not cross, it listens on a TCP port on this machine's loopback, and
// the run's relay container (relayName) serves the socket in a volume of
// the same name, forwarding to that port through host.docker.internal or
// host.containers.internal. The port is kept in the gateway's folder, so a
// restarted runner listens on it again; the relay is started before the
// gateway probe, started again by the gateway call (which the server's
// sweep makes for every live run), and removed with the gateway.

const (
	// containerProbeTTL is how long a found engine is trusted.
	containerProbeTTL = 5 * time.Minute
	// containerBuildTimeout and containerProjectBuildTimeout bound an image
	// build: Delta Agent's own, and a project's with its base and features.
	containerBuildTimeout        = 20 * time.Minute
	containerProjectBuildTimeout = 60 * time.Minute
	// containerRunTimeout bounds a one-shot container without a bound of
	// its own.
	containerRunTimeout = 2 * time.Minute
	// containerLabelInstance labels the containers of one server.
	containerLabelInstance = "dev.platform.instance"
	// sharedGatewayKey names the proxy-only gateway of one-shot containers.
	sharedGatewayKey = "shared"
	// maxEgressBlocks caps the refused destinations a gateway reports.
	maxEgressBlocks = 20
	// gatewayModeFile and gatewayPortFile are kept in a gateway's folder:
	// the mode it was opened in, and on the relay transport the TCP port
	// it listens on, whose presence marks that transport.
	gatewayModeFile = "mode"
	gatewayPortFile = "port"
	// relayPrefix starts the names of relay containers and their volumes,
	// as on the server (orchestrator.gatewayRelayPrefix): a server whose
	// own sweep shares the engine takes them for relays, never for task
	// containers.
	relayPrefix = "platform-gw-"
	// relayLabel names the gateway a relay container or volume serves, and
	// relayLabelRunner the runner (its data directory's instance) that
	// started it.
	relayLabel       = "dev.platform.gateway"
	relayLabelRunner = "dev.platform.runner-instance"
)

// findEngine finds a container engine; a seam for tests.
var findEngine = container.Find

// safeKeyRE is a run id usable as a folder name.
var safeKeyRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// checkContainerRE is the name of a check's container (the server's
// checkContainerName): the check run's id after platform-check-.
var checkContainerRE = regexp.MustCompile(`^platform-check-[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// runnerContainers is the runner's container state.
type runnerContainers struct {
	mu       sync.Mutex
	rt       container.Runtime
	rtKey    string
	found    time.Time
	gateways map[string]*runnerGateway
	// build serialises image builds.
	build sync.Mutex
	// events wakes the event streams (events.go) when a gateway has
	// queued a refused destination.
	events eventSignal
}

// runnerGateway is one open gateway.
type runnerGateway struct {
	key  string
	dir  string
	mode string
	srv  *egress.Server
	// transport is container.TransportSocket or TransportRelay; port is
	// the relay transport's TCP port on this machine's loopback.
	transport string
	port      int
	// notify wakes the event streams.
	notify func()

	mu sync.Mutex
	// token is the hex SHA-256 of the run token the API admits.
	token   string
	blocked map[string]bool
	// refused is what a check says of it below its output.
	refused egress.Refusals
	pending []runnerapi.EgressBlock
	// gate takes the answers to asks, the questions without one
	// (sandbox_ask.go).
	gate *egress.Gateway
	asks []*gatewayAsk

	// relayMu serialises starting the relay container.
	relayMu sync.Mutex
}

// containerRoutes registers the container operations.
func (r *Runner) containerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+runnerapi.PathContainerPrepare, r.containerPrepare)
	mux.HandleFunc("POST "+runnerapi.PathContainerImage, r.containerImage)
	mux.HandleFunc("POST "+runnerapi.PathContainerRun, r.containerRun)
	mux.HandleFunc("POST "+runnerapi.PathContainerGateway, r.containerGateway)
	mux.HandleFunc("POST "+runnerapi.PathContainerList, r.containerList)
	mux.HandleFunc("POST "+runnerapi.PathContainerRemove, r.containerRemove)
	mux.HandleFunc("POST "+runnerapi.PathContainerAnswer, r.containerAnswer)
	mux.HandleFunc("POST "+runnerapi.PathSandboxReport, r.sandboxReport)
}

// engine is the engine the policy prefers, found again after
// containerProbeTTL.
func (r *Runner) engine(ctx context.Context, p runnerapi.ContainerPolicy) (container.Runtime, error) {
	r.ctr.mu.Lock()
	if r.ctr.rtKey == p.Runtime && !r.ctr.found.IsZero() && time.Since(r.ctr.found) < containerProbeTTL {
		rt := r.ctr.rt
		r.ctr.mu.Unlock()
		return rt, nil
	}
	r.ctr.mu.Unlock()
	rt, err := findEngine(ctx, p.Runtime)
	if err != nil {
		return container.Runtime{}, err
	}
	r.ctr.mu.Lock()
	r.ctr.rt, r.ctr.rtKey, r.ctr.found = rt, p.Runtime, time.Now()
	r.ctr.mu.Unlock()
	return rt, nil
}

// refuseOpenListener fails a container on the full network of an engine in
// a VM while the server's listener takes no token: such a server listens
// on its loopback only, so this runner reaches it through its own (the
// same machine, or a tunnel), and the engine forwards host.docker.internal
// to that loopback. An agent there could drive Delta Agent as the operator.
// The server refuses its own containers so (refuseOpenListener).
func refuseOpenListener(rt container.Runtime, p runnerapi.ContainerPolicy) error {
	if !p.OpenListener || p.Network != "full" || !rt.InVM() {
		return nil
	}
	return fmt.Errorf("a container on the full network reaches this runner's loopback through %s, and through it "+
		"the server, which takes no token, so an agent there could use Delta Agent as you: "+
		"set the server's [server] token (or token_sha256), or use [container] network = \"allowlist\"", container.RelayHost(rt))
}

// containerDir is the runner's folder for container files.
func (r *Runner) containerDir() string {
	return filepath.Join(r.opts.DataDir, "container")
}

// imagePlan resolves an image from the runner's checkout, with the
// policy's container home as the agent's home in a layered image.
func imagePlan(ctx context.Context, rt container.Runtime, p runnerapi.ContainerPolicy, img runnerapi.ContainerImage) (container.ImagePlan, error) {
	if img.ProjectDir == "" {
		return container.DefaultPlan(p.DefaultImage), nil
	}
	plan, err := container.ResolveImage(ctx, container.ImageRequest{
		Source: img.Source, Image: img.Image, ProjectDir: img.ProjectDir,
		DefaultImage: p.DefaultImage, UID: os.Getuid(), GID: os.Getgid(), AgentRoot: rt.AgentIsRoot(), Home: p.Home,
	})
	if err != nil {
		return container.ImagePlan{}, fmt.Errorf("%w (fix it, or choose another container image in the project's settings)", err)
	}
	return plan, nil
}

// planSummary is what the server is told of a plan.
func planSummary(plan container.ImagePlan) runnerapi.ContainerPlan {
	return runnerapi.ContainerPlan{
		Image: plan.Image, Kind: plan.Kind, Base: plan.Base, Definition: plan.Definition,
		Service: plan.Service, Features: plan.Features, Layered: plan.Layered(),
	}
}

// specNetwork is the engine network of the policy's network.
func specNetwork(network string) string {
	switch network {
	case "host":
		return container.NetworkHost
	case "allowlist":
		return container.NetworkNone
	}
	return ""
}

// gatewayMode is the gateway a container on network gets: "" on the host
// network.
func gatewayMode(network string) string {
	switch network {
	case "full", "allowlist":
		return network
	}
	return ""
}

// containerMounts are the workspace and its git directory at their own
// paths, with what only the host may change in it on top (gitguard.Repo). A
// workspace whose repository is not the one recorded for it is refused, and
// one that would show the container the runner's data directory.
//
// A task with a key gets a Git folder of its own instead (gitguard.TaskRepo).
func (r *Runner) containerMounts(ctx context.Context, cwd string, own gitguard.TaskSpec) ([]container.Mount, error) {
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("workspace %s is not a folder", cwd)
	}
	repo, err := r.guard.Mounts(ctx, cwd, own)
	if err != nil {
		return nil, err
	}
	trees := []string{cwd}
	if repo.Outside {
		trees = append(trees, repo.CommonDir)
	}
	for _, t := range trees {
		if within(r.opts.DataDir, t) {
			return nil, fmt.Errorf("%s contains the runner's data directory; a container may not see it", t)
		}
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

// within reports whether path is root or inside it.
func within(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// policyLimits copies the policy's limits into spec.
func policyLimits(spec *container.Spec, p runnerapi.ContainerPolicy) {
	spec.CPUs = p.CPUs
	spec.Memory, spec.MemoryReservation, spec.MemorySwap = p.Memory, p.MemoryReservation, p.MemorySwap
}

func (r *Runner) containerPrepare(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ContainerPrepareRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "cwd", in.Cwd) || !absolute(w, "home", in.Policy.Home) {
		return
	}
	if in.Name == "" || !safeKeyRE.MatchString(in.RunID) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "a container needs a name and a run id")
		return
	}
	ctx := req.Context()
	rt, err := r.engine(ctx, in.Policy)
	if err == nil {
		err = refuseOpenListener(rt, in.Policy)
	}
	if err != nil {
		writeContainerError(w, err)
		return
	}
	home := filepath.Clean(in.Policy.Home)
	homeMounts := []container.Mount{{Source: home}}
	var skipped []model.SandboxSkipped
	if in.Recipe.ApartHome() {
		var own taskhome.Home
		own, err = taskhome.Prepare(taskhome.Request{
			DataDir: r.opts.DataDir, UserHome: r.home, TaskID: in.TaskID, Agent: in.AgentKind, Account: in.Account, Recipe: in.Recipe,
		})
		home, homeMounts, skipped = own.Dir, own.Mounts, own.Skipped
		var signedOut *taskhome.NoSignInError
		if errors.As(err, &signedOut) {
			// The command takes the server's data directory otherwise.
			signedOut.DataDir = r.opts.DataDir
		}
	} else {
		err = container.EnsureHome(home)
	}
	if err != nil {
		writeContainerError(w, err)
		return
	}
	cwd := filepath.Clean(in.Cwd)
	var own gitguard.TaskSpec
	if in.Recipe.OwnGit() {
		own = gitguard.TaskSpec{Key: in.TaskID, Target: in.TargetBranch}
	}
	mounts, err := r.containerMounts(ctx, cwd, own)
	if err != nil {
		writeContainerError(w, err)
		return
	}
	mode := gatewayMode(in.Policy.Network)
	if in.Recipe != nil {
		if mounts, err = sandbox.Mounts(in.Recipe, mounts, cwd); err == nil && mode != recipeMode(in.Recipe) {
			err = fmt.Errorf("a sandbox recipe like this one needs the %s network", recipeMode(in.Recipe))
		}
		if err != nil {
			writeContainerError(w, err)
			return
		}
	}
	mounts = append(mounts, homeMounts...)
	if in.Recipe != nil && !in.Recipe.OwnHome() {
		over, err := sandbox.HideConnections(home, filepath.Join(r.containerDir(), "empty"))
		if err != nil {
			writeContainerError(w, err)
			return
		}
		mounts = append(mounts, over...)
	}
	plan, err := imagePlan(ctx, rt, in.Policy, in.Image)
	if err != nil {
		writeContainerError(w, fmt.Errorf("image: %w", err))
		return
	}
	if in.Recipe.ApartHome() && plan.AgentGroups() {
		// The image's passwd names the home every container shares, which is
		// the run's here.
		mounts = append(mounts, container.Mount{Source: home, Target: filepath.Clean(in.Policy.Home)})
	}
	// The relay container, on that transport, is started by the gateway
	// probe: it runs in the instance's image, which may need a build
	// first.
	var gw *runnerGateway
	if mode != "" {
		gw, err = r.openRunGateway(in.RunID, mode, container.Transport(rt), in.Policy, in.AgentKind, in.Recipe)
		if err != nil {
			writeContainerError(w, fmt.Errorf("container gateway: %w", err))
			return
		}
		mounts = append(mounts, r.gatewayMount(gw))
	}
	env := append([]string(nil), in.Env...)
	if rt.AgentIsRoot() {
		env = append(env, "IS_SANDBOX=1")
	}
	spec := container.Spec{
		Name: in.Name, Labels: in.Labels, TTY: !in.StdinOnly, Stdin: in.StdinOnly, Workdir: cwd, Home: home,
		Env: env, Mounts: mounts, Network: specNetwork(in.Policy.Network),
		UID: os.Getuid(), GID: os.Getgid(), AgentGroups: plan.AgentGroups(),
	}
	if gw != nil && gw.mode == "allowlist" {
		spec.Env = append(spec.Env, container.ProxyEnv()...)
	}
	policyLimits(&spec, in.Policy)
	out := runnerapi.ContainerPrepareResponse{
		Engine:    runnerapi.ContainerEngine{Name: rt.Name, Binary: rt.Binary, Rootless: rt.Rootless, Version: rt.Version},
		Plan:      planSummary(plan),
		EngineEnv: container.EngineEnv(),
		Gateway:   gw != nil, PersonalSkipped: skipped,
	}
	if in.Recipe.ApartHome() {
		out.Home = home
	}
	if gw != nil {
		out.Transport = gw.transport
		if gw.transport == container.TransportRelay {
			out.Relay = r.relayName(gw.key)
		}
	}
	if in.Sandboxed {
		profile, err := container.WriteSandboxProfile(r.containerDir())
		if err != nil {
			writeContainerError(w, err)
			return
		}
		spec.SandboxProfile, out.SandboxProfile = profile, profile
	}
	if rt.NeedsPasswd() {
		userFile, groupFile, err := container.WriteUserFiles(taskhome.PasswdDir(home, r.containerDir()), home)
		if err != nil {
			writeContainerError(w, err)
			return
		}
		spec.UserFile, spec.GroupFile = userFile, groupFile
	}
	if out.Opts, err = container.RunOptions(rt, spec); err != nil {
		writeContainerError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

// loginsOf is the lookup a build finds registry logins with.
func loginsOf(creds []runnerapi.RegistryCredential) container.RegistryLogins {
	if len(creds) == 0 {
		return nil
	}
	byRegistry := make(map[string]runnerapi.RegistryCredential, len(creds))
	for _, c := range creds {
		byRegistry[strings.ToLower(c.Registry)] = c
	}
	return func(_ context.Context, registry string) (*container.RegistryLogin, error) {
		c, ok := byRegistry[strings.ToLower(registry)]
		switch {
		case !ok:
			return nil, nil
		case c.Error != "":
			return nil, errors.New(c.Error)
		}
		return &container.RegistryLogin{Username: c.Username, Password: c.Password}, nil
	}
}

// ensureImage makes plan's image available, one build at a time.
func (r *Runner) ensureImage(ctx context.Context, rt container.Runtime, plan container.ImagePlan, logins []runnerapi.RegistryCredential, check bool) (runnerapi.ContainerImageResponse, error) {
	out := runnerapi.ContainerImageResponse{Plan: planSummary(plan)}
	r.ctr.build.Lock()
	defer r.ctr.build.Unlock()
	status, err := container.ImageStatus(ctx, rt, plan)
	if err != nil {
		return out, fmt.Errorf("inspect image %s: %w", plan.Image, err)
	}
	out.Status = status
	if status == container.StatusReady || check {
		return out, nil
	}
	dir := r.containerDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return out, err
	}
	out.Log = filepath.Join(dir, "build.log")
	logFile, err := os.OpenFile(out.Log, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return out, err
	}
	defer logFile.Close()
	timeout := containerBuildTimeout
	if plan.Layered() {
		timeout = containerProjectBuildTimeout
	}
	bctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out.Verb, out.Outdated = "build", status == container.StatusOutdated
	if plan.Kind == container.KindConfigured {
		out.Verb = "pull"
	}
	start := time.Now()
	r.log.Info("container: "+out.Verb+" image", "image", plan.Image, "source", plan.Kind)
	err = container.EnsureImage(bctx, rt, plan, container.BuildOptions{
		Out: logFile, ScratchDir: filepath.Join(dir, "build"), Protected: []string{r.opts.DataDir},
		Logins: loginsOf(logins),
	})
	out.Took = time.Since(start)
	if err != nil {
		return out, fmt.Errorf("%w (see %s on the runner)", err, out.Log)
	}
	return out, nil
}

func (r *Runner) containerImage(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ContainerImageRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	ctx := req.Context()
	rt, err := r.engine(ctx, in.Policy)
	if err != nil {
		writeContainerError(w, err)
		return
	}
	plan, err := imagePlan(ctx, rt, in.Policy, in.Image)
	if err != nil {
		writeContainerError(w, err)
		return
	}
	out, err := r.ensureImage(ctx, rt, plan, in.Logins, in.Check)
	if err != nil {
		writeContainerError(w, err)
		return
	}
	out.Engine = rt.Name
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func (r *Runner) containerRun(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ContainerRunRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "home", in.Policy.Home) {
		return
	}
	if len(in.Argv) == 0 {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "argv is empty")
		return
	}
	if in.Dir != "" && !absolute(w, "dir", in.Dir) {
		return
	}
	timeout := containerRunTimeout
	if in.TimeoutMS > 0 {
		timeout = time.Duration(in.TimeoutMS) * time.Millisecond
	}
	ctx := req.Context()
	rt, err := r.engine(ctx, in.Policy)
	if err == nil {
		err = refuseOpenListener(rt, in.Policy)
	}
	if err != nil {
		writeContainerError(w, err)
		return
	}
	var spec container.Spec
	var relay bool
	if in.Sandbox != nil {
		spec, relay, err = r.sandboxRunSpec(ctx, rt, in)
	} else {
		spec, relay, err = r.oneShotSpec(ctx, rt, in.Policy, in.Dir, in.GatewayRun, in.Logins)
	}
	if err != nil {
		writeContainerError(w, err)
		return
	}
	spec.Labels = map[string]string{containerLabelInstance + ".api": in.Policy.Instance}
	argv := in.Argv
	if relay {
		argv = container.RelayArgv(argv...)
	}
	plan, err := imagePlan(ctx, rt, in.Policy, in.Image)
	if err != nil {
		writeContainerError(w, err)
		return
	}
	spec.AgentGroups = plan.AgentGroups()
	if in.Sandboxed {
		if spec.SandboxProfile, err = container.WriteSandboxProfile(r.containerDir()); err != nil {
			writeContainerError(w, err)
			return
		}
	}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		writeContainerError(w, err)
		return
	}
	if _, err := r.ensureImage(ctx, rt, plan, in.Logins, false); err != nil {
		writeContainerError(w, err)
		return
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := append(append(opts, plan.Image), argv...)
	cmd := exec.CommandContext(rctx, rt.Binary, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		if msg != "" {
			err = fmt.Errorf("%w: %s", err, msg)
		}
		writeContainerError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerRunResponse{Stdout: []byte(stdout.String())})
}

// oneShotSpec is a one-shot container under the policy p: dir mounted at
// its own path with its git directory as its working directory when set,
// else the container home; the container home; the policy's network. With
// gatewayRun it mounts that run's gateway (the gateway probe); otherwise a
// container on the allowlist network gets the shared, proxy-only gateway,
// and relay says its command must run behind the relay
// (container.RelayArgv). On the relay transport the gateway's relay
// container is started first, in the instance's image, which logins may be
// needed for.
func (r *Runner) oneShotSpec(ctx context.Context, rt container.Runtime, p runnerapi.ContainerPolicy, dir, gatewayRun string, logins []runnerapi.RegistryCredential) (spec container.Spec, relay bool, err error) {
	home := filepath.Clean(p.Home)
	if err := container.EnsureHome(home); err != nil {
		return container.Spec{}, false, err
	}
	spec = container.Spec{
		Workdir: home, Home: home, Mounts: []container.Mount{{Source: home}},
		Network: specNetwork(p.Network), UID: os.Getuid(), GID: os.Getgid(),
	}
	if dir != "" {
		dir = filepath.Clean(dir)
		mounts, err := r.containerMounts(ctx, dir, gitguard.TaskSpec{})
		if err != nil {
			return container.Spec{}, false, err
		}
		if r.guard.TaskIn(dir) {
			mounts = sandbox.ReadOnlyGit(mounts, dir)
		}
		spec.Workdir = dir
		spec.Mounts = append(mounts, spec.Mounts...)
	}
	if rt.NeedsPasswd() {
		userFile, groupFile, err := container.WriteUserFiles(taskhome.PasswdDir(home, r.containerDir()), home)
		if err != nil {
			return container.Spec{}, false, err
		}
		spec.UserFile, spec.GroupFile = userFile, groupFile
	}
	switch {
	case gatewayRun != "":
		gw := r.gateway(gatewayRun)
		if gw == nil {
			return container.Spec{}, false, fmt.Errorf("run %s has no gateway on this runner", gatewayRun)
		}
		if err := r.ensureRelay(ctx, rt, gw, p, logins); err != nil {
			return container.Spec{}, false, fmt.Errorf("container gateway: %w", err)
		}
		spec.Mounts = append(spec.Mounts, r.gatewayMount(gw))
	case gatewayMode(p.Network) == "allowlist":
		policy, err := gatewayPolicy("allowlist", p, p.AgentKinds...)
		if err != nil {
			return container.Spec{}, false, fmt.Errorf("container gateway: %w", err)
		}
		gw, err := r.openGateway(sharedGatewayKey, "allowlist", false, container.Transport(rt), policy, false)
		if err == nil {
			err = r.ensureRelay(ctx, rt, gw, p, logins)
		}
		if err != nil {
			return container.Spec{}, false, fmt.Errorf("container gateway: %w", err)
		}
		spec.Mounts = append(spec.Mounts, r.gatewayMount(gw))
		spec.Env = append(spec.Env, container.ProxyEnv()...)
		relay = true
	}
	return spec, relay, nil
}

// checkContainer prepares a check's one-shot container
// (runnerapi.CheckContainer) and returns the engine's client that
// runs command in it with /bin/sh -c, in dir, as the server's own checks
// run in a container: the client gets the runner's environment without
// Delta Agent credentials, and the container is removed once the client has
// ended, since killing the client on a timeout or a cancel does not stop
// it. Every failure is returned: the check never runs on the runner's host
// instead.
//
// A check of a run with a sandbox recipe gets that recipe (sandbox_check.go).
func (r *Runner) checkContainer(ctx context.Context, c *runnerapi.CheckContainer, dir, command string) (_ checkrun.Process, err error) {
	if !checkContainerRE.MatchString(c.Name) {
		return checkrun.Process{}, fmt.Errorf("container name %q is not a check container's", c.Name)
	}
	if c.Policy.Home == "" || !filepath.IsAbs(c.Policy.Home) {
		return checkrun.Process{}, errors.New("the container home must be an absolute path")
	}
	rt, err := r.engine(ctx, c.Policy)
	if err == nil {
		err = refuseOpenListener(rt, c.Policy)
	}
	if err != nil {
		return checkrun.Process{}, err
	}
	var spec container.Spec
	var relay bool
	var note func() string
	closeGateway := func() {}
	if c.Sandbox != nil {
		var done func()
		if spec, relay, note, done, err = r.sandboxCheckSpec(ctx, rt, c, dir); done != nil {
			closeGateway = done
		}
	} else {
		spec, relay, err = r.oneShotSpec(ctx, rt, c.Policy, dir, "", c.Logins)
	}
	if err != nil {
		return checkrun.Process{}, err
	}
	defer func() {
		if err != nil {
			closeGateway()
		}
	}()
	spec.Name, spec.Labels = c.Name, c.Labels
	env := append([]string(nil), c.Env...)
	if rt.AgentIsRoot() {
		env = append(env, "IS_SANDBOX=1")
	}
	spec.Env = append(env, spec.Env...)
	policyLimits(&spec, c.Policy)
	plan, err := imagePlan(ctx, rt, c.Policy, c.Image)
	if err != nil {
		return checkrun.Process{}, fmt.Errorf("image: %w", err)
	}
	// The check runs in the image the task's agent runs in, with the
	// project's toolchain, and with the groups the image names for it.
	spec.AgentGroups = plan.AgentGroups()
	if c.Sandbox != nil && spec.AgentGroups {
		// The image's passwd names the home every container shares.
		spec.Mounts = append(spec.Mounts, container.Mount{Source: spec.Home, Target: filepath.Clean(c.Policy.Home)})
	}
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return checkrun.Process{}, err
	}
	// The server made the image available before the check (its build is
	// on the task's timeline); only one that went missing since is made
	// here, behind any build in progress.
	if status, err := container.ImageStatus(ctx, rt, plan); err != nil || status != container.StatusReady {
		if _, err := r.ensureImage(ctx, rt, plan, c.Logins, false); err != nil {
			return checkrun.Process{}, err
		}
	}
	argv := []string{"/bin/sh", "-c", command}
	if relay {
		argv = container.RelayArgv(argv...)
	}
	full := append([]string{rt.Binary}, opts...)
	full = append(full, plan.Image)
	full = append(full, argv...)
	return checkrun.Process{
		Argv: full, Env: checkrun.Environ(checkEnvDrop...), Note: note,
		Cleanup: func() {
			r.removeCheckContainer(rt, c.Name)
			closeGateway()
		},
	}, nil
}

// removeCheckContainer removes a check's container once its client has
// ended. A container whose command exited has usually removed itself
// (--rm) by then; one whose client was killed on a timeout or a cancel is
// still running until this. A removal that fails leaves the container to
// the server's sweep.
func (r *Runner) removeCheckContainer(rt container.Runtime, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), containerRunTimeout)
	defer cancel()
	if err := container.Remove(ctx, rt, name); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "no such container") {
		r.log.Warn("checks: remove container", "container", name, "err", err)
	}
}

func (r *Runner) containerGateway(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ContainerGatewayRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if !safeKeyRE.MatchString(in.RunID) || in.RunID == sharedGatewayKey {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "run id is not usable")
		return
	}
	ctx := req.Context()
	mode := gatewayMode(in.Policy.Network)
	// A live run keeps the mode and transport it started with.
	transport := ""
	if root := r.gatewayRootOrEmpty(); root != "" {
		dir := filepath.Join(root, in.RunID)
		if b, err := os.ReadFile(filepath.Join(dir, gatewayModeFile)); err == nil {
			if m := strings.TrimSpace(string(b)); gatewayMode(m) != "" {
				mode = m
			}
			transport = gatewayTransport(dir)
		}
	}
	if mode == "" {
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerGatewayResponse{})
		return
	}
	var rt container.Runtime
	if transport != container.TransportSocket {
		// The relay transport, or a gateway not opened before, needs the
		// engine.
		var err error
		if rt, err = r.engine(ctx, in.Policy); err != nil {
			writeContainerError(w, err)
			return
		}
		if transport == "" {
			transport = container.Transport(rt)
		}
	}
	gw, err := r.openRunGateway(in.RunID, mode, transport, in.Policy, in.AgentKind, in.Recipe, in.Opened...)
	if err != nil {
		writeContainerError(w, err)
		return
	}
	if in.TokenSHA256 != "" {
		gw.mu.Lock()
		gw.token = strings.ToLower(in.TokenSHA256)
		gw.mu.Unlock()
	}
	// The relay of a run whose runner restarted forwards to the port it
	// listened on before, which the reopened gateway takes again when it
	// is free; one that died, or forwards to another port, is replaced.
	if err := r.ensureRelay(ctx, rt, gw, in.Policy, nil); err != nil {
		writeContainerError(w, fmt.Errorf("container gateway: %w", err))
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerGatewayResponse{Blocked: gw.takePending()})
}

func (r *Runner) containerList(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ContainerListRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	out := runnerapi.ContainerListResponse{Names: []string{}, Gateways: []string{}}
	if root := r.gatewayRootOrEmpty(); root != "" {
		if entries, err := os.ReadDir(root); err == nil {
			for _, e := range entries {
				if e.IsDir() && safeKeyRE.MatchString(e.Name()) {
					out.Gateways = append(out.Gateways, e.Name())
				}
			}
		}
	}
	if in.Policy.Instance != "" {
		rt, err := r.engine(req.Context(), in.Policy)
		if err != nil {
			writeContainerError(w, err)
			return
		}
		names, err := container.Names(req.Context(), rt, containerLabelInstance+"="+in.Policy.Instance)
		if err != nil {
			writeContainerError(w, err)
			return
		}
		// Relay containers go with their gateways.
		for _, name := range names {
			if !strings.HasPrefix(name, relayPrefix) {
				out.Names = append(out.Names, name)
			}
		}
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func (r *Runner) containerRemove(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ContainerRemoveRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	ctx := req.Context()
	// The containers go first: a relay's volume cannot be removed while a
	// task container still mounts it.
	if len(in.Names) > 0 {
		rt, err := r.engine(ctx, in.Policy)
		if err != nil {
			writeContainerError(w, err)
			return
		}
		if err := container.Remove(ctx, rt, in.Names...); err != nil {
			writeContainerError(w, err)
			return
		}
	}
	for _, key := range in.Gateways {
		if !safeKeyRE.MatchString(key) {
			continue
		}
		if err := r.removeGateway(ctx, key, in.Policy); err != nil {
			r.log.Warn("container gateway: remove its relay; the next sweep retries", "key", key, "err", err)
		}
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

// gatewayRoot is the folder of the gateways' folders: <data dir>/container/gw,
// or, when a socket there would be too long a path, under XDG_RUNTIME_DIR.
func (r *Runner) gatewayRoot() (string, error) {
	longest := func(root string) string {
		return filepath.Join(root, "run_0123456789abcdef", container.GatewaySocket)
	}
	root := filepath.Join(r.containerDir(), "gw")
	if egress.SocketPathOK(longest(root)) {
		return root, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); filepath.IsAbs(xdg) {
		alt := filepath.Join(xdg, "platform-runner-gw", container.Instance(r.opts.DataDir))
		if egress.SocketPathOK(longest(alt)) {
			return alt, nil
		}
	}
	return "", fmt.Errorf("the runner's data directory %s is too long a path for the container gateway's socket "+
		"(at most %d bytes); set XDG_RUNTIME_DIR or use a shorter data directory", r.opts.DataDir, egress.MaxSocketPath)
}

// gatewayRootOrEmpty is gatewayRoot, "" when there is none.
func (r *Runner) gatewayRootOrEmpty() string {
	root, err := r.gatewayRoot()
	if err != nil {
		return ""
	}
	return root
}

// gateway is the open gateway key, or nil.
func (r *Runner) gateway(key string) *runnerGateway {
	r.ctr.mu.Lock()
	defer r.ctr.mu.Unlock()
	return r.ctr.gateways[key]
}

// gatewayPolicy is what a gateway lets through: nil on the full network, and
// on the allowlist network kinds' model APIs and the policy's allow list.
func gatewayPolicy(mode string, p runnerapi.ContainerPolicy, kinds ...string) (*egress.Policy, error) {
	if mode != "allowlist" {
		return nil, nil
	}
	var rules []egress.Rule
	for _, kind := range kinds {
		rules = append(rules, egress.AgentRules(kind)...)
	}
	extra, err := egress.ParseRules(p.Allow)
	if err != nil {
		return nil, fmt.Errorf("[container] allow: %w", err)
	}
	return egress.NewPolicy(append(rules, extra...)...), nil
}

// recipeMode is the gateway of a recipe's run: the container's only way out,
// or on a direct network the API alone.
func recipeMode(recipe *model.SandboxRecipe) string {
	if sandbox.Direct(recipe) {
		return "full"
	}
	return "allowlist"
}

// reservedPorts is the port of the server as this runner reaches it, which on
// the server's own machine or through a tunnel is a port here.
func (r *Runner) reservedPorts() []int {
	u, err := url.Parse(strings.TrimSpace(r.opts.ServerURL))
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(u.Port())
	if err != nil {
		return nil
	}
	return []int{n}
}

// openRunGateway opens the gateway of a run's container, which lets through
// its recipe's hosts when it has one.
func (r *Runner) openRunGateway(runID, mode, transport string, p runnerapi.ContainerPolicy, kind string, recipe *model.SandboxRecipe, opened ...egress.Opened) (*runnerGateway, error) {
	policy, err := gatewayPolicy(mode, p, kind)
	asks := false
	if recipe != nil {
		mode = recipeMode(recipe)
		policy, err = sandbox.Policy(recipe)
		asks = policy != nil && recipe.Hosts.Other.Now == model.SandboxAsk
	}
	if err != nil {
		return nil, err
	}
	if !asks {
		return r.openGateway(runID, mode, true, transport, policy, false)
	}
	for _, h := range opened {
		policy.Open(h.Host, h.Port, h.Private)
	}
	gw, err := r.openGateway(runID, mode, true, transport, policy, true)
	if err != nil {
		return nil, err
	}
	// One that was open already may have missed an answer.
	for _, h := range opened {
		if _, err := gw.answer(h.Host, h.Port, egress.Answer{Open: true, Private: h.Private}); err != nil {
			return nil, fmt.Errorf("open %s for the run: %w", h.Host, err)
		}
	}
	return gw, nil
}

// openGateway opens (or returns the open) gateway key on transport.
// withAPI serves the server's API to the run token the server names; policy,
// when set, makes the gateway the container's proxy to what it allows, and asks
// asks a person about the rest.
func (r *Runner) openGateway(key, mode string, withAPI bool, transport string, policy *egress.Policy, asks bool) (*runnerGateway, error) {
	r.ctr.mu.Lock()
	defer r.ctr.mu.Unlock()
	if gw := r.ctr.gateways[key]; gw != nil {
		return gw, nil
	}
	root, err := r.gatewayRoot()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create gateway folder: %w", err)
	}
	dir := filepath.Join(root, key)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create gateway folder: %w", err)
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("gateway folder %s is not a folder", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("gateway folder: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, gatewayModeFile), []byte(mode+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("gateway folder: %w", err)
	}
	gw := &runnerGateway{key: key, dir: dir, mode: mode, transport: transport, notify: r.ctr.events.notify}
	handler := &egress.Gateway{
		Policy:   policy,
		Port:     container.GatewayPort,
		Reserved: r.reservedPorts(),
		OnBlock:  gw.noteBlocked,
	}
	if asks {
		handler.Asks = r.asksOf(gw)
	}
	gw.gate = handler
	if withAPI {
		api, err := r.gatewayAPI(gw)
		if err != nil {
			return nil, err
		}
		handler.API = api
	}
	var srv *egress.Server
	if transport == container.TransportRelay {
		srv, err = listenGatewayTCP(dir, handler)
	} else {
		// The shared gateway's folder outlives an engine of the other
		// transport.
		_ = os.Remove(filepath.Join(dir, gatewayPortFile))
		gw.transport = container.TransportSocket
		srv, err = egress.Listen(filepath.Join(dir, container.GatewaySocket), handler)
	}
	if err != nil {
		return nil, fmt.Errorf("listen for the gateway: %w", err)
	}
	gw.srv, gw.port = srv, srv.Port()
	if r.ctr.gateways == nil {
		r.ctr.gateways = map[string]*runnerGateway{}
	}
	r.ctr.gateways[key] = gw
	r.log.Debug("container gateway open", "key", key, "mode", mode, "transport", gw.transport,
		"socket", srv.Path(), "addr", srv.Addr())
	return gw, nil
}

// listenGatewayTCP serves handler on this machine's loopback, on the port
// dir records when it is free, else on a new one, which it records.
func listenGatewayTCP(dir string, handler *egress.Gateway) (*egress.Server, error) {
	file := filepath.Join(dir, gatewayPortFile)
	if b, err := os.ReadFile(file); err == nil {
		if port, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && port > 0 && port <= 65535 {
			if srv, err := egress.ListenTCP(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), handler); err == nil {
				return srv, nil
			}
		}
	}
	srv, err := egress.ListenTCP("127.0.0.1:0", handler)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, []byte(strconv.Itoa(srv.Port())+"\n"), 0o600); err != nil {
		_ = srv.Close()
		return nil, err
	}
	return srv, nil
}

// gatewayTransport is the transport the gateway in dir was opened on.
func gatewayTransport(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, gatewayPortFile)); err == nil {
		return container.TransportRelay
	}
	return container.TransportSocket
}

// relayName names the relay container of gateway key and its volume. A
// run's carries the run id, which no other machine's run shares; the shared
// gateway's carries this runner's instance, so that a server or another
// runner on the same engine keeps a relay of its own.
func (r *Runner) relayName(key string) string {
	if key == sharedGatewayKey {
		return relayPrefix + sharedGatewayKey + "-" + container.Instance(r.opts.DataDir)
	}
	return relayPrefix + key
}

// gatewayMount mounts gw's socket where the relay in the container expects
// it: its folder, or on the relay transport its relay container's volume.
func (r *Runner) gatewayMount(gw *runnerGateway) container.Mount {
	if gw.transport == container.TransportRelay {
		return container.Mount{Volume: r.relayName(gw.key), Target: container.GatewayMount, ReadOnly: true}
	}
	return container.Mount{Source: gw.dir, Target: container.GatewayMount, ReadOnly: true}
}

// relayLabels label a relay container and its volume: this server's
// instance (its sweep lists them), the gateway and this runner.
func (r *Runner) relayLabels(key string, p runnerapi.ContainerPolicy) map[string]string {
	return map[string]string{
		containerLabelInstance: p.Instance,
		relayLabel:             key,
		relayLabelRunner:       container.Instance(r.opts.DataDir),
	}
}

// ensureRelay starts gw's relay container and its volume, unless it already
// runs with gw's port: one that is stopped, or forwards to an older port,
// is replaced. It runs in the instance's image, which carries socat,
// whatever the project's is; logins are the registry logins a configured
// image may need. Nothing to do on the socket transport.
func (r *Runner) ensureRelay(ctx context.Context, rt container.Runtime, gw *runnerGateway, p runnerapi.ContainerPolicy, logins []runnerapi.RegistryCredential) error {
	if gw == nil || gw.transport != container.TransportRelay {
		return nil
	}
	gw.relayMu.Lock()
	defer gw.relayMu.Unlock()
	name := r.relayName(gw.key)
	port, err := container.RelayPort(ctx, rt, name)
	if err != nil {
		return fmt.Errorf("inspect relay container %s: %w", name, err)
	}
	if port == gw.port {
		return nil
	}
	plan := container.DefaultPlan(p.DefaultImage)
	if _, err := r.ensureImage(ctx, rt, plan, logins, false); err != nil {
		return err
	}
	labels := r.relayLabels(gw.key, p)
	if err := container.EnsureVolume(ctx, rt, name, labels); err != nil {
		return err
	}
	// A stopped relay, or one forwarding to an older port.
	_ = container.Remove(ctx, rt, name)
	args, err := container.RelayArgs(rt, name, name, plan.Image, gw.port, labels)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, containerRunTimeout)
	defer cancel()
	if out, err := exec.CommandContext(cctx, rt.Binary, args...).CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		return fmt.Errorf("start relay container %s: %w: %s", name, err, msg)
	}
	r.log.Debug("container gateway relay started", "key", gw.key, "container", name, "port", gw.port)
	return nil
}

// removeGateway closes gateway key and removes it: on the relay transport
// its relay container and volume, then its folder. A folder whose relay
// could not be removed stays, so the server's next sweep lists it and asks
// again.
func (r *Runner) removeGateway(ctx context.Context, key string, p runnerapi.ContainerPolicy) error {
	r.closeGateway(key)
	root := r.gatewayRootOrEmpty()
	if root == "" {
		return nil
	}
	dir := filepath.Join(root, key)
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	if gatewayTransport(dir) == container.TransportRelay {
		rt, err := r.engine(ctx, p)
		if err != nil {
			return err
		}
		name := r.relayName(key)
		if err := container.Remove(ctx, rt, name); err != nil {
			return fmt.Errorf("remove relay container %s: %w", name, err)
		}
		if err := container.RemoveVolume(ctx, rt, name); err != nil && volumeExists(ctx, rt, name) {
			return fmt.Errorf("remove relay volume %s: %w", name, err)
		}
	}
	return os.RemoveAll(dir)
}

// volumeExists reports whether the named volume is there; a failed
// question counts as there.
func volumeExists(ctx context.Context, rt container.Runtime, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, rt.Binary, "volume", "inspect", name).Run()
	var exit *exec.ExitError
	return err == nil || !errors.As(err, &exit)
}

// noteBlocked queues a refused destination for the server, once per host
// and port and at most maxEgressBlocks times, and wakes the event streams
// that push it there.
func (gw *runnerGateway) noteBlocked(host string, port int, reason string) {
	if gw.noteRefusedCheck(host, port, reason) {
		return
	}
	key := net.JoinHostPort(host, strconv.Itoa(port))
	gw.mu.Lock()
	if gw.blocked == nil {
		gw.blocked = map[string]bool{}
	}
	if gw.blocked[key] || len(gw.blocked) >= maxEgressBlocks {
		gw.mu.Unlock()
		return
	}
	gw.blocked[key] = true
	gw.pending = append(gw.pending, runnerapi.EgressBlock{Host: host, Port: port, Reason: reason})
	gw.mu.Unlock()
	if gw.notify != nil {
		gw.notify()
	}
}

// takePending hands over the refused destinations not reported yet.
func (gw *runnerGateway) takePending() []runnerapi.EgressBlock {
	gw.mu.Lock()
	defer gw.mu.Unlock()
	out := gw.pending
	gw.pending = nil
	return out
}

// requeue puts destinations that could not be reported back in front.
func (gw *runnerGateway) requeue(blocks []runnerapi.EgressBlock) {
	if len(blocks) == 0 {
		return
	}
	gw.mu.Lock()
	gw.pending = append(append([]runnerapi.EgressBlock(nil), blocks...), gw.pending...)
	gw.mu.Unlock()
}

// gatewayAPI serves the server's API to a run's container: /api/ only,
// forwarded to the server with the run's own token, which must be the one
// the server named for the run (as the server's own gateway admits only
// the task's run token). No cookie or other credential goes on.
func (r *Runner) gatewayAPI(gw *runnerGateway) (http.Handler, error) {
	target, err := url.Parse(strings.TrimRight(strings.TrimSpace(r.opts.ServerURL), "/"))
	if err != nil || target.Scheme == "" || target.Host == "" {
		return nil, fmt.Errorf("the runner's server URL %q is not usable for the gateway", r.opts.ServerURL)
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = target.Host
		},
		Transport: http.DefaultTransport.(*http.Transport).Clone(),
		// A client that hangs up early (the gateway probe) is no news.
		ErrorLog: slog.NewLogLogger(r.log.Handler(), slog.LevelDebug),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasPrefix(req.URL.Path, "/api/") {
			http.Error(w, "the container gateway serves Delta Agent's API under /api/ only", http.StatusNotFound)
			return
		}
		token := gatewayRunToken(req)
		req = req.Clone(req.Context())
		req.Header.Del("Cookie")
		req.Header.Del("X-Platform-Token")
		req.Header.Del("Authorization")
		if req.URL.Path != "/api/health" {
			gw.mu.Lock()
			want := gw.token
			gw.mu.Unlock()
			sum := sha256.Sum256([]byte(token))
			if token == "" || want == "" || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(want)) != 1 {
				http.Error(w, "the container gateway takes this task's run token: Authorization: Bearer $DELTA_AGENT_TOKEN", http.StatusUnauthorized)
				return
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		proxy.ServeHTTP(w, req)
	}), nil
}

// runTokenPrefix marks a run's API credential (orchestrator.RunTokenPrefix).
const runTokenPrefix = "plt_run_"

// gatewayRunToken is the run token a request presents, "" for none.
func gatewayRunToken(req *http.Request) string {
	if h := strings.TrimSpace(req.Header.Get("Authorization")); h != "" {
		if scheme, token, ok := strings.Cut(h, " "); ok && strings.EqualFold(scheme, "bearer") {
			if token = strings.TrimSpace(token); strings.HasPrefix(token, runTokenPrefix) {
				return token
			}
		}
	}
	if token := strings.TrimSpace(req.Header.Get("X-Platform-Token")); strings.HasPrefix(token, runTokenPrefix) {
		return token
	}
	return ""
}

// closeGateway stops gateway key and keeps its folder (removeGateway
// removes it).
func (r *Runner) closeGateway(key string) {
	r.ctr.mu.Lock()
	gw := r.ctr.gateways[key]
	delete(r.ctr.gateways, key)
	r.ctr.mu.Unlock()
	if gw != nil {
		_ = gw.srv.Close()
	}
}

// closeGateways stops every gateway and keeps their folders: the server
// reopens those of live runs once the runner is back.
func (r *Runner) closeGateways() {
	r.ctr.mu.Lock()
	keys := make([]string, 0, len(r.ctr.gateways))
	for k := range r.ctr.gateways {
		keys = append(keys, k)
	}
	r.ctr.mu.Unlock()
	for _, k := range keys {
		r.closeGateway(k)
	}
}

// writeContainerError answers a container operation's failure.
func writeContainerError(w http.ResponseWriter, err error) {
	var re *runnerapi.Error
	if errors.As(err, &re) {
		status := re.Status
		if status == 0 {
			status = http.StatusConflict
		}
		runnerapi.WriteError(w, status, re.Code, re.Message)
		return
	}
	runnerapi.WriteError(w, http.StatusConflict, "", err.Error())
}
