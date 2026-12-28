package secretbox

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// KeyState is the format of a key file.
type KeyState string

const (
	// KeyMissing: there is no key file yet, so nothing has been sealed.
	KeyMissing KeyState = "missing"
	// KeyPlain: the file is the key's 32 bytes. Every process that can read
	// it, the operator's agents included, can open every sealed value.
	KeyPlain KeyState = "plain"
	// KeyLocked: the file holds the key sealed under the operator token, under
	// admins' passwords and passkeys (key slots), or both. On its own it
	// opens nothing.
	KeyLocked KeyState = "locked"
)

var (
	// ErrLocked reports a locked key file opened without a token.
	ErrLocked = errors.New("secretbox: the secrets key is locked with the operator token")
	// ErrWrongToken reports a token the key file was not locked with.
	ErrWrongToken = errors.New("secretbox: this token does not unlock the secrets key")
	// ErrPasswordsOnly reports a token offered to a key file locked with
	// admins' passwords alone (LockWithSlot): no token opens it.
	ErrPasswordsOnly = errors.New("secretbox: the secrets key is locked with admins' passwords only, not with a token")
)

const (
	lockedFormat = "platform-secrets-key/v2"
	kdfName      = "pbkdf2-sha512"
	// kdfIterations follows OWASP's figure for PBKDF2-HMAC-SHA512. The
	// operator token is usually random, so this mostly guards a chosen one.
	kdfIterations = 210_000
	// maxIterations bounds what a key file may ask for, so an edited file
	// cannot make an unlock run for hours.
	maxIterations = 10_000_000
	saltSize      = 16
)

// testIterations, when non-zero, replaces kdfIterations for files locked
// from now on. Only SetTestKDFIterations sets it, and only in a test binary.
var testIterations atomic.Int64

// SetTestKDFIterations makes keys locked from now on use n PBKDF2 iterations
// instead of kdfIterations, until the returned func restores the previous
// value. A locked file records its count, so files locked either way keep
// opening. It is for tests of other packages, whose every lock and unlock
// would otherwise spend a second or more on the KDF under -race; outside a
// test binary it panics, so a server can never weaken the KDF.
func SetTestKDFIterations(n int) (restore func()) {
	if !testing.Testing() {
		panic("secretbox: SetTestKDFIterations outside a test binary")
	}
	if n < 1 || n > maxIterations {
		panic(fmt.Sprintf("secretbox: SetTestKDFIterations(%d) out of range", n))
	}
	old := testIterations.Swap(int64(n))
	return func() { testIterations.Store(old) }
}

// lockIterations is the PBKDF2 count lockKey uses.
func lockIterations() int {
	if n := testIterations.Load(); n > 0 {
		return int(n)
	}
	return kdfIterations
}

// lockedKey is a locked key file. []byte fields are base64 in the JSON.
// The top-level fields wrap the key under the operator token; Slots wrap the
// same key again, under each admin's password and passkeys (see PutSlot). A file locked with admins'
// passwords alone (LockWithSlot) leaves the token's fields out: a build from
// before that refuses it as locked and never rewrites it.
type lockedKey struct {
	Format     string `json:"format"`
	KDF        string `json:"kdf,omitempty"`
	Iterations int    `json:"iterations,omitempty"`
	Salt       []byte `json:"salt,omitempty"`
	Nonce      []byte `json:"nonce,omitempty"`
	SealedKey  []byte `json:"sealed_key,omitempty"`
	// KeyID names the key the file holds (keyID), so a slot is never added
	// to a file that holds another key, nor opened into one. A build from
	// before slots ignores both fields, and drops them when it rewrites the
	// file; the slots are then made again at each admin's next sign-in.
	KeyID string    `json:"key_id,omitempty"`
	Slots []keySlot `json:"slots,omitempty"`
}

// hasToken reports whether the file wraps the key under an operator token.
func (lk lockedKey) hasToken() bool { return len(lk.SealedKey) > 0 }

// dropToken removes the operator token's wrapping.
func (lk *lockedKey) dropToken() {
	lk.KDF, lk.Iterations, lk.Salt, lk.Nonce, lk.SealedKey = "", 0, nil, nil, nil
}

