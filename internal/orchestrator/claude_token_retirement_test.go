package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// time0 is a boot in the past, for passes that reach the end of the grace.
var time0 = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

// seedLogin stores a sign-in for a test. A token from `claude setup-token` goes
// straight into the store, sealed, as an install has it from before
// they were refused; anything else takes SetAgentLogin.
func seedLogin(ctx context.Context, o *Orchestrator, in AgentLoginInput) (model.AgentLogin, error) {
	if in.Method != model.LoginOAuthToken {
		return o.SetAgentLogin(ctx, in)
	}
	account := in.Account
	if account == "" {
		account = DefaultClaudeAccountID
	}
	box, err := o.sealer()
	if err != nil {
		return model.AgentLogin{}, err
	}
	sealed, err := box.Seal(in.Value)
	if err != nil {
		return model.AgentLogin{}, err
	}
	_, err = o.st.SetAgentLogin(ctx, store.AgentLoginRecord{
		Kind: in.Kind, Account: account, Method: in.Method, Sealed: sealed, UpdatedAt: time.Now().UTC(),
	})
	return model.AgentLogin{}, err
}

func claudeEntry(t *testing.T, o *Orchestrator, account string) model.AgentLogin {
	t.Helper()
	list, err := o.ListAgentLogins(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range list {
		if l.Kind == transcript.AgentClaude && l.Account == account {
			return l
		}
	}
	t.Fatalf("no Claude account %s in %+v", account, list)
	return model.AgentLogin{}
}

// No path stores a new setup token: not by its method, and not by its shape
// under the API key's.
func TestSetAgentLoginRefusesSetupTokens(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	for _, in := range []AgentLoginInput{
		{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken},
		{Kind: "claude", Method: model.LoginAPIKey, Value: " " + heldClaudeToken + "\n"},
	} {
		_, err := o.SetAgentLogin(ctx, in)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "setup-token") || strings.Contains(err.Error(), heldClaudeToken) {
			t.Errorf("%s: err = %v, want a refusal that names the command and not the token", in.Method, err)
		}
	}
	if rows, err := st.ListAgentLogins(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("stored = %+v, %v", rows, err)
	}
}

// A token stored before keeps working for the grace period with its end in the
// list, and is then deleted with its account and tasks left alone.
func TestClaudeTokenPass(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	keyed := addTestClaudeAccount(t, o, "Keyed")
	for _, in := range []AgentLoginInput{
		{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeWorkToken},
		{Kind: "claude", Account: keyed.ID, Method: model.LoginAPIKey, Value: heldClaudeKey},
	} {
		if _, err := seedLogin(ctx, o, in); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_kept", Title: "k", Prompt: "k", RepoPath: "/r", AgentKind: "claude",
		AgentAccount: work.ID, Status: model.TaskReview}); err != nil {
		t.Fatal(err)
	}

	boot := time.Now().UTC().Truncate(time.Millisecond)
	o.claudeTokenPass(ctx, boot)
	// A later pass keeps the end the first one set.
	o.claudeTokenPass(ctx, boot.Add(10*24*time.Hour))
	l := claudeEntry(t, o, work.ID)
	if l.Method != model.LoginOAuthToken || l.TokenRetiresAt == nil || !l.TokenRetiresAt.Equal(boot.Add(claudeTokenGrace)) ||
		l.TokenRemovedAt != nil || !l.NoFolder || slices.Contains(l.Methods, model.LoginOAuthToken) {
		t.Fatalf("during the grace = %+v", l)
	}
	if k := claudeEntry(t, o, keyed.ID); k.TokenRetiresAt != nil || k.NoFolder {
		t.Fatalf("an API key got an end: %+v", k)
	}

	o.claudeTokenPass(ctx, boot.Add(claudeTokenGrace))
	if _, err := st.GetAgentLogin(ctx, "claude", work.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the token is still stored: %v", err)
	}
	if l = claudeEntry(t, o, work.ID); l.Method != "" || l.TokenRemovedAt == nil || l.TokenRetiresAt != nil {
		t.Fatalf("after the grace = %+v", l)
	}
	if k := claudeEntry(t, o, keyed.ID); k.Method != model.LoginAPIKey {
		t.Fatalf("the API key went along: %+v", k)
	}
	if task, err := st.GetTask(ctx, "tsk_kept"); err != nil || task.AgentAccount != work.ID || task.Status != model.TaskReview {
		t.Fatalf("task = %+v, %v", task, err)
	}

	// Another sign-in ends the notice.
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginAPIKey, Value: heldClaudeKey}); err != nil {
		t.Fatal(err)
	}
	if l = claudeEntry(t, o, work.ID); l.TokenRemovedAt != nil || l.Method != model.LoginAPIKey {
		t.Fatalf("with a key = %+v", l)
	}
}

// A stored token goes to a runner only when it is the person's own machine; an
// API key goes to every runner.
func TestHeldClaudeTokenNeedsOwnMachine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	if _, err := seedLogin(ctx, o, AgentLoginInput{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
		t.Fatal(err)
	}
	reg, err := o.CreateRunner(ctx, RunnerInput{Name: strp("build-box")})
	if err != nil {
		t.Fatal(err)
	}
	err = o.claudeTokenOnRunner(ctx, reg.Runner.ID, DefaultClaudeAccountID)
	if err == nil || !strings.Contains(err.Error(), "build-box") {
		t.Fatalf("token on another machine = %v, want a refusal naming the runner", err)
	}
	if _, err := o.UpdateRunner(ctx, reg.Runner.ID, RunnerInput{OwnMachine: boolp(true)}); err != nil {
		t.Fatal(err)
	}
	if err := o.claudeTokenOnRunner(ctx, reg.Runner.ID, DefaultClaudeAccountID); err != nil {
		t.Fatalf("token on an own machine = %v", err)
	}
	// Another change keeps the mark.
	r, err := o.UpdateRunner(ctx, reg.Runner.ID, RunnerInput{Name: strp("desk")})
	if err != nil || !r.OwnMachine {
		t.Fatalf("renamed = %+v, %v", r, err)
	}
	if err := o.claudeTokenOnRunner(ctx, "", DefaultClaudeAccountID); err != nil {
		t.Fatalf("token on this machine = %v", err)
	}
}
