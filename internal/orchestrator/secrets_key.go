package orchestrator

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
)

// The secrets key seals every secret and connection value (internal/secretbox).
// The agents run as the operator's OS user and can read the state directory,
// so whenever auth is on the key file is stored locked under the operator
// token. How it opens depends on how config.toml holds that token:
//
//   - [server] token_sha256: nothing on disk opens it. The server opens it
//     with the token the human presents (UnlockSecrets, called for every
//     request the operator's token authenticates), or with an admin's
//     password or passkey at their sign-in (key_slots.go, key_passkeys.go),
//     and keeps it in memory only.
//     Until then it is locked: values cannot be read or written, tasks whose
//     project holds sealed values wait in the queue, and their agents' text
//     waits rather than be stored or shown unmasked (maskBlocked).
//   - user accounts and no token_sha256: only admins' passwords
//     stay off disk, so the key is locked with their key slots alone. The
//     first admin password the server sees (a sign-in, a new admin, the
//     panel's password field) locks a plain key in place; a key locked
//     under a plaintext [server] token loses that wrapping once a slot
//     opens it. After a restart it waits for an admin's sign-in with their
//     password or a passkey that opens it.
//     Losing every admin's password and passkey then loses every value, which Settings
//     and doctor say before and after; token_sha256 is the way back in.
//   - [server] token: the server opens it with that token. An agent can read
//     the token there too, so this protects copies of the state directory,
//     not the values from the agents.
//   - auth off: the key is stored plain.

// ErrSecretsLocked reports that the secrets key is locked. The API answers it
// with 503 secrets_locked.
var ErrSecretsLocked = errors.New("the secrets key is locked")

// vault holds the sealing key and which runs already read which secret. mu
// guards every field but settled; it is a leaf lock.
type vault struct {
	mu  sync.Mutex
	box *secretbox.Box
	// plain marks a box opened from a plain key file that is to be locked:
	// in place by the next UnlockSecrets under token_sha256, or by the next
	// admin password under accounts (lockWithPassword).
	plain bool
	// refused is the SHA-256 of the last token that did not open the key
	// file, with the file's stamp then, so that token is not stretched again
	// on every request or tick.
	refused      [sha256.Size]byte
	refusedStamp keyStamp
	used         map[string]bool
	// settled is set once box is open for good (not plain under
	// token_sha256): nothing a request presents can change it any more.
	// Read without mu on every request.
	settled atomic.Bool
	// tokenless marks a key opened with an admin's key slot under
	// token_sha256 from a file no token opens (locked under accounts
	// alone): the next request with the operator's token wraps it under the
	// token too (wrapOperatorToken). Read without mu on every request.
	tokenless atomic.Bool
	// offlineAccounts is whether user accounts exist, for an orchestrator
	// without a store (SecretsKeyOffline).
	offlineAccounts bool
}

// keyStamp identifies one version of the key file.
type keyStamp struct {
	size int64
	mod  time.Time
	ok   bool
}

func stampKey(path string) keyStamp {
	info, err := os.Stat(path)
	if err != nil {
		return keyStamp{}
	}
	return keyStamp{size: info.Size(), mod: info.ModTime(), ok: true}
}

// stateDir is where instance state that travels with the database lives:
// [storage] data_dir, or the database's own folder when that is unset.
func (o *Orchestrator) stateDir() string {
	if d := strings.TrimSpace(o.conf().Storage.DataDir); d != "" {
		return d
	}
	if o.st != nil {
		if p := o.st.Path(); p != "" {
			return filepath.Dir(p)
		}
	}
	if db := strings.TrimSpace(o.conf().Server.DB); db != "" {
		return filepath.Dir(db)
	}
	return ""
}

// SecretsKeyPath is where cfg's instance keeps its secrets key.
func SecretsKeyPath(cfg config.Config) (string, error) {
	o := &Orchestrator{}
	o.cfg.Store(&cfg)
	return o.keyPath()
}

// SecretsKeyOffline reports the secrets key of cfg's instance as a process
// without the operator's token sees it: a locked key is "locked", whether or
// not a running server holds it open. accounts says whether user accounts
// exist, which decides how the key is to be locked.
func SecretsKeyOffline(cfg config.Config, accounts bool) SecretsKeyStatus {
	o := &Orchestrator{log: slog.New(slog.DiscardHandler)}
	o.cfg.Store(&cfg)
	o.vault.offlineAccounts = accounts
	return o.SecretsKey()
}

