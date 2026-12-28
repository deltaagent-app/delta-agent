package secretbox

import (
	"crypto/hmac"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// Key slots. A locked key file wraps the key under the operator token; a
// slot wraps the same key again under a secret one person holds, so that
// person can open the key without the token. Delta Agent keeps one slot per
// admin, under their password: after a restart an admin's sign-in opens the
// key. A slot is as strong as its password, which the PBKDF2 cost stretches
// as it does the stored password hash; anyone who can read the key file can
// try to guess it, as they can guess the hash.
//
// A slot's key-encryption key is derived with slotSaltLabel before its
// random salt, so it never equals a password hash made with the same KDF and
// iterations (internal/userauth), whatever salts the two hold.
//
// A key file may also be locked with slots alone (LockWithSlot):
// with user accounts and no operator token whose hash config.toml holds,
// admins' passwords are the only secrets nothing on disk reveals. Such a
// file has no operator-token wrapping until WrapToken adds one, and losing
// every slot's password loses the key.
//
// An account also holds a slot per passkey that can give a secret:
// the output of the WebAuthn PRF extension, 32 random-looking bytes only
// that passkey computes, and only after it verified its user. Stretching
// adds nothing to such a secret, but one derivation for every wrapping keeps
// the file one format.

const (
	// SlotPassword is a slot wrapped under an account's password; an
	// account holds one.
	SlotPassword = "password"
	// SlotPasskey is a slot wrapped under the PRF output of one of an
	// account's passkeys, which Tag names; an account holds one per passkey.
	SlotPasskey = "passkey"
)

// slotSaltLabel goes before a slot's salt when its key is derived.
const slotSaltLabel = "platform-secrets-key/slot\x00"

// maxSlotField bounds a slot's id, kind and tag.
const maxSlotField = 128

var (
	// ErrNoSlot reports that the key file holds no slot for the id (or, to
	// DropToken, none at all), or is not locked.
	ErrNoSlot = errors.New("secretbox: the secrets key has no slot for this account")
	// ErrLastSlot reports that dropping slots would leave a key file locked
	// with slots alone without any: nothing would open the key again.
	ErrLastSlot = errors.New("secretbox: these are the last key slots of a key no token opens")
	// ErrKeyMismatch reports a key that is not the one the file holds.
	ErrKeyMismatch = errors.New("secretbox: the key file holds another key")
	// ErrNotLocked reports a slot change on a key file that is not locked:
	// a plain key opens without one, and a missing one holds nothing yet.
	ErrNotLocked = errors.New("secretbox: only a locked key file holds slots")
)

// Slot describes a key slot without opening it.
type Slot struct {
	// ID is whose slot it is: a user account's id.
	ID string
	// Kind is how its secret is held: SlotPassword or SlotPasskey.
	Kind string
	// Tag is what the caller recorded of the secret when the slot was made,
	// so it can tell a slot made with an older password without trying it.
	// A passkey slot's Tag is the passkey's id, and part of what names it.
	Tag string
}

// same reports whether a and b name the same slot: one per account for a
// password, one per passkey.
func (a Slot) same(b Slot) bool {
	return a.ID == b.ID && a.Kind == b.Kind && (a.Kind != SlotPasskey || a.Tag == b.Tag)
}

// aad binds a slot's wrapping to whose slot it is and, for a passkey, to
// which one.
func (a Slot) aad() []byte {
	aad := lockedFormat + "\x00slot\x00" + a.Kind + "\x00" + a.ID
	if a.Kind == SlotPasskey {
		aad += "\x00" + a.Tag
	}
	return []byte(aad)
}

// slot describes a stored slot.
func (s keySlot) slot() Slot { return Slot{ID: s.ID, Kind: s.Kind, Tag: s.Tag} }

// KeyInfo describes a key file without opening it.
type KeyInfo struct {
	State KeyState
	// Token reports that a locked file wraps the key under an operator
	// token. One locked with admins' passwords alone has no such wrapping.
	Token bool
	// Slots are a locked file's key slots.
	Slots []Slot
}

// Count is how many of the file's slots are of kind.
func (i KeyInfo) Count(kind string) int {
	n := 0
	for _, s := range i.Slots {
		if s.Kind == kind {
			n++
		}
	}
	return n
}

// Describe reads the key file at path without opening it.
func Describe(path string) (KeyInfo, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return KeyInfo{State: KeyMissing}, nil
	}
	if err != nil {
		return KeyInfo{}, fmt.Errorf("secretbox: read key: %w", err)
	}
	state, err := stateOf(raw)
	if err != nil {
		return KeyInfo{}, err
	}
	info := KeyInfo{State: state}
	if state != KeyLocked {
		return info, nil
	}
	lk, err := parseLocked(raw)
	if err != nil {
		return KeyInfo{}, err
	}
	info.Token = lk.hasToken()
	for _, s := range lk.Slots {
		info.Slots = append(info.Slots, s.slot())
	}
	return info, nil
}

