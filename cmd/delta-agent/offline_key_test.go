package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// The commands that run without the server open a secrets key locked with
// admins' passwords alone with --user and an admin's password.

const (
	offlineValue    = "sk_live_offline_value"
	offlineAdaPass  = "ada-password-1"
	offlineBobPass  = "bob-password-1"
	offlineWrongPwd = "not-adas-password"
)

// passwordsOnlyInstance is a stopped instance with user accounts and no
// token_sha256: ada (admin, whose slot alone locks the key), bob (operator)
// and carol (admin without a slot), a project secret sealed with the key and
// a message that holds its value.
func passwordsOnlyInstance(t *testing.T) (config.Config, *store.Store, string) {
	t.Helper()
	ctx := context.Background()
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	t.Cleanup(userauth.SetTestIterations(1000))
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir = dir
	cfg.Server.DB = filepath.Join(dir, "delta-agent.db")
	cfg.Storage.BackupDir = filepath.Join(dir, "backups")
	st, err := store.Open(cfg.Server.DB, storeOptions(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	users := map[string]store.UserRecord{}
	for _, u := range []struct{ name, role, password string }{
		{"ada", userauth.RoleAdmin, offlineAdaPass},
		{"bob", userauth.RoleOperator, offlineBobPass},
		{"carol", userauth.RoleAdmin, "carol-password-1"},
	} {
		hash, err := userauth.HashPassword(u.password)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := st.CreateUser(ctx, store.UserRecord{User: model.User{Username: u.name, Role: u.role}, PasswordHash: hash})
		if err != nil {
			t.Fatal(err)
		}
		users[u.name] = *rec
	}
	keyPath := filepath.Join(dir, secretbox.KeyFile)
	box, err := secretbox.Generate()
	if err != nil {
		t.Fatal(err)
	}
	ada := users["ada"]
	slot := secretbox.Slot{ID: ada.ID, Kind: secretbox.SlotPassword, Tag: orchestrator.KeySlotTag(ada.PasswordHash)}
	if err := secretbox.LockWithSlot(keyPath, box, slot, offlineAdaPass); err != nil {
		t.Fatal(err)
	}
	p, err := st.CreateProject(ctx, model.Project{Name: "Vault", Path: dir})
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal(offlineValue)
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
		ID: "tsk_off", ProjectID: p.ID, Title: "t", Prompt: "p", RepoPath: dir, AgentKind: "claude",
		Status: model.TaskReview, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_off", TaskID: "tsk_off", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_off", Role: model.RoleAssistant, Kind: model.KindText, Content: "key=" + offlineValue,
	}); err != nil {
		t.Fatal(err)
	}
	return cfg, st, keyPath
}

