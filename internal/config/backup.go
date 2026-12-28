package config

import (
	"fmt"
	"strings"
	"time"
)

// Defaults for scheduled backups in [storage].
const (
	// DefaultBackupTime is the local time of the daily backup.
	DefaultBackupTime = "03:00"
	// DefaultDailyBackups is how many daily copies are kept.
	DefaultDailyBackups = 7
	// DefaultWeeklyBackups is how many weekly copies are kept.
	DefaultWeeklyBackups = 4
)

// NormalizeBackupTime trims and checks [storage] backup_time. Empty disables
// scheduled backups; otherwise it must be a 24-hour HH:MM time, returned as
// HH:MM.
func NormalizeBackupTime(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	minutes, err := parseClock(raw)
	if err != nil {
		return "", err
	}
	return formatClock(minutes), nil
}

// ParseBackupTime returns the hour and minute of a non-empty backup time.
func ParseBackupTime(raw string) (hour, minute int, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0, fmt.Errorf("no backup time is set")
	}
	minutes, err := parseClock(raw)
	if err != nil {
		return 0, 0, err
	}
	return minutes / 60, minutes % 60, nil
}

// ScheduledBackupsEnabled reports whether the configured schedule has at
// least one due occurrence: a time is set and a daily or weekly copy is kept.
func (s StorageConfig) ScheduledBackupsEnabled() bool {
	if strings.TrimSpace(s.BackupTime) == "" {
		return false
	}
	return s.DailyBackups > 0 || s.WeeklyBackups > 0
}

// NextBackupAt returns the next local occurrence of the configured schedule
// after now. With daily copies enabled that is the next backup time; with only
// weekly copies enabled it is the next Monday at that time. The bool is false
// when scheduled backups are off or the time is invalid.
func (s StorageConfig) NextBackupAt(now time.Time) (time.Time, bool) {
	if !s.ScheduledBackupsEnabled() {
		return time.Time{}, false
	}
	hour, minute, err := ParseBackupTime(s.BackupTime)
	if err != nil {
		return time.Time{}, false
	}
	loc := now.Location()
	today := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
	if s.DailyBackups > 0 {
		if !today.After(now) {
			today = today.AddDate(0, 0, 1)
		}
		return today, true
	}
	// Weekly copies only: the occurrence is Monday at the backup time.
	weekday := (int(now.Weekday()) + 6) % 7 // Monday = 0
	monday := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -weekday)
	next := time.Date(monday.Year(), monday.Month(), monday.Day(), hour, minute, 0, 0, loc)
	if !next.After(now) {
		next = next.AddDate(0, 0, 7)
	}
	return next, true
}
