package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// Key slots. While the key file is locked every enabled admin with
// a password holds a slot: the key wrapped again under their password, in the
// key file beside the operator token's wrapping (secretbox.PutSlot), never in
// the database, so a database backup still opens nothing on its own. After a
// restart an admin's password opens the key as the operator token does, and
// tasks that need a secret stop waiting for the token.
//
//   - A password sign-in with the key open makes the admin's slot when it is
//     missing or was made with an older password (slotTag); with the key
//     locked it opens the key with that slot. An admin whose browser kept its
//     session enters the password again from the panel (UnlockSecretsAs).
//   - A new password re-wraps the slot while the key is open, and drops it
//     otherwise: the old password must not keep opening the key. Changing
//     one's own password opens a locked key with the current one first, so
//     the slot survives the change.
//   - Losing the admin role, being disabled or deleted drops the slot.
//   - At start and whenever the key opens, slots of accounts that may no
//     longer hold one, or made with a password the account no longer has, go
//     (pruneKeySlots): `delta-agent user` changes accounts without the key.
//
// An admin's passkeys open the key too, each with a slot of its own
// (key_passkeys.go).
//
// A slot changes nothing else: the operator token keeps opening the key and
// stays the way back in, and a plain key (no token configured) has no slots.
//
// Accounts without token_sha256 lock the key with slots alone:
//
//   - The first admin password the server sees while the key is plain or
//     not made yet (a sign-in, a new admin, a new password, the panel's
//     password field) locks it in place with that admin's slot
//     (lockWithPassword, `secrets.locked` on the timeline). Later admins get
//     theirs as above.
//   - A key still locked under a plaintext [server] token loses that
//     wrapping once an admin's slot opens it (retireConfigToken): config.toml
//     holds the token, so the wrapping protects nothing from the agents.
//   - Nothing may take away the last password or passkey that opens such a
//     key: an account change that would drop it is refused (keepWayIn), and
//     secretbox keeps the last slot whatever drops it.
//   - Setting token_sha256 later is the way back in: once an admin's
//     password opens the key, the next request with the operator token
//     wraps it under the token too (wrapOperatorToken).

// slotTagLabel goes before the password hash slotTag hashes.
const slotTagLabel = "platform-key-slot-tag\x00"

// slotTag records in a slot which password it was made with: a hash of the
// stored password hash, which changes with every new password. It tells
// nothing the password hash in the database does not.
func slotTag(passwordHash string) string {
	sum := sha256.Sum256([]byte(slotTagLabel + passwordHash))
	return hex.EncodeToString(sum[:12])
}

// KeySlotTag is the tag of a password slot made for an account whose
// stored password hash is passwordHash.
func KeySlotTag(passwordHash string) string { return slotTag(passwordHash) }

// slotAdmin reports whether u may hold key slots at all: an enabled admin.
func slotAdmin(u store.UserRecord) bool {
	return u.Role == userauth.RoleAdmin && !u.Disabled()
}

// slotHolder reports whether u may hold a password slot: an enabled admin
// with a password.
func slotHolder(u store.UserRecord) bool { return slotAdmin(u) && u.PasswordHash != "" }

// OwnKeySlots matches every key slot of the account userID, which go when it
// is no longer an enabled admin.
func OwnKeySlots(userID string) func(secretbox.Slot) bool {
	return func(s secretbox.Slot) bool { return s.ID == userID }
}

// OwnPasswordSlot matches the password slot of the account userID, which a
// new password makes stale; its passkeys keep theirs.
func OwnPasswordSlot(userID string) func(secretbox.Slot) bool {
	return func(s secretbox.Slot) bool { return s.ID == userID && s.Kind == secretbox.SlotPassword }
}

// hasSlot reports whether slots hold id's password slot made with tag.
func hasSlot(slots []secretbox.Slot, id, tag string) bool {
	for _, s := range slots {
		if s.ID == id && s.Kind == secretbox.SlotPassword && s.Tag == tag {
			return true
		}
	}
	return false
}

// lockedKeyPath returns the key file's path and whether slots apply to it
// now: it is locked. A missing or plain file holds none.
func (o *Orchestrator) lockedKeyPath() (string, bool) {
	path, err := o.keyPath()
	if err != nil {
		return "", false
	}
	state, err := secretbox.Inspect(path)
	return path, err == nil && state == secretbox.KeyLocked
}

