package api

import (
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestCheckEndpoints(t *testing.T) {
	srv, orch := testServer(t)
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}

	// A check belongs to a project.
	if code := doJSON(t, "POST", srv.URL+"/api/checks", map[string]any{
		"name": "verify", "command": "true",
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("unfiled check status = %d, want 400", code)
	}
	var check model.Check
	if code := doJSONProject(t, "POST", srv.URL+"/api/checks", project.ID, map[string]any{
		"name": "verify", "command": "echo ok", "timeout_seconds": 30,
	}, &check); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	if check.ID == "" || check.ProjectID != project.ID || !check.Enabled || !check.RunOnReview || check.TimeoutSeconds != 30 {
		t.Fatalf("check = %+v", check)
	}
	var list struct {
		Checks []model.Check `json:"checks"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/checks", project.ID, nil, &list); code != http.StatusOK || len(list.Checks) != 1 {
		t.Fatalf("list status = %d checks = %+v", code, list.Checks)
	}
	if code := doJSONProject(t, "PATCH", srv.URL+"/api/checks/"+check.ID, project.ID, map[string]any{
		"run_on_review": false,
	}, &check); code != http.StatusOK || check.RunOnReview {
		t.Fatalf("patch status = %d check = %+v", code, check)
	}

	// Running checks is refused while the task waits to start, allowed once
	// it is stopped.
	var task model.TaskView
	if code := doJSONProject(t, "POST", srv.URL+"/api/tasks", project.ID, map[string]any{
		"prompt": "ship it", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task status = %d", code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+task.ID+"/checks/run", nil, nil); code != http.StatusConflict {
		t.Fatalf("run on queued task status = %d, want 409", code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+task.ID+"/stop", nil, nil); code != http.StatusOK {
		t.Fatalf("stop status = %d", code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+task.ID+"/checks/run", map[string]any{
		"check_id": check.ID,
	}, &task); code != http.StatusOK {
		t.Fatalf("run status = %d", code)
	}
	if len(task.Checks) != 1 || task.Checks[0].CheckID != check.ID || task.ChecksDefined != 1 {
		t.Fatalf("task checks = %+v defined = %d", task.Checks, task.ChecksDefined)
	}
	deadline := time.Now().Add(testWaitBound(t))
	for task.Checks[0].Status.Pending() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		doJSON(t, "GET", srv.URL+"/api/tasks/"+task.ID, nil, &task)
	}
	if got := task.Checks[0]; got.Status != model.CheckPassed || got.Output != "ok\n" || got.Source != model.CheckSourceManual {
		t.Fatalf("check result = %+v", got)
	}
	if task.Status != model.TaskStopped {
		t.Fatalf("task status = %s, want stopped", task.Status)
	}

	if code := doJSON(t, "DELETE", srv.URL+"/api/checks/"+check.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/checks/"+check.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("get deleted status = %d, want 404", code)
	}
}
