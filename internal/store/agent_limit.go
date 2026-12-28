package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// How much an agent of Agent mode may do by itself for a person, what it did
// for them and what they put back (migration 0117). agent_limit is a private
// table, as the actions are.

// ErrAgentPaused refuses a new action of an agent its person paused.
var ErrAgentPaused = errors.New("the agent is paused")

// agentLimitCols are what a person set for an agent, from agent_limit m;
// agentLimitFields scans them, without a row too.
const agentLimitCols = "m.tasks_before_asking, m.tasks_per_day, m.spend_per_day_cents, m.turns_per_day, coalesce(m.turns_unlimited, 0), m.kept_free_percent, m.paused_at IS NOT NULL"

func agentLimitFields(l *model.AgentLimits, paused *bool) []any {
	return []any{&l.TasksBeforeAsking, &l.TasksPerDay, &l.SpendPerDayCents, &l.TurnsPerDay, &l.TurnsUnlimited, &l.KeptFreePercent, paused}
}

// setAgentLimits makes l the person's limits of an agent, "" for the built-in
// one. A pause stays as it is.
func setAgentLimits(ctx context.Context, tx *sql.Tx, person, agent string, l model.AgentLimits) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO agent_limit(owner_user_id, agent_id, tasks_before_asking, tasks_per_day, spend_per_day_cents, turns_per_day, turns_unlimited, kept_free_percent, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(coalesce(owner_user_id, ''), coalesce(agent_id, '')) DO UPDATE SET tasks_before_asking = excluded.tasks_before_asking,
		tasks_per_day = excluded.tasks_per_day, spend_per_day_cents = excluded.spend_per_day_cents, turns_per_day = excluded.turns_per_day,
		turns_unlimited = excluded.turns_unlimited,
		kept_free_percent = excluded.kept_free_percent, updated_at = excluded.updated_at`,
		threadUser(person), noteAgent(agent), l.TasksBeforeAsking, l.TasksPerDay, l.SpendPerDayCents, l.TurnsPerDay, l.TurnsUnlimited, l.KeptFreePercent, time.Now().UnixMilli())
	return err
}

// PauseAgent has an agent, "" for the built-in one, stop or go on acting for
// a person. An action stored before stays; none is added after (AddAgentAction).
func (s *Store) PauseAgent(ctx context.Context, person, agent string, paused bool) error {
	return s.withSecureDelete(ctx, func(tx *sql.Tx) error { return pauseAgent(ctx, tx, person, agent, paused) })
}

func pauseAgent(ctx context.Context, tx *sql.Tx, person, agent string, paused bool) error {
	now := time.Now().UnixMilli()
	var at *int64
	if paused {
		at = &now
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO agent_limit(owner_user_id, agent_id, paused_at, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(coalesce(owner_user_id, ''), coalesce(agent_id, '')) DO UPDATE SET updated_at = excluded.updated_at,
		paused_at = CASE WHEN excluded.paused_at IS NULL THEN NULL ELSE coalesce(paused_at, excluded.paused_at) END`,
		threadUser(person), noteAgent(agent), at, now)
	return err
}

// ThreadAgentPaused reports whether the owner paused the agent of a thread of
// theirs.
func (s *Store) ThreadAgentPaused(ctx context.Context, owner, thread string) (bool, error) {
	var paused bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_thread t
		JOIN agent_limit m ON m.owner_user_id IS t.owner_user_id AND m.agent_id IS t.agent_id AND m.paused_at IS NOT NULL
		WHERE t.id = ? AND t.owner_user_id IS ? AND t.former_agent_id IS NULL)`, thread, threadUser(owner)).Scan(&paused)
	return paused, err
}

// agentPaused reports whether a person paused an agent, "" for the built-in
// one.
func agentPaused(ctx context.Context, q rowQuerier, person, agent string) (bool, error) {
	var paused bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM agent_limit
		WHERE owner_user_id IS ? AND agent_id IS ? AND paused_at IS NOT NULL)`, threadUser(person), noteAgent(agent)).Scan(&paused)
	return paused, err
}

