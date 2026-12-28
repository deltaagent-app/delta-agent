package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ErrSpendPolicyChanged means a writer used an outdated spend policy revision.
var ErrSpendPolicyChanged = errors.New("spend policy changed")

// SpendScope selects the runs a spend query adds up.
type SpendScope struct {
	// ProjectID limits the sum to one project. Empty adds up every task,
	// unfiled ones included, and Agent chat, which belongs to no project.
	ProjectID string
	// Automation limits the sum to tasks a schedule or trigger started and
	// the tasks their agents created, up to four levels down, as
	// automation_done.go traces them, and to Agent chat runs a schedule
	// started.
	Automation bool
}

// automationOriginDepth mirrors autoDoneOriginDepth in the orchestrator: how
// many created_by_task_id links lead from a task to its automation root.
const automationOriginDepth = 4

// SpendBetween adds up the recorded spend of the runs in scope that started
// in [from, to). It counts like Insights: each run's spend falls on its
// start, and a resumed run contributes only the increase over the attempt
// before it, wherever that attempt fell. counted is what spend limits count:
// work on API-key accounts and on accounts with no billing mode
// (runBillingSQL). subscription is the list-price value of the rest. Without a
// project, counted includes Agent chat (ChatSpendBetween); what chats on a
// subscription are worth is not kept.
func (s *Store) SpendBetween(ctx context.Context, scope SpendScope, from, to time.Time) (counted, subscription float64, err error) {
	automation := 0
	if scope.Automation {
		automation = 1
	}
	lo, hi := toMillis(from), toMillis(to)
	err = s.db.QueryRowContext(ctx, `
		WITH RECURSIVE automated(id, depth) AS (
			SELECT id, 0 FROM task
			WHERE ? = 1 AND COALESCE(created_by_task_id, '') = ''
			  AND (COALESCE(schedule_id, '') <> '' OR COALESCE(trigger_id, '') <> '')
			UNION ALL
			SELECT t.id, a.depth + 1 FROM task t JOIN automated a ON t.created_by_task_id = a.id
			WHERE a.depth < ?
		),
		runs AS (
			SELECT COALESCE(r.started_at, r.last_activity_at) AS started_at,
			       r.cost_usd - CASE WHEN r.resumed = 1 THEN
			           LAG(r.cost_usd, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt)
			       ELSE 0 END AS delta,
			       `+runBillingSQL+` AS billing
			FROM task t JOIN run r ON r.task_id = t.id
			WHERE (? = '' OR t.project_id = ?)
			  AND (? = 0 OR (t.id IN (SELECT id FROM automated)
			       AND COALESCE(t.project_id, '') <> '' AND COALESCE(t.bake_off_id, '') = ''))
			  AND r.task_id IN (
			      SELECT task_id FROM run
			      WHERE COALESCE(started_at, last_activity_at) >= ? AND COALESCE(started_at, last_activity_at) < ?)
		)
		SELECT `+billingSplitSQL("billing", "delta")+`
		FROM runs WHERE started_at >= ? AND started_at < ?`,
		automation, automationOriginDepth,
		scope.ProjectID, scope.ProjectID,
		automation,
		lo, hi, lo, hi).Scan(&counted, &subscription)
	if err != nil {
		return 0, 0, wrapID("read spend", scope.ProjectID, err)
	}
	if scope.ProjectID == "" {
		chat, err := s.ChatSpendBetween(ctx, scope.Automation, from, to)
		if err != nil {
			return 0, 0, err
		}
		counted += chat
	}
	return counted, subscription, nil
}

// taskSpendSQL is one task's recorded spend over all its runs that spend
// limits count, counted like SpendBetween: subscription work is left out.
// Its one parameter is the task id.
const taskSpendSQL = `
	SELECT TOTAL(CASE WHEN billing <> 'subscription' THEN MAX(delta, 0) END) FROM (
		SELECT r.cost_usd - CASE WHEN r.resumed = 1 THEN
		    LAG(r.cost_usd, 1, 0) OVER (ORDER BY r.attempt)
		ELSE 0 END AS delta,
		` + runBillingSQL + ` AS billing
		FROM run r JOIN task t ON t.id = r.task_id WHERE r.task_id = ?)`

