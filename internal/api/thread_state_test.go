package api

import (
	"fmt"
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// The list says what each thread waits for, on every device of its owner, and
// a reply nobody answered can be marked as handled.
func TestThreadStateContract(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _, st := newPhase4Server(t, Options{}, nil)
	p, other := newPerson(t, srv.URL), newPerson(t, srv.URL)
	var ids []string
	for i := range 3 {
		var th model.AgentThread
		threadRequest(t, p, "POST", "", map[string]string{"title": fmt.Sprint("Thread ", i)}, 201, &th)
		if th.State != "" && th.State != model.ThreadRecent || th.LastActivityAt.IsZero() {
			t.Fatalf("new: %+v", th)
		}
		ids = append(ids, th.ID)
	}
	if _, _, err := st.StartThreadTurn(t.Context(), model.ActorOperator, ids[0], "a", "Paint it", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishThreadTurn(t.Context(), model.ActorOperator, ids[0], 1, "completed", "Which colour?\n\n- Red\n- Blue"); err != nil {
		t.Fatal(err)
	}
	var list model.ThreadList
	threadRequest(t, p, "GET", "?limit=1", nil, 200, &list)
	if len(list.Threads) != 2 || list.Threads[0].ID != ids[0] || list.Threads[0].State != model.ThreadNeedsYou || list.NextCursor == "" ||
		list.NeedsYou.Total != 1 || list.NeedsYou.Agents["builtin"] != 1 {
		t.Fatalf("%+v", list)
	}
	needs := list.Threads[0].NeedsYou
	if needs.Reason != model.NeedsReply || needs.Count != 1 || needs.Handle == "" {
		t.Fatalf("%+v", needs)
	}
	next := list.NextCursor
	list = model.ThreadList{}
	threadRequest(t, p, "GET", "?limit=1&cursor="+next, nil, 200, &list)
	if len(list.Threads) != 1 || list.NextCursor != "" || list.NeedsYou.Total != 1 {
		t.Fatalf("second page: %+v", list)
	}
	list = model.ThreadList{}
	threadRequest(t, p, "GET", "?agent=tag_none", nil, 200, &list)
	if list.Threads == nil || len(list.Threads) != 0 || list.NeedsYou.OtherAgents != 1 {
		t.Fatalf("filtered: %+v", list)
	}
	for _, bad := range []string{"?limit=0", "?limit=201", "?limit=x", "?cursor=x", "?archived=maybe"} {
		threadRequest(t, p, "GET", bad, nil, 400, nil)
	}

	path := "/" + ids[0] + "/handled"
	threadRequest(t, p, "POST", path, map[string]string{}, 400, nil)
	threadRequest(t, p, "POST", path, map[string]string{"handle": "reply:99"}, 409, nil)
	threadRequest(t, p, "POST", "/thr_none/handled", map[string]string{"handle": needs.Handle}, 404, nil)
	for range 2 { // repeating it is safe
		var th model.AgentThread
		threadRequest(t, p, "POST", path, map[string]string{"handle": needs.Handle}, 200, &th)
		if th.State != model.ThreadRecent || th.NeedsYou != nil {
			t.Fatalf("handled: %+v", th)
		}
	}
	list = model.ThreadList{}
	threadRequest(t, other, "GET", "", nil, 200, &list)
	if list.NeedsYou.Total != 0 || list.NeedsYou.Agents == nil {
		t.Fatalf("on another device: %+v", list.NeedsYou)
	}
}

// Read state is the same on every device of the owner.
func TestThreadReadContract(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _, st := newPhase4Server(t, Options{}, nil)
	p, other := newPerson(t, srv.URL), newPerson(t, srv.URL)
	var th model.AgentThread
	threadRequest(t, p, "POST", "", map[string]string{"title": "Colours"}, 201, &th)
	if th.Unread {
		t.Fatalf("new: %+v", th)
	}
	if _, _, err := st.StartThreadTurn(t.Context(), model.ActorOperator, th.ID, "a", "Paint it", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishThreadTurn(t.Context(), model.ActorOperator, th.ID, 1, "completed", "Which colour?"); err != nil {
		t.Fatal(err)
	}
	unread := func(want bool) {
		t.Helper()
		var list model.ThreadList
		threadRequest(t, other, "GET", "", nil, 200, &list)
		if len(list.Threads) != 1 || list.Threads[0].Unread != want {
			t.Fatalf("on another device: %+v, want unread %v", list.Threads, want)
		}
	}
	unread(true)
	read, mark := "/"+th.ID+"/read", "/"+th.ID+"/unread"
	threadRequest(t, p, "POST", read, map[string]any{"seq": -1}, 400, nil)
	threadRequest(t, p, "POST", "/thr_none/read", map[string]any{"seq": 2}, 404, nil)
	threadRequest(t, p, "POST", "/thr_none/unread", nil, 404, nil)
	var got model.AgentThread
	threadRequest(t, p, "POST", read, map[string]any{"seq": 2, "opened": true}, 200, &got)
	if got.Unread || got.State == "" {
		t.Fatalf("read: %+v", got)
	}
	unread(false)
	threadRequest(t, p, "POST", mark, nil, 200, &got)
	if !got.Unread {
		t.Fatalf("marked: %+v", got)
	}
	unread(true)
}

func TestThreadStateIsForItsOwner(t *testing.T) {
	w := newMembershipWorld(t)
	var th model.AgentThread
	if code, raw := w.bob.do(http.MethodPost, "/api/threads", map[string]string{"title": "Mine"}, &th); code != http.StatusCreated {
		t.Fatalf("%d %s", code, raw)
	}
	path, body := "/api/threads/"+th.ID+"/handled", map[string]string{"handle": "reply:2"}
	w.ada.wantRefused(http.MethodPost, path, body, http.StatusNotFound, "not_found")
	w.cy.wantRefused(http.MethodPost, path, body, http.StatusForbidden, "role_forbidden")
	agent := w.atlasAgent(t)
	agent.wantRefused(http.MethodGet, "/api/threads", nil, http.StatusForbidden, "human_gate")
	agent.wantRefused(http.MethodPost, path, body, http.StatusForbidden, "human_gate")
	for _, action := range []string{"/read", "/unread"} {
		path := "/api/threads/" + th.ID + action
		w.ada.wantRefused(http.MethodPost, path, map[string]any{"seq": 0}, http.StatusNotFound, "not_found")
		w.cy.wantRefused(http.MethodPost, path, map[string]any{"seq": 0}, http.StatusForbidden, "role_forbidden")
		agent.wantRefused(http.MethodPost, path, map[string]any{"seq": 0}, http.StatusForbidden, "human_gate")
	}
}