func (o *Orchestrator) keyPath() (string, error) {
	dir := o.stateDir()
	if dir == "" {
		return "", errors.New("no state directory for the secrets key")
	}
	return filepath.Join(dir, secretbox.KeyFile), nil
}

// authMode is how config.toml holds the operator token.
type authMode int

const (
	authOff authMode = iota
	authToken
	authHash
	// authPasswords: user accounts exist and config.toml holds no token's
	// hash, so the key is locked with admins' key slots alone. A
	// plaintext [server] token still signs in, but stops opening the key
	// once an admin's slot does.
	authPasswords
)

// authMode reads whether accounts exist from the store (cached for a few
// seconds): never call it holding vault.mu.
func (o *Orchestrator) authMode() authMode {
	srv := o.conf().Server
	switch {
	case srv.TokenSHA256 != "":
		return authHash
	case o.hasAccounts():
		return authPasswords
	case srv.Token != "":
		return authToken
	default:
		return authOff
	}
}

// hasAccounts reports whether user accounts exist. A store error counts as
// none: the key is then handled as without accounts, which never makes a
// locked key plain.
func (o *Orchestrator) hasAccounts() bool {
	if o.st == nil {
		return o.vault.offlineAccounts
	}
	ok, err := o.AccountsEnabled(context.Background())
	if err != nil {
		o.log.Debug("secrets key: count accounts", "err", err)
		return false
	}
	return ok
}

// sealer returns the instance's sealing box. With [server] token or auth
// off it opens (or creates) the key file itself. With token_sha256 it opens
// only a plain key file from before the key was locked; a locked or missing
// one waits for UnlockSecrets and is ErrSecretsLocked until then.
func (o *Orchestrator) sealer() (*secretbox.Box, error) {
	o.vault.mu.Lock()
	box := o.vault.box
	o.vault.mu.Unlock()
	if box != nil {
		return box, nil
	}
	mode := o.authMode()
	o.vault.mu.Lock()
	defer o.vault.mu.Unlock()
	if o.vault.box != nil {
		return o.vault.box, nil
	}
	path, err := o.keyPath()
	if err != nil {
		return nil, err
	}
	if mode == authPasswords {
		return o.openForPasswordsLocked(path)
	}
	if mode == authHash {
		info, err := secretbox.Describe(path)
		if err != nil {
			return nil, err
		}
		if info.State != secretbox.KeyPlain {
			switch {
			case info.State == secretbox.KeyLocked && !info.Token:
				return nil, keyError(secretbox.ErrPasswordsOnly, mode)
			case o.refusedLocked(path):
				return nil, keyError(secretbox.ErrWrongToken, mode)
			}
			return nil, keyError(secretbox.ErrLocked, mode)
		}
		box, err = secretbox.LoadOrCreate(path)
		if err != nil {
			return nil, keyError(err, mode)
		}
		o.vault.box, o.vault.plain = box, true
		return box, nil
	}
	box, err = o.openKeyLocked(path, o.conf().Server.Token, mode)
	if err != nil {
		return nil, err
	}
	o.vault.box = box
	o.vault.settled.Store(true)
	return box, nil
}

// openForPasswordsLocked opens the key under accounts without
// token_sha256. A plain file opens as it is, and a missing one is created
// plain, until the next admin password locks it (lockWithPassword); a file
// still locked under the plaintext [server] token opens with it until an
// admin's slot replaces that wrapping (retireConfigToken). Anything else
// waits for an admin's password sign-in. Callers hold vault.mu.
func (o *Orchestrator) openForPasswordsLocked(path string) (*secretbox.Box, error) {
	info, err := secretbox.Describe(path)
	if err != nil {
		return nil, err
	}
	if info.State != secretbox.KeyLocked {
		box, err := secretbox.LoadOrCreate(path)
		if err != nil {
			return nil, keyError(err, authPasswords)
		}
		o.vault.box, o.vault.plain = box, true
		return box, nil
	}
	if token := o.conf().Server.Token; token != "" && info.Token {
		box, err := o.openKeyLocked(path, token, authPasswords)
		if err != nil {
			return nil, err
		}
		o.vault.box = box
		o.vault.settled.Store(true)
		return box, nil
	}
	if !info.Token && len(info.Slots) == 0 {
		return nil, keyError(errNoWayIn, authPasswords)
	}
	return nil, keyError(secretbox.ErrLocked, authPasswords)
}

