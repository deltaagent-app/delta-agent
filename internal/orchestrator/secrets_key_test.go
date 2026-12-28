package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/transcript"
)

const keyTestToken = "operator-token-of-the-test"

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// fastKDF makes the keys this test locks cheap to lock and unlock: at the
// production PBKDF2 cost every lock and unlock takes seconds under -race.
func fastKDF(t *testing.T) {
	t.Helper()
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
}

// useTokenHash configures o like a server whose config.toml holds only the
// SHA-256 of the operator token, with a cheap KDF (fastKDF).
func useTokenHash(t *testing.T, o *Orchestrator, token string) {
	t.Helper()
	fastKDF(t)
	cfg := *o.conf()
	cfg.Server.Token, cfg.Server.TokenSHA256 = "", tokenHash(token)
	o.cfg.Store(&cfg)
}

// forgetSecretsKey drops the opened key from memory, as a restart does.
func (o *Orchestrator) forgetSecretsKey() {
	o.vault.mu.Lock()
	o.vault.box, o.vault.plain = nil, false
	o.vault.refused, o.vault.refusedStamp = [sha256.Size]byte{}, keyStamp{}
	o.vault.mu.Unlock()
	o.vault.settled.Store(false)
	o.vault.tokenless.Store(false)
}

func liveTaskIn(t *testing.T, o *Orchestrator, id, projectID string) {
	t.Helper()
	now := time.Now().UTC()
	if err := o.st.CreateTask(context.Background(), model.Task{
		ID: id, ProjectID: projectID, Title: id, Prompt: "p", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskRunning, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

// The issue's acceptance test: with token_sha256, nothing an agent can read
// on disk opens a sealed value, and the server opens the key only with the
// token the human presents.
func TestSecretsKeyOpensOnlyWithTheOperatorsToken(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	useTokenHash(t, o, keyTestToken)
	p := createTestProject(t, o, "Vault", t.TempDir())
	other := createTestProject(t, o, "Plain", t.TempDir())
	path, err := o.keyPath()
	if err != nil {
		t.Fatal(err)
	}

	if s := o.SecretsKey(); s.State != "none" || !s.Protected {
		t.Fatalf("status before any key = %+v", s)
	}
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-locked")}); !errors.Is(err, ErrSecretsLocked) {
		t.Fatalf("CreateSecret before the token: err = %v, want ErrSecretsLocked", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a key file was created without the token: %v", err)
	}

	o.UnlockSecrets(keyTestToken)
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-locked")}); err != nil {
		t.Fatal(err)
	}
	if s := o.SecretsKey(); s.State != "open" || !s.Protected || s.Note != "" {
		t.Fatalf("status once open = %+v", s)
	}

	// What an agent can read: the key file, config.toml's hash and the
	// sealed column. None of it opens the value.
	if state, err := secretbox.Inspect(path); err != nil || state != secretbox.KeyLocked {
		t.Fatalf("key file state = %q, %v", state, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secretbox.New(raw); err == nil {
		t.Fatal("the key file's bytes work as a key")
	}
	for _, guess := range []string{"", tokenHash(keyTestToken)} {
		if _, err := secretbox.Load(path, guess); err == nil {
			t.Fatalf("Load(%q) opened the key", guess)
		}
	}
	rows, err := st.ListSecrets(ctx, p.ID)
	if err != nil || len(rows) != 1 || rows[0].SealedValue == "" || strings.Contains(rows[0].SealedValue, "hunter2") {
		t.Fatalf("stored secret = %+v, %v", rows, err)
	}

	// A restart forgets the key: values neither open nor count as
	// unreadable, and the agent's read waits for the human.
	o.forgetSecretsKey()
	if s := o.SecretsKey(); s.State != "locked" || !s.Protected || s.Note != noteWaiting {
		t.Fatalf("status after a restart = %+v", s)
	}
	list, err := o.ListSecrets(ctx, p.ID)
	if err != nil || len(list) != 1 || !list[0].Locked || list[0].Unreadable {
		t.Fatalf("ListSecrets while locked = %+v, %v", list, err)
	}
	liveTaskIn(t, o, "tsk_reader", p.ID)
	if _, err := o.ReadTaskSecret(ctx, Human, "tsk_reader", "DB_PASS"); !errors.Is(err, ErrSecretsLocked) {
		t.Fatalf("ReadTaskSecret while locked: err = %v", err)
	}
	if !o.maskBlocked(ctx, p.ID) || o.maskBlocked(ctx, other.ID) {
		t.Fatalf("maskBlocked = %v for the project with a secret, %v for the one without",
			o.maskBlocked(ctx, p.ID), o.maskBlocked(ctx, other.ID))
	}

	// A token that does not open the key leaves it locked and says so.
	o.UnlockSecrets("another-token")
	if s := o.SecretsKey(); s.State != "locked" || s.Note != noteWrongToken {
		t.Fatalf("status after a wrong token = %+v", s)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, "tsk_reader", "DB_PASS"); !errors.Is(err, ErrSecretsLocked) ||
		!strings.Contains(err.Error(), "secrets relock") {
		t.Fatalf("ReadTaskSecret after a wrong token: err = %v", err)
	}

	o.UnlockSecrets(keyTestToken)
	if got, err := o.ReadTaskSecret(ctx, Human, "tsk_reader", "DB_PASS"); err != nil || got != "hunter2-locked" {
		t.Fatalf("ReadTaskSecret once open = %q, %v", got, err)
	}
	if o.maskBlocked(ctx, p.ID) {
		t.Fatal("masking still waits once the key is open")
	}
}

// A plain key from before key slots keeps working under token_sha256 and is
// locked in place by the operator's first request, keeping every value.
func TestPlainKeyIsLockedByTheOperatorsToken(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Vault", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-plain")}); err != nil {
		t.Fatal(err)
	}
	path, _ := o.keyPath()
	if state, _ := secretbox.Inspect(path); state != secretbox.KeyPlain {
		t.Fatalf("auth off stores the key %q, want plain", state)
	}
	if s := o.SecretsKey(); s.State != "plain" || s.Protected || s.Note != noteAuthOff {
		t.Fatalf("status with auth off = %+v", s)
	}

	useTokenHash(t, o, keyTestToken)
	o.forgetSecretsKey()
	if o.maskBlocked(ctx, p.ID) {
		t.Fatal("a plain key counts as locked")
	}
	if got := o.maskerFor(ctx, p.ID).Mask("pw hunter2-plain"); got != "pw [secret DB_PASS]" {
		t.Fatalf("masked before the token = %q", got)
	}

	o.UnlockSecrets(keyTestToken)
	if state, _ := secretbox.Inspect(path); state != secretbox.KeyLocked {
		t.Fatalf("key file after the token = %q, want locked", state)
	}
	o.forgetSecretsKey()
	o.UnlockSecrets(keyTestToken)
	if got := o.maskerFor(ctx, p.ID).Mask("pw hunter2-plain"); got != "pw [secret DB_PASS]" {
		t.Fatalf("masked after the relock = %q", got)
	}
}

// A plaintext [server] token locks the key under itself, and the server
// opens it alone; the status says that is no protection from the agents.
func TestConfigTokenLocksButDoesNotProtect(t *testing.T) {
	fastKDF(t)
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	cfg := *o.conf()
	cfg.Server.Token = keyTestToken
	o.cfg.Store(&cfg)
	p := createTestProject(t, o, "Vault", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-config")}); err != nil {
		t.Fatal(err)
	}
	path, _ := o.keyPath()
	if state, _ := secretbox.Inspect(path); state != secretbox.KeyLocked {
		t.Fatalf("key file = %q, want locked", state)
	}
	o.forgetSecretsKey()
	if o.maskBlocked(ctx, p.ID) {
		t.Fatal("the config token did not open the key")
	}
	if s := o.SecretsKey(); s.State != "open" || s.Protected || s.Note != notePlainToken {
		t.Fatalf("status = %+v", s)
	}
}

// An edit made while the key is locked is refused, not applied over values
// it cannot read.
func TestUpdateConnectionRefusesWhileLocked(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	useTokenHash(t, o, keyTestToken)
	o.UnlockSecrets(keyTestToken)
	c := mustCreateConnection(t, o, ConnectionInput{
		Name: sp("stripe"), Kind: sp("api"), Env: map[string]*string{"STRIPE_KEY": sp("sk-locked")},
	})
	o.forgetSecretsKey()

	conns, err := o.ListConnections(ctx)
	if err != nil || len(conns) != 1 || !conns[0].Locked || conns[0].Unreadable {
		t.Fatalf("ListConnections while locked = %+v, %v", conns, err)
	}
	if _, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{Env: map[string]*string{"OTHER": sp("x")}}); !errors.Is(err, ErrSecretsLocked) {
		t.Fatalf("UpdateConnection while locked: err = %v", err)
	}
	o.UnlockSecrets(keyTestToken)
	conns, err = o.ListConnections(ctx)
	if err != nil || len(conns) != 1 || conns[0].Locked || strings.Join(conns[0].EnvKeys, ",") != "STRIPE_KEY" {
		t.Fatalf("ListConnections once open = %+v, %v", conns, err)
	}
}

