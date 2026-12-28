package orchestrator

import (
	"context"
	"errors"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/webauthn"
	"deltaagent.app/delta-agent/internal/webauthn/webauthntest"
)

// passkeyKeyOrchestrator is a server without an operator token whose key is
// locked with the password of its admin ada alone, and a project with a
// secret. ada is past her recovery window, so her password asks for a
// passkey once she has one.
func passkeyKeyOrchestrator(t *testing.T) (*Orchestrator, model.Project, *model.User) {
	t.Helper()
	o, p := passwordsTestOrchestrator(t)
	ctx := context.Background()
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.UpdateUser(ctx, ada.ID, store.UserChange{ClearRecovery: true}); err != nil {
		t.Fatal(err)
	}
	return o, p, ada
}

func prfAuthenticator() *webauthntest.Authenticator {
	a := webauthntest.New(testSite.Origin)
	a.PRF = true
	return a
}

// addPasskey registers a passkey and returns what the browser is told.
func addPasskey(t *testing.T, o *Orchestrator, a *webauthntest.Authenticator, userID string) *AddedPasskey {
	t.Helper()
	ctx := context.Background()
	created, err := o.BeginPasskeyRegistration(ctx, userID, testSite)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.Create(created.Options)
	if err != nil {
		t.Fatal(err)
	}
	added, err := o.FinishPasskeyRegistration(ctx, userID, testSite, RegisterPasskeyInput{Flow: created.Flow, Name: "Laptop", Credential: resp})
	if err != nil {
		t.Fatal(err)
	}
	return added
}

// useKeyPasskey answers BeginKeyPasskey with a, as the panel does.
func useKeyPasskey(t *testing.T, o *Orchestrator, a *webauthntest.Authenticator, userID, passkey string) (*SecretsKeyStatus, error) {
	t.Helper()
	ch, err := o.BeginKeyPasskey(context.Background(), userID, passkey, testSite)
	if err != nil {
		return nil, err
	}
	resp, err := a.Get(ch.Options)
	if err != nil {
		t.Fatal(err)
	}
	return o.FinishKeyPasskey(context.Background(), userID, testSite, ch.Flow, resp)
}

// keyPasskey adds a passkey that opens the key.
func keyPasskey(t *testing.T, o *Orchestrator, a *webauthntest.Authenticator, userID string) *AddedPasskey {
	t.Helper()
	added := addPasskey(t, o, a, userID)
	if added.OpensKey || !added.ConfirmKey {
		t.Fatalf("a passkey that gives its secret later = %+v", added)
	}
	if _, err := useKeyPasskey(t, o, a, userID, added.ID); err != nil {
		t.Fatal(err)
	}
	if !hasPasskeySlot(t, o, userID, added.ID) {
		t.Fatal("the confirmed passkey holds no slot")
	}
	return added
}

func hasPasskeySlot(t *testing.T, o *Orchestrator, userID, passkey string) bool {
	t.Helper()
	return slices.ContainsFunc(keyInfo(t, o).Slots, passkeySlot(userID, passkey))
}

func hasPasswordSlot(t *testing.T, o *Orchestrator, userID string) bool {
	t.Helper()
	return slices.ContainsFunc(keyInfo(t, o).Slots, OwnPasswordSlot(userID))
}

// passkeySignIn signs in with a's passkey alone.
func passkeySignIn(t *testing.T, o *Orchestrator, a *webauthntest.Authenticator) {
	t.Helper()
	ctx := context.Background()
	ch, err := o.BeginPasskeySignIn(ctx, testSite)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := a.Get(ch.Options)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := o.FinishPasskeySignIn(ctx, testSite, ch.Flow, resp, "test"); err != nil || res.Token == "" {
		t.Fatalf("passkey sign-in: %+v %v", res, err)
	}
}

