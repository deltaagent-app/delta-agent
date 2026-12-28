// Package store provides SQLite persistence for tasks, runs, normalized
// messages, timeline events and remembered repositories.
//
// Concurrency: the store deliberately uses a single database connection
// (SetMaxOpenConns(1)). SQLite permits only one writer at a time, and the
// operations that matter here span more than one statement (allocating the
// next message sequence and de-duplicating transcript lines), so serialising
// every call through one connection makes those transactions trivially
// correct and removes SQLITE_BUSY retry loops. This is a local, single-process
// application with low query volume; WAL is still enabled so an external
// read-only tool can inspect the database while the app is running. If read
// throughput ever becomes a problem, add a separate read-only connection pool
// and keep all writes on this single connection.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

// ErrNotFound is returned when a requested row does not exist. It also matches
// sql.ErrNoRows so callers may use either sentinel.
var ErrNotFound = fmt.Errorf("not found: %w", sql.ErrNoRows)

// Store is a handle to the application's SQLite database.
type Store struct {
	db *sql.DB
	// path is the absolute database file path, used to refuse a backup that
	// would overwrite the live database. Empty for in-memory databases.
	path string
	// maxRevisionBytes is the per-artifact history byte budget:
	// MaxArtifactRevisionBytes, unless a test lowers it to exercise pruning
	// without writing tens of megabytes.
	maxRevisionBytes int
	// backupDir is where a pre-migration copy goes, and where a refused
	// downgrade looks for one to name. Empty for an in-memory database.
	backupDir string
	// keepMigrationBackups is how many pre-migration copies are kept; 0
	// takes none. openDB leaves it 0, so an upgrade test staging a schema
	// step by step writes no copies.
	keepMigrationBackups int
	log                  *slog.Logger
	// cleanup removes a temporary decompressed backup when the store closes.
	cleanup func()
	// fresh records that this database was created by the open that returned
	// the store: no migrations were applied before the pending ones.
	fresh bool
	// wipe tracks the write-ahead log checkpoints erasures owe (wipeLog).
	wipe struct {
		// erased counts erasures; wiped is the count the last complete
		// checkpoint covered.
		erased, wiped atomic.Int64
		// asides counts the read-only connections openAside holds open.
		asides atomic.Int32
	}
}

// Fresh reports whether the database had no schema before this open (a new
// install), as opposed to an existing database that was opened or upgraded.
func (s *Store) Fresh() bool { return s.fresh }

// DefaultMigrationBackups is how many pre-migration copies Open keeps when
// no WithMigrationBackups option says otherwise.
const DefaultMigrationBackups = 1

// OpenOption adjusts OpenContext.
type OpenOption func(*openOptions)

type openOptions struct {
	backupDir string
	keep      int
	log       *slog.Logger
}

// WithBackupDir sets the directory for the copy OpenContext writes before it
// migrates. The default is a backups directory next to the database, which is
// also config's default for [storage] backup_dir.
func WithBackupDir(dir string) OpenOption {
	return func(o *openOptions) { o.backupDir = strings.TrimSpace(dir) }
}

// WithMigrationBackups sets how many pre-migration copies are kept in the
// backup directory, oldest removed first. 0 migrates without taking one.
func WithMigrationBackups(keep int) OpenOption {
	return func(o *openOptions) { o.keep = max(keep, 0) }
}

// WithLogger reports a pre-migration backup and the migrations, which can
// take a while on a large database, as they start, progress and end.
func WithLogger(log *slog.Logger) OpenOption {
	return func(o *openOptions) { o.log = log }
}

// Open opens (or creates) the database at path, creates missing parent
// directories, applies migrations and returns a ready Store. It is
// OpenContext without a deadline.
func Open(path string, opts ...OpenOption) (*Store, error) {
	return OpenContext(context.Background(), path, opts...)
}

