package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/store"
)

// A task container on the full or allowlist network reaches Delta Agent
// through its run's gateway: an HTTP server (internal/egress) whose Unix
// socket the container sees at container.GatewayMount. A relay on the
// container's loopback (container.RelayArgv) forwards
// 127.0.0.1:container.GatewayPort to it, and DELTA_AGENT_URL names that
// address. The socket gets there by the engine's transport
// (container.Transport): on an engine that runs containers on this
// machine's kernel the server listens on it in <gateway root>/<run id>/, a
// folder mounted read-only; on one that runs them in a VM (Docker Desktop, a
// Podman machine) the server listens on a TCP port on this machine's
// loopback, and the run's relay container (gatewayRelayName) serves the
// socket in a volume of the same name, mounted read-only instead, and
// forwards to that port through host.docker.internal or
// host.containers.internal. The gateway serves Delta Agent's API with the
// run's own token only (api.Server.ContainerHandler); on the allowlist
// network the container has no network at all (--network none), and the
// gateway is also its HTTP proxy, which connects only to the agent's model
// API and [container] allow, never to this machine's own addresses.
//
// The gateway outlives nothing: it is opened when the run's container is
// prepared, reopened for every live run when the server starts (agents
// outlive server restarts), and closed with its folder removed once the run
// has ended. A relay container and its volume are started before the
// probe, started again by the container sweep when they are gone, and
// removed by it once the run has ended; the port is kept in the gateway's
// folder, so a restarted server listens on it again. One-shot containers
// (project checks, probes, `opencode api`) on the allowlist network share
// one proxy-only gateway; a check of a sandboxed run has one of its own while
// it runs (sandbox_check.go).
//
// The host network has no gateway: it reaches Delta Agent's API as the host
// does. The allowlist network fails the start when its probe fails; the
// full network starts without the API and says so.

// Gateway modes.
const (
	gatewayFull      = config.ContainerNetworkFull
	gatewayAllowlist = config.ContainerNetworkAllowlist
)

// sharedGatewayKey names the gateway of one-shot containers.
const sharedGatewayKey = "shared"

// maxEgressBlockNotes caps the distinct refused destinations one gateway
// records on the timeline.
const maxEgressBlockNotes = 20

// runGateway is one open gateway.
type runGateway struct {
	key    string
	taskID string
	runID  string
	dir    string
	mode   string
	srv    *egress.Server
	// gate takes the answers to what the gateway asked.
	gate *egress.Gateway
	// transport is container.TransportSocket or TransportRelay; port is
	// the relay transport's TCP port on this machine's loopback.
	transport string
	port      int

	mu      sync.Mutex
	blocked map[string]bool
	// refused is what a check says of it below its output.
	refused egress.Refusals

	// relayMu serialises starting the relay container; relayOK is set
	// once it runs with this gateway's port, guarded by relayMu.
	relayMu sync.Mutex
	relayOK bool
}

// SetContainerAPI connects the API that run gateways serve, one handler per
// task, and reopens the gateways of the live container runs a previous
// server process left (their agents outlived it). serve calls it before it
// starts listening.
func (o *Orchestrator) SetContainerAPI(api func(taskID string) http.Handler) {
	o.ctr.mu.Lock()
	o.ctr.api = api
	o.ctr.mu.Unlock()
	o.sweepContainerGateways(context.Background())
}

// containerGatewayMode is the gateway a new task container gets: gatewayFull
// (the API only), gatewayAllowlist (the API and the only way out) or none.
func (o *Orchestrator) containerGatewayMode() string {
	c := o.conf().Container
	if !c.Enabled {
		return ""
	}
	switch c.Network {
	case config.ContainerNetworkAllowlist:
		return gatewayAllowlist
	case config.ContainerNetworkFull:
		return gatewayFull
	}
	return ""
}

// containerSpecNetwork is the engine network of a task container.
func (o *Orchestrator) containerSpecNetwork() string {
	switch o.conf().Container.Network {
	case config.ContainerNetworkHost:
		return container.NetworkHost
	case config.ContainerNetworkAllowlist:
		return container.NetworkNone
	}
	return ""
}