// openedBox is the key while it is open for good, after opening it where the
// server can on its own ([server] token); nil while it is locked.
func (o *Orchestrator) openedBox() *secretbox.Box {
	if !o.vault.settled.Load() {
		_, _ = o.sealer()
	}
	o.vault.mu.Lock()
	defer o.vault.mu.Unlock()
	if !o.vault.settled.Load() || o.vault.plain {
		return nil
	}
	return o.vault.box
}

// adoptBox makes box the open key unless the key opened meanwhile, and
// reports whether it did. tokenless says no operator token opens the file
// while token_sha256 is set, so the token's next request adds its wrapping.
func (o *Orchestrator) adoptBox(box *secretbox.Box, tokenless bool) bool {
	o.vault.mu.Lock()
	defer o.vault.mu.Unlock()
	if o.vault.settled.Load() {
		return false
	}
	o.vault.box, o.vault.plain = box, false
	o.vault.tokenless.Store(tokenless)
	o.vault.settled.Store(true)
	return true
}

// keySlotSignIn runs after rec signed in with password: it opens a locked
// key with rec's slot, or, with the key open, makes the slot when it is
// missing or stale. Under accounts without token_sha256 it locks a plain
// key with the slot first. Nothing here fails the sign-in.
func (o *Orchestrator) keySlotSignIn(ctx context.Context, rec store.UserRecord, password string) {
	if !slotHolder(rec) || o.lockWithPassword(ctx, rec, password) {
		return
	}
	path, locked := o.lockedKeyPath()
	if !locked {
		return
	}
	tag := slotTag(rec.PasswordHash)
	if box := o.openedBox(); box != nil {
		o.putKeySlot(path, box, rec, tag, password)
		o.retireConfigToken(ctx)
		return
	}
	o.openWithSlot(ctx, path, rec, tag, password)
}

// lockWithPassword locks a plain or missing key file with rec's slot alone
// when accounts exist without token_sha256, keeping the key, and
// reports whether it did. A locked file is left to the slot code.
func (o *Orchestrator) lockWithPassword(ctx context.Context, rec store.UserRecord, password string) bool {
	if !slotHolder(rec) || o.authMode() != authPasswords {
		return false
	}
	path, err := o.keyPath()
	if err != nil {
		return false
	}
	slot := secretbox.Slot{ID: rec.ID, Kind: secretbox.SlotPassword, Tag: slotTag(rec.PasswordHash)}
	o.vault.mu.Lock()
	info, err := secretbox.Describe(path)
	if err != nil || info.State == secretbox.KeyLocked {
		o.vault.mu.Unlock()
		return false
	}
	// The plain file's own key; with none, the key values were sealed with
	// in this process, else a new one, written locked from the start.
	var box *secretbox.Box
	switch {
	case info.State == secretbox.KeyPlain:
		box, err = secretbox.LoadOrCreate(path)
	case o.vault.box != nil:
		box = o.vault.box
	default:
		box, err = secretbox.Generate()
	}
	if err == nil {
		err = secretbox.LockWithSlot(path, box, slot, password)
	}
	if err != nil {
		o.vault.mu.Unlock()
		o.log.Warn("secrets key: could not lock it with the admin's password", "user", rec.Username, "err", err)
		return false
	}
	o.vault.box, o.vault.plain = box, false
	o.vault.tokenless.Store(false)
	o.vault.settled.Store(true)
	o.vault.mu.Unlock()
	o.log.Info("secrets key locked with the admin's password; only admins' passwords and passkeys open it now", "user", rec.Username)
	o.timeline(model.WithActor(ctx, actorOf(rec.User)), "", "", "secrets.locked", map[string]any{
		"user": rec.ID, "via": "password", "was": string(info.State),
	})
	return true
}

