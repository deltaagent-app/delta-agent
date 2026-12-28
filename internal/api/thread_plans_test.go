package api

import (
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A plan over HTTP: its owner edits, approves and stops it; nobody else reads
// or changes it, and no agent's credential.
func TestThreadPlansOverHTTP(t *testing.T) {
	w := newMembershipWorld(t)
	ctx, me := t.Context(), w.bob.status().User.ID
	agentCredential := w.atlasAgent(t)
	send := func(p *person, method, path string, body, out any) string {
		t.Helper()
		code, raw := p.do(method, path, body, out)
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, code, raw)
		}
		return string(raw)
	}
	var agent model.ThreadAgent
	send(w.bob, http.MethodPost, "/api/thread-agents", map[string]any{"name": "Lead", "project_ids": []string{w.atlas.ID}}, &agent)
	var th model.AgentThread
	send(w.bob, http.MethodPost, "/api/threads", map[string]any{"title": "Plans", "agent_id": agent.ID}, &th)
	thread := "/api/threads/" + th.ID
	draft := func(project string) string {
		t.Helper()
		turn, _, err := w.st.StartThreadTurn(ctx, me, th.ID, "c "+project, "Plan it", 0)
		if err != nil {
			t.Fatal(err)
		}
		plan, _, err := w.st.DraftPlan(ctx, me, th.ID, "key "+turn.ClientID, model.AgentPlan{Turn: turn.Seq, ProjectID: project, Parent: model.PlanIssue{Title: "planneedle"},
			Items: []model.PlanItem{{ID: "one", PlanIssue: model.PlanIssue{Title: "One"}, Difficulty: model.DifficultySmall}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := w.st.FinishThreadTurn(ctx, me, th.ID, turn.Seq, model.TurnCompleted, "Drafted."); err != nil {
			t.Fatal(err)
		}
		return plan.ID
	}
	at := thread + "/plans/" + draft(w.atlas.ID)
	shown := func() model.AgentPlan {
		t.Helper()
		var v model.AgentThreadView
		send(w.bob, http.MethodGet, thread, nil, &v)
		var plans []model.AgentPlan
		for _, m := range v.Messages {
			plans = append(plans, m.Plans...)
		}
		if len(plans) == 0 {
			t.Fatal("the thread shows no plan")
		}
		return plans[len(plans)-1]
	}
	if p := shown(); p.State != model.PlanDraft || p.Parent.Title != "planneedle" || p.Project.Name != w.atlas.Name {
		t.Fatalf("the draft %+v", p)
	}

	item := func(id string, waits ...string) map[string]any {
		return map[string]any{"id": id, "title": "Do " + id, "difficulty": "normal", "blocked_by": waits}
	}
	edit := func(revision int, items ...map[string]any) map[string]any {
		return map[string]any{"revision": revision, "parent": map[string]any{"title": "planneedle"}, "items": items}
	}
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "", edit(1, item("one"))}, {http.MethodPost, "/approve", map[string]any{"revision": 1}},
		{http.MethodPost, "/starts", map[string]any{"on": true}}, {http.MethodDelete, "", nil},
	} {
		w.ada.wantRefused(r.method, at+r.path, r.body, http.StatusNotFound, "not_found")
		w.cy.wantRefused(r.method, at+r.path, r.body, http.StatusForbidden, "role_forbidden")
		agentCredential.wantRefused(r.method, at+r.path, r.body, http.StatusForbidden, "human_gate")
	}
	w.ada.wantRefused(http.MethodGet, thread, nil, http.StatusNotFound, "not_found")

	// Items that wait for each other are refused in words.
	code, raw := w.bob.do(http.MethodPut, at, edit(1, item("one", "two"), item("two", "one")), nil)
	if e := decodeErr(t, raw); code != http.StatusBadRequest || e.Error.Code != "invalid_input" || !strings.Contains(e.Error.Message, `"Do one" waits for "Do two"`) {
		t.Fatalf("a circle: %d %s", code, raw)
	}
	w.bob.wantRefused(http.MethodPut, at, map[string]any{"revision": 1, "state": "created"}, http.StatusBadRequest, "invalid_json")
	var plan model.AgentPlan
	if send(w.bob, http.MethodPut, at, edit(1, item("one", "two"), item("two")), &plan); plan.Revision != 2 || !plan.Edited || len(plan.Items) != 2 {
		t.Fatalf("edited %+v", plan)
	}
	w.bob.wantRefused(http.MethodPut, at, edit(1, item("one")), http.StatusConflict, "plan_stale")
	w.bob.wantRefused(http.MethodPost, at+"/approve", map[string]any{"revision": 1}, http.StatusConflict, "plan_stale")
	w.bob.wantRefused(http.MethodPost, at+"/starts", map[string]any{"on": true}, http.StatusConflict, "plan_state")
	w.bob.wantRefused(http.MethodPost, at+"/starts", map[string]any{}, http.StatusBadRequest, "invalid_input")

	for range 2 {
		plan = model.AgentPlan{}
		if send(w.bob, http.MethodPost, at+"/approve", map[string]any{"revision": 2}, &plan); plan.State != model.PlanCreated || plan.Starts != "" {
			t.Fatalf("approved %+v", plan)
		}
	}
	var made struct{ Issues []model.Issue }
	send(w.bob, http.MethodGet, "/api/issues?project_id="+w.atlas.ID+"&q=Do+", nil, &made)
	if len(made.Issues) != 2 {
		t.Fatalf("issues %+v", made.Issues)
	}
	if p := shown(); p.Items[0].Issue == nil || p.Items[0].Issue.Title != "Do one" {
		t.Fatalf("the created plan %+v", p)
	}
	w.bob.wantRefused(http.MethodDelete, at, nil, http.StatusConflict, "plan_state")
	w.bob.wantRefused(http.MethodPut, at, edit(2, item("one")), http.StatusConflict, "plan_state")
	plan = model.AgentPlan{}
	if send(w.bob, http.MethodPost, at+"/starts", map[string]any{"on": false}, &plan); plan.Starts == model.PlanStartsOn {
		t.Fatalf("stopped %+v", plan)
	}

	// Of a plan in a project Bob does not reach, he gets no text.
	other := draft(w.borealis.ID)
	var view model.AgentThreadView
	raw2 := send(w.bob, http.MethodGet, thread, nil, &view)
	if p := shown(); p.ID != other || p.Project == nil || p.Project.Name != "" || strings.Count(raw2, "planneedle") != 2 {
		t.Fatalf("out of reach: %s", raw2)
	}
	w.bob.wantRefused(http.MethodPost, thread+"/plans/"+other+"/approve", map[string]any{"revision": 1}, http.StatusForbidden, "role_forbidden")
	// He can still throw it away.
	send(w.bob, http.MethodDelete, thread+"/plans/"+other, nil, nil)
	w.bob.wantRefused(http.MethodDelete, thread+"/plans/"+other, nil, http.StatusNotFound, "not_found")
}
