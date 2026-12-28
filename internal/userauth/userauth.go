// Package userauth holds the credentials of Delta Agent's user accounts:
// password hashes, sign-in session and personal API tokens, and the rules
// for usernames and passwords. It is stdlib only and keeps no state, so the
// server and the `delta-agent user` command share it.
package userauth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// Roles a user account can hold, from most to least trusted.
const (
	// RoleAdmin changes settings, connections, secrets, checks, projects
	// and users, and can do everything an operator can.
	RoleAdmin = "admin"
	// RoleOperator creates and steers tasks, answers dialogs, merges and
	// marks work done.
	RoleOperator = "operator"
	// RoleViewer reads everything a task shows, but changes nothing and
	// never starts an agent.
	RoleViewer = "viewer"
)

// ValidRole reports whether role names one of the three roles.
func ValidRole(role string) bool {
	switch role {
	case RoleAdmin, RoleOperator, RoleViewer:
		return true
	}
	return false
}

// RoleRank orders the roles: a higher rank may do everything a lower one
// may. An unknown role ranks below a viewer.
func RoleRank(role string) int {
	switch role {
	case RoleAdmin:
		return 3
	case RoleOperator:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

// Password rules.
const (
	// MinPasswordLength is the shortest password, in characters.
	MinPasswordLength = 10
	// MaxPasswordLength bounds a password in bytes, so a sign-in cannot
	// make the KDF hash megabytes.
	MaxPasswordLength = 1024
)

// ErrWeakPassword reports a password outside the rules.
var ErrWeakPassword = errors.New("password does not meet the rules")

// CheckPassword applies the password rules.
func CheckPassword(password string) error {
	if len(password) > MaxPasswordLength {
		return fmt.Errorf("%w: at most %d bytes", ErrWeakPassword, MaxPasswordLength)
	}
	if utf8.RuneCountInString(password) < MinPasswordLength {
		return fmt.Errorf("%w: at least %d characters", ErrWeakPassword, MinPasswordLength)
	}
	if strings.TrimSpace(password) == "" {
		return fmt.Errorf("%w: not only spaces", ErrWeakPassword)
	}
	return nil
}

// Password hashing: PBKDF2-HMAC-SHA512 at OWASP's iteration count, the KDF
// the secrets key already uses, so no dependency is added. A hash records
// its own iterations and salt: "pbkdf2-sha512$<iterations>$<salt>$<key>",
// both base64 (raw URL alphabet).
const (
	hashScheme       = "pbkdf2-sha512"
	hashIterations   = 210_000
	maxHashIteration = 10_000_000
	saltSize         = 16
	keySize          = 32
)

var testIterations atomic.Int64

// SetTestIterations makes passwords hashed from now on use n iterations,
// until the returned func restores the count. A hash records its own count,
// so earlier hashes keep verifying. Outside a test binary it panics, so a
// server can never weaken the hash.
func SetTestIterations(n int) (restore func()) {
	if !testing.Testing() {
		panic("userauth: SetTestIterations outside a test binary")
	}
	if n < 1 || n > maxHashIteration {
		panic(fmt.Sprintf("userauth: SetTestIterations(%d) out of range", n))
	}
	old := testIterations.Swap(int64(n))
	return func() { testIterations.Store(old) }
}

func iterations() int {
	if n := testIterations.Load(); n > 0 {
		return int(n)
	}
	return hashIterations
}

var b64 = base64.RawURLEncoding

// HashPassword returns the stored form of password. It does not apply the
// password rules; CheckPassword does.
func HashPassword(password string) (string, error) {
	if len(password) > MaxPasswordLength {
		return "", fmt.Errorf("%w: at most %d bytes", ErrWeakPassword, MaxPasswordLength)
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	n := iterations()
	key, err := pbkdf2.Key(sha512.New, password, salt, n, keySize)
	if err != nil {
		return "", err
	}
	return hashScheme + "$" + strconv.Itoa(n) + "$" + b64.EncodeToString(salt) + "$" + b64.EncodeToString(key), nil
}

// VerifyPassword reports, in constant time over the derived key, whether
// password matches the stored hash. A malformed or empty hash never matches
// (an account without a password cannot sign in with one).
func VerifyPassword(stored, password string) bool {
	if len(password) > MaxPasswordLength {
		return false
	}
	n, salt, want, ok := parseHash(stored)
	if !ok {
		// Spend the same time as a real check, so the response does not
		// tell an account without a password from a wrong one.
		DummyVerify(password)
		return false
	}
	got, err := pbkdf2.Key(sha512.New, password, salt, n, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummySalt is fixed: DummyVerify only spends time.
var dummySalt = make([]byte, saltSize)

// DummyVerify spends the time a password check takes. A sign-in for an
// unknown username calls it, so timing does not reveal which names exist.
func DummyVerify(password string) {
	if len(password) > MaxPasswordLength {
		password = password[:MaxPasswordLength]
	}
	_, _ = pbkdf2.Key(sha512.New, password, dummySalt, iterations(), keySize)
}

func parseHash(stored string) (n int, salt, key []byte, ok bool) {
	parts := strings.Split(stored, "$")
	if len(parts) != 4 || parts[0] != hashScheme {
		return 0, nil, nil, false
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil || n < 1 || n > maxHashIteration {
		return 0, nil, nil, false
	}
	salt, err = b64.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return 0, nil, nil, false
	}
	key, err = b64.DecodeString(parts[3])
	if err != nil || len(key) < 16 {
		return 0, nil, nil, false
	}
	return n, salt, key, true
}

// Tokens. A sign-in session is a cookie; a personal API token is presented
// as a bearer token by scripts. An operator session is the cookie a browser
// gets for the operator's token, and a sign-in link carries a code that is
// exchanged for one, once. All are 32 random bytes behind a prefix that tells
// them apart from each other, from an agent's run token (plt_run_…) and from
// the operator's token. Only their SHA-256 is stored.
const (
	SessionPrefix         = "pls_"
	APITokenPrefix        = "plu_"
	OperatorSessionPrefix = "plo_"
	SignInCodePrefix      = "pll_"
	// tokenBytes is the random part of a token.
	tokenBytes = 32
	// DisplayPrefixLength is how much of a personal token the UI shows to
	// tell tokens apart: the prefix and the first characters.
	DisplayPrefixLength = len(APITokenPrefix) + 6
)

// NewSessionToken returns a fresh sign-in session token.
func NewSessionToken() (string, error) { return newToken(SessionPrefix) }

// NewAPIToken returns a fresh personal API token.
func NewAPIToken() (string, error) { return newToken(APITokenPrefix) }

// NewOperatorSession returns a fresh operator session token.
func NewOperatorSession() (string, error) { return newToken(OperatorSessionPrefix) }

// NewSignInCode returns a fresh code for a one-time sign-in link.
func NewSignInCode() (string, error) { return newToken(SignInCodePrefix) }

// NewOperatorToken returns a fresh operator token: 64 hex characters.
func NewOperatorToken() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func newToken(prefix string) (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + b64.EncodeToString(b), nil
}

// IsSessionToken reports whether token has the session token's shape.
func IsSessionToken(token string) bool { return strings.HasPrefix(token, SessionPrefix) }

// IsAPIToken reports whether token has the personal API token's shape.
func IsAPIToken(token string) bool { return strings.HasPrefix(token, APITokenPrefix) }

// IsOperatorSession reports whether token has the operator session's shape.
func IsOperatorSession(token string) bool { return strings.HasPrefix(token, OperatorSessionPrefix) }

// IsSignInCode reports whether token has a sign-in link code's shape.
func IsSignInCode(token string) bool { return strings.HasPrefix(token, SignInCodePrefix) }

// HashToken is what the database stores for a session or API token: the hex
// SHA-256 of the whole token. The tokens are random, so no KDF is needed.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Usernames: 1 to 40 characters of lower-case letters, digits, '.', '_' and
// '-', starting with a letter or digit. Sign-in folds case, so "Ada" and
// "ada" are one account.
const maxUsernameLength = 40

// ErrInvalidUsername reports a username outside the rules.
var ErrInvalidUsername = errors.New("invalid username")

// NormalizeUsername folds case and applies the username rules.
func NormalizeUsername(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", fmt.Errorf("%w: it is empty", ErrInvalidUsername)
	}
	if len(name) > maxUsernameLength {
		return "", fmt.Errorf("%w: at most %d characters", ErrInvalidUsername, maxUsernameLength)
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '.' || r == '_' || r == '-') && i > 0:
		default:
			return "", fmt.Errorf("%w: use letters, digits, '.', '_' and '-', starting with a letter or digit", ErrInvalidUsername)
		}
	}
	return name, nil
}

// maxDisplayNameLength bounds a display name, in characters.
const maxDisplayNameLength = 80

// ErrInvalidDisplayName reports a display name outside the rules.
var ErrInvalidDisplayName = errors.New("invalid display name")

// NormalizeDisplayName trims a display name and checks its length. An empty
// one is allowed: the username stands in for it.
func NormalizeDisplayName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > maxDisplayNameLength {
		return "", fmt.Errorf("%w: at most %d characters", ErrInvalidDisplayName, maxDisplayNameLength)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: no control characters", ErrInvalidDisplayName)
		}
	}
	return name, nil
}
