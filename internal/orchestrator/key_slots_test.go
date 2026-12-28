package orchestrator

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/userauth"
)

const (
	adaPassword = "ada-password-1"
	bobPassword = "bob-password-1"
)

// slotTestOrchestrator is a server with token_sha256, an open key (the
// operator token was presented once), an admin ada and an operator bob.
func slotTestOrchestrator(t *testing.T) (*Orchestrator, *model.User, *model.User) {
	t.Helper()
	o, _ := newTestOrchestrator(t)
	useTokenHash(t, o, keyTestToken)
	t.Cleanup(userauth.SetTestIterations(1000))
	ctx := context.Background()
	o.UnlockSecrets(keyTestToken)
	if _, err := o.sealer(); err != nil {
		t.Fatal(err)
	}
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := o.CreateUser(ctx, CreateUserInput{Username: "bob", Role: userauth.RoleOperator, Password: bobPassword})
	if err != nil {
		t.Fatal(err)
	}
	return o, ada, bob
}

func slotIDs(t *testing.T, o *Orchestrator) map[string]bool {
	t.Helper()
	path, err := o.keyPath()
	if err != nil {
		t.Fatal(err)
	}
	slots, err := secretbox.ListSlots(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, s := range slots {
		out[s.ID] = true
	}
	return out
}

func signIn(t *testing.T, o *Orchestrator, username, password string) {
	t.Helper()
	if _, _, err := o.SignIn(context.Background(), username, password, "test"); err != nil {
		t.Fatalf("SignIn(%s): %v", username, err)
	}
}

// The issue's acceptance test: after a restart an admin's password sign-in
// opens the key without the operator token; an operator's does not.
func TestAdminPasswordOpensTheKeyAfterARestart(t *testing.T) {
	o, ada, bob := slotTestOrchestrator(t)
	ctx := context.Background()
	p := createTestProject(t, o, "Vault", t.TempDir())
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("DB_PASS"), Value: sp("hunter2-slot")}); err != nil {
		t.Fatal(err)
	}
	// Ada was created with the key open: her password opens it already.
	if ids := slotIDs(t, o); !ids[ada.ID] || ids[bob.ID] || len(ids) != 1 {
		t.Fatalf("slots after create = %v", ids)
	}
	signIn(t, o, "bob", bobPassword)
	if ids := slotIDs(t, o); ids[bob.ID] {
		t.Fatal("an operator's sign-in made a slot")
	}

	o.forgetSecretsKey()
	s := o.SecretsKey()
	if s.State != "locked" || s.Slots != 1 || s.Note != msgKeyWaitingSlots.Text(nil) {
		t.Fatalf("status after restart = %+v", s)
	}
	if !o.SecretsKeyFor(ctx, ada.ID).OwnSlot || o.SecretsKeyFor(ctx, bob.ID).OwnSlot {
		t.Fatal("OwnSlot names the wrong account")
	}
	queued := []model.Task{{ID: "tsk_needs", ProjectID: p.ID, AutoStart: true}}
	if held := o.applySecretsHolds(ctx, queued, nil); !held["tsk_needs"] {
		t.Fatalf("not held while locked: %v", held)
	}

	signIn(t, o, "bob", bobPassword)
	if o.SecretsKey().State != "locked" {
		t.Fatal("an operator's sign-in opened the key")
	}
	if _, _, err := o.SignIn(ctx, "ada", "not-her-password", "test"); !errors.Is(err, ErrSignIn) {
		t.Fatalf("wrong password: %v", err)
	}
	if o.SecretsKey().State != "locked" {
		t.Fatal("a wrong password opened the key")
	}

	signIn(t, o, "ada", adaPassword)
	if s := o.SecretsKey(); s.State != "open" {
		t.Fatalf("after ada's sign-in = %+v", s)
	}
	if held := o.applySecretsHolds(ctx, queued, nil); len(held) != 0 {
		t.Fatalf("held once open: %v", held)
	}
	liveTaskIn(t, o, "tsk_reader", p.ID)
	if v, err := o.ReadTaskSecret(ctx, AgentCaller("tsk_reader"), "tsk_reader", "DB_PASS"); err != nil || v != "hunter2-slot" {
		t.Fatalf("ReadTaskSecret = %q, %v", v, err)
	}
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
	if len(unlocked) != 1 || unlocked[0].ActorID != ada.ID {
		t.Fatalf("secrets.unlocked events = %+v", unlocked)
	}
}

