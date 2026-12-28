package orchestrator

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

// typedCanary is what a person types on a card in these tests. It looks like no
// known credential, so nothing hides it but the code under test.
const typedCanary = "lantern orchard 7391 typed"

func secretCall(input map[string]any) toolCall {
	in := map[string]any{"reason": "Deploys need it."}
	maps.Copy(in, input)
	return toolCall{saveSecretName, in}
}

func connectionCall(input map[string]any) toolCall {
	in := map[string]any{"reason": "Agents read tickets there."}
	maps.Copy(in, input)
	return toolCall{saveConnectionName, in}
}

func stdioCall(more map[string]any) toolCall {
	in := map[string]any{"name": "tracker", "kind": "mcp", "transport": "stdio", "command": "npx", "args": []string{"-y", "tracker-mcp"}, "values": []string{"TRACKER_TOKEN"}}
	maps.Copy(in, more)
	return connectionCall(in)
}

func typedOn(values map[string]string) AgentDecision {
	return AgentDecision{Decision: "accept", Typed: values}
}

func cardFor(t *testing.T, o *Orchestrator, owner, thread string, c toolCall) model.AgentAction {
	t.Helper()
	if got := actingTurn(t, o, owner, thread, c)[0]; got.failed || got.State != model.ActionWaiting {
		t.Fatalf("proposal: %+v", got)
	}
	return lastAction(t, o, owner, thread)
}

func refusedCall(t *testing.T, o *Orchestrator, thread string, c toolCall, want string) {
	t.Helper()
	before := len(actionsIn(settledTurns(t, o, chatOwner, thread)))
	got := actingTurn(t, o, chatOwner, thread, c)[0]
	if !got.failed || !strings.Contains(got.text, want) {
		t.Errorf("%v: %+v, want a refusal with %q", c.input, got, want)
	}
	if after := len(actionsIn(settledTurns(t, o, chatOwner, thread))); after != before {
		t.Errorf("%v: a refused proposal was stored", c.input)
	}
}

func storedValue(t *testing.T, o *Orchestrator, project, name string) string {
	t.Helper()
	r, err := o.st.GetSecretByName(t.Context(), project, name)
	if err != nil {
		t.Fatal(err)
	}
	box, err := o.sealer()
	if err != nil {
		t.Fatal(err)
	}
	v, err := box.Open(r.SealedValue)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// leakWatch collects what leaves the server: its log and every published event.
type leakWatch struct {
	mu   sync.Mutex
	text strings.Builder
}

func (w *leakWatch) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.text.Write(b)
}

func watchLeaks(t *testing.T, o *Orchestrator) *leakWatch {
	t.Helper()
	w := &leakWatch{}
	o.log = slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ch, stop := o.Bus().Subscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case e, ok := <-ch:
				if !ok {
					return
				}
				raw, _ := json.Marshal(e)
				fmt.Fprintf(w, "%s %+v\n", raw, e)
			case <-t.Context().Done():
				return
			}
		}
	}()
	t.Cleanup(func() { stop(); <-done })
	return w
}

// clean fails when a value is in the log, an event, a view of the thread, the
// record of the cards or anywhere in the database files.
func (w *leakWatch) clean(t *testing.T, o *Orchestrator, owner, thread string, values ...string) {
	t.Helper()
	places := map[string]string{"the thread": mustJSON(t, settledTurns(t, o, owner, thread))}
	_, events := sensitiveSteps(t, o)
	places["the record"] = mustJSON(t, events)
	secrets, err := o.ListSharedSecrets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	conns, err := o.ListConnections(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	places["the lists"] = mustJSON(t, secrets) + mustJSON(t, conns)
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(o.st.Path() + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		places["the database file"+suffix] = string(raw)
	}
	w.mu.Lock()
	places["the log and events"] = w.text.String()
	w.mu.Unlock()
	for place, text := range places {
		for _, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("%s holds the typed value", place)
			}
		}
	}
}

// breakTable makes every write to a table fail, as a full disk does.
func breakTable(t *testing.T, o *Orchestrator, table string) (mend func()) {
	t.Helper()
	run := func(q string) {
		db, err := sql.Open("sqlite", o.st.Path())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.ExecContext(t.Context(), "PRAGMA busy_timeout=5000; "+q); err != nil {
			t.Fatal(err)
		}
	}
	for _, op := range []string{"INSERT", "UPDATE"} {
		run(fmt.Sprintf("CREATE TRIGGER break_%s BEFORE %s ON %s BEGIN SELECT RAISE(ABORT, 'broken'); END", op, op, table))
	}
	return func() { run("DROP TRIGGER break_INSERT; DROP TRIGGER break_UPDATE") }
}

