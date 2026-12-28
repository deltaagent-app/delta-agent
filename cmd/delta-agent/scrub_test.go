package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
)

func TestScrubStoredTextPrintsCountsNotValues(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "delta-agent.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	cfg.Storage.DataDir = dir

	box, err := secretbox.LoadOrCreate(filepath.Join(dir, secretbox.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, model.Project{Name: "Vault", Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	const value = "sk_live_doctor_value"
	sealed, err := box.Seal(value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSecret(ctx, store.SecretRecord{
		Secret: model.Secret{ProjectID: p.ID, Name: "STRIPE_KEY"}, SealedValue: sealed,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_doc", ProjectID: p.ID, Title: "t", Prompt: "p", RepoPath: dir, AgentKind: "claude",
		Status: model.TaskReview, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_doc", TaskID: "tsk_doc", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_doc", Role: model.RoleAssistant, Kind: model.KindText, Content: "key=" + value,
	}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	var dry bytes.Buffer
	if err := scrubStoredText(ctx, cfg, st, log, true, orchestrator.OfflineKey{}, &dry); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dry.String(), "FIX   messages            1 of 1 row(s) to mask") ||
		!strings.Contains(dry.String(), "INFO  Vault ("+p.ID+"): 1 row(s) to mask") ||
		!strings.Contains(dry.String(), "OK    artifacts           0 row(s), none hold a value") ||
		!strings.Contains(dry.String(), "dry run") {
		t.Fatalf("dry run output:\n%s", dry.String())
	}

	var out bytes.Buffer
	if err := scrubStoredText(ctx, cfg, st, log, false, orchestrator.OfflineKey{}, &out); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{dry.String(), out.String()} {
		if strings.Contains(s, value) {
			t.Fatalf("output prints the value:\n%s", s)
		}
	}
	if !strings.Contains(out.String(), "OK    masked 1 row(s)") || !strings.Contains(out.String(), "backups and exports made before") {
		t.Fatalf("output:\n%s", out.String())
	}
	msgs, _, err := st.ListMessages(ctx, "run_doc", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "key=[secret STRIPE_KEY]" {
		t.Fatalf("stored %+v", msgs)
	}
}
