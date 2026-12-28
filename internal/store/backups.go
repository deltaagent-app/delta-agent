package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// BackupTimestamp is the UTC time in every backup file name. It sorts
// chronologically, so the names of one directory sort oldest first.
const BackupTimestamp = "20060102-150405"

// backupName matches the names Delta Agent writes into the backup directory:
// delta-agent-<time>.db.zst, older compressed .db.gz copies,
// and older raw .db copies, with an optional suffix saying why it was taken.
var backupName = regexp.MustCompile(`^delta-agent-(\d{8}-\d{6})(?:-(.+?))?(\.db(?:\.gz|\.zst)?)$`)

// migrationSuffix is the suffix of a pre-migration copy.
var migrationSuffix = regexp.MustCompile(`^migrate-v(\d+)-to-v(\d+)$`)

// restoreSuffix marks the database `delta-agent restore` replaced.
const restoreSuffix = "before-restore"

// BackupFileName is the name of a compressed copy taken at now, with suffix
// ("" for a manual backup) saying why.
func BackupFileName(now time.Time, suffix string) string {
	name := "delta-agent-" + now.UTC().Format(BackupTimestamp)
	if suffix != "" {
		name += "-" + suffix
	}
	return name + BackupArchiveExt
}

// IsBackupFileName reports whether name is a backup file name Delta Agent lists
// or opens: a bare file name ending in .db, .db.gz or .db.zst, not hidden and
// with no path separators.
func IsBackupFileName(name string) bool {
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) ||
		strings.HasPrefix(name, ".") {
		return false
	}
	return strings.HasSuffix(name, ".db") || strings.HasSuffix(name, ".db.gz") ||
		strings.HasSuffix(name, BackupArchiveExt)
}

// MigrationBackupName is the name of the copy taken before migrating from
// schema version from to version to.
func MigrationBackupName(now time.Time, from, to int) string {
	return BackupFileName(now, fmt.Sprintf("migrate-v%d-to-v%d", from, to))
}

// parseBackupName classifies a backup file name. ok is false for a name
// Delta Agent does not write; from and to are set for a pre-migration copy.
func parseBackupName(name string) (kind string, from, to int, compressed, ok bool) {
	m := backupName.FindStringSubmatch(name)
	if m == nil {
		return "", 0, 0, false, false
	}
	compressed = m[3] != ".db"
	switch suffix := m[2]; {
	case suffix == "":
		return model.BackupManual, 0, 0, compressed, true
	case suffix == restoreSuffix:
		return model.BackupRestore, 0, 0, compressed, true
	case suffix == model.BackupDaily:
		return model.BackupDaily, 0, 0, compressed, true
	case suffix == model.BackupWeekly:
		return model.BackupWeekly, 0, 0, compressed, true
	default:
		if mm := migrationSuffix.FindStringSubmatch(suffix); mm != nil {
			from, _ = strconv.Atoi(mm[1])
			to, _ = strconv.Atoi(mm[2])
			return model.BackupMigration, from, to, compressed, true
		}
		return model.BackupOther, 0, 0, compressed, true
	}
}

// backupKind classifies a file name, dropping whether it is compressed.
func backupKind(name string) (kind string, from, to int, ok bool) {
	kind, from, to, _, ok = parseBackupName(name)
	return kind, from, to, ok
}

// backupBeforeMigrate writes the copy an upgrade from schema version from to
// version to can be rolled back with, then prunes the older ones. A copy that
// cannot be written stops the migration: running it anyway would leave the
// upgrade without the rollback it promises.
func (s *Store) backupBeforeMigrate(ctx context.Context, from, to int) error {
	path := filepath.Join(s.backupDir, MigrationBackupName(time.Now(), from, to))
	s.log.Info("backing up the database before migrating it", "from", from, "to", to, "backup", path)
	started := time.Now()
	if err := s.BackupCompressed(ctx, path); err != nil {
		return fmt.Errorf("back up before migrating schema %d to %d (nothing was migrated; free space in %s, set [storage] backup_dir, or set [storage] migration_backups = 0 to migrate without a copy): %w",
			from, to, s.backupDir, err)
	}
	s.log.Info("database backed up before migrating", "backup", path, "took", time.Since(started).Round(time.Millisecond))
	if removed, err := pruneMigrationBackups(s.backupDir, s.keepMigrationBackups); err != nil {
		s.log.Warn("prune pre-migration backups", "dir", s.backupDir, "err", err)
	} else if len(removed) > 0 {
		s.log.Info("removed older pre-migration backups", "removed", removed)
	}
	return nil
}

