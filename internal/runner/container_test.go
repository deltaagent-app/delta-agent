//go:build unix

package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// fakeEngine is a docker that records its calls and answers from files in
// its folder: ps (container names), relay (a relay's "running|port"), and
// volfail (volume rm fails while it exists).
type fakeEngine struct {
	dir string
	bin string
}

func newFakeEngine(t *testing.T, vm bool) *fakeEngine {
	t.Helper()
	dir := t.TempDir()
	q := func(name string) string { return "'" + filepath.Join(dir, name) + "'" }
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >>" + q("calls") + "\n" +
		"case \"$1\" in\n" +
		"  ps) cat " + q("ps") + " 2>/dev/null;;\n" +
		"  container) [ \"$2\" = inspect ] && cat " + q("relay") + " 2>/dev/null;;\n" +
		"  volume) case \"$2\" in rm) [ ! -f " + q("volfail") + " ];; *) true;; esac;;\n" +
		"  run) printf '%s\\n' \"$@\";;\n" +
		"esac\n"
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(container.TransportEnv, "")
	old := findEngine
	t.Cleanup(func() { findEngine = old })
	findEngine = func(context.Context, string) (container.Runtime, error) {
		return container.Runtime{Name: container.Docker, Binary: bin, VM: vm}, nil
	}
	return &fakeEngine{dir: dir, bin: bin}
}

func (f *fakeEngine) calls() []string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "calls"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (f *fakeEngine) write(t *testing.T, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// callsWith are the calls that hold every part.
func callsWith(calls []string, parts ...string) []string {
	var out []string
	for _, c := range calls {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(c, p)
		}
		if ok {
			out = append(out, c)
		}
	}
	return out
}

// containerRunner is a runner whose server is serverURL, with only its
// container state: no terminal host.
func containerRunner(t *testing.T, serverURL string) *Runner {
	t.Helper()
	r := &Runner{
		opts:  Options{ServerURL: serverURL, DataDir: t.TempDir()},
		log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		guard: testGuard(t),
	}
	t.Cleanup(r.closeGateways)
	return r
}

