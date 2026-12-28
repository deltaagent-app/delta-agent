package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// Accounts without token_sha256 lock the key with admins' passwords alone.

// passwordsTestOrchestrator is a server without an operator token whose
// project holds a secret sealed with a plain key, as before accounts.
func passwordsTestOrchestrator(t *testing.T) (*Orchestrator, model.Project) {
	t.Helper()
	fastKDF(t)
	t.Cleanup(userauth.SetTestIterations(1000))
	o, _ := newTestOrchestrator(t)
	p := createTestProject(t, o, "Vault", t.TempDir())
	if _, err := o.CreateSecret(context.Background(), p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-passwords")}); err != nil {
		t.Fatal(err)
	}
	return o, *p
}

func keyInfo(t *testing.T, o *Orchestrator) secretbox.KeyInfo {
	t.Helper()
	path, err := o.keyPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := secretbox.Describe(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// addAccount creates an account in the store alone, as `delta-agent user add`
// does: the server never sees its password.
func addAccount(t *testing.T, o *Orchestrator, username, role, password string) model.User {
	t.Helper()
	hash, err := userauth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := o.st.CreateUser(context.Background(), store.UserRecord{
		User: model.User{Username: username, Role: role}, PasswordHash: hash,
	})
	if err != nil {
		t.Fatal(err)
	}
	o.users.clear()
	return rec.User
}

// readSecret reads the project's secret as a new live task of it does.
func readSecret(t *testing.T, o *Orchestrator, projectID string) {
	t.Helper()
	id := fmt.Sprintf("tsk_reader_%d", readers.Add(1))
	liveTaskIn(t, o, id, projectID)
	v, err := o.ReadTaskSecret(context.Background(), AgentCaller(id), id, "DB_PASS")
	if err != nil || v != "hunter2-passwords" {
		t.Fatalf("ReadTaskSecret = %q, %v", v, err)
	}
}

var readers atomic.Int64

// The issue's acceptance test: the first admin made through the server
// locks the plain key with their password alone; after a restart it stays
// locked on disk and opens with an admin's password sign-in, an operator's
// or the plaintext path opening nothing.
func TestFirstAdminLocksTheKeyWithTheirPassword(t *testing.T) {
	o, p := passwordsTestOrchestrator(t)
	ctx := context.Background()
	if s := o.SecretsKey(); s.State != "plain" || s.PasswordsOnly || s.Note != noteAuthOff {
		t.Fatalf("status before accounts = %+v", s)
	}

	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	if info := keyInfo(t, o); info.State != secretbox.KeyLocked || info.Token || len(info.Slots) != 1 || info.Slots[0].ID != ada.ID {
		t.Fatalf("key file after the first admin = %+v", info)
	}
	s := o.SecretsKeyFor(ctx, ada.ID)
	if s.State != "open" || !s.Protected || !s.PasswordsOnly || !s.OwnSlot || s.Lockable || s.Note != msgKeyPasswordsOnly.Text(nil) {
		t.Fatalf("status once locked = %+v", s)
	}
	readSecret(t, o, p.ID)
	bob, err := o.CreateUser(ctx, CreateUserInput{Username: "bob", Role: userauth.RoleOperator, Password: bobPassword})
	if err != nil {
		t.Fatal(err)
	}

	o.forgetSecretsKey()
	s = o.SecretsKey()
	if s.State != "locked" || !s.Protected || !s.PasswordsOnly || s.Note != msgKeyPasswordsWaiting.Text(nil) {
		t.Fatalf("status after a restart = %+v", s)
	}
	queued := []model.Task{{ID: "tsk_needs", ProjectID: p.ID, AutoStart: true}}
	if held := o.applySecretsHolds(ctx, queued, nil); !held["tsk_needs"] {
		t.Fatalf("not held while locked: %v", held)
	}
	if !o.maskBlocked(ctx, p.ID) {
		t.Fatal("masking does not wait for the locked key")
	}
	signIn(t, o, "bob", bobPassword)
	if o.SecretsKey().State != "locked" || o.SecretsKeyFor(ctx, bob.ID).Lockable {
		t.Fatal("an operator's sign-in opened the key, or may lock it")
	}
	signIn(t, o, "ada", adaPassword)
	if s := o.SecretsKey(); s.State != "open" {
		t.Fatalf("after ada's sign-in = %+v", s)
	}
	if held := o.applySecretsHolds(ctx, queued, nil); len(held) != 0 {
		t.Fatalf("held once open: %v", held)
	}
	readSecret(t, o, p.ID)

	var locked []model.TimelineEvent
	events, err := o.st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == "secrets.locked" {
			locked = append(locked, e)
		}
	}
	if len(locked) != 1 || locked[0].ActorID != ada.ID {
		t.Fatalf("secrets.locked events = %+v", locked)
	}
}

// Accounts made beside the server (`delta-agent user add`) leave the key plain
// until an admin's password reaches the server: until then the status says
// what locking it will mean, and the panel's password field locks it.
func TestRecoveryRiskIsShownBeforeTheLock(t *testing.T) {
	o, p := passwordsTestOrchestrator(t)
	ctx := context.Background()
	ada := addAccount(t, o, "ada", userauth.RoleAdmin, adaPassword)
	bob := addAccount(t, o, "bob", userauth.RoleOperator, bobPassword)

	s := o.SecretsKeyFor(ctx, ada.ID)
	if s.State != "plain" || s.Protected || !s.PasswordsOnly || !s.Lockable || s.Note != msgKeyPasswordsPending.Text(nil) {
		t.Fatalf("status before the lock = %+v", s)
	}
	if o.SecretsKeyFor(ctx, bob.ID).Lockable {
		t.Fatal("an operator may lock the key")
	}
	// The plaintext path is a no-op without a token: nothing locks it but
	// a password.
	o.UnlockSecrets("some-token")
	if keyInfo(t, o).State != secretbox.KeyPlain {
		t.Fatal("a token locked the key")
	}
	var c *ConflictError
	if _, err := o.UnlockSecretsAs(ctx, bob.ID, bobPassword); !errors.As(err, &c) {
		t.Fatalf("an operator's password: %v", err)
	}
	if _, err := o.UnlockSecretsAs(ctx, ada.ID, "wrong-password"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a wrong password: %v", err)
	}
	got, err := o.UnlockSecretsAs(ctx, ada.ID, adaPassword)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "open" || !got.OwnSlot || got.Lockable {
		t.Fatalf("after the panel's lock = %+v", got)
	}
	if info := keyInfo(t, o); info.Token || len(info.Slots) != 1 {
		t.Fatalf("key file = %+v", info)
	}
	readSecret(t, o, p.ID)

	// A second admin's password opens it too, from the panel while it is
	// open, which is one more way back in.
	carol := addAccount(t, o, "carol", userauth.RoleAdmin, "carol-password")
	if !o.SecretsKeyFor(ctx, carol.ID).Lockable {
		t.Fatal("an admin without a slot is not offered one")
	}
	if _, err := o.UnlockSecretsAs(ctx, carol.ID, "carol-password"); err != nil {
		t.Fatal(err)
	}
	if ids := slotIDs(t, o); !ids[ada.ID] || !ids[carol.ID] {
		t.Fatalf("slots = %v", ids)
	}
}

// With no key yet, the first admin's password writes one locked from the
// start: no value is ever sealed with a plain key.
func TestFirstAdminCreatesALockedKey(t *testing.T) {
	fastKDF(t)
	t.Cleanup(userauth.SetTestIterations(1000))
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	if _, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword}); err != nil {
		t.Fatal(err)
	}
	if info := keyInfo(t, o); info.State != secretbox.KeyLocked || info.Token || len(info.Slots) != 1 {
		t.Fatalf("key file = %+v", info)
	}
	p := createTestProject(t, o, "Vault", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-passwords")}); err != nil {
		t.Fatal(err)
	}
	o.forgetSecretsKey()
	signIn(t, o, "ada", adaPassword)
	readSecret(t, o, p.ID)
}

