// Package secretbox seals credential values at rest with a key kept next to
// the database.
//
// A sealed value is "v1:" followed by base64 (standard, padded) of a random
// 12-byte nonce and the AES-256-GCM ciphertext. The key is 32 random bytes,
// stored in a file only the owner can read and created on first use.
//
// The agents run as the operator's OS user and can read that file, so the
// key is stored locked: sealed with AES-256-GCM under a key derived from the
// operator token (see Load). With [server] token_sha256, nothing on disk
// unlocks it, and the database and key file together open nothing. A plain
// key file (the 32 bytes as they are) is what an instance without auth keeps;
// it protects copies of the database, not the values from the agents.
//
// A locked key file may also hold key slots: the same key wrapped again under
// each admin's password, and under a secret each of their passkeys gives
// (see PutSlot), so their sign-in opens it after a restart without the
// operator token. The slots live in the key file, not in
// the database, so a database backup still opens nothing on its own. With
// user accounts and no hashed operator token, the file is locked with slots
// alone (LockWithSlot): nothing on disk opens it, and losing every admin's
// password and passkey loses the key.
package secretbox

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// KeyFile is the key's file name inside the state directory.
const KeyFile = "secrets.key"

const (
	keySize = 32
	prefix  = "v1:"
)

// ErrSealed reports a value that cannot be opened: it is malformed or was
// sealed with another key (for example a database restored without its key
// file).
var ErrSealed = errors.New("secretbox: value cannot be opened with this instance's key")

// Box seals and opens values with one key.
type Box struct {
	aead cipher.AEAD
	// key is kept so a key slot can wrap it (PutSlot). It never leaves the
	// package.
	key []byte
}

// New returns a Box for a 32-byte key.
func New(key []byte) (*Box, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("secretbox: key must be %d bytes, got %d", keySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	return &Box{aead: aead, key: bytes.Clone(key)}, nil
}

// KeyID names the box's key without revealing it, as a locked key file
// records it.
func (b *Box) KeyID() string { return keyID(b.key) }

// Seal encrypts plaintext. The empty string seals to the empty string, so an
// unset column stays recognisably empty.
func (b *Box) Seal(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("secretbox: nonce: %w", err)
	}
	out := b.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return prefix + base64.StdEncoding.EncodeToString(out), nil
}

// Open decrypts a value made by Seal.
func (b *Box) Open(sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	body, ok := strings.CutPrefix(sealed, prefix)
	if !ok {
		return "", ErrSealed
	}
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return "", ErrSealed
	}
	n := b.aead.NonceSize()
	if len(raw) < n {
		return "", ErrSealed
	}
	plain, err := b.aead.Open(nil, raw[:n], raw[n:], nil)
	if err != nil {
		return "", ErrSealed
	}
	return string(plain), nil
}
