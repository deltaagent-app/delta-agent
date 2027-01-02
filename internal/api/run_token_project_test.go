package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// agentClient sends requests with one run token.
type agentClient struct {
	t     *testing.T
	base  string
	token string
}

func (a agentClient) do(method, path string, body, out any) (int, []byte) {
	a.t.Helper()
	code, _, raw := doRequest(a.t, http.DefaultClient, method, a.base+path, body, bearer(a.token))
	if out != nil && code < 300 {
		if err := json.Unmarshal(raw, out); err != nil {
			a.t.Fatalf("%s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return code, raw
}

func (a agentClient) want(status int, method, path string, body, out any) {
	a.t.Helper()
	if code, raw := a.do(method, path, body, out); code != status {
		a.t.Fatalf("%s %s = %d %s, want %d", method, path, code, raw, status)
	}
}

func (a agentClient) wantRefused(method, path string, body any, status int, code string) {
	a.t.Helper()
	got, raw := a.do(method, path, body, nil)
	if got != status || decodeErr(a.t, raw).Error.Code != code {
		a.t.Errorf("%s %s = %d %s, want %d %s", method, path, got, raw, status, code)
	}
}

// atlasAgent is the agent of a running task Bob, who is limited to Atlas,
// started there.
func (w *membershipWorld) atlasAgent(t *testing.T) agentClient {
	t.Helper()
	const token = "plt_run_atlas-agent"
	ownedRunWithToken(t, w.st, w.atlas.ID, w.atlas.Path, "tsk_atlas_agent", token, w.bob.status().User.ID)
	return agentClient{t: t, base: w.bob.base, token: token}
}

// A run token reaches the project of its own task and no other: another
// project's rows are missing to it, its lists refused.
func TestRunTokenReachesItsTasksProjectOnly(t *testing.T) {
	w := newMembershipWorld(t)
	agent := w.atlasAgent(t)
	atlas, borealis := "?project_id="+w.atlas.ID, "?project_id="+w.borealis.ID
	const forbidden, missing = http.StatusForbidden, http.StatusNotFound

	// Lists and everything else that names Borealis.
	for _, path := range []string{"/api/tasks", "/api/issues", "/api/artifacts", "/api/dashboard", "/api/queue",
		"/api/profiles", "/api/skills", "/api/memories", "/api/schedules", "/api/templates", "/api/branches", "/api/waiting"} {
		agent.wantRefused(http.MethodGet, path+borealis, nil, forbidden, "project_forbidden")
	}
	agent.wantRefused(http.MethodGet, "/api/search"+borealis+"&q=bug", nil, forbidden, "project_forbidden")
	for _, path := range []string{"", "/tree", "/file?path=README.md", "/git-status", "/insights"} {
		agent.wantRefused(http.MethodGet, "/api/projects/"+w.borealis.ID+path, nil, forbidden, "project_forbidden")
	}

	// Its rows, by id and by identifier.
	for _, path := range []string{"", "/conversation", "/diff", "/branch", "/artifacts", "/terminal"} {
		agent.wantRefused(http.MethodGet, "/api/tasks/"+w.borealisTask+path, nil, missing, "not_found")
	}
	for _, path := range []string{"", "/raw", "/revisions", "/diff"} {
		agent.wantRefused(http.MethodGet, "/api/artifacts/"+w.borealisArtifact+path, nil, missing, "not_found")
	}
	agent.wantRefused(http.MethodGet, "/api/issues/"+w.issueID(w.borealisIssue), nil, missing, "not_found")
	agent.wantRefused(http.MethodGet, "/api/issues/"+w.issueIdentifier(w.borealisIssue), nil, missing, "not_found")
	agent.wantRefused(http.MethodGet, "/api/issues/"+w.issueIdentifier(w.borealisIssue)+borealis, nil, forbidden, "project_forbidden")

	// Changes: to a row, and through a body that names Borealis.
	agent.wantRefused(http.MethodPatch, "/api/tasks/"+w.borealisTask, map[string]any{"title": "x"}, missing, "not_found")
	agent.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/start", map[string]any{}, missing, "not_found")
	agent.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/messages", map[string]any{"text": "hi"}, missing, "not_found")
	agent.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/followup", map[string]any{"prompt": "x"}, missing, "not_found")
	agent.wantRefused(http.MethodPatch, "/api/issues/"+w.issueID(w.borealisIssue), map[string]any{"title": "x"}, missing, "not_found")
	agent.wantRefused(http.MethodPatch, "/api/artifacts/"+w.borealisArtifact, map[string]any{"title": "x"}, missing, "not_found")
	agent.wantRefused(http.MethodDelete, "/api/artifacts/"+w.borealisArtifact, nil, missing, "not_found")
	task := map[string]any{"prompt": "sneak in", "repo_path": w.borealis.Path, "autostart": false, "project_id": w.borealis.ID}
	agent.wantRefused(http.MethodPost, "/api/tasks", task, forbidden, "project_forbidden")
	agent.wantRefused(http.MethodPost, "/api/tasks"+atlas, task, forbidden, "project_forbidden")
	agent.wantRefused(http.MethodPost, "/api/issues", map[string]any{"title": "x", "project_id": w.borealis.ID}, forbidden, "project_forbidden")
	agent.wantRefused(http.MethodPatch, "/api/issues/1", map[string]any{"title": "x", "project_id": w.borealis.ID}, forbidden, "project_forbidden")
	agent.wantRefused(http.MethodPost, "/api/artifacts"+borealis, map[string]any{"title": "x", "type": "doc", "html": "<p>x</p>"}, forbidden, "project_forbidden")

	// What reads across every project.
	for _, path := range []string{"/api/projects/insights", "/api/projects/" + w.atlas.ID + "/importable", "/api/stop-all",
		"/api/spend-policy", "/api/webhooks/deliveries", "/api/health/diagnostics", "/api/fs",
		"/api/support/report", "/api/support/bundle?task=" + w.atlasTask} {
		agent.wantRefused(http.MethodGet, path, nil, forbidden, "project_forbidden")
	}

	// A human gate answers before the project is looked at, and an admin's
	// credential beside the token does not widen it.
	agent.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/done", map[string]any{}, forbidden, "human_gate")
	code, _, raw := doRequest(t, w.ada.client, http.MethodGet, agent.base+"/api/tasks/"+w.borealisTask, nil, bearer(agent.token))
	if code != missing {
		t.Errorf("the agent with Ada's session reads the Borealis task = %d %s", code, raw)
	}
}

// Inside its own project an agent works as before, and a request that names
// no project means its task's.
func TestRunTokenWorksInItsOwnProject(t *testing.T) {
	w := newMembershipWorld(t)
	agent := w.atlasAgent(t)
	const ok, created = http.StatusOK, http.StatusCreated

	var projects struct {
		Projects []model.Project `json:"projects"`
	}
	agent.want(ok, http.MethodGet, "/api/projects", nil, &projects)
	if len(projects.Projects) != 1 || projects.Projects[0].ID != w.atlas.ID {
		t.Fatalf("projects = %+v", projects.Projects)
	}
	for _, query := range []string{"", "?project_id=" + w.atlas.ID} {
		var tasks struct {
			Tasks []model.TaskView `json:"tasks"`
		}
		agent.want(ok, http.MethodGet, "/api/tasks"+query, nil, &tasks)
		if len(tasks.Tasks) != 2 {
			t.Fatalf("tasks%s = %+v", query, tasks.Tasks)
		}
		for _, task := range tasks.Tasks {
			if task.ProjectID != w.atlas.ID {
				t.Fatalf("tasks%s lists %s of %s", query, task.ID, task.ProjectID)
			}
		}
		var issues struct {
			Issues []map[string]any `json:"issues"`
		}
		agent.want(ok, http.MethodGet, "/api/issues"+query, nil, &issues)
		if len(issues.Issues) != 1 || issues.Issues[0]["id"] != w.issueID(w.atlasIssue) {
			t.Fatalf("issues%s = %+v", query, issues.Issues)
		}
		agent.want(ok, http.MethodGet, "/api/waiting"+query, nil, nil)
	}
	agent.want(ok, http.MethodGet, "/api/tasks/tsk_atlas_agent", nil, nil)
	agent.want(ok, http.MethodGet, "/api/tasks/tsk_atlas_agent/secrets", nil, nil)
	agent.want(ok, http.MethodGet, "/api/tasks/"+w.atlasTask+"/conversation", nil, nil)
	agent.want(ok, http.MethodGet, "/api/issues/"+w.issueIdentifier(w.atlasIssue), nil, nil)
	agent.want(ok, http.MethodGet, "/api/artifacts/"+w.atlasArtifact+"/raw", nil, nil)
	agent.want(ok, http.MethodGet, "/api/projects/"+w.atlas.ID+"/file?path=README.md", nil, nil)
	// What holds no project's work stays open.
	for _, path := range []string{"/api/agents", "/api/settings", "/api/connections", "/api/limits", "/api/permission-modes", "/api/pause"} {
		agent.want(ok, http.MethodGet, path, nil, nil)
	}

	// Creating without naming a project lands in its own.
	var task model.TaskView
	agent.want(created, http.MethodPost, "/api/tasks", map[string]any{"prompt": "delegated", "autostart": false}, &task)
	if task.ProjectID != w.atlas.ID || task.CreatedByTaskID != "tsk_atlas_agent" {
		t.Fatalf("created task = project %q by %q", task.ProjectID, task.CreatedByTaskID)
	}
	var issue struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
	}
	agent.want(created, http.MethodPost, "/api/issues", map[string]any{"title": "found work"}, &issue)
	if issue.ProjectID != w.atlas.ID {
		t.Fatalf("created issue's project = %q", issue.ProjectID)
	}
	agent.want(ok, http.MethodPatch, "/api/issues/"+issue.ID, map[string]any{"title": "found more"}, nil)
	var schedule model.Schedule
	agent.want(created, http.MethodPost, "/api/schedules", map[string]any{
		"name": "Nightly", "prompt": "check", "interval_minutes": 1440, "enabled": false,
	}, &schedule)
	if schedule.ProjectID != w.atlas.ID {
		t.Fatalf("created schedule's project = %q", schedule.ProjectID)
	}
	agent.want(ok, http.MethodDelete, "/api/schedules/"+schedule.ID, nil, nil)
}

// Every route an agent may call that is not deliberately open across
// projects refuses Borealis to an Atlas agent, so the table and the handlers
// are checked together.
func TestRunTokenIsRefusedAnotherProjectOnEveryRoute(t *testing.T) {
	w := newMembershipWorld(t)
	agent := w.atlasAgent(t)
	borealis := "?project_id=" + w.borealis.ID

	// One Borealis row of each kind the API creates directly. The kinds left
	// out (an image, a learning, a bake-off, …) have no row: the guard
	// answers those 404 too.
	rows := map[string]string{
		orchestrator.RowTask:     w.borealisTask,
		orchestrator.RowArtifact: w.borealisArtifact,
		orchestrator.RowProfile:  storedAgent(t, w.st, w.borealis.ID, model.AgentProfile{Name: "Mara"}).ID,
	}
	for _, c := range []struct {
		kind, path string
		body       map[string]any
	}{
		{orchestrator.RowTemplate, "/api/templates", map[string]any{"name": "T", "prompt": "p"}},
		{orchestrator.RowSkill, "/api/skills", map[string]any{"name": "S", "instructions": "do"}},
		{orchestrator.RowMemory, "/api/memories", map[string]any{"content": "a fact"}},
		{orchestrator.RowSchedule, "/api/schedules", map[string]any{"name": "N", "prompt": "p", "interval_minutes": 1440, "enabled": false}},
		{orchestrator.RowTrigger, "/api/triggers", map[string]any{"name": "Hook", "prompt": "p"}},
		{orchestrator.RowRubric, "/api/rubrics", map[string]any{"name": "R", "criteria": []string{"works"}}},
		{orchestrator.RowCheck, "/api/checks", map[string]any{"name": "C", "command": "true"}},
		{orchestrator.RowSecret, "/api/secrets", map[string]any{"name": "B_TOKEN", "value": "borealis-value"}},
		{orchestrator.RowIssueView, "/api/issue-views", map[string]any{"name": "V"}},
	} {
		var row map[string]any
		if code, raw := w.ada.do(http.MethodPost, c.path+borealis, c.body, &row); code != http.StatusCreated {
			t.Fatalf("create a Borealis %s = %d %s", c.kind, code, raw)
		}
		id, _ := row["id"].(string)
		if nested, ok := row["trigger"].(map[string]any); ok && id == "" {
			id, _ = nested["id"].(string)
		}
		if id == "" {
			t.Fatalf("the Borealis %s has no id: %v", c.kind, row)
		}
		if project, err := w.st.RowProject(t.Context(), c.kind, id); err != nil || project != w.borealis.ID {
			t.Fatalf("the Borealis %s is in %q, %v", c.kind, project, err)
		}
		rows[c.kind] = id
	}

	checked := 0
	for _, route := range registeredRoutes(t) {
		method, path := route[0], route[1]
		if publicAPIPath(path) || triggerFireRequest(method, path) || runnerConnectRequest(method, path) || turnToolsRequest(path) || humanGate(method, path) {
			continue
		}
		scope, ok := projectScopeOf(method, path)
		if !ok {
			t.Errorf("%s %s has no project scope", method, path)
			continue
		}
		// registeredRoutes writes "x" for a wildcard; the first one is the
		// row's id or the project's.
		id := ""
		switch scope.kind {
		case scopeNone, scopeFiltered:
			continue
		case scopeRow:
			id = rows[scope.row]
		case scopeIssue:
			id = w.issueID(w.borealisIssue)
		case scopePath:
			id = w.borealis.ID
		}
		if id != "" {
			path = strings.Replace(path, "/x", "/"+id, 1)
		}
		var body any
		if isMutatingMethod(method) {
			body = map[string]any{"project_id": w.borealis.ID}
		}
		for _, query := range []string{borealis, ""} {
			if query == "" && (scope.kind == scopeRequest || scope.kind == scopeBody && body == nil) {
				continue // without one the request is about its own project
			}
			code, raw := agent.do(method, path+query, body, nil)
			if code != http.StatusForbidden && code != http.StatusNotFound {
				t.Errorf("%s %s%s = %d %.200s, want 403 or 404", method, path, query, code, raw)
			}
			checked++
		}
	}
	if checked < 80 {
		t.Fatalf("checked only %d requests", checked)
	}
	// Nothing was changed or deleted on the way.
	for kind, id := range rows {
		if project, err := w.st.RowProject(t.Context(), kind, id); err != nil || project != w.borealis.ID {
			t.Errorf("the Borealis %s afterwards: %q %v", kind, project, err)
		}
	}
}

// The agent of an unfiled task reaches its own task and no project; a token
// whose run is over reaches neither, also with sign-in off.
func TestRunTokenWithoutAProject(t *testing.T) {
	srv, _, st := newPhase4Server(t, Options{}, nil)
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	liveRunWithToken(t, st, project.ID, project.Path, "tsk_filed", "plt_run_filed")
	liveRunWithToken(t, st, "", t.TempDir(), "tsk_unfiled", "plt_run_unfiled")
	liveRunWithToken(t, st, "", t.TempDir(), "tsk_unfiled_other", "plt_run_unfiled-other")

	unfiled := agentClient{t: t, base: srv.URL, token: "plt_run_unfiled"}
	unfiled.want(http.StatusOK, http.MethodGet, "/api/tasks/tsk_unfiled", nil, nil)
	unfiled.want(http.StatusOK, http.MethodGet, "/api/tasks/tsk_unfiled/conversation", nil, nil)
	unfiled.want(http.StatusOK, http.MethodGet, "/api/agents", nil, nil)
	stale := agentClient{t: t, base: srv.URL, token: "plt_run_stale"}
	stale.wantRefused(http.MethodGet, "/api/tasks/tsk_unfiled", nil, http.StatusNotFound, "not_found")
	for _, a := range []agentClient{unfiled, stale} {
		for _, id := range []string{"tsk_filed", "tsk_unfiled_other"} {
			a.wantRefused(http.MethodGet, "/api/tasks/"+id, nil, http.StatusNotFound, "not_found")
		}
		for _, path := range []string{"/api/tasks", "/api/tasks?project_id=" + project.ID, "/api/waiting", "/api/projects/" + project.ID} {
			a.wantRefused(http.MethodGet, path, nil, http.StatusForbidden, "project_forbidden")
		}
		a.wantRefused(http.MethodPost, "/api/tasks", map[string]any{"prompt": "x", "autostart": false}, http.StatusForbidden, "project_forbidden")
		var list struct {
			Projects []model.Project `json:"projects"`
		}
		a.want(http.StatusOK, http.MethodGet, "/api/projects", nil, &list)
		if len(list.Projects) != 0 {
			t.Errorf("%s lists %d projects", a.token, len(list.Projects))
		}
	}
}