// OpenContext is Open with the ping, the migrations and the artifact index
// backfill bounded by ctx. There is deliberately no fixed limit: a large
// migration on a slow disk or a loaded host can take minutes, and a fixed
// timeout would fail every start the same way. Each migration runs in its own
// transaction, so cancelling ctx rolls back only the one in progress and the
// next open resumes from there.
//
// A database another Delta Agent migrated past this build's newest migration is
// refused with a SchemaTooNewError. Before applying pending migrations to a
// database that already holds a schema, OpenContext copies it into the
// backup directory (see WithBackupDir, WithMigrationBackups); a copy that
// cannot be written stops the open before anything is migrated.
func OpenContext(ctx context.Context, path string, opts ...OpenOption) (*Store, error) {
	s, err := openDB(ctx, path)
	if err != nil {
		return nil, err
	}
	o := openOptions{keep: DefaultMigrationBackups}
	for _, opt := range opts {
		opt(&o)
	}
	if s.path != "" {
		s.backupDir = o.backupDir
		if s.backupDir == "" {
			s.backupDir = filepath.Join(filepath.Dir(s.path), "backups")
		}
		s.keepMigrationBackups = o.keep
	}
	if o.log != nil {
		s.log = o.log
	}
	if err := s.migrate(ctx); err != nil {
		_ = s.db.Close()
		return nil, fmt.Errorf("store: open %q: %w", path, err)
	}
	if err := s.ensureSearchIndex(ctx); err != nil {
		_ = s.db.Close()
		return nil, fmt.Errorf("store: open %q: %w", path, err)
	}
	if err := s.indexMissingArtifacts(ctx); err != nil {
		_ = s.db.Close()
		return nil, fmt.Errorf("store: open %q: %w", path, err)
	}
	return s, nil
}

// openDB connects to the database at path with the store's settings and
// applies no migrations. OpenContext migrates on top of it; the upgrade tests
// use it to stop at the migration they test.
func openDB(ctx context.Context, path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("store: open: empty path")
	}
	if err := ensureParentDir(path); err != nil {
		return nil, fmt.Errorf("store: open %q: %w", path, err)
	}

	// SQLite would create the file with the umask's mode, readable by others
	// until the next start tightens it; -wal and -shm copy the file's mode.
	if file := livePath(path); file != "" && !strings.Contains(file, "?") {
		f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			err = f.Close()
		}
		if err != nil && !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("store: open %q: %w", path, err)
		}
	}

	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep + "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %q: %w", path, err)
	}

	// See the package comment: one connection serialises reads and writes,
	// which is what the multi-statement message logic depends on.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: open %q: %w", path, err)
	}

	return &Store{db: db, path: livePath(path), maxRevisionBytes: MaxArtifactRevisionBytes,
		log: slog.New(slog.DiscardHandler)}, nil
}

// Close releases the database connection and removes any temporary file
// extracted from a compressed backup.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	if s.db == nil {
		s.runCleanup()
		return nil
	}
	err := s.db.Close()
	s.runCleanup()
	if err != nil {
		return fmt.Errorf("store: close: %w", err)
	}
	return nil
}

// runCleanup removes a temporary file made to read a compressed backup.
func (s *Store) runCleanup() {
	if s.cleanup != nil {
		cleanup := s.cleanup
		s.cleanup = nil
		cleanup()
	}
}

// DataVersion returns SQLite's data_version for the store's connection. The
// value changes only when another connection commits to the database, never
// for the store's own writes, so a change between two calls means something
// outside this Store wrote the database. The store keeps a single connection
// that never expires, so successive calls compare like with like.
func (s *Store) DataVersion(ctx context.Context) (int64, error) {
	var v int64
	if err := s.db.QueryRowContext(ctx, "PRAGMA data_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("store: data_version: %w", err)
	}
	return v, nil
}

// Path is the absolute database file path; empty for an in-memory database.
// State that belongs with the database (the secrets key) lives next to it.
func (s *Store) Path() string { return s.path }

// livePath normalizes a database path for the backup self-overwrite guard.
// In-memory and URI DSNs have no meaningful file path.
func livePath(path string) string {
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

func ensureParentDir(path string) error {
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return nil
	}
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create database directory: %w", err)
	}
	return nil
}

// rowScanner is implemented by both *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// sqlQueryer is implemented by *sql.DB and *sql.Tx. Read helpers take it so
// the export can run every query on one snapshot transaction.
type sqlQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func toMillis(t time.Time) int64 {
	return t.UnixMilli()
}

func fromMillis(ms int64) time.Time {
	return time.UnixMilli(ms).UTC()
}

func timeFromNull(n sql.NullInt64) time.Time {
	if !n.Valid {
		return time.Time{}
	}
	return fromMillis(n.Int64)
}

func timePtrFromNull(n sql.NullInt64) *time.Time {
	if !n.Valid {
		return nil
	}
	t := fromMillis(n.Int64)
	return &t
}

func millisPtr(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return toMillis(*t)
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullBlob stores an empty byte slice as NULL, so COALESCE and length() can
// tell an artifact without image bytes from one with them.
func nullBlob(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func wrap(operation string, err error) error {
	return fmt.Errorf("store: %s: %w", operation, err)
}

func wrapID(operation, id string, err error) error {
	return fmt.Errorf("store: %s %q: %w", operation, id, err)
}
