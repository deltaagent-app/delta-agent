package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// RegistryLoginRecord is a registry login as stored: the password stays
// sealed here, and the store never sees it in plain text.
type RegistryLoginRecord struct {
	model.RegistryLogin
	SealedPassword string
}

var registryLoginShare = shareTable{table: "registry_login_project", idColumn: "registry_login_id"}

const registryLoginColumns = `id, registry, username, password, scope, created_at, updated_at`

// scanRegistryLogin reads one row. Projects is filled by the caller from
// registry_login_project.
func scanRegistryLogin(row rowScanner) (*RegistryLoginRecord, error) {
	var (
		r                RegistryLoginRecord
		scope            string
		created, updated int64
	)
	if err := row.Scan(&r.ID, &r.Registry, &r.Username, &r.SealedPassword, &scope, &created, &updated); err != nil {
		return nil, err
	}
	r.Scope = normalScope(model.ShareScope(scope))
	r.CreatedAt = fromMillis(created)
	r.UpdatedAt = fromMillis(updated)
	return &r, nil
}

// CreateRegistryLogin stores a new login and the projects it is shared
// with. A registry that already has one is ErrDuplicate.
func (s *Store) CreateRegistryLogin(ctx context.Context, r RegistryLoginRecord) (*RegistryLoginRecord, error) {
	if r.ID == "" {
		id, err := newID("rgl")
		if err != nil {
			return nil, wrap("create registry login", err)
		}
		r.ID = id
	}
	now := time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	r.Scope = normalScope(r.Scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("create registry login", r.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO registry_login (`+registryLoginColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Registry, r.Username, r.SealedPassword, string(r.Scope),
		toMillis(r.CreatedAt), toMillis(r.UpdatedAt)); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: create registry login %q: %w", r.Registry, ErrDuplicate)
		}
		return nil, wrapID("create registry login", r.ID, err)
	}
	if err := replaceShare(ctx, tx, registryLoginShare, r.ID, r.Scope, r.Projects); err != nil {
		return nil, wrapID("create registry login", r.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("create registry login", r.ID, err)
	}
	return s.GetRegistryLogin(ctx, r.ID)
}

// GetRegistryLogin returns one login.
func (s *Store) GetRegistryLogin(ctx context.Context, id string) (*RegistryLoginRecord, error) {
	return s.getRegistryLogin(ctx, "id", id)
}

// GetRegistryLoginFor returns the login of a registry (host and port, in
// lower case).
func (s *Store) GetRegistryLoginFor(ctx context.Context, registry string) (*RegistryLoginRecord, error) {
	return s.getRegistryLogin(ctx, "registry", registry)
}

func (s *Store) getRegistryLogin(ctx context.Context, column, value string) (*RegistryLoginRecord, error) {
	r, err := scanRegistryLogin(s.db.QueryRowContext(ctx,
		`SELECT `+registryLoginColumns+` FROM registry_login WHERE `+column+` = ?`, value))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get registry login", value, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get registry login", value, err)
	}
	lists, err := s.shareProjects(ctx, registryLoginShare, r.ID)
	if err != nil {
		return nil, wrapID("get registry login", value, err)
	}
	r.Projects = sharedWith(r.Scope, lists, r.ID)
	return r, nil
}

// ListRegistryLogins returns every login by registry.
func (s *Store) ListRegistryLogins(ctx context.Context) ([]RegistryLoginRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+registryLoginColumns+` FROM registry_login ORDER BY registry ASC`)
	if err != nil {
		return nil, wrap("list registry logins", err)
	}
	defer rows.Close()
	out := make([]RegistryLoginRecord, 0)
	for rows.Next() {
		r, err := scanRegistryLogin(rows)
		if err != nil {
			return nil, wrap("list registry logins", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list registry logins", err)
	}
	rows.Close()
	lists, err := s.shareProjects(ctx, registryLoginShare, "")
	if err != nil {
		return nil, wrap("list registry logins", err)
	}
	for i := range out {
		out[i].Projects = sharedWith(out[i].Scope, lists, out[i].ID)
	}
	return out, nil
}

// UpdateRegistryLogin replaces every mutable field, the projects it is
// shared with included. created_at is immutable.
func (s *Store) UpdateRegistryLogin(ctx context.Context, r RegistryLoginRecord) (*RegistryLoginRecord, error) {
	if r.ID == "" {
		return nil, errors.New("store: update registry login: id is required")
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = time.Now().UTC()
	}
	r.Scope = normalScope(r.Scope)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("update registry login", r.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE registry_login SET registry = ?, username = ?, password = ?, scope = ?, updated_at = ?
		WHERE id = ?`,
		r.Registry, r.Username, r.SealedPassword, string(r.Scope), toMillis(r.UpdatedAt), r.ID)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: update registry login %q: %w", r.Registry, ErrDuplicate)
		}
		return nil, wrapID("update registry login", r.ID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, wrapID("update registry login", r.ID, err)
	} else if n == 0 {
		return nil, wrapID("update registry login", r.ID, ErrNotFound)
	}
	if err := replaceShare(ctx, tx, registryLoginShare, r.ID, r.Scope, r.Projects); err != nil {
		return nil, wrapID("update registry login", r.ID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("update registry login", r.ID, err)
	}
	return s.GetRegistryLogin(ctx, r.ID)
}

// DeleteRegistryLogin removes a login and the projects it was shared with.
func (s *Store) DeleteRegistryLogin(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete registry login", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM registry_login_project WHERE registry_login_id = ?`, id); err != nil {
		return wrapID("delete registry login", id, err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM registry_login WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete registry login", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("delete registry login", id, err)
	} else if n == 0 {
		return wrapID("delete registry login", id, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete registry login", id, err)
	}
	return nil
}