// The issue's acceptance test: after a restart an admin's passkey opens the
// locked key at their sign-in, with no password and no operator token, and
// the tasks waiting for it may start.
func TestPasskeyOpensTheKeyAfterARestart(t *testing.T) {
	o, p, ada := passkeyKeyOrchestrator(t)
	ctx := context.Background()
	a := prfAuthenticator()
	added := keyPasskey(t, o, a, ada.ID)
	keys, err := o.ListOwnPasskeys(ctx, ada.ID)
	if err != nil || len(keys) != 1 || !keys[0].OpensKey {
		t.Fatalf("passkeys = %+v, %v", keys, err)
	}

	o.forgetSecretsKey()
	s := o.SecretsKeyFor(ctx, ada.ID)
	if s.State != "locked" || s.Slots != 1 || s.PasskeySlots != 1 || !slices.Equal(s.OwnPasskeyHosts, []string{"localhost"}) {
		t.Fatalf("status after a restart = %+v", s)
	}
	queued := []model.Task{{ID: "tsk_needs", ProjectID: p.ID, AutoStart: true}}
	if held := o.applySecretsHolds(ctx, queued, nil); !held["tsk_needs"] {
		t.Fatalf("not held while locked: %v", held)
	}

	passkeySignIn(t, o, a)
	if s := o.SecretsKey(); s.State != "open" {
		t.Fatalf("after the passkey sign-in = %+v", s)
	}
	if held := o.applySecretsHolds(ctx, queued, nil); len(held) != 0 {
		t.Fatalf("held once open: %v", held)
	}
	readSecret(t, o, p.ID)

	events, err := o.st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var unlocked []model.TimelineEvent
	for _, e := range events {
		if e.Type == "secrets.unlocked" {
			unlocked = append(unlocked, e)
		}
	}
	if len(unlocked) != 1 || unlocked[0].ActorID != ada.ID || unlocked[0].Payload["via"] != "passkey" || unlocked[0].Payload["passkey"] != added.ID {
		t.Fatalf("secrets.unlocked events = %+v", unlocked)
	}
}

// Under token_sha256 a passkey opens the key beside the operator's token.
func TestPasskeyOpensATokensKey(t *testing.T) {
	o, ada, _ := slotTestOrchestrator(t)
	a := prfAuthenticator()
	a.PRFAtCreate = true
	added := addPasskey(t, o, a, ada.ID)
	if !added.OpensKey || added.ConfirmKey {
		t.Fatalf("a passkey that gives its secret at once = %+v", added)
	}
	o.forgetSecretsKey()
	passkeySignIn(t, o, a)
	if s := o.SecretsKey(); s.State != "open" || s.PasskeySlots != 1 || s.PasswordsOnly {
		t.Fatalf("status = %+v", s)
	}
	o.forgetSecretsKey()
	o.UnlockSecrets(keyTestToken)
	if o.SecretsKey().State != "open" {
		t.Fatal("the operator's token no longer opens the key")
	}
}

// A passkey without the extension, or of someone who may not open the key,
// signs in as before and opens nothing.
func TestPasskeysThatOpenNothing(t *testing.T) {
	o, _, ada := passkeyKeyOrchestrator(t)
	ctx := context.Background()
	plain := webauthntest.New(testSite.Origin)
	added := addPasskey(t, o, plain, ada.ID)
	if added.OpensKey || added.ConfirmKey {
		t.Fatalf("a passkey without the extension = %+v", added)
	}
	var c *ConflictError
	if _, err := useKeyPasskey(t, o, plain, ada.ID, added.ID); !errors.As(err, &c) {
		t.Fatalf("a passkey that gives nothing: %v", err)
	}
	passkeySignIn(t, o, plain)

	bob, err := o.CreateUser(ctx, CreateUserInput{Username: "bob", Role: userauth.RoleOperator, Password: bobPassword})
	if err != nil {
		t.Fatal(err)
	}
	b := prfAuthenticator()
	b.PRFAtCreate = true
	if got := addPasskey(t, o, b, bob.ID); got.OpensKey || got.ConfirmKey {
		t.Fatalf("an operator's passkey = %+v", got)
	}
	passkeySignIn(t, o, b)
	if n := keyInfo(t, o).Count(secretbox.SlotPasskey); n != 0 {
		t.Fatalf("%d passkey slots", n)
	}
	if _, err := o.BeginKeyPasskey(ctx, bob.ID, "", testSite); !errors.As(err, &c) {
		t.Fatalf("an operator from the panel: %v", err)
	}

	o.forgetSecretsKey()
	passkeySignIn(t, o, plain)
	passkeySignIn(t, o, b)
	if o.SecretsKey().State != "locked" {
		t.Fatal("a passkey without a slot opened the key")
	}
	if _, err := o.BeginKeyPasskey(ctx, ada.ID, "", testSite); !errors.As(err, &c) {
		t.Fatalf("no passkey with a slot: %v", err)
	}
}