// The value goes from the card to the encrypted store and nowhere else, also
// when the save fails first.
func TestTypedValueIsNowhere(t *testing.T) {
	for name, c := range map[string]struct {
		call  func(project string) toolCall
		field string
		table string
		saved func(t *testing.T, o *Orchestrator, project string) string
	}{
		"secret": {
			call:  func(p string) toolCall { return secretCall(map[string]any{"project_id": p, "name": "DEPLOY_TOKEN"}) },
			field: typedSecret, table: "secret",
			saved: func(t *testing.T, o *Orchestrator, p string) string { return storedValue(t, o, p, "DEPLOY_TOKEN") },
		},
		"connection": {
			call:  func(string) toolCall { return stdioCall(nil) },
			field: "TRACKER_TOKEN", table: "connection",
			saved: func(t *testing.T, o *Orchestrator, _ string) string {
				conns, err := o.loadConnections(t.Context())
				if err != nil || len(conns) != 1 {
					t.Fatalf("%d connections, %v", len(conns), err)
				}
				return conns[0].Env["TRACKER_TOKEN"]
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			o, _ := projectWorld(t)
			watch := watchLeaks(t, o)
			p := createTestProject(t, o, "Atlas", t.TempDir())
			thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
			card := cardFor(t, o, chatOwner, thread, c.call(p.ID))
			if !slices.Equal(card.Typed, []string{c.field}) || !card.Sensitive {
				t.Fatalf("card %+v", card)
			}

			mend := breakTable(t, o, c.table)
			_, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{c.field: typedCanary}), true)
			if err == nil || strings.Contains(err.Error(), typedCanary) {
				t.Fatalf("a failed save: %v", err)
			}
			if now := lastAction(t, o, chatOwner, thread); now.State != model.ActionWaiting || now.Error == "" || !slices.Equal(now.Typed, card.Typed) {
				t.Fatalf("after a failed save %+v", now)
			}
			watch.clean(t, o, chatOwner, thread, typedCanary)
			mend()

			// Nothing was kept, so it has to be typed again.
			if _, err := accept(t, o, chatOwner, thread, card.ID); !errors.Is(err, ErrInvalid) {
				t.Fatalf("without the value: %v", err)
			}
			done, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{c.field: typedCanary}), true)
			if err != nil || done.State != model.ActionDone || len(done.Typed) != 0 {
				t.Fatalf("accept: %+v, %v", done, err)
			}
			if got := c.saved(t, o, p.ID); got != typedCanary {
				t.Fatalf("stored %q", got)
			}
			// The next turn's model gets the thread and can list by name.
			var prompt string
			answers := actingTurn(t, o, chatOwner, thread, toolCall{listSecretsName, map[string]any{}}, toolCall{"list_connections", map[string]any{}})
			for _, a := range answers {
				prompt += a.text
			}
			if strings.Contains(prompt+mustJSON(t, done), typedCanary) {
				t.Error("the model or the answer has the typed value")
			}
			watch.clean(t, o, chatOwner, thread, typedCanary)
		})
	}
}

func TestTypedValuesNeverPrint(t *testing.T) {
	in := typedOn(map[string]string{"value": typedCanary})
	var log strings.Builder
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "in", in, "typed", in.Typed)
	for _, text := range []string{fmt.Sprint(in), fmt.Sprintf("%+v %#v %s", in, in, in.Typed), mustJSON(t, in), log.String()} {
		if strings.Contains(text, "lantern") {
			t.Errorf("printed: %s", text)
		}
	}
}

// What a card did not ask for is refused without repeating it.
func TestTypedValuesMatchTheCard(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, p.ID)
	card := cardFor(t, o, chatOwner, thread, secretCall(map[string]any{"project_id": p.ID, "name": "DEPLOY_TOKEN"}))
	for name, typed := range map[string]map[string]string{
		"nothing": nil, "empty": {"value": ""}, "another name": {typedCanary: typedCanary}, "one more": {"value": "abcdef", typedCanary: typedCanary},
	} {
		_, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(typed), true)
		if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "lantern") {
			t.Errorf("%s: %v", name, err)
		}
	}
	plain := cardFor(t, o, chatOwner, thread, protectCall(p.ID, []string{"main"}, nil))
	if _, err := answerAs(t, o, chatOwner, thread, plain.ID, typedOn(map[string]string{"value": typedCanary}), true); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "lantern") {
		t.Errorf("a card that asks for none: %v", err)
	}
	if _, err := o.st.GetSecretByName(t.Context(), p.ID, "DEPLOY_TOKEN"); err == nil {
		t.Error("a refused answer stored a secret")
	}
}