// A slot follows its account: a new password re-wraps it, a password set
// while the key is locked, a lost role, a disabled or deleted account drop
// it, and the prune drops what the server did not see happen.
func TestKeySlotFollowsTheAccount(t *testing.T) {
	o, ada, bob := slotTestOrchestrator(t)
	ctx := context.Background()
	path, _ := o.keyPath()

	// Changing her own password while the key is locked: the current one
	// opens it, the new one opens it after the next restart.
	o.forgetSecretsKey()
	if _, err := o.ChangeOwnPassword(ctx, ada.ID, adaPassword, "ada-password-2", "test"); err != nil {
		t.Fatal(err)
	}
	if o.SecretsKey().State != "open" {
		t.Fatal("changing the password with the current one did not open the key")
	}
	o.forgetSecretsKey()
	if _, err := secretbox.OpenSlot(path, ada.ID, adaPassword); !errors.Is(err, secretbox.ErrWrongToken) {
		t.Fatalf("old password: %v", err)
	}
	signIn(t, o, "ada", "ada-password-2")
	if o.SecretsKey().State != "open" {
		t.Fatal("the new password did not open the key")
	}

	// Another admin resets her password while the key is locked: the slot
	// goes; with the key open it is wrapped under the new one.
	carol, err := o.CreateUser(ctx, CreateUserInput{Username: "carol", Role: userauth.RoleAdmin, Password: "carol-password"})
	if err != nil {
		t.Fatal(err)
	}
	o.forgetSecretsKey()
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Password: sp("ada-password-3")}); err != nil {
		t.Fatal(err)
	}
	if ids := slotIDs(t, o); ids[ada.ID] || !ids[carol.ID] {
		t.Fatalf("slots after a reset while locked = %v", ids)
	}
	signIn(t, o, "ada", "ada-password-3")
	if o.SecretsKey().State != "locked" {
		t.Fatal("a dropped slot opened the key")
	}
	signIn(t, o, "carol", "carol-password")
	if o.SecretsKey().State != "open" {
		t.Fatal("carol's sign-in did not open the key")
	}
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Password: sp("ada-password-4")}); err != nil {
		t.Fatal(err)
	}
	if _, err := secretbox.OpenSlot(path, ada.ID, "ada-password-4"); err != nil {
		t.Fatalf("reset with the key open: %v", err)
	}

	// The admin role, an enabled account and the account itself hold it.
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Role: sp(userauth.RoleOperator)}); err != nil {
		t.Fatal(err)
	}
	if slotIDs(t, o)[ada.ID] {
		t.Fatal("an operator kept the slot")
	}
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Role: sp(userauth.RoleAdmin)}); err != nil {
		t.Fatal(err)
	}
	signIn(t, o, "ada", "ada-password-4")
	if !slotIDs(t, o)[ada.ID] {
		t.Fatal("an admin again got no slot at her sign-in")
	}
	off := true
	if _, err := o.UpdateUser(ctx, ada.ID, UpdateUserInput{Disabled: &off}); err != nil {
		t.Fatal(err)
	}
	if slotIDs(t, o)[ada.ID] {
		t.Fatal("a disabled admin kept the slot")
	}
	dave, err := o.CreateUser(ctx, CreateUserInput{Username: "dave", Role: userauth.RoleAdmin, Password: "dave-password"})
	if err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteUser(ctx, carol.ID); err != nil {
		t.Fatal(err)
	}
	if slotIDs(t, o)[carol.ID] {
		t.Fatal("a deleted admin kept the slot")
	}

	// What `delta-agent user` or a restored database changed without the
	// server: a slot of an unknown account, or of an older password.
	box := o.openedBox()
	for _, s := range []secretbox.Slot{
		{ID: "usr_gone", Kind: secretbox.SlotPassword},
		{ID: bob.ID, Kind: secretbox.SlotPassword},
	} {
		if err := secretbox.PutSlot(path, box, s, "whatever-password"); err != nil {
			t.Fatal(err)
		}
	}
	if err := secretbox.PutSlot(path, box, secretbox.Slot{ID: dave.ID, Kind: secretbox.SlotPassword, Tag: "stale"}, "dave-old-password"); err != nil {
		t.Fatal(err)
	}
	o.PruneKeySlots(ctx)
	if ids := slotIDs(t, o); len(ids) != 0 {
		t.Fatalf("slots after the prune = %v", ids)
	}
}

// A signed-in admin whose session outlived a restart opens the key from the
// panel with their password.
func TestUnlockSecretsAs(t *testing.T) {
	o, ada, bob := slotTestOrchestrator(t)
	ctx := context.Background()
	o.forgetSecretsKey()
	if _, err := o.UnlockSecretsAs(ctx, ada.ID, "wrong-password"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong password: %v", err)
	}
	var c *ConflictError
	if _, err := o.UnlockSecretsAs(ctx, bob.ID, bobPassword); !errors.As(err, &c) {
		t.Fatalf("an operator: %v", err)
	}
	erin, err := o.CreateUser(ctx, CreateUserInput{Username: "erin", Role: userauth.RoleAdmin, Password: "erin-password"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UnlockSecretsAs(ctx, erin.ID, "erin-password"); !errors.As(err, &c) {
		t.Fatalf("an admin without a slot: %v", err)
	}
	s, err := o.UnlockSecretsAs(ctx, ada.ID, adaPassword)
	if err != nil {
		t.Fatal(err)
	}
	if s.State != "open" || !s.OwnSlot {
		t.Fatalf("status = %+v", s)
	}
	// With the key open, an admin without a slot gets one.
	if _, err := o.UnlockSecretsAs(ctx, erin.ID, "erin-password"); err != nil {
		t.Fatal(err)
	}
	if !o.SecretsKeyFor(ctx, erin.ID).OwnSlot {
		t.Fatal("erin got no slot")
	}
}
