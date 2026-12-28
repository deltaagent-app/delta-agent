package secretbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testToken = "operator-token-for-tests"

func sealWith(t *testing.T, b *Box, plain string) string {
	t.Helper()
	sealed, err := b.Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

func mustOpen(t *testing.T, b *Box, sealed, want string) {
	t.Helper()
	got, err := b.Open(sealed)
	if err != nil || got != want {
		t.Fatalf("Open = %q, %v; want %q", got, err, want)
	}
}

func TestLoadWithTokenCreatesALockedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", KeyFile)
	box, err := Load(path, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := Inspect(path); err != nil || st != KeyLocked {
		t.Fatalf("Inspect = %q, %v; want locked", st, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key mode = %o, want 600", perm)
	}
	sealed := sealWith(t, box, "sk_live_value")

	again, err := Load(path, testToken)
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, again, sealed, "sk_live_value")

	if _, err := Load(path, ""); !errors.Is(err, ErrLocked) {
		t.Fatalf("Load without a token: err = %v, want ErrLocked", err)
	}
	if _, err := LoadOrCreate(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("LoadOrCreate: err = %v, want ErrLocked", err)
	}
	if _, err := Load(path, "another-token"); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("Load with another token: err = %v, want ErrWrongToken", err)
	}
}

// A plain key from before key slots is locked in place, keeping the key, so
// values sealed with it still open.
func TestLoadLocksAPlainKeyInPlace(t *testing.T) {
	// The KDF cost is not what this test checks (TestLoadWithTokenCreatesALockedKey
	// runs at the production cost), and at that cost it takes seconds.
	t.Cleanup(SetTestKDFIterations(1000))
	path := filepath.Join(t.TempDir(), KeyFile)
	plain, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := Inspect(path); st != KeyPlain {
		t.Fatalf("Inspect = %q, want plain", st)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sealed := sealWith(t, plain, "value")

	locked, err := Load(path, testToken)
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, locked, sealed, "value")
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := stateOf(after); st != KeyLocked {
		t.Fatalf("key file state after Load = %q, want locked", st)
	}
	if bytes.Contains(after, before) {
		t.Fatal("the locked key file holds the plain key bytes")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key mode = %o, want 600", perm)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("directory holds %d entries after the relock, want only the key file", len(entries))
	}
}

// config.toml may hold the token's SHA-256. Neither its hex form nor its raw
// bytes may unlock the key, however long the token is.
func TestTokenHashDoesNotUnlock(t *testing.T) {
	// The KDF cost is not what this test checks (TestLoadWithTokenCreatesALockedKey
	// runs at the production cost), and at that cost it takes seconds.
	t.Cleanup(SetTestKDFIterations(1000))
	for _, token := range []string{testToken, strings.Repeat("long-operator-token-", 10)} {
		path := filepath.Join(t.TempDir(), KeyFile)
		if _, err := Load(path, token); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(token))
		for _, guess := range []string{hex.EncodeToString(sum[:]), string(sum[:])} {
			if _, err := Load(path, guess); !errors.Is(err, ErrWrongToken) {
				t.Fatalf("token of %d bytes: its hash unlocked the key (err = %v)", len(token), err)
			}
		}
	}
}

func TestRelock(t *testing.T) {
	// The KDF cost is not what this test checks (TestLoadWithTokenCreatesALockedKey
	// runs at the production cost), and at that cost it takes seconds.
	t.Cleanup(SetTestKDFIterations(1000))
	path := filepath.Join(t.TempDir(), KeyFile)
	box, err := Load(path, testToken)
	if err != nil {
		t.Fatal(err)
	}
	sealed := sealWith(t, box, "value")

	if err := Relock(path, "wrong", "new-token"); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("Relock with the wrong token: err = %v", err)
	}
	if err := Relock(path, testToken, "new-token"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, testToken); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("the old token still unlocks: err = %v", err)
	}
	moved, err := Load(path, "new-token")
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, moved, sealed, "value")

	// An empty new token stores the key plain again.
	if err := Relock(path, "new-token", ""); err != nil {
		t.Fatal(err)
	}
	if st, _ := Inspect(path); st != KeyPlain {
		t.Fatalf("Inspect after relocking to plain = %q", st)
	}
	plain, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, plain, sealed, "value")

	// A plain key is relocked whatever old token is given.
	if err := Relock(path, "", testToken); err != nil {
		t.Fatal(err)
	}
	if st, _ := Inspect(path); st != KeyLocked {
		t.Fatalf("Inspect after locking = %q", st)
	}
}