// No level and no permission skips the card, and only a session accepts it.
func TestSecretsAndConnectionsAlwaysWait(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			o, _ := projectWorld(t)
			p := createTestProject(t, o, "Atlas", t.TempDir())
			thread := allowEverything(t, o, chatOwner, level, p.ID)
			for field, c := range map[string]toolCall{
				typedSecret:     secretCall(map[string]any{"scope": "all", "name": "SHARED_TOKEN"}),
				"TRACKER_TOKEN": stdioCall(nil),
			} {
				card := cardFor(t, o, chatOwner, thread, c)
				if card.Approval != model.ApprovalWorkText || card.ProjectID != "" {
					t.Fatalf("card %+v", card)
				}
				in := typedOn(map[string]string{field: typedCanary})
				if _, err := answerAs(t, o, chatOwner, thread, card.ID, in, false); !errors.Is(err, ErrSignedInSession) {
					t.Fatalf("without a session: %v", err)
				}
				if done, err := answerAs(t, o, chatOwner, thread, card.ID, in, true); err != nil || done.State != model.ActionDone {
					t.Fatalf("accept: %+v, %v", done, err)
				}
				// The same answer again changes nothing.
				if again, err := answerAs(t, o, chatOwner, thread, card.ID, in, true); err != nil || again.State != model.ActionDone {
					t.Fatalf("again: %+v, %v", again, err)
				}
			}
			if steps, _ := sensitiveSteps(t, o); !slices.Equal(steps, []string{"proposed", "accepted", "proposed", "accepted"}) {
				t.Errorf("recorded %v", steps)
			}
		})
	}
}

func TestSecretsAndConnectionsNeedAdmin(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	admin, operator := twoPeople(t, o)
	ada, bob := admin.UserID, operator.UserID
	calls := []toolCall{secretCall(map[string]any{"project_id": p.ID, "name": "DEPLOY_TOKEN"}), secretCall(map[string]any{"scope": "all", "name": "SHARED"}), stdioCall(nil)}
	his := agentThread(t, o, bob, model.AutonomyAutopilot, p.ID)
	for _, c := range calls {
		if got := actingTurn(t, o, bob, his, c)[0]; !got.failed || !strings.Contains(got.text, "only an admin") {
			t.Errorf("an operator's agent: %+v", got)
		}
	}
	if got := actingTurn(t, o, bob, his, toolCall{listSecretsName, map[string]any{}})[0]; !got.failed {
		t.Errorf("an operator lists every shared secret: %+v", got)
	}
	if acts := actionsIn(settledTurns(t, o, bob, his)); len(acts) != 0 {
		t.Fatalf("stored %+v", acts)
	}

	if _, err := o.CreateUser(t.Context(), CreateUserInput{Username: "dee", Role: userauth.RoleAdmin, Password: "dee-password-1"}); err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, ada, model.AutonomyAutopilot, p.ID)
	card := cardFor(t, o, ada, thread, calls[1])
	reader, _, err := o.ownerReader(t.Context(), ada, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	reader.SignedIn = true
	role := userauth.RoleOperator
	if _, err := o.UpdateUser(t.Context(), ada, UpdateUserInput{Role: &role}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.AnswerAgentAction(t.Context(), ada, thread, card.ID, typedOn(map[string]string{typedSecret: typedCanary}), reader); !errors.Is(err, ErrActionRole) {
		t.Fatalf("a former admin: %v", err)
	}
	// Nor do they still read what it was about.
	if now := lastAction(t, o, ada, thread); now.Title != "" || strings.Contains(string(now.Input), "SHARED") || len(now.Typed) != 0 {
		t.Errorf("a former admin sees %+v %s", now, now.Input)
	}
	if list, err := o.ListSharedSecrets(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("stored %v, %v", list, err)
	}
}

func TestSecretCardRejected(t *testing.T) {
	o, _ := projectWorld(t)
	watch := watchLeaks(t, o)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	card := cardFor(t, o, chatOwner, thread, secretCall(map[string]any{"project_id": p.ID, "name": "DEPLOY_TOKEN"}))
	if no, err := decide(t, o, chatOwner, thread, card.ID, "reject"); err != nil || no.State != model.ActionRejected {
		t.Fatalf("reject: %+v, %v", no, err)
	}
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{typedSecret: typedCanary}), true); !errors.Is(err, ErrConflict) {
		t.Fatalf("accept after reject: %v", err)
	}
	if _, err := o.st.GetSecretByName(t.Context(), p.ID, "DEPLOY_TOKEN"); err == nil {
		t.Error("a rejected card stored a secret")
	}
	watch.clean(t, o, chatOwner, thread, typedCanary)
	if steps, _ := sensitiveSteps(t, o); !slices.Equal(steps, []string{"proposed", "rejected"}) {
		t.Errorf("recorded %v", steps)
	}
}

