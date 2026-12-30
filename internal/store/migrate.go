package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const schemaMigrationsDDL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version    INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
)`

type migration struct {
	version int
	script  string
}

// migrationSteps run after the script of the migration they are keyed by,
// in its transaction, for work a script cannot report progress on: a long
// statement in a script leaves the log silent for minutes. A step sees the
// schema as of its migration, as later migrations have not run yet.
var migrationSteps = map[int]func(ctx context.Context, tx *sql.Tx, log *slog.Logger) error{
	77:  fillMessageSearch,
	118: archiveNamedAgents,
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}

	byVersion := make(map[int]string)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), ".sql")
		idx := strings.IndexByte(base, '_')
		if idx <= 0 {
			return nil, fmt.Errorf("migration %q: missing numeric version prefix", entry.Name())
		}
		version, err := strconv.Atoi(base[:idx])
		if err != nil {
			return nil, fmt.Errorf("migration %q: invalid version: %w", entry.Name(), err)
		}
		if _, dup := byVersion[version]; dup {
			return nil, fmt.Errorf("migration %q: duplicate version %d", entry.Name(), version)
		}
		data, err := fs.ReadFile(migrationsFS, path.Join("migrations", entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read migration %q: %w", entry.Name(), err)
		}
		byVersion[version] = string(data)
	}

	versions := make([]int, 0, len(byVersion))
	for version := range byVersion {
		versions = append(versions, version)
	}
	sort.Ints(versions)

	migrations := make([]migration, 0, len(versions))
	for _, version := range versions {
		migrations = append(migrations, migration{
			version: version,
			script:  byVersion[version],
		})
	}
	return migrations, nil
}

// migrate applies all not-yet-applied embedded migrations in version order.
// It is idempotent: applied versions are recorded in schema_migrations and
// skipped on subsequent calls.
func (s *Store) migrate(ctx context.Context) error {
	return s.migrateTo(ctx, math.MaxInt)
}

// migrateTo is migrate stopping after version target, so an upgrade test can
// apply the migration it tests without every later one.
//
// It refuses a database that records a version newer than this build embeds
// (SchemaTooNewError): a downgraded binary would otherwise run against a
// schema it does not understand. Before it applies anything to a database
// that already holds a schema, it writes a copy of it to the backup
// directory when the store keeps pre-migration backups, so a regretted
// upgrade can be restored.
func (s *Store) migrateTo(ctx context.Context, target int) error {
	if _, err := s.db.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := appliedVersions(ctx, s.db)
	if err != nil {
		return err
	}

	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	known := latestVersion(migrations)
	current := 0
	for version := range applied {
		current = max(current, version)
	}
	if current > known {
		return &SchemaTooNewError{
			Path:    s.path,
			Version: current,
			Known:   known,
			Backup:  newestRestorableBackup(s.backupDir, known),
		}
	}

	pending := make([]migration, 0)
	for _, m := range migrations {
		if m.version > target {
			break
		}
		if !applied[m.version] {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	if len(applied) == 0 {
		s.fresh = true
	}
	if len(applied) > 0 && s.keepMigrationBackups > 0 && s.path != "" {
		if err := s.backupBeforeMigrate(ctx, current, pending[len(pending)-1].version); err != nil {
			return err
		}
	}

	if len(applied) > 0 {
		s.log.Info("migrating the database", "from", current, "to", pending[len(pending)-1].version)
	}
	for _, m := range pending {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, m.script); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %d: %w", m.version, err)
		}
		if step := migrationSteps[m.version]; step != nil {
			if err := step(ctx, tx, s.log); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("apply migration %d: %w", m.version, err)
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(?, ?)`,
			m.version, time.Now().UnixMilli()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.version, err)
		}
	}
	return nil
}

// appliedVersions reads schema_migrations.
func appliedVersions(ctx context.Context, q sqlQueryer) (map[int]bool, error) {
	applied := make(map[int]bool)
	rows, err := q.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema_migrations: %w", err)
	}
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan schema_migrations: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate schema_migrations: %w", err)
	}
	// Close before starting a transaction: the pool has exactly one
	// connection, so an open *sql.Rows would starve BeginTx.
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close schema_migrations: %w", err)
	}
	return applied, nil
}

func latestVersion(migrations []migration) int {
	if len(migrations) == 0 {
		return 0
	}
	return migrations[len(migrations)-1].version
}

// SchemaVersion is the newest migration this build embeds: the schema a
// database it opens ends at, and the newest one it can run against.
func SchemaVersion() int {
	migrations, err := loadMigrations()
	if err != nil {
		return 0
	}
	return latestVersion(migrations)
}

// ErrSchemaTooNew matches a SchemaTooNewError.
var ErrSchemaTooNew = errors.New("database schema is newer than this build")

// SchemaTooNewError is returned when the database records a migration this
// build does not embed: a newer Delta Agent migrated it, and this one (a
// downgrade, a pinned package) would run against tables it does not know.
type SchemaTooNewError struct {
	// Path is the database file.
	Path string
	// Version is the newest migration the database records.
	Version int
	// Known is the newest migration this build embeds.
	Known int
	// Backup is the newest backup at a schema this build runs, preferably
	// the copy taken before that upgrade; empty when there is none.
	Backup string
}

func (e *SchemaTooNewError) Error() string {
	db := e.Path
	if db == "" {
		db = "the database"
	}
	msg := fmt.Sprintf("%s is at schema version %d, but this build of Delta Agent knows versions up to %d: a newer Delta Agent upgraded it. "+
		"Start that newer version again, or roll back to a backup this build can run", db, e.Version, e.Known)
	if e.Backup != "" {
		return msg + fmt.Sprintf(": `delta-agent restore %s` (changes made since that backup are lost)", e.Backup)
	}
	return msg + fmt.Sprintf(" (schema %d or older) with `delta-agent restore FILE`; `delta-agent restore` lists the backups", e.Known)
}

func (e *SchemaTooNewError) Unwrap() error { return ErrSchemaTooNew }

// SchemaDigest is a hex SHA-256 over everything a fresh OpenContext writes
// into an empty database: the schema_migrations DDL and every embedded
// migration's name and script, in version order. Two builds with the same
// digest produce the same schema, so storetest keys its on-disk template
// cache by it.
func SchemaDigest() (string, error) {
	migrations, err := loadMigrations()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	fmt.Fprintf(h, "ddl %d\n%s\n", len(schemaMigrationsDDL), schemaMigrationsDDL)
	for _, m := range migrations {
		fmt.Fprintf(h, "migration %d %d\n%s\n", m.version, len(m.script), m.script)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
