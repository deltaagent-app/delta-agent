package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// A person's timezone decides Insights weeks and Work sources days: their
// own choice, else the zone their browser sends, else each feature's own
// default. Only they set it.
func TestPersonTimezone(t *testing.T) {
	w := newMembershipWorld(t)
	insights := "/api/projects/" + w.atlas.ID + "/insights?weeks=2"
	zoneOf := func(p *person, path string) string {
		t.Helper()
		var got model.ProjectInsights
		if code, raw := p.do(http.MethodGet, path, nil, &got); code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, code, raw)
		}
		if got.Timezone == "" || got.TimezoneName == "" {
			t.Fatalf("insights without a zone: %+v", got)
		}
		return got.TimezoneName
	}
	me := func(p *person) model.User {
		t.Helper()
		var u model.User
		if code, raw := p.do(http.MethodGet, "/api/me", nil, &u); code != http.StatusOK {
			t.Fatalf("GET /api/me = %d %s", code, raw)
		}
		return u
	}

	// No zone of their own: the browser's, and a zone the host does not
	// know counts as none.
	if u := me(w.bob); u.Timezone != "" {
		t.Fatalf("new account has zone %q", u.Timezone)
	}
	w.bob.zone = "Asia/Tokyo"
	if got := zoneOf(w.bob, insights); got != "Asia/Tokyo" {
		t.Fatalf("browser zone: insights in %q", got)
	}
	w.bob.zone = "Mars/Olympus"
	if got := zoneOf(w.bob, insights); got == "Mars/Olympus" {
		t.Fatalf("unknown browser zone used")
	}

	// Only real zones are stored, and only by the person themselves.
	w.bob.wantRefused(http.MethodPatch, "/api/me", map[string]any{"timezone": "Mars/Olympus"}, http.StatusBadRequest, "invalid_input")
	w.bob.wantRefused(http.MethodPatch, "/api/me", map[string]any{"timezone": "Local"}, http.StatusBadRequest, "invalid_input")
	var u model.User
	if code, raw := w.bob.do(http.MethodPatch, "/api/me", map[string]any{"timezone": " Pacific/Auckland "}, &u); code != http.StatusOK || u.Timezone != "Pacific/Auckland" {
		t.Fatalf("set zone = %d %s", code, raw)
	}
	bobID := u.ID
	w.ada.do(http.MethodPatch, "/api/users/"+bobID, map[string]any{"timezone": "UTC"}, nil)
	if got := me(w.bob).Timezone; got != "Pacific/Auckland" {
		t.Fatalf("an admin changed Bob's zone to %q", got)
	}

	// Their own zone wins over the browser's, in both places.
	w.bob.zone = "Asia/Tokyo"
	if got := zoneOf(w.bob, insights); got != "Pacific/Auckland" {
		t.Fatalf("own zone: insights in %q", got)
	}
	w.ada.zone = "Asia/Tokyo"
	var cross model.CrossProjectInsights
	if code, raw := w.ada.do(http.MethodGet, "/api/projects/insights?weeks=2", nil, &cross); code != http.StatusOK || cross.TimezoneName != "Asia/Tokyo" {
		t.Fatalf("cross-project insights = %d %s", code, raw)
	}

	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "My week"}, http.StatusCreated, &th)
	var view model.ThreadSourcesView
	saved := map[string]any{"projects": []string{w.atlas.ID}, "range": map[string]any{"preset": "this_week", "timezone": "Europe/Amsterdam"}}
	if code, raw := w.bob.do(http.MethodPut, "/api/threads/"+th.ID+"/sources", saved, &view); code != http.StatusOK ||
		view.Range.Timezone != "Europe/Amsterdam" || view.Window == nil || view.Window.Timezone != "Pacific/Auckland" {
		t.Fatalf("select = %d %s", code, raw)
	}
	threadRequest(t, w.bob, "POST", "/"+th.ID+"/messages", map[string]string{"client_id": "1", "content": "What changed?"}, http.StatusOK, nil)
	var got model.AgentThreadView
	threadRequest(t, w.bob, "GET", "/"+th.ID, nil, http.StatusOK, &got)
	if rec := got.Messages[0].Sources; rec == nil || rec.Window.Timezone != "Pacific/Auckland" {
		t.Fatalf("turn window %+v", rec)
	}

	// Cleared: the browser's zone again, and without one the selection's own.
	var cleared model.User
	if code, raw := w.bob.do(http.MethodPatch, "/api/me", map[string]any{"timezone": ""}, &cleared); code != http.StatusOK || cleared.Timezone != "" {
		t.Fatalf("clear zone = %d %s", code, raw)
	}
	threadRequest(t, w.bob, "GET", "/"+th.ID, nil, http.StatusOK, &got)
	if got.Sources == nil || got.Sources.Window.Timezone != "Asia/Tokyo" {
		t.Fatalf("browser zone window %+v", got.Sources)
	}
	w.bob.zone = ""
	threadRequest(t, w.bob, "GET", "/"+th.ID, nil, http.StatusOK, &got)
	if got.Sources == nil || got.Sources.Window.Timezone != "Europe/Amsterdam" {
		t.Fatalf("saved zone window %+v", got.Sources)
	}
}
