package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// AgentLoginRecord is a sign-in Delta Agent holds for one agent account, as
// stored: the credential stays sealed here, and the store never sees it in
// plain text.
type AgentLoginRecord struct {
	Kind string
	// Account is "default" or a Claude account id for Claude, and "" for
	// the agents that have one account.
	Account   string
	Method    string
	Sealed    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

const agentLoginColumns = `agent_kind, account, method, secret, created_at, updated_at`

func scanAgentLogin(row rowScanner) (*AgentLoginRecord, error) {
	var (
		r                AgentLoginRecord
		created, updated int64
	)
	if err := row.Scan(&r.Kind, &r.Account, &r.Method, &r.Sealed, &created, &updated); err != nil {
		return nil, err
	}
	r.CreatedAt = fromMillis(created)
	r.UpdatedAt = fromMillis(updated)
	return &r, nil
}

// ListAgentLogins returns every held sign-in by agent and account.
func (s *Store) ListAgentLogins(ctx context.Context) ([]AgentLoginRecord, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+agentLoginColumns+` FROM agent_login ORDER BY agent_kind, account`)
	if err != nil {
		return nil, wrap("list agent logins", err)
	}
	defer rows.Close()
	out := make([]AgentLoginRecord, 0)
	for rows.Next() {
		r, err := scanAgentLogin(rows)
		if err != nil {
			return nil, wrap("list agent logins", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list agent logins", err)
	}
	return out, nil
}

// GetAgentLogin returns the sign-in held for one account, or ErrNotFound.
func (s *Store) GetAgentLogin(ctx context.Context, kind, account string) (*AgentLoginRecord, error) {
	r, err := scanAgentLogin(s.db.QueryRowContext(ctx,
		`SELECT `+agentLoginColumns+` FROM agent_login WHERE agent_kind = ? AND account = ?`, kind, account))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get agent login", kind+":"+account, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get agent login", kind+":"+account, err)
	}
	return r, nil
}

// SetAgentLogin stores an account's sign-in, replacing the one it held.
// created_at is kept on a replacement. The caller validates the kind, the
// account and the method, and seals the credential.
func (s *Store) SetAgentLogin(ctx context.Context, r AgentLoginRecord) (*AgentLoginRecord, error) {
	if r.Kind == "" || r.Method == "" || r.Sealed == "" {
		return nil, errors.New("store: set agent login: kind, method and the sealed credential are required")
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = time.Now().UTC()
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = r.UpdatedAt
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_login (`+agentLoginColumns+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_kind, account) DO UPDATE SET
		  method = excluded.method, secret = excluded.secret, updated_at = excluded.updated_at`,
		r.Kind, r.Account, r.Method, r.Sealed, toMillis(r.CreatedAt), toMillis(r.UpdatedAt))
	if err != nil {
		return nil, wrapID("set agent login", r.Kind+":"+r.Account, err)
	}
	return s.GetAgentLogin(ctx, r.Kind, r.Account)
}

// DeleteAgentLogin removes the sign-in held for one account, or answers
// ErrNotFound when it held none.
func (s *Store) DeleteAgentLogin(ctx context.Context, kind, account string) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM agent_login WHERE agent_kind = ? AND account = ?`, kind, account)
	if err != nil {
		return wrapID("delete agent login", kind+":"+account, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("delete agent login", kind+":"+account, err)
	} else if n == 0 {
		return wrapID("delete agent login", kind+":"+account, ErrNotFound)
	}
	return nil
}
