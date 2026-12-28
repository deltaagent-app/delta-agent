package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

func TestSecretMaskerReplacesExactValues(t *testing.T) {
	m := newSecretMasker([]maskedValue{
		{"sk_live_abc", "[secret SHORT]"},
		{"sk_live_abcdef", "[secret LONG]"},
		{"tok-123\n", "[connection api]"},
		{"on", "[secret TINY]"}, // too short to mask
	})
	got := m.Mask("a=sk_live_abcdef b=sk_live_abc c=tok-123 d=on")
	want := "a=[secret LONG] b=[secret SHORT] c=[connection api] d=on"
	if got != want {
		t.Fatalf("Mask = %q, want %q", got, want)
	}
	var none *secretMasker
	if none.Mask("x") != "x" {
		t.Fatal("nil masker changed text")
	}
	if newSecretMasker([]maskedValue{{"ab", "x"}}) != nil {
		t.Fatal("masker built from values too short to mask")
	}
}

func TestMaskerForOpensProjectSecretsAndConnections(t *testing.T) {
	o, p := launchFixture(t)
	ctx := context.Background()
	other := createTestProject(t, o, "Other", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-db")}); err != nil {
		t.Fatal(err)
	}
	ask := true
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("PROD"), Value: sp("prod-value"), AlwaysAsk: &ask}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateSecret(ctx, other.ID, SecretInput{Name: sp("ELSEWHERE"), Value: sp("other-project")}); err != nil {
		t.Fatal(err)
	}
	in := "hunter2-db prod-value other-project sk-api-secret stdio-secret header-secret"
	got := o.maskerFor(ctx, p.ID).Mask(in)
	want := "[secret DB_PASS] [secret PROD] other-project [connection stripe] [connection files] [connection remote]"
	if got != want {
		t.Fatalf("Mask = %q, want %q", got, want)
	}
}

// The issue's acceptance test: a run that prints a secret stores the label.
func TestTailerStoresMaskedSecretValues(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()

	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	p := createTestProject(t, o, "Vault", repo)
	const value = "sk_live_printed_by_agent"
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("STRIPE_KEY"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	mustCreateConnection(t, o, ConnectionInput{
		Name: sp("github"), Kind: sp("api"), Env: map[string]*string{"GH_TOKEN": sp("ghp_connection_value")},
	})

	const taskID, runID, session = "tsk_mask_tail", "run_mask_tail", "sess-mask-tail"
	logPath := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(repo, "/", "-"), session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := `{"type":"user","uuid":"u-1","timestamp":"2026-11-26T10:00:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"STRIPE_KEY=` + value + `\nGH_TOKEN=ghp_connection_value"}]}}` + "\n" +
		`{"type":"assistant","uuid":"a-1","timestamp":"2026-11-26T10:00:01Z","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-5","content":[{"type":"text","text":"The key is ` + value + `."}]}}` + "\n"
	if err := os.WriteFile(logPath, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	task := model.Task{
		ID: taskID, ProjectID: p.ID, Title: "print secret", Prompt: "print it", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskRunning, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		AgentSessionID: session, Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
		PromptDeliveryID: "delivered",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.attach(ctx, task, run, "pane_mask_tail")
	defer func() { _ = o.transition(taskID, model.TaskStopped, model.RunEnded, "stopped") }()

	var msgs []model.Message
	deadline := time.Now().Add(testWaitBound(t))
	for {
		var err error
		msgs, _, err = st.ListMessages(ctx, runID, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(msgs) < 2 {
		t.Fatalf("stored %d messages, want 2: %+v", len(msgs), msgs)
	}
	var all strings.Builder
	for _, m := range msgs {
		if strings.Contains(m.Content, value) || strings.Contains(m.Content, "ghp_connection_value") {
			t.Fatalf("message %d stores a value: %q", m.Seq, m.Content)
		}
		all.WriteString(m.Content + "\n")
	}
	for _, want := range []string{"STRIPE_KEY=[secret STRIPE_KEY]", "GH_TOKEN=[connection github]", "The key is [secret STRIPE_KEY]."} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("stored conversation lacks %q:\n%s", want, all.String())
		}
	}
}
