package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func noScrubPause(t *testing.T) {
	t.Helper()
	old := scrubPagePause
	scrubPagePause = 0
	t.Cleanup(func() { scrubPagePause = old })
}

func scrubbedMessages(t *testing.T, st *store.Store, runID string) []string {
	t.Helper()
	msgs, _, err := st.ListMessages(context.Background(), runID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Content
	}
	return out
}

// lastScrubPass returns the payload of the newest secrets.scrub_pass row.
func lastScrubPass(t *testing.T, st *store.Store) map[string]any {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var pass map[string]any
	for _, e := range evs {
		if e.Type == "secrets.scrub_pass" {
			pass = e.Payload
		}
	}
	return pass
}

// A value saved after an agent printed it is masked in the text its project
// stored before, and only there.
func TestSavingASecretScrubsItsProject(t *testing.T) {
	noScrubPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	a := createTestProject(t, o, "Alpha", t.TempDir())
	b := createTestProject(t, o, "Beta", t.TempDir())
	const value = "sk_live_printed_before_saved"
	seedMaskTask(t, st, "tsk_alpha", a.ID, "the key is "+value, "plain")
	seedMaskTask(t, st, "tsk_beta", b.ID, "beta saw "+value)

	if _, ran := o.RunQueuedScrub(ctx); ran {
		t.Fatal("a pass ran with nothing queued")
	}
	if _, err := o.CreateSecret(ctx, a.ID, SecretInput{Name: sp("STRIPE_KEY"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	rep, ran := o.RunQueuedScrub(ctx)
	if !ran || rep.Masked != 1 {
		t.Fatalf("pass ran=%v masked %d rows, want 1: %+v", ran, rep.Masked, rep)
	}
	if got := scrubbedMessages(t, st, "run_tsk_alpha"); got[0] != "the key is [secret STRIPE_KEY]" || got[1] != "plain" {
		t.Errorf("Alpha's messages = %q", got)
	}
	// Beta has no such secret: its text is not Alpha's to rewrite.
	if got := scrubbedMessages(t, st, "run_tsk_beta"); got[0] != "beta saw "+value {
		t.Errorf("Beta's message = %q", got[0])
	}
	if m := scrubResult(t, rep, store.ScrubMessages); m.Scanned != 2 {
		t.Errorf("the pass read %d messages, want Alpha's 2", m.Scanned)
	}
	if n := messageSearchCount(t, st, value); n != 1 {
		t.Errorf("search finds the value in %d messages, want Beta's 1", n)
	}
	pass := lastScrubPass(t, st)
	if pass == nil || pass["automatic"] != true || fmt.Sprint(pass["rows"]) != "1" ||
		fmt.Sprint(pass["scope"]) != "["+a.ID+"]" || fmt.Sprint(pass["after"]) != "[secret STRIPE_KEY added]" {
		t.Errorf("pass timeline row = %v", pass)
	}
	evs, _ := st.ListEvents(ctx, "tsk_alpha", 0)
	found := false
	for _, e := range evs {
		if e.Type == "secrets.scrubbed" && fmt.Sprint(e.Payload["messages"]) == "1" {
			found = true
		}
	}
	if !found {
		t.Error("the task's timeline has no secrets.scrubbed row")
	}

	// Saving again without a new value or a wider reach queues nothing.
	sec, err := o.ListSecrets(ctx, a.ID)
	if err != nil || len(sec) != 1 {
		t.Fatal(sec, err)
	}
	if _, err := o.UpdateSecret(ctx, sec[0].ID, SecretInput{Description: sp("live key")}); err != nil {
		t.Fatal(err)
	}
	if _, ran := o.RunQueuedScrub(ctx); ran {
		t.Error("a description change queued a pass")
	}
}

// A shared secret scrubs the projects it is shared with; shared with more,
// it scrubs only the new ones; a new value, every one it reaches.
func TestSharedSecretScrubsWhereItReaches(t *testing.T) {
	noScrubPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	a := createTestProject(t, o, "Alpha", t.TempDir())
	b := createTestProject(t, o, "Beta", t.TempDir())
	const value = "shared-value-printed-early"
	seedMaskTask(t, st, "tsk_a", a.ID, "a: "+value)
	seedMaskTask(t, st, "tsk_b", b.ID, "b: "+value)
	seedMaskTask(t, st, "tsk_u", "", "u: "+value)

	s, err := o.CreateSecret(ctx, "", SecretInput{
		Name: sp("SHARED"), Value: sp(value), Shared: bp(true),
		Scope: sp(string(model.ShareProjects)), Projects: &[]string{a.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep, _ := o.RunQueuedScrub(ctx); rep.Masked != 1 {
		t.Fatalf("masked %d, want Alpha's 1", rep.Masked)
	}
	if got := scrubbedMessages(t, st, "run_tsk_b"); got[0] != "b: "+value {
		t.Fatalf("Beta was scrubbed before the secret reached it: %q", got)
	}

	if _, err := o.UpdateSecret(ctx, s.ID, SecretInput{Projects: &[]string{a.ID, b.ID}}); err != nil {
		t.Fatal(err)
	}
	rep, _ := o.RunQueuedScrub(ctx)
	if rep.Masked != 1 || scrubbedMessages(t, st, "run_tsk_b")[0] != "b: [secret SHARED]" {
		t.Fatalf("widening masked %d rows; Beta = %q", rep.Masked, scrubbedMessages(t, st, "run_tsk_b"))
	}
	if pass := lastScrubPass(t, st); fmt.Sprint(pass["scope"]) != "["+b.ID+"]" {
		t.Errorf("widening scrubbed %v, want only Beta", pass["scope"])
	}

	// Shared with every project, it reaches unfiled tasks too: one plain pass.
	if _, err := o.UpdateSecret(ctx, s.ID, SecretInput{Scope: sp(string(model.ShareAll)), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	rep, _ = o.RunQueuedScrub(ctx)
	if rep.Masked != 1 || scrubbedMessages(t, st, "run_tsk_u")[0] != "u: [secret SHARED]" {
		t.Fatalf("scope all masked %d rows; unfiled = %q", rep.Masked, scrubbedMessages(t, st, "run_tsk_u"))
	}
	if pass := lastScrubPass(t, st); pass["scope"] != "all" {
		t.Errorf("scope all ran over %v", pass["scope"])
	}
}

// Connection values follow the projects that load the connection: switched
// off in a project, it leaves the project alone until switched back on.
func TestConnectionValuesScrubWhereLoaded(t *testing.T) {
	noScrubPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	a := createTestProject(t, o, "Alpha", t.TempDir())
	b := createTestProject(t, o, "Beta", t.TempDir())
	const token = "conn-token-pasted-earlier"
	seedMaskTask(t, st, "tsk_a", a.ID, "a: "+token)
	seedMaskTask(t, st, "tsk_b", b.ID, "b: "+token)

	// Without values there is nothing to scrub.
	plain := mustCreateConnection(t, o, ConnectionInput{Name: sp("docs"), Kind: sp("api"), URL: sp("https://docs.example.com")})
	if _, ran := o.RunQueuedScrub(ctx); ran {
		t.Error("a connection without values queued a pass")
	}
	_ = plain

	c := mustCreateConnection(t, o, ConnectionInput{
		Name: sp("github"), Kind: sp("api"), Env: map[string]*string{"GH_TOKEN": sp(token)},
	})
	if _, err := o.SetProjectConnection(ctx, b.ID, c.ID, false); err != nil {
		t.Fatal(err)
	}
	if rep, _ := o.RunQueuedScrub(ctx); rep.Masked != 1 {
		t.Fatalf("masked %d rows, want Alpha's 1", rep.Masked)
	}
	if got := scrubbedMessages(t, st, "run_tsk_b"); got[0] != "b: "+token {
		t.Fatalf("Beta opted out but was scrubbed: %q", got)
	}

	// An edit that changes no value and reaches no new project queues
	// nothing.
	if _, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{Description: sp("GitHub API")}); err != nil {
		t.Fatal(err)
	}
	if _, ran := o.RunQueuedScrub(ctx); ran {
		t.Error("a description change queued a pass")
	}

	if _, err := o.SetProjectConnection(ctx, b.ID, c.ID, true); err != nil {
		t.Fatal(err)
	}
	rep, _ := o.RunQueuedScrub(ctx)
	if rep.Masked != 1 || scrubbedMessages(t, st, "run_tsk_b")[0] != "b: [connection github]" {
		t.Fatalf("switching on masked %d rows; Beta = %q", rep.Masked, scrubbedMessages(t, st, "run_tsk_b"))
	}
	if pass := lastScrubPass(t, st); fmt.Sprint(pass["scope"]) != "["+b.ID+"]" ||
		!strings.Contains(fmt.Sprint(pass["after"]), "switched on") {
		t.Errorf("switching on recorded %v", pass)
	}
}

// The loop serve starts runs what saves queue, and Close waits for it.
func TestSecretScrubLoopRunsAndStopsOnClose(t *testing.T) {
	noScrubPause(t)
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Alpha", t.TempDir())
	seedMaskTask(t, st, "tsk_loop", p.ID, "pw hunter2-in-the-loop")
	o.StartSecretScrub(ctx)
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-in-the-loop")}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for scrubbedMessages(t, st, "run_tsk_loop")[0] != "pw [secret DB_PASS]" {
		if time.Now().After(deadline) {
			t.Fatalf("the loop did not scrub: %q", scrubbedMessages(t, st, "run_tsk_loop"))
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan struct{})
	go func() {
		o.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(scrubCloseWait):
		t.Fatal("Close did not return")
	}
	// Started again after Close, it stays stopped.
	o.StartSecretScrub(ctx)
	o.mu.Lock()
	cancel := o.scrub.cancel
	o.mu.Unlock()
	if cancel == nil {
		t.Fatal("the loop was never started")
	}
}
