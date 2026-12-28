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
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

// allowlistConfig turns containers on with the allowlist network.
func allowlistConfig(t *testing.T, dataDir string, allow ...string) func(*config.Config) {
	base := containerConfig(t, dataDir)
	return func(c *config.Config) {
		base(c)
		c.Container.Network = config.ContainerNetworkAllowlist
		c.Container.Allow = allow
	}
}

// setContainerNetwork changes the configured network of a running test
// orchestrator.
func setContainerNetwork(o *Orchestrator, network string) {
	c := *o.conf()
	c.Container.Network = network
	o.cfg.Store(&c)
}

// runStatusNotes are the status messages of a task's runs.
func runStatusNotes(t *testing.T, o *Orchestrator, taskID string) []string {
	t.Helper()
	runs, err := o.st.ListRuns(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range runs {
		msgs, _, err := o.st.ListMessages(context.Background(), r.ID, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range msgs {
			if m.Kind == model.KindStatus {
				out = append(out, m.Content)
			}
		}
	}
	return out
}

// gatewayRequest sends one raw HTTP request to the gateway socket in dir
// and returns the whole response.
func gatewayRequest(t *testing.T, dir, req string) string {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(dir, container.GatewaySocket))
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

// On the allowlist network the run's container has no network but its
// gateway: --network none, the gateway folder mounted, the proxy variables
// set and the relay started before the agent. The gateway serves the
// task's API and refuses a host neither the agent's model API nor
// [container] allow names, which lands on the timeline and in the
// conversation once.
func TestStartInContainerAllowlist(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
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
	if err := st.CreateTask(context.Background(), model.Task{ID: "tsk_allow", Title: "a", Prompt: "do", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	view, err := o.StartTask(context.Background(), "tsk_allow")
	if err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", view.Task, err)
	}
	runs, err := st.ListRuns(context.Background(), "tsk_allow")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	runID := runs[0].ID
	body, err := os.ReadFile(filepath.Join(dataDir, "task-scope", "tsk_allow", "bin", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	gwDir := filepath.Join(dataDir, "container", "gw", runID)
	for _, want := range []string{
		"'--network' 'none'",
		"'--env' 'HTTPS_PROXY=" + container.GatewayURL() + "'",
		"'--env' 'https_proxy=" + container.GatewayURL() + "'",
		"'--env' 'NO_PROXY=127.0.0.1,localhost,::1'",
		"'--env' 'NODE_USE_ENV_PROXY=1'",
		"'--mount' " + shellQuote("type=bind,source="+gwDir+",target=/run/platform,readonly"),
		`exec "$0" "$@"' 'claude' "$@"`,
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("wrapper missing %q:\n%s", want, body)
		}
	}
	if env := fake.workspaceEnvs()[0]; env[envPlatformURL] != container.GatewayURL() {
		t.Errorf("%s = %q, want %s", envPlatformURL, env[envPlatformURL], container.GatewayURL())
	}
	if b, _ := os.ReadFile(filepath.Join(gwDir, gatewayModeFile)); strings.TrimSpace(string(b)) != gatewayAllowlist {
		t.Errorf("mode file = %q", b)
	}
	// The probe ran in a container like the run's before the agent was
	// typed.
	probed := false
	for _, call := range eng.calls(t) {
		if strings.HasPrefix(call, "run ") && strings.Contains(call, "UNIX-CONNECT:/run/platform/gw.sock") &&
			strings.Contains(call, "--network none") && strings.Contains(call, "source="+gwDir) {
			probed = true
		}
	}
	if !probed {
		t.Errorf("no gateway probe on the run's network and socket: %q", eng.calls(t))
	}

	if resp := gatewayRequest(t, gwDir, "GET /api/tasks HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); !strings.HasSuffix(resp, "api for tsk_allow: /api/tasks") {
		t.Errorf("API through the gateway = %q", resp)
	}
	for i := 0; i < 2; i++ {
		resp := gatewayRequest(t, gwDir, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n")
		if !strings.HasPrefix(resp, "HTTP/1.1 403") {
			t.Fatalf("CONNECT example.com = %q, want 403", resp)
		}
	}
	events, err := st.ListEvents(context.Background(), "tsk_allow", 0)
	if err != nil {
		t.Fatal(err)
	}
	blocked, gatewayMode := 0, ""
	for _, ev := range events {
		switch ev.Type {
		case "container.egress_blocked":
			blocked++
			if ev.Payload["host"] != "example.com" || ev.RunID != runID {
				t.Errorf("egress_blocked = %+v", ev)
			}
		case "run.starting":
			gatewayMode, _ = ev.Payload["container_gateway"].(string)
		}
	}
	if blocked != 1 || gatewayMode != gatewayAllowlist {
		t.Errorf("egress_blocked events = %d (want 1), run.starting container_gateway = %q", blocked, gatewayMode)
	}
	notes := 0
	for _, m := range runStatusNotes(t, o, "tsk_allow") {
		if strings.Contains(m, "Container egress refused: example.com:443") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("refusal notes in the conversation = %d, want 1", notes)
	}
}

// A container that cannot reach its gateway (no socat in the image, a
// socket that does not cross into it) fails an allowlist start, since the
// agent could reach nothing; on the full network the agent starts without
// the API and the conversation says why.
func TestContainerGatewayProbeFailure(t *testing.T) {
	for _, network := range []string{config.ContainerNetworkAllowlist, config.ContainerNetworkFull} {
		t.Run(network, func(t *testing.T) {
			eng := newFakeEngine(t)
			stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
			if err := os.WriteFile(filepath.Join(eng.dir, "fail"), []byte("UNIX-CONNECT:/run/platform/gw.sock"), 0o644); err != nil {
				t.Fatal(err)
			}
			dataDir := t.TempDir()
			repo := newGitRepo(t)
			o, _, fake := newPhase3Test(t, allowlistConfig(t, dataDir))
			setContainerNetwork(o, network)
			fake.mu.Lock()
			fake.shell = "bash"
			fake.mu.Unlock()
			createModeTask(t, o, "tsk_probe", repo, "claude", "")
			_, err := o.StartTask(context.Background(), "tsk_probe")
			view, _ := o.GetTask(context.Background(), "tsk_probe")
			if network == config.ContainerNetworkAllowlist {
				if err == nil || view.Task.Status != model.TaskFailed || !strings.Contains(view.Task.Error, "container gateway") {
					t.Fatalf("allowlist start = %v, task %s %q; want it failed on the gateway", err, view.Task.Status, view.Task.Error)
				}
				if n := len(fake.workspaceEnvs()); n != 0 {
					t.Fatalf("workspace created %d times", n)
				}
				return
			}
			if err != nil || view.Task.Status == model.TaskFailed {
				t.Fatalf("full start = %v, task %s %q; want it started", err, view.Task.Status, view.Task.Error)
			}
			notes := runStatusNotes(t, o, "tsk_probe")
			found := false
			for _, m := range notes {
				if strings.Contains(m, "cannot reach Delta Agent's API") {
					found = true
				}
			}
			if !found {
				t.Errorf("no note that the API is out of reach: %q", notes)
			}
		})
	}
}

// A server that restarts reopens the gateway of every live run from its
// folder, in the mode the run started with, and the sweep removes the
// folder of a run that has ended.
func TestSweepContainerGatewaysReopensLiveAndRemovesEnded(t *testing.T) {
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	createSharedTask(t, st, "tsk_gw", repo)
	now := time.Now().UTC()
	for _, r := range []model.Run{
		{ID: "run_live", TaskID: "tsk_gw", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: now},
		{ID: "run_ended", TaskID: "tsk_gw", Attempt: 2, AgentKind: "claude", Status: model.RunEnded, StartedAt: now, EndedAt: &now},
	} {
		if err := st.CreateRun(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	root, err := o.containerGatewayRoot()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"run_live", "run_ended", "run_gone"} {
		if err := os.MkdirAll(filepath.Join(root, key), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The live run started on the allowlist network; the configuration now
	// says full.
	if err := os.WriteFile(filepath.Join(root, "run_live", gatewayModeFile), []byte("allowlist\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.SetContainerAPI(func(taskID string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "api "+taskID) })
	})

	for _, key := range []string{"run_ended", "run_gone"} {
		if _, err := os.Stat(filepath.Join(root, key)); !os.IsNotExist(err) {
			t.Errorf("gateway folder of %s kept: %v", key, err)
		}
	}
	live := filepath.Join(root, "run_live")
	if resp := gatewayRequest(t, live, "GET /api/x HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); !strings.HasSuffix(resp, "api tsk_gw") {
		t.Errorf("reopened gateway API = %q", resp)
	}
	if resp := gatewayRequest(t, live, "CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\n"); !strings.HasPrefix(resp, "HTTP/1.1 403") {
		t.Errorf("reopened allowlist gateway let a host through: %q", resp)
	}

	// The run ends: the next sweep closes its gateway and removes the folder.
	ended := time.Now().UTC()
	run, err := st.GetRun(context.Background(), "run_live")
	if err != nil {
		t.Fatal(err)
	}
	run.EndedAt, run.Status = &ended, model.RunEnded
	if err := st.UpdateRun(context.Background(), *run); err != nil {
		t.Fatal(err)
	}
	o.sweepContainerGateways(context.Background())
	if _, err := os.Stat(live); !os.IsNotExist(err) {
		t.Errorf("gateway folder of an ended run kept: %v", err)
	}
	o.ctr.mu.Lock()
	n := len(o.ctr.gateways)
	o.ctr.mu.Unlock()
	if n != 0 {
		t.Errorf("%d gateways still open", n)
	}
}

// Close stops the gateways but keeps their folders for the next process.
func TestCloseKeepsGatewayFolders(t *testing.T) {
	dataDir := t.TempDir()
	o, _, _ := newPhase3Test(t, containerConfig(t, dataDir))
	gw, err := o.openRunGateway("tsk_c", "run_c", "claude", gatewayFull, container.TransportSocket)
	if err != nil {
		t.Fatal(err)
	}
	o.closeContainerGateways()
	if _, err := os.Stat(filepath.Join(gw.dir, container.GatewaySocket)); err != nil {
		t.Errorf("socket after close: %v; want it kept", err)
	}
	if _, err := net.Dial("unix", filepath.Join(gw.dir, container.GatewaySocket)); err == nil {
		t.Error("gateway still answers after close")
	}
}

// One-shot containers (checks, probes, `opencode api`) on the allowlist
// network share one proxy-only gateway: no network, the proxy variables,
// the relay before their command.
func TestOneShotContainerOnAllowlist(t *testing.T) {
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, _, _ := newPhase3Test(t, allowlistConfig(t, dataDir))
	var got []string
	old := containerOutput
	t.Cleanup(func() { containerOutput = old })
	containerOutput = func(_ context.Context, bin string, args ...string) ([]byte, error) {
		got = append([]string{bin}, args...)
		return []byte(`{}`), nil
	}
	if _, err := o.runOpenCodeAPI(context.Background(), repo, "session.create"); err != nil {
		t.Fatal(err)
	}
	line := strings.Join(got, " ")
	shared := filepath.Join(dataDir, "container", "gw", sharedGatewayKey)
	for _, want := range []string{
		"--network none",
		"--env HTTPS_PROXY=" + container.GatewayURL(),
		"--mount type=bind,source=" + shared + ",target=/run/platform,readonly",
		"/bin/sh -c ",
		`exec "$0" "$@" opencode api session.create`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("one-shot argv missing %q:\n%s", want, line)
		}
	}
	if resp := gatewayRequest(t, shared, "GET /api/tasks HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"); !strings.Contains(resp, " 503 ") {
		t.Errorf("the shared gateway serves the API: %q", resp)
	}
}

// The context tells an allowlist agent what it reaches; other networks get
// no such section.
func TestContainerNetworkContext(t *testing.T) {
	dataDir := t.TempDir()
	o, _, _ := newPhase3Test(t, allowlistConfig(t, dataDir, "github.com", "*.npmjs.org"))
	section := o.containerNetworkSection("claude")
	for _, want := range []string{"## Network", "api.anthropic.com", "github.com, *.npmjs.org", "HTTP 403", "[container] allow"} {
		if !strings.Contains(section, want) {
			t.Errorf("network section lacks %q:\n%s", want, section)
		}
	}
	if strings.Contains(section, "api.openai.com") {
		t.Errorf("claude's section lists another agent's API:\n%s", section)
	}
	setContainerNetwork(o, config.ContainerNetworkHost)
	if o.containerNetworkSection("claude") != "" {
		t.Error("the host network has a network section")
	}
	setContainerNetwork(o, config.ContainerNetworkFull)
	if o.containerNetworkSection("claude") != "" {
		t.Error("the full network has a network section")
	}
	if o.containerGatewayMode() != gatewayFull {
		t.Errorf("full network gateway mode = %q, want %q on every system", o.containerGatewayMode(), gatewayFull)
	}
}

// A run's gateway notes at most maxEgressBlockNotes distinct refusals.
func TestEgressBlockNotesAreCapped(t *testing.T) {
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	createSharedTask(t, st, "tsk_cap", repo)
	gw := &runGateway{taskID: "tsk_cap", runID: "run_cap"}
	for i := 0; i < maxEgressBlockNotes+5; i++ {
		o.noteEgressBlocked(gw, fmt.Sprintf("h%d.test", i), 443, "not on the list")
		o.noteEgressBlocked(gw, fmt.Sprintf("h%d.test", i), 443, "not on the list")
	}
	events, err := st.ListEvents(context.Background(), "tsk_cap", 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ev := range events {
		if ev.Type == "container.egress_blocked" {
			n++
		}
	}
	if n != maxEgressBlockNotes {
		t.Errorf("egress_blocked events = %d, want %d", n, maxEgressBlockNotes)
	}
}

// A gateway opened before serve connects the API (the queue can start a
// task first) serves it from the first request after SetContainerAPI.
func TestGatewayServesAPIConnectedLater(t *testing.T) {
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	createSharedTask(t, st, "tsk_late", newGitRepo(t))
	run := model.Run{ID: "run_late", TaskID: "tsk_late", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: time.Now().UTC()}
	if err := st.CreateRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	gw, err := o.openRunGateway("tsk_late", "run_late", "claude", gatewayFull, container.TransportSocket)
	if err != nil {
		t.Fatal(err)
	}
	req := "GET /api/health HTTP/1.1\r\nHost: 127.0.0.1:28789\r\nConnection: close\r\n\r\n"
	if got := gatewayRequest(t, gw.dir, req); !strings.HasPrefix(got, "HTTP/1.1 503") {
		t.Fatalf("before SetContainerAPI = %q, want 503", got)
	}
	o.SetContainerAPI(func(taskID string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "api for "+taskID)
		})
	})
	got := gatewayRequest(t, gw.dir, req)
	if !strings.HasPrefix(got, "HTTP/1.1 200") || !strings.Contains(got, "api for tsk_late") {
		t.Errorf("after SetContainerAPI = %q", got)
	}
}
