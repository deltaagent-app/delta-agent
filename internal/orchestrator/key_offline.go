package orchestrator

import (
	"context"
	"errors"
	"fmt"

	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// Commands that run without the server (`delta-agent secrets scrub|relock`,
// `delta-agent restore`) open a locked secrets key with the operator's token,
// or, since a key locked under accounts without token_sha256 holds no token
// wrapping, with an admin's username and password.
//
// The account must be one that may hold a key slot, an enabled admin with a
// password, as the server requires; the password must open that account's
// slot. The slot decides, not the stored password hash: the server checks
// the hash because a sign-in is about the account, but these commands are
// about the key file, whose slot anyone who can read it could try a
// password against anyway. A slot made with an admin's earlier password
// thus still opens with that one, as after a database restore. Nothing here
// writes the key file, the timeline or the database, and no error repeats
// the password. A passkey opens nothing here: only a browser can
// ask it.

// OfflineKey is how a command run without the server opens a locked
// secrets key: the operator's Token, or an admin's Username and Password.
type OfflineKey struct {
	Token    string
	Username string
	Password string
}

// OpenKeyAsAdmin opens the locked secrets key at keyPath with the key slot
// of the admin st names username. A key file that is not locked needs no
// password and is an error, so a wrong one is never taken for right.
func OpenKeyAsAdmin(ctx context.Context, st *store.Store, keyPath, username, password string) (*secretbox.Box, error) {
	rec, err := keyAdmin(ctx, st, keyPath, username, password)
	if err != nil {
		return nil, err
	}
	box, err := secretbox.OpenSlot(keyPath, rec.ID, password)
	if err != nil {
		return nil, slotError(rec, err)
	}
	return box, nil
}

// RelockKeyAsAdmin rewrites the locked secrets key at keyPath under
// newToken, or plain when newToken is "", opening it with the key slot of
// the admin st names username instead of the current token. The admins'
// slots stay under a new token; a plain key drops them.
func RelockKeyAsAdmin(ctx context.Context, st *store.Store, keyPath, username, password, newToken string) error {
	rec, err := keyAdmin(ctx, st, keyPath, username, password)
	if err != nil {
		return err
	}
	if err := secretbox.RelockWithSlot(keyPath, rec.ID, password, newToken); err != nil {
		return slotError(rec, err)
	}
	return nil
}

// keyAdmin returns the account username names when it may hold a key slot
// and the key file at keyPath is locked.
func keyAdmin(ctx context.Context, st *store.Store, keyPath, username, password string) (*store.UserRecord, error) {
	name, err := userauth.NormalizeUsername(username)
	if err != nil {
		return nil, err
	}
	if password == "" {
		return nil, errors.New("no password was given")
	}
	state, err := secretbox.Inspect(keyPath)
	if err != nil {
		return nil, err
	}
	switch state {
	case secretbox.KeyMissing:
		return nil, fmt.Errorf("there is no secrets key at %s, so no password opens one", keyPath)
	case secretbox.KeyPlain:
		return nil, fmt.Errorf("the secrets key at %s is not locked, so it needs no password: run this again without --user", keyPath)
	}
	rec, err := st.GetUserByUsername(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("no account is named %q", name)
	}
	if err != nil {
		return nil, err
	}
	if !slotAdmin(*rec) {
		return nil, fmt.Errorf("%s is not an enabled admin: only an admin's password opens the secrets key", rec.Username)
	}
	if !slotHolder(*rec) {
		return nil, fmt.Errorf("%s has no password, and a passkey opens the secrets key only in a browser: use the name of an admin whose password opens it", rec.Username)
	}
	return rec, nil
}

// slotError says why rec's slot did not open the key file, in words that
// never hold the password.
func slotError(rec *store.UserRecord, err error) error {
	switch {
	case errors.Is(err, secretbox.ErrNoSlot):
		return fmt.Errorf("%s's password does not open the secrets key: the key holds no slot for them yet. "+
			"An admin's slot is made when they sign in while the key is open; use the name of an admin whose sign-in opens it", rec.Username)
	case errors.Is(err, secretbox.ErrWrongToken):
		return fmt.Errorf("the password does not open %s's slot in the secrets key: it opens with the password "+
			"%s had when the slot was made", rec.Username, rec.Username)
	case errors.Is(err, secretbox.ErrKeyMismatch):
		return fmt.Errorf("%s's slot in the secrets key holds another key than the file: the key file was edited or replaced", rec.Username)
	case errors.Is(err, secretbox.ErrNotLocked):
		return errors.New("the secrets key is not locked, so it needs no password: run this again without --user")
	}
	return err
}