// keySlot is one further wrapping of the key, under a secret only one person
// knows.
type keySlot struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Tag        string `json:"tag,omitempty"`
	KDF        string `json:"kdf"`
	Iterations int    `json:"iterations"`
	Salt       []byte `json:"salt"`
	Nonce      []byte `json:"nonce"`
	SealedKey  []byte `json:"sealed_key"`
}

// Inspect reports the format of the key file at path without opening it.
func Inspect(path string) (KeyState, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return KeyMissing, nil
	}
	if err != nil {
		return "", fmt.Errorf("secretbox: read key: %w", err)
	}
	return stateOf(raw)
}

func stateOf(raw []byte) (KeyState, error) {
	if len(raw) == keySize {
		return KeyPlain, nil
	}
	var lk lockedKey
	if json.Unmarshal(raw, &lk) == nil && lk.Format == lockedFormat {
		return KeyLocked, nil
	}
	return "", fmt.Errorf("secretbox: the key file is neither a %d-byte key nor a locked key", keySize)
}

// Load opens the key file at path. token is the operator token, or "" when
// there is none.
//
//   - With no file yet, a new key is created: locked under token when there
//     is one, plain otherwise.
//   - A plain file is locked in place when a token is given. The key itself
//     stays the same, so every value sealed with it still opens.
//   - A locked file needs the token it was locked with: ErrWrongToken for
//     another one, ErrLocked for none, ErrPasswordsOnly when only its slots
//     open it. A locked file from before key slots is given its key id in
//     place, so slots can be added to it.
//
// A file in neither format is an error and is never replaced: replacing it
// would make every stored value unreadable.
func Load(path, token string) (*Box, error) {
	for range writeAttempts {
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return create(path, token)
		}
		if err != nil {
			return nil, fmt.Errorf("secretbox: read key: %w", err)
		}
		key, state, err := openKeyFile(raw, token)
		if err != nil {
			return nil, err
		}
		switch {
		case state == KeyPlain && token != "":
			content, err := lockKey(key, token, nil)
			if err != nil {
				return nil, err
			}
			if err := replaceKeyFileIf(path, raw, content); errors.Is(err, errChanged) {
				continue
			} else if err != nil {
				return nil, err
			}
		case state == KeyLocked:
			// Best effort: the key opened, which is what the caller needs;
			// the id is written again on the next open if this fails.
			_ = stampKeyID(path, raw, key)
		}
		return New(key)
	}
	return nil, errKeepsChanging
}

// stampKeyID records the key's id in a locked file opened with the token,
// when it has none or names another key. Slots made for another key are
// dropped: they could only open that one.
func stampKeyID(path string, raw, key []byte) error {
	lk, err := parseLocked(raw)
	if err != nil {
		return err
	}
	id := keyID(key)
	if lk.KeyID == id {
		return nil
	}
	lk.KeyID, lk.Slots = id, nil
	content, err := encodeLocked(lk)
	if err != nil {
		return err
	}
	return replaceKeyFileIf(path, raw, content)
}

// LoadOrCreate is Load without a token: it creates and opens a plain key, and
// refuses a locked one with ErrLocked.
func LoadOrCreate(path string) (*Box, error) { return Load(path, "") }

// Relock rewrites the key file at path under newToken, or as a plain key
// when newToken is "". oldToken opens a locked file and is ignored for a
// plain one. The key itself does not change, so sealed values keep opening.
// A locked file keeps its slots; a plain one holds none, so storing the key
// plain drops them.
func Relock(path, oldToken, newToken string) error {
	return relock(path, newToken, func(raw []byte) ([]byte, KeyState, error) { return openKeyFile(raw, oldToken) })
}

// RelockWithSlot is Relock for a locked key file opened with id's password
// slot instead of the current token, such as one locked with
// admins' passwords alone. It keeps the slots under newToken, and drops
// them when newToken is "" and the key is stored plain. A file that is not
// locked is ErrNotLocked; the slot's errors are OpenSlot's.
func RelockWithSlot(path, id, password, newToken string) error {
	return relock(path, newToken, func(raw []byte) ([]byte, KeyState, error) {
		state, err := stateOf(raw)
		if err != nil {
			return nil, "", err
		}
		if state != KeyLocked {
			return nil, state, ErrNotLocked
		}
		lk, err := parseLocked(raw)
		if err != nil {
			return nil, state, err
		}
		key, err := lk.openSlot(Slot{ID: id, Kind: SlotPassword}, password)
		return key, state, err
	})
}

