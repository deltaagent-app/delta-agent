package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// backupTick is how often the scheduled-backup loop checks whether the
// configured local time has come.
const backupTick = 30 * time.Second

// backupCloseWait bounds how long Close waits for a scheduled backup in
// flight to observe cancellation and clean up its temporary files. A var so
// tests can change it.
var backupCloseWait = 10 * time.Second

// StartBackups launches the scheduled-backup loop: at [storage] backup_time
// local it writes a compressed daily copy, and on the first run of each ISO
// week also a weekly copy, pruning each kind to its configured count. A
// server started after the time has passed catches today's run up once.
func (o *Orchestrator) StartBackups(ctx context.Context) {
	o.mu.Lock()
	if o.closed || o.backupCancel != nil {
		o.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	o.backupCancel = cancel
	o.backupWG.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.backupWG.Done()
		o.backupLoop(runCtx)
	}()
}

// waitBackups joins the backup loop after Close has cancelled it. A backup in
// flight sees the cancelled context, removes its temporary files and returns;
// the bound prevents a wedged filesystem from blocking shutdown forever.
func (o *Orchestrator) waitBackups() {
	done := make(chan struct{})
	go func() {
		o.backupWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(backupCloseWait):
		o.log.Warn("scheduled backups: shutdown wait timed out", "wait", backupCloseWait)
	}
}

func (o *Orchestrator) backupLoop(ctx context.Context) {
	if _, err := o.runScheduledBackups(ctx, time.Now()); err != nil && ctx.Err() == nil {
		o.log.Warn("scheduled backups failed", "err", err)
	}
	ticker := time.NewTicker(backupTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := o.runScheduledBackups(ctx, time.Now()); err != nil && ctx.Err() == nil {
				o.log.Warn("scheduled backups failed", "err", err)
			}
		}
	}
}

// runScheduledBackups takes the daily and/or weekly copy due at now and
// prunes the scheduled copies. It returns the names of the copies written.
// now's location is the local time the schedule uses.
func (o *Orchestrator) runScheduledBackups(ctx context.Context, now time.Time) ([]string, error) {
	cfg := o.conf().Storage
	if !cfg.ScheduledBackupsEnabled() {
		return nil, nil
	}
	hour, minute, err := config.ParseBackupTime(cfg.BackupTime)
	if err != nil {
		return nil, nil
	}
	dir := o.BackupDir()
	loc := now.Location()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
	// Nothing runs before today's configured time, even if an earlier day in
	// this week is missing its weekly copy; the next run catches both up.
	if now.Before(dayStart) {
		return nil, nil
	}

	dailyDue := false
	if cfg.DailyBackups > 0 {
		latest, ok, err := store.LatestBackupTime(dir, model.BackupDaily)
		if err != nil {
			o.log.Warn("scheduled backups: read backup directory", "dir", dir, "err", err)
		} else if !ok || latest.Before(dayStart) {
			dailyDue = true
		}
	}

	weeklyDue := false
	if cfg.WeeklyBackups > 0 {
		weekday := (int(now.Weekday()) + 6) % 7 // Monday = 0
		monday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -weekday)
		weekSlot := time.Date(monday.Year(), monday.Month(), monday.Day(), hour, minute, 0, 0, loc)
		latest, ok, err := store.LatestBackupTime(dir, model.BackupWeekly)
		if err != nil {
			o.log.Warn("scheduled backups: read backup directory", "dir", dir, "err", err)
		} else if !ok || latest.Before(weekSlot) {
			weeklyDue = true
		}
	}

	if !dailyDue && !weeklyDue {
		return nil, nil
	}

	var taken []string
	var errs []error
	var dailyName string
	if dailyDue {
		dailyName = store.BackupFileName(now, model.BackupDaily)
		if err := o.writeScheduledBackup(ctx, dailyName); err != nil {
			errs = append(errs, fmt.Errorf("daily backup: %w", err))
			dailyName = ""
		} else {
			taken = append(taken, dailyName)
		}
	}
	if weeklyDue {
		weeklyName := store.BackupFileName(now, model.BackupWeekly)
		var err error
		if dailyName != "" {
			err = store.CopyBackupFile(filepath.Join(dir, dailyName), filepath.Join(dir, weeklyName))
			if err == nil {
				o.log.Info("scheduled weekly backup written", "backup", filepath.Join(dir, weeklyName))
			}
		} else {
			err = o.writeScheduledBackup(ctx, weeklyName)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("weekly backup: %w", err))
		} else {
			taken = append(taken, weeklyName)
		}
	}
	if len(taken) > 0 {
		removed, err := store.PruneScheduledBackups(dir, cfg.DailyBackups, cfg.WeeklyBackups)
		if err != nil {
			o.log.Warn("scheduled backups: prune", "dir", dir, "err", err)
		} else if len(removed) > 0 {
			o.log.Info("scheduled backups: removed older copies", "removed", removed)
		}
	}
	return taken, errors.Join(errs...)
}

func (o *Orchestrator) writeScheduledBackup(ctx context.Context, name string) error {
	dir := o.BackupDir()
	path := filepath.Join(dir, name)
	started := time.Now()
	if err := o.st.BackupCompressedAside(ctx, path); err != nil {
		return err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	o.log.Info("scheduled backup written", "backup", path, "bytes", fi.Size(),
		"took", time.Since(started).Round(time.Millisecond))
	return nil
}