// AgentDay is what an agent ("" is the built-in one) did for the owner in
// [from, to), in all their threads with it: how many tasks it set to work,
// each time it did, and what spend limits count (SpendBetween) of the runs
// that started then of its tasks and their subtasks, down to
// automationOriginDepth. A task counts from its first start or retry by the
// agent. What the chats themselves cost is not in it: chat_spend names no
// agent, on purpose.
func (s *Store) AgentDay(ctx context.Context, owner, agent string, from, to time.Time) (started int, spent float64, err error) {
	err = s.db.QueryRowContext(ctx, `
		WITH RECURSIVE act AS (
			SELECT c.task_id, c.created_at, c.updated_at FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id
			WHERE `+withAgent+` AND `+startsTask+` AND c.state IN ('running', 'done') AND c.task_id <> ''
			UNION ALL
			SELECT k.id, c.created_at, c.updated_at FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id
			JOIN task k ON k.bake_off_id = c.target_id
			WHERE `+withAgent+` AND `+makesBakeOff+` AND c.state IN ('running', 'done')
			UNION ALL
			SELECT c.id || ':' || j.key, c.created_at, c.updated_at FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id,
			json_each(c.input_json, '$.runs') j
			WHERE `+withAgent+` AND `+makesBakeOff+` AND c.state = 'running' AND `+notMadeYet+`
		),
		mine(id, since, depth) AS (
			SELECT task_id, MIN(created_at), 0 FROM act GROUP BY task_id
			UNION ALL
			SELECT k.id, m.since, m.depth + 1 FROM task k JOIN mine m ON k.created_by_task_id = m.id
			WHERE m.depth < ?3
		),
		runs AS (
			SELECT COALESCE(r.started_at, r.last_activity_at) AS started_at, m.since,
			       r.cost_usd - CASE WHEN r.resumed = 1 THEN
			           LAG(r.cost_usd, 1, 0) OVER (PARTITION BY r.task_id ORDER BY r.attempt)
			       ELSE 0 END AS delta,
			       `+runBillingSQL+` AS billing
			FROM (SELECT id, MIN(since) AS since FROM mine GROUP BY id) m
			JOIN task t ON t.id = m.id JOIN run r ON r.task_id = t.id
		)
		SELECT (SELECT count(*) FROM act WHERE updated_at >= ?4 AND updated_at < ?5), `+billingSplitSQL("billing", "delta")+`
		FROM runs WHERE started_at >= MAX(since, ?4) AND started_at < ?5`,
		threadUser(owner), agent, automationOriginDepth, toMillis(from), toMillis(to)).Scan(&started, &spent, new(float64))
	if err != nil {
		return 0, 0, wrap("read an agent's day", err)
	}
	return started, spent, nil
}