// containerGatewayRoot is the folder that holds the gateways' folders:
// <data dir>/container/gw, or, when a socket there would be longer than a
// socket address takes, $XDG_RUNTIME_DIR/platform-gw/<instance>.
func (o *Orchestrator) containerGatewayRoot() (string, error) {
	dataDir := strings.TrimSpace(o.conf().Storage.DataDir)
	if dataDir == "" {
		return "", errors.New("no data directory")
	}
	// The longest key is a run id: "run_" and 16 characters.
	longest := func(root string) string {
		return filepath.Join(root, "run_0123456789abcdef", container.GatewaySocket)
	}
	root := filepath.Join(dataDir, "container", "gw")
	if egress.SocketPathOK(longest(root)) {
		return root, nil
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); filepath.IsAbs(xdg) {
		alt := filepath.Join(xdg, "platform-gw", container.Instance(dataDir))
		if egress.SocketPathOK(longest(alt)) {
			return alt, nil
		}
	}
	return "", fmt.Errorf("the data directory %s is too long a path for the container gateway's socket "+
		"(at most %d bytes); set XDG_RUNTIME_DIR or use a shorter data directory", dataDir, egress.MaxSocketPath)
}

// gatewayPolicy is what a gateway lets through: nil on the full network
// (the container reaches the internet itself), else the model API hosts of
// kinds and [container] allow.
func (o *Orchestrator) gatewayPolicy(mode string, kinds ...string) *egress.Policy {
	if mode != gatewayAllowlist {
		return nil
	}
	var rules []egress.Rule
	for _, kind := range kinds {
		rules = append(rules, egress.AgentRules(kind)...)
	}
	// The configuration validated every entry.
	extra, _ := egress.ParseRules(o.conf().Container.Allow)
	return egress.NewPolicy(append(rules, extra...)...)
}

// openRunGateway opens the gateway of run's container on transport.
func (o *Orchestrator) openRunGateway(taskID, runID, kind, mode, transport string) (*runGateway, error) {
	return o.openGateway(runID, taskID, runID, mode, transport, true, o.gatewayPolicy(mode, kind), nil)
}

// openRecipeGateway opens the gateway of a run that started from a sandbox
// recipe: its only way out, to the recipe's hosts, or on a direct network the
// API alone.
func (o *Orchestrator) openRecipeGateway(taskID, runID string, recipe *model.SandboxRecipe, transport string) (*runGateway, error) {
	policy, err := sandbox.Policy(recipe)
	if err != nil {
		return nil, err
	}
	mode, _ := recipeNetwork(recipe)
	if policy == nil || recipe.Hosts.Other.Now != model.SandboxAsk {
		return o.openGateway(runID, taskID, runID, mode, transport, true, policy, nil)
	}
	// Opened again after a restart, with what people allowed since the start.
	opened, err := o.openedHosts(context.Background(), runID)
	if err != nil {
		return nil, fmt.Errorf("read the hosts opened for the run: %w", err)
	}
	for _, h := range opened {
		policy.Open(h.Host, h.Port, h.Private)
	}
	return o.openGateway(runID, taskID, runID, mode, transport, true, policy, &egress.Asks{
		Raise: func(ctx context.Context, q egress.Question) (*egress.Answer, error) {
			return o.raiseHost(ctx, runID, q)
		},
		Hold: o.asks.hold,
	})
}

// recipeNetwork is the gateway and the engine network of a recipe's run,
// whatever [container] network says.
func recipeNetwork(recipe *model.SandboxRecipe) (mode, network string) {
	if sandbox.Direct(recipe) {
		return gatewayFull, ""
	}
	return gatewayAllowlist, container.NetworkNone
}

// reservedPorts is Delta Agent's own port on this machine.
func (o *Orchestrator) reservedPorts() []int {
	_, port, err := net.SplitHostPort(o.conf().Server.Addr)
	if err != nil {
		return nil
	}
	n, err := strconv.Atoi(port)
	if err != nil {
		return nil
	}
	return []int{n}
}

