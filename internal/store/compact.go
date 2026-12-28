package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CompactOldSuffix names the copy Compact keeps beside the database until
// the next server start opens the compacted file successfully.
const CompactOldSuffix = ".pre-compact"

// DatabaseUsage reports the pages of a database file: how many there are,
// how many are free, and the bytes those free pages hold.
type DatabaseUsage struct {
	// Bytes is the database file's size on disk.
	Bytes int64
	// PageSize and PageCount are SQLite's page_size and page_count.
	PageSize  int64
	PageCount int64
	// FreelistCount is SQLite's freelist_count: pages holding no rows that a
	// future write can reuse.
	FreelistCount int64
	// FreeBytes is FreelistCount × PageSize.
	FreeBytes int64
}

// CompactResult reports one Compact run.
type CompactResult struct {
	// Before and After are the database's page counts before compaction and
	// of the verified compacted copy.
	Before DatabaseUsage
	After  DatabaseUsage
	// BeforeBytes and AfterBytes are the database file sizes before and after.
	BeforeBytes int64
	AfterBytes  int64
	// OldPath is the copy of the replaced database kept beside it; empty when
	// nothing was replaced.
	OldPath string
	// SchemaVersion is the schema the database records.
	SchemaVersion int
	// Warnings are problems that did not stop the swap.
	Warnings []string
}

// Usage returns the live database's page counts and how many bytes its free
// pages hold. It uses the store's own connection, so it is one short query on
// the server's connection and safe to call while the server runs.
func (s *Store) Usage(ctx context.Context) (DatabaseUsage, error) {
	if s.path == "" {
		return DatabaseUsage{}, errors.New("store: database usage: in-memory database has no file")
	}
	return s.usage(ctx)
}

