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

// UserRecord is a user as stored: the password hash stays here and never
// reaches the API.
type UserRecord struct {
	model.User
	PasswordHash string
	// LimitProjects makes CreateUser give the account only User.Projects
	// rather than every project. Only CreateUser reads it, so a
	// record built without it keeps every project, as accounts did before;
	// reads report User.AllProjects.
	LimitProjects bool
}

const userColumns = `id, username, display_name, role, password_hash,
	disabled_at, last_seen_at, created_at, updated_at, all_projects, email, recovery_until, timezone`

// userColumnsOf is userColumns of the table aliased as alias.
func userColumnsOf(alias string) string {
	cols := strings.Split(userColumns, ",")
	for i, c := range cols {
		cols[i] = alias + "." + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}

// scanUser reads one app_user row, then any extra columns the query adds.
// Its project grants are a table of their own: the reads that return a user
// attach them (attachProjectGrants).
func scanUser(row rowScanner, extra ...any) (*UserRecord, error) {
	var (
		u                          UserRecord
		disabled, seen, recovering sql.NullInt64
		created, updated           int64
		allProjects                int
	)
	dest := append([]any{&u.ID, &u.Username, &u.DisplayName, &u.Role, &u.PasswordHash,
		&disabled, &seen, &created, &updated, &allProjects, &u.Email, &recovering, &u.Timezone}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	u.AllProjects = allProjects != 0
	u.HasPassword = u.PasswordHash != ""
	u.DisabledAt = timePtrFromNull(disabled)
	u.LastSeenAt = timePtrFromNull(seen)
	u.RecoveryUntil = timePtrFromNull(recovering)
	u.CreatedAt = fromMillis(created)
	u.UpdatedAt = fromMillis(updated)
	return &u, nil
}

// CountUsers returns how many user accounts exist, and how many of them are
// enabled admins. Delta Agent asks for a sign-in once the first exists.
func (s *Store) CountUsers(ctx context.Context) (total, admins int, err error) {
	err = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN role = 'admin' AND disabled_at IS NULL THEN 1 ELSE 0 END), 0)
		FROM app_user`).Scan(&total, &admins)
	if err != nil {
		return 0, 0, wrap("count users", err)
	}
	return total, admins, nil
}

// CreateUser stores a new user. A username already taken is ErrDuplicate.
func (s *Store) CreateUser(ctx context.Context, u UserRecord) (*UserRecord, error) {
	if u.ID == "" {
		id, err := newID("usr")
		if err != nil {
			return nil, wrap("create user", err)
		}
		u.ID = id
	}
	now := time.Now().UTC()
	if u.CreatedAt.IsZero() {
		u.CreatedAt = now
	}
	if u.UpdatedAt.IsZero() {
		u.UpdatedAt = u.CreatedAt
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("create user", u.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO app_user (`+userColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.Username, u.DisplayName, u.Role, u.PasswordHash,
		millisPtr(u.DisabledAt), millisPtr(u.LastSeenAt),
		toMillis(u.CreatedAt), toMillis(u.UpdatedAt), boolInt(!u.LimitProjects),
		u.Email, millisPtr(u.RecoveryUntil), u.Timezone); err != nil {
		if isUniqueViolation(err) {
			if u.Email != "" && strings.Contains(err.Error(), "email") {
				return nil, fmt.Errorf("store: create user %q: %w", u.Username, ErrDuplicateEmail)
			}
			return nil, fmt.Errorf("store: create user %q: %w", u.Username, ErrDuplicate)
		}
		return nil, wrapID("create user", u.ID, err)
	}
	if u.LimitProjects {
		if err := replaceProjectGrants(ctx, tx, u.ID, u.Projects, u.CreatedAt); err != nil {
			return nil, wrapID("create user", u.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("create user", u.ID, err)
	}
	return s.GetUser(ctx, u.ID)
}

// GetUser returns one user by id.
func (s *Store) GetUser(ctx context.Context, id string) (*UserRecord, error) {
	return s.getUser(ctx, "id", id)
}

// GetUserByUsername returns one user by (lower-case) username.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*UserRecord, error) {
	return s.getUser(ctx, "username", username)
}

// GetUserByEmail returns the user with this (lower-case) email. An empty
// email matches nobody.
func (s *Store) GetUserByEmail(ctx context.Context, email string) (*UserRecord, error) {
	if email == "" {
		return nil, wrap("get user", ErrNotFound)
	}
	return s.getUser(ctx, "email", email)
}