// A plaintext [server] token keeps opening the key until an admin's slot
// does; then its wrapping goes, so the token in config.toml opens nothing,
// at once or at the next start.
func TestPlaintextTokenStopsOpeningTheKey(t *testing.T) {
	o, p := passwordsTestOrchestrator(t)
	ctx := context.Background()
	path, _ := o.keyPath()
	// The secret was sealed with a plain key; lock it under a plaintext
	// token as a server with [server] token does.
	if err := secretbox.Relock(path, "", keyTestToken); err != nil {
		t.Fatal(err)
	}
	cfg := *o.conf()
	cfg.Server.Token = keyTestToken
	o.cfg.Store(&cfg)
	o.forgetSecretsKey()

	ada := addAccount(t, o, "ada", userauth.RoleAdmin, adaPassword)
	if _, err := o.sealer(); err != nil {
		t.Fatalf("the plaintext token does not open the key: %v", err)
	}
	s := o.SecretsKey()
	if s.State != "open" || s.Protected || !s.PasswordsOnly || s.Note != msgKeyPasswordsConfigToken.Text(nil) {
		t.Fatalf("status under the plaintext token = %+v", s)
	}
	signIn(t, o, "ada", adaPassword)
	if info := keyInfo(t, o); info.Token || len(info.Slots) != 1 {
		t.Fatalf("key file after ada's sign-in = %+v", info)
	}
	if s := o.SecretsKey(); s.State != "open" || !s.Protected {
		t.Fatalf("status once retired = %+v", s)
	}

	o.forgetSecretsKey()
	o.UnlockSecrets(keyTestToken)
	if o.SecretsKey().State != "locked" || !o.maskBlocked(ctx, p.ID) {
		t.Fatal("the plaintext token opened the key after a restart")
	}
	signIn(t, o, "ada", adaPassword)
	readSecret(t, o, p.ID)

	// A file that still has the wrapping beside a slot (made before this
	// build) loses it at the next start, and that start keeps the key open.
	if err := secretbox.WrapToken(path, o.openedBox(), keyTestToken); err != nil {
		t.Fatal(err)
	}
	o.forgetSecretsKey()
	o.PruneKeySlots(ctx)
	if info := keyInfo(t, o); info.Token || len(info.Slots) != 1 {
		t.Fatalf("key file after the start = %+v", info)
	}
	if o.SecretsKey().State != "open" {
		t.Fatal("the start lost the key it opened with the plaintext token")
	}
	if !o.SecretsKeyFor(ctx, ada.ID).OwnSlot {
		t.Fatal("ada's slot went with the token")
	}
}