// pruneMigrationBackups removes all but the newest keep pre-migration copies
// in dir. It never touches any other file. keep < 1 removes nothing.
func pruneMigrationBackups(dir string, keep int) ([]string, error) {
	return pruneBackups(dir, keep, model.BackupMigration)
}

// PruneManualBackups removes all but the newest keep manual backups in dir.
// It never touches any other file. keep < 1 removes nothing.
func PruneManualBackups(dir string, keep int) ([]string, error) {
	return pruneBackups(dir, keep, model.BackupManual)
}

// PruneScheduledBackups removes the oldest daily and weekly backups beyond
// keepDaily and keepWeekly in dir. A non-positive keep count removes nothing
// of that kind; other files are never touched.
func PruneScheduledBackups(dir string, keepDaily, keepWeekly int) ([]string, error) {
	daily, errDaily := pruneBackups(dir, keepDaily, model.BackupDaily)
	weekly, errWeekly := pruneBackups(dir, keepWeekly, model.BackupWeekly)
	removed := append(daily, weekly...)
	sortBackupNames(removed)
	return removed, errors.Join(errDaily, errWeekly)
}

// sortBackupNames orders backups by their timestamp, oldest first.
func sortBackupNames(names []string) {
	sort.SliceStable(names, func(i, j int) bool {
		a, _ := nameTime(names[i])
		b, _ := nameTime(names[j])
		return a.Before(b)
	})
}

func pruneBackups(dir string, keep int, wantKind string) ([]string, error) {
	if keep < 1 {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0)
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if kind, _, _, ok := backupKind(e.Name()); ok && kind == wantKind {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keep {
		return nil, nil
	}
	sortBackupNames(names)
	stale := names[:len(names)-keep]
	removed := make([]string, 0, len(stale))
	var errs []error
	for _, name := range stale {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, name)
	}
	return removed, errors.Join(errs...)
}

// LatestBackupTime reports when the newest backup of kind was taken, by the
// timestamp in its file name. It opens no file, so a running scheduler can
// call it often. A missing directory reports no backup and no error.
func LatestBackupTime(dir, kind string) (time.Time, bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store: list backups in %s: %w", dir, err)
	}
	var latest time.Time
	found := false
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		k, _, _, _, ok := parseBackupName(e.Name())
		if !ok || k != kind {
			continue
		}
		t, ok := nameTime(e.Name())
		if !ok {
			continue
		}
		if !found || t.After(latest) {
			latest, found = t, true
		}
	}
	return latest, found, nil
}

