package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A script with an API token cannot approve recurring work that an agent
// proposed; the person can, signed in. What the token makes itself, directly
// in Work, is its owner's own doing and stays possible.
func TestAnAutomationCardNeedsASession(t *testing.T) {
	base, ada, _, _, st := teamServerStore(t)
	ctx, me := t.Context(), ada.status().User.ID
	var project model.Project
	if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("project = %d %s", code, raw)
	}
	var made struct{ Token string }
	if code, raw := ada.do(http.MethodPost, "/api/me/tokens", map[string]any{"name": "ci"}, &made); code != http.StatusCreated {
		t.Fatalf("token = %d %s", code, raw)
	}
	withToken := func(path string, body any) (int, []byte) {
		t.Helper()
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, base+path, body, bearer(made.Token))
		return code, raw
	}
	enabled := func(id string) bool {
		t.Helper()
		sched, err := st.GetSchedule(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return sched.Enabled
	}

	// Directly, with the token: as before.
	code, raw := withToken("/api/schedules?project_id="+project.ID, map[string]any{"name": "Nightly", "prompt": "Run the audit.", "kind": "interval", "interval_minutes": 60, "enabled": false})
	wantCode(t, "create a schedule with a token", code, raw, http.StatusCreated, "")
	all, err := st.ListSchedules(ctx, project.ID)
	if err != nil || len(all) != 1 {
		t.Fatalf("schedules = %+v, %v", all, err)
	}
	sched := all[0].ID
	code, raw = withToken("/api/schedules/"+sched+"/resume", nil)
	wantCode(t, "resume with a token", code, raw, http.StatusOK, "")
	code, raw = withToken("/api/schedules/"+sched+"/pause", nil)
	wantCode(t, "pause with a token", code, raw, http.StatusOK, "")

	// The same, proposed by an agent.
	var th model.AgentThread
	if code, raw := ada.do(http.MethodPost, "/api/threads", map[string]any{"title": "T"}, &th); code != http.StatusCreated {
		t.Fatalf("thread = %d %s", code, raw)
	}
	turn, _, err := st.StartThreadTurn(ctx, me, th.ID, "c", "Switch it on", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := st.AddAgentAction(ctx, me, th.ID, "k", model.AgentAction{Turn: turn.Seq, Name: "resume_automation", Title: "Nightly", ProjectID: project.ID, TargetID: sched,
		Input: []byte(`{"project_id":"` + project.ID + `","id":"` + sched + `"}`), Approval: model.ApprovalAutomation})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishThreadTurn(ctx, me, th.ID, turn.Seq, model.TurnCompleted, "Done."); err != nil {
		t.Fatal(err)
	}
	card := "/api/threads/" + th.ID + "/actions/" + act.ID
	code, raw = withToken(card, acceptIt)
	wantCode(t, "a personal API token", code, raw, http.StatusForbidden, "session_required")
	if enabled(sched) {
		t.Fatal("resumed with a token")
	}
	// The card carries no facts yet, so the first answer renews it with them.
	var got model.AgentAction
	for range 2 {
		if code, raw := ada.do(http.MethodPost, card, acceptIt, &got); code != http.StatusOK {
			t.Fatalf("accept = %d %s", code, raw)
		}
	}
	if got.State != model.ActionDone || !enabled(sched) {
		t.Fatalf("accepted: %+v", got)
	}
}