// retireConfigToken drops the wrapping under the plaintext [server] token
// from a key that admins' slots open, under accounts without token_sha256:
// config.toml holds that token, so the wrapping protects nothing from the
// agents. The key is opened first, so this process keeps it open. The
// wrapping stays while no admin's password opens the key, or when it is under another
// token, which someone may still hold.
func (o *Orchestrator) retireConfigToken(ctx context.Context) {
	token := o.conf().Server.Token
	if token == "" || o.authMode() != authPasswords {
		return
	}
	path, locked := o.lockedKeyPath()
	if !locked {
		return
	}
	// A passkey's slot is no reason to drop it: a passkey is lost with its
	// device, so it never becomes the only way in on its own.
	if info, err := secretbox.Describe(path); err != nil || !info.Token || info.Count(secretbox.SlotPassword) == 0 {
		return
	}
	_ = o.openedBox()
	dropped, err := secretbox.DropToken(path, token)
	switch {
	case err == nil && dropped:
		o.log.Info("secrets key: the plaintext operator token no longer opens it; admins' passwords do")
		o.timeline(ctx, "", "", "secrets.locked", map[string]any{"via": "password", "was": "config_token"})
	case err == nil, errors.Is(err, secretbox.ErrWrongToken), errors.Is(err, secretbox.ErrNoSlot):
	default:
		o.log.Warn("secrets key: could not drop the plaintext token's wrapping", "err", err)
	}
}

// putKeySlot wraps the open key under password as rec's slot, unless the
// file already holds rec's slot for this password.
func (o *Orchestrator) putKeySlot(path string, box *secretbox.Box, rec store.UserRecord, tag, password string) {
	if slots, err := secretbox.ListSlots(path); err == nil && hasSlot(slots, rec.ID, tag) {
		return
	}
	slot := secretbox.Slot{ID: rec.ID, Kind: secretbox.SlotPassword, Tag: tag}
	if err := secretbox.PutSlot(path, box, slot, password); err != nil {
		o.log.Warn("secrets key: could not add the admin's key slot", "user", rec.Username, "err", err)
		return
	}
	o.log.Info("secrets key: the admin's password opens it from now on", "user", rec.Username)
}

// openWithSlot opens the locked key with rec's slot and password, and
// reports whether the key is open now.
func (o *Orchestrator) openWithSlot(ctx context.Context, path string, rec store.UserRecord, tag, password string) bool {
	slots, err := secretbox.ListSlots(path)
	if err != nil {
		o.log.Warn("secrets key: read the key slots", "err", err)
		return false
	}
	// A slot made with an earlier password opens when the account has that
	// password again: after a database restore, an admin sets it back with
	// `delta-agent user passwd`. It is wrapped anew under the tag the
	// password has now, before the prune would take it.
	stale := !hasSlot(slots, rec.ID, tag)
	if stale && !slices.ContainsFunc(slots, func(s secretbox.Slot) bool { return s.ID == rec.ID && s.Kind == secretbox.SlotPassword }) {
		return false
	}
	box, err := secretbox.OpenSlot(path, rec.ID, password)
	if err != nil {
		if !stale || !errors.Is(err, secretbox.ErrWrongToken) {
			o.log.Warn("secrets key: the admin's key slot did not open it", "user", rec.Username, "err", err)
		}
		return false
	}
	if stale {
		o.putKeySlot(path, box, rec, tag, password)
	}
	o.slotOpened(ctx, path, rec, box, map[string]any{"via": "password"})
	return true
}

// slotOpened keeps box, which rec's sign-in opened from the key file at
// path, as the open key. how says what opened it, for the timeline.
func (o *Orchestrator) slotOpened(ctx context.Context, path string, rec store.UserRecord, box *secretbox.Box, how map[string]any) {
	tokenless := false
	if o.authMode() == authHash {
		info, err := secretbox.Describe(path)
		tokenless = err == nil && info.State == secretbox.KeyLocked && !info.Token
	}
	if !o.adoptBox(box, tokenless) {
		return
	}
	o.log.Info("secrets key unlocked", "by", rec.Username, "with", how["via"])
	how["user"] = rec.ID
	o.timeline(model.WithActor(ctx, actorOf(rec.User)), "", "", "secrets.unlocked", how)
	o.keyOpened(ctx)
}

// keyOpened lets the tasks held for the key start, and drops the slots that
// no longer belong.
func (o *Orchestrator) keyOpened(ctx context.Context) {
	// Tasks held for the key can start; tailers resume on their next tick.
	o.kickQueue()
	o.pruneKeySlots(ctx)
}

