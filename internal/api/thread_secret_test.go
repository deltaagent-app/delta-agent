package api

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

type lockedText struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedText) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// secretCard puts a card for a new shared secret in owner's thread.
func secretCard(t *testing.T, st *store.Store, owner string) string {
	t.Helper()
	ctx := t.Context()
	thread, err := st.CreateThread(ctx, owner, "T")
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.StartThreadTurn(ctx, owner, thread.ID, "c", "Add it", 0)
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := st.AddAgentAction(ctx, owner, thread.ID, "k", model.AgentAction{Turn: turn.Seq, Name: "save_secret", Title: "DEPLOY_TOKEN",
		Input:    []byte(`{"to":{"name":"DEPLOY_TOKEN","description":"","always_ask":false,"scope":"all"},"new_value":true,"reason":"Deploys."}`),
		Approval: model.ApprovalSensitive})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.FinishThreadTurn(ctx, owner, thread.ID, turn.Seq, model.TurnCompleted, "Done."); err != nil {
		t.Fatal(err)
	}
	return "/api/threads/" + thread.ID + "/actions/" + act.ID
}

// A value typed on a card is in no answer, stream, log or database file,
// whatever is wrong with the request, and it is stored in the end.
func TestTypedValueInNoAnswer(t *testing.T) {
	const canary = "lantern-orchard-7391"
	logs := &lockedText{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	old := slog.Default()
	slog.SetDefault(log)
	t.Cleanup(func() { slog.SetDefault(old) })
	srv, _, st := newPhase4Server(t, Options{}, nil)
	path := secretCard(t, st, model.ActorOperator)

	resp, err := http.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	stream := &lockedText{}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = io.Copy(stream, resp.Body) }()

	var seen strings.Builder
	send := func(what, body string, want int) {
		t.Helper()
		r, err := http.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		raw, _ := io.ReadAll(r.Body)
		seen.Write(raw)
		if r.StatusCode != want {
			t.Errorf("%s = %d %s, want %d", what, r.StatusCode, raw, want)
		}
	}
	send("a value as a field name", `{"decision":"accept","`+canary+`":1}`, http.StatusBadRequest)
	send("a value of the wrong type", `{"decision":"accept","typed":"`+canary+`"}`, http.StatusBadRequest)
	send("a broken body", `{"decision":"accept","typed":{"value":"`+canary+`}`, http.StatusBadRequest)
	send("a value under its own name", `{"decision":"accept","typed":{"`+canary+`":"`+canary+`"}}`, http.StatusBadRequest)
	send("a value as options", `{"decision":"accept","options":{"value":"`+canary+`"}}`, http.StatusBadRequest)
	send("too long", `{"decision":"accept","typed":{"value":"`+canary+strings.Repeat("x", maxJSONBody)+`"}}`, http.StatusRequestEntityTooLarge)
	send("the value", `{"decision":"accept","typed":{"value":"`+canary+`"}}`, http.StatusOK)
	for _, get := range []string{strings.Split(path, "/actions/")[0], "/api/secrets?shared=true", "/api/settings", "/api/threads"} {
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodGet, srv.URL+get, nil, nil)
		if code != http.StatusOK {
			t.Errorf("GET %s = %d", get, code)
		}
		seen.Write(raw)
	}
	resp.Body.Close()
	<-done

	list, err := st.AllSecrets(t.Context())
	if err != nil || len(list) != 1 || list[0].Name != "DEPLOY_TOKEN" || list[0].SealedValue == "" {
		t.Fatalf("stored %+v, %v", list, err)
	}
	if logs.String() == "" {
		t.Fatal("the log was not watched")
	}
	places := map[string]string{"an answer": seen.String(), "the event stream": stream.String(), "the log": logs.String()}
	for _, suffix := range []string{"", "-wal"} {
		if raw, err := os.ReadFile(st.Path() + suffix); err == nil {
			places["the database"+suffix] = string(raw)
		}
	}
	for place, text := range places {
		if strings.Contains(text, canary) {
			t.Errorf("%s holds the typed value", place)
		}
	}
}
