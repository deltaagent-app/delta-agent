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

// Passkeys, single sign-on identities and the sealed sign-in secrets
// (migration 0071).

// PasskeyRecord is a passkey as stored: the credential id and COSE public
// key (base64url) and the counter stay here; the API sees model.Passkey.
type PasskeyRecord struct {
	model.Passkey
	UserID       string
	CredentialID string
	PublicKey    string
	Algorithm    int64
	SignCount    uint32
	Transports   []string
}

const passkeyColumns = `id, user_id, credential_id, public_key, algorithm, sign_count, rp_id, name,
	transports, discoverable, backed_up, created_at, last_used_at`

func scanPasskey(row rowScanner) (*PasskeyRecord, error) {
	var (
		p                      PasskeyRecord
		transports             string
		discoverable, backedUp int
		created                int64
		used                   sql.NullInt64
		signCount              int64
	)
	if err := row.Scan(&p.ID, &p.UserID, &p.CredentialID, &p.PublicKey, &p.Algorithm, &signCount,
		&p.RPID, &p.Name, &transports, &discoverable, &backedUp, &created, &used); err != nil {
		return nil, err
	}
	p.SignCount = uint32(signCount)
	if transports != "" {
		p.Transports = strings.Split(transports, ",")
	}
	p.Discoverable, p.BackedUp = discoverable != 0, backedUp != 0
	p.CreatedAt = fromMillis(created)
	p.LastUsedAt = timePtrFromNull(used)
	return &p, nil
}