// As a second factor a passkey is asked for its secret only when it holds a
// slot, opens the key when the password's slot does not, and only when it
// verified its user.
func TestPasskeySecondFactorOpensTheKey(t *testing.T) {
	o, _, ada := passkeyKeyOrchestrator(t)
	ctx := context.Background()
	a, other := prfAuthenticator(), webauthntest.New(testSite.Origin)
	added := keyPasskey(t, o, a, ada.ID)
	addPasskey(t, o, other, ada.ID)

	// A password set beside the server: its slot is stale and opens nothing.
	hash, err := userauth.HashPassword("ada-password-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.UpdateUser(ctx, ada.ID, store.UserChange{PasswordHash: &hash}); err != nil {
		t.Fatal(err)
	}
	second := func(a *webauthntest.Authenticator) {
		t.Helper()
		res, err := o.SignInWithPassword(ctx, PasswordSignIn{Username: "ada", Password: "ada-password-2", Site: testSite})
		if err != nil || res.SecondFactor == nil {
			t.Fatalf("second factor: %+v %v", res, err)
		}
		opts := res.SecondFactor.Options
		if len(opts.AllowCredentials) != 2 || opts.UserVerification != "preferred" || opts.Extensions == nil ||
			opts.Extensions.PRF.Eval != nil || len(opts.Extensions.PRF.EvalByCredential) != 1 {
			t.Fatalf("options = %+v", opts)
		}
		resp, err := a.Get(opts)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.FinishPasskeySignIn(ctx, testSite, res.SecondFactor.Flow, resp, "test"); err != nil {
			t.Fatal(err)
		}
	}
	o.forgetSecretsKey()
	second(other)
	a.UV = false
	second(a)
	if o.SecretsKey().State != "locked" {
		t.Fatal("a second factor without user verification, or without a slot, opened the key")
	}
	a.UV = true
	second(a)
	if o.SecretsKey().State != "open" || !hasPasskeySlot(t, o, ada.ID, added.ID) {
		t.Fatal("the second factor did not open the key")
	}
}

// A browser whose session outlived a restart opens the key with the passkey
// from the panel; that challenge signs nobody in, and a sign-in challenge is
// none of it.
func TestUnlockWithAPasskeyFromThePanel(t *testing.T) {
	o, p, ada := passkeyKeyOrchestrator(t)
	ctx := context.Background()
	a := prfAuthenticator()
	keyPasskey(t, o, a, ada.ID)
	carol := addAccount(t, o, "carol", userauth.RoleAdmin, "carol-password")

	o.forgetSecretsKey()
	ch, err := o.BeginKeyPasskey(ctx, ada.ID, "", testSite)
	if err != nil {
		t.Fatal(err)
	}
	if ch.Options.UserVerification != "required" || len(ch.Options.AllowCredentials) != 1 {
		t.Fatalf("options = %+v", ch.Options)
	}
	resp, err := a.Get(ch.Options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.FinishPasskeySignIn(ctx, testSite, ch.Flow, resp, "test"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a key challenge as a sign-in: %v", err)
	}
	in, err := o.BeginPasskeySignIn(ctx, testSite)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err = a.Get(in.Options); err != nil {
		t.Fatal(err)
	}
	if _, err := o.FinishKeyPasskey(ctx, ada.ID, testSite, in.Flow, resp); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a sign-in challenge for the key: %v", err)
	}
	if ch, err = o.BeginKeyPasskey(ctx, ada.ID, "", testSite); err != nil {
		t.Fatal(err)
	}
	if resp, err = a.Get(ch.Options); err != nil {
		t.Fatal(err)
	}
	if _, err := o.FinishKeyPasskey(ctx, carol.ID, testSite, ch.Flow, resp); !errors.Is(err, ErrInvalid) {
		t.Fatalf("another account's challenge: %v", err)
	}
	if _, err := o.BeginKeyPasskey(ctx, ada.ID, "pk_unknown", testSite); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown passkey: %v", err)
	}
	if _, err := o.BeginKeyPasskey(ctx, ada.ID, "", webauthn.Site{}); !errors.Is(err, ErrPasskeysUnavailable) {
		t.Fatalf("an address without passkeys: %v", err)
	}
	if o.SecretsKey().State != "locked" {
		t.Fatal("a refused answer opened the key")
	}

	s, err := useKeyPasskey(t, o, a, ada.ID, "")
	if err != nil || s.State != "open" {
		t.Fatalf("from the panel = %+v, %v", s, err)
	}
	readSecret(t, o, p.ID)
}

