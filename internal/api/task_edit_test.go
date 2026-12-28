package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestDeleteTaskRefusesUninspectableWorktree(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	srv, _, st := newPhase4Server(t, Options{}, nil)
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_unreadable", Title: "unreadable", Prompt: "work", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskStopped,
	}); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	wt := filepath.Join(parent, "worktree")
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_unreadable", TaskID: "tsk_unreadable", Attempt: 1,
		HerdrSession: "test", AgentKind: "claude", Status: model.RunEnded,
		WorktreePath: wt, Branch: "platform/unreadable", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := os.Stat(wt); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 parent = %v, want permission denied", err)
	}

	code, _, raw := doRequest(t, srv.Client(), http.MethodDelete, srv.URL+"/api/tasks/tsk_unreadable", nil, nil)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "worktree_exists" {
		t.Fatalf("DELETE with an uninspectable worktree = %d %s", code, raw)
	}
	if code, _, _ := doRequest(t, srv.Client(), http.MethodGet, srv.URL+"/api/tasks/tsk_unreadable", nil, nil); code != http.StatusOK {
		t.Fatalf("GET after refused DELETE = %d, want 200", code)
	}
	if _, err := st.GetRun(ctx, "run_unreadable"); err != nil {
		t.Fatalf("refused DELETE removed the worktree record: %v", err)
	}
}

func TestTaskEditDeleteAndQueueOrderEndpoints(t *testing.T) {
	srv, _, st := newPhase4Server(t, Options{}, nil)
	ctx := context.Background()
	base := time.Now().UTC()
	for i, id := range []string{"tsk_a", "tsk_b"} {
		at := base.Add(time.Duration(i) * time.Minute)
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "do " + id, RepoPath: t.TempDir(), AgentKind: "claude",
			Status: model.TaskQueued, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_live", Title: "live", Prompt: "live", RepoPath: t.TempDir(), AgentKind: "claude",
		Status: model.TaskRunning,
	}); err != nil {
		t.Fatal(err)
	}
	client := srv.Client()

	code, _, raw := doRequest(t, client, http.MethodPatch, srv.URL+"/api/tasks/tsk_a",
		map[string]any{"title": "Alpha", "prompt": "new brief", "autostart": false}, nil)
	if code != http.StatusOK {
		t.Fatalf("PATCH = %d %s", code, raw)
	}
	var view model.TaskView
	if err := json.Unmarshal(raw, &view); err != nil || view.Title != "Alpha" || view.Prompt != "new brief" {
		t.Fatalf("PATCH view = %+v, %v", view, err)
	}

	// A running task can be renamed but not otherwise edited.
	code, _, raw = doRequest(t, client, http.MethodPatch, srv.URL+"/api/tasks/tsk_live",
		map[string]any{"prompt": "x"}, nil)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "illegal_transition" {
		t.Fatalf("PATCH running prompt = %d %s", code, raw)
	}
	if code, _, raw = doRequest(t, client, http.MethodPatch, srv.URL+"/api/tasks/tsk_live",
		map[string]any{"title": "Live one"}, nil); code != http.StatusOK {
		t.Fatalf("PATCH running title = %d %s", code, raw)
	}
	if code, _, raw = doRequest(t, client, http.MethodPatch, srv.URL+"/api/tasks/tsk_a",
		map[string]any{"depends_on": "tsk_a"}, nil); code != http.StatusBadRequest {
		t.Fatalf("PATCH self dependency = %d %s", code, raw)
	}

	code, _, raw = doRequest(t, client, http.MethodPost, srv.URL+"/api/queue/order",
		map[string]any{"task_ids": []string{"tsk_b", "tsk_a"}}, nil)
	if code != http.StatusOK {
		t.Fatalf("POST /api/queue/order = %d %s", code, raw)
	}
	var queue struct {
		Tasks []model.TaskView `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &queue); err != nil || len(queue.Tasks) != 2 ||
		queue.Tasks[0].ID != "tsk_b" || queue.Tasks[0].QueuePosition != 1 {
		t.Fatalf("queue = %s", raw)
	}
	code, _, raw = doRequest(t, client, http.MethodPost, srv.URL+"/api/queue/order",
		map[string]any{"task_ids": []string{"tsk_live"}}, nil)
	if code != http.StatusConflict {
		t.Fatalf("reorder a running task = %d %s", code, raw)
	}

	// tsk_b depends on tsk_a: deleting tsk_a is refused until tsk_b goes.
	if code, _, raw = doRequest(t, client, http.MethodPatch, srv.URL+"/api/tasks/tsk_b",
		map[string]any{"depends_on": "tsk_a"}, nil); code != http.StatusOK {
		t.Fatalf("PATCH depends_on = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, client, http.MethodDelete, srv.URL+"/api/tasks/tsk_a", nil, nil)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "task_in_use" {
		t.Fatalf("DELETE with a dependant = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, client, http.MethodDelete, srv.URL+"/api/tasks/tsk_live", nil, nil)
	if code != http.StatusConflict || decodeErr(t, raw).Error.Code != "illegal_transition" {
		t.Fatalf("DELETE running = %d %s", code, raw)
	}
	for _, id := range []string{"tsk_b", "tsk_a"} {
		code, _, raw = doRequest(t, client, http.MethodDelete, srv.URL+"/api/tasks/"+id, nil, nil)
		if code != http.StatusOK {
			t.Fatalf("DELETE %s = %d %s", id, code, raw)
		}
		var res struct {
			Deleted bool   `json:"deleted"`
			ID      string `json:"id"`
		}
		if err := json.Unmarshal(raw, &res); err != nil || !res.Deleted || res.ID != id {
			t.Fatalf("DELETE %s body = %s", id, raw)
		}
	}
	if code, _, _ = doRequest(t, client, http.MethodGet, srv.URL+"/api/tasks/tsk_a", nil, nil); code != http.StatusNotFound {
		t.Fatalf("GET deleted task = %d, want 404", code)
	}
	if code, _, _ = doRequest(t, client, http.MethodDelete, srv.URL+"/api/tasks/tsk_a", nil, nil); code != http.StatusNotFound {
		t.Fatalf("DELETE twice = %d, want 404", code)
	}
}