// Nothing takes away the last password that opens a key locked with
// admins' passwords alone: the account change is refused until another
// admin's password opens it too.
func TestLastPasswordThatOpensTheKeyStays(t *testing.T) {
	o, _ := passwordsTestOrchestrator(t)
	ctx := context.Background()
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	carol := addAccount(t, o, "carol", userauth.RoleAdmin, "carol-password")
	var c *ConflictError
	off := true
	for name, change := range map[string]func() error{
		"demote": func() error {
			_, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Role: sp(userauth.RoleOperator)})
			return err
		},
		"disable": func() error { _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Disabled: &off}); return err },
		"delete":  func() error { return o.DeleteUser(ctx, ada.ID) },
	} {
		if err := change(); !errors.As(err, &c) {
			t.Fatalf("%s the last slot holder: %v", name, err)
		}
	}
	o.forgetSecretsKey()
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Password: sp("ada-password-2")}); !errors.As(err, &c) {
		t.Fatalf("reset the last password while locked: %v", err)
	}
	if ids := slotIDs(t, o); !ids[ada.ID] || len(ids) != 1 {
		t.Fatalf("slots after the refusals = %v", ids)
	}
	// Her own change opens the key with the current password first.
	if _, err := o.ChangeOwnPassword(ctx, ada.ID, adaPassword, "ada-password-2", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := secretbox.OpenSlot(keyPathOf(t, o), ada.ID, "ada-password-2"); err != nil {
		t.Fatalf("the new password: %v", err)
	}

	// Once carol's password opens it too, ada may go.
	signIn(t, o, "carol", "carol-password")
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Role: sp(userauth.RoleOperator)}); err != nil {
		t.Fatal(err)
	}
	if ids := slotIDs(t, o); ids[ada.ID] || !ids[carol.ID] {
		t.Fatalf("slots after ada's demotion = %v", ids)
	}

	// What changed beside the server: the prune keeps the last slot rather
	// than leave nothing that opens the key.
	hash, err := userauth.HashPassword("carol-password-cli")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.UpdateUser(ctx, carol.ID, store.UserChange{PasswordHash: &hash}); err != nil {
		t.Fatal(err)
	}
	o.PruneKeySlots(ctx)
	if ids := slotIDs(t, o); !ids[carol.ID] {
		t.Fatalf("the prune dropped the last slot: %v", ids)
	}
}