// errNoWayIn reports a key file locked with slots alone that holds none.
var errNoWayIn = errors.New("no admin's password or passkey and no operator token opens the secrets key")

// UnlockSecrets opens the secrets key with the operator's token. The API
// calls it for every request that token authenticates, and returns at once
// when the key is already open. A missing key file is created locked under
// the token, and a plain one is locked in place. A token that does not open
// the file is logged once (never the token) and leaves the key locked. Under
// accounts without token_sha256 the token is in config.toml, so it neither
// opens nor locks the key here.
func (o *Orchestrator) UnlockSecrets(token string) {
	if token == "" {
		return
	}
	if o.vault.settled.Load() {
		if o.vault.tokenless.Load() {
			o.wrapOperatorToken(token)
		}
		return
	}
	mode := o.authMode()
	if mode != authHash && mode != authToken {
		return
	}
	path, err := o.keyPath()
	if err != nil {
		return
	}
	o.vault.mu.Lock()
	opened := false
	if !o.vault.settled.Load() {
		wasLocked := o.vault.box == nil
		if box, err := o.openKeyLocked(path, token, mode); err == nil {
			o.vault.box, o.vault.plain = box, false
			o.vault.settled.Store(true)
			opened = wasLocked
		}
	}
	o.vault.mu.Unlock()
	if opened {
		o.log.Info("secrets key unlocked")
		o.keyOpened(context.Background())
	}
}

// wrapOperatorToken wraps the open key under the operator's token when it
// was opened with an admin's password from a file no token opens: a key
// locked under accounts alone gets token_sha256 as its way back in on the
// first request with that token. Only the token token_sha256 names is
// wrapped, whoever calls.
func (o *Orchestrator) wrapOperatorToken(token string) {
	want := o.conf().Server.TokenSHA256
	sum := sha256.Sum256([]byte(token))
	if want == "" || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(want)) != 1 {
		return
	}
	path, err := o.keyPath()
	if err != nil {
		return
	}
	o.vault.mu.Lock()
	defer o.vault.mu.Unlock()
	if !o.vault.tokenless.Load() || o.vault.box == nil {
		return
	}
	// Tried once per start: a failure is logged, and the next start tries
	// again.
	o.vault.tokenless.Store(false)
	if err := secretbox.WrapToken(path, o.vault.box, token); err != nil {
		o.log.Warn("secrets key: could not lock it with the operator's token too", "err", err)
		return
	}
	o.log.Info("secrets key: the operator's token opens it again, beside the admins' passwords")
}

// openKeyLocked opens the key file with token. Callers hold vault.mu.
func (o *Orchestrator) openKeyLocked(path, token string, mode authMode) (*secretbox.Box, error) {
	stamp := stampKey(path)
	sum := sha256.Sum256([]byte(token))
	if token != "" && stamp.ok && o.vault.refusedStamp == stamp && o.vault.refused == sum {
		return nil, keyError(secretbox.ErrWrongToken, mode)
	}
	box, err := secretbox.Load(path, token)
	if errors.Is(err, secretbox.ErrWrongToken) {
		o.vault.refused, o.vault.refusedStamp = sum, stamp
		o.log.Warn("secrets key: the operator's token does not open it; if the token changed, run `delta-agent secrets relock`")
	}
	if err != nil {
		return nil, keyError(err, mode)
	}
	return box, nil
}

// refusedLocked reports whether a token already failed on the current key
// file. Callers hold vault.mu.
func (o *Orchestrator) refusedLocked(path string) bool {
	stamp := stampKey(path)
	return stamp.ok && o.vault.refusedStamp == stamp
}