// CreatePasskey stores a new passkey. A credential id already registered
// (to anyone) is ErrDuplicate.
func (s *Store) CreatePasskey(ctx context.Context, p PasskeyRecord) (*PasskeyRecord, error) {
	if p.ID == "" {
		id, err := newID("pk")
		if err != nil {
			return nil, wrap("create passkey", err)
		}
		p.ID = id
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO user_passkey (`+passkeyColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
		p.ID, p.UserID, p.CredentialID, p.PublicKey, p.Algorithm, int64(p.SignCount), p.RPID, p.Name,
		strings.Join(p.Transports, ","), boolInt(p.Discoverable), boolInt(p.BackedUp), toMillis(p.CreatedAt)); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: create passkey: %w", ErrDuplicate)
		}
		return nil, wrapID("create passkey", p.ID, err)
	}
	return &p, nil
}

// ListPasskeys returns a user's passkeys, oldest first.
func (s *Store) ListPasskeys(ctx context.Context, userID string) ([]PasskeyRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+passkeyColumns+` FROM user_passkey
		WHERE user_id = ? ORDER BY created_at ASC, id ASC`, userID)
	if err != nil {
		return nil, wrapID("list passkeys", userID, err)
	}
	defer rows.Close()
	out := make([]PasskeyRecord, 0)
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, wrapID("list passkeys", userID, err)
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list passkeys", userID, err)
	}
	return out, nil
}

// GetPasskeyByCredential returns the passkey with this credential id
// (base64url), whoever holds it.
func (s *Store) GetPasskeyByCredential(ctx context.Context, credentialID string) (*PasskeyRecord, error) {
	p, err := scanPasskey(s.db.QueryRowContext(ctx,
		`SELECT `+passkeyColumns+` FROM user_passkey WHERE credential_id = ?`, credentialID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrap("get passkey", ErrNotFound)
	}
	if err != nil {
		return nil, wrap("get passkey", err)
	}
	return p, nil
}

// UsePasskey records a sign-in with a passkey: its new counter and backup
// state, and when.
func (s *Store) UsePasskey(ctx context.Context, id string, signCount uint32, backedUp bool, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE user_passkey SET sign_count = ?, backed_up = ?, last_used_at = ? WHERE id = ?`,
		int64(signCount), boolInt(backedUp), toMillis(at), id); err != nil {
		return wrapID("use passkey", id, err)
	}
	return nil
}

// RenamePasskey changes the name of one of a user's passkeys.
func (s *Store) RenamePasskey(ctx context.Context, userID, id, name string) (*PasskeyRecord, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE user_passkey SET name = ? WHERE id = ? AND user_id = ?`, name, id, userID)
	if err != nil {
		return nil, wrapID("rename passkey", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, wrapID("rename passkey", id, ErrNotFound)
	}
	p, err := scanPasskey(s.db.QueryRowContext(ctx, `SELECT `+passkeyColumns+` FROM user_passkey WHERE id = ?`, id))
	if err != nil {
		return nil, wrapID("rename passkey", id, err)
	}
	return p, nil
}

// ErrLastSignIn refuses removing the last way an account signs in.
var ErrLastSignIn = errors.New("the last way to sign in")

// signInMethodsTx counts what else signs userID in: a password, passkeys
// and identities.
func signInMethodsTx(ctx context.Context, tx *sql.Tx, userID string) (password bool, passkeys, identities int, err error) {
	var hash string
	if err = tx.QueryRowContext(ctx, `SELECT password_hash FROM app_user WHERE id = ?`, userID).Scan(&hash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = ErrNotFound
		}
		return
	}
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_passkey WHERE user_id = ?`, userID).Scan(&passkeys); err != nil {
		return
	}
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM user_identity WHERE user_id = ?`, userID).Scan(&identities)
	return hash != "", passkeys, identities, err
}

// DeletePasskey removes one of a user's passkeys. Removing the last way the
// account signs in is ErrLastSignIn, checked in the same transaction.
func (s *Store) DeletePasskey(ctx context.Context, userID, id string) (*PasskeyRecord, error) {
	return deleteSignIn(s, ctx, "passkey", userID, id,
		`SELECT `+passkeyColumns+` FROM user_passkey WHERE id = ? AND user_id = ?`, scanPasskey,
		`DELETE FROM user_passkey WHERE id = ?`)
}

func deleteSignIn[T any](s *Store, ctx context.Context, what, userID, id, query string,
	scan func(rowScanner) (*T, error), del string,
) (*T, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("delete "+what, id, err)
	}
	defer func() { _ = tx.Rollback() }()
	row, err := scan(tx.QueryRowContext(ctx, query, id, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("delete "+what, id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("delete "+what, id, err)
	}
	password, passkeys, identities, err := signInMethodsTx(ctx, tx, userID)
	if err != nil {
		return nil, wrapID("delete "+what, id, err)
	}
	if !password && passkeys+identities <= 1 {
		return nil, fmt.Errorf("store: delete %s %q: %w", what, id, ErrLastSignIn)
	}
	if _, err := tx.ExecContext(ctx, del, id); err != nil {
		return nil, wrapID("delete "+what, id, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("delete "+what, id, err)
	}
	return row, nil
}

// IdentityRecord is a single sign-on identity as stored.
type IdentityRecord struct {
	model.UserIdentity
	UserID  string
	Subject string
}

const identityColumns = `id, user_id, issuer, subject, email, created_at, last_used_at`

func scanIdentity(row rowScanner) (*IdentityRecord, error) {
	var (
		r       IdentityRecord
		created int64
		used    sql.NullInt64
	)
	if err := row.Scan(&r.ID, &r.UserID, &r.Issuer, &r.Subject, &r.Email, &created, &used); err != nil {
		return nil, err
	}
	r.CreatedAt = fromMillis(created)
	r.LastUsedAt = timePtrFromNull(used)
	return &r, nil
}

// CreateIdentity links an identity to a user. An identity already linked
// (to anyone) is ErrDuplicate.
func (s *Store) CreateIdentity(ctx context.Context, r IdentityRecord) (*IdentityRecord, error) {
	if r.ID == "" {
		id, err := newID("idn")
		if err != nil {
			return nil, wrap("create identity", err)
		}
		r.ID = id
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO user_identity (`+identityColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.UserID, r.Issuer, r.Subject, r.Email, toMillis(r.CreatedAt), millisPtr(r.LastUsedAt)); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("store: create identity: %w", ErrDuplicate)
		}
		return nil, wrapID("create identity", r.ID, err)
	}
	return &r, nil
}

// GetIdentity returns the identity with this issuer and subject.
func (s *Store) GetIdentity(ctx context.Context, issuer, subject string) (*IdentityRecord, error) {
	r, err := scanIdentity(s.db.QueryRowContext(ctx,
		`SELECT `+identityColumns+` FROM user_identity WHERE issuer = ? AND subject = ?`, issuer, subject))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrap("get identity", ErrNotFound)
	}
	if err != nil {
		return nil, wrap("get identity", err)
	}
	return r, nil
}

