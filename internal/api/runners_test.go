package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// Runners are the operator's to add and change, and a runner token opens
// only the runner's own connect endpoint.
func TestRunnerEndpointsAndConnect(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)

	// An agent's token adds, changes and removes no runner.
	for _, w := range []struct{ method, path string }{
		{http.MethodPost, "/api/runners"},
		{http.MethodPatch, "/api/runners/rnr_x"},
		{http.MethodDelete, "/api/runners/rnr_x"},
		{http.MethodPost, "/api/runners/rnr_x/token"},
	} {
		code, _, raw := doRequest(t, c, w.method, srv.URL+w.path, map[string]any{"name": "box"}, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Fatalf("%s %s as an agent = %d %s", w.method, w.path, code, raw)
		}
	}

	code, headers, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/runners",
		map[string]any{"name": "box", "max_concurrent": 2}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create runner = %d %s", code, raw)
	}
	if headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("the token answer may be cached: Cache-Control %q", headers.Get("Cache-Control"))
	}
	var created model.RunnerToken
	_ = json.Unmarshal(raw, &created)
	if created.Runner.ID == "" || !strings.HasPrefix(created.Token, "plr_") {
		t.Fatalf("created = %+v", created)
	}
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/runners", nil, bearer(agent))
	if code != http.StatusOK || strings.Contains(string(raw), created.Token) || strings.Contains(string(raw), "token_sha256") {
		t.Fatalf("list = %d %s: it must carry no token", code, raw)
	}

	// The runner token opens nothing but the connect endpoint.
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/tasks", nil, bearer(created.Token)); code != http.StatusUnauthorized {
		t.Fatalf("GET /api/tasks with a runner token = %d %s", code, raw)
	}
	// The connect endpoint wants the upgrade, and a runner token.
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/runner/connect", nil, bearer(created.Token)); code != http.StatusUpgradeRequired {
		t.Fatalf("connect without an upgrade = %d %s", code, raw)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, token := range []string{human, agent, "plr_unknown", ""} {
		_, err := tunnel.Dial(ctx, srv.URL, token, tunnel.Hello{Name: "box"})
		var refused *tunnel.RefusedError
		if !errors.As(err, &refused) || refused.Status != http.StatusUnauthorized {
			t.Fatalf("connect with %q: err = %v, want 401", token, err)
		}
	}

	// With its token the runner connects and the server asks who it is.
	conn, err := tunnel.Dial(ctx, srv.URL, created.Token, tunnel.Hello{Name: "box"})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	info := http.NewServeMux()
	info.HandleFunc("GET "+runnerapi.PathInfo, func(w http.ResponseWriter, _ *http.Request) {
		runnerapi.WriteJSON(w, http.StatusOK, tunnel.Hello{
			Name: "box", Version: "test", Hostname: "box-01", OS: "linux/amd64",
			Backend: "direct", Agents: []string{"claude"}, Home: "/home/dev",
			Features: []string{runnerapi.FeatureAgentVersions}, AgentVersions: map[string]string{"claude": "2.1.1"},
		})
	})
	var probeFails atomic.Bool
	info.HandleFunc("POST "+runnerapi.PathAgentVersions, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.AgentVersionsRequest
		if !runnerapi.Decode(w, r, &in) || in.Kind != "" {
			t.Error("Settings should ask for every CLI")
		}
		if probeFails.Load() {
			runnerapi.WriteError(w, http.StatusServiceUnavailable, "", "probe failed")
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.AgentVersionsResponse{Versions: map[string]string{"claude": "2.1.2", "codex": "unreadable", "custom": "1.0"}})
	})
	serveCtx, stop := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- tunnel.Serve(serveCtx, conn, info) }()

	runner := waitRunner(t, srv.URL, created.Runner.ID, human, func(r model.Runner) bool { return r.Connected })
	if runner.Hostname != "box-01" || runner.Home != "/home/dev" || len(runner.Agents) != 1 {
		t.Fatalf("connected runner = %+v", runner)
	}

	// Settings reads the live version through the tunnel, excluding invalid answers.
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/runners/"+created.Runner.ID+"/agent-versions", nil, bearer(human))
	var result struct {
		Versions map[string]string `json:"versions"`
	}
	if code != http.StatusOK || json.Unmarshal(raw, &result) != nil || len(result.Versions) != 1 || result.Versions["claude"] != "2.1.2" {
		t.Fatalf("runner agent versions = %d %s", code, raw)
	}

	probeFails.Store(true)
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/runners/"+created.Runner.ID+"/agent-versions", nil, bearer(human))
	if e := decodeErr(t, raw).Error; code != http.StatusServiceUnavailable || e.Code != "unavailable" || e.Hint != "" || e.HintMsg != nil {
		t.Fatalf("failed runner probe = %d %s", code, raw)
	}

	// Replacing the token ends the connection at once.
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/runners/"+created.Runner.ID+"/token", nil, bearer(human))
	if code != http.StatusOK {
		t.Fatalf("rotate = %d %s", code, raw)
	}
	waitRunner(t, srv.URL, created.Runner.ID, human, func(r model.Runner) bool { return !r.Connected })
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("the runner's side of the connection did not end after the token was replaced")
	}
	stop()
}