// A change keeps the value unless the card asks for one, and a secret or
// connection that changed since is left alone.
func TestSecretChanges(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	s, err := o.CreateSecret(t.Context(), p.ID, SecretInput{Name: sp("DEPLOY_TOKEN"), Value: sp("first-value-123")})
	if err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, p.ID)
	card := cardFor(t, o, chatOwner, thread, secretCall(map[string]any{"secret_id": s.ID, "description": "For releases"}))
	if len(card.Typed) != 0 || card.ProjectID != p.ID {
		t.Fatalf("card %+v", card)
	}
	if _, err := accept(t, o, chatOwner, thread, card.ID); err != nil {
		t.Fatal(err)
	}
	if got := storedValue(t, o, p.ID, "DEPLOY_TOKEN"); got != "first-value-123" {
		t.Fatalf("value %q", got)
	}
	if got := actingTurn(t, o, chatOwner, thread, secretCall(map[string]any{"secret_id": s.ID, "description": "For releases"}))[0]; got.State != "nothing_to_do" {
		t.Errorf("the same again: %+v", got)
	}

	card = cardFor(t, o, chatOwner, thread, secretCall(map[string]any{"secret_id": s.ID, "new_value": true}))
	again := secretCall(map[string]any{"secret_id": s.ID, "new_value": true, "reason": "Said otherwise."})
	if got := cardFor(t, o, chatOwner, thread, again); got.ID != card.ID {
		t.Error("a repeated proposal made a second card")
	}
	time.Sleep(3 * time.Millisecond)
	if _, err := o.UpdateSecret(t.Context(), s.ID, SecretInput{Value: sp("a-person-typed-this")}); err != nil {
		t.Fatal(err)
	}
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{typedSecret: typedCanary}), true); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed since: %v", err)
	}
	if got := storedValue(t, o, p.ID, "DEPLOY_TOKEN"); got != "a-person-typed-this" {
		t.Fatalf("value %q", got)
	}
}

func TestSecretRefusals(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	other := createTestProject(t, o, "Borealis", t.TempDir())
	if _, err := o.CreateSecret(t.Context(), other.ID, SecretInput{Name: sp("THEIRS"), Value: sp("borealis-private-value")}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateSecret(t.Context(), p.ID, SecretInput{Name: sp("TAKEN"), Value: sp("taken-private-value")}); err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	mine := func(more map[string]any) toolCall {
		in := map[string]any{"project_id": p.ID, "name": "NEW_ONE"}
		maps.Copy(in, more)
		return secretCall(in)
	}
	for _, c := range []struct {
		call toolCall
		want string
	}{
		{mine(map[string]any{"value": "x"}), ""},
		{mine(map[string]any{"description": "it is borealis-private-value"}), "holds a secret value"},
		{mine(map[string]any{"description": "ghp_" + "aB3dE5fG7hI9jK1lM3nO5pQ7rS9tU1vW3xY5"}), "holds a secret value"},
		{mine(map[string]any{"name": "TAKEN"}), "TAKEN"},
		{mine(map[string]any{"name": "no good"}), ""},
		{mine(map[string]any{"reason": " "}), "reason"},
		{mine(map[string]any{"project_id": other.ID}), ""},
		{mine(map[string]any{"scope": "all"}), "shared"},
		{secretCall(map[string]any{"name": "SHARED"}), "scope"},
		{secretCall(map[string]any{"name": "SHARED", "scope": "projects", "projects": []string{other.ID}}), ""},
		{secretCall(map[string]any{"secret_id": "sec_none", "description": "x"}), ""},
	} {
		refusedCall(t, o, thread, c.call, c.want)
	}
}

// While the key is locked nothing is proposed, and an accepted value is not kept.
func TestTypedValueWhileLocked(t *testing.T) {
	o, _ := projectWorld(t)
	useTokenHash(t, o, keyTestToken)
	o.UnlockSecrets(keyTestToken)
	watch := watchLeaks(t, o)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	if _, err := o.CreateSecret(t.Context(), p.ID, SecretInput{Name: sp("OLD"), Value: sp("old-value-123")}); err != nil {
		t.Fatal(err)
	}
	card := cardFor(t, o, chatOwner, thread, secretCall(map[string]any{"scope": "all", "name": "DEPLOY_TOKEN"}))
	o.forgetSecretsKey()
	if _, err := answerAs(t, o, chatOwner, thread, card.ID, typedOn(map[string]string{typedSecret: typedCanary}), true); !errors.Is(err, ErrSecretsLocked) {
		t.Fatalf("locked: %v", err)
	}
	o.UnlockSecrets(keyTestToken)
	if now := lastAction(t, o, chatOwner, thread); now.State != model.ActionWaiting || now.DecidedAt != nil {
		t.Fatalf("the card is %+v", now)
	}
	if list, err := o.ListSharedSecrets(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("stored %v, %v", list, err)
	}
	watch.clean(t, o, chatOwner, thread, typedCanary)
}