// While the key is locked a queued task whose project holds sealed values
// waits; others are admitted as usual.
func TestQueueHoldsTasksThatNeedTheLockedKey(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	useTokenHash(t, o, keyTestToken)
	o.UnlockSecrets(keyTestToken)
	p := createTestProject(t, o, "Vault", t.TempDir())
	other := createTestProject(t, o, "Plain", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-queue")}); err != nil {
		t.Fatal(err)
	}
	queued := []model.Task{
		{ID: "tsk_needs", ProjectID: p.ID, AutoStart: true},
		{ID: "tsk_free", ProjectID: other.ID, AutoStart: true},
	}
	if held := o.applySecretsHolds(ctx, queued, nil); len(held) != 0 {
		t.Fatalf("held while open: %v", held)
	}
	o.forgetSecretsKey()
	held := o.applySecretsHolds(ctx, queued, map[string]bool{"tsk_usage": true})
	if !held["tsk_needs"] || held["tsk_free"] || !held["tsk_usage"] {
		t.Fatalf("held while locked = %v", held)
	}

	// A loaded connection's credentials count too; one the project opted
	// out of does not.
	c := func() *model.Connection {
		o.UnlockSecrets(keyTestToken)
		defer o.forgetSecretsKey()
		return mustCreateConnection(t, o, ConnectionInput{
			Name: sp("github"), Kind: sp("api"), Env: map[string]*string{"GH_TOKEN": sp("ghp_queue")},
		})
	}()
	if held := o.applySecretsHolds(ctx, queued, nil); !held["tsk_free"] {
		t.Fatalf("a connection's credentials did not hold: %v", held)
	}
	if err := o.st.SetConnectionOptOut(ctx, other.ID, c.ID, true); err != nil {
		t.Fatal(err)
	}
	if held := o.applySecretsHolds(ctx, queued, nil); held["tsk_free"] {
		t.Fatalf("an opted-out connection held the task: %v", held)
	}
}