// ErrDuplicateEmail refuses an email another account already has.
var ErrDuplicateEmail = fmt.Errorf("%w email", ErrDuplicate)

func (s *Store) getUser(ctx context.Context, column, value string) (*UserRecord, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM app_user WHERE `+column+` = ?`, value))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get user", value, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get user", value, err)
	}
	if err := s.attachProjectGrants(ctx, u); err != nil {
		return nil, wrapID("get user", value, err)
	}
	return u, nil
}

// ListUsers returns every user by username.
func (s *Store) ListUsers(ctx context.Context) ([]UserRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userColumns+` FROM app_user ORDER BY username ASC`)
	if err != nil {
		return nil, wrap("list users", err)
	}
	defer rows.Close()
	out := make([]UserRecord, 0)
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, wrap("list users", err)
		}
		out = append(out, *u)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list users", err)
	}
	// Close before the grants query: the store has one connection.
	if err := rows.Close(); err != nil {
		return nil, wrap("list users", err)
	}
	grants, err := s.projectGrants(ctx, "")
	if err != nil {
		return nil, wrap("list users", err)
	}
	for i := range out {
		if !out[i].AllProjects {
			out[i].Projects = grants[out[i].ID]
		}
	}
	return out, nil
}

// UserChange is one update of a user. A nil field stays as it is.
type UserChange struct {
	DisplayName  *string
	Email        *string
	Role         *string
	PasswordHash *string
	// Timezone is the account's own IANA zone; "" follows the browser.
	Timezone *string
	// RecoveryUntil opens a recovery window ending then; ClearRecovery
	// closes one. Neither leaves it as it is.
	RecoveryUntil *time.Time
	ClearRecovery bool
	// Disabled switches the account off (true) or on (false). Switching it
	// off, or changing its password, ends its sessions in the same
	// transaction; switching it off also revokes nothing else: its personal
	// tokens stop working while it is off and work again if it comes back.
	Disabled *bool
	// AllProjects gives the account every project (true) or only its
	// grants (false). Setting it true drops the grants.
	AllProjects *bool
	// Projects replaces the account's grants; it is kept only while the
	// account does not have every project.
	Projects *[]model.ProjectGrant
}

// UpdateUser applies ch to user id. A change that would leave no enabled
// admin is refused with ErrLastAdmin, checked in the same transaction as
// the write, so two admins demoting each other cannot both succeed.
func (s *Store) UpdateUser(ctx context.Context, id string, ch UserChange) (*UserRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("update user", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM app_user WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("update user", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("update user", id, err)
	}
	next := *cur
	now := time.Now().UTC()
	if ch.DisplayName != nil {
		next.DisplayName = *ch.DisplayName
	}
	if ch.Role != nil {
		next.Role = *ch.Role
	}
	if ch.PasswordHash != nil {
		next.PasswordHash = *ch.PasswordHash
	}
	if ch.Email != nil {
		next.Email = *ch.Email
	}
	if ch.Timezone != nil {
		next.Timezone = *ch.Timezone
	}
	switch {
	case ch.RecoveryUntil != nil:
		at := *ch.RecoveryUntil
		next.RecoveryUntil = &at
	case ch.ClearRecovery:
		next.RecoveryUntil = nil
	}
	if ch.Disabled != nil {
		switch {
		case *ch.Disabled && next.DisabledAt == nil:
			next.DisabledAt = &now
		case !*ch.Disabled:
			next.DisabledAt = nil
		}
	}
	wasAdmin := cur.Role == "admin" && cur.DisabledAt == nil
	isAdmin := next.Role == "admin" && next.DisabledAt == nil
	if wasAdmin && !isAdmin {
		if err := ensureAnotherAdmin(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	if ch.AllProjects != nil {
		next.AllProjects = *ch.AllProjects
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE app_user SET display_name = ?, role = ?, password_hash = ?, disabled_at = ?, updated_at = ?,
		       all_projects = ?, email = ?, recovery_until = ?, timezone = ?
		WHERE id = ?`,
		next.DisplayName, next.Role, next.PasswordHash, millisPtr(next.DisabledAt), toMillis(now),
		boolInt(next.AllProjects), next.Email, millisPtr(next.RecoveryUntil), next.Timezone, id); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: update user %q: %w", id, ErrDuplicateEmail)
		}
		return nil, wrapID("update user", id, err)
	}
	switch {
	case next.AllProjects:
		// Every project: grants would only mislead once it is taken away.
		if _, err := tx.ExecContext(ctx, `DELETE FROM project_member WHERE user_id = ?`, id); err != nil {
			return nil, wrapID("update user", id, err)
		}
	case ch.Projects != nil:
		if err := replaceProjectGrants(ctx, tx, id, *ch.Projects, now); err != nil {
			return nil, wrapID("update user", id, err)
		}
	}
	// A grant never outranks the account: a viewer account is a viewer in
	// every project it reaches.
	if next.Role == "viewer" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE project_member SET role = 'viewer', updated_at = ? WHERE user_id = ? AND role <> 'viewer'`,
			toMillis(now), id); err != nil {
			return nil, wrapID("update user", id, err)
		}
	}
	if (ch.Disabled != nil && *ch.Disabled) || ch.PasswordHash != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_session WHERE user_id = ?`, id); err != nil {
			return nil, wrapID("update user", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("update user", id, err)
	}
	return s.GetUser(ctx, id)
}

