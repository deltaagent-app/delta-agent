package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrProjectCostPolicyChanged means a writer used an outdated revision.
var ErrProjectCostPolicyChanged = errors.New("project cost policy changed")

func (s *Store) ProjectCostPolicy(ctx context.Context, id string) (model.ProjectCostPolicy, int64, error) {
	var policy model.ProjectCostPolicy
	var revision int64
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT cost_policy, cost_policy_revision FROM project WHERE id = ?`, id).
		Scan(&raw, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return policy, 0, wrapID("read project cost policy", id, err)
	}
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		return policy, 0, wrapID("decode project cost policy", id, err)
	}
	return policy, revision, nil
}

func (s *Store) SetProjectCostPolicy(ctx context.Context, id string, revision int64, policy model.ProjectCostPolicy) error {
	raw, err := json.Marshal(policy)
	if err != nil {
		return wrapID("encode project cost policy", id, err)
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE project
		SET cost_policy = ?, cost_policy_revision = cost_policy_revision + 1
		WHERE id = ? AND cost_policy_revision = ?`, string(raw), id, revision)
	if err != nil {
		return wrapID("set project cost policy", id, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return wrapID("set project cost policy", id, err)
	}
	if n > 0 {
		return nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT cost_policy_revision FROM project WHERE id = ?`, id).Scan(&revision)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return wrapID("set project cost policy", id, ErrNotFound)
	case err != nil:
		return wrapID("set project cost policy", id, err)
	default:
		return wrapID("set project cost policy", id, ErrProjectCostPolicyChanged)
	}
}

// ProjectSpendBetween is SpendBetween for one project.
func (s *Store) ProjectSpendBetween(ctx context.Context, id string, from, to time.Time) (counted, subscription float64, err error) {
	return s.SpendBetween(ctx, SpendScope{ProjectID: id}, from, to)
}
