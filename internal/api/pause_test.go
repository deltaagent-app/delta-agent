package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The pause routes: state, scope from the body only, the human gate, and the
// refusals a pause causes elsewhere in the API.
func TestPauseRoutes(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_pause-agent"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	env := &triggerEnv{t: t, srv: srv, token: human}
	var project model.Project
	if code := env.callInto(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "P", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	env.project = project.ID
	c := http.DefaultClient
	auth := map[string]string{"X-Platform-Token": human, projectHeader: env.project}

	var state model.PauseState
	code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/pause", nil, auth)
	if code != http.StatusOK {
		t.Fatalf("GET /api/pause = %d %s", code, raw)
	}
	if string(raw) != "{\"global\":null,\"projects\":[]}\n" {
		t.Fatalf("initial state = %s", raw)
	}

	// The SPA's project header does not scope a pause: no project_id in the
	// body pauses everything.
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/pause",
		map[string]any{"reason": "cost spike", "source": "ui"}, auth)
	if code != http.StatusOK {
		t.Fatalf("POST /api/pause = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &state)
	if state.Global == nil || state.Global.Reason != "cost spike" || len(state.Projects) != 0 {
		t.Fatalf("state = %s", raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/pause",
		map[string]any{"project_id": env.project}, auth)
	if code != http.StatusOK {
		t.Fatalf("project pause = %d %s", code, raw)
	}
	state = model.PauseState{}
	_ = json.Unmarshal(raw, &state)
	if len(state.Projects) != 1 || state.Projects[0].ProjectName != "P" || state.Projects[0].Source != "api" {
		t.Fatalf("project state = %s", raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/pause",
		map[string]any{"project_id": "prj_missing"}, auth); code != http.StatusNotFound {
		t.Fatalf("unknown project = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/pause",
		map[string]any{"source": "robot"}, auth); code != http.StatusBadRequest {
		t.Fatalf("unknown source = %d %s", code, raw)
	}

	// An agent's run token reads the state but cannot change it.
	liveRunWithToken(t, st, env.project, t.TempDir(), "tsk_pause_agent", agent)
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/pause", nil, bearer(agent)); code != http.StatusOK {
		t.Fatalf("agent GET /api/pause = %d %s", code, raw)
	}
	for _, path := range []string{"/api/pause", "/api/resume", "/api/stop-all"} {
		code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+path, map[string]any{}, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Fatalf("agent POST %s = %d %s", path, code, raw)
		}
	}

	// While paused: a start answers 409 paused, Run now likewise, and a
	// trigger fire is skipped.
	var task model.TaskView
	if code := env.callInto(http.MethodPost, "/api/tasks", map[string]any{
		"prompt": "held", "autostart": false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task = %d", code)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks/"+task.ID+"/start", map[string]any{}, auth)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "paused" {
		t.Fatalf("start while paused = %d %s", code, raw)
	}
	var sched model.Schedule
	if code := env.callInto(http.MethodPost, "/api/schedules", map[string]any{
		"name": "Nightly", "prompt": "check", "interval_minutes": 60,
	}, &sched); code != http.StatusCreated {
		t.Fatalf("create schedule = %d", code)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/schedules/"+sched.ID+"/run", map[string]any{}, auth)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "paused" {
		t.Fatalf("run schedule while paused = %d %s", code, raw)
	}
	trg := env.create(map[string]any{"name": "CI", "prompt": "fix"})
	code, result, raw := env.fireJSON(trg.ID, trg.Secret, nil, nil)
	if code != http.StatusOK || result.Status != orchestrator.TriggerFireSkipped || result.Reason != "paused" || result.TaskID != "" {
		t.Fatalf("fire while paused = %d %s", code, raw)
	}

	// The preview lists nothing active and the queued task the pause holds
	// is not counted (it was created without autostart but is queued).
	var preview orchestrator.StopAllPreview
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/stop-all?project_id="+env.project, nil, auth)
	if code != http.StatusOK {
		t.Fatalf("GET /api/stop-all = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &preview)
	if len(preview.Tasks) != 1 || preview.Tasks[0].ID != "tsk_pause_agent" || preview.Queued != 1 {
		t.Fatalf("preview = %s", raw)
	}
	var stopped orchestrator.StopAllResult
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/stop-all",
		map[string]any{"project_id": env.project, "source": "ui"}, auth)
	if code != http.StatusOK {
		t.Fatalf("POST /api/stop-all = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &stopped)
	if len(stopped.Stopped) != 1 || stopped.Stopped[0].Status != model.TaskStopped || len(stopped.Failed) != 0 {
		t.Fatalf("stop-all = %s", raw)
	}

	// Resume both scopes; the start then gets past the pause (and fails only
	// because this server has no herdr).
	for _, body := range []map[string]any{{"project_id": env.project}, {}} {
		if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/resume", body, auth); code != http.StatusOK {
			t.Fatalf("resume %v = %d %s", body, code, raw)
		}
	}
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/pause", nil, auth)
	if code != http.StatusOK || string(raw) != "{\"global\":null,\"projects\":[]}\n" {
		t.Fatalf("state after resume = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks/"+task.ID+"/start", map[string]any{}, auth)
	if code == http.StatusConflict && decodeErr(t, raw).Error.Code == "paused" {
		t.Fatalf("start after resume still paused: %s", raw)
	}
}
