package store

import (
	"context"
	"database/sql"
	"time"
)

// ClaudeTokenRetirement is when the token from `claude setup-token` held for
// one Claude account is deleted, or was.
type ClaudeTokenRetirement struct {
	// Account is "default" or a Claude account id.
	Account   string
	RetiresAt time.Time
	// RemovedAt is when Delta Agent deleted the token, zero while it holds it.
	RemovedAt time.Time
}

// claudeTokenRows selects the held tokens from `claude setup-token`. The names
// are the stored ones (model.LoginOAuthToken), which no new row gets.
const claudeTokenRows = `FROM agent_login WHERE agent_kind = 'claude' AND method = 'oauth_token'`

// RetireClaudeTokens gives every held token that has no end yet the one
// retiresAt, and keeps an end set before.
func (s *Store) RetireClaudeTokens(ctx context.Context, retiresAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO claude_token_retirement (account, retires_at)
		SELECT account, ? `+claudeTokenRows+`
		ON CONFLICT (account) DO UPDATE SET retires_at = excluded.retires_at, removed_at = NULL
		WHERE claude_token_retirement.removed_at IS NOT NULL`, toMillis(retiresAt))
	return wrapNonNil("retire claude tokens", err)
}

// ListClaudeTokenRetirements returns the ends of the held and deleted tokens
// by account.
func (s *Store) ListClaudeTokenRetirements(ctx context.Context) (map[string]ClaudeTokenRetirement, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account, retires_at, removed_at FROM claude_token_retirement`)
	if err != nil {
		return nil, wrap("list claude token retirements", err)
	}
	defer rows.Close()
	out := map[string]ClaudeTokenRetirement{}
	for rows.Next() {
		var (
			r       ClaudeTokenRetirement
			retires int64
			removed sql.NullInt64
		)
		if err := rows.Scan(&r.Account, &retires, &removed); err != nil {
			return nil, wrap("list claude token retirements", err)
		}
		r.RetiresAt = fromMillis(retires)
		if removed.Valid {
			r.RemovedAt = fromMillis(removed.Int64)
		}
		out[r.Account] = r
	}
	return out, wrapNonNil("list claude token retirements", rows.Err())
}

// DeleteRetiredClaudeTokens deletes every held token whose end is at or before
// now, records when, and returns their accounts. A sign-in stored in a token's
// place is left alone.
func (s *Store) DeleteRetiredClaudeTokens(ctx context.Context, now time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrap("delete retired claude tokens", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		DELETE `+claudeTokenRows+` AND account IN (
		  SELECT account FROM claude_token_retirement WHERE removed_at IS NULL AND retires_at <= ?)
		RETURNING account`, toMillis(now))
	if err != nil {
		return nil, wrap("delete retired claude tokens", err)
	}
	var accounts []string
	for rows.Next() {
		var account string
		if err := rows.Scan(&account); err != nil {
			_ = rows.Close()
			return nil, wrap("delete retired claude tokens", err)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("delete retired claude tokens", err)
	}
	if err := rows.Close(); err != nil {
		return nil, wrap("delete retired claude tokens", err)
	}
	for _, account := range accounts {
		if _, err := tx.ExecContext(ctx, `UPDATE claude_token_retirement SET removed_at = ? WHERE account = ?`,
			toMillis(now), account); err != nil {
			return nil, wrap("delete retired claude tokens", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, wrap("delete retired claude tokens", err)
	}
	return accounts, nil
}

// EndClaudeToken records that the token held for an account was removed by
// hand. Without one it does nothing.
func (s *Store) EndClaudeToken(ctx context.Context, account string, now time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE claude_token_retirement SET removed_at = ? WHERE account = ? AND removed_at IS NULL`, toMillis(now), account)
	return wrapErr("end claude token", account, err)
}

// ForgetClaudeTokenRetirement drops the record of an account that got another
// sign-in in a token's place, or that is itself removed.
func (s *Store) ForgetClaudeTokenRetirement(ctx context.Context, account string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM claude_token_retirement WHERE account = ?`, account)
	return wrapErr("forget claude token retirement", account, err)
}
