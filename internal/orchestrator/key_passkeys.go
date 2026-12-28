package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/webauthn"
)

// Passkeys that open the secrets key. A passkey signs a challenge,
// which is no secret to wrap a key under; the WebAuthn PRF extension adds
// one: 32 bytes the authenticator computes from a fixed input, the same at
// every sign-in, after it verified its user. Every enabled admin's passkey
// that gives it holds a key slot beside the password's (key_slots.go), so an
// admin who never types a password opens the key after a restart too.
//
//   - Adding a passkey while the key is open makes its slot. Most
//     authenticators give the output only with an assertion, so the panel
//     then asks for one more touch (AddedPasskey.ConfirmKey). A later
//     passkey sign-in with the key open makes a slot that is missing.
//   - A passkey sign-in opens a locked key with its slot. As a second factor
//     a passkey is asked only when it holds a slot already: the extension
//     makes the authenticator verify its user, which a security key without
//     a PIN cannot, and after a password it need not.
//   - An admin whose browser kept its session uses the passkey from the
//     panel (BeginKeyPasskey, FinishKeyPasskey).
//   - The slot goes with the passkey, the admin role or the account. A new
//     password leaves it.
//
// A passkey is only ever added to a key that is locked already, and never
// replaces a plaintext token's wrapping (retireConfigToken): a lost device
// takes it along, so it does not become the only way in by itself.

// AddedPasskey is a new passkey.
type AddedPasskey struct {
	model.Passkey
	// ConfirmKey says the passkey can open the secrets key once it answers
	// one more challenge (BeginKeyPasskey): it gives its secret only then.
	ConfirmKey bool `json:"confirm_key,omitempty"`
}

// passkeySlot matches the key slot of userID's passkey.
func passkeySlot(userID, passkey string) func(secretbox.Slot) bool {
	return func(s secretbox.Slot) bool {
		return s.ID == userID && s.Kind == secretbox.SlotPasskey && s.Tag == passkey
	}
}

