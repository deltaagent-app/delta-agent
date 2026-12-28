package secretbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealOpenRoundTrip(t *testing.T) {
	box, err := LoadOrCreate(filepath.Join(t.TempDir(), "state", KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"x", "sk_test_123", strings.Repeat("é", 4000), "line\nbreak"} {
		sealed, err := box.Seal(plain)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(sealed, prefix) {
			t.Fatalf("sealed %q lacks the prefix: %q", plain, sealed)
		}
		// A one-character plaintext turns up in random base64 by chance, so
		// only a plaintext long enough to rule that out is checked for a leak.
		if len(plain) >= 8 && strings.Contains(sealed, plain) {
			t.Fatalf("sealed %q leaks the plaintext: %q", plain, sealed)
		}
		got, err := box.Open(sealed)
		if err != nil || got != plain {
			t.Fatalf("Open = %q, %v; want %q", got, err, plain)
		}
	}
	if s, err := box.Seal(""); err != nil || s != "" {
		t.Fatalf("Seal(\"\") = %q, %v", s, err)
	}
	if s, err := box.Open(""); err != nil || s != "" {
		t.Fatalf("Open(\"\") = %q, %v", s, err)
	}
}

func TestSealIsRandomised(t *testing.T) {
	box, err := LoadOrCreate(filepath.Join(t.TempDir(), KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := box.Seal("same")
	b, _ := box.Seal("same")
	if a == b {
		t.Fatal("two seals of one value are identical; the nonce is not random")
	}
}

// The key survives a reload, is owner-only, and a value sealed with another
// key is refused rather than returned garbled.
func TestKeyPersistsAndOtherKeysFail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, KeyFile)
	first, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key mode = %o, want 600", perm)
	}
	sealed, err := first.Seal("token")
	if err != nil {
		t.Fatal(err)
	}
	again, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := again.Open(sealed); err != nil || got != "token" {
		t.Fatalf("reloaded Open = %q, %v", got, err)
	}

	other, err := LoadOrCreate(filepath.Join(t.TempDir(), KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Open(sealed); !errors.Is(err, ErrSealed) {
		t.Fatalf("other key Open err = %v, want ErrSealed", err)
	}
	for _, bad := range []string{"plain", "v1:!!!", "v1:AAAA"} {
		if _, err := first.Open(bad); !errors.Is(err, ErrSealed) {
			t.Fatalf("Open(%q) err = %v, want ErrSealed", bad, err)
		}
	}
}

func TestLoadRefusesWrongSizedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), KeyFile)
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreate(path); err == nil {
		t.Fatal("a wrong-sized key was accepted")
	}
	if b, _ := os.ReadFile(path); string(b) != "short" {
		t.Fatal("the existing key file was replaced")
	}
}
