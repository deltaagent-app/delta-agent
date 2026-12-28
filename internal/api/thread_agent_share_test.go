package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A shared agent over HTTP: what a member gets names no project they cannot
// open and gives no sign of more, only the owner changes the agent, neither
// reads the other's threads, and an agent that is gone makes the member's
// thread read-only.
func TestSharedThreadAgentOverHTTP(t *testing.T) {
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
	w.ada.wantRefused(http.MethodPost, path, map[string]any{"name": "Lead", "shared": true}, http.StatusBadRequest, "invalid_input")
	var agent model.ThreadAgent
	send(w.ada, http.MethodPost, path, map[string]any{
		"name": "Lead", "instructions": "Be brief.", "autonomy": "autopilot", "shared": true,
		"project_ids": []string{w.atlas.ID, w.borealis.ID},
	}, &agent)
	own := path + "/" + agent.ID
	if !agent.Shared || agent.Owner != "" || len(agent.Projects) != 2 {
		t.Fatalf("shared %+v", agent)
	}
	var hers model.AgentThread
	send(w.ada, http.MethodPost, "/api/threads", map[string]any{"title": "Hers", "agent_id": agent.ID}, &hers)

	// What Bob, who opens Atlas only, gets.
	clean := func(what, raw string) {
		t.Helper()
		if strings.Contains(raw, "Borealis") || strings.Contains(raw, w.borealis.ID) {
			t.Errorf("%s names the hidden project: %s", what, raw)
		}
	}
	list := func(p *person) (*model.ThreadAgent, string) {
		t.Helper()
		var out struct{ Agents []model.ThreadAgent }
		raw := send(p, http.MethodGet, path, nil, &out)
		if len(out.Agents) == 0 {
			return nil, raw
		}
		return &out.Agents[0], raw
	}
	seen, raw := list(w.bob)
	clean("the list", raw)
	if seen == nil || seen.Owner == "" || seen.Autonomy != model.AutonomyManage || len(seen.Projects) != 1 || seen.Threads != 0 {
		t.Fatalf("Bob's %+v", seen)
	}
	var fields struct{ Agents []map[string]json.RawMessage }
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	for key := range fields.Agents[0] {
		switch key {
		case "id", "name", "instructions", "instructions_version", "projects", "autonomy", "limits", "shared", "owner", "threads", "created_at", "updated_at":
		default:
			t.Errorf("a member is told %q", key)
		}
	}
	if own, _ := list(w.ada); own.Threads != 1 {
		t.Fatalf("Ada's %+v", own)
	}
	// A viewer reads it, and starts nothing.
	if cys, raw := list(w.cy); cys == nil {
		t.Fatalf("Cy's list %s", raw)
	}
	w.cy.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "ask", "instructions_version": 1}, http.StatusForbidden, "role_forbidden")

	for _, body := range []map[string]any{
		{"name": "Mine"}, {"instructions": "x"}, {"project_ids": []string{w.atlas.ID}}, {"project_ids": []string{}}, {"shared": false}, {"autonomy": "ask"},
	} {
		w.bob.wantRefused(http.MethodPatch, own, body, http.StatusNotFound, "not_found")
	}
	w.bob.wantRefused(http.MethodDelete, own, nil, http.StatusNotFound, "not_found")

	// His level is his own.
	level := func(body map[string]any) model.ThreadAgent {
		t.Helper()
		var a model.ThreadAgent
		clean("the level", send(w.bob, http.MethodPut, own+"/level", body, &a))
		return a
	}
	if a := level(map[string]any{"autonomy": "autopilot", "instructions_version": 1}); a.Autonomy != model.AutonomyAutopilot {
		t.Fatalf("chosen %+v", a)
	}
	// So are its limits; Ada's are not touched.
	limits := func(name string, n int64) map[string]any { return map[string]any{name: n} }
	if a := level(map[string]any{"limits": limits("tasks_before_asking", 7), "instructions_version": 1}); a.Limits.On(a.Autonomy).TasksBeforeAsking != 7 || a.Autonomy != model.AutonomyAutopilot {
		t.Fatalf("chosen %+v", a)
	}
	if a, _ := list(w.ada); a.Limits != (model.AgentLimits{}) {
		t.Fatalf("Ada's %+v", a)
	}
	for name, most := range map[string]int64{"tasks_before_asking": model.MaxTasksBeforeAsking, "tasks_per_day": model.MaxTasksPerDay,
		"turns_per_day": model.MaxTurnsPerDay, "kept_free_percent": model.MaxKeptFreePercent, "spend_per_day_cents": 1<<53 - 1} {
		for _, n := range []int64{-1, most + 1} {
			body := map[string]any{"limits": limits(name, n), "instructions_version": 1}
			w.bob.wantRefused(http.MethodPut, own+"/level", body, http.StatusBadRequest, "invalid_input")
			delete(body, "instructions_version")
			w.ada.wantRefused(http.MethodPatch, own, body, http.StatusBadRequest, "invalid_input")
			w.ada.wantRefused(http.MethodPatch, path+"/builtin", body, http.StatusBadRequest, "invalid_input")
		}
	}
	w.bob.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "ask", "instructions_version": 1, "shared": false}, http.StatusBadRequest, "invalid_json")
	w.ada.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "ask", "instructions_version": 1}, http.StatusBadRequest, "invalid_input")
	w.ada.wantRefused(http.MethodPut, path+"/tag_none/level", map[string]any{"instructions_version": 1}, http.StatusNotFound, "not_found")
	send(w.ada, http.MethodPatch, own, map[string]any{"instructions": "Be long."}, nil)
	if a, _ := list(w.bob); a.Autonomy != model.AutonomyManage || !a.InstructionsChanged || !a.AutopilotEnded {
		t.Fatalf("after new instructions %+v", a)
	}
	w.bob.wantRefused(http.MethodPut, own+"/level", map[string]any{"autonomy": "autopilot", "instructions_version": 1}, http.StatusConflict, "illegal_transition")

	var his model.AgentThread
	clean("the new thread", send(w.bob, http.MethodPost, "/api/threads", map[string]any{"title": "His", "agent_id": agent.ID}, &his))
	thread := "/api/threads/" + his.ID
	clean("the thread", send(w.bob, http.MethodGet, thread, nil, nil))
	// Linked or not, a project Bob cannot open gets the same answer.
	hidden := map[string]any{"project_id": w.borealis.ID, "proposals": []map[string]any{{"key": "k", "title": "T"}}}
	w.bob.wantRefused(http.MethodPost, thread+"/proposals", hidden, http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodGet, "/api/threads/"+hers.ID, nil, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodGet, thread, nil, http.StatusNotFound, "not_found")
	if a, _ := list(w.ada); a.Threads != 1 {
		t.Fatalf("Ada is told of Bob's thread: %+v", a)
	}

	send(w.ada, http.MethodDelete, own, nil, nil)
	w.ada.wantRefused(http.MethodGet, "/api/threads/"+hers.ID, nil, http.StatusNotFound, "not_found")
	var view model.AgentThreadView
	send(w.bob, http.MethodGet, thread, nil, &view)
	if view.AgentOff != model.AgentOffDeleted || view.AgentName != "Lead" || view.AgentID != agent.ID {
		t.Fatalf("after deleting the agent %+v", view.AgentThread)
	}
	for path, body := range map[string]map[string]any{
		"/messages":  {"client_id": "c", "content": "Hello"},
		"/proposals": {"project_id": w.atlas.ID, "proposals": []map[string]any{{"key": "k", "title": "T"}}},
		"/schedules": {"question": "Q", "output": "reply", "times": []string{"09:00"}, "weekdays": []string{"mon"}, "timezone": "UTC"},
	} {
		w.bob.wantRefused(http.MethodPost, thread+path, body, http.StatusForbidden, "agent_unavailable")
	}
	send(w.bob, http.MethodDelete, thread, nil, nil)
}
