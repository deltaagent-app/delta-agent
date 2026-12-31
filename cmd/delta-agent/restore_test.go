package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
)

// restoreConfig is an instance in a temp data dir with a database holding
// one task, tsk_first.
func restoreConfig(t *testing.T) (config.Config, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir = dir
	cfg.Server.DB = filepath.Join(dir, "delta-agent.db")
	cfg.Storage.BackupDir = filepath.Join(dir, "backups")
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := store.Open(cfg.Server.DB, storeOptions(cfg, quiet)...)
	if err != nil {
		t.Fatal(err)
	}
	addTask(t, st, "tsk_first")
	return cfg, st
}

func addTask(t *testing.T, st *store.Store, id string) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.CreateTask(context.Background(), model.Task{ID: id, Title: id, Prompt: "p", RepoPath: "/repo",
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreCommandRollsBackAndListsBackups(t *testing.T) {
	ctx := context.Background()
	cfg, st := restoreConfig(t)
	backup := filepath.Join(cfg.Storage.BackupDir, "delta-agent-20261208-100000.db.zst")
	if err := st.BackupCompressed(ctx, backup); err != nil {
		t.Fatal(err)
	}
	addTask(t, st, "tsk_second")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	var list bytes.Buffer
	if err := listBackups(ctx, cfg, &list); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(list.String(), "delta-agent-20261208-100000.db.zst") || !strings.Contains(list.String(), "manual") ||
		!strings.Contains(list.String(), fmt.Sprintf("schema %d", store.SchemaVersion())) {
		t.Fatalf("list:\n%s", list.String())
	}

	// --check changes nothing.
	var check bytes.Buffer
	if err := restore(ctx, cfg, restoreArgs{backup: "delta-agent-20261208-100000.db.zst", checkOnly: true}, &check); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(check.String(), "nothing was changed") {
		t.Fatalf("check output:\n%s", check.String())
	}
	if n := countTasks(t, cfg.Server.DB); n != 2 {
		t.Fatalf("--check changed the database: %d tasks", n)
	}

	// A bare name resolves in the backup directory.
	var out bytes.Buffer
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	if err := restore(ctx, cfg, restoreArgs{backup: "delta-agent-20261208-100000.db.zst", now: now}, &out); err != nil {
		t.Fatalf("restore: %v\n%s", err, out.String())
	}
	if n := countTasks(t, cfg.Server.DB); n != 1 {
		t.Fatalf("restored database has %d tasks, want 1", n)
	}
	previous := filepath.Join(cfg.Storage.BackupDir, "delta-agent-20261208-110000-before-restore.db.zst")
	for _, want := range []string{
		"integrity check passed",
		"copied to " + previous,
		"restored " + backup,
		"holds no connection or secret values",
		"Start the server again",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if n := countTasks(t, previous); n != 2 {
		t.Fatalf("copy of the replaced database has %d tasks, want 2", n)
	}
}

func countTasks(t *testing.T, path string) int {
	t.Helper()
	st, err := store.OpenReadOnlyBackup(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	tasks, err := st.ListTasks(context.Background(), store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return len(tasks)
}

// TestRestoreCommandRefusesWhileAServerRuns: the database lock a running
// server holds refuses the restore, naming its pid; --check still runs.
func TestRestoreCommandRefusesWhileAServerRuns(t *testing.T) {
	ctx := context.Background()
	cfg, st := restoreConfig(t)
	backup := filepath.Join(cfg.Storage.BackupDir, "delta-agent-20261208-100000.db")
	if err := st.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	locks, err := instancelock.AcquireDatabase(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer locks.Release()

	var out bytes.Buffer
	err = restore(ctx, cfg, restoreArgs{backup: backup}, &out)
	if err == nil || !strings.Contains(err.Error(), "stop it first") ||
		!strings.Contains(err.Error(), fmt.Sprintf("(pid %d)", os.Getpid())) {
		t.Fatalf("restore while locked = %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Storage.BackupDir)); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(cfg.Storage.BackupDir); len(entries) != 1 {
		t.Fatalf("a refused restore wrote into the backup dir: %v", entries)
	}

	out.Reset()
	if err := restore(ctx, cfg, restoreArgs{backup: backup, checkOnly: true}, &out); err != nil {
		t.Fatalf("--check while locked: %v", err)
	}
	if !strings.Contains(out.String(), "stop it first") {
		t.Fatalf("--check output lacks the running server:\n%s", out.String())
	}
}

func TestRestoreSecretsAdvice(t *testing.T) {
	ctx := context.Background()
	cfg, st := restoreConfig(t)
	keyPath := filepath.Join(cfg.Storage.DataDir, secretbox.KeyFile)
	box, err := secretbox.LoadOrCreate(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("sk_restore_value")
	if err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, model.Project{Name: "Vault", Path: cfg.Storage.DataDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSecret(ctx, store.SecretRecord{
		Secret: model.Secret{ProjectID: p.ID, Name: "TOKEN"}, SealedValue: sealed,
	}); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(cfg.Storage.BackupDir, "delta-agent-20261208-100000.db")
	if err := st.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	check, err := store.CheckBackup(ctx, backup)
	if err != nil {
		t.Fatal(err)
	}
	if check.SealedValues != 1 {
		t.Fatalf("sealed values = %d, want 1", check.SealedValues)
	}

	advice := func() string {
		var b bytes.Buffer
		writeSecretsAdvice(&b, cfg, check, nil)
		if strings.Contains(b.String(), "sk_restore_value") || strings.Contains(b.String(), sealed) {
			t.Fatalf("advice printed the value: %s", b.String())
		}
		return b.String()
	}
	if got := advice(); !strings.Contains(got, "opens the backup's 1 sealed connection or secret value") {
		t.Fatalf("matching key: %s", got)
	}

	// Another key.
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := secretbox.LoadOrCreate(keyPath); err != nil {
		t.Fatal(err)
	}
	if got := advice(); !strings.Contains(got, "does not open") {
		t.Fatalf("other key: %s", got)
	}

	// No key: say so, and never create one.
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if got := advice(); !strings.Contains(got, "there is no secrets key at "+keyPath) {
		t.Fatalf("no key: %s", got)
	}
	if _, err := os.Stat(keyPath); err == nil {
		t.Fatal("the advice created a key")
	}
}

func TestReorderFlagsAcceptsFlagsAfterTheBackup(t *testing.T) {
	got := reorderFlags([]string{"backup.db", "--force", "--config", "c.toml", "--user", "ada"})
	want := []string{"--force", "--config", "c.toml", "--user", "ada", "backup.db"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("reorderFlags = %v, want %v", got, want)
	}
}

// On a database a newer build migrated, doctor says whose settings it skipped
// rather than calling them faulty.
func TestStoredSettingsWarningNamesANewerBuild(t *testing.T) {
	ctx := context.Background()
	cfg, st := restoreConfig(t)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	cause := errors.New(`unknown setting "agents.future"`)
	if got := storedSettingsWarning(ctx, cfg, cause); !strings.Contains(got, "stored settings not applied") || !strings.Contains(got, cause.Error()) {
		t.Fatalf("this build's database: %q", got)
	}

	db, err := sql.Open("sqlite", cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES (?, 0)`, store.SchemaVersion()+1); err != nil {
		t.Fatal(err)
	}
	got := storedSettingsWarning(ctx, cfg, cause)
	for _, want := range []string{"a newer Delta Agent stored settings", cause.Error(), "says offline because of it"} {
		if !strings.Contains(got, want) {
			t.Errorf("newer database: %q lacks %q", got, want)
		}
	}
}