// On an engine in a VM (Docker Desktop) a run's gateway listens on this
// machine's loopback and the run's relay container serves its socket in a
// volume, which the run's container mounts: the probe starts the relay,
// the gateway call keeps it running with the gateway's port (a runner
// that restarted listens on the same one), the list leaves relays out,
// and removing the gateway removes its relay and volume after the run's
// container, keeping the folder while the volume is still held.
func TestRunnerRelayGateway(t *testing.T) {
	eng := newFakeEngine(t, true)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, "server:"+req.URL.Path)
	}))
	t.Cleanup(api.Close)
	r := containerRunner(t, api.URL)
	policy := runnerapi.ContainerPolicy{
		Home: filepath.Join(t.TempDir(), "home"), Network: "allowlist", Instance: "inst", AgentKinds: []string{"claude"},
	}
	const runID = "run_relay"
	relay := relayPrefix + runID

	var prep runnerapi.ContainerPrepareResponse
	if status := post(t, r, runnerapi.PathContainerPrepare, runnerapi.ContainerPrepareRequest{
		Policy: policy, TaskID: "tsk_relay", RunID: runID, AgentKind: "claude", Cwd: t.TempDir(), Name: "platform-" + runID,
	}, &prep); status != http.StatusOK {
		t.Fatalf("prepare: %d", status)
	}
	if !prep.Gateway || prep.Transport != container.TransportRelay || prep.Relay != relay {
		t.Fatalf("prepare = %+v; want the relay transport and its relay", prep)
	}
	mount := "type=volume,source=" + relay + ",target=" + container.GatewayMount + ",readonly"
	if !strings.Contains(strings.Join(prep.Opts, " "), mount) {
		t.Fatalf("options %q do not mount the relay's volume (%s)", prep.Opts, mount)
	}
	if len(callsWith(eng.calls(), "run", "-d")) != 0 {
		t.Fatal("prepare started the relay; the probe does")
	}
	gw := r.gateway(runID)
	if gw == nil || gw.transport != container.TransportRelay {
		t.Fatalf("gateway = %+v", gw)
	}
	port := gw.port
	b, err := os.ReadFile(filepath.Join(gw.dir, gatewayPortFile))
	if err != nil || strings.TrimSpace(string(b)) != strconv.Itoa(port) {
		t.Fatalf("port file = %q, %v; want %d", b, err, port)
	}
	if got := tcpGet(t, port, "/api/health"); !strings.Contains(got, "server:/api/health") {
		t.Fatalf("the gateway's TCP port does not serve the API: %q", got)
	}

	// The probe starts the relay in the instance's image, forwarding to
	// the gateway's port through the engine's name for this machine.
	if status := post(t, r, runnerapi.PathContainerRun, runnerapi.ContainerRunRequest{
		Policy: policy, Argv: container.GatewayProbe(), GatewayRun: runID,
	}, nil); status != http.StatusOK {
		t.Fatalf("probe: %d", status)
	}
	started := callsWith(eng.calls(), "run", "-d", "--name "+relay, "TCP:host.docker.internal:"+strconv.Itoa(port))
	if len(started) != 1 || !strings.Contains(started[0], container.DefaultPlan("").Image) ||
		!strings.Contains(started[0], "dev.platform.instance=inst") {
		t.Fatalf("relay starts = %q; calls:\n%s", started, strings.Join(eng.calls(), "\n"))
	}
	if probe := callsWith(eng.calls(), "run", mount, "gw.sock"); len(probe) != 1 {
		t.Fatalf("probe runs with the relay's volume = %q", probe)
	}

	// Running with the gateway's port: the gateway call leaves it be, also
	// after a restart, which listens on the recorded port again.
	eng.write(t, "relay", "true|"+strconv.Itoa(port)+"\n")
	r.closeGateways()
	if status := post(t, r, runnerapi.PathContainerGateway, runnerapi.ContainerGatewayRequest{
		Policy: policy, TaskID: "tsk_relay", RunID: runID, AgentKind: "claude", TokenSHA256: "ab",
	}, nil); status != http.StatusOK {
		t.Fatalf("gateway: %d", status)
	}
	if gw := r.gateway(runID); gw == nil || gw.port != port || gw.transport != container.TransportRelay {
		t.Fatalf("reopened gateway = %+v; want port %d on the relay transport", gw, port)
	}
	if n := len(callsWith(eng.calls(), "run", "-d", "--name "+relay)); n != 1 {
		t.Fatalf("relay starts = %d; a running relay with the port was replaced", n)
	}
	// A relay forwarding to another port is replaced.
	eng.write(t, "relay", "true|1\n")
	post(t, r, runnerapi.PathContainerGateway, runnerapi.ContainerGatewayRequest{Policy: policy, RunID: runID}, nil)
	if n := len(callsWith(eng.calls(), "run", "-d", "--name "+relay)); n != 2 {
		t.Fatalf("relay starts = %d; the stale relay was kept", n)
	}

	eng.write(t, "ps", "platform-"+runID+"\n"+relay+"\n")
	var list runnerapi.ContainerListResponse
	post(t, r, runnerapi.PathContainerList, runnerapi.ContainerListRequest{Policy: policy}, &list)
	if strings.Join(list.Names, ",") != "platform-"+runID || strings.Join(list.Gateways, ",") != runID {
		t.Fatalf("list = %+v; want the run's container and gateway, no relay", list)
	}

	// A volume still held keeps the folder, so the next sweep asks again.
	eng.write(t, "volfail", "")
	post(t, r, runnerapi.PathContainerRemove, runnerapi.ContainerRemoveRequest{
		Policy: policy, Names: []string{"platform-" + runID}, Gateways: []string{runID},
	}, nil)
	if _, err := os.Stat(gw.dir); err != nil {
		t.Fatalf("the folder of a gateway whose volume stayed is gone: %v", err)
	}
	if err := os.Remove(filepath.Join(eng.dir, "volfail")); err != nil {
		t.Fatal(err)
	}
	post(t, r, runnerapi.PathContainerRemove, runnerapi.ContainerRemoveRequest{Policy: policy, Gateways: []string{runID}}, nil)
	if _, err := os.Stat(gw.dir); !os.IsNotExist(err) {
		t.Fatalf("the gateway's folder is still there: %v", err)
	}
	calls := eng.calls()
	// The first of the calls from index from on that holds every part.
	order := func(from int, parts ...string) int {
		for i := max(from, 0); i < len(calls); i++ {
			if len(callsWith([]string{calls[i]}, parts...)) == 1 {
				return i
			}
		}
		return -1
	}
	// The removal starts after the list; the relay was replaced before it.
	task := order(order(0, "ps", "-a"), "rm", "-f", "platform-"+runID)
	relayRm := order(task, "rm", "-f", relay)
	volRm := order(relayRm, "volume", "rm", relay)
	if task < 0 || relayRm < 0 || volRm < 0 {
		t.Fatalf("removal order: task container %d, relay %d, volume %d; calls:\n%s", task, relayRm, volRm, strings.Join(calls, "\n"))
	}
	if r.gateway(runID) != nil {
		t.Fatal("the gateway is still open")
	}
}

