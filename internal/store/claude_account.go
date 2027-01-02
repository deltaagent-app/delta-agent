package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ListClaudeAccounts returns the additional Claude Code accounts in creation
// order. The implicit default account is synthesised by the orchestrator and is
// deliberately not stored here. A stored account's config_dir may be empty:
// it uses ~/.claude only through a sign-in Delta Agent holds.
func (s *Store) ListClaudeAccounts(ctx context.Context) ([]model.ClaudeAccount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, label, config_dir, created_at
		FROM claude_account
		ORDER BY created_at ASC, label ASC, id ASC`)
	if err != nil {
		return nil, wrap("list claude accounts", err)
	}
	defer rows.Close()

	accounts := make([]model.ClaudeAccount, 0)
	for rows.Next() {
		var (
			account   model.ClaudeAccount
			createdAt int64
		)
		if err := rows.Scan(&account.ID, &account.Label, &account.ConfigDir, &createdAt); err != nil {
			return nil, wrap("list claude accounts", err)
		}
		account.CreatedAt = fromMillis(createdAt)
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list claude accounts", err)
	}
	return accounts, nil
}

// GetClaudeAccount returns one additional account by id.
func (s *Store) GetClaudeAccount(ctx context.Context, id string) (*model.ClaudeAccount, error) {
	var (
		account   model.ClaudeAccount
		createdAt int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, label, config_dir, created_at
		FROM claude_account WHERE id = ?`, id).
		Scan(&account.ID, &account.Label, &account.ConfigDir, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get claude account", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get claude account", id, err)
	}
	account.CreatedAt = fromMillis(createdAt)
	return &account, nil
}

// CreateClaudeAccount inserts one additional account. ConfigDir may be empty
// for a config-less account.
func (s *Store) CreateClaudeAccount(ctx context.Context, account model.ClaudeAccount) error {
	if account.ID == "" {
		return errors.New("store: create claude account: id is required")
	}
	if account.CreatedAt.IsZero() {
		account.CreatedAt = time.Now().UTC()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO claude_account (id, label, config_dir, created_at)
		VALUES (?, ?, ?, ?)`,
		account.ID, account.Label, account.ConfigDir, toMillis(account.CreatedAt))
	if err != nil {
		return wrapID("create claude account", account.ID, err)
	}
	return nil
}

// SetClaudeAccountFolder gives an account without a config directory one.
// An account that has one keeps it: ErrNotFound, as for an unknown account.
func (s *Store) SetClaudeAccountFolder(ctx context.Context, id, dir string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE claude_account SET config_dir = ? WHERE id = ? AND config_dir = ''`, dir, id)
	if err != nil {
		return wrapID("set claude account folder", id, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("set claude account folder", id, err)
	} else if n == 0 {
		return wrapID("set claude account folder", id, ErrNotFound)
	}
	return nil
}

// SetTaskClaudeFolder records the folder of the task's Claude account on a
// task created while the account had none.
func (s *Store) SetTaskClaudeFolder(ctx context.Context, taskID, account, dir string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE task SET agent_config_dir = ?
		WHERE id = ? AND agent_account = ? AND COALESCE(agent_config_dir, '') = ''`, dir, taskID, account)
	return wrapErr("set task claude folder", taskID, err)
}

// DeleteClaudeAccount removes one additional account.
func (s *Store) DeleteClaudeAccount(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM claude_account WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete claude account", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete claude account", id, err)
	}
	if n == 0 {
		return wrapID("delete claude account", id, ErrNotFound)
	}
	return nil
}