// slotPasskeys returns the ids of userID's passkeys that hold a key slot.
func (o *Orchestrator) slotPasskeys(userID string) []string {
	path, locked := o.lockedKeyPath()
	if !locked {
		return nil
	}
	slots, err := secretbox.ListSlots(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range slots {
		if s.ID == userID && s.Kind == secretbox.SlotPasskey {
			out = append(out, s.Tag)
		}
	}
	return out
}

// keyPasskeyHosts returns the hosts at which a passkey of userID opens the
// secrets key.
func (o *Orchestrator) keyPasskeyHosts(ctx context.Context, userID string) []string {
	holders := o.slotPasskeys(userID)
	if len(holders) == 0 {
		return nil
	}
	keys, err := o.st.ListPasskeys(ctx, userID)
	if err != nil {
		return nil
	}
	var hosts []string
	for _, k := range keys {
		if slices.Contains(holders, k.ID) && !slices.Contains(hosts, k.RPID) {
			hosts = append(hosts, k.RPID)
		}
	}
	return hosts
}

// keySlotPasskey runs after rec's passkey verified its user and gave prf,
// its PRF output (nil when it has none): it opens a locked key with the
// passkey's slot, or, with the key open, makes the slot. It reports whether
// the passkey opens the key now. Nothing here fails a sign-in.
func (o *Orchestrator) keySlotPasskey(ctx context.Context, rec store.UserRecord, passkey string, prf []byte) bool {
	if len(prf) == 0 || !slotAdmin(rec) {
		return false
	}
	path, locked := o.lockedKeyPath()
	if !locked {
		return false
	}
	if box := o.openedBox(); box != nil {
		return o.putPasskeySlot(path, box, rec, passkey, prf)
	}
	box, err := secretbox.OpenPasskeySlot(path, rec.ID, passkey, prf)
	if err != nil {
		if !errors.Is(err, secretbox.ErrNoSlot) {
			o.log.Warn("secrets key: the admin's passkey slot did not open it", "user", rec.Username, "passkey", passkey, "err", err)
		}
		return false
	}
	o.slotOpened(ctx, path, rec, box, map[string]any{"via": "passkey", "passkey": passkey})
	return true
}

// putPasskeySlot wraps the open key under prf as the slot of rec's passkey,
// unless the slot it has opens with prf: unlike a password's, its tag cannot
// tell that it does not.
func (o *Orchestrator) putPasskeySlot(path string, box *secretbox.Box, rec store.UserRecord, passkey string, prf []byte) bool {
	if _, err := secretbox.OpenPasskeySlot(path, rec.ID, passkey, prf); err == nil {
		return true
	}
	slot := secretbox.Slot{ID: rec.ID, Kind: secretbox.SlotPasskey, Tag: passkey}
	if err := secretbox.PutSlot(path, box, slot, string(prf)); err != nil {
		o.log.Warn("secrets key: could not add the passkey's key slot", "user", rec.Username, "passkey", passkey, "err", err)
		return false
	}
	o.log.Info("secrets key: the admin's passkey opens it from now on", "user", rec.Username, "passkey", passkey)
	return true
}

// keySlotNewPasskey makes the key slot of the passkey rec just added, when
// it gave its secret already, and otherwise reports whether it can give it
// with an assertion (AddedPasskey.ConfirmKey).
func (o *Orchestrator) keySlotNewPasskey(ctx context.Context, rec store.UserRecord, passkey string, verified bool, prf webauthn.PRFResult) (opens, confirm bool) {
	if !prf.Enabled || !slotAdmin(rec) {
		return false, false
	}
	if _, locked := o.lockedKeyPath(); !locked || o.openedBox() == nil {
		return false, false
	}
	if verified && o.keySlotPasskey(ctx, rec, passkey, prf.Output) {
		return true, false
	}
	return false, true
}

// keepPasskeyWayIn refuses removing userID's passkey while it is the only
// thing that opens the secrets key.
func (o *Orchestrator) keepPasskeyWayIn(ctx context.Context, userID, passkey string) error {
	path, err := o.keyPath()
	if err != nil {
		return nil
	}
	last, err := LastKeySlot(ctx, o.st, path, passkeySlot(userID, passkey))
	if err != nil {
		return err
	}
	if last {
		return conflict("only this passkey opens the secrets key, and no operator token does: without it every stored value would become unreadable. Sign in with your password first, or let another passkey or admin open the key, or set [server] token_sha256")
	}
	return nil
}

// BeginKeyPasskey asks one of userID's passkeys at site for what opens the
// secrets key: for a browser whose session outlived a restart, or to make a
// passkey's slot. passkey names one of them, or is "" for any that can.
func (o *Orchestrator) BeginKeyPasskey(ctx context.Context, userID, passkey string, site webauthn.Site) (*PasskeyChallenge, error) {
	if err := siteReady(site); err != nil {
		return nil, err
	}
	rec, err := o.st.GetUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !slotAdmin(*rec) {
		return nil, conflict("only an admin's passkey opens the secrets key")
	}
	if _, locked := o.lockedKeyPath(); !locked {
		return nil, conflict("the secrets key is not locked yet, so no passkey opens it: an admin's password or the operator's token locks it first")
	}
	keys, err := o.st.ListPasskeys(ctx, userID)
	if err != nil {
		return nil, err
	}
	if passkey != "" && !slices.ContainsFunc(keys, func(k store.PasskeyRecord) bool { return k.ID == passkey }) {
		return nil, fmt.Errorf("%w: passkey %s", ErrNotFound, passkey)
	}
	open := o.openedBox() != nil
	holders := o.slotPasskeys(userID)
	allow := make([]webauthn.CredentialDescriptor, 0, len(keys))
	for _, k := range keys {
		if k.RPID != site.RPID || (passkey != "" && k.ID != passkey) {
			continue
		}
		// With the key locked only a passkey that holds a slot helps.
		if !open && !slices.Contains(holders, k.ID) {
			continue
		}
		if id, err := webauthn.DecodeB64(k.CredentialID); err == nil {
			allow = append(allow, webauthn.Descriptor(id, k.Transports))
		}
	}
	if len(allow) == 0 {
		return nil, conflict("none of your passkeys at %s opens the secrets key: enter your password, or sign in with the operator token; a passkey sign-in while the key is open then lets it open the key", site.RPID)
	}
	return o.passkeyChallenge(flowSecretsKey, userID, site, allow, nil)
}

// FinishKeyPasskey opens the secrets key with a passkey's answer to
// BeginKeyPasskey, or, with the key open, lets the passkey open it from now
// on, and returns the key's state as userID sees it.
func (o *Orchestrator) FinishKeyPasskey(ctx context.Context, userID string, site webauthn.Site, flowID string, resp webauthn.AssertionResponse) (*SecretsKeyStatus, error) {
	flow, ok := o.signIn.passkeys.take(flowID)
	if !ok || flow.kind != flowSecretsKey || flow.userID != userID {
		return nil, fmt.Errorf("%w: the passkey took too long or was already used; start again", ErrInvalid)
	}
	a, err := o.checkAssertion(ctx, flow, site, resp)
	if refused := (*passkeyRefusal)(nil); errors.As(err, &refused) {
		o.log.Info("secrets key: passkey refused", "user", userID, "reason", refused.why)
		return nil, fmt.Errorf("%w: the passkey was not accepted", ErrInvalid)
	}
	if err != nil {
		return nil, err
	}
	if err := o.st.UsePasskey(ctx, a.key.ID, a.got.SignCount, a.got.BackedUp, time.Now().UTC()); err != nil {
		return nil, err
	}
	prf := resp.PRF()
	if len(prf) == 0 {
		return nil, conflict("this passkey cannot open the secrets key: it, or this browser, does not support the WebAuthn PRF extension. It keeps signing you in; use your password for the key, or add another passkey")
	}
	if !o.keySlotPasskey(ctx, a.user, a.key.ID, prf) {
		return nil, conflict("this passkey does not open the secrets key: enter your password, or sign in with the operator token; a passkey sign-in while the key is open then lets it open the key")
	}
	s := o.SecretsKeyFor(ctx, userID)
	return &s, nil
}
