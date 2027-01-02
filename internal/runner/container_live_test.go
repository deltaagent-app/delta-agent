//go:build unix

package runner

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// TestLiveRunnerContainer prepares a run's container on this machine as a
// runner does, then runs, in Delta Agent's built-in image, an API call
// through the run's gateway to a fake server: on the full network, and on
// the allowlist network, whose proxy refuses a host it does not allow and
// pushes that on the event stream at once. Each network runs on the
// engine's own transport and, on an engine on this machine's kernel, also
// on the relay transport of an engine in a VM (Docker Desktop, a Podman
// machine), forced as DELTA_AGENT_CONTAINER_GATEWAY=relay does: the relay
// container then shares this machine's network. It runs only when
// CONTAINER_LIVE names the engine and the built-in image is already built
// (`delta-agent container build`):
//
//	CONTAINER_LIVE=docker go test -run TestLiveRunnerContainer ./internal/runner
func TestLiveRunnerContainer(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to run real containers")
	}
	token := "plt_run_live"
	seen := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// The gateway probe may hang up before its request gets here, or not.
		if req.URL.Path != "/api/health" {
			seen <- req.URL.Path + " " + req.Header.Get("Authorization")
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(server.Close)
	// The container reaches the gateway's socket, and the gateway the
	// server on this machine's loopback.
	data, err := os.MkdirTemp("", "rnr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	r := &Runner{
		opts:  Options{ServerURL: server.URL, DataDir: data},
		log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		guard: testGuard(t),
	}
	t.Cleanup(r.closeGateways)
	// The event stream needs a real HTTP answer, which streams.
	events := httptest.NewServer(r.Handler())
	t.Cleanup(events.Close)
	repo := filepath.Join(data, "..", filepath.Base(data)+"-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(repo) })
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}

	rt, err := findEngine(context.Background(), engine)
	if err != nil {
		t.Fatalf("find %s: %v", engine, err)
	}
	transports := []string{""}
	if !rt.InVM() {
		transports = append(transports, container.TransportRelay)
	}
	for _, network := range []string{"full", "allowlist"} {
		for _, transport := range transports {
			name := network
			if transport != "" {
				name += "/" + transport
			}
			t.Run(name, func(t *testing.T) {
				t.Setenv(container.TransportEnv, transport)
				liveRunnerContainer(t, r, events.URL, repo, engine, network, transport, token, seen)
			})
		}
	}
}