// The shared gateway's relay carries this runner's instance, so a server or
// another runner on the same engine keeps its own.
func TestRunnerSharedRelayName(t *testing.T) {
	r := containerRunner(t, "http://server.example")
	if got, want := r.relayName(sharedGatewayKey), relayPrefix+"shared-"+container.Instance(r.opts.DataDir); got != want {
		t.Fatalf("shared relay = %q, want %q", got, want)
	}
	if got := r.relayName("run_x"); got != relayPrefix+"run_x" {
		t.Fatalf("run relay = %q", got)
	}
}

// A container on the full network of an engine in a VM reaches this
// machine's loopback, so it is refused while the server takes no token; on
// the allowlist network, or with a token, it starts.
func TestRunnerRefusesOpenListenerInVM(t *testing.T) {
	newFakeEngine(t, true)
	r := containerRunner(t, "http://127.0.0.1:8789")
	home := filepath.Join(t.TempDir(), "home")
	for _, c := range []struct {
		network string
		open    bool
		want    int
	}{
		{"full", true, http.StatusConflict},
		{"full", false, http.StatusOK},
		{"allowlist", true, http.StatusOK},
	} {
		policy := runnerapi.ContainerPolicy{Home: home, Network: c.network, Instance: "inst", OpenListener: c.open}
		runID := "run_" + c.network + strconv.FormatBool(c.open)
		got := post(t, r, runnerapi.PathContainerPrepare, runnerapi.ContainerPrepareRequest{
			Policy: policy, TaskID: "tsk", RunID: runID, AgentKind: "claude", Cwd: t.TempDir(), Name: "platform-" + runID,
		}, nil)
		if got != c.want {
			t.Errorf("network %s, open listener %v: prepare = %d, want %d", c.network, c.open, got, c.want)
		}
	}
	// Not on an engine on this machine's kernel: its bridge does not reach
	// the loopback. Only Linux has one.
	if (container.Runtime{}).InVM() {
		return
	}
	newFakeEngine(t, false)
	r.ctr.found = time.Time{}
	policy := runnerapi.ContainerPolicy{Home: home, Network: "full", Instance: "inst", OpenListener: true}
	if got := post(t, r, runnerapi.PathContainerPrepare, runnerapi.ContainerPrepareRequest{
		Policy: policy, TaskID: "tsk", RunID: "run_kernel", AgentKind: "claude", Cwd: t.TempDir(), Name: "platform-run_kernel",
	}, nil); got != http.StatusOK {
		t.Fatalf("an engine on this kernel: prepare = %d", got)
	}
}