// A passkey's slot follows its account and the passkey itself; a new
// password leaves it, and a slot that stopped matching is made again.
func TestPasskeySlotFollowsTheAccount(t *testing.T) {
	o, _, ada := passkeyKeyOrchestrator(t)
	ctx := context.Background()
	a := prfAuthenticator()
	added := keyPasskey(t, o, a, ada.ID)
	carol, err := o.CreateUser(ctx, CreateUserInput{Username: "carol", Role: userauth.RoleAdmin, Password: "carol-password"})
	if err != nil {
		t.Fatal(err)
	}

	// A reset while the key is locked drops the password's slot alone.
	o.forgetSecretsKey()
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Password: sp("ada-password-2")}); err != nil {
		t.Fatal(err)
	}
	if hasPasswordSlot(t, o, ada.ID) || !hasPasskeySlot(t, o, ada.ID, added.ID) {
		t.Fatalf("slots after a reset while locked = %+v", keyInfo(t, o).Slots)
	}
	passkeySignIn(t, o, a)
	if o.SecretsKey().State != "open" {
		t.Fatal("the passkey did not open the key after a reset")
	}

	// The admin role and an enabled account hold it; the next sign-in of an
	// admin again makes it anew.
	off, on := true, false
	for name, change := range map[string][2]UpdateUserInput{
		"role":     {{Role: sp(userauth.RoleOperator)}, {Role: sp(userauth.RoleAdmin)}},
		"disabled": {{Disabled: &off}, {Disabled: &on}},
	} {
		if _, err := o.UpdateUser(ctx, ada.ID, change[0]); err != nil {
			t.Fatal(err)
		}
		if hasPasskeySlot(t, o, ada.ID, added.ID) {
			t.Fatalf("%s: the slot stayed", name)
		}
		if _, err := o.UpdateUser(ctx, ada.ID, change[1]); err != nil {
			t.Fatal(err)
		}
		passkeySignIn(t, o, a)
		if !hasPasskeySlot(t, o, ada.ID, added.ID) {
			t.Fatalf("%s: no slot at the next sign-in", name)
		}
	}

	// A slot that does not open with what the passkey gives is replaced.
	slot := secretbox.Slot{ID: ada.ID, Kind: secretbox.SlotPasskey, Tag: added.ID}
	if err := secretbox.PutSlot(keyPathOf(t, o), o.openedBox(), slot, "something else"); err != nil {
		t.Fatal(err)
	}
	passkeySignIn(t, o, a)
	o.forgetSecretsKey()
	passkeySignIn(t, o, a)
	if o.SecretsKey().State != "open" {
		t.Fatal("a slot that did not match was kept")
	}

	// Removing the passkey, here or beside the server, and the account.
	if err := o.DeleteOwnPasskey(ctx, ada.ID, added.ID); err != nil {
		t.Fatal(err)
	}
	if hasPasskeySlot(t, o, ada.ID, added.ID) {
		t.Fatal("a removed passkey kept its slot")
	}
	again := keyPasskey(t, o, prfAuthenticator(), ada.ID)
	if _, err := o.st.DeletePasskey(ctx, ada.ID, again.ID); err != nil {
		t.Fatal(err)
	}
	o.PruneKeySlots(ctx)
	if hasPasskeySlot(t, o, ada.ID, again.ID) {
		t.Fatal("the prune kept the slot of a passkey that is gone")
	}
	last := keyPasskey(t, o, prfAuthenticator(), ada.ID)
	signIn(t, o, "carol", "carol-password")
	if err := o.DeleteUser(ctx, ada.ID); err != nil {
		t.Fatal(err)
	}
	if hasPasskeySlot(t, o, ada.ID, last.ID) || !hasPasswordSlot(t, o, carol.ID) {
		t.Fatalf("slots after ada's account went = %+v", keyInfo(t, o).Slots)
	}
}