// dropKeySlot removes the key slots of userID that gone matches, if any.
func (o *Orchestrator) dropKeySlot(userID, why string, gone func(secretbox.Slot) bool) {
	path, err := o.keyPath()
	if err != nil {
		return
	}
	n, err := secretbox.DropSlots(path, gone)
	if errors.Is(err, secretbox.ErrLastSlot) {
		o.log.Warn("secrets key: kept a key slot that should go: it is the last way to open the key", "user", userID, "why", why)
		return
	}
	if err != nil {
		o.log.Warn("secrets key: could not drop a key slot", "user", userID, "err", err)
		return
	}
	if n > 0 {
		o.log.Info("secrets key: dropped a key slot", "user", userID, "why", why)
	}
}

// syncKeySlot follows a change of rec's account: slots only for an enabled
// admin, and a password slot only under the password they have now. password is the new
// password when the change set one; under accounts without token_sha256 it
// locks a plain key.
func (o *Orchestrator) syncKeySlot(ctx context.Context, rec store.UserRecord, password *string) {
	if !slotAdmin(rec) {
		o.dropKeySlot(rec.ID, "no longer an enabled admin", OwnKeySlots(rec.ID))
		return
	}
	if password == nil || !slotHolder(rec) || o.lockWithPassword(ctx, rec, *password) {
		return
	}
	path, locked := o.lockedKeyPath()
	if !locked {
		return
	}
	if box := o.openedBox(); box != nil {
		o.putKeySlot(path, box, rec, slotTag(rec.PasswordHash), *password)
		o.retireConfigToken(ctx)
		return
	}
	// The key is locked, so the new password cannot be wrapped; the old one
	// must not keep opening it. The next sign-in with the key open adds it.
	o.dropKeySlot(rec.ID, "new password while the key is locked", OwnPasswordSlot(rec.ID))
}

// PruneKeySlots drops the slots of accounts that may no longer hold one, and
// the slots made with a password or passkey the account no longer has. It needs no key;
// serve calls it at start. Under accounts without token_sha256 it then
// drops a plaintext token's wrapping the remaining slots make needless.
func (o *Orchestrator) PruneKeySlots(ctx context.Context) {
	o.pruneKeySlots(ctx)
	o.retireConfigToken(ctx)
}

func (o *Orchestrator) pruneKeySlots(ctx context.Context) {
	path, locked := o.lockedKeyPath()
	if !locked {
		return
	}
	slots, err := secretbox.ListSlots(path)
	if err != nil || len(slots) == 0 {
		return
	}
	current, err := currentSlots(ctx, o.st)
	if err != nil {
		o.log.Warn("secrets key: list accounts for the key slots", "err", err)
		return
	}
	n, err := secretbox.DropSlots(path, func(s secretbox.Slot) bool { return !current(s) })
	if errors.Is(err, secretbox.ErrLastSlot) {
		o.log.Warn("secrets key: kept the key slots of accounts that no longer hold one: no other slot and no token opens the key")
		return
	}
	if err != nil {
		o.log.Warn("secrets key: prune the key slots", "err", err)
		return
	}
	if n > 0 {
		o.log.Info("secrets key: dropped key slots of accounts that no longer hold one", "count", n)
	}
}

