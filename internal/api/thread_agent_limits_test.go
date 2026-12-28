package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Limits, the pause, the log and putting back over HTTP: each person's own,
// and never for an agent's credential.
func TestAgentLimitsAndActivityOverHTTP(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/thread-agents"
	send := func(p *person, method, path string, body map[string]any, out any) string {
		t.Helper()
		code, raw := p.do(method, path, body, out)
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
		return string(raw)
	}
	var agent model.ThreadAgent
	send(w.ada, http.MethodPost, path, map[string]any{"name": "Lead", "shared": true, "project_ids": []string{w.atlas.ID, w.borealis.ID},
		"limits": map[string]any{"tasks_per_day": 0}}, &agent)
	own := path + "/" + agent.ID
	var his model.AgentThread
	send(w.bob, http.MethodPost, "/api/threads", map[string]any{"title": "His", "agent_id": agent.ID}, &his)
	var list struct {
		Agents   []model.ThreadAgent
		Builtin  model.BuiltinAgent
		Defaults map[model.Autonomy]model.AgentLimitValues `json:"limit_defaults"`
	}
	raw := send(w.bob, http.MethodGet, path, nil, &list)
	if len(list.Defaults) != 3 || list.Defaults[model.AutonomyAutopilot] != model.DefaultAgentLimits(model.AutonomyAutopilot) || !strings.Contains(raw, `"limits":{}`) {
		t.Fatalf("the list %s", raw)
	}

	// Paused for the one who asked.
	for _, body := range []map[string]any{{}, {"paused": "yes"}, {"paused": true, "for": "ada"}} {
		if code, raw := w.bob.do(http.MethodPut, own+"/pause", body, nil); code != http.StatusBadRequest {
			t.Errorf("%v = %d %s", body, code, raw)
		}
	}
	w.bob.wantRefused(http.MethodPut, path+"/tag_none/pause", map[string]any{"paused": true}, http.StatusNotFound, "not_found")
	w.cy.wantRefused(http.MethodPut, path+"/builtin/pause", map[string]any{"paused": true}, http.StatusForbidden, "role_forbidden")
	send(w.bob, http.MethodPut, own+"/pause", map[string]any{"paused": true}, nil)
	send(w.bob, http.MethodPut, path+"/builtin/pause", map[string]any{"paused": true}, nil)
	send(w.bob, http.MethodGet, path, nil, &list)
	if !list.Agents[0].Paused || !list.Builtin.Paused {
		t.Fatalf("Bob's %+v", list)
	}
	if raw := send(w.ada, http.MethodGet, path, nil, nil); strings.Contains(raw, "paused") {
		t.Fatalf("Ada is told %s", raw)
	}

	// A card that waits is not accepted meanwhile.
	acts := func(name, project, target, approval string) model.AgentAction {
		t.Helper()
		ctx, me := t.Context(), w.bob.status().User.ID
		turn, _, err := w.st.StartThreadTurn(ctx, me, his.ID, "c "+name, "Why "+name, 0)
		if err != nil {
			t.Fatal(err)
		}
		act, _, err := w.st.AddAgentAction(ctx, me, his.ID, "k "+name, model.AgentAction{Turn: turn.Seq, Name: name, Title: "Title of " + name,
			Input: []byte(`{"title":"After"}`), ProjectID: project, TargetID: target, Approval: approval, Limit: approval})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := w.st.FinishThreadTurn(ctx, me, his.ID, turn.Seq, model.TurnCompleted, "Done."); err != nil {
			t.Fatal(err)
		}
		return act
	}
	if err := w.st.PauseAgent(t.Context(), w.bob.status().User.ID, agent.ID, false); err != nil {
		t.Fatal(err)
	}
	card := acts("start_task", w.atlas.ID, "", model.ApprovalTasksToday)
	send(w.bob, http.MethodPut, own+"/pause", map[string]any{"paused": true}, nil)
	at := "/api/threads/" + his.ID + "/actions/"
	w.bob.wantRefused(http.MethodPost, at+card.ID, map[string]any{"decision": "accept"}, http.StatusConflict, "agent_paused")
	send(w.bob, http.MethodPut, own+"/pause", map[string]any{"paused": false}, nil)
	// The person's options are read, and hold no permission mode.
	for _, options := range []any{map[string]any{"permission_mode": "full"}, []string{"rubric"}, map[string]any{"skills": "one"}} {
		w.bob.wantRefused(http.MethodPost, at+card.ID, map[string]any{"decision": "accept", "options": options}, http.StatusBadRequest, "invalid_input")
	}

	// The log is Bob's, its filter holds, and Ada's is empty.
	issue := w.atlasIssue["id"].(string)
	edit := acts("update_issue", w.atlas.ID, issue, "")
	made, err := w.st.GetIssue(t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	next, was := *made, made.Title
	next.Title = "After"
	if err := w.st.MakeIssueChange(t.Context(), w.bob.status().User.ID, his.ID, edit.ID, store.IssueChange{Issues: []model.Issue{next}, Events: []model.TimelineEvent{
		{IssueID: issue, Type: "issue.updated", CreatedAt: time.Now(), Payload: map[string]any{"fields": []string{"title"}, "was": map[string]any{"title": was}}}}}); err != nil {
		t.Fatal(err)
	}
	var log model.AgentActivity
	send(w.bob, http.MethodGet, own+"/activity", nil, &log)
	if len(log.Entries) != 2 || log.Entries[0].Why != "Why update_issue" || !log.Entries[0].CanUndo || log.Entries[1].Limit != model.ApprovalTasksToday || len(log.Projects) != 1 {
		t.Fatalf("Bob's log %+v", log)
	}
	send(w.bob, http.MethodGet, own+"/activity?limit=1&project="+w.atlas.ID, nil, &log)
	if len(log.Entries) != 1 || log.Next == "" {
		t.Fatalf("a page %+v", log)
	}
	for _, q := range []string{"limit=0", "limit=x", "limit=101", "before=x"} {
		w.bob.wantRefused(http.MethodGet, own+"/activity?"+q, nil, http.StatusBadRequest, "invalid_input")
	}
	w.bob.wantRefused(http.MethodGet, own+"/activity?project="+w.borealis.ID, nil, http.StatusNotFound, "not_found")
	w.bob.wantRefused(http.MethodGet, path+"/tag_none/activity", nil, http.StatusNotFound, "not_found")
	if raw := send(w.ada, http.MethodGet, own+"/activity", nil, nil); !strings.Contains(raw, `"entries":[]`) || strings.Contains(raw, "Title of") {
		t.Fatalf("Ada reads %s", raw)
	}

	// Only Bob puts it back, once.
	w.ada.wantRefused(http.MethodPost, at+edit.ID+"/undo", nil, http.StatusNotFound, "not_found")
	w.bob.wantRefused(http.MethodPost, at+card.ID+"/undo", nil, http.StatusConflict, "illegal_transition")
	for range 2 {
		var act model.AgentAction
		if send(w.bob, http.MethodPost, at+edit.ID+"/undo", nil, &act); act.UndoneAt == nil || act.CanUndo {
			t.Fatalf("put back %+v", act)
		}
	}
	if now, err := w.st.GetIssue(t.Context(), issue); err != nil || now.Title != was {
		t.Fatalf("the issue %+v, %v", now, err)
	}
}

// An agent's credential reaches none of it: not the limits, not the pause, not
// the log.
func TestAgentCredentialCannotTouchItsLimits(t *testing.T) {
	agent := newMembershipWorld(t).atlasAgent(t)
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/thread-agents"}, {http.MethodPost, "/api/thread-agents"}, {http.MethodPatch, "/api/thread-agents/builtin"},
		{http.MethodPatch, "/api/thread-agents/tag_1"}, {http.MethodPut, "/api/thread-agents/tag_1/level"}, {http.MethodPut, "/api/thread-agents/builtin/pause"},
		{http.MethodGet, "/api/thread-agents/builtin/activity"}, {http.MethodPost, "/api/threads/thr_1/actions/act_1"},
		{http.MethodPost, "/api/threads/thr_1/actions/act_1/undo"},
	} {
		agent.wantRefused(r.method, r.path, map[string]any{"limits": map[string]any{"tasks_per_day": 500, "turns_unlimited": true}, "paused": false}, http.StatusForbidden, "human_gate")
	}
}
