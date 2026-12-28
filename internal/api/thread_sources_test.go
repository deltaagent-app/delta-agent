package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Work sources go through the caller's membership on every request: a
// limited person attaches only projects they read, and a project they lose
// is dropped from the next turn and hidden in the turns before it.
func TestThreadSourcesFollowMembership(t *testing.T) {
	w := newMembershipWorld(t)
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "My week"}, http.StatusCreated, &th)
	path := "/api/threads/" + th.ID + "/sources"
	week := map[string]any{"preset": "last_7_days", "timezone": "Europe/Amsterdam"}
	body := func(projects ...string) map[string]any {
		return map[string]any{"projects": projects, "range": week}
	}

	// Borealis is not Bob's: refused, alone or beside Atlas.
	w.bob.wantRefused(http.MethodPut, path, body(w.borealis.ID), http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPut, path, body(w.atlas.ID, w.borealis.ID), http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPut, path, map[string]any{"projects": []string{w.atlas.ID}, "range": week, "owner": "ada"}, http.StatusBadRequest, "invalid_json")
	w.bob.wantRefused(http.MethodPut, path, map[string]any{"projects": []string{w.atlas.ID},
		"range": map[string]any{"preset": "custom", "from": "2026-12-01", "timezone": "Europe/Amsterdam"}}, http.StatusBadRequest, "invalid_input")
	// Only the owner; a viewer writes no thread.
	if code, _ := w.ada.do(http.MethodPut, path, body(w.atlas.ID), nil); code != http.StatusNotFound {
		t.Fatalf("admin on Bob's thread = %d", code)
	}
	var cyThread model.AgentThread
	if code, raw := w.cy.do(http.MethodPost, "/api/threads", map[string]string{"title": "Cy"}, &cyThread); code == http.StatusCreated {
		w.cy.wantRefused(http.MethodPut, "/api/threads/"+cyThread.ID+"/sources", body(w.atlas.ID), http.StatusForbidden, "role_forbidden")
	} else if code != http.StatusForbidden {
		t.Fatalf("viewer create = %d %s", code, raw)
	}

	var view model.ThreadSourcesView
	if code, raw := w.bob.do(http.MethodPut, path, body(w.atlas.ID), &view); code != http.StatusOK {
		t.Fatalf("select = %d %s", code, raw)
	}
	if len(view.Projects) != 1 || view.Projects[0].Name != "Atlas" || view.Projects[0].Access != model.SourceAccessOK || view.Window == nil {
		t.Fatalf("view %+v", view)
	}
	threadRequest(t, w.bob, "POST", "/"+th.ID+"/messages", map[string]string{"client_id": "1", "content": "What changed?"}, http.StatusOK, nil)
	var got model.AgentThreadView
	threadRequest(t, w.bob, "GET", "/"+th.ID, nil, http.StatusOK, &got)
	rec := got.Messages[0].Sources
	if got.Sources == nil || rec == nil || len(rec.Projects) != 1 || rec.Projects[0].Name != "Atlas" ||
		rec.Projects[0].Counts == nil || rec.Projects[0].Counts.IssuesOpened != 1 || len(rec.Projects[0].Cites) == 0 {
		t.Fatalf("first turn %+v / %+v", got.Sources, rec)
	}

	// Bob moves to Borealis: Atlas is gone from his view and his next turn.
	me := w.bob.status().User
	if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+me.ID, map[string]any{
		"all_projects": false, "projects": []map[string]any{{"project_id": w.borealis.ID, "role": "operator"}},
	}, nil); code != http.StatusOK {
		t.Fatalf("move Bob = %d %s", code, raw)
	}
	got = model.AgentThreadView{}
	code, raw := w.bob.do(http.MethodGet, "/api/threads/"+th.ID, nil, &got)
	if code != http.StatusOK {
		t.Fatalf("reopen = %d %s", code, raw)
	}
	if strings.Contains(string(raw), "Atlas") || strings.Contains(string(raw), w.issueIdentifier(w.atlasIssue)) {
		t.Fatalf("reopened thread still shows Atlas: %s", raw)
	}
	if p := got.Messages[0].Sources.Projects[0]; p.Access != model.SourceAccessNone || p.Counts != nil || p.Cites != nil {
		t.Fatalf("first turn after the move %+v", p)
	}
	if got.Sources.Projects[0].Access != model.SourceAccessNone || got.Sources.Projects[0].Name != "" {
		t.Fatalf("selection after the move %+v", got.Sources)
	}
	settled := func() {
		t.Helper()
		for range 400 {
			got = model.AgentThreadView{}
			threadRequest(t, w.bob, "GET", "/"+th.ID, nil, http.StatusOK, &got)
			if got.Messages[len(got.Messages)-1].State != model.TurnPending {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("turn did not settle")
	}
	settled()
	threadRequest(t, w.bob, "POST", "/"+th.ID+"/messages", map[string]string{"client_id": "2", "content": "And now?"}, http.StatusOK, nil)
	got = model.AgentThreadView{}
	threadRequest(t, w.bob, "GET", "/"+th.ID, nil, http.StatusOK, &got)
	last := got.Messages[len(got.Messages)-1]
	if last.Role != "user" {
		last = got.Messages[len(got.Messages)-2]
	}
	if last.Sources == nil || len(last.Sources.Projects) != 0 || len(last.Sources.Dropped) != 1 ||
		last.Sources.Dropped[0].Reason != model.SourceDroppedNoAccess || last.Sources.Dropped[0].Name != "" {
		t.Fatalf("second turn %+v", last.Sources)
	}
	// Clearing needs no access to what was selected.
	if code, raw := w.bob.do(http.MethodPut, path, map[string]any{"projects": []string{}}, &view); code != http.StatusOK || len(view.Projects) != 0 {
		t.Fatalf("clear = %d %s", code, raw)
	}
}