// A destination the allowlist refuses is pushed on the event stream as it
// happens, through the tunnel the server reads it from, and is then no
// longer queued for the gateway call; with no stream open it waits for
// that call.
func TestRunnerEventStreamPushesRefusals(t *testing.T) {
	// Where the test's data directory is too long a path for a socket.
	short, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	t.Setenv("XDG_RUNTIME_DIR", short)
	r := containerRunner(t, "http://server.example")
	policy := runnerapi.ContainerPolicy{Network: "allowlist", Instance: "inst"}
	const runID = "run_push"
	gw, err := r.openRunGateway(runID, "allowlist", container.TransportSocket, policy, "claude", nil)
	if err != nil {
		t.Fatal(err)
	}
	client := tunnelClient(t, r)

	ctx, cancel := context.WithCancel(context.Background())
	body, err := client.Stream(ctx, runnerapi.PathEvents)
	if err != nil {
		t.Fatal(err)
	}
	lines := make(chan runnerapi.Event, 4)
	go func() {
		sc := bufio.NewScanner(body)
		for sc.Scan() {
			var ev runnerapi.Event
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				lines <- ev
			}
		}
		close(lines)
	}()
	if status := socketGet(t, gw.srv.Path(), "http://blocked.example/"); status != http.StatusForbidden {
		t.Fatalf("proxy answer = %d, want 403", status)
	}
	select {
	case ev := <-lines:
		if ev.Type != runnerapi.EventEgressBlocked || ev.RunID != runID || ev.Egress == nil ||
			ev.Egress.Host != "blocked.example" || ev.Egress.Port != 80 {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the refused destination was not pushed within 2 s")
	}
	if left := gw.takePending(); len(left) != 0 {
		t.Fatalf("still queued after the push: %+v", left)
	}
	// The same destination again is not news.
	socketGet(t, gw.srv.Path(), "http://blocked.example/")
	select {
	case ev, ok := <-lines:
		if ok {
			t.Fatalf("pushed again: %+v", ev)
		}
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	_ = body.Close()
	for range lines {
	}

	// No stream: the gateway call answers it.
	time.Sleep(50 * time.Millisecond)
	socketGet(t, gw.srv.Path(), "http://other.example:8443/")
	var out runnerapi.ContainerGatewayResponse
	if err := client.Call(context.Background(), runnerapi.PathContainerGateway,
		runnerapi.ContainerGatewayRequest{Policy: policy, RunID: runID}, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Blocked) != 1 || out.Blocked[0].Host != "other.example" || out.Blocked[0].Port != 8443 {
		t.Fatalf("gateway call answered %+v", out.Blocked)
	}
}

// tunnelClient serves r over a real tunnel, as a connected runner, and
// returns the server's client for it.
func tunnelClient(t *testing.T, r *Runner) runnerapi.Client {
	t.Helper()
	serverSide, runnerSide := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		_ = tunnel.Serve(ctx, runnerSide, r.Handler())
		close(served)
	}()
	peer := tunnel.NewPeer(serverSide)
	t.Cleanup(func() {
		_ = peer.Close()
		cancel()
		<-served
	})
	return runnerapi.Client{HTTP: peer.Client()}
}

