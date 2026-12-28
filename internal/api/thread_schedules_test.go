package api

import (
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A schedule is its owner's alone, as its thread: another person, an admin
// and a run token reach nothing of it, and it goes with the thread.
func TestThreadSchedulesOwnerOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // no sign-in: a run fails at once
	w := newMembershipWorld(t)
	agent := w.atlasAgent(t)
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Weekly"}, http.StatusCreated, &th)
	path := "/" + th.ID + "/schedules"
	weekly := map[string]any{"question": "What waits on me? marigold", "weekdays": []string{"mon"}, "times": []string{"09:00"}, "timezone": "Europe/Amsterdam"}

	var s model.AgentSchedule
	threadRequest(t, w.bob, "POST", path, weekly, http.StatusCreated, &s)
	if !strings.HasPrefix(s.ID, "ags_") || s.ThreadID != th.ID || s.ThreadTitle != "Weekly" || s.Output != model.AgentScheduleReport || !s.Enabled || s.NextRunAt.IsZero() {
		t.Fatalf("created: %+v", s)
	}
	one := path + "/" + s.ID
	for _, bad := range []map[string]any{
		{"question": "x", "times": []string{"25:00"}}, {"question": "", "times": []string{"09:00"}},
		{"question": "x", "times": []string{"09:00"}, "owner": "ada"}, {"question": "x", "times": []string{"09:00"}, "next_run_at": "2026-01-01T00:00:00Z"},
	} {
		threadRequest(t, w.bob, "POST", path, bad, http.StatusBadRequest, nil)
	}
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{"GET", path, nil}, {"POST", path, weekly}, {"PATCH", one, map[string]bool{"enabled": false}},
		{"POST", one + "/run", nil}, {"DELETE", one, nil},
	} {
		threadRequest(t, w.ada, r.method, r.path, r.body, http.StatusNotFound, nil)
		agent.wantRefused(r.method, "/api/threads"+r.path, r.body, http.StatusForbidden, "human_gate")
	}
	agent.wantRefused("GET", "/api/threads/schedules", nil, http.StatusForbidden, "human_gate")
	threadRequest(t, w.cy, "POST", path, weekly, http.StatusForbidden, nil)
	var list struct{ Schedules []model.AgentSchedule }
	threadRequest(t, w.ada, "GET", "/schedules", nil, http.StatusOK, &list)
	if list.Schedules == nil || len(list.Schedules) != 0 {
		t.Fatalf("an admin's own list: %+v", list.Schedules)
	}
	threadRequest(t, w.bob, "GET", "/schedules", nil, http.StatusOK, &list)
	if len(list.Schedules) != 1 || list.Schedules[0].ID != s.ID {
		t.Fatalf("bob's list: %+v", list.Schedules)
	}

	// Paused, a change keeps the rest, and Run now marks its turn.
	var changed model.AgentSchedule
	threadRequest(t, w.bob, "PATCH", one, map[string]any{"enabled": false, "output": "reply"}, http.StatusOK, &changed)
	if changed.Enabled || changed.Stopped || changed.Output != model.AgentScheduleReply || changed.Question != s.Question || !changed.NextRunAt.Equal(s.NextRunAt) {
		t.Fatalf("changed: %+v", changed)
	}
	threadRequest(t, w.bob, "POST", one+"/run", nil, http.StatusOK, &changed)
	if changed.LastRun == nil || changed.LastRun.Turn != 1 {
		t.Fatalf("run: %+v", changed.LastRun)
	}
	var view model.AgentThreadView
	threadRequest(t, w.bob, "GET", "/"+th.ID, nil, http.StatusOK, &view)
	if len(view.Messages) == 0 || view.Messages[0].Schedule == nil || view.Messages[0].Schedule.ScheduleID != s.ID {
		t.Fatalf("the turn carries no mark: %+v", view.Messages)
	}

	threadRequest(t, w.bob, "DELETE", one, nil, http.StatusOK, nil)
	threadRequest(t, w.bob, "DELETE", one, nil, http.StatusNotFound, nil)
	threadRequest(t, w.bob, "POST", path, weekly, http.StatusCreated, nil)
	threadRequest(t, w.bob, "DELETE", "/"+th.ID, nil, http.StatusOK, nil)
	list.Schedules = nil
	threadRequest(t, w.bob, "GET", "/schedules", nil, http.StatusOK, &list)
	if len(list.Schedules) != 0 {
		t.Fatalf("the deleted thread kept its schedule: %+v", list.Schedules)
	}
}
