package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// OpenReadOnly opens the database at path without applying migrations. It is
// for CLI tools that read a setting while a server may be running: SQLite
// enforces read-only mode, the file is never created, and no write can reach
// the live database. It returns an error wrapping fs.ErrNotExist when the
// file does not exist yet. A compressed backup (.db.zst, or the older .db.gz
// format) is decompressed to a temporary file that Close removes.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("store: open read-only: empty path")
	}
	if path == ":memory:" || strings.HasPrefix(path, "file:") {
		return nil, fmt.Errorf("store: open read-only: %q is not a database file", path)
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("store: open read-only %q: %w", path, err)
	}
	raw, compressed, cleanup, err := materializeBackup(ctx, path)
	if err != nil {
		return nil, err
	}
	st, err := openReadOnlyFile(ctx, raw)
	if err != nil {
		cleanup()
		if strings.Contains(err.Error(), "file is not a database") {
			return nil, fmt.Errorf("%s is not a SQLite database", path)
		}
		return nil, fmt.Errorf("store: open read-only %q: %w", path, err)
	}
	if compressed {
		st.cleanup = cleanup
	} else {
		cleanup()
	}
	return st, nil
}

// openReadOnlyFile opens a plain SQLite file read-only.
func openReadOnlyFile(ctx context.Context, path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// mode is a SQLite URI parameter, so the name must start with "file:" and
	// the path must be absolute. A leading slash keeps a Windows drive letter
	// out of the URI authority.
	uriPath := filepath.ToSlash(abs)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	dsn := url.URL{
		Scheme:   "file",
		Path:     uriPath,
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)",
	}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, path: livePath(abs), maxRevisionBytes: MaxArtifactRevisionBytes,
		log: slog.New(slog.DiscardHandler)}, nil
}
