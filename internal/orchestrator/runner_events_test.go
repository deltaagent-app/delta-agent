//go:build unix

package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// egressEvents are a task's container.egress_blocked timeline events.
func egressEvents(t *testing.T, o *Orchestrator, taskID string) []model.TimelineEvent {
	t.Helper()
	events, err := o.st.ListEvents(context.Background(), taskID, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.TimelineEvent
	for _, ev := range events {
		if ev.Type == "container.egress_blocked" {
			out = append(out, ev)
		}
	}
	return out
}

// A destination a runner's gateway refused reaches its run's timeline from
// the runner's event stream; one the runner names for a run of another
// machine, the shared gateway's, a line that is no event and an event of
// an unknown type change nothing.
func TestRunnerEgressEvents(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_ev", nil, runnerapi.FeatureContainer, runnerapi.FeatureEvents)
	now := time.Now()
	createRunnerTask(t, st, "tsk_ev", fm.id, "/srv/repo", model.TaskRunning, now)
	mustCreateRunRow(t, st, "run_ev", "tsk_ev", fm.id)
	createRunnerTask(t, st, "tsk_other", "rnr_other", "/srv/repo", model.TaskRunning, now)
	mustCreateRunRow(t, st, "run_other", "tsk_other", "rnr_other")

	fm.mux.HandleFunc("GET "+runnerapi.PathEvents, func(w http.ResponseWriter, _ *http.Request) {
		enc := json.NewEncoder(w)
		block := func(host string, port int) *runnerapi.EgressBlock {
			return &runnerapi.EgressBlock{Host: host, Port: port, Reason: "not on the container allowlist ([container] allow)"}
		}
		_ = enc.Encode(runnerapi.Event{Type: runnerapi.EventEgressBlocked, RunID: "run_ev", Egress: block("blocked.example", 443)})
		_ = enc.Encode(runnerapi.Event{Type: runnerapi.EventEgressBlocked, RunID: "run_other", Egress: block("other.example", 443)})
		_ = enc.Encode(runnerapi.Event{Type: runnerapi.EventEgressBlocked, RunID: sharedGatewayKey, Egress: block("shared.example", 80)})
		_, _ = io.WriteString(w, "not json\n")
		_ = enc.Encode(runnerapi.Event{Type: "something.new", RunID: "run_ev"})
	})
	if err := o.readRunnerEvents(fm.rc); err != nil {
		t.Fatalf("readRunnerEvents: %v", err)
	}
	got := egressEvents(t, o, "tsk_ev")
	if len(got) != 1 {
		t.Fatalf("egress events of the runner's run = %+v, want one", got)
	}
	p := got[0].Payload
	if p["host"] != "blocked.example" || p["port"] != float64(443) || p["runner"] != fm.id || got[0].RunID != "run_ev" {
		t.Fatalf("egress event = %+v", got[0])
	}
	if other := egressEvents(t, o, "tsk_other"); len(other) != 0 {
		t.Fatalf("a run of another machine got %+v", other)
	}
}

// The sweep reopens the gateway of a run still live on the runner with the
// token it admits, and notes what it refused; an ended run's gateway is
// removed and one of another machine's run is left alone.
func TestSweepRunnerContainersReopensLiveGateway(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	fm := connectMachineRunner(t, o, "rnr_gw", nil, runnerapi.FeatureContainer)
	now := time.Now()
	for _, r := range []struct{ task, run, runner string }{
		{"tsk_live", "run_live", fm.id},
		{"tsk_ended", "run_ended", fm.id},
		{"tsk_other", "run_other", "rnr_other"},
	} {
		createRunnerTask(t, st, r.task, r.runner, "/srv/repo", model.TaskRunning, now)
		mustCreateRunRow(t, st, r.run, r.task, r.runner)
	}
	hash := hashRunToken("plt_run_live")
	if err := st.SetRunAPITokenHash(ctx, "run_live", hash); err != nil {
		t.Fatal(err)
	}
	run, err := st.GetRun(ctx, "run_ended")
	if err != nil {
		t.Fatal(err)
	}
	ended := now.UTC()
	run.EndedAt, run.Status = &ended, model.RunEnded
	if err := st.UpdateRun(ctx, *run); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		reopened []runnerapi.ContainerGatewayRequest
		removed  []runnerapi.ContainerRemoveRequest
	)
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerList, func(w http.ResponseWriter, _ *http.Request) {
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerListResponse{
			Gateways: []string{"run_live", "run_ended", "run_other"},
		})
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerGateway, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerGatewayRequest
		if runnerapi.Decode(w, r, &in) {
			mu.Lock()
			reopened = append(reopened, in)
			mu.Unlock()
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerGatewayResponse{
				Blocked: []runnerapi.EgressBlock{{Host: "blocked.example", Port: 443, Reason: "not allowed"}},
			})
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerRemove, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerRemoveRequest
		if runnerapi.Decode(w, r, &in) {
			mu.Lock()
			removed = append(removed, in)
			mu.Unlock()
			runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
		}
	})
	o.sweepRunnerContainers(ctx)

	mu.Lock()
	defer mu.Unlock()
	if len(reopened) != 1 {
		t.Fatalf("reopened gateways = %+v, want the live run's", reopened)
	}
	if got := reopened[0]; got.RunID != "run_live" || got.TaskID != "tsk_live" || got.AgentKind != "claude" || got.TokenSHA256 != hash {
		t.Fatalf("gateway request = %+v, want run_live with its token hash", got)
	}
	if len(removed) != 1 || strings.Join(removed[0].Gateways, ",") != "run_ended" {
		t.Fatalf("removed = %+v, want the ended run's gateway", removed)
	}
	if got := egressEvents(t, o, "tsk_live"); len(got) != 1 || got[0].Payload["host"] != "blocked.example" {
		t.Fatalf("egress events = %+v, want the refused destination", got)
	}
}

