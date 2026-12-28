package model

import "time"

// Backup kinds, from the file name a copy was written under.
const (
	// BackupManual is `delta-agent backup`, POST /api/admin/backup or Settings'
	// "Back up now": platform-<time>.db.zst (older .db.gz and .db copies are
	// read too).
	BackupManual = "manual"
	// BackupMigration is the copy taken before an upgrade migrated the
	// database: platform-<time>-migrate-v<from>-to-v<to>.db.zst (older
	// .db.gz and .db copies are read too).
	BackupMigration = "migration"
	// BackupRestore is the database `delta-agent restore` replaced:
	// platform-<time>-before-restore.db.zst (older .db.gz and .db copies are
	// read too).
	BackupRestore = "restore"
	// BackupDaily is a scheduled daily copy:
	// platform-<time>-daily.db.zst.
	BackupDaily = "daily"
	// BackupWeekly is a scheduled weekly copy:
	// platform-<time>-weekly.db.zst.
	BackupWeekly = "weekly"
	// BackupOther is any other backup file in the directory, such as an
	// older .db.gz or .db copy or the copy `delta-agent doctor --fix-usage`
	// takes first.
	BackupOther = "other"
)

// Backup is one database copy in the backup directory.
type Backup struct {
	Name       string    `json:"name"`
	Path       string    `json:"path"`
	Bytes      int64     `json:"bytes"`
	ModifiedAt time.Time `json:"modified_at"`
	Kind       string    `json:"kind"`
	// Compressed reports whether the copy is a compressed archive (.db.zst
	// or the older .db.gz format).
	Compressed bool `json:"compressed"`
	// SchemaVersion is the newest migration the copy records; 0 when it
	// could not be read (Error says why).
	SchemaVersion int `json:"schema_version"`
	// MigratedTo is the schema the upgrade that took a migration copy went
	// on to; 0 for the other kinds.
	MigratedTo int `json:"migrated_to,omitempty"`
	// Restorable means this build can run the copy: it is a Delta Agent
	// database no newer than SchemaVersion of the build.
	Restorable bool   `json:"restorable"`
	Error      string `json:"error,omitempty"`
}

// BackupList is the backup directory as GET /api/admin/backups reports it.
type BackupList struct {
	// Dir is [storage] backup_dir.
	Dir string `json:"dir"`
	// DB is the live database file.
	DB string `json:"db"`
	// DBBytes is the live database file's size on disk.
	DBBytes int64 `json:"db_bytes"`
	// DBFreeBytes is the bytes free pages inside the live database file hold
	// (SQLite freelist_count × page_size); `delta-agent db compact` reclaims them.
	DBFreeBytes int64 `json:"db_free_bytes"`
	// SchemaVersion is the newest migration this build embeds, which is
	// also the live database's.
	SchemaVersion int `json:"schema_version"`
	// KeepMigrationBackups is [storage] migration_backups: how many
	// pre-migration copies are kept; 0 takes none.
	KeepMigrationBackups int `json:"keep_migration_backups"`
	// KeepManualBackups is [storage] manual_backups: how many manual copies
	// are kept; 0 keeps all.
	KeepManualBackups int `json:"keep_manual_backups"`
	// BackupTime is [storage] backup_time: local HH:MM of scheduled
	// backups; empty disables them.
	BackupTime string `json:"backup_time"`
	// KeepDailyBackups and KeepWeeklyBackups are [storage] daily_backups
	// and weekly_backups: how many scheduled copies are kept; 0 takes none.
	KeepDailyBackups  int `json:"keep_daily_backups"`
	KeepWeeklyBackups int `json:"keep_weekly_backups"`
	// NextBackupAt is the next scheduled backup run; absent when scheduled
	// backups are off.
	NextBackupAt *time.Time `json:"next_backup_at,omitempty"`
	// SecretsKey is the key file sealed values open with.
	SecretsKey string   `json:"secrets_key"`
	Backups    []Backup `json:"backups"`
}