// liveRunnerContainer is one case of TestLiveRunnerContainer.
func liveRunnerContainer(t *testing.T, r *Runner, eventsURL, repo, engine, network, transport, token string, seen chan string) {
	data := r.opts.DataDir
	policy := runnerapi.ContainerPolicy{
		Runtime: engine, Home: filepath.Join(data, "container-home"), Network: network,
		Instance: "live-test", AgentKinds: []string{"claude"},
	}
	runID := "run_live" + network + transport
	var check runnerapi.ContainerImageResponse
	if status := post(t, r, runnerapi.PathContainerImage, runnerapi.ContainerImageRequest{Policy: policy, Check: true}, &check); status != http.StatusOK {
		t.Fatalf("image check: %d", status)
	}
	if check.Status != container.StatusReady {
		t.Skipf("the built-in image %s is %s; build it first (delta-agent container build)", check.Plan.Image, check.Status)
	}
	var prep runnerapi.ContainerPrepareResponse
	if status := post(t, r, runnerapi.PathContainerPrepare, runnerapi.ContainerPrepareRequest{
		Policy: policy, TaskID: "tsk_live", RunID: runID, AgentKind: "claude", Cwd: repo,
		Name: "platform-" + runID, Labels: map[string]string{containerLabelInstance: "live-test"},
	}, &prep); status != http.StatusOK {
		t.Fatalf("prepare: %d", status)
	}
	if !prep.Gateway || len(prep.Opts) == 0 || prep.Engine.Binary == "" {
		t.Fatalf("prepare = %+v", prep)
	}
	relay := prep.Transport == container.TransportRelay
	if want := transport == container.TransportRelay || r.ctr.rt.InVM(); relay != want || relay != (prep.Relay != "") {
		t.Fatalf("prepare = %+v; want the relay transport: %v", prep, want)
	}
	sum := sha256.Sum256([]byte(token))
	if status := post(t, r, runnerapi.PathContainerGateway, runnerapi.ContainerGatewayRequest{
		Policy: policy, TaskID: "tsk_live", RunID: runID, AgentKind: "claude", TokenSHA256: hex.EncodeToString(sum[:]),
	}, nil); status != http.StatusOK {
		t.Fatalf("gateway: %d", status)
	}
	// The probe the server runs before the agent is typed.
	if status := post(t, r, runnerapi.PathContainerRun, runnerapi.ContainerRunRequest{
		Policy: policy, Argv: container.GatewayProbe(), GatewayRun: runID,
	}, nil); status != http.StatusOK {
		t.Fatalf("gateway probe: %d", status)
	}
	// The agent's API call, through the relay, as the wrapper runs it.
	args := append(append([]string{}, prep.Opts...), "--env", "DELTA_AGENT_TOKEN="+token, prep.Plan.Image)
	args = append(args, container.RelayArgv("/bin/sh", "-c",
		`curl -fsS -H "Authorization: Bearer $DELTA_AGENT_TOKEN" `+container.GatewayURL()+`/api/tasks/tsk_live`)...)
	args = dropTTY(args)
	out, err := exec.Command(prep.Engine.Binary, args...).CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"ok":true`) {
		t.Fatalf("API call through the gateway: %v\n%s", err, out)
	}
	if got := <-seen; got != "/api/tasks/tsk_live Bearer "+token {
		t.Fatalf("the server saw %q", got)
	}
	if network == "allowlist" {
		stream := openEvents(t, eventsURL)
		args := append(append([]string{}, prep.Opts...), prep.Plan.Image)
		args = append(args, container.RelayArgv("/bin/sh", "-c", "curl -fsS -m 10 https://example.com/ >/dev/null")...)
		if out, err := exec.Command(prep.Engine.Binary, dropTTY(args)...).CombinedOutput(); err == nil {
			t.Fatalf("the allowlist let example.com through:\n%s", out)
		}
		// The refusal is pushed while the container still runs;
		// two seconds after it has exited is the bound.
		select {
		case ev := <-stream:
			if ev.Type != runnerapi.EventEgressBlocked || ev.RunID != runID || ev.Egress == nil || ev.Egress.Host != "example.com" {
				t.Fatalf("event = %+v", ev)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("the refused destination was not pushed on the event stream")
		}
		var gw runnerapi.ContainerGatewayResponse
		post(t, r, runnerapi.PathContainerGateway, runnerapi.ContainerGatewayRequest{Policy: policy, RunID: runID}, &gw)
		if len(gw.Blocked) != 0 {
			t.Fatalf("refused destinations reported again by the gateway call: %+v", gw.Blocked)
		}
	}
	var list runnerapi.ContainerListResponse
	post(t, r, runnerapi.PathContainerList, runnerapi.ContainerListRequest{Policy: policy}, &list)
	found := false
	for _, g := range list.Gateways {
		found = found || g == runID
	}
	if !found {
		t.Fatalf("list = %+v; want the run's gateway", list)
	}
	if status := post(t, r, runnerapi.PathContainerRemove, runnerapi.ContainerRemoveRequest{
		Policy: policy, Gateways: []string{runID},
	}, nil); status != http.StatusOK {
		t.Fatalf("remove: %d", status)
	}
	if r.gateway(runID) != nil {
		t.Fatal("the gateway is still open")
	}
	if relay {
		out, _ := exec.Command(prep.Engine.Binary, "ps", "-a", "--filter", "name="+prep.Relay, "--format", "{{.Names}}").Output()
		if strings.TrimSpace(string(out)) != "" {
			t.Fatalf("relay container %s is still there", prep.Relay)
		}
		if err := exec.Command(prep.Engine.Binary, "volume", "inspect", prep.Relay).Run(); err == nil {
			t.Fatalf("relay volume %s is still there", prep.Relay)
		}
	}
}

// openEvents opens the runner's event stream at url and returns its events.
func openEvents(t *testing.T, url string) <-chan runnerapi.Event {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+runnerapi.PathEvents, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
	})
	out := make(chan runnerapi.Event, 8)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			var ev runnerapi.Event
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				out <- ev
			}
		}
	}()
	return out
}

// dropTTY removes the terminal options of a run's container, which a test
// without a terminal cannot give.
func dropTTY(args []string) []string {
	out := args[:0:0]
	for _, a := range args {
		switch a {
		case "-it", "-t", "--tty", "-i", "--interactive":
			continue
		}
		out = append(out, a)
	}
	return out
}
