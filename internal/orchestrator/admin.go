package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// BackupDir is the configured directory for database copies.
func (o *Orchestrator) BackupDir() string { return o.conf().Storage.BackupDir }

// BackupNow writes a consistent, compressed database copy into the backup
// directory, named for the current time, prunes older manual backups beyond
// [storage] manual_backups, and describes the new copy as ListBackups would.
func (o *Orchestrator) BackupNow(ctx context.Context) (model.Backup, error) {
	dir := o.BackupDir()
	name := store.BackupFileName(time.Now(), "")
	path := filepath.Join(dir, name)
	if err := o.st.BackupCompressedAside(ctx, path); err != nil {
		return model.Backup{}, err
	}
	if removed, err := store.PruneManualBackups(dir, o.conf().Storage.KeepManualBackups()); err != nil {
		o.log.Warn("prune manual backups", "dir", dir, "err", err)
	} else if len(removed) > 0 {
		o.log.Info("removed older manual backups", "removed", removed)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return model.Backup{}, err
	}
	version := store.SchemaVersion()
	return model.Backup{
		Name:          name,
		Path:          path,
		Bytes:         fi.Size(),
		ModifiedAt:    fi.ModTime().UTC(),
		Kind:          model.BackupManual,
		Compressed:    true,
		SchemaVersion: version,
		Restorable:    version > 0,
	}, nil
}

// ListBackups lists the database copies in the backup directory, newest
// first, with what a restore needs to know and the scheduled-backup settings.
func (o *Orchestrator) ListBackups(ctx context.Context) (model.BackupList, error) {
	cfg := o.conf()
	backups, err := store.ListBackups(ctx, cfg.Storage.BackupDir)
	if err != nil {
		return model.BackupList{}, err
	}
	key, err := o.keyPath()
	if err != nil {
		key = ""
	}
	var next *time.Time
	if at, ok := cfg.Storage.NextBackupAt(time.Now()); ok {
		next = &at
	}
	list := model.BackupList{
		Dir:                  cfg.Storage.BackupDir,
		DB:                   o.st.Path(),
		SchemaVersion:        store.SchemaVersion(),
		KeepMigrationBackups: cfg.Storage.KeepMigrationBackups(),
		KeepManualBackups:    cfg.Storage.KeepManualBackups(),
		BackupTime:           cfg.Storage.BackupTime,
		KeepDailyBackups:     cfg.Storage.DailyBackups,
		KeepWeeklyBackups:    cfg.Storage.WeeklyBackups,
		NextBackupAt:         next,
		SecretsKey:           key,
		Backups:              backups,
	}
	if usage, err := o.st.Usage(ctx); err != nil {
		o.log.Warn("read database usage for backups list", "err", err)
	} else {
		list.DBBytes = usage.Bytes
		list.DBFreeBytes = usage.FreeBytes
	}
	return list, nil
}

// backupIsLive reports whether name in the backup directory is the live
// database file, which happens when [storage] backup_dir is misconfigured to
// the data directory. Such a file is never opened for download or deleted.
func (o *Orchestrator) backupIsLive(dir, name string) bool {
	live := o.st.Path()
	if live == "" {
		return false
	}
	target, err := filepath.Abs(filepath.Join(dir, name))
	return err == nil && target == live
}

// OpenBackup opens a copy in the backup directory by its file name, for
// download. The name may not leave the directory; the open is confined to
// it, so a symlink planted there cannot lead out either.
func (o *Orchestrator) OpenBackup(name string) (*os.File, fs.FileInfo, error) {
	if !store.IsBackupFileName(name) {
		return nil, nil, fmt.Errorf("%w: %q is not a backup file name", ErrInvalid, name)
	}
	dir := o.BackupDir()
	if o.backupIsLive(dir, name) {
		return nil, nil, fmt.Errorf("%w: %q is the live database", ErrInvalid, name)
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%w: backup %s", ErrNotFound, name)
	}
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	f, err := root.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%w: backup %s", ErrNotFound, name)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w: backup %s: %v", ErrInvalid, name, err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("%w: backup %s", ErrNotFound, name)
	}
	return f, fi, nil
}

// DeleteBackup removes one database copy from the backup directory by its
// file name. The name may not leave the directory, and a link or the live
// database is refused.
func (o *Orchestrator) DeleteBackup(name string) error {
	if !store.IsBackupFileName(name) {
		return fmt.Errorf("%w: %q is not a backup file name", ErrInvalid, name)
	}
	dir := o.BackupDir()
	if o.backupIsLive(dir, name) {
		return fmt.Errorf("%w: %q is the live database", ErrInvalid, name)
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: backup %s", ErrNotFound, name)
	}
	if err != nil {
		return err
	}
	defer root.Close()
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: backup %s", ErrNotFound, name)
	}
	if err != nil {
		return fmt.Errorf("%w: backup %s: %v", ErrInvalid, name, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%w: backup %s", ErrInvalid, name)
	}
	if err := root.Remove(name); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: backup %s", ErrNotFound, name)
		}
		return err
	}
	return nil
}

// Export returns the secret-free JSON export document.
func (o *Orchestrator) Export(ctx context.Context) (*store.Export, error) {
	return o.st.Export(ctx)
}

// TaskCounts returns one count per task status for the metrics endpoint.
func (o *Orchestrator) TaskCounts(ctx context.Context) (map[string]int, error) {
	return o.st.CountTasksByStatus(ctx)
}

// ActiveRunCount returns the number of runs that have not ended.
func (o *Orchestrator) ActiveRunCount(ctx context.Context) (int, error) {
	runs, err := o.st.ActiveRuns(ctx)
	if err != nil {
		return 0, err
	}
	return len(runs), nil
}

// HealthWithin pings herdr with an explicit budget. Metrics uses a short
// timeout so a wedged socket cannot stall a scrape.
func (o *Orchestrator) HealthWithin(ctx context.Context, timeout time.Duration) model.HerdrHealth {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return o.Health(ctx)
}
