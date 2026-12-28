package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Kinds of operator_session rows.
const (
	// OperatorSessionCookie is a browser signed in with the operator token.
	OperatorSessionCookie = "session"
	// OperatorLink is a one-time sign-in link of `delta-agent token url`.
	OperatorLink = "link"
	// OperatorFirstLink is the one-time link a start printed for the operator
	// token it made. The token was shown to nobody while the row exists.
	OperatorFirstLink = "first_link"
)

// OperatorSessionRecord is a browser's operator session, or a one-time link
// that is exchanged for one, as stored: by hash, with the operator token
// sealed under the session or code that is not stored.
type OperatorSessionRecord struct {
	TokenHash string
	Kind      string
	// OperatorSHA256 is the hex SHA-256 of the operator token it stands for.
	OperatorSHA256 string
	SealedToken    string
	UserAgent      string
	CreatedAt      time.Time
	ExpiresAt      time.Time
}

const operatorSessionColumns = `token_hash, kind, operator_sha256, sealed_token, user_agent, created_at, expires_at`

func scanOperatorSession(row rowScanner) (*OperatorSessionRecord, error) {
	var (
		r                OperatorSessionRecord
		created, expires int64
	)
	if err := row.Scan(&r.TokenHash, &r.Kind, &r.OperatorSHA256, &r.SealedToken, &r.UserAgent, &created, &expires); err != nil {
		return nil, err
	}
	r.CreatedAt, r.ExpiresAt = fromMillis(created), fromMillis(expires)
	return &r, nil
}

// CreateOperatorSession stores a session or link and drops the expired ones.
// An expired first link stays: it still says nobody has the operator token
// (OperatorTokenUnseen).
func (s *Store) CreateOperatorSession(ctx context.Context, r OperatorSessionRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap("create operator session", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := toMillis(time.Now().UTC())
	if _, err := tx.ExecContext(ctx, `DELETE FROM operator_session WHERE expires_at <= ? AND kind <> ?`, now, OperatorFirstLink); err != nil {
		return wrap("create operator session", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO operator_session (`+operatorSessionColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.TokenHash, r.Kind, r.OperatorSHA256, r.SealedToken, r.UserAgent, now, toMillis(r.ExpiresAt)); err != nil {
		return wrap("create operator session", err)
	}
	if err := tx.Commit(); err != nil {
		return wrap("create operator session", err)
	}
	return nil
}

// OperatorSession returns the live session with tokenHash for the operator
// token operatorSHA names; another one, a link, an expired or an unknown one
// is ErrNotFound.
func (s *Store) OperatorSession(ctx context.Context, tokenHash, operatorSHA string, now time.Time) (*OperatorSessionRecord, error) {
	r, err := scanOperatorSession(s.db.QueryRowContext(ctx, `
		SELECT `+operatorSessionColumns+` FROM operator_session
		WHERE token_hash = ? AND kind = ? AND operator_sha256 = ? AND expires_at > ?`,
		tokenHash, OperatorSessionCookie, operatorSHA, toMillis(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrap("operator session", ErrNotFound)
	}
	if err != nil {
		return nil, wrap("operator session", err)
	}
	return r, nil
}

// TakeOperatorLink removes the live link with tokenHash and returns it, so a
// link works once however many browsers open it at the same moment. The first
// link a start printed goes with any link used: somebody is signed in, so the
// next start must keep the token. unseen says it was still there beside
// another link, so nobody has the operator token.
func (s *Store) TakeOperatorLink(ctx context.Context, tokenHash, operatorSHA string, now time.Time) (r *OperatorSessionRecord, unseen bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, wrap("take operator link", err)
	}
	defer func() { _ = tx.Rollback() }()
	r, err = scanOperatorSession(tx.QueryRowContext(ctx, `
		DELETE FROM operator_session
		WHERE token_hash = ? AND kind IN (?, ?) AND operator_sha256 = ? AND expires_at > ?
		RETURNING `+operatorSessionColumns,
		tokenHash, OperatorLink, OperatorFirstLink, operatorSHA, toMillis(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, wrap("take operator link", ErrNotFound)
	}
	if err != nil {
		return nil, false, wrap("take operator link", err)
	}
	gone, err := tx.ExecContext(ctx, `DELETE FROM operator_session WHERE kind = ?`, OperatorFirstLink)
	if err != nil {
		return nil, false, wrap("take operator link", err)
	}
	firsts, err := gone.RowsAffected()
	if err != nil {
		return nil, false, wrap("take operator link", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, wrap("take operator link", err)
	}
	return r, firsts > 0, nil
}

// OperatorTokenUnseen reports whether the operator token operatorSHA names
// was made by a start whose sign-in link nobody used, expired or not: no one
// has the token, so another may take its place.
func (s *Store) OperatorTokenUnseen(ctx context.Context, operatorSHA string) (bool, error) {
	var first, sessions int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE kind = ?), COUNT(*) FILTER (WHERE kind = ?)
		FROM operator_session WHERE operator_sha256 = ?`,
		OperatorFirstLink, OperatorSessionCookie, operatorSHA).Scan(&first, &sessions)
	if err != nil {
		return false, wrap("operator token unseen", err)
	}
	return first > 0 && sessions == 0, nil
}

// DeleteOperatorSession ends one session by its token hash.
func (s *Store) DeleteOperatorSession(ctx context.Context, tokenHash string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM operator_session WHERE token_hash = ?`, tokenHash); err != nil {
		return wrap("delete operator session", err)
	}
	return nil
}

// DeleteOperatorSessions removes every session and link that does not stand
// for the operator token keepSHA names ("" keeps none): nothing opens them
// again.
func (s *Store) DeleteOperatorSessions(ctx context.Context, keepSHA string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM operator_session WHERE operator_sha256 <> ?`, keepSHA); err != nil {
		return wrap("delete operator sessions", err)
	}
	return nil
}