// relock rewrites the key file at path under newToken, or plain, with the
// key open opens from the file's content.
func relock(path, newToken string, open func(raw []byte) ([]byte, KeyState, error)) error {
	for range writeAttempts {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("secretbox: read key: %w", err)
		}
		key, state, err := open(raw)
		if err != nil {
			return err
		}
		content := key
		if newToken != "" {
			var slots []keySlot
			if state == KeyLocked {
				if lk, err := parseLocked(raw); err == nil && lk.KeyID == keyID(key) {
					slots = lk.Slots
				}
			}
			if content, err = lockKey(key, newToken, slots); err != nil {
				return err
			}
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

// openKeyFile returns the key a key file holds and the file's format.
func openKeyFile(raw []byte, token string) ([]byte, KeyState, error) {
	state, err := stateOf(raw)
	if err != nil {
		return nil, "", err
	}
	if state == KeyPlain {
		return raw, state, nil
	}
	if token == "" {
		return nil, state, ErrLocked
	}
	key, err := unlockKey(raw, token)
	return key, state, err
}

// create makes a new key file. When two processes race, one creates the
// file (O_EXCL) and the other opens it, so both seal with the same key.
func create(path, token string) (*Box, error) {
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("secretbox: generate key: %w", err)
	}
	content := key
	if token != "" {
		var err error
		if content, err = lockKey(key, token, nil); err != nil {
			return nil, err
		}
	}
	if err := createKeyFile(path, content); errors.Is(err, fs.ErrExist) {
		return Load(path, token)
	} else if err != nil {
		return nil, err
	}
	return New(key)
}

// Generate returns a Box for a new random key, which no file holds yet
// (LockWithSlot writes one).
func Generate() (*Box, error) {
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("secretbox: generate key: %w", err)
	}
	return New(key)
}

// createKeyFile writes content to a new owner-only file at path. It is
// fs.ErrExist (unwrapped) when the file exists.
func createKeyFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("secretbox: create key directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fs.ErrExist
	}
	if err != nil {
		return fmt.Errorf("secretbox: create key: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return fmt.Errorf("secretbox: write key: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("secretbox: write key: %w", err)
	}
	return nil
}

// writeAttempts bounds how often a rewrite of the key file starts again
// because another process changed the file meanwhile.
const writeAttempts = 5

var (
	// errChanged reports that the key file changed after it was read, so a
	// rewrite based on what was read would undo the other change.
	errChanged       = errors.New("secretbox: the key file changed meanwhile")
	errKeepsChanging = errors.New("secretbox: write key: the key file kept changing; try again")
)

// replaceKeyFileIf writes content to an owner-only temporary file beside
// path and renames it over path, so a crash leaves the old file or the new
// one, never half of either. It first checks that path still holds was:
// the server adds and drops slots while `delta-agent secrets relock` or
// `delta-agent token new` may rewrap the key from another process, and neither
// may undo the other. errChanged asks the caller to read the file again.
// The check and the rename are not one atomic step, but the window between
// them is a stat and a rename.
func replaceKeyFileIf(path string, was, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("secretbox: write key: %w", err)
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return fmt.Errorf("secretbox: write key: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(content); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("secretbox: write key: %w", err)
	}
	if cur, err := os.ReadFile(path); err != nil || !bytes.Equal(cur, was) {
		_ = os.Remove(name)
		return errChanged
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("secretbox: write key: %w", err)
	}
	return nil
}

// keyIDLabel is the HMAC message keyID signs.
const keyIDLabel = "platform-secrets-key/key-id"

// keyID names a key without revealing it: the first 16 bytes of
// HMAC-SHA256(key, keyIDLabel), in hex.
func keyID(key []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(keyIDLabel))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