// ListSlots returns the slots of the key file at path. A missing or plain
// file holds none.
func ListSlots(path string) ([]Slot, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secretbox: read key: %w", err)
	}
	state, err := stateOf(raw)
	if err != nil || state != KeyLocked {
		return nil, err
	}
	lk, err := parseLocked(raw)
	if err != nil {
		return nil, err
	}
	out := make([]Slot, 0, len(lk.Slots))
	for _, s := range lk.Slots {
		out = append(out, s.slot())
	}
	return out, nil
}

// OpenSlot opens the key file at path with id's password slot. It is
// ErrNoSlot when there is no such slot, ErrWrongToken when password is not
// the one the slot was made with, and ErrKeyMismatch when the slot holds a
// key other than the file's.
func OpenSlot(path, id, password string) (*Box, error) {
	return openSlotFile(path, Slot{ID: id, Kind: SlotPassword}, password)
}

// OpenPasskeySlot opens the key file at path with the slot of id's passkey
// and that passkey's PRF output, with OpenSlot's errors.
func OpenPasskeySlot(path, id, passkey string, prf []byte) (*Box, error) {
	return openSlotFile(path, Slot{ID: id, Kind: SlotPasskey, Tag: passkey}, string(prf))
}

func openSlotFile(path string, want Slot, secret string) (*Box, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoSlot
	}
	if err != nil {
		return nil, fmt.Errorf("secretbox: read key: %w", err)
	}
	state, err := stateOf(raw)
	if err != nil {
		return nil, err
	}
	if state != KeyLocked {
		return nil, ErrNoSlot
	}
	lk, err := parseLocked(raw)
	if err != nil {
		return nil, err
	}
	key, err := lk.openSlot(want, secret)
	if err != nil {
		return nil, err
	}
	return New(key)
}

// openSlot returns the key the slot want names wraps under secret, with
// OpenSlot's errors.
func (lk lockedKey) openSlot(want Slot, secret string) ([]byte, error) {
	if lk.KeyID == "" {
		return nil, ErrNoSlot
	}
	for _, s := range lk.Slots {
		if !s.slot().same(want) {
			continue
		}
		key, err := unwrapKey(secret, slotSaltLabel, s.KDF, s.Iterations, s.Salt, s.Nonce, s.SealedKey, s.slot().aad())
		if err != nil {
			return nil, err
		}
		if keyID(key) != lk.KeyID {
			return nil, ErrKeyMismatch
		}
		return key, nil
	}
	return nil, ErrNoSlot
}

// PutSlot wraps box's key under secret as slot s in the locked key file at
// path, replacing the account's earlier password slot, or the slot of the
// same passkey. box must hold the key the file holds (ErrKeyMismatch
// otherwise), and the file must be locked (ErrNotLocked).
func PutSlot(path string, box *Box, s Slot, secret string) error {
	if err := checkSlot(box, s, secret); err != nil {
		return err
	}
	return updateLocked(path, func(lk *lockedKey) error {
		if lk.KeyID == "" || lk.KeyID != box.KeyID() {
			return ErrKeyMismatch
		}
		slot, err := makeSlot(box, s, secret)
		if err != nil {
			return err
		}
		for i := range lk.Slots {
			if lk.Slots[i].slot().same(s) {
				lk.Slots[i] = slot
				return nil
			}
		}
		lk.Slots = append(lk.Slots, slot)
		return nil
	})
}

func checkSlot(box *Box, s Slot, secret string) error {
	if s.ID == "" || len(s.ID) > maxSlotField || s.Kind == "" || len(s.Kind) > maxSlotField || len(s.Tag) > maxSlotField {
		return errors.New("secretbox: a slot needs an id and a kind of at most 128 bytes")
	}
	if s.Kind == SlotPasskey && s.Tag == "" {
		return errors.New("secretbox: a passkey's slot needs the passkey's id")
	}
	if secret == "" {
		return errors.New("secretbox: a slot needs a secret")
	}
	if box == nil {
		return ErrKeyMismatch
	}
	return nil
}

// makeSlot wraps box's key under secret as s.
func makeSlot(box *Box, s Slot, secret string) (keySlot, error) {
	w, err := wrapKey(box.key, secret, slotSaltLabel, s.aad())
	if err != nil {
		return keySlot{}, err
	}
	return keySlot{
		ID: s.ID, Kind: s.Kind, Tag: s.Tag,
		KDF: kdfName, Iterations: w.iterations, Salt: w.salt, Nonce: w.nonce, SealedKey: w.sealed,
	}, nil
}

