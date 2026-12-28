package storetest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// resetMemory forgets the in-process template so the next call goes to the
// disk cache, as a fresh test binary would.
func resetMemory(t *testing.T) {
	t.Helper()
	templateMu.Lock()
	saved := templateBytes
	templateBytes = nil
	templateMu.Unlock()
	t.Cleanup(func() {
		templateMu.Lock()
		templateBytes = saved
		templateMu.Unlock()
	})
}

func TestTemplateCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(cacheEnv, dir)
	resetMemory(t)

	built, err := template(t)
	if err != nil {
		t.Fatal(err)
	}
	path := cacheFile()
	if filepath.Dir(path) != dir {
		t.Fatalf("cache file %q not under %q", path, dir)
	}
	cached, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cache not written: %v", err)
	}
	if !bytes.Equal(cached, built) {
		t.Fatal("cache file differs from the built template")
	}

	// A fresh binary reads the file back.
	templateMu.Lock()
	templateBytes = nil
	templateMu.Unlock()
	again, err := template(t)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, cached) {
		t.Fatal("second load differs from the cache file")
	}

	// The cached template opens as a migrated store.
	st := Open(t)
	if _, err := st.DataVersion(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestTemplateCacheHitSkipsBuild(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(cacheEnv, dir)
	resetMemory(t)

	path := cacheFile()
	if path == "" {
		t.Fatal("no cache path")
	}
	// A valid SQLite file that is not the real template: one 512-byte page
	// with the header fields validTemplate checks. A hit returns it as is.
	fake := make([]byte, 512)
	copy(fake, "SQLite format 3\x00")
	fake[16], fake[17] = 0x02, 0x00 // page size 512
	fake[31] = 1                    // 1 page
	if err := os.WriteFile(path, fake, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := template(t)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, fake) {
		t.Fatal("cache hit did not return the cached bytes")
	}
}

func TestTemplateCacheRejectsMalformed(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(cacheEnv, dir)
	resetMemory(t)

	path := cacheFile()
	if err := os.WriteFile(path, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := template(t)
	if err != nil {
		t.Fatal(err)
	}
	if !validTemplate(got) || len(got) < 4096 {
		t.Fatalf("got %d bytes, want a rebuilt template", len(got))
	}
}

func TestTemplateCacheOff(t *testing.T) {
	t.Setenv(cacheEnv, "off")
	if p := cacheFile(); p != "" {
		t.Fatalf("cacheFile() = %q with the cache off", p)
	}
}

func TestValidTemplateTruncated(t *testing.T) {
	t.Setenv(cacheEnv, "off")
	data, err := template(t)
	if err != nil {
		t.Fatal(err)
	}
	if !validTemplate(data) {
		t.Fatal("real template rejected")
	}
	if validTemplate(data[:len(data)-512]) {
		t.Fatal("truncated template accepted")
	}
}

func TestPruneCache(t *testing.T) {
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.db")
	old := filepath.Join(dir, "old.db")
	fresh := filepath.Join(dir, "fresh.db")
	other := filepath.Join(dir, "notes.txt")
	for _, p := range []string{keep, old, fresh, other} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * cacheMaxAge)
	for _, p := range []string{keep, old, other} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	pruneCache(dir, keep)
	for p, want := range map[string]bool{keep: true, old: false, fresh: true, other: true} {
		_, err := os.Stat(p)
		if got := err == nil; got != want {
			t.Errorf("%s exists = %v, want %v", filepath.Base(p), got, want)
		}
	}
}

func TestCacheKeyStable(t *testing.T) {
	a, err := cacheKey()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := cacheKey()
	if a != b || len(a) != 32 || strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("cacheKey() = %q, %q", a, b)
	}
}
