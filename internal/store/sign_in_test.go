package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSignInMethods(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	ada, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "ada", Email: "ada@example.test", Role: "admin"}, PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetUserByEmail(ctx, "ada@example.test"); err != nil || got.ID != ada.ID {
		t.Fatalf("by email: %v %v", got, err)
	}
	if _, err := s.GetUserByEmail(ctx, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an empty email matched: %v", err)
	}
	// Two accounts without an email are fine; two with one are not.
	bob, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "bob", Role: "viewer"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "cy", Role: "viewer"}}); err != nil {
		t.Fatalf("a second account without email: %v", err)
	}
	if _, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "dee", Email: "ada@example.test", Role: "viewer"}}); !errors.Is(err, ErrDuplicateEmail) {
		t.Fatalf("a taken email on create: %v", err)
	}
	taken := "ada@example.test"
	if _, err := s.UpdateUser(ctx, bob.ID, UserChange{Email: &taken}); !errors.Is(err, ErrDuplicateEmail) {
		t.Fatalf("a taken email on update: %v", err)
	}

	until := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Millisecond)
	rec, err := s.UpdateUser(ctx, bob.ID, UserChange{RecoveryUntil: &until})
	if err != nil || rec.RecoveryUntil == nil || !rec.RecoveryUntil.Equal(until) {
		t.Fatalf("recovery window: %+v %v", rec, err)
	}
	if rec, err = s.UpdateUser(ctx, bob.ID, UserChange{ClearRecovery: true}); err != nil || rec.RecoveryUntil != nil {
		t.Fatalf("closed window: %+v %v", rec, err)
	}

	// Bob has no password: his only passkey cannot go.
	pk, err := s.CreatePasskey(ctx, PasskeyRecord{UserID: bob.ID, CredentialID: "cred-1", PublicKey: "pub", Algorithm: -7,
		Passkey: model.Passkey{Name: "Laptop", RPID: "localhost", Discoverable: true}, Transports: []string{"internal", "hybrid"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreatePasskey(ctx, PasskeyRecord{UserID: ada.ID, CredentialID: "cred-1", PublicKey: "pub", Passkey: model.Passkey{RPID: "localhost"}}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("a credential registered twice: %v", err)
	}
	got, err := s.GetPasskeyByCredential(ctx, "cred-1")
	if err != nil || got.UserID != bob.ID || len(got.Transports) != 2 || !got.Discoverable {
		t.Fatalf("by credential: %+v %v", got, err)
	}
	if err := s.UsePasskey(ctx, pk.ID, 3, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.GetPasskeyByCredential(ctx, "cred-1"); got.SignCount != 3 || !got.BackedUp || got.LastUsedAt == nil {
		t.Fatalf("after use: %+v", got)
	}
	if _, err := s.RenamePasskey(ctx, ada.ID, pk.ID, "Stolen"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("renaming another's passkey: %v", err)
	}
	if got, err := s.RenamePasskey(ctx, bob.ID, pk.ID, "Phone"); err != nil || got.Name != "Phone" {
		t.Fatalf("rename: %+v %v", got, err)
	}
	if _, err := s.DeletePasskey(ctx, bob.ID, pk.ID); !errors.Is(err, ErrLastSignIn) {
		t.Fatalf("the last way in went: %v", err)
	}

	idn, err := s.CreateIdentity(ctx, IdentityRecord{UserID: bob.ID, Subject: "42", UserIdentity: model.UserIdentity{Issuer: "https://idp.example.test", Email: "bob@example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateIdentity(ctx, IdentityRecord{UserID: ada.ID, Subject: "42", UserIdentity: model.UserIdentity{Issuer: "https://idp.example.test"}}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("an identity linked twice: %v", err)
	}
	if got, err := s.GetIdentity(ctx, "https://idp.example.test", "42"); err != nil || got.UserID != bob.ID {
		t.Fatalf("identity: %+v %v", got, err)
	}
	counts, err := s.CountSignIns(ctx, "")
	if err != nil || counts[bob.ID] != (SignInCounts{Passkeys: 1, Identities: 1}) || counts[ada.ID] != (SignInCounts{}) {
		t.Fatalf("counts = %+v %v", counts, err)
	}
	// With an identity beside it, the passkey may go; then the identity is
	// the last way in.
	if _, err := s.DeletePasskey(ctx, bob.ID, pk.ID); err != nil {
		t.Fatalf("delete passkey: %v", err)
	}
	if _, err := s.DeleteIdentity(ctx, bob.ID, idn.ID); !errors.Is(err, ErrLastSignIn) {
		t.Fatalf("the last identity went: %v", err)
	}

	if _, err := s.CreatePasskey(ctx, PasskeyRecord{UserID: ada.ID, CredentialID: "cred-2", PublicKey: "pub", Passkey: model.Passkey{RPID: "localhost"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, ada.ID, "hash-x", "", model.SignInPasskey, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	sessions, _, err := s.ListSessions(ctx, ada.ID, time.Now())
	if err != nil || len(sessions) != 1 || sessions[0].Method != model.SignInPasskey {
		t.Fatalf("sessions = %+v %v", sessions, err)
	}
	if err := s.DeleteUser(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetIdentity(ctx, "https://idp.example.test", "42"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted account's identity stayed: %v", err)
	}

	if _, err := s.GetAuthSecret(ctx, "oidc_client_secret"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no secret yet: %v", err)
	}
	if err := s.SetAuthSecret(ctx, "oidc_client_secret", "sealed-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAuthSecret(ctx, "oidc_client_secret", "sealed-2"); err != nil {
		t.Fatal(err)
	}
	if a, err := s.GetAuthSecret(ctx, "oidc_client_secret"); err != nil || a.Sealed != "sealed-2" {
		t.Fatalf("secret = %+v %v", a, err)
	}
	if err := s.DeleteAuthSecret(ctx, "oidc_client_secret"); err != nil {
		t.Fatal(err)
	}
}