// sharedGateway is the proxy-only gateway of one-shot containers on the
// allowlist network, opened on first use. It lets through the model API
// hosts of every configured agent (an `opencode api` call needs OpenCode's)
// and [container] allow.
func (o *Orchestrator) sharedGateway(transport string) (*runGateway, error) {
	return o.openGateway(sharedGatewayKey, "", "", gatewayAllowlist, transport, false,
		o.gatewayPolicy(gatewayAllowlist, o.conf().AgentKinds()...), nil)
}

// openGateway opens (or returns the open) gateway key on transport.
// withAPI serves the task's API on it; policy is what it lets through, and asks,
// for a sandboxed run alone, asks a person about the rest.
func (o *Orchestrator) openGateway(key, taskID, runID, mode, transport string, withAPI bool, policy *egress.Policy, asks *egress.Asks) (*runGateway, error) {
	o.ctr.mu.Lock()
	defer o.ctr.mu.Unlock()
	if gw := o.ctr.gateways[key]; gw != nil {
		return gw, nil
	}
	root, err := o.containerGatewayRoot()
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
	// The folder is mounted into the container: it must be this user's and
	// private, never a link someone else put there.
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("gateway folder %s is not a folder", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("gateway folder: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, gatewayModeFile), []byte(mode+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("gateway folder: %w", err)
	}
	gw := &runGateway{key: key, taskID: taskID, runID: runID, dir: dir, mode: mode, transport: transport}
	handler := &egress.Gateway{
		Policy:   policy,
		Port:     container.GatewayPort,
		Reserved: o.reservedPorts(),
		Asks:     asks,
		OnBlock:  func(host string, port int, reason string) { o.noteEgressBlocked(gw, host, port, reason) },
	}
	if withAPI {
		handler.API = o.gatewayAPI(taskID)
	}
	var srv *egress.Server
	if transport == container.TransportRelay {
		srv, err = listenGatewayTCP(dir, handler)
	} else {
		srv, err = egress.Listen(filepath.Join(dir, container.GatewaySocket), handler)
	}
	if err != nil {
		return nil, fmt.Errorf("listen for the gateway: %w", err)
	}
	gw.srv, gw.port, gw.gate = srv, srv.Port(), handler
	if o.ctr.gateways == nil {
		o.ctr.gateways = map[string]*runGateway{}
	}
	o.ctr.gateways[key] = gw
	o.log.Debug("container gateway open", "key", key, "task", taskID, "mode", mode,
		"transport", transport, "socket", srv.Path(), "addr", srv.Addr())
	return gw, nil
}

// gatewayPortFile records, in a relay gateway's folder, the TCP port it
// listens on: a restarted server listens there again, so the relay
// container keeps forwarding to it. Its presence marks the relay transport.
const gatewayPortFile = "port"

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

// runGatewayTransport is the transport a live run's gateway was opened on.
func runGatewayTransport(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, gatewayPortFile)); err == nil {
		return container.TransportRelay
	}
	return container.TransportSocket
}

// gatewayRelayPrefix starts the names of relay containers and their
// volumes; gatewayRelayName follows it with the gateway's key.
const gatewayRelayPrefix = containerNamePrefix + "gw-"

// gatewayRelayName names the relay container of gateway key and its
// volume. The shared gateway's carries the instance, since every Delta Agent
// instance on the engine has one.
func (o *Orchestrator) gatewayRelayName(key string) string {
	if key == sharedGatewayKey {
		return gatewayRelayPrefix + sharedGatewayKey + "-" + containerInstance(o.conf().Storage.DataDir)
	}
	return gatewayRelayPrefix + unitSafe(key)
}

// gatewayRelayKey is the gateway key of a relay container or volume name.
func gatewayRelayKey(name string) (string, bool) {
	key, ok := strings.CutPrefix(name, gatewayRelayPrefix)
	if !ok || key == "" {
		return "", false
	}
	if strings.HasPrefix(key, sharedGatewayKey+"-") {
		return sharedGatewayKey, true
	}
	return key, true
}