// keyError turns a key file failure into what an API caller can act on.
func keyError(err error, mode authMode) error {
	switch {
	case errors.Is(err, errNoWayIn):
		return fmt.Errorf("%w: %w, so the stored values cannot be opened", ErrSecretsLocked, err)
	case mode == authPasswords && (errors.Is(err, secretbox.ErrLocked) || errors.Is(err, secretbox.ErrWrongToken)):
		return fmt.Errorf("%w until an admin signs in with their password or a passkey that opens it", ErrSecretsLocked)
	case errors.Is(err, secretbox.ErrPasswordsOnly):
		return fmt.Errorf("%w without an operator token, until an admin signs in with their password or a passkey that opens it; the operator's token is added to it after that", ErrSecretsLocked)
	case errors.Is(err, secretbox.ErrWrongToken):
		return fmt.Errorf("%w: the operator's token does not open it; if the token changed, the operator runs `delta-agent secrets relock`", ErrSecretsLocked)
	case errors.Is(err, secretbox.ErrLocked) && mode == authOff:
		return fmt.Errorf("%w: sign-in is off, but the key file is locked with an operator token; turn [server] auth on again with that token, or store the key plain with `delta-agent secrets relock`", ErrSecretsLocked)
	case errors.Is(err, secretbox.ErrLocked):
		return fmt.Errorf("%w until it is opened: by a request with the operator's token, or an admin's sign-in with their password or a passkey that opens it", ErrSecretsLocked)
	}
	return err
}

// SecretsKeyStatus describes the secrets key without opening anything.
type SecretsKeyStatus struct {
	// State is "none" (nothing sealed yet), "plain", "locked" or "open".
	State string `json:"state"`
	// Protected reports that the key file opens nothing on its own and
	// config.toml holds no token that opens it, so an agent reading the
	// state directory cannot open a value.
	Protected bool `json:"protected"`
	// Slots is how many admins' passwords open the locked key besides the
	// operator token.
	Slots int `json:"slots,omitempty"`
	// PasskeySlots is how many admins' passkeys open it too.
	PasskeySlots int `json:"passkey_slots,omitempty"`
	// OwnSlot reports that the asking person's own password opens it. Only
	// SecretsKeyFor sets it.
	OwnSlot bool `json:"own_slot,omitempty"`
	// OwnPasskeyHosts are the host names at which one of the asking
	// person's passkeys opens it: a passkey works only where it was added.
	// Only SecretsKeyFor sets it.
	OwnPasskeyHosts []string `json:"own_passkey_hosts,omitempty"`
	// PasswordsOnly reports that only admins' passwords and passkeys open
	// the key, or will once an admin's password locks it: no operator token
	// does, so losing them all loses every value.
	PasswordsOnly bool `json:"passwords_only,omitempty"`
	// Lockable reports that the asking admin's password would lock the
	// key now, or let it open the key too. Only SecretsKeyFor sets it.
	Lockable bool `json:"lockable,omitempty"`
	// Note says what to do about an unprotected or locked key. NoteMsg is
	// Note as the panel's catalogue words it; a raw error has none.
	Note    string    `json:"note,omitempty"`
	NoteMsg *i18n.Msg `json:"note_msg,omitempty"`
}

