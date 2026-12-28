package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// BackupCheck is what CheckBackup reads from a database copy.
type BackupCheck struct {
	Path string
	// Compressed reports whether the copy is a .db.zst archive.
	Compressed bool
	// SchemaVersion is the newest migration the copy records.
	SchemaVersion int
	// SealedValues counts the connection settings and secret values the copy
	// holds sealed with a secrets key.
	SealedValues int
	// SealedSample is one of those sealed values, for checking that a key
	// opens them; empty when there are none. It is ciphertext: never print it.
	SealedSample string
	// LiveRuns are the runs the copy records as not ended.
	LiveRuns []RestoreRun
}

// RestoreRun names a run and its task.
type RestoreRun struct {
	RunID  string
	TaskID string
	Title  string
}

// CheckBackup opens the copy at path read-only, checks its integrity and
// reads its schema version. A copy newer than this build, or one that is not
// a Delta Agent database, is an error: restoring it would leave a database the
// server refuses or cannot read.
func CheckBackup(ctx context.Context, path string) (BackupCheck, error) {
	out := BackupCheck{Path: path}
	archive, err := isArchivePath(path)
	if err != nil {
		return out, err
	}
	out.Compressed = archive
	st, err := openReadOnlyCopy(ctx, path)
	if err != nil {
		return out, err
	}
	defer func() { _ = st.Close() }()

	version, err := st.schemaVersion(ctx)
	if err != nil {
		return out, fmt.Errorf("%s: %w", path, err)
	}
	out.SchemaVersion = version
	if known := SchemaVersion(); version > known {
		return out, fmt.Errorf("%s is at schema version %d, newer than the %d this build of platform knows: restore it with the platform build that wrote it", path, version, known)
	}
	if err := st.quickCheck(ctx); err != nil {
		return out, fmt.Errorf("%s: %w", path, err)
	}
	if out.SealedValues, out.SealedSample, err = st.sealedValues(ctx); err != nil {
		return out, fmt.Errorf("%s: %w", path, err)
	}
	if out.LiveRuns, err = st.liveRuns(ctx); err != nil {
		return out, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// quickCheck runs SQLite's quick_check, which reads every page.
func (s *Store) quickCheck(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA quick_check`)
	if err != nil {
		return fmt.Errorf("integrity check: %w", err)
	}
	defer rows.Close()
	var problems []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("integrity check: %w", err)
		}
		if line != "ok" && len(problems) < 3 {
			problems = append(problems, line)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("integrity check: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("integrity check failed: %s", strings.Join(problems, "; "))
	}
	return nil
}

// sealedValues counts the sealed connection settings and secret values and
// returns one of them. A copy from before connections existed holds none.
func (s *Store) sealedValues(ctx context.Context) (int, string, error) {
	total, sample := 0, ""
	for _, q := range []string{
		`SELECT env FROM connection WHERE env <> ''`,
		`SELECT headers FROM connection WHERE headers <> ''`,
		`SELECT value FROM secret WHERE value <> ''`,
	} {
		rows, err := s.db.QueryContext(ctx, q)
		if err != nil {
			if strings.Contains(err.Error(), "no such table") {
				continue
			}
			return 0, "", fmt.Errorf("count sealed values: %w", err)
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				_ = rows.Close()
				return 0, "", fmt.Errorf("count sealed values: %w", err)
			}
			total++
			if sample == "" {
				sample = v
			}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return 0, "", fmt.Errorf("count sealed values: %w", err)
		}
	}
	return total, sample, nil
}

// liveRuns lists the runs that have not ended. It reads only columns every
// schema has, so it works on a database of any version.
func (s *Store) liveRuns(ctx context.Context) ([]RestoreRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.id, r.task_id, COALESCE(t.title, '')
		FROM run r LEFT JOIN task t ON t.id = r.task_id
		WHERE r.status <> 'ended'
		ORDER BY r.id`)
	if err != nil {
		return nil, fmt.Errorf("read live runs: %w", err)
	}
	defer rows.Close()
	out := make([]RestoreRun, 0)
	for rows.Next() {
		var r RestoreRun
		if err := rows.Scan(&r.RunID, &r.TaskID, &r.Title); err != nil {
			return nil, fmt.Errorf("read live runs: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FileLiveRuns opens the database at path read-only and lists its runs that
// have not ended.
func FileLiveRuns(ctx context.Context, path string) ([]RestoreRun, error) {
	st, err := OpenReadOnly(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close() }()
	return st.liveRuns(ctx)
}

// OrphanedRuns are the runs live now that the backup does not have live: a
// server started on the backup would not know them.
func OrphanedRuns(live, backup []RestoreRun) []RestoreRun {
	kept := make(map[string]bool, len(backup))
	for _, r := range backup {
		kept[r.RunID] = true
	}
	var out []RestoreRun
	for _, r := range live {
		if !kept[r.RunID] {
			out = append(out, r)
		}
	}
	return out
}

// ErrLiveRuns matches a LiveRunsError.
var ErrLiveRuns = errors.New("runs live now are not live in the backup")

// LiveRunsError refuses a restore that would orphan running agents: runs the
// current database has live, which the backup does not. On its next start
// the server would not know them, and reconcile closes every task workspace
// no live run owns, ending those agents.
type LiveRunsError struct {
	Runs []RestoreRun
}

func (e *LiveRunsError) Error() string {
	names := make([]string, 0, len(e.Runs))
	for _, r := range e.Runs {
		if r.Title != "" {
			names = append(names, fmt.Sprintf("%s (%q)", r.TaskID, r.Title))
		} else {
			names = append(names, r.TaskID)
		}
	}
	return fmt.Sprintf("%d task(s) have an agent running that the backup does not know: %s. "+
		"The server closes their workspaces, ending those agents, when it starts on the restored database. "+
		"Stop or finish them first, or pass --force to restore anyway",
		len(e.Runs), strings.Join(names, ", "))
}

func (e *LiveRunsError) Unwrap() error { return ErrLiveRuns }

// RestoreOptions says what Restore puts where.
type RestoreOptions struct {
	// Backup is the copy to restore.
	Backup string
	// DB is the live database file it replaces.
	DB string
	// BackupDir receives a copy of the database being replaced.
	BackupDir string
	// Force restores even when runs live now are not live in the backup.
	Force bool
	// Now names the copy of the replaced database; zero means time.Now.
	Now time.Time
	// Checked is CheckBackup's result for Backup when the caller already
	// ran it, so a large copy is not read twice; nil checks it here.
	Checked *BackupCheck
}

// RestoreResult reports a restore.
type RestoreResult struct {
	Check BackupCheck
	// Previous is the copy of the replaced database; empty when there was
	// no database to replace.
	Previous string
	// PreviousSchema is the replaced database's schema version; 0 when it
	// could not be read.
	PreviousSchema int
	// PreviousRaw means the replaced database could not be read, so its
	// file (and write-ahead log, as Previous+"-wal") was copied byte for byte.
	PreviousRaw bool
	// Orphaned are the runs live in the replaced database but not in the
	// backup, restored over with Force.
	Orphaned []RestoreRun
	// Warnings are problems that did not stop the restore.
	Warnings []string
}

// Restore replaces the database at opts.DB with the copy at opts.Backup. The
// caller must hold the database's instance lock: Restore never stops a
// server, the runtime or an agent, and must not swap a file a server has
// open.
//
// The copy is checked first (CheckBackup). The database being replaced is
// copied into opts.BackupDir, so the restore itself can be undone with
// another one, and runs live in it but not in the backup refuse the restore
// unless opts.Force is set. The backup is then written next to the database
// and renamed over it, after the old write-ahead log and shared-memory files
// are removed: a stale log replayed into another database corrupts it.
func Restore(ctx context.Context, opts RestoreOptions) (RestoreResult, error) {
	var res RestoreResult
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	backup, err := filepath.Abs(strings.TrimSpace(opts.Backup))
	if err != nil || strings.TrimSpace(opts.Backup) == "" {
		return res, errors.New("store: restore: a backup file is required")
	}
	db, err := filepath.Abs(strings.TrimSpace(opts.DB))
	if err != nil || strings.TrimSpace(opts.DB) == "" {
		return res, errors.New("store: restore: the database path is required")
	}
	if backup == db {
		return res, errors.New("store: restore: the backup is the live database itself")
	}

	var check BackupCheck
	if opts.Checked != nil && opts.Checked.Path == backup {
		check = *opts.Checked
	} else if check, err = CheckBackup(ctx, backup); err != nil {
		res.Check = check
		return res, fmt.Errorf("store: restore: %w", err)
	}
	res.Check = check

	mode := os.FileMode(0o600)
	switch fi, err := os.Stat(db); {
	case err == nil:
		mode = fi.Mode().Perm()
		if err := replaced(ctx, &res, opts, db, check); err != nil {
			return res, err
		}
	case errors.Is(err, fs.ErrNotExist):
		if err := ensureParentDir(db); err != nil {
			return res, fmt.Errorf("store: restore: %w", err)
		}
	default:
		return res, fmt.Errorf("store: restore: %w", err)
	}

	staged := db + ".restoring"
	if err := stage(ctx, backup, staged, mode, check.SchemaVersion); err != nil {
		_ = os.Remove(staged)
		return res, fmt.Errorf("store: restore: %w", err)
	}
	for _, side := range []string{db + "-wal", db + "-shm", db + "-journal"} {
		if err := os.Remove(side); err != nil && !errors.Is(err, fs.ErrNotExist) {
			_ = os.Remove(staged)
			return res, fmt.Errorf("store: restore: remove %s (the database was not replaced): %w", side, err)
		}
	}
	if err := os.Rename(staged, db); err != nil {
		_ = os.Remove(staged)
		return res, fmt.Errorf("store: restore: replace %s: %w", db, err)
	}
	if err := syncDir(filepath.Dir(db)); err != nil {
		res.Warnings = append(res.Warnings, "sync the database directory: "+err.Error())
	}
	return res, nil
}

// replaced reads the database about to be replaced, refuses when it has
// live runs the backup lacks (unless forced), and copies it aside.
func replaced(ctx context.Context, res *RestoreResult, opts RestoreOptions, db string, check BackupCheck) error {
	previous := filepath.Join(opts.BackupDir, BackupFileName(opts.Now, restoreSuffix))
	rawPrevious := strings.TrimSuffix(previous, BackupArchiveExt)
	st, err := openDB(ctx, db)
	if err != nil {
		res.Warnings = append(res.Warnings, "the current database could not be opened: "+err.Error())
		return copyRaw(res, db, rawPrevious)
	}
	defer func() { _ = st.Close() }()

	if live, err := st.liveRuns(ctx); err != nil {
		res.Warnings = append(res.Warnings, "could not read which runs are live in the current database: "+err.Error())
	} else {
		res.Orphaned = OrphanedRuns(live, check.LiveRuns)
		if len(res.Orphaned) > 0 && !opts.Force {
			return &LiveRunsError{Runs: res.Orphaned}
		}
	}
	if v, err := st.schemaVersion(ctx); err == nil {
		res.PreviousSchema = v
	}

	if err := st.BackupCompressed(ctx, previous); err != nil {
		res.Warnings = append(res.Warnings, "the current database could not be copied with VACUUM INTO, so its file was copied as it is: "+err.Error())
		_ = st.Close()
		return copyRaw(res, db, rawPrevious)
	}
	res.Previous = previous
	// Close before the swap: the last connection checkpoints the write-ahead
	// log into the file that was just copied.
	if err := st.Close(); err != nil {
		return fmt.Errorf("store: restore: close the current database: %w", err)
	}
	return nil
}

// copyRaw copies the database file and its write-ahead log byte for byte,
// for a database SQLite cannot read: it is most likely the reason for the
// restore, and still the only copy of whatever it holds. previous is named
// for a compressed copy; raw bytes cannot be compressed, so they are written
// under the same name without the compression extension.
func copyRaw(res *RestoreResult, db, previous string) error {
	previous = strings.TrimSuffix(previous, BackupArchiveExt)
	previous = strings.TrimSuffix(previous, ".gz")
	if err := copyFile(db, previous); err != nil {
		return fmt.Errorf("store: restore: copy the current database aside (nothing was replaced): %w", err)
	}
	if _, err := os.Stat(db + "-wal"); err == nil {
		if err := copyFile(db+"-wal", previous+"-wal"); err != nil {
			return fmt.Errorf("store: restore: copy the current write-ahead log aside (nothing was replaced): %w", err)
		}
	}
	res.Previous, res.PreviousRaw = previous, true
	return nil
}

// stage writes a consistent copy of backup to staged, refills an omitted
// search index, and checks that it opens at the expected schema. Compressed
// backups (current .db.zst and older .db.gz) are materialized read-only and
// copied through SQLite like a raw copy.
func stage(ctx context.Context, backup, staged string, mode os.FileMode, version int) error {
	src, err := OpenReadOnly(ctx, backup)
	if err != nil {
		return err
	}
	err = src.Backup(ctx, staged)
	_ = src.Close()
	if err != nil {
		return err
	}
	if err := rebuildSearchIndexFile(ctx, staged); err != nil {
		return err
	}
	if err := os.Chmod(staged, mode); err != nil {
		return fmt.Errorf("set the restored file's mode: %w", err)
	}
	got, err := FileSchemaVersion(ctx, staged)
	if err != nil {
		return fmt.Errorf("check the restored copy: %w", err)
	}
	if got != version {
		return fmt.Errorf("the restored copy is at schema %d, not the backup's %d", got, version)
	}
	f, err := os.Open(staged)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func copyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

// syncDir makes a rename in dir durable. Directories cannot be synced on
// every platform; that is not an error worth failing a restore over.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := d.Sync(); err != nil && !errors.Is(err, os.ErrInvalid) && !errors.Is(err, os.ErrPermission) {
		return err
	}
	return nil
}
