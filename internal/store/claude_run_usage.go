package store

import (
	"context"
	"errors"
	"time"
)

// ClaudeRunUsage is the newest plan usage a Claude account's runs reported.
type ClaudeRunUsage struct {
	// Account is "default" or a Claude account id.
	Account string
	// RunStartedAt is when the run that reported it started, and so which
	// held token it ran on.
	RunStartedAt time.Time
	ReadAt       time.Time
	// Windows is the usage windows as JSON; the store does not read them.
	Windows string
}

// ListClaudeRunUsage returns the newest reading of every account that has one.
func (s *Store) ListClaudeRunUsage(ctx context.Context) ([]ClaudeRunUsage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT account, run_started_at, read_at, windows_json FROM claude_run_usage ORDER BY account`)
	if err != nil {
		return nil, wrap("list claude run usage", err)
	}
	defer rows.Close()
	var out []ClaudeRunUsage
	for rows.Next() {
		var (
			u             ClaudeRunUsage
			started, read int64
		)
		if err := rows.Scan(&u.Account, &started, &read, &u.Windows); err != nil {
			return nil, wrap("list claude run usage", err)
		}
		u.RunStartedAt, u.ReadAt = fromMillis(started), fromMillis(read)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list claude run usage", err)
	}
	return out, nil
}

// SaveClaudeRunUsage stores an account's reading unless it holds a newer one.
func (s *Store) SaveClaudeRunUsage(ctx context.Context, u ClaudeRunUsage) error {
	if u.Account == "" || u.Windows == "" || u.ReadAt.IsZero() {
		return errors.New("store: save claude run usage: account, windows and the time read are required")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO claude_run_usage (account, run_started_at, read_at, windows_json) VALUES (?, ?, ?, ?)
		ON CONFLICT (account) DO UPDATE SET
		  run_started_at = excluded.run_started_at, read_at = excluded.read_at, windows_json = excluded.windows_json
		WHERE excluded.read_at >= claude_run_usage.read_at`,
		u.Account, toMillis(u.RunStartedAt), toMillis(u.ReadAt), u.Windows)
	if err != nil {
		return wrapID("save claude run usage", u.Account, err)
	}
	return nil
}

// DeleteClaudeRunUsage forgets an account's reading; having none is no error.
func (s *Store) DeleteClaudeRunUsage(ctx context.Context, account string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM claude_run_usage WHERE account = ?`, account); err != nil {
		return wrapID("delete claude run usage", account, err)
	}
	return nil
}