// HoldAgentAction puts a running action of the owner's thread to them after
// all: approval is why, and limit the limit it met while it was carried out,
// "" for none.
func (s *Store) HoldAgentAction(ctx context.Context, owner, thread, id, approval, limit, reason string) (model.AgentAction, error) {
	var out model.AgentAction
	_, moved, err := s.changeThread(ctx, owner, thread, "action."+model.ActionWaiting, func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET state = 'waiting', approval = ?1, at_limit = ?2, error = ?3, updated_at = ?4, decided_at = NULL
			WHERE thread_id = ?5 AND id = ?6 AND state = 'running'`, approval, limit, reason, time.Now().UnixMilli(), thread, id)
		if err != nil {
			return false, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, err
		}
		out, err = agentActionByID(ctx, tx, thread, id)
		return n > 0, err
	})
	if err == nil && !moved {
		err = ErrActionState
	}
	return out, err
}

// UndoAgentAction writes iss and events, which put back what a done action of
// the owner's thread changed, and records that, in one transaction.
// ErrActionState when it was put back already.
func (s *Store) UndoAgentAction(ctx context.Context, owner, thread, id string, iss model.Issue, events []model.TimelineEvent) (model.AgentAction, error) {
	var out model.AgentAction
	_, undone, err := s.changeThread(ctx, owner, thread, "action.undone", func(tx *sql.Tx, _ *model.AgentThread) (bool, error) {
		now := time.Now().UTC()
		res, err := tx.ExecContext(ctx, `UPDATE agent_action SET undone_at = ?
			WHERE thread_id = ? AND id = ? AND state = 'done' AND undone_at IS NULL`, toMillis(now), thread, id)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
		if err := updateIssue(ctx, tx, iss); err != nil {
			return false, err
		}
		if err := replaceBlockers(ctx, tx, iss.ID, iss.BlockedBy, now); err != nil {
			return false, wrapID("set issue blockers", iss.ID, err)
		}
		for _, e := range events {
			if err := insertEvent(ctx, tx, e); err != nil {
				return false, err
			}
		}
		out, err = agentActionByID(ctx, tx, thread, id)
		return err == nil, err
	})
	if err == nil && !undone {
		err = ErrActionState
	}
	return out, err
}

// IssueEvent reads one event of an issue's timeline.
func (s *Store) IssueEvent(ctx context.Context, issue string, id int64) (*model.TimelineEvent, error) {
	e, err := scanEvent(s.db.QueryRowContext(ctx, `SELECT `+eventColumns+` FROM event WHERE issue_id = ? AND id = ?`, issue, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return e, err
}

// ActivityFilter selects a page of what an agent did.
type ActivityFilter struct {
	// Project keeps the actions in it, and the one that made it; "" is all.
	Project string
	// Before and BeforeID name the action the page goes on after, zero for
	// the newest.
	Before   time.Time
	BeforeID string
	Limit    int
}

// ActivityRow is an action with where it came from.
type ActivityRow struct {
	model.AgentAction
	ThreadID string
	// Asked is the start of what the turn that made it answered.
	Asked     string
	Scheduled bool
	Automatic bool
}

// maxActivityAsked bounds ActivityRow.Asked, in characters.
const maxActivityAsked = 400

// AgentActivity lists the actions of an agent ("" is the built-in one) in the
// owner's threads with it, newest first.
func (s *Store) AgentActivity(ctx context.Context, owner, agent string, f ActivityFilter) ([]ActivityRow, error) {
	var before *int64
	if f.BeforeID != "" {
		at := toMillis(f.Before)
		before = &at
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+agentActionCols+`, t.id, substr(coalesce(m.content, ''), 1, ?3),
		EXISTS (SELECT 1 FROM agent_turn_schedule h WHERE h.thread_id = c.thread_id AND h.turn = c.turn),
		EXISTS (SELECT 1 FROM agent_turn_follow_up f WHERE f.thread_id = c.thread_id AND f.turn = c.turn)
		FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id
		LEFT JOIN agent_message m ON m.thread_id = c.thread_id AND m.seq = c.turn
		WHERE `+withAgent+` AND (?4 = '' OR c.project_id = ?4 OR c.target_id = ?4)
		AND (?5 IS NULL OR (c.created_at, c.id) < (?5, ?6))
		ORDER BY c.created_at DESC, c.id DESC LIMIT ?7`,
		threadUser(owner), agent, maxActivityAsked, f.Project, before, f.BeforeID, f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ActivityRow
	for rows.Next() {
		var r ActivityRow
		if r.AgentAction, err = scanAgentAction(rows, &r.ThreadID, &r.Asked, &r.Scheduled, &r.Automatic); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AgentActivityProjects are the ids of the projects that exist among those
// AgentActivity is about.
func (s *Store) AgentActivityProjects(ctx context.Context, owner, agent string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `WITH act AS (
			SELECT c.project_id, c.target_id FROM agent_action c JOIN agent_thread t ON t.id = c.thread_id WHERE `+withAgent+`)
		SELECT p.id FROM project p WHERE p.id IN (SELECT project_id FROM act UNION SELECT target_id FROM act) ORDER BY p.name, p.id`,
		threadUser(owner), agent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
