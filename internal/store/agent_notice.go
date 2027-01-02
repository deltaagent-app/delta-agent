package store

import (
	"context"
	"database/sql"
	"errors"

	"deltaagent.app/delta-agent/internal/model"
)

// AgentNotice returns who accepted a notice of an agent's, and when, or
// ErrNotFound when nobody did.
func (s *Store) AgentNotice(ctx context.Context, id string) (*model.AgentNotice, error) {
	n := model.AgentNotice{ID: id}
	var at int64
	err := s.db.QueryRowContext(ctx,
		`SELECT accepted_by_id, accepted_by, accepted_at FROM agent_notice WHERE id = ?`, id).
		Scan(&n.AcceptedByID, &n.AcceptedBy, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get agent notice", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get agent notice", id, err)
	}
	t := fromMillis(at)
	n.AcceptedAt = &t
	return &n, nil
}

// AcceptAgentNotice records the acceptance in n. The first one stands.
func (s *Store) AcceptAgentNotice(ctx context.Context, n model.AgentNotice) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_notice (id, accepted_by_id, accepted_by, accepted_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (id) DO NOTHING`, n.ID, n.AcceptedByID, n.AcceptedBy, toMillis(*n.AcceptedAt))
	if err != nil {
		return wrapID("accept agent notice", n.ID, err)
	}
	return nil
}

// WithdrawAgentNotice forgets the acceptance of a notice.
func (s *Store) WithdrawAgentNotice(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_notice WHERE id = ?`, id)
	if err != nil {
		return wrapID("withdraw agent notice", id, err)
	}
	return nil
}