// TaskSpend returns a task's counted spend over all its runs and its spend
// base: what it had counted when a person last replied, started it again or
// handed work back. The task limit counts total minus base.
func (s *Store) TaskSpend(ctx context.Context, taskID string) (total, base float64, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT (`+taskSpendSQL+`), spend_base_usd FROM task WHERE id = ?`, taskID, taskID).
		Scan(&total, &base)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	if err != nil {
		return 0, 0, wrapID("read task spend", taskID, err)
	}
	return total, base, nil
}

// ResetTaskSpend moves a task's spend base up to its recorded spend: a
// person's reply gives the agent one more task limit from here.
func (s *Store) ResetTaskSpend(ctx context.Context, taskID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE task SET spend_base_usd = (`+taskSpendSQL+`) WHERE id = ?`, taskID, taskID)
	if err != nil {
		return wrapID("reset task spend", taskID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("reset task spend", taskID, err)
	} else if n == 0 {
		return wrapID("reset task spend", taskID, ErrNotFound)
	}
	return nil
}

// SpendPolicy reads the platform spend policy and its revision.
func (s *Store) SpendPolicy(ctx context.Context) (model.SpendPolicy, int64, error) {
	var policy model.SpendPolicy
	var revision int64
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT policy, revision FROM spend_policy WHERE id = 1`).
		Scan(&raw, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		// The migration inserts the row; a database restored without it
		// reads as no limits.
		return policy, 1, nil
	}
	if err != nil {
		return policy, 0, wrap("read spend policy", err)
	}
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		return policy, 0, wrap("decode spend policy", err)
	}
	return policy, revision, nil
}

// SetSpendPolicy replaces the platform spend policy when revision is still
// the stored one, and bumps the revision.
func (s *Store) SetSpendPolicy(ctx context.Context, revision int64, policy model.SpendPolicy) error {
	raw, err := json.Marshal(policy)
	if err != nil {
		return wrap("encode spend policy", err)
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO spend_policy (id, policy, revision) VALUES (1, ?, 2)
		ON CONFLICT (id) DO UPDATE SET policy = excluded.policy, revision = spend_policy.revision + 1
		WHERE spend_policy.revision = ?`, string(raw), revision)
	if err != nil {
		return wrap("set spend policy", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrap("set spend policy", err)
	}
	if n == 0 {
		return wrap("set spend policy", ErrSpendPolicyChanged)
	}
	return nil
}

// ProjectCostPolicyRow is one project's cost policy, for the spend alerts.
type ProjectCostPolicyRow struct {
	ID     string
	Name   string
	Policy model.ProjectCostPolicy
}

// ProjectCostPolicies lists the unarchived projects that set a cost policy.
func (s *Store) ProjectCostPolicies(ctx context.Context) ([]ProjectCostPolicyRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, cost_policy FROM project
		WHERE archived = 0 AND cost_policy <> '{}'
		ORDER BY name, id`)
	if err != nil {
		return nil, wrap("list project cost policies", err)
	}
	defer rows.Close()
	var out []ProjectCostPolicyRow
	for rows.Next() {
		var row ProjectCostPolicyRow
		var raw string
		if err := rows.Scan(&row.ID, &row.Name, &raw); err != nil {
			return nil, wrap("list project cost policies", err)
		}
		if err := json.Unmarshal([]byte(raw), &row.Policy); err != nil {
			return nil, wrapID("decode project cost policy", row.ID, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list project cost policies", err)
	}
	return out, nil
}

// ClaimSpendAlert records that the alert named key goes out now. It reports
// false when it already went out, so each alert is sent once.
func (s *Store) ClaimSpendAlert(ctx context.Context, key string, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO spend_alert (key, created_at) VALUES (?, ?)`, key, toMillis(at))
	if err != nil {
		return false, wrapID("claim spend alert", key, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("claim spend alert", key, err)
	}
	return n > 0, nil
}

// SpendAlertClaimed reports whether the alert named key already went out.
func (s *Store) SpendAlertClaimed(ctx context.Context, key string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM spend_alert WHERE key = ?`, key).Scan(&n)
	if err != nil {
		return false, wrapID("read spend alert", key, err)
	}
	return n > 0, nil
}

// PruneSpendAlerts drops alert records older than before.
func (s *Store) PruneSpendAlerts(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM spend_alert WHERE created_at < ?`, toMillis(before))
	if err != nil {
		return 0, wrap("prune spend alerts", err)
	}
	return res.RowsAffected()
}