// lockKey seals key under a key derived from token, keeping slots beside it.
func lockKey(key []byte, token string, slots []keySlot) ([]byte, error) {
	w, err := wrapKey(key, token, "", []byte(lockedFormat))
	if err != nil {
		return nil, err
	}
	return encodeLocked(lockedKey{
		Format:     lockedFormat,
		KDF:        kdfName,
		Iterations: w.iterations,
		Salt:       w.salt,
		Nonce:      w.nonce,
		SealedKey:  w.sealed,
		KeyID:      keyID(key),
		Slots:      slots,
	})
}

func encodeLocked(lk lockedKey) ([]byte, error) {
	b, err := json.MarshalIndent(lk, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("secretbox: encode key: %w", err)
	}
	return append(b, '\n'), nil
}

var errMalformed = errors.New("secretbox: the locked key file is malformed")

func parseLocked(raw []byte) (lockedKey, error) {
	var lk lockedKey
	if err := json.Unmarshal(raw, &lk); err != nil || lk.Format != lockedFormat {
		return lockedKey{}, errMalformed
	}
	return lk, nil
}

// wrapping is the key sealed under one secret.
type wrapping struct {
	iterations          int
	salt, nonce, sealed []byte
}

// wrapKey seals key under a key derived from secret. label goes before the
// salt in the derivation (see slotSaltLabel); aad binds the wrapping to its
// place in the file.
func wrapKey(key []byte, secret, label string, aad []byte) (wrapping, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return wrapping{}, fmt.Errorf("secretbox: salt: %w", err)
	}
	iterations := lockIterations()
	aead, err := tokenAEAD(secret, append([]byte(label), salt...), iterations)
	if err != nil {
		return wrapping{}, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return wrapping{}, fmt.Errorf("secretbox: nonce: %w", err)
	}
	return wrapping{iterations: iterations, salt: salt, nonce: nonce, sealed: aead.Seal(nil, nonce, key, aad)}, nil
}

// unwrapKey opens one wrapping with secret: ErrWrongToken when secret is
// not the one it was sealed under, errMalformed when its fields are out of
// bounds.
func unwrapKey(secret, label, kdf string, iterations int, salt, nonce, sealed, aad []byte) ([]byte, error) {
	if kdf != kdfName || iterations < 1 || iterations > maxIterations || len(salt) == 0 {
		return nil, errMalformed
	}
	aead, err := tokenAEAD(secret, append([]byte(label), salt...), iterations)
	if err != nil {
		return nil, err
	}
	if len(nonce) != aead.NonceSize() {
		return nil, errMalformed
	}
	key, err := aead.Open(nil, nonce, sealed, aad)
	if err != nil {
		return nil, ErrWrongToken
	}
	if len(key) != keySize {
		return nil, errMalformed
	}
	return key, nil
}

// unlockKey opens a locked key file with token.
func unlockKey(raw []byte, token string) ([]byte, error) {
	var lk lockedKey
	if err := json.Unmarshal(raw, &lk); err != nil {
		return nil, errMalformed
	}
	return lk.openToken(token)
}

// openToken opens the operator token's wrapping with token.
func (lk lockedKey) openToken(token string) ([]byte, error) {
	if !lk.hasToken() {
		return nil, ErrPasswordsOnly
	}
	return unwrapKey(token, "", lk.KDF, lk.Iterations, lk.Salt, lk.Nonce, lk.SealedKey, []byte(lockedFormat))
}

// tokenAEAD derives the key-encryption key from the operator token.
//
// It uses HMAC-SHA512, not SHA-256: config.toml may hold the token's SHA-256
// ([server] token_sha256), and HMAC-SHA256 replaces a key longer than its
// 64-byte block by the key's SHA-256. For a long token that hash would then
// unlock the file. HMAC-SHA512 hashes a long key with SHA-512 instead.
func tokenAEAD(token string, salt []byte, iterations int) (cipher.AEAD, error) {
	kek, err := pbkdf2.Key(sha512.New, token, salt, iterations, keySize)
	if err != nil {
		return nil, fmt.Errorf("secretbox: derive key: %w", err)
	}
	block, err := aes.NewCipher(kek)
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	return aead, nil
}