// ensureGatewayRelay starts gw's relay container and its volume, unless it
// already runs with gw's port: one that is stopped or forwards to an older
// port (the server restarted on another) is replaced. Nothing to do on the
// socket transport.
func (o *Orchestrator) ensureGatewayRelay(ctx context.Context, rt container.Runtime, gw *runGateway) error {
	if gw == nil || gw.transport != container.TransportRelay {
		return nil
	}
	gw.relayMu.Lock()
	defer gw.relayMu.Unlock()
	name := o.gatewayRelayName(gw.key)
	port, err := container.RelayPort(ctx, rt, name)
	if err != nil {
		return fmt.Errorf("inspect relay container %s: %w", name, err)
	}
	if port == gw.port {
		gw.relayOK = true
		return nil
	}
	gw.relayOK = false
	// The instance's image, whatever the project's: it carries socat, and
	// the shared gateway's relay serves every project.
	plan := o.containerDefaultPlan()
	if err := o.ensureContainerImage(ctx, gw.taskID, gw.runID, &containerLaunch{Runtime: rt, Plan: plan}); err != nil {
		return err
	}
	labels := map[string]string{
		containerLabelInstance: containerInstance(o.conf().Storage.DataDir),
		"dev.platform.gateway": gw.key,
	}
	if err := container.EnsureVolume(ctx, rt, name, labels); err != nil {
		return err
	}
	// A stopped relay, or one forwarding to an older port.
	_ = container.Remove(ctx, rt, name)
	args, err := container.RelayArgs(rt, name, name, plan.Image, gw.port, labels)
	if err != nil {
		return err
	}
	if _, err := containerOutput(ctx, rt.Binary, args...); err != nil {
		return fmt.Errorf("start relay container %s: %w", name, err)
	}
	gw.relayOK = true
	o.log.Debug("container gateway relay started", "key", gw.key, "container", name, "port", gw.port)
	return nil
}

// gatewayRelayLive reports whether the relay of gateway key is still
// wanted: its run has not ended, or for the shared gateway the allowlist
// network is on. A lookup that fails counts as wanted.
func (o *Orchestrator) gatewayRelayLive(ctx context.Context, key string) bool {
	if key == sharedGatewayKey {
		return o.containerGatewayMode() == gatewayAllowlist
	}
	if strings.HasPrefix(key, toolGatewayPrefix) {
		return o.toolGatewayLive(key)
	}
	if container.IsCheckGatewayKey(key) {
		return o.checkGatewayLive(key)
	}
	run, err := o.st.GetRun(ctx, key)
	if err != nil {
		return !errors.Is(err, store.ErrNotFound)
	}
	return run.EndedAt == nil
}

// sweepGatewayRelays removes the relay containers (named in names, this
// instance's containers) and volumes of gateways no longer wanted, and
// starts the relay of every open relay gateway that has none running with
// its port: one that died, or one a restarted server reopened. It returns
// the stale relay containers for the caller to remove with the others,
// before their volumes go.
func (o *Orchestrator) sweepGatewayRelays(ctx context.Context, rt container.Runtime, names []string) (stale []string) {
	// By name: a runner on the same engine has a shared relay of its own,
	// which says nothing of this server's.
	present := map[string]bool{}
	for _, name := range names {
		key, ok := gatewayRelayKey(name)
		if !ok {
			continue
		}
		if o.gatewayRelayLive(ctx, key) {
			present[name] = true
			continue
		}
		stale = append(stale, name)
	}
	o.ctr.mu.Lock()
	var open []*runGateway
	for _, gw := range o.ctr.gateways {
		if gw.transport == container.TransportRelay {
			open = append(open, gw)
		}
	}
	o.ctr.mu.Unlock()
	for _, gw := range open {
		gw.relayMu.Lock()
		ok := gw.relayOK
		gw.relayMu.Unlock()
		if ok && present[o.gatewayRelayName(gw.key)] {
			continue
		}
		if err := o.ensureGatewayRelay(ctx, rt, gw); err != nil {
			o.log.Warn("container gateway: start relay", "key", gw.key, "err", err)
		}
	}
	return stale
}

