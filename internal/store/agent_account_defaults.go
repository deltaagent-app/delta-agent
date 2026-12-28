package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ListAgentAccountDefaults returns every stored account default. Kind,
// Account, DefaultAgentKind, DefaultModel, DefaultEffort and UpdatedAt are
// set; the orchestrator adds labels, enabled platforms and fallbacks.
func (s *Store) ListAgentAccountDefaults(ctx context.Context) ([]model.AgentAccount, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT agent_kind, account, default_agent_kind, default_model, default_effort, updated_at
		FROM agent_account_default ORDER BY agent_kind, account`)
	if err != nil {
		return nil, wrap("list agent account defaults", err)
	}
	defer rows.Close()
	out := make([]model.AgentAccount, 0)
	for rows.Next() {
		var (
			a       model.AgentAccount
			updated int64
		)
		if err := rows.Scan(&a.Kind, &a.Account, &a.DefaultAgentKind, &a.DefaultModel, &a.DefaultEffort, &updated); err != nil {
			return nil, wrap("list agent account defaults", err)
		}
		at := fromMillis(updated)
		a.UpdatedAt = &at
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list agent account defaults", err)
	}
	return out, nil
}

// SetAgentAccountDefault stores a's DefaultAgentKind, DefaultModel and
// DefaultEffort for the account a.Kind and a.Account name. The caller
// validates that the platform and model belong to the account.
func (s *Store) SetAgentAccountDefault(ctx context.Context, a model.AgentAccount, now time.Time) error {
	if strings.TrimSpace(a.DefaultAgentKind) == "" {
		return errors.New("store: set agent account default: empty platform")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_account_default
		  (agent_kind, account, default_agent_kind, default_model, default_effort, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (agent_kind, account) DO UPDATE SET
		  default_agent_kind = excluded.default_agent_kind,
		  default_model = excluded.default_model,
		  default_effort = excluded.default_effort,
		  updated_at = excluded.updated_at`,
		a.Kind, a.Account, a.DefaultAgentKind, a.DefaultModel, a.DefaultEffort, toMillis(now))
	if err != nil {
		return wrapID("set agent account default", a.Kind, err)
	}
	return nil
}

// DeleteAgentAccountDefault removes one account's stored default. Removing an
// account with no stored default is not an error.
func (s *Store) DeleteAgentAccountDefault(ctx context.Context, kind, account string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM agent_account_default WHERE agent_kind = ? AND account = ?`, kind, account); err != nil {
		return wrapID("delete agent account default", kind, err)
	}
	return nil
}
