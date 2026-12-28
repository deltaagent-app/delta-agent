package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

// seedSubtask writes a subtask of parentID that settled in review with a
// final reply, straight into the store: subtask keys are not settable over
// the API.
func seedSubtask(t *testing.T, st *store.Store, parent model.TaskView, id, key, reply string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Subtask " + key, Prompt: "do " + key, RepoPath: parent.RepoPath,
		AgentKind: "claude", Status: model.TaskReview, ParentID: parent.ID, SubtaskKey: key,
		ProjectID: parent.ProjectID,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	runID := "run_" + id
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: id, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleAssistant, Kind: model.KindText, Content: reply, CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
}

func createTaskOver(t *testing.T, srv string, start bool) model.TaskView {
	t.Helper()
	var created model.TaskView
	if code := doJSON(t, "POST", srv+"/api/tasks", map[string]any{
		"prompt": "parent", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	if start {
		if code := doJSON(t, "POST", srv+"/api/tasks/"+created.ID+"/start", nil, &created); code != http.StatusOK {
			t.Fatalf("start status = %d", code)
		}
	}
	return created
}

func TestHandbackEndpoints(t *testing.T) {
	srv, fake, st := testServerWithHerdr(t)
	parent := createTaskOver(t, srv.URL, true)
	seedSubtask(t, st, parent, "tsk_sub_api", "api", "Endpoint added; verified with go test.")
	base := srv.URL + "/api/tasks/" + parent.ID + "/handback"

	var preview orchestrator.HandbackPreview
	if code := doJSON(t, "GET", base+"?subtasks=tsk_sub_api", nil, &preview); code != http.StatusOK {
		t.Fatalf("preview status = %d", code)
	}
	if !strings.HasPrefix(preview.Text, "## Subtask outcome: api\n") || !preview.ParentLive ||
		len(preview.Subtasks) != 1 || preview.Subtasks[0].HandedBackAt != nil {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.ParentAgent == nil || preview.ParentAgent.IdleSince == nil || preview.Ready == nil {
		t.Fatalf("preview lacks the parent agent or the ready list: %+v", preview)
	}
	var eb errBody
	if code := doJSON(t, "GET", base, nil, &eb); code != http.StatusBadRequest || eb.Error.Code != "invalid_input" {
		t.Fatalf("preview without subtasks = %d %+v", code, eb)
	}

	// add_ready=1 puts the parent's other ready subtask in the same message.
	seedSubtask(t, st, parent, "tsk_sub_more", "more", "Docs updated.")
	preview = orchestrator.HandbackPreview{}
	if code := doJSON(t, "GET", base+"?subtasks=tsk_sub_api", nil, &preview); code != http.StatusOK ||
		len(preview.Subtasks) != 1 || len(preview.Ready) != 1 || preview.Ready[0].ID != "tsk_sub_more" {
		t.Fatalf("preview without add_ready = %d %+v", code, preview)
	}
	preview = orchestrator.HandbackPreview{}
	if code := doJSON(t, "GET", base+"?subtasks=tsk_sub_api&add_ready=1", nil, &preview); code != http.StatusOK ||
		len(preview.Subtasks) != 2 || preview.Subtasks[1].ID != "tsk_sub_more" || len(preview.Ready) != 0 {
		t.Fatalf("preview with add_ready = %d %+v", code, preview)
	}

	var sent orchestrator.HandbackResult
	if code := doJSON(t, "POST", base, map[string]any{"subtask_ids": []string{"tsk_sub_api"}}, &sent); code != http.StatusOK {
		t.Fatalf("send status = %d", code)
	}
	if sent.Seq == 0 || sent.Parent == nil || sent.Parent.ID != parent.ID ||
		len(sent.Parent.Subtasks) != 2 || sent.Parent.Subtasks[0].HandedBackAt == nil {
		t.Fatalf("send result = %+v", sent)
	}

	eb = errBody{}
	if code := doJSON(t, "POST", base, map[string]any{"subtask_ids": []string{"tsk_sub_api"}}, &eb); code != http.StatusConflict ||
		eb.Error.Code != "already_handed_back" {
		t.Fatalf("second send = %d %+v", code, eb)
	}

	fake.setStatus("working")
	eb = errBody{}
	if code := doJSON(t, "POST", base, map[string]any{"subtask_ids": []string{"tsk_sub_api"}, "resend": true}, &eb); code != http.StatusConflict ||
		eb.Error.Code != "parent_busy" {
		t.Fatalf("busy parent = %d %+v", code, eb)
	}
	fake.setStatus("idle")

	idle := createTaskOver(t, srv.URL, false)
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+idle.ID+"/stop", nil, &idle); code != http.StatusOK {
		t.Fatalf("stop status = %d", code)
	}
	seedSubtask(t, st, idle, "tsk_sub_idle", "late", "Done late.")
	eb = errBody{}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+idle.ID+"/handback",
		map[string]any{"subtask_ids": []string{"tsk_sub_idle"}}, &eb); code != http.StatusConflict || eb.Error.Code != "parent_not_live" {
		t.Fatalf("parent without an agent = %d %+v", code, eb)
	}
}