// Something always opens a key no token opens: the last passkey that does
// cannot be removed, and another admin's passkey counts as a way in.
func TestLastPasskeyThatOpensTheKeyStays(t *testing.T) {
	o, _, ada := passkeyKeyOrchestrator(t)
	ctx := context.Background()
	a := prfAuthenticator()
	added := keyPasskey(t, o, a, ada.ID)
	carol := addAccount(t, o, "carol", userauth.RoleAdmin, "carol-password")
	if _, err := secretbox.DropSlots(keyPathOf(t, o), OwnPasswordSlot(ada.ID)); err != nil {
		t.Fatal(err)
	}
	var c *ConflictError
	if err := o.DeleteOwnPasskey(ctx, ada.ID, added.ID); !errors.As(err, &c) {
		t.Fatalf("remove the last way in: %v", err)
	}
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Role: sp(userauth.RoleOperator)}); !errors.As(err, &c) {
		t.Fatalf("demote its holder: %v", err)
	}
	if keys, err := o.ListOwnPasskeys(ctx, ada.ID); err != nil || len(keys) != 1 || !keys[0].OpensKey {
		t.Fatalf("passkeys after the refusals = %+v, %v", keys, err)
	}
	b := prfAuthenticator()
	keyPasskey(t, o, b, carol.ID)
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Role: sp(userauth.RoleOperator)}); err != nil {
		t.Fatalf("demote ada once carol's passkey opens it: %v", err)
	}
	o.forgetSecretsKey()
	passkeySignIn(t, o, a)
	if o.SecretsKey().State != "locked" {
		t.Fatal("an operator's passkey opened the key")
	}
	passkeySignIn(t, o, b)
	if o.SecretsKey().State != "open" {
		t.Fatal("carol's passkey did not open the key")
	}
}

// A passkey never becomes the only way in by itself: it locks no plain key,
// and leaves a plaintext token's wrapping until a password replaces it.
func TestPasskeyDoesNotLockTheKey(t *testing.T) {
	o, _ := passwordsTestOrchestrator(t)
	ctx := context.Background()
	ada := addAccount(t, o, "ada", userauth.RoleAdmin, adaPassword)
	a := prfAuthenticator()
	if got := addPasskey(t, o, a, ada.ID); got.OpensKey || got.ConfirmKey {
		t.Fatalf("beside a plain key = %+v", got)
	}
	passkeySignIn(t, o, a)
	if keyInfo(t, o).State != secretbox.KeyPlain {
		t.Fatal("a passkey locked the key")
	}
	var c *ConflictError
	if _, err := o.BeginKeyPasskey(ctx, ada.ID, "", testSite); !errors.As(err, &c) {
		t.Fatalf("a plain key from the panel: %v", err)
	}

	if err := secretbox.Relock(keyPathOf(t, o), "", keyTestToken); err != nil {
		t.Fatal(err)
	}
	cfg := *o.conf()
	cfg.Server.Token = keyTestToken
	o.cfg.Store(&cfg)
	o.forgetSecretsKey()
	passkeySignIn(t, o, a)
	o.PruneKeySlots(ctx)
	if info := keyInfo(t, o); !info.Token || info.Count(secretbox.SlotPasskey) != 1 {
		t.Fatalf("key file with a passkey beside the token = %+v", info)
	}
	if _, err := o.UnlockSecretsAs(ctx, ada.ID, adaPassword); err != nil {
		t.Fatal(err)
	}
	if info := keyInfo(t, o); info.Token || len(info.Slots) != 2 {
		t.Fatalf("key file once the password opens it = %+v", info)
	}
}
