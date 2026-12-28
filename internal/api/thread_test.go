package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

func threadRequest(t *testing.T, p *person, method, path string, body any, status int, out any) {
	t.Helper()
	if got, raw := p.do(method, "/api/threads"+path, body, out); got != status {
		t.Fatalf("%s %s: %d %s, want %d", method, path, got, raw, status)
	}
}

func TestThreadLocalOperator(t *testing.T) {
	srv, _, st := newPhase4Server(t, Options{}, nil)
	p := newPerson(t, srv.URL)
	other := newPerson(t, srv.URL)
	var th model.AgentThread
	threadRequest(t, p, "POST", "", map[string]string{"title": "  First  "}, 201, &th)
	if th.Title != "First" || th.Research {
		t.Fatalf("defaults: %+v", th)
	}
	path := "/" + th.ID
	start := map[string]string{"client_id": "a", "content": "Private needle"}
	// Seed a completed exchange and an orphaned opener. Clients can only
	// stop a turn, never supply an assistant message.
	if _, _, err := st.StartThreadTurn(t.Context(), model.ActorOperator, th.ID, "a", start["content"], 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishThreadTurn(t.Context(), model.ActorOperator, th.ID, 1, "completed", "answer"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.StartThreadTurn(t.Context(), model.ActorOperator, th.ID, "b", "next", 0); err != nil {
		t.Fatal(err)
	}
	threadRequest(t, other, "POST", path+"/messages", start, 200, nil)
	threadRequest(t, p, "POST", path+"/messages", map[string]string{"client_id": "a", "content": "different"}, 409, nil)
	threadRequest(t, p, "PUT", path+"/turns/3", map[string]string{"state": "completed", "content": "forged"}, 400, nil)
	stop := map[string]string{"state": "cancelled"}
	threadRequest(t, p, "PUT", path+"/turns/1", stop, 409, nil)
	threadRequest(t, p, "PUT", path+"/turns/2", stop, 404, nil)
	threadRequest(t, p, "PATCH", path, map[string]any{"archived": true, "title": "Saved", "research": true}, 200, nil)
	threadRequest(t, p, "PUT", path+"/turns/3", map[string]string{"state": "cancelled"}, 200, nil)
	threadRequest(t, p, "POST", path+"/messages", start, 200, nil)
	threadRequest(t, p, "POST", path+"/messages", map[string]string{"client_id": "c", "content": "again"}, 409, nil)
	var list struct{ Threads []model.AgentThread }
	threadRequest(t, p, "GET", "", nil, 200, &list)
	if len(list.Threads) != 0 {
		t.Fatal(list)
	}
	threadRequest(t, p, "GET", "?archived=true&q=NEEDLE", nil, 200, &list)
	if len(list.Threads) != 1 || list.Threads[0].Title != "Saved" || !list.Threads[0].Research {
		t.Fatal(list)
	}
	var view model.AgentThreadView
	threadRequest(t, other, "GET", path, nil, 200, &view)
	if len(view.Messages) != 3 || view.Messages[2].State != "cancelled" {
		t.Fatal(view.Messages)
	}
	threadRequest(t, p, "PATCH", path, map[string]bool{"archived": false}, 200, nil)
	threadRequest(t, p, "DELETE", path, nil, 200, nil)
	threadRequest(t, other, "GET", path, nil, 404, nil)
	threadRequest(t, other, "POST", path+"/messages", start, 404, nil)
}

func TestThreadContinueContract(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _, st := newPhase4Server(t, Options{}, nil)
	p := newPerson(t, srv.URL)
	var th model.AgentThread
	threadRequest(t, p, "POST", "", map[string]string{"title": "Trip"}, 201, &th)
	path := "/" + th.ID
	if _, _, err := st.StartThreadTurn(t.Context(), model.ActorOperator, th.ID, "a", "Plan it", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishThreadTurn(t.Context(), model.ActorOperator, th.ID, 1, model.TurnCancelled, "Take the"); err != nil {
		t.Fatal(err)
	}
	read := func() []map[string]any {
		t.Helper()
		var view struct{ Messages []map[string]any }
		threadRequest(t, p, "GET", path, nil, 200, &view)
		return view.Messages
	}
	ms := read()
	if len(ms) != 2 || ms[1]["stopped"] != true || ms[1]["content"] != "Take the" || ms[0]["continued"] != nil {
		t.Fatal(ms)
	}
	send := map[string]any{"client_id": "b", "content": "Go on", "continue_turn": -1}
	threadRequest(t, p, "POST", path+"/messages", send, 400, nil)
	send["continue_turn"] = 2
	threadRequest(t, p, "POST", path+"/messages", send, 409, nil)
	send["continue_turn"] = 1
	threadRequest(t, p, "POST", path+"/messages", send, 200, nil)
	if ms = read(); len(ms) != 3 || ms[0]["continued"] != true || ms[2]["content"] != "Go on" {
		t.Fatal(ms)
	}
}

func threadStream(t *testing.T, p *person, token, last string) (*bufio.Reader, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", p.base+"/api/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if last != "" {
		req.Header.Set("Last-Event-ID", last)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	close := func() { resp.Body.Close(); cancel() }
	t.Cleanup(close)
	if resp.StatusCode != 200 {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	if f := readSSEFrame(t, br); f.event != "ready" {
		t.Fatal(f)
	}
	return br, close
}

func TestThreadOwnershipAndStream(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	w := newMembershipWorld(t)
	agent := w.atlasAgent(t)
	bob, disconnect := threadStream(t, w.bob, "", "")
	ada, _ := threadStream(t, w.ada, "", "")
	// The run token must win even alongside its owner's valid session.
	run, _ := threadStream(t, w.bob, agent.token, "")
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Private", "owner_user_id": w.ada.status().User.ID}, 201, &th)
	path := "/" + th.ID
	checkFrame := func(br *bufio.Reader, id string) string {
		t.Helper()
		f := readSSEFrame(t, br)
		var data map[string]string
		if f.event != "thread.updated" || json.Unmarshal([]byte(f.data), &data) != nil || len(data) != 2 || data["thread_id"] != id || data["type"] != f.event {
			t.Fatalf("private frame: %+v", f)
		}
		return f.id
	}
	last := checkFrame(bob, th.ID)
	disconnect()
	start := map[string]string{"client_id": "x", "content": "saffron"}
	threadRequest(t, w.bob, "POST", path+"/messages", start, 200, nil)
	for _, test := range []struct {
		method, path string
		body         any
	}{
		{"GET", path, nil}, {"PATCH", path, map[string]bool{"archived": true}},
		{"POST", path + "/messages", start}, {"PUT", path + "/turns/1", map[string]string{"state": "cancelled"}}, {"DELETE", path, nil},
	} {
		threadRequest(t, w.ada, test.method, test.path, test.body, 404, nil)
		agent.wantRefused(test.method, "/api/threads"+test.path, test.body, 403, "human_gate")
	}
	agent.wantRefused("GET", "/api/threads?q=saffron", nil, 403, "human_gate")
	agent.wantRefused("POST", "/api/threads", map[string]string{"title": "x"}, 403, "human_gate")
	threadRequest(t, w.cy, "POST", "", map[string]string{"title": "x"}, 403, nil)
	for _, q := range []string{"", "?q=saffron", "?q=Private"} {
		var list struct{ Threads []model.AgentThread }
		threadRequest(t, w.ada, "GET", q, nil, 200, &list)
		if len(list.Threads) != 0 {
			t.Fatal(list)
		}
	}
	if code, raw := w.ada.do("GET", "/api/search?q=saffron&project_id="+w.atlas.ID, nil, nil); code != 200 || strings.Contains(string(raw), th.ID) || strings.Contains(string(raw), "Private") {
		t.Fatalf("project search: %d %s", code, raw)
	}
	bob, _ = threadStream(t, w.bob, "", last)
	if f := readSSEFrame(t, bob); f.event != "resync" {
		t.Fatal(f)
	}
	var view model.AgentThreadView
	threadRequest(t, w.bob, "GET", path, nil, 200, &view)
	if len(view.Messages) != 1 || view.Messages[0].Content != "saffron" {
		t.Fatal(view)
	}
	var own model.AgentThread
	threadRequest(t, w.ada, "POST", "", map[string]string{"title": "Other"}, 201, &own)
	checkFrame(ada, own.ID)
	threadRequest(t, w.bob, "GET", "/"+own.ID, nil, 404, nil)
	threadRequest(t, w.bob, "DELETE", path, nil, 200, nil)
	checkFrame(bob, th.ID)
	// A public frame bounds the negative assertion without sleeps.
	if code, raw := w.ada.do("POST", "/api/tasks", map[string]any{"prompt": "marker", "repo_path": w.atlas.Path, "project_id": w.atlas.ID, "autostart": false}, nil); code != 201 {
		t.Fatalf("marker: %d %s", code, raw)
	}
	for _, br := range []*bufio.Reader{ada, run} {
		if f := readSSEFrame(t, br); f.event == "thread.updated" || strings.Contains(f.data, th.ID) {
			t.Fatalf("foreign frame: %+v", f)
		}
	}
}

func TestThreadRevokedSessionAndDeletedAccount(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base, ada, bob, _, st := teamServerStore(t)
	id := bob.status().User.ID
	other := newPerson(t, base)
	other.signIn("bob", bobPassword)
	stream, _ := threadStream(t, bob, "", "")
	if code, raw := bob.do("POST", "/api/auth/logout", map[string]any{}, nil); code != 200 {
		t.Fatalf("logout: %d %s", code, raw)
	}
	var th model.AgentThread
	threadRequest(t, other, "POST", "", map[string]string{"title": "After logout"}, 201, &th)
	for {
		line, err := stream.ReadString('\n')
		if strings.Contains(line, th.ID) || strings.Contains(line, "thread.updated") {
			t.Fatalf("sent to revoked session: %s", line)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	threadRequest(t, other, "POST", "/"+th.ID+"/messages", map[string]string{"client_id": "1", "content": "gone"}, 200, nil)
	if code, raw := ada.do("DELETE", "/api/users/"+id, nil, nil); code != 200 {
		t.Fatalf("delete user: %d %s", code, raw)
	}
	if _, err := st.GetThread(t.Context(), id, th.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted account kept thread: %v", err)
	}
	threadRequest(t, other, "GET", "/"+th.ID, nil, 401, nil)
	threadRequest(t, ada, "GET", "/"+th.ID, nil, 404, nil)
}

func TestThreadOperatorAndFirstAccountStaySeparate(t *testing.T) {
	t.Cleanup(userauth.SetTestIterations(1000))
	const token = "operator-token-for-tests"
	srv, _, _ := newPhase4Server(t, Options{Token: token}, nil)
	browser := newPerson(t, srv.URL)
	if code, raw := browser.do("POST", "/api/auth/session", map[string]string{"token": token}, nil); code != 200 {
		t.Fatalf("sign in: %d %s", code, raw)
	}
	var original, personal model.AgentThread
	threadRequest(t, browser, "POST", "", map[string]string{"title": "Operator"}, 201, &original)
	if code, raw := browser.do("POST", "/api/users", map[string]string{"username": "ada", "role": "admin", "password": adaPassword}, nil); code != 201 {
		t.Fatalf("first user: %d %s", code, raw)
	}
	// The browser now holds both cookies. The user's identity wins.
	threadRequest(t, browser, "GET", "/"+original.ID, nil, 404, nil)
	threadRequest(t, browser, "POST", "", map[string]string{"title": "Personal"}, 201, &personal)
	for id, want := range map[string]int{original.ID: 200, personal.ID: 404} {
		if code, _, raw := doRequest(t, http.DefaultClient, "GET", srv.URL+"/api/threads/"+id, nil, bearer(token)); code != want {
			t.Fatalf("operator reads %s: %d %s", id, code, raw)
		}
	}
}