// A runner without the event stream is never asked for it.
func TestRunnerEventStreamNeedsTheFeature(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_old", nil, runnerapi.FeatureContainer)
	asked := make(chan struct{}, 1)
	fm.mux.HandleFunc("GET "+runnerapi.PathEvents, func(http.ResponseWriter, *http.Request) { asked <- struct{}{} })
	done := make(chan struct{})
	go func() {
		o.runnerEventStream(fm.rc)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("runnerEventStream did not return for a runner without the feature")
	}
	select {
	case <-asked:
		t.Fatal("the stream was opened on a runner without the feature")
	default:
	}
}

// On the relay transport each run has a relay container of its own, which
// the gateway probe starts: every run is probed, where a socket gateway's
// pass is trusted for a while. The sweep leaves the runner's relays to it,
// and the policy tells the runner when the server takes no token.
func TestRunnerRelayLaunch(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Container.Enabled = true
		c.Container.Network = config.ContainerNetworkFull
	})
	fm := connectMachineRunner(t, o, "rnr_relay", nil, runnerapi.FeatureContainer)
	var (
		transport = container.TransportRelay
		policies  []runnerapi.ContainerPolicy
		probes    int
		removed   []runnerapi.ContainerRemoveRequest
	)
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerPrepare, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerPrepareRequest
		if runnerapi.Decode(w, r, &in) {
			policies = append(policies, in.Policy)
			out := runnerapi.ContainerPrepareResponse{
				Engine:  runnerapi.ContainerEngine{Name: "docker", Binary: "/usr/bin/docker"},
				Plan:    runnerapi.ContainerPlan{Image: "platform-agent:1", Kind: "builtin"},
				Opts:    []string{"run", "--rm", "-it"},
				Gateway: true, Transport: transport,
			}
			if transport == container.TransportRelay {
				out.Relay = "platform-gw-" + in.RunID
			}
			runnerapi.WriteJSON(w, http.StatusOK, out)
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerRun, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerRunRequest
		if runnerapi.Decode(w, r, &in) {
			if in.GatewayRun != "" {
				probes++
			}
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerRunResponse{})
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerList, func(w http.ResponseWriter, r *http.Request) {
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerListResponse{
			Names: []string{"platform-gw-run_gone", "platform-run_gone"}, Gateways: []string{},
		})
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerRemove, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerRemoveRequest
		if runnerapi.Decode(w, r, &in) {
			removed = append(removed, in)
			runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
		}
	})
	ctx := context.Background()
	launch := func(runID string) *containerLaunch {
		t.Helper()
		task := model.Task{ID: "tsk_" + runID, RunnerID: fm.id, RepoPath: "/runner/repo", AgentKind: transcript.AgentClaude}
		run := model.Run{ID: runID, TaskID: task.ID, RunnerID: fm.id, AgentKind: transcript.AgentClaude}
		scope, err := o.prepareRunScope(ctx, fm.host, task, run)
		if err != nil || scope == nil || scope.Container == nil {
			t.Fatalf("prepareRunScope = %+v, %v", scope, err)
		}
		if err := o.ensureContainerGateway(ctx, task.ID, run.ID, scope.Container); err != nil {
			t.Fatal(err)
		}
		return scope.Container
	}
	if l := launch("run_r1"); l.RunnerRelay != "platform-gw-run_r1" {
		t.Fatalf("launch = %+v; want its relay", l)
	}
	launch("run_r2")
	if probes != 2 {
		t.Fatalf("relay probes = %d, want one per run", probes)
	}
	transport = container.TransportSocket
	launch("run_s1")
	launch("run_s2")
	if probes != 3 {
		t.Fatalf("probes = %d; a socket gateway's pass is trusted for the next run", probes)
	}
	if !policies[0].OpenListener {
		t.Fatal("the policy does not say the server takes no token")
	}

	o.sweepRunnerContainersOn(ctx, fm.host)
	if len(removed) != 1 || len(removed[0].Names) != 1 || removed[0].Names[0] != "platform-run_gone" {
		t.Fatalf("sweep removed %+v; want the ended run's container and never a relay", removed)
	}
}