// sweepGatewayVolumes removes the volumes of relay gateways no longer
// wanted. A volume a container still uses stays until a later pass.
func (o *Orchestrator) sweepGatewayVolumes(ctx context.Context, rt container.Runtime, label string) {
	vols, err := container.Volumes(ctx, rt, label)
	if err != nil {
		o.log.Debug("container sweep: list volumes", "err", err)
		return
	}
	for _, v := range vols {
		key, ok := gatewayRelayKey(v)
		if !ok || o.gatewayRelayLive(ctx, key) {
			continue
		}
		if err := container.RemoveVolume(ctx, rt, v); err != nil {
			o.log.Debug("container sweep: remove volume", "volume", v, "err", err)
			continue
		}
		o.log.Info("container sweep: removed the gateway volume of an ended run", "volume", v)
	}
}

// gatewayAPI is the API a run's gateway serves for taskID, looked up on
// the first request after SetContainerAPI: a task the queue starts before
// serve has connected the API still gets it, instead of a 503 for its whole
// run.
func (o *Orchestrator) gatewayAPI(taskID string) http.Handler {
	var (
		mu sync.Mutex
		h  http.Handler
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if h == nil {
			o.ctr.mu.Lock()
			api := o.ctr.api
			o.ctr.mu.Unlock()
			if api != nil {
				h = api(taskID)
			}
		}
		cur := h
		mu.Unlock()
		if cur == nil {
			http.Error(w, "Delta Agent's API is not served yet; try again in a moment", http.StatusServiceUnavailable)
			return
		}
		cur.ServeHTTP(w, r)
	})
}

var (
	msgEgressRefused = i18n.Define("server.status.egressRefused",
		"Container egress refused: {destination} ({reason}).",
		"Status line in a task's conversation: the container's network refused a connection. "+
			"{destination} is a host and port; {reason} says why, in English.")
	msgContainerNoAPI = i18n.Define("server.status.containerNoAPI",
		"This container cannot reach Delta Agent's API, so the agent works without it: {error}",
		"Status line in a task's conversation. {error} is in English.")
)

// noteEgressBlocked records a destination the gateway refused, once per
// host and port and at most maxEgressBlockNotes times a gateway: on the
// task's timeline for a run's gateway, in the log for the shared one.
func (o *Orchestrator) noteEgressBlocked(gw *runGateway, host string, port int, reason string) {
	if container.IsCheckGatewayKey(gw.key) {
		gw.refused.Note(host, port, reason)
	}
	key := net.JoinHostPort(host, strconv.Itoa(port))
	gw.mu.Lock()
	if gw.blocked == nil {
		gw.blocked = map[string]bool{}
	}
	seen := gw.blocked[key]
	full := len(gw.blocked) >= maxEgressBlockNotes
	if !seen && !full {
		gw.blocked[key] = true
	}
	gw.mu.Unlock()
	if seen || full {
		return
	}
	o.log.Info("container egress refused", "task", gw.taskID, "run", gw.runID, "host", host, "port", port, "reason", reason)
	if gw.taskID == "" || o.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	o.timeline(ctx, gw.taskID, gw.runID, "container.egress_blocked", map[string]any{
		"host": host, "port": port, "reason": reason,
	})
	// The conversation shows it to the human, who decides whether the host
	// belongs on the allowlist.
	o.appendRunStatus(ctx, gw.taskID, gw.runID, msgEgressRefused, i18n.Args{"destination": key, "reason": reason})
}

// closeGateway stops gateway key and, when remove is set, deletes its
// folder.
func (o *Orchestrator) closeGateway(key string, remove bool) {
	o.ctr.mu.Lock()
	gw := o.ctr.gateways[key]
	delete(o.ctr.gateways, key)
	o.ctr.mu.Unlock()
	if gw != nil {
		_ = gw.srv.Close()
	}
	if !remove {
		return
	}
	root, err := o.containerGatewayRoot()
	if err != nil {
		return
	}
	dir := filepath.Join(root, key)
	if gw != nil {
		dir = gw.dir
	}
	_ = os.RemoveAll(dir)
}