func offlineMessage(t *testing.T, st *store.Store) string {
	t.Helper()
	msgs, _, err := st.ListMessages(context.Background(), "run_off", 0, 0)
	if err != nil || len(msgs) != 1 {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	return msgs[0].Content
}

// The issue's acceptance test: `delta-agent secrets scrub --user ada` masks
// with the key no token opens, and a wrong password, an operator's, an
// admin's without a slot, or none, is refused without printing a value or
// the password.
func TestScrubOpensAPasswordsOnlyKeyWithAnAdminPassword(t *testing.T) {
	ctx := context.Background()
	cfg, st, keyPath := passwordsOnlyInstance(t)
	keyBefore, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	scrub := func(key orchestrator.OfflineKey) (string, error) {
		var out bytes.Buffer
		err := scrubStoredText(ctx, cfg, st, log, false, key, &out)
		text := out.String()
		if err != nil {
			text += err.Error()
		}
		if strings.Contains(text, offlineValue) {
			t.Fatalf("the value was printed:\n%s", text)
		}
		if key.Password != "" && strings.Contains(text, key.Password) {
			t.Fatalf("the password was printed:\n%s", text)
		}
		return text, err
	}

	if text, err := scrub(orchestrator.OfflineKey{}); err == nil || !strings.Contains(text, "only admins' passwords open it: give an admin's name with --user") {
		t.Fatalf("without a password: %s", text)
	}
	for _, c := range []struct {
		user, password, want string
	}{
		{"ada", offlineWrongPwd, "does not open ada's slot"},
		{"bob", offlineBobPass, "bob is not an enabled admin"},
		{"carol", "carol-password-1", "holds no slot for them"},
		{"ada", "", "no password"},
	} {
		if text, err := scrub(orchestrator.OfflineKey{Username: c.user, Password: c.password}); err == nil || !strings.Contains(text, c.want) {
			t.Fatalf("%s: err = %v, output:\n%s", c.user, err, text)
		}
	}
	if got := offlineMessage(t, st); got != "key="+offlineValue {
		t.Fatalf("a refused scrub changed the message: %q", got)
	}

	text, err := scrub(orchestrator.OfflineKey{Username: "ada", Password: offlineAdaPass})
	if err != nil {
		t.Fatalf("scrub --user ada: %v\n%s", err, text)
	}
	if !strings.Contains(text, "OK    masked 1 row(s)") {
		t.Fatalf("output:\n%s", text)
	}
	if got := offlineMessage(t, st); got != "key=[secret STRIPE_KEY]" {
		t.Fatalf("stored %q", got)
	}
	if keyAfter, _ := os.ReadFile(keyPath); !bytes.Equal(keyBefore, keyAfter) {
		t.Fatal("the scrub rewrote the key file")
	}
}

// `delta-agent secrets relock --user ada` gives a passwords-only key an
// operator token, keeping ada's slot; a wrong password changes nothing.
func TestRelockWithAnAdminPassword(t *testing.T) {
	cfg, st, keyPath := passwordsOnlyInstance(t)
	before, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = relockSecrets(cfg, strings.NewReader(offlineWrongPwd+"\nnew-token\n"), &out, "ada")
	if err == nil || !strings.Contains(err.Error(), "does not open ada's slot") || strings.Contains(err.Error(), offlineWrongPwd) {
		t.Fatalf("wrong password: err = %v", err)
	}
	if after, _ := os.ReadFile(keyPath); !bytes.Equal(before, after) {
		t.Fatal("a refused relock changed the key file")
	}

	out.Reset()
	if err := relockSecrets(cfg, strings.NewReader(offlineAdaPass+"\nnew-token\n"), &out, "ada"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "locked with the new token") || !strings.Contains(out.String(), "Admins' passwords and passkeys keep opening it") {
		t.Fatalf("output = %s", out.String())
	}
	if strings.Contains(out.String(), offlineAdaPass) || strings.Contains(out.String(), "new-token") {
		t.Fatalf("the output repeats a secret: %s", out.String())
	}
	info, err := secretbox.Describe(keyPath)
	if err != nil || !info.Token || len(info.Slots) != 1 {
		t.Fatalf("key file = %+v, %v", info, err)
	}
	if _, err := secretbox.Load(keyPath, "new-token"); err != nil {
		t.Fatalf("the new token: %v", err)
	}

	// The new token opens the key offline once token_sha256 holds its hash,
	// as the relock says; before that the scrub says so.
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	out.Reset()
	err = scrubStoredText(ctx, cfg, st, log, true, orchestrator.OfflineKey{Token: "new-token"}, &out)
	if err == nil || !strings.Contains(err.Error(), "only once [server] token_sha256 holds its SHA-256") {
		t.Fatalf("token without token_sha256: err = %v", err)
	}
	cfg.Server.TokenSHA256 = sha("new-token")
	out.Reset()
	if err := scrubStoredText(ctx, cfg, st, log, true, orchestrator.OfflineKey{Token: "new-token"}, &out); err != nil {
		t.Fatalf("token with token_sha256: %v\n%s", err, out.String())
	}
}

// `delta-agent restore --user ada` checks that the locked key opens the
// backup's values, and a refused password stops it before anything changes.
func TestRestoreChecksALockedKeyWithAnAdminPassword(t *testing.T) {
	ctx := context.Background()
	cfg, st, keyPath := passwordsOnlyInstance(t)
	backup := filepath.Join(cfg.Storage.BackupDir, "delta-agent-20261216-100000.db")
	if err := st.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	var out bytes.Buffer
	if err := restore(ctx, cfg, restoreArgs{backup: backup, checkOnly: true}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "cannot check") || !strings.Contains(out.String(), "run this again with --user NAME") {
		t.Fatalf("without --user:\n%s", out.String())
	}

	out.Reset()
	err := restore(ctx, cfg, restoreArgs{backup: backup, user: "ada", password: offlineWrongPwd}, &out)
	if err == nil || !strings.Contains(err.Error(), "does not open ada's slot") || strings.Contains(out.String()+err.Error(), offlineWrongPwd) {
		t.Fatalf("wrong password: err = %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "restored") {
		t.Fatalf("restored with a refused password:\n%s", out.String())
	}

	out.Reset()
	if err := restore(ctx, cfg, restoreArgs{backup: backup, user: "ada", password: offlineAdaPass}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OK    ada's password opens the secrets key", "OK    " + keyPath + " opens the backup's 1 sealed", "OK    restored"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output lacks %q:\n%s", want, out.String())
		}
	}

	// Another key under the same slot: the check says so.
	box, err := secretbox.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	ro, err := store.OpenReadOnly(ctx, cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	ada, err := ro.GetUserByUsername(ctx, "ada")
	_ = ro.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretbox.LockWithSlot(keyPath, box, secretbox.Slot{ID: ada.ID, Kind: secretbox.SlotPassword}, offlineAdaPass); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := restore(ctx, cfg, restoreArgs{backup: backup, checkOnly: true, user: "ada", password: offlineAdaPass}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "does not open the backup's 1 sealed") {
		t.Fatalf("another key:\n%s", out.String())
	}
}

// On a terminal the password is asked for once, with echo off meanwhile,
// and never written back.
func TestReadAdminPassword(t *testing.T) {
	var prompt bytes.Buffer
	var echoes []bool
	pw, err := readAdminPassword(bufio.NewReader(strings.NewReader(offlineAdaPass+"\n")), &prompt, true,
		func(on bool) { echoes = append(echoes, on) }, "ada")
	if err != nil || pw != offlineAdaPass {
		t.Fatalf("readAdminPassword = %q, %v", pw, err)
	}
	if !strings.Contains(prompt.String(), "Password for ada: ") || strings.Contains(prompt.String(), offlineAdaPass) {
		t.Fatalf("prompt = %q", prompt.String())
	}
	if len(echoes) != 2 || echoes[0] || !echoes[1] {
		t.Fatalf("echo calls = %v, want off then on", echoes)
	}
	if _, err := readAdminPassword(bufio.NewReader(strings.NewReader("\n")), io.Discard, false, nil, "ada"); err == nil {
		t.Fatal("an empty line was taken as a password")
	}
	if _, err := readAdminPassword(bufio.NewReader(strings.NewReader("")), io.Discard, false, nil, "ada"); err == nil {
		t.Fatal("no line was taken as a password")
	}
}
