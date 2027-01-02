package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestIssueRoutes(t *testing.T) {
	srv, _ := testServer(t)

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Acme", "path": t.TempDir(),
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project status = %d", code)
	}
	q := "?project_id=" + project.ID

	var eb errBody
	if code := doJSON(t, "POST", srv.URL+"/api/issues", map[string]any{"title": "no project"}, &eb); code != http.StatusBadRequest || eb.Error.Code != "invalid_input" {
		t.Fatalf("create without project = %d %+v", code, eb)
	}

	var created model.IssueDetail
	if code := doJSON(t, "POST", srv.URL+"/api/issues"+q, map[string]any{
		"title": "Board view", "priority": 2, "labels": []string{"ui"}, "status": "triage",
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	if created.Identifier != "ACM-1" || created.Status != model.IssueTriage || created.Priority != 2 {
		t.Fatalf("created = %+v", created.Issue)
	}

	var got model.IssueDetail
	if code := doJSON(t, "GET", srv.URL+"/api/issues/acm-1"+q, nil, &got); code != http.StatusOK || got.ID != created.ID {
		t.Fatalf("get by identifier = %d %+v", code, got.Issue)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues/ACM-1", nil, &eb); code != http.StatusBadRequest {
		t.Fatalf("identifier without project = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues/ACM-9"+q, nil, &eb); code != http.StatusNotFound || eb.Error.Code != "not_found" {
		t.Fatalf("missing issue = %d %+v", code, eb)
	}

	var list struct {
		Issues []model.Issue             `json:"issues"`
		Counts map[model.IssueStatus]int `json:"counts"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues"+q+"&status=triage,backlog&label=UI", nil, &list); code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	if len(list.Issues) != 1 || list.Counts[model.IssueTriage] != 1 {
		t.Fatalf("list = %+v", list)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues"+q+"&status=todo", nil, &list); code != http.StatusOK || len(list.Issues) != 0 {
		t.Fatalf("filtered list = %d %+v", code, list.Issues)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues"+q+"&status=doing", nil, &eb); code != http.StatusBadRequest {
		t.Fatalf("bad status filter = %d", code)
	}

	var accepted model.IssueDetail
	if code := doJSON(t, "POST", srv.URL+"/api/issues/"+created.ID+"/accept"+q, map[string]any{"status": "todo"}, &accepted); code != http.StatusOK || accepted.Status != model.IssueTodo {
		t.Fatalf("accept = %d %+v", code, accepted.Issue)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/issues/"+created.ID+"/accept"+q, nil, &eb); code != http.StatusConflict || eb.Error.Code != "illegal_transition" {
		t.Fatalf("second accept = %d %+v", code, eb)
	}

	var updated model.IssueDetail
	if code := doJSON(t, "PATCH", srv.URL+"/api/issues/ACM-1"+q, map[string]any{
		"title": "Board and backlog views", "labels": []string{},
	}, &updated); code != http.StatusOK || updated.Title != "Board and backlog views" || len(updated.Labels) != 0 {
		t.Fatalf("patch = %d %+v", code, updated.Issue)
	}

	var started struct {
		Issue model.IssueDetail `json:"issue"`
		Task  model.TaskView    `json:"task"`
	}
	if code := doJSON(t, "POST", srv.URL+"/api/issues/ACM-1/start"+q, map[string]any{
		"agent_kind": "claude", "autostart": false,
	}, &started); code != http.StatusCreated {
		t.Fatalf("start status = %d", code)
	}
	if started.Task.IssueID != created.ID || started.Task.Issue == nil || started.Task.Issue.Identifier != "ACM-1" ||
		started.Issue.Status != model.IssueInProgress {
		t.Fatalf("start = %+v / %+v", started.Issue.Issue, started.Task.Task)
	}
	var task model.TaskView
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+started.Task.ID, nil, &task); code != http.StatusOK || task.Issue == nil {
		t.Fatalf("task issue ref = %d %+v", code, task.Issue)
	}

	var settings model.IssueSettings
	if code := doJSON(t, "GET", srv.URL+"/api/issues/settings"+q, nil, &settings); code != http.StatusOK || settings.Prefix != "ACM" || settings.NextNumber != 2 {
		t.Fatalf("settings = %d %+v", code, settings)
	}
	if code := doJSON(t, "PATCH", srv.URL+"/api/issues/settings"+q, map[string]any{"prefix": "web"}, &settings); code != http.StatusOK || settings.Prefix != "WEB" {
		t.Fatalf("set prefix = %d %+v", code, settings)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues/web-1"+q, nil, &got); code != http.StatusOK || got.Identifier != "WEB-1" {
		t.Fatalf("renamed identifier = %d %+v", code, got.Issue)
	}

	var labels struct {
		Labels []model.IssueLabel `json:"labels"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues/labels"+q, nil, &labels); code != http.StatusOK || labels.Labels == nil {
		t.Fatalf("labels = %d %+v", code, labels)
	}

	var view model.IssueView
	if code := doJSON(t, "POST", srv.URL+"/api/issue-views"+q, map[string]any{
		"name": "Urgent", "layout": "board", "filters": map[string]any{"priority": []int{1}},
	}, &view); code != http.StatusCreated || view.Layout != "board" || view.GroupBy != "status" {
		t.Fatalf("create view = %d %+v", code, view)
	}
	var views struct {
		Views []model.IssueView `json:"views"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issue-views"+q, nil, &views); code != http.StatusOK || len(views.Views) != 1 {
		t.Fatalf("views = %d %+v", code, views)
	}
	var deleted struct {
		Deleted bool   `json:"deleted"`
		ID      string `json:"id"`
	}
	if code := doJSON(t, "DELETE", srv.URL+"/api/issue-views/"+view.ID+q, nil, &deleted); code != http.StatusOK || !deleted.Deleted {
		t.Fatalf("delete view = %d %+v", code, deleted)
	}
	if code := doJSON(t, "DELETE", srv.URL+"/api/issues/WEB-1"+q, nil, &deleted); code != http.StatusOK || deleted.ID != created.ID {
		t.Fatalf("delete issue = %d %+v", code, deleted)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+started.Task.ID, nil, &task); code != http.StatusOK || task.IssueID != "" || task.Issue != nil {
		t.Fatalf("task after issue delete = %d %+v", code, task.Task)
	}
}

func TestIssueTrackerRoutes(t *testing.T) {
	srv, _ := testServer(t)
	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Acme", "path": t.TempDir(),
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project status = %d", code)
	}
	q := "?project_id=" + project.ID

	var view struct {
		Tracker   *model.IssueTracker `json:"tracker"`
		Providers []string            `json:"providers"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/issues/tracker"+q, nil, &view); code != http.StatusOK || view.Tracker != nil || !slices.Contains(view.Providers, "jira") {
		t.Fatalf("get without tracker = %d %+v", code, view)
	}
	var eb errBody
	if code := doJSON(t, "PUT", srv.URL+"/api/issues/tracker"+q, map[string]any{"provider": "unknown", "repo": "X"}, &eb); code != http.StatusBadRequest || eb.Error.Code != "invalid_input" {
		t.Fatalf("bad provider = %d %+v", code, eb)
	}
	if code := doJSON(t, "PUT", srv.URL+"/api/issues/tracker"+q, map[string]any{
		"provider": "gitlab", "repo": "group/app", "base_url": "https://git.example.com", "enabled": false,
	}, &view); code != http.StatusOK || view.Tracker == nil || view.Tracker.Repo != "group/app" || view.Tracker.Enabled {
		t.Fatalf("put = %d %+v", code, view.Tracker)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/issues/tracker/sync"+q, nil, &eb); code != http.StatusConflict {
		t.Fatalf("sync while paused = %d %+v", code, eb)
	}
	var del map[string]any
	if code := doJSON(t, "DELETE", srv.URL+"/api/issues/tracker"+q, nil, &del); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	if code := doJSON(t, "DELETE", srv.URL+"/api/issues/tracker"+q, nil, &eb); code != http.StatusNotFound {
		t.Fatalf("second delete = %d", code)
	}
}

func TestJiraTrackerSettings(t *testing.T) {
	srv, _ := testServer(t)
	project := func(name string) string {
		var p model.Project
		if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": name, "path": t.TempDir()}, &p); code != 201 {
			t.Fatal(code)
		}
		return "?project_id=" + p.ID
	}
	a, b := project("Aster"), project("Birch")
	const credential = "sync@example.test:demo-api-key"
	if code := doJSON(t, "POST", srv.URL+"/api/secrets"+a, map[string]any{"name": "JIRA_SYNC", "value": credential}, nil); code != 201 {
		t.Fatal(code)
	}
	path := srv.URL + "/api/issues/tracker"
	input := map[string]any{"provider": "jira", "repo": "eng", "base_url": "https://demo.atlassian.net/", "enabled": false}
	var eb errBody
	reject := func(q string) {
		t.Helper()
		if code := doJSON(t, "PUT", path+q, input, &eb); code != 400 || eb.Error.Code != "invalid_input" || strings.Contains(eb.Error.Message, "demo-api-key") {
			t.Fatalf("invalid Jira settings returned %d %s", code, eb.Error.Code)
		}
	}
	reject(a)
	input["token_secret"] = credential
	reject(a)
	input["token_secret"] = "JIRA_SYNC"
	reject(b)
	for _, method := range []string{"PUT", "GET"} {
		var body any
		if method == "PUT" {
			body = input
		}
		code, _, raw := doRequest(t, srv.Client(), method, path+a, body, nil)
		if code != 200 || strings.Contains(string(raw), "demo-api-key") || !strings.Contains(string(raw), `"token_secret":"JIRA_SYNC"`) || !strings.Contains(string(raw), `"repo":"ENG"`) || !strings.Contains(string(raw), `"base_url":"https://demo.atlassian.net"`) {
			t.Fatalf("%s tracker status %d, incorrect settings or leaked credential", method, code)
		}
	}
}