// While the key is locked, a run's transcript waits rather than being
// stored unmasked; once the human's token opens the key it is stored masked.
func TestTailerWaitsForTheSecretsKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	useTokenHash(t, o, keyTestToken)
	o.UnlockSecrets(keyTestToken)

	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	p := createTestProject(t, o, "Vault", repo)
	const value = "sk_live_printed_while_locked"
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("STRIPE_KEY"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	o.forgetSecretsKey()

	const taskID, runID, session = "tsk_mask_wait", "run_mask_wait", "sess-mask-wait"
	logPath := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(repo, "/", "-"), session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"assistant","uuid":"a-1","timestamp":"2026-11-30T10:00:01Z","message":{"id":"msg_1","role":"assistant","model":"claude-opus-4-5","content":[{"type":"text","text":"The key is ` + value + `."}]}}` + "\n"
	if err := os.WriteFile(logPath, []byte(line), 0o644); err != nil {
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
	o.timing.tailTick = 100 * time.Millisecond
	o.attach(ctx, task, run, "pane_mask_wait")
	defer func() { _ = o.transition(taskID, model.TaskStopped, model.RunEnded, "stopped") }()

	// Three ticks of the tailer store nothing.
	time.Sleep(3 * o.timing.tailTick)
	msgs, _, err := st.ListMessages(ctx, runID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("stored %d message(s) while the key was locked: %+v", len(msgs), msgs)
	}

	o.UnlockSecrets(keyTestToken)
	deadline := time.Now().Add(testWaitBound(t))
	for len(msgs) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if msgs, _, err = st.ListMessages(ctx, runID, 0, 50); err != nil {
			t.Fatal(err)
		}
	}
	if len(msgs) != 1 || msgs[0].Content != "The key is [secret STRIPE_KEY]." {
		t.Fatalf("stored once open: %+v", msgs)
	}
}