// End to end: a real runner on a real tunnel. A destination its gateway
// refuses is on the run's timeline within two seconds, without a container
// sweep, and the sweep's gateway call does not report it again.
func TestRunnerEgressReachesTimelineAtOnce(t *testing.T) {
	// The runner looks for an engine on PATH: one that only answers, so the
	// test needs none installed, with the gateway's socket mounted.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte("#!/bin/sh\necho 'podman version 5.0.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(container.TransportEnv, container.TransportSocket)
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Container.Enabled = true
		c.Container.Network = config.ContainerNetworkAllowlist
	})
	// The gateway's socket path must fit a Unix address, which the test's own
	// folder can be too long for.
	short, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	id, _ := connectTestRunnerWith(t, o, "box", testRunnerOptions{dataDir: short})
	rc := o.runnerConn(id)
	if !rc.hello.Has(runnerapi.FeatureEvents) {
		t.Fatalf("the runner does not announce %s: %v", runnerapi.FeatureEvents, rc.hello.Features)
	}
	// The machine's facts, as ConnectRunner reads them.
	var facts runnerapi.Facts
	if err := rc.api.Call(context.Background(), runnerapi.PathSysFacts, nil, &facts); err != nil {
		t.Fatal(err)
	}
	rc.facts = &facts
	go o.runnerEventStream(rc)
	createRunnerTask(t, st, "tsk_e2e", id, "/srv/repo", model.TaskRunning, time.Now())
	mustCreateRunRow(t, st, "run_e2e", "tsk_e2e", id)

	// The gateway as the run's start left it: its folder, on the socket
	// transport, opened by the call that admits the run's token.
	dir := filepath.Join(rc.hello.DataDir, "container", "gw", "run_e2e")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mode"), []byte("allowlist\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &host{o: o, rc: rc}
	if err := h.call(context.Background(), runnerCallTimeout, runnerapi.PathContainerGateway, runnerapi.ContainerGatewayRequest{
		Policy: o.runnerContainerPolicy(h), TaskID: "tsk_e2e", RunID: "run_e2e", AgentKind: "claude", TokenSHA256: hashRunToken("plt_run_x"),
	}, nil); err != nil {
		t.Fatal(err)
	}

	c, err := net.Dial("unix", filepath.Join(dir, container.GatewaySocket))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	refused := time.Now()
	if _, err := io.WriteString(c, "GET http://blocked.example/ HTTP/1.1\r\nHost: blocked.example\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(c).ReadString('\n')
	if !strings.Contains(line, " 403 ") {
		t.Fatalf("proxy answer = %q, want 403", line)
	}
	var got []model.TimelineEvent
	for time.Since(refused) < 2*time.Second {
		if got = egressEvents(t, o, "tsk_e2e"); len(got) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(got) != 1 || got[0].Payload["host"] != "blocked.example" || got[0].Payload["runner"] != id {
		t.Fatalf("egress events within 2 s = %+v", got)
	}
	t.Logf("on the timeline %v after the refusal", time.Since(refused).Round(time.Millisecond))

	var gw runnerapi.ContainerGatewayResponse
	if err := h.call(context.Background(), runnerCallTimeout, runnerapi.PathContainerGateway, runnerapi.ContainerGatewayRequest{
		Policy: o.runnerContainerPolicy(h), RunID: "run_e2e",
	}, &gw); err != nil {
		t.Fatal(err)
	}
	if len(gw.Blocked) != 0 {
		t.Fatalf("the gateway call reports it again: %+v", gw.Blocked)
	}
}