// ErrLastAdmin refuses a change that would leave no enabled admin: nobody
// could then manage users or settings without the CLI.
var ErrLastAdmin = errors.New("the last admin")

func ensureAnotherAdmin(ctx context.Context, tx *sql.Tx, id string) error {
	var n int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM app_user WHERE role = 'admin' AND disabled_at IS NULL AND id <> ?`, id).Scan(&n); err != nil {
		return wrapID("check admins", id, err)
	}
	if n == 0 {
		return fmt.Errorf("store: user %q: %w", id, ErrLastAdmin)
	}
	return nil
}

// DeleteUser removes a user with their sessions, tokens, personal secrets,
// push devices, notification preferences and watches, and erases their
// private Agent threads (as DeleteThread does: zeroed in the database file,
// the write-ahead log emptied). Their name stays on the timeline events they
// caused. The last enabled admin is refused with ErrLastAdmin.
func (s *Store) DeleteUser(ctx context.Context, id string) error {
	var rowsErr error
	err := s.erase(ctx, func(tx *sql.Tx) error {
		rowsErr = deleteUserRows(ctx, tx, id)
		return rowsErr
	})
	if err != nil && rowsErr == nil {
		// The connection, the transaction or its commit.
		return wrapID("delete user", id, err)
	}
	return err
}

func deleteUserRows(ctx context.Context, tx *sql.Tx, id string) error {
	cur, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM app_user WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return wrapID("delete user", id, ErrNotFound)
	}
	if err != nil {
		return wrapID("delete user", id, err)
	}
	if cur.Role == "admin" && cur.DisabledAt == nil {
		if err := ensureAnotherAdmin(ctx, tx, id); err != nil {
			return err
		}
	}
	// Other people's threads with its agents stay; its own threads and its
	// agents go by cascade.
	if _, err := keepThreadsOfOthers(ctx, tx, `owner_user_id = ?`, id); err != nil {
		return wrapID("delete user", id, err)
	}
	// So do the notes others have with those agents. The account's own go by
	// cascade, with the threads they were made in.
	if _, err := removeNotes(ctx, tx, `agent_id IN (SELECT id FROM thread_agent WHERE owner_user_id = ?)`, id); err != nil {
		return wrapID("delete user", id, err)
	}
	// The account's personal secrets go with it: nobody else may
	// read them. Their consent requests are kept, closed, as DeleteSecret
	// keeps a deleted secret's.
	if _, err := tx.ExecContext(ctx, `
		UPDATE secret_request SET status = ?, decided_at = ?
		WHERE secret_id IN (SELECT id FROM secret WHERE owner_user_id = ?) AND status IN (?, ?)`,
		string(model.SecretRequestRevoked), toMillis(time.Now().UTC()), id,
		string(model.SecretRequestPending), string(model.SecretRequestApproved)); err != nil {
		return wrapID("delete user", id, err)
	}
	for _, q := range []string{
		`DELETE FROM secret_project WHERE secret_id IN (SELECT id FROM secret WHERE owner_user_id = ?)`,
		`DELETE FROM secret WHERE owner_user_id = ?`,
		`DELETE FROM user_session WHERE user_id = ?`,
		`DELETE FROM user_token WHERE user_id = ?`,
		// Its passkeys and single sign-on identities.
		`DELETE FROM user_passkey WHERE user_id = ?`,
		`DELETE FROM user_identity WHERE user_id = ?`,
		// Their notifications go too: their devices and what was
		// held for them, their preferences and their watches.
		`DELETE FROM notification_hold WHERE channel IN (SELECT id FROM push_device WHERE user_id = ?)`,
		`DELETE FROM push_device WHERE user_id = ?`,
		`DELETE FROM notify_pref WHERE user_id = ?`,
		`DELETE FROM task_watch WHERE user_id = ?`,
		`DELETE FROM notification_read WHERE user_id = ?`,
		// And the projects they were granted.
		`DELETE FROM project_member WHERE user_id = ?`,
		`DELETE FROM app_user WHERE id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return wrapID("delete user", id, err)
		}
	}
	return nil
}