func keyPathOf(t *testing.T, o *Orchestrator) string {
	t.Helper()
	path, err := o.keyPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// Setting token_sha256 is the way back in: once an admin's password opens a
// key locked with passwords alone, the next request with the operator token
// wraps it under that token too.
func TestTokenHashBecomesTheWayBackIn(t *testing.T) {
	o, p := passwordsTestOrchestrator(t)
	ctx := context.Background()
	if _, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword}); err != nil {
		t.Fatal(err)
	}
	useTokenHash(t, o, keyTestToken)
	o.forgetSecretsKey()
	s := o.SecretsKey()
	if s.State != "locked" || !s.PasswordsOnly || s.Note != msgKeyTokenPendingLocked.Text(nil) {
		t.Fatalf("status with token_sha256 set = %+v", s)
	}
	o.UnlockSecrets(keyTestToken)
	if o.SecretsKey().State != "locked" {
		t.Fatal("the token opened a key it does not wrap")
	}
	if o.SecretsKey().Note == noteWrongToken {
		t.Fatal("the token counts as wrong")
	}

	signIn(t, o, "ada", adaPassword)
	if s := o.SecretsKey(); s.State != "open" || s.Note != msgKeyTokenPending.Text(nil) {
		t.Fatalf("status once open = %+v", s)
	}
	o.UnlockSecrets("not-the-operator-token")
	if keyInfo(t, o).Token {
		t.Fatal("another token was wrapped")
	}
	o.UnlockSecrets(keyTestToken)
	if !keyInfo(t, o).Token {
		t.Fatal("the operator's token was not wrapped")
	}
	if s := o.SecretsKey(); s.PasswordsOnly || s.Note != "" {
		t.Fatalf("status with the token wrapped = %+v", s)
	}

	o.forgetSecretsKey()
	o.UnlockSecrets(keyTestToken)
	readSecret(t, o, p.ID)
}

// A database restored from before an admin's new password: the slot was
// made with the newer one, so setting the account back to it (as
// `delta-agent user passwd` does) opens the key, and the slot is wrapped anew.
func TestSlotOfAnEarlierPasswordOpensAfterARestore(t *testing.T) {
	o, p := passwordsTestOrchestrator(t)
	ctx := context.Background()
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	// The restored database holds an older password: the slot's tag no
	// longer matches, and the prune keeps it, being the last.
	older, err := userauth.HashPassword("ada-older-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.UpdateUser(ctx, ada.ID, store.UserChange{PasswordHash: &older}); err != nil {
		t.Fatal(err)
	}
	o.forgetSecretsKey()
	o.PruneKeySlots(ctx)
	signIn(t, o, "ada", "ada-older-password")
	if o.SecretsKey().State != "locked" {
		t.Fatal("an older password opened the key")
	}
	again, err := userauth.HashPassword(adaPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.UpdateUser(ctx, ada.ID, store.UserChange{PasswordHash: &again}); err != nil {
		t.Fatal(err)
	}
	o.users.clear()
	signIn(t, o, "ada", adaPassword)
	if o.SecretsKey().State != "open" || !o.SecretsKeyFor(ctx, ada.ID).OwnSlot {
		t.Fatal("the slot's own password did not open the key")
	}
	readSecret(t, o, p.ID)
}