// What the secrets key's state means and what to do about it. Text in
// backticks is a command or a config key; the panel draws it as code.
var (
	msgKeyAuthOff = i18n.Define("server.secrets.key.authOff",
		"Sign-in is off, so the key is stored as it is: an agent can read it and open every value. Turning sign-in on under Settings › Access locks it.",
		"Settings › Connections, about the key that seals every stored value. Settings › Access is a place in the panel.")
	msgKeyPlainToken = i18n.Define("server.secrets.key.plainToken",
		"config.toml holds the operator token in plaintext, and that token opens the key, so an agent can open every value. Replace [server] token with token_sha256.",
		"About the key that seals every stored value. config.toml, [server] token and token_sha256 are a file and its settings: keep them as they are.")
	msgKeyLockedNoAuth = i18n.Define("server.secrets.key.lockedNoAuth",
		"Sign-in is off, but the key is locked with an operator token. Turn sign-in on again with that token ([server] auth), or run `delta-agent secrets relock`.",
		"About the key that seals every stored value. Keep the command in backticks as it is.")
	msgKeyWrongToken = i18n.Define("server.secrets.key.wrongToken",
		"The operator's token does not open the key. If the token changed, run `delta-agent secrets relock`.",
		"About the key that seals every stored value. Keep the command in backticks as it is.")
	msgKeyWaiting = i18n.Define("server.secrets.key.waiting",
		"The key opens when somebody signs in with the operator's token. A link of `delta-agent token url` does not carry it.",
		"About the key that seals every stored value: it is locked until the person signed in makes a request.")
	msgKeyPlainUntilNext = i18n.Define("server.secrets.key.plainUntilNext",
		"The key is still stored as it is; it is locked with the operator's token on the human's next request.",
		"About the key that seals every stored value.")
	msgKeyWaitingSlots = i18n.Define("server.secrets.key.waitingSlots",
		"The key opens with the operator's token on the human's next request, or when an admin signs in with their password or a passkey that opens it.",
		"About the key that seals every stored value: it is locked until someone presents the operator token or an admin signs in with a password, or with a passkey that was let open it.")
	msgKeyLockedNoAuthSlots = i18n.Define("server.secrets.key.lockedNoAuthSlots",
		"No operator token is configured, but the key is locked with one. It opens when an admin signs in with their password or a passkey that opens it; or configure that token again, or run `delta-agent secrets relock`.",
		"About the key that seals every stored value. Keep the command in backticks as it is.")
	// Accounts without token_sha256: the key is locked with
	// admins' key slots alone, and losing what opens them loses every value.
	msgKeyPasswordsPending = i18n.Define("server.secrets.key.passwordsPending",
		"With user accounts and no [server] token_sha256, the next admin to sign in with their password locks the key with it. From then on only admins' passwords and passkeys open it: if every admin loses theirs, the stored values are lost for good. To keep a way back in, set token_sha256 first with `delta-agent token new`.",
		"About the key that seals every stored value, before it is locked with admins' passwords. [server] token_sha256 is a config.toml setting; keep it and the command in backticks as they are.")
	msgKeyPasswordsConfigToken = i18n.Define("server.secrets.key.passwordsConfigToken",
		"config.toml holds the operator token in plaintext, and that token opens the key, so an agent can open every value. The next admin to sign in with their password locks it with that password instead. From then on only admins' passwords and passkeys open it: if every admin loses theirs, the stored values are lost for good. To keep a way back in, set [server] token_sha256 first with `delta-agent token new`.",
		"About the key that seals every stored value. config.toml and [server] token_sha256 are a file and its setting; keep them and the command in backticks as they are.")
	msgKeyPasswordsWaiting = i18n.Define("server.secrets.key.passwordsWaiting",
		"The key opens when an admin signs in with their password or a passkey that opens it. Nothing else does: if every admin loses theirs, the stored values are lost for good. To keep a way back in, set [server] token_sha256 with `delta-agent token new`.",
		"About the key that seals every stored value, locked with admins' passwords and passkeys alone. [server] token_sha256 is a config.toml setting; keep it and the command in backticks as they are.")
	msgKeyPasswordsOnly = i18n.Define("server.secrets.key.passwordsOnly",
		"Only admins' passwords and passkeys open the key: if every admin loses theirs, the stored values are lost for good. To keep a way back in, set [server] token_sha256 with `delta-agent token new`.",
		"About the key that seals every stored value, open now and locked with admins' passwords and passkeys alone. [server] token_sha256 is a config.toml setting; keep it and the command in backticks as they are.")
	msgKeyTokenPendingLocked = i18n.Define("server.secrets.key.tokenPendingLocked",
		"The key opens when an admin signs in with their password or a passkey that opens it; no operator token does yet. The next request with the operator's token after that locks it with that token too.",
		"About the key that seals every stored value, after [server] token_sha256 was set on a key locked with admins' passwords and passkeys alone.")
	msgKeyTokenPending = i18n.Define("server.secrets.key.tokenPending",
		"Only admins' passwords and passkeys open the key so far: the next request with the operator's token locks it with that token too.",
		"About the key that seals every stored value, open now, after [server] token_sha256 was set on a key locked with admins' passwords and passkeys alone.")
	msgKeyNoWayIn = i18n.Define("server.secrets.key.noWayIn",
		"No admin's password or passkey and no operator token opens the key any more, so the stored values cannot be opened. Move secrets.key aside and enter the values again.",
		"About the key that seals every stored value when nothing can open it. secrets.key is a file name: keep it.")
)

var (
	noteAuthOff      = msgKeyAuthOff.Text(nil)
	notePlainToken   = msgKeyPlainToken.Text(nil)
	noteLockedNoAuth = msgKeyLockedNoAuth.Text(nil)
	noteWrongToken   = msgKeyWrongToken.Text(nil)
	noteWaiting      = msgKeyWaiting.Text(nil)
)

