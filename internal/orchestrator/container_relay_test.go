//go:build unix

package orchestrator

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

// vmEngine is a fake engine that runs containers in a VM, as Docker
// Desktop does: gateways take the relay transport.
func vmEngine(t *testing.T) *fakeEngine {
	t.Helper()
	eng := newFakeEngine(t)
	t.Setenv(container.TransportEnv, "")
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin, VM: true}, nil)
	return eng
}

// tcpRequest sends one raw HTTP request to a gateway's TCP port and
// returns the whole response.
func tcpRequest(t *testing.T, port int, req string) string {
	t.Helper()
	c, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("dial gateway: %v", err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatal(err)
	}
	resp, _ := io.ReadAll(bufio.NewReader(c))
	return string(resp)
}

// gatewayPort reads the port a relay gateway's folder records.
func gatewayPort(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, gatewayPortFile))
	if err != nil {
		t.Fatalf("port file: %v", err)
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func callsWith(calls []string, parts ...string) []string {
	var out []string
	for _, c := range calls {
		ok := true
		for _, p := range parts {
			if !strings.Contains(c, p) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, c)
		}
	}
	return out
}

// On an engine in a VM the run's gateway listens on this machine's
// loopback, and a relay container serves its socket in a volume, which
// the run's container mounts where the folder would be: on the allowlist
// network the agent's container still has no network, and the probe goes
// through the relay before the agent is typed.
func TestStartInContainerRelay(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := vmEngine(t)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, allowlistConfig(t, dataDir, "github.com"))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	o.SetContainerAPI(func(taskID string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "api for %s: %s", taskID, r.URL.Path)
		})
	})
	createModeTask(t, o, "tsk_relay", repo, "claude", "")
	view, err := o.StartTask(context.Background(), "tsk_relay")
	if err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", view.Task, err)
	}
	runs, err := st.ListRuns(context.Background(), "tsk_relay")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	runID := runs[0].ID
	relay := gatewayRelayPrefix + runID
	gwDir := filepath.Join(dataDir, "container", "gw", runID)
	port := gatewayPort(t, gwDir)

	body, err := os.ReadFile(filepath.Join(dataDir, "task-scope", "tsk_relay", "bin", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"'--network' 'none'",
		"'--mount' " + shellQuote("type=volume,source="+relay+",target=/run/platform,readonly"),
		"'--env' 'HTTPS_PROXY=" + container.GatewayURL() + "'",
		`exec "$0" "$@"' 'claude' "$@"`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("wrapper missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "type=bind,source="+gwDir) {
		t.Errorf("wrapper bind-mounts the gateway folder on the relay transport:\n%s", body)
	}

	calls := eng.calls(t)
	started := callsWith(calls, "run ", " -d ", "--name "+relay, "socat",
		"UNIX-LISTEN:/run/platform/gw.sock", "TCP:host.docker.internal:"+strconv.Itoa(port),
		"type=volume,source="+relay+",target=/run/platform", "dev.platform.gateway="+runID)
	if len(started) != 1 {
		t.Errorf("relay container started %d times: %q", len(started), calls)
	}
	if len(callsWith(calls, "volume inspect", relay)) == 0 {
		t.Errorf("relay volume not ensured: %q", calls)
	}
	probes := callsWith(calls, "run ", "--network none", "type=volume,source="+relay+",target=/run/platform,readonly", "UNIX-CONNECT:/run/platform/gw.sock")
	if len(probes) != 1 {
		t.Errorf("probes through the relay = %d: %q", len(probes), calls)
	}
	if strings.Index(strings.Join(calls, "\n"), "--name "+relay) > strings.Index(strings.Join(calls, "\n"), probes[0]) {
		t.Error("the probe ran before the relay started")
	}

	events, err := st.ListEvents(context.Background(), "tsk_relay", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Type == "run.starting" && ev.Payload["container_relay"] != relay {
			t.Errorf("run.starting container_relay = %v, want %s", ev.Payload["container_relay"], relay)
		}
	}

	// The gateway itself is on this machine's loopback.
	if resp := tcpRequest(t, port, "GET /api/tasks HTTP/1.1\r\nHost: 127.0.0.1:28789\r\nConnection: close\r\n\r\n"); !strings.HasSuffix(resp, "api for tsk_relay: /api/tasks") {
		t.Errorf("API through the TCP gateway = %q", resp)
	}
	if resp := tcpRequest(t, port, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n"); !strings.HasPrefix(resp, "HTTP/1.1 403") {
		t.Errorf("CONNECT example.com through the TCP gateway = %q, want 403", resp)
	}
}

// Every relay start is probed: the relay container is the run's own.
func TestRelayProbeIsNotCached(t *testing.T) {
	eng := vmEngine(t)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, _, fake := newPhase3Test(t, allowlistConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	for _, id := range []string{"tsk_r1", "tsk_r2"} {
		createModeTask(t, o, id, repo, "claude", "")
		if view, err := o.StartTask(context.Background(), id); err != nil || view.Task.Status == model.TaskFailed {
			t.Fatalf("StartTask %s = %+v, %v", id, view.Task, err)
		}
	}
	if n := len(callsWith(eng.calls(t), "run ", "UNIX-CONNECT:/run/platform/gw.sock")); n != 2 {
		t.Errorf("relay probes = %d, want 2", n)
	}
}

// A container on the full network reaches Delta Agent's own listener under an
// engine in a VM (host.docker.internal is this machine's loopback) and
// under any engine when the listener is beyond the loopback. Without a
// token that listener would let the agent act as the operator, so the
// start fails; a token, the allowlist network or a loopback listener on a
// local engine lets it through.
func TestFullNetworkRefusesAnOpenListener(t *testing.T) {
	cases := []struct {
		name    string
		vm      bool
		addr    string
		token   bool
		network string
		refused bool
	}{
		{"vm, no token", true, "127.0.0.1:8789", false, config.ContainerNetworkFull, true},
		{"vm, token", true, "127.0.0.1:8789", true, config.ContainerNetworkFull, false},
		{"vm, allowlist", true, "127.0.0.1:8789", false, config.ContainerNetworkAllowlist, false},
		{"local, wildcard, no token", false, "0.0.0.0:8789", false, config.ContainerNetworkFull, true},
		{"local, loopback, no token", false, "127.0.0.1:8789", false, config.ContainerNetworkFull, enginesInVM()},
		{"local, wildcard, host network", false, "0.0.0.0:8789", false, config.ContainerNetworkHost, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			eng := newFakeEngine(t)
			if c.vm {
				t.Setenv(container.TransportEnv, "")
			}
			stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin, VM: c.vm}, nil)
			dataDir := t.TempDir()
			repo := newGitRepo(t)
			base := containerConfig(t, dataDir)
			o, _, fake := newPhase3Test(t, func(cfg *config.Config) {
				base(cfg)
				cfg.Container.Network = c.network
				cfg.Server.Addr = c.addr
				cfg.Server.Token = ""
				if c.token {
					cfg.Server.Token = "operator-secret"
				}
			})
			fake.mu.Lock()
			fake.shell = "bash"
			fake.mu.Unlock()
			createModeTask(t, o, "tsk_open", repo, "claude", "")
			_, err := o.StartTask(context.Background(), "tsk_open")
			view, _ := o.GetTask(context.Background(), "tsk_open")
			refused := view.Task.Status == model.TaskFailed && strings.Contains(view.Task.Error, "takes no token")
			if refused != c.refused {
				t.Fatalf("refused = %v, want %v (err %v, task %s %q)", refused, c.refused, err, view.Task.Status, view.Task.Error)
			}
			if refused && len(fake.workspaceEnvs()) != 0 {
				t.Error("the agent was started")
			}
			// A check would run the agent's code on the same network.
			_, err = o.runInContainer(context.Background(), "", "true")
			if gotRefused := err != nil && strings.Contains(err.Error(), "takes no token"); gotRefused != c.refused {
				t.Errorf("one-shot container refused = %v, want %v (%v)", gotRefused, c.refused, err)
			}
		})
	}
}