// currentSlots returns whether a key slot still belongs in the key file: its
// account is an enabled admin, and the slot was made with the password the
// account has now, or with a passkey it still holds. A kind this build does
// not know is left to the build that made it.
func currentSlots(ctx context.Context, st *store.Store) (func(secretbox.Slot) bool, error) {
	recs, err := st.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	type holder struct {
		tag      string // "" without a password
		passkeys map[string]bool
	}
	holders := make(map[string]holder, len(recs))
	for _, r := range recs {
		if !slotAdmin(r) {
			continue
		}
		keys, err := st.ListPasskeys(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		h := holder{passkeys: make(map[string]bool, len(keys))}
		for _, k := range keys {
			h.passkeys[k.ID] = true
		}
		if r.PasswordHash != "" {
			h.tag = slotTag(r.PasswordHash)
		}
		holders[r.ID] = h
	}
	return func(s secretbox.Slot) bool {
		h, ok := holders[s.ID]
		switch {
		case !ok:
			return false
		case s.Kind == secretbox.SlotPassword:
			return h.tag != "" && s.Tag == h.tag
		case s.Kind == secretbox.SlotPasskey:
			return h.passkeys[s.Tag]
		}
		return true
	}, nil
}

// LastKeySlot reports whether the key file at keyPath is locked with slots
// alone and only slots gone matches still open it, so that dropping them
// would leave nothing that does. Slots that no longer belong (currentSlots)
// are not counted. `delta-agent user` asks it too.
func LastKeySlot(ctx context.Context, st *store.Store, keyPath string, gone func(secretbox.Slot) bool) (bool, error) {
	info, err := secretbox.Describe(keyPath)
	if err != nil || info.State != secretbox.KeyLocked || info.Token {
		return false, err
	}
	current, err := currentSlots(ctx, st)
	if err != nil {
		return false, err
	}
	last := false
	for _, s := range info.Slots {
		if !current(s) {
			continue
		}
		if !gone(s) {
			return false, nil
		}
		last = true
	}
	return last, nil
}

// keepWayIn refuses an account change that takes rec's slots away when
// they are the last that open a key locked with slots alone. locked says
// only the password's slot goes, because the key is locked now: a new
// password, which cannot be wrapped.
func (o *Orchestrator) keepWayIn(ctx context.Context, rec store.UserRecord, locked bool) error {
	path, err := o.keyPath()
	if err != nil {
		return nil
	}
	gone := OwnKeySlots(rec.ID)
	if locked {
		gone = OwnPasswordSlot(rec.ID)
	}
	last, err := LastKeySlot(ctx, o.st, path, gone)
	if err != nil {
		return err
	}
	switch {
	case !last:
		return nil
	case locked:
		return conflict("the secrets key is locked, and only %s's password opens it: a new password set now could not open it, so every stored value would become unreadable. Have %s sign in first, or change it themselves under Your account", rec.Username, rec.Username)
	}
	// The last enabled admin is refused by the store already, with the
	// answer that says to make another admin first.
	if _, admins, err := o.st.CountUsers(ctx); err == nil && admins <= 1 {
		return nil
	}
	return conflict("only %s's sign-in opens the secrets key, and no operator token does: this change would leave every stored value unreadable. Have another admin sign in first with their password or a passkey, which lets theirs open it too, or set [server] token_sha256", rec.Username)
}

// UnlockSecretsAs opens a locked secrets key with a signed-in admin's
// password, for a browser whose session outlived a restart, and returns the
// key's state as that person sees it. With the key open it makes the
// admin's slot if it is missing; under accounts without token_sha256 it
// locks a plain key with it.
func (o *Orchestrator) UnlockSecretsAs(ctx context.Context, userID, password string) (*SecretsKeyStatus, error) {
	rec, err := o.st.GetUser(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: user %s", ErrNotFound, userID)
		}
		return nil, err
	}
	if !userauth.VerifyPassword(rec.PasswordHash, password) {
		return nil, fmt.Errorf("%w: the password is wrong", ErrInvalid)
	}
	if !slotHolder(*rec) {
		return nil, conflict("only an admin's password opens the secrets key")
	}
	if o.lockWithPassword(ctx, *rec, password) {
		s := o.SecretsKeyFor(ctx, rec.ID)
		return &s, nil
	}
	path, locked := o.lockedKeyPath()
	if !locked {
		return nil, conflict("the secrets key is not locked yet, so no password opens it: the operator's token locks it on its next request")
	}
	tag := slotTag(rec.PasswordHash)
	if box := o.openedBox(); box != nil {
		o.putKeySlot(path, box, *rec, tag, password)
		o.retireConfigToken(ctx)
	} else if !o.openWithSlot(ctx, path, *rec, tag, password) {
		if o.authMode() == authPasswords {
			return nil, conflict("your password does not open the secrets key yet: have an admin whose password opens it sign in; your next sign-in then adds yours")
		}
		return nil, conflict("your password does not open the secrets key yet: sign in with the operator token once, or have an admin whose password opens it sign in; your next sign-in then adds yours")
	}
	s := o.SecretsKeyFor(ctx, rec.ID)
	return &s, nil
}
