package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// SecretRecord is a secret as stored: the value stays sealed, and
// Secret.Value is ignored on write and empty on read.
//
// A shared secret (Shared) is stored with an empty project_id; its Scope and
// Projects say which projects it reaches. A personal secret (Personal) is
// stored the same way with its owner's id in owner_user_id. A project secret
// keeps scope 'all' and reads back with an empty Scope and no Projects.
//
// The project and shared lookups (ListSecrets, GetSecretByName,
// SharedSecretsFor) never return a personal secret; the Personal* ones
// return only those.
type SecretRecord struct {
	model.Secret
	SealedValue string
}

const secretColumns = `id, project_id, name, description, value, always_ask, scope, created_at, updated_at, owner_user_id`

// scanSecret reads one row. A shared secret's Projects is filled by the
// caller from secret_project.
func scanSecret(row rowScanner) (*SecretRecord, error) {
	var (
		s                SecretRecord
		ask              int
		scope            string
		created, updated int64
	)
	if err := row.Scan(&s.ID, &s.ProjectID, &s.Name, &s.Description, &s.SealedValue,
		&ask, &scope, &created, &updated, &s.OwnerUserID); err != nil {
		return nil, err
	}
	s.AlwaysAsk = ask != 0
	s.Personal = s.OwnerUserID != ""
	s.Shared = s.ProjectID == "" && !s.Personal
	if s.ProjectID == "" {
		s.Scope = normalScope(model.ShareScope(scope))
	}
	s.CreatedAt = fromMillis(created)
	s.UpdatedAt = fromMillis(updated)
	return &s, nil
}

// secretOwner checks that a record is exactly one of a project secret, a
// shared one and a personal one.
func secretOwner(op string, r SecretRecord) error {
	project := strings.TrimSpace(r.ProjectID) != ""
	owner := strings.TrimSpace(r.OwnerUserID) != ""
	switch {
	case r.Personal && (!owner || project || r.Shared):
		return fmt.Errorf("store: %s: a personal secret has an owner, and no project", op)
	case !r.Personal && owner:
		return fmt.Errorf("store: %s: only a personal secret has an owner", op)
	case r.Shared && project:
		return fmt.Errorf("store: %s: a shared secret has no project", op)
	case !r.Shared && !r.Personal && !project:
		return fmt.Errorf("store: %s: project is required", op)
	}
	return nil
}

// scoped reports a secret whose Scope and Projects say where it reaches: a
// shared or a personal one.
func (r SecretRecord) scoped() bool { return r.Shared || r.Personal }

// fillSecretProjects sets a shared or personal secret's Projects; a project
// secret's stays nil.
func (s *Store) fillSecretProjects(ctx context.Context, rows []SecretRecord) error {
	shared := false
	for _, r := range rows {
		shared = shared || r.scoped()
	}
	if !shared {
		return nil
	}
	id := ""
	if len(rows) == 1 {
		id = rows[0].ID
	}
	lists, err := s.shareProjects(ctx, secretShare, id)
	if err != nil {
		return err
	}
	for i := range rows {
		if rows[i].scoped() {
			rows[i].Projects = sharedWith(rows[i].Scope, lists, rows[i].ID)
		}
	}
	return nil
}

