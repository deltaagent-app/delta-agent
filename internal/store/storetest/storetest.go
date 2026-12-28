// Package storetest gives tests of packages above internal/store a migrated
// database without replaying every migration per test.
//
// Running the migrations on a fresh file costs several seconds under -race,
// and cloning a migrated store with VACUUM INTO still costs over a second per
// test there. Instead the package migrates one template database per test
// binary, closes it (which checkpoints the WAL into the main file) and keeps
// its bytes; each test writes those bytes to its own file.
//
// The template holds only what migrations seed: no task or library rows.
//
// The bytes are also cached on disk, under os.UserCacheDir()/platform/storetest
// and keyed by store.SchemaDigest and the SQLite driver version, so the next
// test binary (another package, or the next go test run) reads the file
// instead of migrating again. A missing, unreadable or malformed cache file
// only means a build; a failed cache write is ignored. Set
// DELTA_AGENT_STORETEST_CACHE to a directory to move the cache, or to "off" to
// build in every binary.
//
// The build is bounded by the deadline of the test that triggers it, not by a
// fixed timeout, and a failed build is not cached: it fails only the test
// that ran it, and the next test builds again.
package storetest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/store"
)

var (
	templateMu    sync.Mutex
	templateBytes []byte
)

// deadlineMargin is kept back from the test binary's deadline so a slow build
// fails the test with its own error rather than the -timeout panic.
const deadlineMargin = 5 * time.Second

// Open opens a fresh migrated store at <t.TempDir()>/test.db and closes it
// when the test ends.
func Open(t testing.TB) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	WriteTemplate(t, path)
	ctx, cancel := deadlineContext(t)
	defer cancel()
	st, err := store.OpenContext(ctx, path)
	if err != nil {
		t.Fatalf("open cloned store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// WriteTemplate writes a migrated, empty database to path, for a test that
// opens (and possibly reopens) the store itself.
func WriteTemplate(t testing.TB, path string) {
	t.Helper()
	data, err := template(t)
	if err != nil {
		t.Fatalf("create store template: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("clone store template: %v", err)
	}
}

// template returns the template bytes, building them under the lock when no
// earlier build succeeded. Concurrent callers wait for one build; if it fails
// the next waiter tries again under its own deadline.
func template(t testing.TB) ([]byte, error) {
	templateMu.Lock()
	defer templateMu.Unlock()
	if templateBytes != nil {
		return templateBytes, nil
	}
	cachePath := cacheFile()
	if cachePath != "" {
		if data, err := os.ReadFile(cachePath); err == nil && validTemplate(data) {
			templateBytes = data
			return data, nil
		}
	}
	ctx, cancel := deadlineContext(t)
	defer cancel()
	data, err := buildTemplate(ctx)
	if err != nil {
		return nil, err
	}
	templateBytes = data
	if cachePath != "" {
		if err := writeCache(cachePath, data); err != nil {
			t.Logf("storetest: template cache not written: %v", err)
		}
	}
	return data, nil
}

// deadlineContext is bounded by the test binary's deadline (less a margin)
// when -timeout set one, and unbounded otherwise. It is not t.Context(): the
// template outlives the test that builds it.
func deadlineContext(t testing.TB) (context.Context, context.CancelFunc) {
	if d, ok := t.(interface{ Deadline() (time.Time, bool) }); ok {
		if deadline, ok := d.Deadline(); ok {
			if until := time.Until(deadline); until > 2*deadlineMargin {
				deadline = deadline.Add(-deadlineMargin)
			}
			return context.WithDeadline(context.Background(), deadline)
		}
	}
	return context.WithCancel(context.Background())
}

// buildTemplate migrates a database once and returns its bytes. Closing the
// last connection checkpoints the WAL into the main file, so the file alone is
// a complete copy; a leftover WAL would mean it is not.
func buildTemplate(ctx context.Context) ([]byte, error) {
	dir, err := os.MkdirTemp("", "platform-store-template-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "template.db")
	st, err := store.OpenContext(ctx, path)
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	if info, err := os.Stat(path + "-wal"); err == nil && info.Size() > 0 {
		return nil, fmt.Errorf("template WAL not checkpointed (%d bytes)", info.Size())
	}
	return os.ReadFile(path)
}

// cacheFormat is part of the cache key. Bump it when the template stops
// depending only on the migrations and the driver (say, OpenContext starts
// seeding rows from Go code), so older cache files are no longer used.
const cacheFormat = "1"

// cacheMaxAge is how long an unused cache file for another key (an older
// schema, a different branch) is kept before a cache write removes it.
const cacheMaxAge = 30 * 24 * time.Hour

// cacheEnv overrides the cache directory, or disables the cache with "off".
const cacheEnv = "DELTA_AGENT_STORETEST_CACHE"

// cacheFile is the cache path for this binary's schema, or "" when the cache
// is off or no key or directory can be had.
func cacheFile() string {
	dir := os.Getenv(cacheEnv)
	switch {
	case strings.EqualFold(dir, "off"):
		return ""
	case dir == "":
		base, err := os.UserCacheDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(base, "platform", "storetest")
	}
	key, err := cacheKey()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, key+".db")
}

// cacheKey hashes everything the template bytes depend on: the cache format,
// the schema (store.SchemaDigest) and the SQLite driver build.
func cacheKey() (string, error) {
	schema, err := store.SchemaDigest()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "format %s\nschema %s\nsqlite %s\n", cacheFormat, schema, sqliteVersion())
	return hex.EncodeToString(h.Sum(nil))[:32], nil
}

// sqliteVersion names the modernc.org/sqlite build linked into the binary,
// following a replace directive. Without build info it is "unknown", which
// still keys consistently within one toolchain.
func sqliteVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, dep := range info.Deps {
		if dep.Path != "modernc.org/sqlite" {
			continue
		}
		if r := dep.Replace; r != nil {
			return r.Path + "@" + r.Version + " " + r.Sum
		}
		return dep.Version + " " + dep.Sum
	}
	return "unknown"
}

// validTemplate reports whether data looks like a whole SQLite database: the
// magic header, a legal page size, and (when the header's in-header size is
// current) exactly that many pages. It guards against a truncated or foreign
// file in the cache directory.
func validTemplate(data []byte) bool {
	if len(data) < 100 || !bytes.HasPrefix(data, []byte("SQLite format 3\x00")) {
		return false
	}
	pageSize := int(binary.BigEndian.Uint16(data[16:18]))
	if pageSize == 1 {
		pageSize = 65536
	}
	if pageSize < 512 || pageSize&(pageSize-1) != 0 || len(data)%pageSize != 0 {
		return false
	}
	changeCounter := binary.BigEndian.Uint32(data[24:28])
	validFor := binary.BigEndian.Uint32(data[92:96])
	if changeCounter == validFor {
		pages := int(binary.BigEndian.Uint32(data[28:32]))
		return pages*pageSize == len(data)
	}
	return true
}

// writeCache stores data at path atomically (temporary file, then rename), so
// a concurrent reader in another test binary sees either no file or a whole
// one. An existing file is left alone: its mtime is part of go test's cache
// key for every test that read it. A write also drops cache files left by
// other schemas that no test has written for cacheMaxAge.
func writeCache(path string, data []byte) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	pruneCache(dir, path)
	return nil
}

// pruneCache removes cache files (and stray temporaries) other than keep
// that are older than cacheMaxAge. Failures are ignored.
func pruneCache(dir, keep string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-cacheMaxAge)
	for _, e := range entries {
		name := e.Name()
		full := filepath.Join(dir, name)
		if full == keep || e.IsDir() || !(strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".tmp")) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.Remove(full)
	}
}
