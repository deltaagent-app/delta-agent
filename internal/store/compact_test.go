package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// addFreePages makes the database at st hold pages no row uses, the way
// retention, the tool output trim and search index rebuilds leave them.
func addFreePages(t *testing.T, st *Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.db.ExecContext(ctx, `CREATE TABLE bloat (b BLOB)`); err != nil {
		t.Fatalf("create bloat table: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `
		WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 64)
		INSERT INTO bloat SELECT zeroblob(40000) FROM c`); err != nil {
		t.Fatalf("fill bloat table: %v", err)
	}
	if _, err := st.db.ExecContext(ctx, `DROP TABLE bloat`); err != nil {
		t.Fatalf("drop bloat table: %v", err)
	}
}

// TestDatabaseUsageReportsFreePages checks Settings › Data's free figure:
// freelist_count × page_size.
func TestDatabaseUsageReportsFreePages(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "delta-agent.db")
	writeTestStore(t, path)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	addFreePages(t, st)
	u, err := st.Usage(ctx)
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if u.PageSize <= 0 || u.PageCount <= 0 || u.FreelistCount <= 0 {
		t.Fatalf("usage = %+v, want positive page counts and free pages", u)
	}
	if u.FreeBytes != u.FreelistCount*u.PageSize {
		t.Fatalf("FreeBytes = %d, want freelist %d × page size %d", u.FreeBytes, u.FreelistCount, u.PageSize)
	}
	if u.Bytes <= 0 {
		t.Fatalf("Bytes = %d, want the database file size", u.Bytes)
	}
}

// TestCompactShrinksDatabaseAndKeepsOldFile: compaction rewrites the file
// without free pages, keeps every row and search entry, and leaves the old
// file beside it until RemoveCompactPrevious.
func TestCompactShrinksDatabaseAndKeepsOldFile(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "delta-agent.db")
	writeTestStore(t, path)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_compact", Title: "compact needle", Prompt: "keep this prompt",
		RepoPath: "/repo", AgentKind: "claude", Status: model.TaskReview,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}
	addFreePages(t, st)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	res, err := Compact(ctx, path)
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if res.SchemaVersion != SchemaVersion() {
		t.Fatalf("SchemaVersion = %d, want %d", res.SchemaVersion, SchemaVersion())
	}
	if res.Before.FreeBytes <= 0 || res.Before.FreelistCount <= 0 {
		t.Fatalf("Before = %+v, want free pages", res.Before)
	}
	if res.After.FreelistCount != 0 {
		t.Fatalf("After = %+v, want no free pages", res.After)
	}
	if res.AfterBytes >= res.BeforeBytes || res.AfterBytes >= before.Size() {
		t.Fatalf("sizes before=%d (%d) after=%d, want smaller", res.BeforeBytes, before.Size(), res.AfterBytes)
	}
	oldPath := path + CompactOldSuffix
	if res.OldPath != oldPath {
		t.Fatalf("OldPath = %q, want %q", res.OldPath, oldPath)
	}
	oldInfo, err := os.Stat(oldPath)
	if err != nil || oldInfo.Size() != res.BeforeBytes {
		t.Fatalf("old database = %+v, %v; want %d bytes", oldInfo, err, res.BeforeBytes)
	}
	newInfo, err := os.Stat(path)
	if err != nil || newInfo.Size() != res.AfterBytes || newInfo.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("new database = %+v, %v; want %d bytes and mode %v", newInfo, err, res.AfterBytes, before.Mode().Perm())
	}
	check, err := CheckBackup(ctx, path)
	if err != nil {
		t.Fatalf("CheckBackup(compacted): %v", err)
	}
	if check.SchemaVersion != res.SchemaVersion {
		t.Fatalf("compacted schema = %d, want %d", check.SchemaVersion, res.SchemaVersion)
	}

	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	task, err := ro.GetTask(ctx, "tsk_compact")
	if err != nil || task.Title != "compact needle" {
		t.Fatalf("task after compaction = %+v, %v", task, err)
	}
	hits, err := ro.Search(ctx, "", "needle", 10)
	if err != nil || len(hits.Tasks) != 1 || hits.Tasks[0].Task.ID != "tsk_compact" {
		t.Fatalf("search after compaction = %+v, %v", hits, err)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range backupNames(t, filepath.Dir(path)) {
		if name != "delta-agent.db" && name != "delta-agent.db"+CompactOldSuffix {
			t.Fatalf("compaction left %s behind", name)
		}
	}
	if got := taskTitles(t, oldPath); len(got) != 1 || got[0] != "compact needle" {
		t.Fatalf("old database tasks = %v, want the task kept for rollback", got)
	}

	removed, err := RemoveCompactPrevious(path)
	if err != nil || removed != oldPath {
		t.Fatalf("RemoveCompactPrevious = %q, %v; want %q", removed, err, oldPath)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old database still exists: %v", err)
	}
	if removed, err := RemoveCompactPrevious(path); err != nil || removed != "" {
		t.Fatalf("RemoveCompactPrevious again = %q, %v; want nothing", removed, err)
	}
}

// TestCompactIncludesWriteAheadLog: after a crash the database's newest rows
// can still be in the -wal file. Compaction folds it into the replaced file
// and keeps those rows in both the compacted database and the old copy.
func TestCompactIncludesWriteAheadLog(t *testing.T) {
	ctx := context.Background()
	live := filepath.Join(t.TempDir(), "live", "delta-agent.db")
	writeTestStore(t, live)
	st, err := Open(live)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `PRAGMA wal_autocheckpoint = 0`); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_wal", Title: "only in the log", Prompt: "p",
		RepoPath: "/repo", AgentKind: "claude", Status: model.TaskReview,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}
	wal, err := os.Stat(live + "-wal")
	if err != nil || wal.Size() == 0 {
		t.Fatalf("write-ahead log = %+v, %v; want pending pages", wal, err)
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "delta-agent.db")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		raw, err := os.ReadFile(live + suffix)
		if err != nil {
			t.Fatalf("copy %s: %v", suffix, err)
		}
		if err := os.WriteFile(dst+suffix, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := Compact(ctx, dst); err != nil {
		t.Fatalf("Compact with pending WAL: %v", err)
	}
	for _, path := range []string{dst, dst + CompactOldSuffix} {
		if got := taskTitles(t, path); len(got) != 1 || got[0] != "only in the log" {
			t.Fatalf("%s tasks = %v, want the WAL row preserved", filepath.Base(path), got)
		}
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(dst + suffix); !os.IsNotExist(err) {
			t.Fatalf("compaction left %s: %v", suffix, err)
		}
	}
}

func TestCompactRefusesWhenOldCopyIsPending(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "delta-agent.db")
	writeTestStore(t, path)
	oldPath := path + CompactOldSuffix
	if err := os.WriteFile(oldPath, []byte("previous database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Compact(ctx, path); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("Compact with pending old copy = %v, want a refusal naming the old file", err)
	}
	// The live file is untouched.
	check, err := CheckBackup(ctx, path)
	if err != nil || check.SchemaVersion != SchemaVersion() {
		t.Fatalf("database after refused compaction = %+v, %v", check, err)
	}
}

func TestCompactRefusesMissingAndForeignDatabases(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := Compact(ctx, filepath.Join(dir, "missing.db")); err == nil {
		t.Fatal("Compact of a missing database succeeded")
	}
	foreign := filepath.Join(dir, "foreign.db")
	if err := os.WriteFile(foreign, []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Compact(ctx, foreign); err == nil {
		t.Fatal("Compact of a foreign file succeeded")
	}
}

// TestFTSIntegrityCheckCatchesMismatch: the copy check must catch an FTS5
// index that no longer matches its content even when SQLite's page integrity
// is fine.
func TestFTSIntegrityCheckCatchesMismatch(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "data", "delta-agent.db")
	writeTestStore(t, path)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_fts", Title: "search needle", Prompt: "p",
		RepoPath: "/repo", AgentKind: "claude", Status: model.TaskReview,
		CreatedAt: testBase, UpdatedAt: testBase,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx, `UPDATE task_fts_content SET c1 = 'changed without the index' WHERE c0 = 'tsk_fts'`); err != nil {
		t.Fatalf("tamper task_fts_content: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := openRawFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	if err := raw.ftsIntegrityCheck(ctx); err == nil || !strings.Contains(err.Error(), "task_fts") {
		t.Fatalf("ftsIntegrityCheck = %v, want a task_fts failure", err)
	}
}
