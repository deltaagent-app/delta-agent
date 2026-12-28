package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.BackupTime != DefaultBackupTime {
		t.Errorf("backup_time = %q, want %q", cfg.Storage.BackupTime, DefaultBackupTime)
	}
	if cfg.Storage.DailyBackups != DefaultDailyBackups {
		t.Errorf("daily_backups = %d, want %d", cfg.Storage.DailyBackups, DefaultDailyBackups)
	}
	if cfg.Storage.WeeklyBackups != DefaultWeeklyBackups {
		t.Errorf("weekly_backups = %d, want %d", cfg.Storage.WeeklyBackups, DefaultWeeklyBackups)
	}
	if got := cfg.Storage.KeepMigrationBackups(); got != DefaultMigrationBackups {
		t.Errorf("migration_backups = %d, want %d", got, DefaultMigrationBackups)
	}
	if DefaultBackupTime != "03:00" || DefaultDailyBackups != 7 || DefaultWeeklyBackups != 4 || DefaultMigrationBackups != 1 {
		t.Fatalf("defaults = %q %d %d %d, want 03:00 7 4 1",
			DefaultBackupTime, DefaultDailyBackups, DefaultWeeklyBackups, DefaultMigrationBackups)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`backup_time = "03:00"`, "daily_backups = 7", "weekly_backups = 4", "migration_backups = 1",
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("default config is missing %q:\n%s", want, raw)
		}
	}
}

func TestBackupSettingsCanBeDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	body := "[storage]\nbackup_time = \"\"\ndaily_backups = 0\nweekly_backups = 0\nmigration_backups = 0\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Storage.BackupTime != "" || cfg.Storage.DailyBackups != 0 || cfg.Storage.WeeklyBackups != 0 ||
		cfg.Storage.KeepMigrationBackups() != 0 || cfg.Storage.ScheduledBackupsEnabled() {
		t.Fatalf("storage = %+v, want disabled", cfg.Storage)
	}
	if _, ok := cfg.Storage.NextBackupAt(time.Now()); ok {
		t.Fatal("a disabled schedule has a next backup")
	}
}

func TestBackupSettingsValidation(t *testing.T) {
	cases := map[string]string{
		"[storage]\nbackup_time = \"25:00\"\n": "backup_time",
		"[storage]\nbackup_time = \"3am\"\n":   "backup_time",
		"[storage]\ndaily_backups = -1\n":      "daily_backups",
		"[storage]\nweekly_backups = -1\n":     "weekly_backups",
		"[storage]\nmigration_backups = -1\n":  "migration_backups",
	}
	for body, want := range cases {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Load(%q) error = %v, want mention of %s", body, err, want)
		}
	}
}

func TestNormalizeBackupTime(t *testing.T) {
	got, err := NormalizeBackupTime(" 03:05 ")
	if err != nil || got != "03:05" {
		t.Fatalf("NormalizeBackupTime = %q, %v", got, err)
	}
	if got, err := NormalizeBackupTime(""); err != nil || got != "" {
		t.Fatalf("empty = %q, %v", got, err)
	}
}

func TestNextBackupAt(t *testing.T) {
	loc := time.FixedZone("Test", 2*60*60)
	storage := StorageConfig{BackupTime: "03:00", DailyBackups: 7, WeeklyBackups: 4}
	thursdayJustAfterMidnight := time.Date(2026, 12, 17, 2, 0, 0, 0, loc)
	if got, ok := storage.NextBackupAt(thursdayJustAfterMidnight); !ok ||
		!got.Equal(time.Date(2026, 12, 17, 3, 0, 0, 0, loc)) {
		t.Errorf("next before the time = %v, %v", got, ok)
	}
	thursdayMorning := time.Date(2026, 12, 17, 4, 0, 0, 0, loc)
	if got, ok := storage.NextBackupAt(thursdayMorning); !ok ||
		!got.Equal(time.Date(2026, 12, 18, 3, 0, 0, 0, loc)) {
		t.Errorf("next after the time = %v, %v", got, ok)
	}

	weeklyOnly := StorageConfig{BackupTime: "03:00", DailyBackups: 0, WeeklyBackups: 4}
	if got, ok := weeklyOnly.NextBackupAt(thursdayMorning); !ok ||
		!got.Equal(time.Date(2026, 12, 21, 3, 0, 0, 0, loc)) {
		t.Errorf("weekly next = %v, %v; want Monday", got, ok)
	}
	mondayBefore := time.Date(2026, 12, 21, 2, 0, 0, 0, loc)
	if got, ok := weeklyOnly.NextBackupAt(mondayBefore); !ok ||
		!got.Equal(time.Date(2026, 12, 21, 3, 0, 0, 0, loc)) {
		t.Errorf("weekly before Monday time = %v, %v", got, ok)
	}
	mondayAfter := time.Date(2026, 12, 21, 4, 0, 0, 0, loc)
	if got, ok := weeklyOnly.NextBackupAt(mondayAfter); !ok ||
		!got.Equal(time.Date(2026, 12, 28, 3, 0, 0, 0, loc)) {
		t.Errorf("weekly after Monday time = %v, %v", got, ok)
	}
}
