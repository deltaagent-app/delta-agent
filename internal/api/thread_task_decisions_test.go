package api

import (
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The four decisions about a task go through the same gate as every sensitive
// card, and a thread is read with what its agent recommended.
func TestATaskDecisionNeedsTheSessionOfWhoStartedIt(t *testing.T) {
	base, ada, bob, _, st := teamServerStore(t)
	ctx, me := t.Context(), ada.status().User.ID
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("project = %d %s", code, raw)
	}
	var th model.AgentThread
	if code, raw := ada.do(http.MethodPost, "/api/threads", map[string]any{"title": "T"}, &th); code != http.StatusCreated {
		t.Fatalf("thread = %d %s", code, raw)
	}
	now := time.Now().UTC()
	task := model.Task{ID: "tsk_decide", Title: "Write it", Prompt: "Write it.", RepoPath: project.Path, ProjectID: project.ID, AgentKind: "claude",
		PermissionMode: "read_only", Status: model.TaskQueued, CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.StartThreadTurn(ctx, me, th.ID, "c", "Go", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := st.AddAgentAction(ctx, me, th.ID, "k", model.AgentAction{Turn: turn.Seq, Name: "change_task_permission", Title: task.Title, ProjectID: project.ID,
		Input: []byte(`{"task_id":"tsk_decide","from":"read_only","to":"edit","limit":"edit","reason":"It writes."}`), Approval: model.ApprovalSensitive})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveRequestAdvice(ctx, me, th.ID, model.RequestAdvice{ID: "adv_1", Turn: turn.Seq, TaskID: task.ID, RunID: "run_gone", Request: "req_1",
		Label: "Yes", Reason: "Only tests.", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	card := "/api/threads/" + th.ID + "/actions/" + act.ID

	var made struct{ Token string }
	if code, raw := ada.do(http.MethodPost, "/api/me/tokens", map[string]any{"name": "ci"}, &made); code != http.StatusCreated {
		t.Fatalf("token = %d %s", code, raw)
	}
	code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, base+card, acceptIt, bearer(made.Token))
	wantCode(t, "a personal API token", code, raw, http.StatusForbidden, "session_required")
	bob.wantRefused(http.MethodPost, card, acceptIt, http.StatusNotFound, "not_found")
	if got, err := st.GetTask(ctx, task.ID); err != nil || got.PermissionMode != "read_only" {
		t.Fatalf("mode = %q, %v", got.PermissionMode, err)
	}

	var view struct {
		Messages []struct{ Advice []model.RequestAdvice }
	}
	if code, raw := ada.do(http.MethodGet, "/api/threads/"+th.ID, nil, &view); code != http.StatusOK || len(view.Messages) == 0 {
		t.Fatalf("thread = %d %s", code, raw)
	}
	// Nothing shows that request now, so it never stands as open.
	if got := view.Messages[0].Advice; len(got) != 1 || got[0].Request != "req_1" || got[0].State != model.AdviceClosed {
		t.Fatalf("advice = %+v", got)
	}
}
