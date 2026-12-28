package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// The offline scrub opens a key locked with admins' passwords alone with an
// admin's name and password, and refuses a wrong password, an operator, an
// admin without a slot and an unknown name before reading a row.
func TestOfflineScrubOpensAPasswordsOnlyKeyAsAdmin(t *testing.T) {
	o, p := passwordsTestOrchestrator(t)
	ctx := context.Background()
	if _, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword}); err != nil {
		t.Fatal(err)
	}
	addAccount(t, o, "bob", userauth.RoleOperator, bobPassword)
	addAccount(t, o, "carol", userauth.RoleAdmin, "carol-password-1")
	if info := keyInfo(t, o); info.State != secretbox.KeyLocked || info.Token || len(info.Slots) != 1 {
		t.Fatalf("key file = %+v", info)
	}
	seedMaskTask(t, o.st, "tsk_offline", p.ID, "pw hunter2-passwords")
	path, _ := o.keyPath()
	keyBefore, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := *o.conf()

	// Without a password the key stays locked, as with the server stopped.
	if _, err := ScrubStoredTextOffline(ctx, cfg, o.st, nil, false, OfflineKey{}); !errors.Is(err, ErrSecretsLocked) {
		t.Fatalf("no password: err = %v", err)
	}
	for _, c := range []struct {
		name, user, password, want string
	}{
		{"wrong password", "ada", "not-adas-password", "does not open ada's slot"},
		{"operator", "bob", bobPassword, "bob is not an enabled admin"},
		{"admin without a slot", "carol", "carol-password-1", "holds no slot for them"},
		{"unknown account", "dave", "dave-password-1", `no account is named "dave"`},
		{"empty password", "ada", "", "no password"},
	} {
		_, err := ScrubStoredTextOffline(ctx, cfg, o.st, nil, false, OfflineKey{Username: c.user, Password: c.password})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: err = %v, want %q", c.name, err, c.want)
		}
		if c.password != "" && strings.Contains(err.Error(), c.password) {
			t.Fatalf("%s: the error repeats the password: %v", c.name, err)
		}
	}
	if msgs, _, _ := o.st.ListMessages(ctx, "run_tsk_offline", 0, 0); len(msgs) != 1 || msgs[0].Content != "pw hunter2-passwords" {
		t.Fatalf("a refused pass changed the message: %+v", msgs)
	}

	rep, err := ScrubStoredTextOffline(ctx, cfg, o.st, nil, false, OfflineKey{Username: "Ada", Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	if m := scrubResult(t, rep, store.ScrubMessages); m.Masked != 1 {
		t.Fatalf("masked %d messages, want 1: %+v", m.Masked, rep)
	}
	if msgs, _, _ := o.st.ListMessages(ctx, "run_tsk_offline", 0, 0); len(msgs) != 1 || msgs[0].Content != "pw [secret DB_PASS]" {
		t.Fatalf("stored %+v", msgs)
	}
	if keyAfter, _ := os.ReadFile(path); !bytes.Equal(keyBefore, keyAfter) {
		t.Fatal("the offline pass rewrote the key file")
	}
}

// The relock opens the key with an admin's slot: a new token keeps the
// slots and the operator's token opens it from then on.
func TestRelockKeyAsAdmin(t *testing.T) {
	o, _ := passwordsTestOrchestrator(t)
	ctx := context.Background()
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	path, _ := o.keyPath()
	box, err := secretbox.OpenSlot(path, ada.ID, adaPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := RelockKeyAsAdmin(ctx, o.st, path, "ada", "not-adas-password", "new-token"); err == nil || !strings.Contains(err.Error(), "does not open ada's slot") {
		t.Fatalf("wrong password: err = %v", err)
	}
	if err := RelockKeyAsAdmin(ctx, o.st, path, "ada", adaPassword, "new-token"); err != nil {
		t.Fatal(err)
	}
	got, err := secretbox.Load(path, "new-token")
	if err != nil || got.KeyID() != box.KeyID() {
		t.Fatalf("the new token: %v", err)
	}
	if _, err := OpenKeyAsAdmin(ctx, o.st, path, "ada", adaPassword); err != nil {
		t.Fatalf("ada's slot after the relock: %v", err)
	}

	// A plain key needs no password, so one is never taken as checked.
	if err := secretbox.Relock(path, "new-token", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeyAsAdmin(ctx, o.st, path, "ada", "anything-at-all"); err == nil || !strings.Contains(err.Error(), "without --user") {
		t.Fatalf("plain key: err = %v", err)
	}
}