// TouchUser records that the user was seen now.
func (s *Store) TouchUser(ctx context.Context, id string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE app_user SET last_seen_at = ? WHERE id = ?`, toMillis(at), id); err != nil {
		return wrapID("touch user", id, err)
	}
	return nil
}

// sessionIDLength is how much of a session's token hash names it.
const sessionIDLength = 12

// CreateSession stores a sign-in session by its token hash; method is how
// it signed in (model.SignIn*).
func (s *Store) CreateSession(ctx context.Context, userID, tokenHash, userAgent, method string, expires time.Time) error {
	now := time.Now().UTC()
	if method == "" {
		method = model.SignInPassword
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO user_session (token_hash, user_id, user_agent, method, created_at, last_seen_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tokenHash, userID, userAgent, method, toMillis(now), toMillis(now), toMillis(expires)); err != nil {
		return wrapID("create session", userID, err)
	}
	return nil
}

// SessionUser returns the user a live session belongs to, and when the
// session was last seen. An unknown or expired session is ErrNotFound; a
// disabled user's sessions are deleted when the account is switched off.
func (s *Store) SessionUser(ctx context.Context, tokenHash string, now time.Time) (*UserRecord, time.Time, error) {
	var seen int64
	row := s.db.QueryRowContext(ctx, `
		SELECT `+userColumnsOf("u")+`, s.last_seen_at
		FROM user_session s JOIN app_user u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, tokenHash, toMillis(now))
	u, err := scanUser(row, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, wrap("session user", ErrNotFound)
	}
	if err != nil {
		return nil, time.Time{}, wrap("session user", err)
	}
	if err := s.attachProjectGrants(ctx, u); err != nil {
		return nil, time.Time{}, wrap("session user", err)
	}
	return u, fromMillis(seen), nil
}

// TouchSession records that a session was used now, and the user with it.
func (s *Store) TouchSession(ctx context.Context, tokenHash, userID string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("touch session", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE user_session SET last_seen_at = ? WHERE token_hash = ?`, toMillis(at), tokenHash); err != nil {
		return wrap("touch session", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE app_user SET last_seen_at = ? WHERE id = ?`, toMillis(at), userID); err != nil {
		return wrap("touch session", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("touch session", err)
	}
	return nil
}

// DeleteSession ends one session by its token hash.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM user_session WHERE token_hash = ?`, tokenHash); err != nil {
		return wrap("delete session", err)
	}
	return nil
}

