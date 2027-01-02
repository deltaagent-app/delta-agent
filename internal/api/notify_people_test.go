package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// TestEachPersonHasTheirOwnNotifications drives per-person notifications through real
// sign-ins: preferences, watching and the waiting-on-me list are each
// person's own, a viewer keeps theirs too, and the operator view without an
// account is refused where only an account makes sense.
func TestEachPersonHasTheirOwnNotifications(t *testing.T) {
	_, ada, bob, cy := teamServer(t)
	repo := t.TempDir()
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	var task model.TaskView
	if code, raw := bob.do(http.MethodPost, "/api/tasks", map[string]any{
		"prompt": "fix the bug", "repo_path": repo, "agent_kind": "claude", "autostart": false, "project_id": project.ID,
	}, &task); code != http.StatusCreated {
		t.Fatalf("bob creates a task = %d %s", code, raw)
	}

	// Preferences start at the defaults and are each person's own.
	var prefs orchestrator.NotifyPrefsView
	if code, raw := cy.do(http.MethodGet, "/api/me/notifications", nil, &prefs); code != http.StatusOK ||
		prefs.Tasks != model.NotifyTasksUnowned || !prefs.Push || !prefs.Desktop || prefs.Saved || prefs.QuietHours != nil {
		t.Fatalf("cy's default prefs = %d %s", code, raw)
	}
	if code, raw := cy.do(http.MethodPatch, "/api/me/notifications", map[string]any{"tasks": "mine"}, &prefs); code != http.StatusOK ||
		prefs.Tasks != model.NotifyTasksMine || !prefs.Saved {
		t.Fatalf("cy saves prefs = %d %s", code, raw)
	}
	if code, _ := bob.do(http.MethodGet, "/api/me/notifications", nil, &prefs); code != http.StatusOK || prefs.Tasks != model.NotifyTasksUnowned {
		t.Fatalf("bob's prefs changed with cy's: %+v", prefs)
	}
	cy.wantRefused(http.MethodPatch, "/api/me/notifications", map[string]any{"tasks": "everyone"}, http.StatusBadRequest, "invalid_input")

	// A viewer may watch (it changes only whose alerts it reaches).
	var watchers orchestrator.TaskWatchersView
	if code, raw := cy.do(http.MethodPut, "/api/tasks/"+task.ID+"/watch", nil, &watchers); code != http.StatusOK ||
		!watchers.Watching || watchers.Why != "watching" || watchers.Owner == nil || watchers.Owner.Name != "Bob" {
		t.Fatalf("cy watches = %d %s", code, raw)
	}
	watchers = orchestrator.TaskWatchersView{}
	if code, raw := ada.do(http.MethodGet, "/api/tasks/"+task.ID+"/watchers", nil, &watchers); code != http.StatusOK ||
		watchers.Watching || len(watchers.Watchers) != 1 || watchers.Watchers[0].Name != "cy" || watchers.Why != "" {
		t.Fatalf("ada reads the watchers = %d %s", code, raw)
	}

	// Bob's task is not in review yet: nobody waits on it. Bob's issue
	// assigned to "me" is his alone.
	var issue model.Issue
	if code, raw := bob.do(http.MethodPost, "/api/issues", map[string]any{
		"title": "Flaky test", "project_id": project.ID, "assignee": "me", "status": "todo",
	}, &issue); code != http.StatusCreated || issue.AssigneeUser == nil || issue.AssigneeUser.Name != "Bob" {
		t.Fatalf("bob files an issue for himself = %d %s", code, raw)
	}
	var waiting orchestrator.WaitingOnMe
	if code, raw := bob.do(http.MethodGet, "/api/waiting", nil, &waiting); code != http.StatusOK ||
		!waiting.Personal || len(waiting.Issues) != 1 || waiting.Issues[0].ID != issue.ID {
		t.Fatalf("bob waits on = %d %s", code, raw)
	}
	waiting = orchestrator.WaitingOnMe{}
	if code, raw := ada.do(http.MethodGet, "/api/waiting?project_id="+project.ID, nil, &waiting); code != http.StatusOK ||
		!waiting.Personal || waiting.Counts.Total != 0 {
		t.Fatalf("ada waits on = %d %s", code, raw)
	}
	var list struct {
		Issues []model.Issue `json:"issues"`
	}
	if code, raw := ada.do(http.MethodGet, "/api/issues?project_id="+project.ID+"&assignee=me", nil, &list); code != http.StatusOK || len(list.Issues) != 0 {
		t.Fatalf("ada's \"me\" filter = %d %s", code, raw)
	}
	list.Issues = nil
	if code, raw := bob.do(http.MethodGet, "/api/issues?project_id="+project.ID+"&assignee=me", nil, &list); code != http.StatusOK || len(list.Issues) != 1 {
		t.Fatalf("bob's \"me\" filter = %d %s", code, raw)
	}

	// Everybody reads and marks a notification tray of their own, a viewer too.
	var tray model.Notifications
	if code, raw := cy.do(http.MethodGet, "/api/notifications", nil, &tray); code != http.StatusOK || tray.Items == nil || tray.Unread != 0 {
		t.Fatalf("cy's tray = %d %s", code, raw)
	}
	if code, raw := cy.do(http.MethodPost, "/api/notifications/read", map[string]any{
		"items": []map[string]any{{"id": "task:" + task.ID, "at": "2026-01-01T00:00:00Z"}},
	}, &tray); code != http.StatusOK {
		t.Fatalf("cy marks an entry read = %d %s", code, raw)
	}
	cy.wantRefused(http.MethodPost, "/api/notifications/read", map[string]any{}, http.StatusBadRequest, "invalid_input")

	// A desktop alert check names the task: Bob's question is not Ada's.
	var alert orchestrator.DesktopAlert
	if code, raw := ada.do(http.MethodGet, "/api/notifications/desktop?task_id="+task.ID+"&event=needs_input", nil, &alert); code != http.StatusOK ||
		alert.Alert {
		t.Fatalf("ada's tab on bob's task = %d %s", code, raw)
	}
}

func TestPersonalNotificationRoutes(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		self, gate   bool
	}{
		{http.MethodPost, "/api/push/devices", true, true},
		{http.MethodPatch, "/api/push/devices/psh_1", true, true},
		{http.MethodDelete, "/api/push/devices/psh_1", true, true},
		{http.MethodPost, "/api/push/devices/psh_1/test", true, true},
		{http.MethodPut, "/api/tasks/tsk_1/watch", true, true},
		{http.MethodDelete, "/api/tasks/tsk_1/watch", true, true},
		{http.MethodPatch, "/api/me/notifications", true, true},
		{http.MethodPost, "/api/notifications/read", true, true},
		{http.MethodGet, "/api/notifications", false, true},
		{http.MethodGet, "/api/waiting", false, false},
		{http.MethodGet, "/api/tasks/tsk_1/watchers", false, false},
	} {
		if got := routeIn(selfRoutes, tc.method, tc.path); got != tc.self {
			t.Errorf("%s %s self route = %v, want %v", tc.method, tc.path, got, tc.self)
		}
		if got := humanGate(tc.method, tc.path); got != tc.gate {
			t.Errorf("%s %s human gate = %v, want %v", tc.method, tc.path, got, tc.gate)
		}
		if !roleAllows("viewer", tc.method, tc.path) {
			t.Errorf("a viewer may not %s %s", tc.method, tc.path)
		}
	}
}