func TestInspect(t *testing.T) {
	dir := t.TempDir()
	if st, err := Inspect(filepath.Join(dir, "absent")); err != nil || st != KeyMissing {
		t.Fatalf("Inspect(missing) = %q, %v", st, err)
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(bad); err == nil {
		t.Fatal("Inspect accepted a malformed key file")
	}
	if _, err := Load(bad, testToken); err == nil {
		t.Fatal("Load accepted a malformed key file")
	}
	if b, _ := os.ReadFile(bad); string(b) != "not a key" {
		t.Fatal("a malformed key file was replaced")
	}
}

// An edited locked file is refused as malformed, not opened or run for an
// unbounded time.
func TestLockedFileIsValidated(t *testing.T) {
	// The KDF cost is not what this test checks (TestLoadWithTokenCreatesALockedKey
	// runs at the production cost), and at that cost it takes seconds.
	t.Cleanup(SetTestKDFIterations(1000))
	path := filepath.Join(t.TempDir(), KeyFile)
	if _, err := Load(path, testToken); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(change func(*lockedKey)) []byte {
		var lk lockedKey
		if err := json.Unmarshal(raw, &lk); err != nil {
			t.Fatal(err)
		}
		change(&lk)
		b, err := json.Marshal(lk)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cases := map[string][]byte{
		"iterations": edit(func(lk *lockedKey) { lk.Iterations = maxIterations + 1 }),
		"kdf":        edit(func(lk *lockedKey) { lk.KDF = "md5" }),
		"nonce":      edit(func(lk *lockedKey) { lk.Nonce = lk.Nonce[:4] }),
		"salt":       edit(func(lk *lockedKey) { lk.Salt = nil }),
	}
	for name, content := range cases {
		if _, err := unlockKey(content, testToken); !errors.Is(err, errMalformed) {
			t.Fatalf("%s: err = %v, want errMalformed", name, err)
		}
	}
	tampered := edit(func(lk *lockedKey) { lk.SealedKey[0] ^= 1 })
	if _, err := unlockKey(tampered, testToken); !errors.Is(err, ErrWrongToken) {
		t.Fatalf("tampered key: err = %v, want ErrWrongToken", err)
	}
}

func BenchmarkUnlock(b *testing.B) {
	path := filepath.Join(b.TempDir(), KeyFile)
	if _, err := Load(path, testToken); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := Load(path, testToken); err != nil {
			b.Fatal(err)
		}
	}
}

// iterationsIn reads the PBKDF2 count a locked key file records.
func iterationsIn(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lk lockedKey
	if err := json.Unmarshal(raw, &lk); err != nil {
		t.Fatal(err)
	}
	return lk.Iterations
}

// SetTestKDFIterations changes the count only for files locked while it is
// in force, and a file locked with the lower count keeps opening after it is
// restored.
func TestSetTestKDFIterations(t *testing.T) {
	dir := t.TempDir()
	cheap, full := filepath.Join(dir, "cheap"), filepath.Join(dir, "full")

	restore := SetTestKDFIterations(1000)
	box, err := Load(cheap, testToken)
	restore()
	if err != nil {
		t.Fatal(err)
	}
	if n := iterationsIn(t, cheap); n != 1000 {
		t.Fatalf("iterations while lowered = %d, want 1000", n)
	}
	sealed := sealWith(t, box, "v")

	if _, err := Load(full, testToken); err != nil {
		t.Fatal(err)
	}
	if n := iterationsIn(t, full); n != kdfIterations {
		t.Fatalf("iterations after restore = %d, want %d", n, kdfIterations)
	}
	again, err := Load(cheap, testToken)
	if err != nil {
		t.Fatal(err)
	}
	mustOpen(t, again, sealed, "v")

	for _, n := range []int{0, maxIterations + 1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("SetTestKDFIterations(%d) did not panic", n)
				}
			}()
			SetTestKDFIterations(n)
		}()
	}
}