// closeContainerGateways stops every gateway of this process and keeps
// their folders, so the next server process reopens them for the live runs.
func (o *Orchestrator) closeContainerGateways() {
	o.ctr.mu.Lock()
	keys := make([]string, 0, len(o.ctr.gateways))
	for k := range o.ctr.gateways {
		keys = append(keys, k)
	}
	o.ctr.mu.Unlock()
	for _, k := range keys {
		o.closeGateway(k, false)
	}
}

// sweepContainerGateways closes the gateways of ended runs and removes
// their folders, and reopens the gateway of every live run that has a
// folder but no listener in this process (after a server restart). The
// shared gateway's folder is removed once the allowlist network is off.
func (o *Orchestrator) sweepContainerGateways(ctx context.Context) {
	if o.st == nil {
		return
	}
	root, err := o.containerGatewayRoot()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	o.ctr.mu.Lock()
	open := make(map[string]bool, len(o.ctr.gateways))
	for k := range o.ctr.gateways {
		open[k] = true
	}
	o.ctr.mu.Unlock()
	for _, e := range entries {
		key := e.Name()
		if !e.IsDir() {
			continue
		}
		if strings.HasPrefix(key, toolGatewayPrefix) {
			if !o.toolGatewayLive(key) {
				o.closeGateway(key, true)
			}
			continue
		}
		if key == sharedGatewayKey {
			// With containers off it serves the checks of bubblewrap runs.
			if o.containerEnabled() && o.containerGatewayMode() != gatewayAllowlist {
				o.closeGateway(key, true)
			}
			continue
		}
		if container.IsCheckGatewayKey(key) {
			if !o.checkGatewayLive(key) {
				o.closeGateway(key, true)
			}
			continue
		}
		run, err := o.st.GetRun(ctx, key)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if run == nil || run.EndedAt != nil {
			o.closeGateway(key, true)
			continue
		}
		if open[key] {
			continue
		}
		dir := filepath.Join(root, key)
		if run.Sandbox != nil {
			// The run keeps the hosts it started with. A recipe this build
			// cannot read opens nothing: the run then has no way out.
			_, err = o.openRecipeGateway(run.TaskID, run.ID, run.Sandbox, runGatewayTransport(dir))
		} else {
			_, err = o.openRunGateway(run.TaskID, run.ID, run.AgentKind, o.runGatewayMode(dir), runGatewayTransport(dir))
		}
		if err != nil {
			o.log.Warn("container gateway: reopen for a live run", "run", run.ID, "err", err)
		}
	}
}

// gatewayModeFile records, in a gateway's folder, the mode it was opened
// in: a run started on the allowlist network keeps its policy when a
// restarted server reopens its gateway, whatever the configuration says now.
const gatewayModeFile = "mode"

// runGatewayMode is the mode a live run's gateway was opened in, else the
// configured one.
func (o *Orchestrator) runGatewayMode(dir string) string {
	if b, err := os.ReadFile(filepath.Join(dir, gatewayModeFile)); err == nil {
		switch mode := strings.TrimSpace(string(b)); mode {
		case gatewayFull, gatewayAllowlist:
			return mode
		}
	}
	if mode := o.containerGatewayMode(); mode != "" {
		return mode
	}
	return gatewayFull
}

// gatewayMount mounts gw's socket where the relay expects it: its folder,
// or on the relay transport its relay container's volume.
func (o *Orchestrator) gatewayMount(gw *runGateway) container.Mount {
	if gw.transport == container.TransportRelay {
		return container.Mount{Volume: o.gatewayRelayName(gw.key), Target: container.GatewayMount, ReadOnly: true}
	}
	return container.Mount{Source: gw.dir, Target: container.GatewayMount, ReadOnly: true}
}

// gatewayProbeTimeout bounds the probe container of a run's gateway.
const gatewayProbeTimeout = 60 * time.Second