func (s *Store) usage(ctx context.Context) (DatabaseUsage, error) {
	var u DatabaseUsage
	if err := s.db.QueryRowContext(ctx, `PRAGMA page_size`).Scan(&u.PageSize); err != nil {
		return DatabaseUsage{}, wrap("read page size", err)
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&u.PageCount); err != nil {
		return DatabaseUsage{}, wrap("read page count", err)
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA freelist_count`).Scan(&u.FreelistCount); err != nil {
		return DatabaseUsage{}, wrap("read freelist count", err)
	}
	u.FreeBytes = u.FreelistCount * u.PageSize
	if s.path != "" {
		if fi, err := os.Stat(s.path); err == nil {
			u.Bytes = fi.Size()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return DatabaseUsage{}, wrap("stat database", err)
		}
	}
	if u.Bytes == 0 {
		u.Bytes = u.PageCount * u.PageSize
	}
	return u, nil
}

// Compact rewrites the database at path into a compact copy beside it with
// VACUUM INTO, verifies the copy's SQLite integrity and every FTS5 index, and
// swaps it in. The database must not be open by a server: the caller holds
// its instance lock. The replaced file is kept as path+CompactOldSuffix until
// the next successful server start removes it, so a failed start can still
// recover the old file. A compacted copy never replaces the live database
// unless its checks passed.
func Compact(ctx context.Context, path string) (CompactResult, error) {
	var res CompactResult
	path = strings.TrimSpace(path)
	if path == "" {
		return res, errors.New("store: compact: the database path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return res, fmt.Errorf("store: compact: %w", err)
	}
	path = abs
	fi, err := os.Stat(path)
	if err != nil {
		return res, fmt.Errorf("store: compact: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return res, fmt.Errorf("store: compact: %s is not a regular file", path)
	}
	oldPath := path + CompactOldSuffix
	if _, err := os.Lstat(oldPath); err == nil {
		return res, fmt.Errorf("store: compact: %s already exists: a previous compaction kept the old database there; start the server once or remove that file, then try again", oldPath)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return res, fmt.Errorf("store: compact: check %s: %w", oldPath, err)
	}
	mode := fi.Mode().Perm()

	src, err := openDB(ctx, path)
	if err != nil {
		return res, fmt.Errorf("store: compact: open %s: %w", path, err)
	}
	srcOpen := true
	defer func() {
		if srcOpen {
			_ = src.Close()
		}
	}()

	version, err := src.schemaVersion(ctx)
	if err != nil {
		return res, fmt.Errorf("store: compact: %w", err)
	}
	res.SchemaVersion = version
	if err := checkpointWAL(ctx, src); err != nil {
		return res, fmt.Errorf("store: compact: %w", err)
	}
	if res.Before, err = src.usage(ctx); err != nil {
		return res, fmt.Errorf("store: compact: %w", err)
	}
	res.BeforeBytes = res.Before.Bytes

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".platform-compact-*.tmp")
	if err != nil {
		return res, fmt.Errorf("store: compact: create a temporary file in %s: %w", dir, err)
	}
	staged := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(staged)
	swapped := false
	defer func() {
		if !swapped {
			_ = os.Remove(staged)
		}
	}()

	if _, err := src.db.ExecContext(ctx, `VACUUM INTO ?`, staged); err != nil {
		return res, fmt.Errorf("store: compact: write the compacted copy: %w", err)
	}
	if err := src.Close(); err != nil {
		srcOpen = false
		return res, fmt.Errorf("store: compact: close the database: %w", err)
	}
	srcOpen = false

	if err := os.Chmod(staged, mode); err != nil {
		return res, fmt.Errorf("store: compact: set the compacted copy's mode: %w", err)
	}
	after, err := verifyCompactCopy(ctx, staged, version)
	if err != nil {
		return res, fmt.Errorf("store: compact: %w (the database was not replaced)", err)
	}
	res.After = after
	if fi, err := os.Stat(staged); err == nil {
		res.AfterBytes = fi.Size()
	} else {
		return res, fmt.Errorf("store: compact: stat the compacted copy: %w", err)
	}
	if err := syncFile(staged); err != nil {
		return res, fmt.Errorf("store: compact: sync the compacted copy: %w", err)
	}

	// A leftover write-ahead log replayed into another database corrupts it;
	// the compacted copy already holds everything the log had.
	for _, side := range []string{path + "-wal", path + "-shm", path + "-journal"} {
		if err := os.Remove(side); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return res, fmt.Errorf("store: compact: remove %s (the database was not replaced): %w", side, err)
		}
	}
	// A hard link keeps the old inode under oldPath while the rename
	// atomically gives the database pathname the compacted inode.
	if err := os.Link(path, oldPath); err != nil {
		return res, fmt.Errorf("store: compact: keep the old database at %s (the database was not replaced): %w", oldPath, err)
	}
	if err := os.Rename(staged, path); err != nil {
		_ = os.Remove(oldPath)
		return res, fmt.Errorf("store: compact: replace %s (the old database is still in place): %w", path, err)
	}
	swapped = true
	res.OldPath = oldPath
	if err := syncDir(dir); err != nil {
		res.Warnings = append(res.Warnings, "sync the database directory: "+err.Error())
	}
	return res, nil
}

// checkpointWAL folds any write-ahead log into the database file so the copy
// kept beside it is complete when the swap removes the log. A reader holding
// the database busy refuses compaction instead of losing its writes.
func checkpointWAL(ctx context.Context, s *Store) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	if err != nil {
		return fmt.Errorf("checkpoint write-ahead log: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return rows.Err()
	}
	var busy, logPages, checkpointed int
	if err := rows.Scan(&busy, &logPages, &checkpointed); err != nil {
		return fmt.Errorf("checkpoint write-ahead log: %w", err)
	}
	if busy != 0 {
		return errors.New("another process has the database open; close it and try again")
	}
	return rows.Err()
}

// verifyCompactCopy checks that the copy at path is a Delta Agent database at
// wantVersion whose SQLite pages and FTS5 indexes are intact.
func verifyCompactCopy(ctx context.Context, path string, wantVersion int) (DatabaseUsage, error) {
	st, err := openRawFile(ctx, path)
	if err != nil {
		return DatabaseUsage{}, fmt.Errorf("open the compacted copy: %w", err)
	}
	defer func() { _ = st.Close() }()
	if err := st.integrityCheck(ctx); err != nil {
		return DatabaseUsage{}, err
	}
	if err := st.ftsIntegrityCheck(ctx); err != nil {
		return DatabaseUsage{}, err
	}
	version, err := st.schemaVersion(ctx)
	if err != nil {
		return DatabaseUsage{}, fmt.Errorf("check the compacted copy: %w", err)
	}
	if version != wantVersion {
		return DatabaseUsage{}, fmt.Errorf("the compacted copy is at schema %d, not the database's %d", version, wantVersion)
	}
	usage, err := st.usage(ctx)
	if err != nil {
		return DatabaseUsage{}, fmt.Errorf("read the compacted copy's usage: %w", err)
	}
	return usage, nil
}

// integrityCheck runs SQLite's full integrity_check.
func (s *Store) integrityCheck(ctx context.Context) error {
	return s.pragmaCheck(ctx, `PRAGMA integrity_check`, "integrity check")
}

func (s *Store) pragmaCheck(ctx context.Context, pragma, what string) error {
	rows, err := s.db.QueryContext(ctx, pragma)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if line != "ok" && len(problems) < 3 {
			problems = append(problems, line)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s failed: %s", what, strings.Join(problems, "; "))
	}
	return nil
}

// ftsIntegrityCheck runs FTS5's integrity-check on every FTS5 virtual table
// in the database, in the same server it is opened with. The rank argument 1
// also checks an external-content table's index against the rows it indexes
// (message_fts against message): a copy that renumbered message rowids would
// pass the index's own check and still answer every search with the wrong
// messages.
func (s *Store) ftsIntegrityCheck(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND lower(COALESCE(sql, '')) LIKE '%using fts5%' ORDER BY name`)
	if err != nil {
		return fmt.Errorf("list search indexes: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("list search indexes: %w", err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("list search indexes: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("list search indexes: %w", err)
	}
	for _, name := range names {
		quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO `+quoted+`(`+quoted+`, rank) VALUES('integrity-check', 1)`); err != nil {
			return fmt.Errorf("search index %s integrity check failed: %w", name, err)
		}
	}
	return nil
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// RemoveCompactPrevious removes the old database Compact kept beside db,
// returning the path it removed (empty when there was none). The server calls
// it after opening the compacted database successfully.
func RemoveCompactPrevious(db string) (string, error) {
	path := db + CompactOldSuffix
	if err := os.Remove(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return path, nil
}