// CreateSecret stores a project secret, or a shared or personal one with the
// projects it reaches. A name taken in the project, among the shared
// secrets, or among the owner's personal secrets (ignoring case), is
// ErrDuplicate.
//
// With by it carries out that accepted action (writeAccepted).
func (s *Store) CreateSecret(ctx context.Context, r SecretRecord, by ...AcceptedAction) (*SecretRecord, error) {
	if err := secretOwner("create secret", r); err != nil {
		return nil, err
	}
	if r.scoped() {
		r.ProjectID = ""
		r.Scope = normalScope(r.Scope)
	} else {
		r.Scope, r.Projects = model.ShareAll, nil
	}
	if r.ID == "" {
		id, err := newID("sec")
		if err != nil {
			return nil, wrap("create secret", err)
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
	err := s.writeAccepted(ctx, by, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO secret (`+secretColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.ProjectID, r.Name, r.Description, r.SealedValue, boolInt(r.AlwaysAsk),
			string(r.Scope), toMillis(r.CreatedAt), toMillis(r.UpdatedAt), r.OwnerUserID); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("store: create secret %q: %w", r.Name, ErrDuplicate)
			}
			return wrapID("create secret", r.ID, err)
		}
		if r.scoped() {
			if err := replaceShare(ctx, tx, secretShare, r.ID, r.Scope, r.Projects); err != nil {
				return wrapID("create secret", r.ID, err)
			}
		}
		return nil
	})
	if errors.Is(err, ErrDuplicate) || errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, wrapID("create secret", r.ID, err)
	}
	return s.GetSecret(ctx, r.ID)
}

// GetSecret returns one secret.
func (s *Store) GetSecret(ctx context.Context, id string) (*SecretRecord, error) {
	r, err := scanSecret(s.db.QueryRowContext(ctx,
		`SELECT `+secretColumns+` FROM secret WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get secret", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get secret", id, err)
	}
	one := []SecretRecord{*r}
	if err := s.fillSecretProjects(ctx, one); err != nil {
		return nil, wrapID("get secret", id, err)
	}
	return &one[0], nil
}

// GetSecretByName returns a project's secret by name, ignoring case. An empty
// projectID looks among the shared secrets.
func (s *Store) GetSecretByName(ctx context.Context, projectID, name string) (*SecretRecord, error) {
	return s.secretByName(ctx, "", projectID, name)
}

// GetPersonalSecretByName returns one of owner's personal secrets by name,
// ignoring case.
func (s *Store) GetPersonalSecretByName(ctx context.Context, owner, name string) (*SecretRecord, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, wrapID("get secret", name, ErrNotFound)
	}
	return s.secretByName(ctx, owner, "", name)
}

func (s *Store) secretByName(ctx context.Context, owner, projectID, name string) (*SecretRecord, error) {
	r, err := scanSecret(s.db.QueryRowContext(ctx,
		`SELECT `+secretColumns+` FROM secret WHERE owner_user_id = ? AND project_id = ? AND name = ? COLLATE NOCASE`,
		owner, projectID, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get secret", name, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get secret", name, err)
	}
	one := []SecretRecord{*r}
	if err := s.fillSecretProjects(ctx, one); err != nil {
		return nil, wrapID("get secret", name, err)
	}
	return &one[0], nil
}

// ListSecrets returns a project's secrets by name. An empty projectID lists
// the shared secrets.
func (s *Store) ListSecrets(ctx context.Context, projectID string) ([]SecretRecord, error) {
	return s.listSecrets(ctx, `owner_user_id = '' AND project_id = ?`, projectID)
}

// AllSecrets returns every secret, personal ones included: for finding their
// values in a text, never for a list.
func (s *Store) AllSecrets(ctx context.Context) ([]SecretRecord, error) {
	return s.listSecrets(ctx, `1 = 1`)
}

// ListPersonalSecrets returns owner's personal secrets by name.
func (s *Store) ListPersonalSecrets(ctx context.Context, owner string) ([]SecretRecord, error) {
	if strings.TrimSpace(owner) == "" {
		return []SecretRecord{}, nil
	}
	return s.listSecrets(ctx, `owner_user_id = ?`, owner)
}

// PersonalSecretsFor returns every account's personal secrets that reach
// projectID: what a task of the project could hold, for masking its text.
func (s *Store) PersonalSecretsFor(ctx context.Context, projectID string) ([]SecretRecord, error) {
	all, err := s.listSecrets(ctx, `owner_user_id <> ''`)
	if err != nil {
		return nil, err
	}
	out := make([]SecretRecord, 0, len(all))
	for _, r := range all {
		if r.Scope.Reaches(r.Projects, projectID) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *Store) listSecrets(ctx context.Context, where string, args ...any) ([]SecretRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+secretColumns+` FROM secret WHERE `+where+` ORDER BY name COLLATE NOCASE ASC, id ASC`,
		args...)
	if err != nil {
		return nil, wrap("list secrets", err)
	}
	defer rows.Close()
	out := make([]SecretRecord, 0)
	for rows.Next() {
		r, err := scanSecret(rows)
		if err != nil {
			return nil, wrap("list secrets", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list secrets", err)
	}
	rows.Close()
	if err := s.fillSecretProjects(ctx, out); err != nil {
		return nil, wrap("list secrets", err)
	}
	return out, nil
}

// SharedSecretsFor returns the shared secrets that reach projectID, by name.
// A task filed under no project ("") is reached by those shared with all.
func (s *Store) SharedSecretsFor(ctx context.Context, projectID string) ([]SecretRecord, error) {
	all, err := s.ListSecrets(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]SecretRecord, 0, len(all))
	for _, r := range all {
		if r.Scope.Reaches(r.Projects, projectID) {
			out = append(out, r)
		}
	}
	return out, nil
}

// UpdateSecret replaces the mutable fields, and a shared or personal
// secret's scope and projects. project_id, owner_user_id and created_at are
// immutable.
//
// With by it carries out that accepted action (writeAccepted).
func (s *Store) UpdateSecret(ctx context.Context, r SecretRecord, by ...AcceptedAction) (*SecretRecord, error) {
	if r.ID == "" {
		return nil, errors.New("store: update secret: id is required")
	}
	if err := secretOwner("update secret", r); err != nil {
		return nil, err
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = time.Now().UTC()
	}
	if r.scoped() {
		r.Scope = normalScope(r.Scope)
	} else {
		r.Scope, r.Projects = model.ShareAll, nil
	}
	err := s.writeAccepted(ctx, by, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE secret SET name = ?, description = ?, value = ?, always_ask = ?, scope = ?, updated_at = ?
			WHERE id = ? AND project_id = ? AND owner_user_id = ?`,
			r.Name, r.Description, r.SealedValue, boolInt(r.AlwaysAsk), string(r.Scope),
			toMillis(r.UpdatedAt), r.ID, r.ProjectID, r.OwnerUserID)
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("store: update secret %q: %w", r.Name, ErrDuplicate)
			}
			return wrapID("update secret", r.ID, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return wrapID("update secret", r.ID, err)
		} else if n == 0 {
			return wrapID("update secret", r.ID, ErrNotFound)
		}
		if r.scoped() {
			if err := replaceShare(ctx, tx, secretShare, r.ID, r.Scope, r.Projects); err != nil {
				return wrapID("update secret", r.ID, err)
			}
		}
		return nil
	})
	if errors.Is(err, ErrDuplicate) || errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if err != nil {
		return nil, wrapID("update secret", r.ID, err)
	}
	return s.GetSecret(ctx, r.ID)
}

// DeleteSecret removes a secret and the projects it was shared with. Its
// consent requests are kept so a task's history still says what it asked
// for; pending and approved ones are closed as revoked.
func (s *Store) DeleteSecret(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete secret", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM secret_project WHERE secret_id = ?`, id); err != nil {
		return wrapID("delete secret", id, err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE secret_request SET status = ?, decided_at = ?
		WHERE secret_id = ? AND status IN (?, ?)`,
		string(model.SecretRequestRevoked), toMillis(time.Now().UTC()), id,
		string(model.SecretRequestPending), string(model.SecretRequestApproved)); err != nil {
		return wrapID("delete secret", id, err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM secret WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete secret", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("delete secret", id, err)
	} else if n == 0 {
		return wrapID("delete secret", id, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete secret", id, err)
	}
	return nil
}

// --- consent requests ------------------------------------------------------

const secretRequestColumns = `id, project_id, task_id, run_id, secret_id, secret_name,
	reason, status, created_at, decided_at`

func scanSecretRequest(row rowScanner) (*model.SecretRequest, error) {
	var (
		r       model.SecretRequest
		status  string
		created int64
		decided sql.NullInt64
	)
	if err := row.Scan(&r.ID, &r.ProjectID, &r.TaskID, &r.RunID, &r.SecretID, &r.SecretName,
		&r.Reason, &status, &created, &decided); err != nil {
		return nil, err
	}
	r.Status = model.SecretRequestStatus(status)
	r.CreatedAt = fromMillis(created)
	r.DecidedAt = timePtrFromNull(decided)
	return &r, nil
}

func (s *Store) querySecretRequests(ctx context.Context, op, where string, args ...any) ([]model.SecretRequest, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+secretRequestColumns+` FROM secret_request WHERE `+where+
			` ORDER BY created_at DESC, id DESC`, args...)
	if err != nil {
		return nil, wrap(op, err)
	}
	defer rows.Close()
	out := make([]model.SecretRequest, 0)
	for rows.Next() {
		r, err := scanSecretRequest(rows)
		if err != nil {
			return nil, wrap(op, err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap(op, err)
	}
	return out, nil
}

// CreateSecretRequest stores a pending consent request.
func (s *Store) CreateSecretRequest(ctx context.Context, r model.SecretRequest) (*model.SecretRequest, error) {
	if r.ID == "" {
		id, err := newID("srq")
		if err != nil {
			return nil, wrap("create secret request", err)
		}
		r.ID = id
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	if r.Status == "" {
		r.Status = model.SecretRequestPending
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO secret_request (`+secretRequestColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.ProjectID, r.TaskID, r.RunID, r.SecretID, r.SecretName, r.Reason,
		string(r.Status), toMillis(r.CreatedAt), millisPtr(r.DecidedAt)); err != nil {
		return nil, wrapID("create secret request", r.ID, err)
	}
	return s.GetSecretRequest(ctx, r.ID)
}

// GetSecretRequest returns one consent request.
func (s *Store) GetSecretRequest(ctx context.Context, id string) (*model.SecretRequest, error) {
	r, err := scanSecretRequest(s.db.QueryRowContext(ctx,
		`SELECT `+secretRequestColumns+` FROM secret_request WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get secret request", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get secret request", id, err)
	}
	return r, nil
}

// ListTaskSecretRequests returns a task's consent requests, newest first.
func (s *Store) ListTaskSecretRequests(ctx context.Context, taskID string) ([]model.SecretRequest, error) {
	return s.querySecretRequests(ctx, "list secret requests", `task_id = ?`, taskID)
}

// ListOpenSecretRequests returns a secret's pending and approved requests.
func (s *Store) ListOpenSecretRequests(ctx context.Context, secretID string) ([]model.SecretRequest, error) {
	return s.querySecretRequests(ctx, "list open secret requests", `secret_id = ? AND status IN (?, ?)`,
		secretID, string(model.SecretRequestPending), string(model.SecretRequestApproved))
}

// LatestSecretRequest returns the newest request of a task for a secret, or
// nil when it never asked. Newest is the row inserted last (rowid), not the
// newest created_at: the wall clock can step backwards between two requests
// (WSL2 time sync steps it back about 0.1 s every 30 s).
func (s *Store) LatestSecretRequest(ctx context.Context, taskID, secretID string) (*model.SecretRequest, error) {
	r, err := scanSecretRequest(s.db.QueryRowContext(ctx,
		`SELECT `+secretRequestColumns+` FROM secret_request
		 WHERE task_id = ? AND secret_id = ? ORDER BY rowid DESC LIMIT 1`,
		taskID, secretID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapID("latest secret request", taskID, err)
	}
	return r, nil
}

// DecideSecretRequest moves a request from one of the from states to status
// and stamps decided_at. It reports false when the request was not in any of
// them, so two decisions cannot both win.
func (s *Store) DecideSecretRequest(ctx context.Context, id string, status model.SecretRequestStatus, from ...model.SecretRequestStatus) (bool, error) {
	if len(from) == 0 {
		return false, errors.New("store: decide secret request: no source state")
	}
	marks := strings.TrimSuffix(strings.Repeat("?, ", len(from)), ", ")
	args := []any{string(status), toMillis(time.Now().UTC()), id}
	for _, f := range from {
		args = append(args, string(f))
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE secret_request SET status = ?, decided_at = ? WHERE id = ? AND status IN (`+marks+`)`,
		args...)
	if err != nil {
		return false, wrapID("decide secret request", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("decide secret request", id, err)
	}
	return n > 0, nil
}

// PendingSecretRequestCounts counts pending requests per task. With taskIDs
// it counts only those tasks.
func (s *Store) PendingSecretRequestCounts(ctx context.Context, taskIDs ...string) (map[string]int, error) {
	query := `SELECT task_id, COUNT(*) FROM secret_request WHERE status = ?`
	args := []any{string(model.SecretRequestPending)}
	if len(taskIDs) > 0 {
		query += ` AND task_id IN (` + strings.TrimSuffix(strings.Repeat("?, ", len(taskIDs)), ", ") + `)`
		for _, id := range taskIDs {
			args = append(args, id)
		}
	}
	query += ` GROUP BY task_id`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("count secret requests", err)
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, wrap("count secret requests", err)
		}
		out[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("count secret requests", err)
	}
	return out, nil
}