// ensureContainerGateway proves, before the agent is typed, that a
// container like the run's can start the relay and reach its gateway: socat
// is in the image and the mounted socket answers. On the relay transport it
// first starts the run's relay container, and probes every run, since each
// has its own; otherwise a pass is trusted for containerProbeTTL per
// engine, image and mode. On the allowlist network a failure fails the
// start (the agent could reach nothing, its model API included); on the
// full network it is noted on the timeline and the agent starts without
// Delta Agent's API.
func (o *Orchestrator) ensureContainerGateway(ctx context.Context, taskID, runID string, l *containerLaunch) error {
	if l != nil && l.Runner != nil {
		return o.ensureRunnerContainerGateway(ctx, taskID, runID, l)
	}
	if l == nil || l.Gateway == nil {
		return nil
	}
	relay := l.Gateway.transport == container.TransportRelay
	key := "gateway\x00" + l.Runtime.Binary + "\x00" + l.Plan.Image + "\x00" + l.Gateway.mode
	if !relay {
		o.ctr.mu.Lock()
		passed := o.ctr.sandboxOK[key]
		o.ctr.mu.Unlock()
		if !passed.IsZero() && time.Since(passed) < containerProbeTTL {
			return nil
		}
	}
	pctx, cancel := context.WithTimeout(ctx, gatewayProbeTimeout)
	defer cancel()
	err := o.ensureGatewayRelay(pctx, l.Runtime, l.Gateway)
	if err == nil {
		err = o.probeGateway(pctx, l)
	}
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
	if l.Gateway.mode == gatewayAllowlist {
		return fmt.Errorf("the allowlist network reaches the internet only through Delta Agent's gateway, "+
			"which this container cannot reach (`delta-agent doctor` checks it): %w", err)
	}
	o.log.Warn("container gateway unreachable; the agent starts without Delta Agent's API", "task", taskID, "err", err)
	o.timeline(ctx, taskID, runID, "container.api_unavailable", map[string]any{"reason": err.Error()})
	o.appendRunStatus(ctx, taskID, runID, msgContainerNoAPI, i18n.Args{"error": err})
	return nil
}

// probeGateway runs container.GatewayProbe in a one-shot container on the
// run's network with the run's gateway folder mounted.
func (o *Orchestrator) probeGateway(ctx context.Context, l *containerLaunch) error {
	spec, err := o.baseOneShotSpec(ctx, l.Runtime, "", "")
	if err != nil {
		return err
	}
	if l.Recipe != nil {
		_, spec.Network = recipeNetwork(l.Recipe)
	}
	spec.Mounts = append(spec.Mounts, o.gatewayMount(l.Gateway))
	spec.Labels = map[string]string{containerLabelInstance + ".api": containerInstance(o.conf().Storage.DataDir)}
	spec.AgentGroups = l.Plan.AgentGroups()
	opts, err := container.RunOptions(l.Runtime, spec)
	if err != nil {
		return err
	}
	args := append(append(opts, l.Plan.Image), container.GatewayProbe()...)
	_, err = containerOutput(ctx, l.Runtime.Binary, args...)
	return err
}

// containerNetworkSection is the "## Network" block of a task whose agent
// runs on the allowlist network: what it can reach, and what to do about a
// host it cannot. Empty on every other network.
func (o *Orchestrator) containerNetworkSection(kind string) string {
	c := o.conf().Container
	if !c.Enabled || c.Network != config.ContainerNetworkAllowlist {
		return ""
	}
	hosts := egress.AgentHosts(kind)
	for _, h := range c.Allow {
		if !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	reach := "nothing but Delta Agent's API (no host is allowed)"
	if len(hosts) > 0 {
		reach = strings.Join(hosts, ", ")
	}
	return "## Network\n" +
		"This task's agent runs in a container with no network of its own. Delta Agent's\n" +
		"proxy (HTTP_PROXY and HTTPS_PROXY are set) lets it reach only: " + reach + ".\n" +
		"Any other host is refused with HTTP 403, and there is no DNS or direct\n" +
		"connection, so git over SSH does not work (use https remotes) and a tool that\n" +
		"ignores the proxy variables cannot connect. When the work needs another host,\n" +
		"say which one and ask the human to add it to [container] allow."
}