// nameTime parses the UTC timestamp in a Delta Agent backup file name.
func nameTime(name string) (time.Time, bool) {
	m := backupName.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.Parse(BackupTimestamp, m[1])
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// newestRestorableBackup names the copy a refused downgrade should restore:
// the newest pre-migration copy taken at a schema no newer than known (the
// one taken before the upgrade that went past it), else the newest other
// copy that records such a schema. Empty when the directory has none.
func newestRestorableBackup(dir string, known int) string {
	if dir == "" {
		return ""
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var migration, other []string
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		kind, from, _, ok := backupKind(e.Name())
		switch {
		case !ok:
		case kind == model.BackupMigration:
			if from <= known {
				migration = append(migration, e.Name())
			}
		default:
			other = append(other, e.Name())
		}
	}
	if len(migration) > 0 {
		sortBackupNames(migration)
		return filepath.Join(dir, migration[len(migration)-1])
	}
	sortBackupNames(other)
	for i := len(other) - 1; i >= 0; i-- {
		path := filepath.Join(dir, other[i])
		if v, err := FileSchemaVersion(context.Background(), path); err == nil && v > 0 && v <= known {
			return path
		}
	}
	return ""
}

// ListBackups lists the .db, .db.gz and .db.zst files in dir, newest first
// by name and then by modification time, with the schema version each
// records. A compressed archive's header gives its schema version without
// decompressing the copy. A missing dir lists nothing.
func ListBackups(ctx context.Context, dir string) ([]model.Backup, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return []model.Backup{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: list backups in %s: %w", dir, err)
	}
	known := SchemaVersion()
	out := make([]model.Backup, 0, len(entries))
	for _, e := range entries {
		if !e.Type().IsRegular() || !IsBackupFileName(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		b := model.Backup{
			Name:       e.Name(),
			Path:       filepath.Join(dir, e.Name()),
			Bytes:      info.Size(),
			ModifiedAt: info.ModTime().UTC(),
			Kind:       model.BackupOther,
			Compressed: strings.HasSuffix(e.Name(), ".gz") || strings.HasSuffix(e.Name(), BackupArchiveExt),
		}
		if kind, _, to, _, ok := parseBackupName(e.Name()); ok {
			b.Kind = kind
			b.MigratedTo = to
		}
		v, err := FileSchemaVersion(ctx, b.Path)
		if err != nil {
			b.Error = err.Error()
		}
		b.SchemaVersion = v
		b.Restorable = err == nil && v > 0 && v <= known
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return backupTime(out[i]).After(backupTime(out[j]))
	})
	return out, nil
}

// backupTime is when a copy was taken: the time in a name Delta Agent wrote,
// else the file's modification time.
func backupTime(b model.Backup) time.Time {
	if t, ok := nameTime(b.Name); ok {
		return t
	}
	return b.ModifiedAt
}

// FileSchemaVersion returns the newest migration the database file at path
// records. A compressed backup's header answers without decompressing it: a
// JSON header for .db.zst, the gzip comment for older .db.gz copies. A raw
// copy is opened read-only. A file that is not a Delta Agent database is an
// error.
func FileSchemaVersion(ctx context.Context, path string) (int, error) {
	archive, err := isArchivePath(path)
	if err != nil {
		return 0, err
	}
	if archive {
		header, err := readBackupArchiveHeader(path)
		if err != nil {
			return 0, err
		}
		return header.SchemaVersion, nil
	}
	compressed, schema, err := readGzipHeader(path)
	if err != nil {
		return 0, fmt.Errorf("store: open read-only %q: %w", path, err)
	}
	if compressed && schema > 0 {
		return schema, nil
	}
	st, err := openReadOnlyCopy(ctx, path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = st.Close() }()
	return st.schemaVersion(ctx)
}

// OpenReadOnlyBackup opens a database or compressed backup read-only. A
// compressed backup is decompressed to a temporary file that Close removes.
func OpenReadOnlyBackup(ctx context.Context, path string) (*Store, error) {
	return openReadOnlyCopy(ctx, path)
}

// openReadOnlyCopy is OpenReadOnly with SQLite's "file is not a database"
// put in words.
func openReadOnlyCopy(ctx context.Context, path string) (*Store, error) {
	st, err := OpenReadOnly(ctx, path)
	if err != nil && strings.Contains(err.Error(), "file is not a database") {
		return nil, fmt.Errorf("%s is not a SQLite database", path)
	}
	return st, err
}

// schemaVersion is the newest migration the database records.
func (s *Store) schemaVersion(ctx context.Context) (int, error) {
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return 0, errors.New("not a Delta Agent database: it has no schema_migrations table")
		}
		if strings.Contains(err.Error(), "file is not a database") {
			return 0, errors.New("not a SQLite database")
		}
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	if version == 0 {
		return 0, errors.New("not a Delta Agent database: no migration is recorded")
	}
	return version, nil
}

// BackupFile copies the database at src to dst without migrating it, so a
// database at any schema (one a newer build migrated, say) can be copied
// before it is replaced. It is safe while a server uses src.
func BackupFile(ctx context.Context, src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("store: backup %q: %w", src, err)
	}
	st, err := openDB(ctx, src)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	return st.Backup(ctx, dst)
}