// note sets the status's note to m.
func (s *SecretsKeyStatus) note(m i18n.Message) {
	s.Note, s.NoteMsg = m.Say(nil)
}

// countSlots sets how many passwords and passkeys open the key.
func (s *SecretsKeyStatus) countSlots(info secretbox.KeyInfo) {
	s.Slots, s.PasskeySlots = info.Count(secretbox.SlotPassword), info.Count(secretbox.SlotPasskey)
}

// SecretsKey reports the secrets key's state.
func (o *Orchestrator) SecretsKey() SecretsKeyStatus {
	path, err := o.keyPath()
	if err != nil {
		return SecretsKeyStatus{State: "none", Note: err.Error()}
	}
	info, err := secretbox.Describe(path)
	if err != nil {
		return SecretsKeyStatus{State: "locked", Note: err.Error()}
	}
	mode := o.authMode()
	o.vault.mu.Lock()
	open := o.vault.box != nil && !o.vault.plain
	refused := o.refusedLocked(path)
	o.vault.mu.Unlock()
	if mode == authPasswords {
		return passwordsStatus(info, open, o.conf().Server.Token != "")
	}
	switch info.State {
	case secretbox.KeyMissing:
		s := SecretsKeyStatus{State: "none", Protected: mode == authHash}
		switch mode {
		case authOff:
			s.note(msgKeyAuthOff)
		case authToken:
			s.note(msgKeyPlainToken)
		}
		return s
	case secretbox.KeyPlain:
		s := SecretsKeyStatus{State: "plain"}
		switch mode {
		case authOff:
			s.note(msgKeyAuthOff)
		case authToken:
			s.note(msgKeyPlainToken)
		default:
			s.note(msgKeyPlainUntilNext)
		}
		return s
	}
	slots := len(info.Slots)
	s := SecretsKeyStatus{State: "locked", Protected: mode == authHash}
	s.countSlots(info)
	if open {
		s.State = "open"
	}
	switch {
	case !info.Token && slots == 0:
		s.note(msgKeyNoWayIn)
	case mode == authHash && !info.Token:
		// Locked under accounts alone, then token_sha256 was set: the
		// token is added once an admin's password opens it.
		s.PasswordsOnly = true
		if open {
			s.note(msgKeyTokenPending)
		} else {
			s.note(msgKeyTokenPendingLocked)
		}
	case mode == authOff && !open && slots > 0:
		s.note(msgKeyLockedNoAuthSlots)
	case mode == authOff:
		s.note(msgKeyLockedNoAuth)
	case mode == authToken:
		s.note(msgKeyPlainToken)
		if !open && refused {
			s.note(msgKeyWrongToken)
		}
	case !open && refused:
		s.note(msgKeyWrongToken)
	case !open && slots > 0:
		s.note(msgKeyWaitingSlots)
	case !open:
		s.note(msgKeyWaiting)
	}
	return s
}

// passwordsStatus is the key's state under accounts without token_sha256:
// locked with admins' passwords alone once an admin's password
// reached the server. configToken says config.toml holds a plaintext
// [server] token.
func passwordsStatus(info secretbox.KeyInfo, open, configToken bool) SecretsKeyStatus {
	switch info.State {
	case secretbox.KeyMissing:
		s := SecretsKeyStatus{State: "none", PasswordsOnly: true}
		s.note(msgKeyPasswordsPending)
		return s
	case secretbox.KeyPlain:
		s := SecretsKeyStatus{State: "plain", PasswordsOnly: true}
		s.note(msgKeyPasswordsPending)
		return s
	}
	slots := len(info.Slots)
	s := SecretsKeyStatus{State: "locked", Protected: true}
	s.countSlots(info)
	if open {
		s.State = "open"
	}
	switch {
	case info.Token && configToken:
		// Still under the plaintext token, until an admin's slot replaces
		// that wrapping.
		s.Protected, s.PasswordsOnly = false, true
		s.note(msgKeyPasswordsConfigToken)
	case info.Token:
		// Under a token config.toml no longer names: whoever kept it can
		// still open the key, so it is a way back in.
		switch {
		case !open && slots > 0:
			s.note(msgKeyLockedNoAuthSlots)
		case !open:
			s.note(msgKeyLockedNoAuth)
		}
	case slots == 0:
		s.note(msgKeyNoWayIn)
	case open:
		s.PasswordsOnly = true
		s.note(msgKeyPasswordsOnly)
	default:
		s.PasswordsOnly = true
		s.note(msgKeyPasswordsWaiting)
	}
	return s
}