// LockWithSlot makes the key file at path locked, opening with s.ID's slot
// under secret. A plain file that holds box's key is locked in place with
// that one slot and no operator-token wrapping, so from then on only slots
// open it; a missing file is written that way with box's key. A locked file
// keeps what it holds and gets the slot as PutSlot adds it. box must hold
// the file's key (ErrKeyMismatch otherwise), so every value sealed with it
// keeps opening.
func LockWithSlot(path string, box *Box, s Slot, secret string) error {
	if err := checkSlot(box, s, secret); err != nil {
		return err
	}
	for range writeAttempts {
		raw, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("secretbox: read key: %w", err)
		}
		if err == nil {
			state, err := stateOf(raw)
			if err != nil {
				return err
			}
			if state == KeyLocked {
				return PutSlot(path, box, s, secret)
			}
			if !hmac.Equal(raw, box.key) {
				return ErrKeyMismatch
			}
		}
		slot, err := makeSlot(box, s, secret)
		if err != nil {
			return err
		}
		content, err := encodeLocked(lockedKey{Format: lockedFormat, KeyID: box.KeyID(), Slots: []keySlot{slot}})
		if err != nil {
			return err
		}
		if raw == nil {
			err = createKeyFile(path, content)
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return err
		}
		if err := replaceKeyFileIf(path, raw, content); errors.Is(err, errChanged) {
			continue
		} else if err != nil {
			return err
		}
		return nil
	}
	return errKeepsChanging
}

// DropToken removes the operator-token wrapping from the locked key file at
// path, so that only its slots open it, and reports whether it did. token
// must open that wrapping (ErrWrongToken otherwise), and the file must hold
// a slot (ErrNoSlot otherwise): the last way to open the key never goes. A
// file without the wrapping is left as it is.
func DropToken(path, token string) (bool, error) {
	dropped := false
	err := updateLocked(path, func(lk *lockedKey) error {
		dropped = false
		if !lk.hasToken() {
			return errNoChange
		}
		key, err := lk.openToken(token)
		if err != nil {
			return err
		}
		if len(lk.Slots) == 0 || lk.KeyID != keyID(key) {
			return ErrNoSlot
		}
		lk.dropToken()
		dropped = true
		return nil
	})
	if errors.Is(err, errNoChange) {
		return false, nil
	}
	return dropped, err
}

// WrapToken wraps box's key under token as the operator-token wrapping of
// the locked key file at path, replacing one it holds and keeping its
// slots. box must hold the file's key (ErrKeyMismatch otherwise).
func WrapToken(path string, box *Box, token string) error {
	if token == "" {
		return errors.New("secretbox: no token to wrap the key under")
	}
	if box == nil {
		return ErrKeyMismatch
	}
	return updateLocked(path, func(lk *lockedKey) error {
		if lk.KeyID == "" || lk.KeyID != box.KeyID() {
			return ErrKeyMismatch
		}
		w, err := wrapKey(box.key, token, "", []byte(lockedFormat))
		if err != nil {
			return err
		}
		lk.KDF, lk.Iterations, lk.Salt, lk.Nonce, lk.SealedKey = kdfName, w.iterations, w.salt, w.nonce, w.sealed
		return nil
	})
}

// DropSlots removes every slot of the key file at path that drop reports,
// and returns how many went. A missing or plain file holds none, and a file
// is rewritten only when a slot goes. A file locked with slots alone keeps
// at least one: when every slot it holds would go, none does (ErrLastSlot).
func DropSlots(path string, drop func(Slot) bool) (int, error) {
	n := 0
	err := updateLocked(path, func(lk *lockedKey) error {
		n = 0
		kept := make([]keySlot, 0, len(lk.Slots))
		for _, s := range lk.Slots {
			if drop(s.slot()) {
				n++
				continue
			}
			kept = append(kept, s)
		}
		if n == 0 {
			return errNoChange
		}
		if len(kept) == 0 && !lk.hasToken() {
			return ErrLastSlot
		}
		lk.Slots = kept
		if len(lk.Slots) == 0 {
			lk.Slots = nil
		}
		return nil
	})
	switch {
	case errors.Is(err, errNoChange), errors.Is(err, ErrNotLocked):
		return 0, nil
	case err != nil:
		return 0, err
	}
	return n, nil
}

var errNoChange = errors.New("secretbox: nothing to change")

// updateLocked applies change to the locked key file at path and writes it
// back, starting again when another process changed the file meanwhile.
func updateLocked(path string, change func(*lockedKey) error) error {
	for range writeAttempts {
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNotLocked
		}
		if err != nil {
			return fmt.Errorf("secretbox: read key: %w", err)
		}
		state, err := stateOf(raw)
		if err != nil {
			return err
		}
		if state != KeyLocked {
			return ErrNotLocked
		}
		lk, err := parseLocked(raw)
		if err != nil {
			return err
		}
		if err := change(&lk); err != nil {
			return err
		}
		content, err := encodeLocked(lk)
		if err != nil {
			return err
		}
		if err := replaceKeyFileIf(path, raw, content); errors.Is(err, errChanged) {
			continue
		} else if err != nil {
			return err
		}
		return nil
	}
	return errKeepsChanging
}