// ListSessions returns a user's live sessions, newest first. Each is named by
// the first characters of its token hash, which is not a credential.
func (s *Store) ListSessions(ctx context.Context, userID string, now time.Time) ([]model.UserSession, []string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT token_hash, user_agent, method, created_at, last_seen_at, expires_at FROM user_session
		WHERE user_id = ? AND expires_at > ? ORDER BY last_seen_at DESC`, userID, toMillis(now))
	if err != nil {
		return nil, nil, wrapID("list sessions", userID, err)
	}
	defer rows.Close()
	out := make([]model.UserSession, 0)
	hashes := make([]string, 0)
	for rows.Next() {
		var (
			hash                   string
			ss                     model.UserSession
			created, seen, expires int64
		)
		if err := rows.Scan(&hash, &ss.UserAgent, &ss.Method, &created, &seen, &expires); err != nil {
			return nil, nil, wrapID("list sessions", userID, err)
		}
		ss.ID = hash[:min(sessionIDLength, len(hash))]
		ss.CreatedAt, ss.LastSeenAt, ss.ExpiresAt = fromMillis(created), fromMillis(seen), fromMillis(expires)
		out = append(out, ss)
		hashes = append(hashes, hash)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, wrapID("list sessions", userID, err)
	}
	return out, hashes, nil
}

// DeleteUserSessions ends a user's sessions, all but keepHash when it is
// set, and returns how many ended.
func (s *Store) DeleteUserSessions(ctx context.Context, userID, keepHash string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM user_session WHERE user_id = ? AND token_hash <> ?`, userID, keepHash)
	if err != nil {
		return 0, wrapID("delete sessions", userID, err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteSessionByID ends one of a user's sessions by its short id.
func (s *Store) DeleteSessionByID(ctx context.Context, userID, id string) error {
	if len(id) != sessionIDLength {
		return wrapID("delete session", id, ErrNotFound)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM user_session WHERE user_id = ? AND substr(token_hash, 1, ?) = ?`,
		userID, sessionIDLength, id)
	if err != nil {
		return wrapID("delete session", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wrapID("delete session", id, ErrNotFound)
	}
	return nil
}

// PruneSessions deletes expired sessions and returns how many went.
func (s *Store) PruneSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM user_session WHERE expires_at <= ?`, toMillis(now))
	if err != nil {
		return 0, wrap("prune sessions", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

const userTokenColumns = `id, user_id, name, prefix, created_at, last_used_at, expires_at`

func scanUserToken(row rowScanner) (*model.UserToken, error) {
	var (
		t             model.UserToken
		created       int64
		used, expires sql.NullInt64
	)
	if err := row.Scan(&t.ID, &t.UserID, &t.Name, &t.Prefix, &created, &used, &expires); err != nil {
		return nil, err
	}
	t.CreatedAt = fromMillis(created)
	t.LastUsedAt = timePtrFromNull(used)
	t.ExpiresAt = timePtrFromNull(expires)
	return &t, nil
}

// CreateUserToken stores a personal API token by its hash.
func (s *Store) CreateUserToken(ctx context.Context, t model.UserToken, tokenHash string) (*model.UserToken, error) {
	if t.ID == "" {
		id, err := newID("utk")
		if err != nil {
			return nil, wrap("create user token", err)
		}
		t.ID = id
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO user_token (id, user_id, name, prefix, token_hash, created_at, last_used_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?)`,
		t.ID, t.UserID, t.Name, t.Prefix, tokenHash, toMillis(t.CreatedAt), millisPtr(t.ExpiresAt)); err != nil {
		return nil, wrapID("create user token", t.ID, err)
	}
	return &t, nil
}

// ListUserTokens returns a user's personal API tokens, newest first.
func (s *Store) ListUserTokens(ctx context.Context, userID string) ([]model.UserToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+userTokenColumns+` FROM user_token
		WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, wrapID("list user tokens", userID, err)
	}
	defer rows.Close()
	out := make([]model.UserToken, 0)
	for rows.Next() {
		t, err := scanUserToken(rows)
		if err != nil {
			return nil, wrapID("list user tokens", userID, err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list user tokens", userID, err)
	}
	return out, nil
}

// TokenUser returns the user a live personal API token belongs to, with the
// token. An unknown or expired token is ErrNotFound.
func (s *Store) TokenUser(ctx context.Context, tokenHash string, now time.Time) (*UserRecord, *model.UserToken, error) {
	t, err := scanUserToken(s.db.QueryRowContext(ctx, `SELECT `+userTokenColumns+` FROM user_token
		WHERE token_hash = ? AND (expires_at IS NULL OR expires_at > ?)`, tokenHash, toMillis(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, wrap("token user", ErrNotFound)
	}
	if err != nil {
		return nil, nil, wrap("token user", err)
	}
	u, err := s.GetUser(ctx, t.UserID)
	if err != nil {
		return nil, nil, err
	}
	return u, t, nil
}

// TouchUserToken records that a token was used now, and its user with it.
func (s *Store) TouchUserToken(ctx context.Context, id, userID string, at time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("touch user token", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE user_token SET last_used_at = ? WHERE id = ?`, toMillis(at), id); err != nil {
		return wrap("touch user token", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE app_user SET last_seen_at = ? WHERE id = ?`, toMillis(at), userID); err != nil {
		return wrap("touch user token", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("touch user token", err)
	}
	return nil
}

// DeleteUserToken revokes one of a user's tokens.
func (s *Store) DeleteUserToken(ctx context.Context, userID, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM user_token WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return wrapID("delete user token", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return wrapID("delete user token", id, ErrNotFound)
	}
	return nil
}