// SecretsKeyFor is SecretsKey as userID sees it: OwnSlot says whether their
// own password opens the key, OwnPasskeyHosts where a passkey of theirs does,
// and Lockable whether their password would lock it now or open it too. An empty userID (the operator token, an instance without
// accounts) is SecretsKey.
func (o *Orchestrator) SecretsKeyFor(ctx context.Context, userID string) SecretsKeyStatus {
	s := o.SecretsKey()
	if userID == "" {
		return s
	}
	rec, err := o.st.GetUser(ctx, userID)
	if err != nil || !slotAdmin(*rec) {
		return s
	}
	if s.PasskeySlots > 0 {
		s.OwnPasskeyHosts = o.keyPasskeyHosts(ctx, rec.ID)
	}
	if !slotHolder(*rec) {
		return s
	}
	if s.Slots > 0 {
		if path, locked := o.lockedKeyPath(); locked {
			if slots, err := secretbox.ListSlots(path); err == nil {
				s.OwnSlot = hasSlot(slots, rec.ID, slotTag(rec.PasswordHash))
			}
		}
	}
	// Under accounts alone an admin's password locks a key that is not
	// locked yet, or opens an open one too, which leaves one more way in.
	s.Lockable = s.PasswordsOnly && s.State != "locked" && !s.OwnSlot && o.authMode() == authPasswords
	return s
}

// keyLocked reports whether the secrets key exists but cannot be opened now.
func (o *Orchestrator) keyLocked() bool {
	if o.vault.settled.Load() {
		return false
	}
	_, err := o.sealer()
	return errors.Is(err, ErrSecretsLocked)
}

// maskBlocked reports whether the text of projectID's tasks must wait for
// the secrets key: it is locked, and the project holds sealed values the
// masker cannot open (a secret, or a loaded connection with credentials).
// Such text is neither stored nor returned until the key opens, so a value
// an agent prints is never kept or shown unmasked.
func (o *Orchestrator) maskBlocked(ctx context.Context, projectID string) bool {
	return o.keyLocked() && o.projectHoldsSealedValues(ctx, projectID)
}

// projectHoldsSealedValues reports whether a task of projectID could have
// seen a sealed value: a secret of the project or shared with it, or
// credentials of a connection the project loads. A store failure counts as
// yes.
func (o *Orchestrator) projectHoldsSealedValues(ctx context.Context, projectID string) bool {
	projectID = strings.TrimSpace(projectID)
	secrets, err := o.reachingSecrets(ctx, projectID)
	if err != nil {
		return true
	}
	for _, r := range secrets {
		if r.SealedValue != "" {
			return true
		}
	}
	rows, err := o.st.ListConnections(ctx)
	if err != nil {
		return true
	}
	optOuts, err := o.st.ConnectionOptOuts(ctx)
	if err != nil {
		return true
	}
	for _, r := range rows {
		if !connectionReaches(r.Enabled, r.Scope, r.Projects, optOuts[r.ID], projectID) {
			continue
		}
		if r.SealedEnv != "" || r.SealedHeaders != "" {
			return true
		}
	}
	return false
}

// applySecretsHolds keeps queued tasks waiting while the secrets key is
// locked and their project holds sealed values: the launch could not load
// the project's connections, and the transcript could not be masked. They
// start once the human's next request opens the key. held is extended and
// returned.
func (o *Orchestrator) applySecretsHolds(ctx context.Context, queued []model.Task, held map[string]bool) map[string]bool {
	if !o.keyLocked() {
		return held
	}
	needs := map[string]bool{}
	for _, t := range queued {
		if !t.AutoStart || held[t.ID] {
			continue
		}
		hold, seen := needs[t.ProjectID]
		if !seen {
			hold = o.projectHoldsSealedValues(ctx, t.ProjectID)
			needs[t.ProjectID] = hold
		}
		if !hold {
			continue
		}
		if held == nil {
			held = map[string]bool{}
		}
		held[t.ID] = true
		o.log.Debug("queue: holding task until the secrets key unlocks", "task", t.ID)
	}
	return held
}