// UseIdentity records a sign-in through an identity, with the email the
// provider named this time.
func (s *Store) UseIdentity(ctx context.Context, id, email string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE user_identity SET email = ?, last_used_at = ? WHERE id = ?`,
		email, toMillis(at), id); err != nil {
		return wrapID("use identity", id, err)
	}
	return nil
}

// ListIdentities returns a user's identities, oldest first.
func (s *Store) ListIdentities(ctx context.Context, userID string) ([]IdentityRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+identityColumns+` FROM user_identity
		WHERE user_id = ? ORDER BY created_at ASC, id ASC`, userID)
	if err != nil {
		return nil, wrapID("list identities", userID, err)
	}
	defer rows.Close()
	out := make([]IdentityRecord, 0)
	for rows.Next() {
		r, err := scanIdentity(rows)
		if err != nil {
			return nil, wrapID("list identities", userID, err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list identities", userID, err)
	}
	return out, nil
}

// DeleteIdentity unlinks one of a user's identities; the last way the
// account signs in is ErrLastSignIn.
func (s *Store) DeleteIdentity(ctx context.Context, userID, id string) (*IdentityRecord, error) {
	return deleteSignIn(s, ctx, "identity", userID, id,
		`SELECT `+identityColumns+` FROM user_identity WHERE id = ? AND user_id = ?`, scanIdentity,
		`DELETE FROM user_identity WHERE id = ?`)
}

// SignInCounts is how many passkeys and identities each account has.
type SignInCounts struct {
	Passkeys   int
	Identities int
}

// CountSignIns returns the passkeys and identities of every account that
// has any, or of userID alone when it is set.
func (s *Store) CountSignIns(ctx context.Context, userID string) (map[string]SignInCounts, error) {
	out := make(map[string]SignInCounts)
	for _, q := range []struct {
		table string
		set   func(c *SignInCounts, n int)
	}{
		{"user_passkey", func(c *SignInCounts, n int) { c.Passkeys = n }},
		{"user_identity", func(c *SignInCounts, n int) { c.Identities = n }},
	} {
		where, args := "", []any{}
		if userID != "" {
			where, args = " WHERE user_id = ?", append(args, userID)
		}
		rows, err := s.db.QueryContext(ctx, `SELECT user_id, COUNT(*) FROM `+q.table+where+` GROUP BY user_id`, args...)
		if err != nil {
			return nil, wrap("count sign-ins", err)
		}
		for rows.Next() {
			var (
				id string
				n  int
			)
			if err := rows.Scan(&id, &n); err != nil {
				rows.Close()
				return nil, wrap("count sign-ins", err)
			}
			c := out[id]
			q.set(&c, n)
			out[id] = c
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, wrap("count sign-ins", err)
		}
	}
	return out, nil
}

// AuthSecret is a sealed sign-in credential Delta Agent keeps for itself.
type AuthSecret struct {
	Name      string
	Sealed    string
	UpdatedAt time.Time
}

// GetAuthSecret returns the sealed secret of this name, or ErrNotFound.
func (s *Store) GetAuthSecret(ctx context.Context, name string) (*AuthSecret, error) {
	var (
		a  AuthSecret
		at int64
	)
	err := s.db.QueryRowContext(ctx, `SELECT name, secret, updated_at FROM auth_secret WHERE name = ?`, name).
		Scan(&a.Name, &a.Sealed, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get auth secret", name, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get auth secret", name, err)
	}
	a.UpdatedAt = fromMillis(at)
	return &a, nil
}

// SetAuthSecret stores a sealed secret, replacing the one of that name.
func (s *Store) SetAuthSecret(ctx context.Context, name, sealed string) error {
	if name == "" || sealed == "" {
		return errors.New("store: set auth secret: name and the sealed value are required")
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO auth_secret (name, secret, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET secret = excluded.secret, updated_at = excluded.updated_at`,
		name, sealed, toMillis(time.Now().UTC())); err != nil {
		return wrapID("set auth secret", name, err)
	}
	return nil
}

// DeleteAuthSecret removes a secret; a missing one is not an error.
func (s *Store) DeleteAuthSecret(ctx context.Context, name string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_secret WHERE name = ?`, name); err != nil {
		return wrapID("delete auth secret", name, err)
	}
	return nil
}