// The container sweep removes the relay containers and volumes of ended
// runs (and the shared one once the allowlist network is off), keeps a
// live run's, and starts a live run's relay again when it is gone.
func TestSweepGatewayRelays(t *testing.T) {
	eng := vmEngine(t)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	createSharedTask(t, st, "tsk_rs", repo)
	now := time.Now().UTC()
	for _, r := range []model.Run{
		{ID: "run_live", TaskID: "tsk_rs", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: now},
		{ID: "run_ended", TaskID: "tsk_rs", Attempt: 2, AgentKind: "claude", Status: model.RunEnded, StartedAt: now, EndedAt: &now},
	} {
		if err := st.CreateRun(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	gw, err := o.openRunGateway("tsk_rs", "run_live", "claude", gatewayFull, container.TransportRelay)
	if err != nil {
		t.Fatal(err)
	}
	shared := o.gatewayRelayName(sharedGatewayKey)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(eng.dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("ps", "platform-run_live\n"+gatewayRelayPrefix+"run_live\n"+gatewayRelayPrefix+"run_ended\n"+shared+"\n")
	write("volumes", gatewayRelayPrefix+"run_live\n"+gatewayRelayPrefix+"run_ended\n"+shared+"\n")
	write("relay", fmt.Sprintf("true|%d\n", gw.port))
	o.sweepContainers(context.Background())

	calls := eng.calls(t)
	rm := callsWith(calls, "rm -f ")
	if len(rm) != 1 || !strings.Contains(rm[0], gatewayRelayPrefix+"run_ended") || !strings.Contains(rm[0], shared) ||
		strings.Contains(rm[0], "run_live") {
		t.Errorf("containers removed = %q", rm)
	}
	vrm := callsWith(calls, "volume rm ")
	if len(vrm) != 2 || len(callsWith(vrm, "run_ended")) != 1 || len(callsWith(vrm, shared)) != 1 {
		t.Errorf("volumes removed = %q", vrm)
	}
	if n := len(callsWith(calls, "run ", "-d")); n != 0 {
		t.Errorf("a running relay was started again: %q", calls)
	}

	// The live run's relay is gone: the next sweep starts it again.
	write("ps", "platform-run_live\n")
	write("volumes", gatewayRelayPrefix+"run_live\n")
	_ = os.Remove(filepath.Join(eng.dir, "relay"))
	_ = os.Remove(filepath.Join(eng.dir, "calls"))
	o.sweepContainers(context.Background())
	calls = eng.calls(t)
	if n := len(callsWith(calls, "run ", "-d", "--name "+gatewayRelayPrefix+"run_live", "host.docker.internal:"+strconv.Itoa(gw.port))); n != 1 {
		t.Errorf("relay restarts = %d: %q", n, calls)
	}
	if n := len(callsWith(calls, "volume rm")); n != 0 {
		t.Errorf("a live run's volume was removed: %q", calls)
	}
}

// A restarted server listens again on the port a live run's relay gateway
// recorded, so its relay keeps forwarding; when that port is taken it
// takes a new one and records it.
func TestReopenRelayGatewayKeepsItsPort(t *testing.T) {
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	createSharedTask(t, st, "tsk_rp", repo)
	now := time.Now().UTC()
	for _, id := range []string{"run_a", "run_b"} {
		if err := st.CreateRun(context.Background(), model.Run{ID: id, TaskID: "tsk_rp", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	root, err := o.containerGatewayRoot()
	if err != nil {
		t.Fatal(err)
	}
	record := func(id string, port int) {
		t.Helper()
		dir := filepath.Join(root, id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, gatewayModeFile), []byte("full\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, gatewayPortFile), []byte(strconv.Itoa(port)+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gateway := func(id string) *runGateway {
		t.Helper()
		o.ctr.mu.Lock()
		defer o.ctr.mu.Unlock()
		gw := o.ctr.gateways[id]
		if gw == nil || gw.transport != container.TransportRelay {
			t.Fatalf("reopened gateway %s = %+v", id, gw)
		}
		return gw
	}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	takenPort := taken.Addr().(*net.TCPAddr).Port
	record("run_b", takenPort)

	// Nothing keeps a port free between closing it here and the gateway
	// listening on it: another process may take it. So run_a gets a fresh
	// port for each try, and only a gateway that never comes back on its
	// recorded port fails.
	const tries = 20
	var a *runGateway
	for try := 1; ; try++ {
		free, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		freePort := free.Addr().(*net.TCPAddr).Port
		free.Close()
		record("run_a", freePort)
		o.SetContainerAPI(func(taskID string) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "api "+taskID) })
		})
		if a = gateway("run_a"); a.port == freePort {
			break
		}
		if try == tries {
			t.Fatalf("run_a never reopened on its recorded port in %d tries; last: listens on %d, recorded %d", tries, a.port, freePort)
		}
		o.closeGateway("run_a", true)
	}
	b := gateway("run_b")
	if b.port == takenPort || gatewayPort(t, filepath.Join(root, "run_b")) != b.port {
		t.Errorf("run_b listens on %d (recorded %d), want a new recorded port", b.port, gatewayPort(t, filepath.Join(root, "run_b")))
	}
	if resp := tcpRequest(t, a.port, "GET /api/x HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); !strings.HasSuffix(resp, "api tsk_rp") {
		t.Errorf("reopened relay gateway API = %q", resp)
	}
}

// A container's CLI version is read in a container of its own with no
// network: a version needs no gateway, so the probe starts no relay and
// connects to none, even on a VM engine with the allowlist.
func TestContainerAgentVersionNeedsNoGateway(t *testing.T) {
	eng := versionEngine(t, "first")
	o, _, _ := newPhase3Test(t, allowlistConfig(t, t.TempDir()))
	_, _ = o.agentCLIVersion(context.Background(), agentcheck.Claude, "")
	calls := eng.calls(t)
	runs := callsWith(calls, "run ", "claude --version")
	if len(runs) != 1 {
		t.Fatalf("version runs = %d: %q", len(runs), calls)
	}
	if !strings.Contains(runs[0], "--network none") {
		t.Errorf("version run has a network: %q", runs[0])
	}
	if relay := callsWith(calls, "socat"); len(relay) != 0 {
		t.Errorf("version probe went through the gateway relay: %q", relay)
	}
}