// socketGet sends a proxy GET for url to a gateway's socket and returns the
// answer's status.
func socketGet(t *testing.T, socket, url string) int {
	t.Helper()
	c, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial gateway: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.WriteProxy(c); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// tcpGet sends a GET for path to a gateway's TCP port and returns the whole
// answer.
func tcpGet(t *testing.T, port int, path string) string {
	t.Helper()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("dial gateway: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	host := "127.0.0.1:" + strconv.Itoa(container.GatewayPort)
	if _, err := io.WriteString(c, "GET "+path+" HTTP/1.0\r\nHost: "+host+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(c)
	return string(b)
}

func TestAgentVersionFromRunImage(t *testing.T) {
	eng := newFakeEngine(t, false)
	const script = `#!/bin/sh
case "$*" in
 "container inspect --format {{.Image}} platform-run_x") echo sha256:project ;;
 run*"--network none"*"--pull=never sha256:project claude --version") echo "2.1.30 (Claude Code)" ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(eng.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := testRunner(t)
	in := runnerapi.AgentVersionsRequest{Kind: "claude", Container: "platform-run_x", Runtime: "docker"}
	var out runnerapi.AgentVersionsResponse
	if code := post(t, r, runnerapi.PathAgentVersions, in, &out); code != http.StatusOK || out.Versions["claude"] != "2.1.30" {
		t.Fatalf("container versions = %d %+v", code, out)
	}
	for _, bad := range []runnerapi.AgentVersionsRequest{
		{Container: in.Container},
		{Kind: "claude", Container: "unrelated"},
		{Kind: "claude", Container: in.Container, Runtime: "invalid"},
	} {
		if code := post(t, r, runnerapi.PathAgentVersions, bad, nil); code != http.StatusBadRequest {
			t.Errorf("bad probe %+v returned %d", bad, code)
		}
	}
	in.Container = "platform-run_gone"
	if code := post(t, r, runnerapi.PathAgentVersions, in, nil); code == http.StatusOK {
		t.Error("missing run container answered a version request")
	}
}

// A recipe decides the run's container on the runner too: no network but the
// gateway, which lets through the recipe's hosts, and a read-only workspace.
// One this build cannot carry out is refused.
func TestRunnerCarriesOutTheSandboxRecipe(t *testing.T) {
	newFakeEngine(t, false)
	t.Setenv(container.TransportEnv, container.TransportSocket) // also on a Mac
	short, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	t.Setenv("XDG_RUNTIME_DIR", short)
	r := containerRunner(t, "http://server.example")
	held := func(w string) model.SandboxRule { return model.SandboxRule{Want: w, Now: w} }
	recipe := &model.SandboxRecipe{
		Version: model.SandboxRecipeVersion, Mode: model.PermissionReadOnly,
		Mounts: []model.SandboxMount{
			{Part: model.SandboxWorkspace, Access: model.SandboxRead}, {Part: model.SandboxGit, Access: model.SandboxRead},
			{Part: model.SandboxArtifacts, Access: model.SandboxWrite},
			{Part: model.SandboxTemp, Access: model.SandboxWrite}, {Part: model.SandboxHome, Access: model.SandboxWrite},
		},
		Hosts:   model.SandboxHosts{Model: []string{"model.invalid"}, Other: held(model.SandboxRefuse)},
		Commits: held(model.SandboxNone), Push: held(model.SandboxNone), API: held(model.SandboxReading),
		AskSecrets: held(model.SandboxNone), Tools: held(model.SandboxAgent),
	}
	cwd := t.TempDir()
	in := runnerapi.ContainerPrepareRequest{
		Policy: runnerapi.ContainerPolicy{Home: filepath.Join(t.TempDir(), "home"), Network: "allowlist", Instance: "inst", AgentKinds: []string{"claude"}},
		TaskID: "tsk_box", RunID: "run_box", AgentKind: "claude", Cwd: cwd, Name: "platform-run_box", Recipe: recipe,
	}
	var prep runnerapi.ContainerPrepareResponse
	if status := post(t, r, runnerapi.PathContainerPrepare, in, &prep); status != http.StatusOK {
		t.Fatalf("prepare: %d", status)
	}
	opts := strings.Join(prep.Opts, " ")
	tree := strings.Index(opts, "type=bind,source="+cwd+",target="+cwd+",readonly")
	folder := strings.Index(opts, "type=bind,source="+filepath.Join(cwd, ".delta-agent-artifacts"))
	if !strings.Contains(opts, "--network none") || tree < 0 || folder < tree {
		t.Fatalf("options = %s", opts)
	}
	// The policy names claude's hosts; the recipe's are what counts.
	// A name that does not resolve is refused otherwise.
	sock := r.gateway("run_box").srv.Path()
	for host, want := range map[string]bool{"model.invalid": true, "api.anthropic.com": false} {
		if got := socketGet(t, sock, "http://"+host+"/") != http.StatusForbidden; got != want {
			t.Errorf("%s allowed = %v, want %v", host, got, want)
		}
	}

	// Codex signs in from its own folder on this machine, which the start
	// needs, and the person's files come along read-only.
	codex := *recipe
	codex.Mounts = append(slices.Clone(recipe.Mounts),
		model.SandboxMount{Part: model.SandboxSignInFolder, Access: model.SandboxWrite, Shared: model.SandboxSharedAgent},
		model.SandboxMount{Part: model.SandboxPersonal, Access: model.SandboxRead})
	r.home = t.TempDir()
	for path, body := range map[string]string{"AGENTS.md": "mine", "auth.json": "never"} {
		if err := os.MkdirAll(filepath.Join(r.home, ".codex"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(r.home, ".codex", path), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	with := in
	with.TaskID, with.RunID, with.Name, with.AgentKind, with.Recipe = "tsk_codex", "run_codex", "platform-run_codex", "codex", &codex
	if status := post(t, r, runnerapi.PathContainerPrepare, with, nil); status == http.StatusOK {
		t.Error("Codex started without a sign-in for the sandbox")
	}
	login, err := taskhome.NewLogin(r.opts.DataDir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(login.Home, ".codex", "auth.json"), []byte("stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := login.Close(); err != nil {
		t.Fatal(err)
	}
	if status := post(t, r, runnerapi.PathContainerPrepare, with, &prep); status != http.StatusOK {
		t.Fatalf("prepare codex: %d", status)
	}
	home := taskhome.Dir(r.opts.DataDir, "tsk_codex")
	opts = strings.Join(prep.Opts, " ")
	bind := func(dir string) string { return "type=bind,source=" + dir + ",target=" + dir }
	if prep.Home != home || !strings.Contains(opts, bind(home)) || !strings.Contains(opts, bind(taskhome.SignInDir(r.opts.DataDir, "codex"))) ||
		!strings.Contains(opts, bind(taskhome.PersonalDir(home))+",readonly") || strings.Contains(opts, in.Policy.Home) {
		t.Errorf("home %s, options = %s", prep.Home, opts)
	}
	if raw, err := os.ReadFile(filepath.Join(home, ".codex", "AGENTS.md")); err != nil || string(raw) != "mine" {
		t.Errorf("the person's instructions = %q, %v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(home, ".codex", "auth.json")); err != nil || string(raw) != "stand-in" {
		t.Errorf("the task's sign-in = %q, %v", raw, err)
	}

	// Claude Code without a held sign-in has the home its tasks share here,
	// once it is signed in there, and never the one every container shares.
	own := *recipe
	own.Mounts = slices.Clone(recipe.Mounts)
	own.Mounts[4].Shared = model.SandboxSharedAgent
	with = in
	with.RunID, with.Name, with.Recipe = "run_claude", "platform-run_claude", &own
	if status := post(t, r, runnerapi.PathContainerPrepare, with, nil); status == http.StatusOK {
		t.Error("Claude Code started without a sign-in for the sandbox")
	}
	home = taskhome.AgentDir(r.opts.DataDir, "claude")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status := post(t, r, runnerapi.PathContainerPrepare, with, &prep); status != http.StatusOK {
		t.Fatalf("prepare claude: %d", status)
	}
	if opts = strings.Join(prep.Opts, " "); prep.Home != home || !strings.Contains(opts, bind(home)) || strings.Contains(opts, in.Policy.Home) {
		t.Errorf("home %s, options = %s", prep.Home, opts)
	}
	own.Mounts[4].Shared = model.SandboxSharedTasks
	if status := post(t, r, runnerapi.PathContainerPrepare, with, nil); status == http.StatusOK {
		t.Error("a sandboxed run started in the home every container shares")
	}

	in.RunID, in.Name, in.Policy.Network = "run_open", "platform-run_open", "full"
	if status := post(t, r, runnerapi.PathContainerPrepare, in, nil); status == http.StatusOK {
		t.Error("a recipe started on the full network")
	}
	in.Policy.Network, recipe.Version = "allowlist", model.SandboxRecipeVersion+1
	if status := post(t, r, runnerapi.PathContainerPrepare, in, nil); status == http.StatusOK {
		t.Error("a recipe of another version started")
	}
}

// On a direct network the runner's container has the engine's own network and
// the gateway serves the API alone. A policy and a recipe that name different
// networks start nothing, and Read only never gets a direct one.
func TestRunnerDirectSandboxNetwork(t *testing.T) {
	newFakeEngine(t, false)
	t.Setenv(container.TransportEnv, container.TransportSocket) // also on a Mac
	short, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	t.Setenv("XDG_RUNTIME_DIR", short)
	r := containerRunner(t, "http://server.example")
	held := func(w string) model.SandboxRule { return model.SandboxRule{Want: w, Now: w} }
	recipe := func(mode string) *model.SandboxRecipe {
		return &model.SandboxRecipe{
			Version: model.SandboxRecipeVersion, Mode: mode, Network: model.SandboxDirect,
			Mounts: []model.SandboxMount{
				{Part: model.SandboxWorkspace, Access: model.SandboxWrite}, {Part: model.SandboxGit, Access: model.SandboxWrite},
				{Part: model.SandboxArtifacts, Access: model.SandboxWrite},
				{Part: model.SandboxTemp, Access: model.SandboxWrite}, {Part: model.SandboxHome, Access: model.SandboxWrite},
			},
			Hosts:   model.SandboxHosts{Model: []string{"model.invalid"}, Other: model.SandboxRule{Want: model.SandboxRefuse, Now: model.SandboxAnyHost}},
			Commits: held(model.SandboxOwnBranch), Push: held(model.SandboxAgent), API: held(model.SandboxTask),
			AskSecrets: held(model.SandboxAsk), Tools: held(model.SandboxAgent),
		}
	}
	home := filepath.Join(t.TempDir(), "home")
	prepare := func(id, mode, network string) (int, string) {
		var prep runnerapi.ContainerPrepareResponse
		status := post(t, r, runnerapi.PathContainerPrepare, runnerapi.ContainerPrepareRequest{
			Policy: runnerapi.ContainerPolicy{Home: home, Network: network, Instance: "inst"},
			TaskID: "tsk_direct", RunID: id, AgentKind: "claude", Cwd: t.TempDir(), Name: "platform-" + id, Recipe: recipe(mode),
		}, &prep)
		return status, strings.Join(prep.Opts, " ")
	}
	status, opts := prepare("run_direct", model.PermissionSandbox, "full")
	if status != http.StatusOK || strings.Contains(opts, "--network none") || strings.Contains(opts, "HTTPS_PROXY") {
		t.Fatalf("direct network: %d, options %s", status, opts)
	}
	if got := socketGet(t, r.gateway("run_direct").srv.Path(), "http://model.invalid/"); got != http.StatusForbidden && got != http.StatusNotFound && got != http.StatusMethodNotAllowed {
		t.Errorf("the API's gateway forwards to a host: %d", got)
	}
	if status, _ := prepare("run_mixed", model.PermissionSandbox, "allowlist"); status == http.StatusOK {
		t.Error("a direct recipe started under an allowlist policy")
	}
	if status, _ := prepare("run_reads", model.PermissionReadOnly, "full"); status == http.StatusOK {
		t.Error("Read only started on a direct network")
	}
}

// A question of a run's gateway goes to the server while a stream is open, once
// per stream, and the connection goes on with the answer. Without a stream the
// host is refused.
func TestRunnerAsksTheServer(t *testing.T) {
	short, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	t.Setenv("XDG_RUNTIME_DIR", short)
	service := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(service.Close)
	_, portText, _ := net.SplitHostPort(service.Listener.Addr().String())
	port, _ := strconv.Atoi(portText)
	r := containerRunner(t, "http://server.example")
	rule := func(now string) model.SandboxRule { return model.SandboxRule{Want: now, Now: now} }
	recipe := &model.SandboxRecipe{
		Version: model.SandboxRecipeVersion, Mode: model.PermissionAsk,
		Mounts: []model.SandboxMount{
			{Part: model.SandboxWorkspace, Access: model.SandboxWrite}, {Part: model.SandboxGit, Access: model.SandboxWrite},
			{Part: model.SandboxArtifacts, Access: model.SandboxWrite},
			{Part: model.SandboxTemp, Access: model.SandboxWrite}, {Part: model.SandboxHome, Access: model.SandboxWrite},
		},
		Hosts: model.SandboxHosts{Model: []string{}, List: []string{}, Other: rule(model.SandboxAsk)}, Commits: rule(model.SandboxOwnBranch),
		Push: rule(model.SandboxAsk), API: rule(model.SandboxTask), AskSecrets: rule(model.SandboxAsk), Tools: rule(model.SandboxAgent),
	}
	const runID = "run_ask"
	gw, err := r.openRunGateway(runID, "allowlist", container.TransportSocket, runnerapi.ContainerPolicy{Network: "allowlist", Instance: "inst"}, "claude", recipe)
	if err != nil {
		t.Fatal(err)
	}
	get := func() <-chan int {
		out := make(chan int, 1)
		go func() { out <- socketGet(t, gw.srv.Path(), service.URL+"/") }()
		return out
	}
	status := func(got <-chan int, want int) {
		t.Helper()
		select {
		case s := <-got:
			if s != want {
				t.Fatalf("status %d, want %d", s, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no answer, want %d", want)
		}
	}
	status(get(), http.StatusForbidden) // no server listens

	client := tunnelClient(t, r)
	stream := func() (next func() runnerapi.Event, stop func()) {
		ctx, cancel := context.WithCancel(context.Background())
		body, err := client.Stream(ctx, runnerapi.PathEvents)
		if err != nil {
			t.Fatal(err)
		}
		lines := make(chan runnerapi.Event, 16)
		go func() {
			sc := bufio.NewScanner(body)
			for sc.Scan() {
				var ev runnerapi.Event
				if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Type == runnerapi.EventSandboxAsk {
					lines <- ev
				}
			}
		}()
		return func() runnerapi.Event {
			t.Helper()
			select {
			case ev := <-lines:
				return ev
			case <-time.After(10 * time.Second):
				t.Fatal("no question on the stream")
			}
			return runnerapi.Event{}
		}, func() { cancel(); _ = body.Close() }
	}
	next, stop := stream()
	for end := time.Now().Add(5 * time.Second); r.ctr.events.listeners() == 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	got := get()
	if ev := next(); ev.RunID != runID || ev.Ask == nil || ev.Ask.Host != "127.0.0.1" || ev.Ask.Port != port || !ev.Ask.Private || !ev.Ask.Own {
		t.Fatalf("event = %+v, ask %+v", ev, ev.Ask)
	}
	// The stream breaks while the connection waits: the next one carries the
	// question again.
	stop()
	next, stop = stream()
	defer stop()
	if ev := next(); ev.Ask == nil || ev.Ask.Port != port {
		t.Fatalf("event = %+v", ev)
	}
	var out runnerapi.ContainerAnswerResponse
	answer := runnerapi.ContainerAnswerRequest{RunID: runID, Host: "127.0.0.1", Port: port, Answer: egress.Answer{Open: true, Private: true}}
	if err := client.Call(context.Background(), runnerapi.PathContainerAnswer, answer, &out); err != nil || !out.Heard {
		t.Fatalf("answer = %+v, %v", out, err)
	}
	status(got, http.StatusOK)
	status(get(), http.StatusOK)
	answer.RunID = "run_none"
	if err := client.Call(context.Background(), runnerapi.PathContainerAnswer, answer, &out); err == nil {
		t.Error("a run without a gateway was answered")
	}
}