func waitRunner(t *testing.T, base, id, token string, ok func(model.Runner) bool) model.Runner {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last model.Runner
	for time.Now().Before(deadline) {
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, base+"/api/runners/"+id, nil, bearer(token))
		if code == http.StatusOK {
			_ = json.Unmarshal(raw, &last)
			if ok(last) {
				return last
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("runner never reached the state; last %+v", last)
	return last
}

// Labels travel with a runner; its plan usage and folders are read through
// it, so a runner that is away answers runner_offline and an unknown one
// not_found.
func TestRunnerLabelsUsageAndFolders(t *testing.T) {
	const human = "operator-token"
	srv, _, _ := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/runners",
		map[string]any{"name": "gpu-box", "labels": []string{"GPU", "linux", "gpu"}}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create runner = %d %s", code, raw)
	}
	var created model.RunnerToken
	_ = json.Unmarshal(raw, &created)
	if got := strings.Join(created.Runner.Labels, ","); got != "gpu,linux" {
		t.Fatalf("labels = %q, want gpu,linux", got)
	}
	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/runners/"+created.Runner.ID,
		map[string]any{"labels": []string{"has space"}}, bearer(human))
	if code != http.StatusBadRequest {
		t.Fatalf("bad label = %d %s", code, raw)
	}
	for _, path := range []string{
		"/api/runners/" + created.Runner.ID + "/limits",
		"/api/runners/" + created.Runner.ID + "/agent-versions",
		"/api/fs?runner_id=" + created.Runner.ID,
	} {
		code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+path, nil, bearer(human))
		if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "runner_offline" {
			t.Fatalf("GET %s while away = %d %s", path, code, raw)
		}
	}
	for _, path := range []string{"/api/runners/rnr_missing/limits", "/api/runners/rnr_missing/agent-versions", "/api/fs?runner_id=rnr_missing"} {
		code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+path, nil, bearer(human))
		if code != http.StatusNotFound {
			t.Fatalf("GET %s = %d %s", path, code, raw)
		}
	}
	// A project may ask for the pool; one asking for labels no runner has is refused.
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Pooled", "path": "/srv/only-on-runners", "runner_pool": true, "runner_labels": []string{"gpu"}}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("pooled project = %d %s", code, raw)
	}
	var project model.Project
	_ = json.Unmarshal(raw, &project)
	if !project.RunnerPool || !project.RunnerOnly || strings.Join(project.RunnerLabels, ",") != "gpu" {
		t.Fatalf("project = %+v", project)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Macs", "path": "/srv/macs", "runner_pool": true, "runner_labels": []string{"macos"}}, bearer(human))
	if code != http.StatusBadRequest {
		t.Fatalf("pool nobody is in = %d %s", code, raw)
	}
}
