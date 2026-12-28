package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// AppendEvent records one audit timeline event. A zero CreatedAt defaults to
// now and a nil Payload is stored as an empty JSON object. An event without
// an actor takes the one ctx carries (model.WithActor), so a request a
// signed-in person made names them on every event it appends.
func (s *Store) AppendEvent(ctx context.Context, e model.TimelineEvent) error {
	if e.Type == "" {
		return errors.New("store: append event: type is required")
	}
	if err := insertEvent(ctx, s.db, e); err != nil {
		return fmt.Errorf("store: append event %q: %w", e.Type, err)
	}
	return nil
}

// insertEvent writes one event row with ex, applying AppendEvent's defaults.
// Every INSERT INTO event goes through it, so the actor is never missed.
func insertEvent(ctx context.Context, ex sqlExecer, e model.TimelineEvent) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	if e.ActorID == "" {
		if a, ok := model.ActorFrom(ctx); ok {
			e.ActorID, e.ActorName = a.ID, a.Name
		}
	}
	payload := []byte("{}")
	if e.Payload != nil {
		var err error
		payload, err = json.Marshal(e.Payload)
		if err != nil {
			return fmt.Errorf("marshal payload: %w", err)
		}
	}
	_, err := ex.ExecContext(ctx, `
		INSERT INTO event (task_id, run_id, issue_id, type, payload, created_at, actor_id, actor_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		nullString(e.TaskID), nullString(e.RunID), nullString(e.IssueID), e.Type,
		string(payload), toMillis(e.CreatedAt), nullString(e.ActorID), nullString(e.ActorName))
	return err
}

func insertEvents(ctx context.Context, ex sqlExecer, events []model.TimelineEvent) error {
	for _, e := range events {
		if err := insertEvent(ctx, ex, e); err != nil {
			return err
		}
	}
	return nil
}

// ListEvents returns the most recent events for a task in chronological order.
// An empty taskID lists events across all tasks. A non-positive limit means no
// limit.
func (s *Store) ListEvents(ctx context.Context, taskID string, limit int) ([]model.TimelineEvent, error) {
	return listEvents(ctx, s.db, taskID, limit)
}

// TaskEvents returns every event of these types of one task, oldest first.
func (s *Store) TaskEvents(ctx context.Context, taskID string, types ...string) ([]model.TimelineEvent, error) {
	return s.eventsOfType(ctx, "task", taskID, types)
}

// IssueEvents is TaskEvents for an issue.
func (s *Store) IssueEvents(ctx context.Context, issueID string, types ...string) ([]model.TimelineEvent, error) {
	return s.eventsOfType(ctx, "issue", issueID, types)
}

// eventsOfType reads the events of a task or an issue: kind is never input.
func (s *Store) eventsOfType(ctx context.Context, kind, id string, types []string) ([]model.TimelineEvent, error) {
	args := []any{id}
	for _, t := range types {
		args = append(args, t)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+eventColumns+` FROM event WHERE `+kind+`_id = ? AND type IN (`+placeholders(len(types))+`) ORDER BY id`, args...)
	if err != nil {
		return nil, wrapID(kind+" events", id, err)
	}
	defer rows.Close()
	var out []model.TimelineEvent
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, wrapID(kind+" events", id, err)
		}
		out = append(out, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID(kind+" events", id, err)
	}
	return out, nil
}

func listEvents(ctx context.Context, q sqlQueryer, taskID string, limit int) ([]model.TimelineEvent, error) {
	if limit <= 0 {
		limit = -1
	}
	query := `SELECT ` + eventColumns + ` FROM event`
	args := make([]any, 0, 2)
	if taskID != "" {
		query += ` WHERE task_id = ?`
		args = append(args, taskID)
	}
	query += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrapID("list events for task", taskID, err)
	}
	defer rows.Close()

	events := make([]model.TimelineEvent, 0)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, wrapID("list events for task", taskID, err)
		}
		events = append(events, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list events for task", taskID, err)
	}

	// Query is newest-first for the limit; callers get chronological order.
	for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
		events[i], events[j] = events[j], events[i]
	}
	return events, nil
}

const eventColumns = `id, COALESCE(task_id, ''), COALESCE(run_id, ''),
	COALESCE(issue_id, ''), type, payload, created_at,
	COALESCE(actor_id, ''), COALESCE(actor_name, '')`

// ListIssueEvents returns an issue's most recent activity in chronological
// order. A non-positive limit means no limit.
func (s *Store) ListIssueEvents(ctx context.Context, issueID string, limit int) ([]model.TimelineEvent, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+eventColumns+` FROM event
		WHERE issue_id = ? ORDER BY id DESC LIMIT ?`, issueID, limit)
	if err != nil {
		return nil, wrapID("list issue events", issueID, err)
	}
	defer rows.Close()
	events := make([]model.TimelineEvent, 0)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, wrapID("list issue events", issueID, err)
		}
		events = append(events, *e)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list issue events", issueID, err)
	}
	for i, j := 0, len(events)-1; i < j; i, j = i+1, j-1 {
		events[i], events[j] = events[j], events[i]
	}
	return events, nil
}

func scanEvent(sc rowScanner) (*model.TimelineEvent, error) {
	var (
		e       model.TimelineEvent
		payload string
		created int64
	)
	if err := sc.Scan(&e.ID, &e.TaskID, &e.RunID, &e.IssueID, &e.Type, &payload, &created,
		&e.ActorID, &e.ActorName); err != nil {
		return nil, err
	}
	if payload != "" && payload != "null" {
		if err := json.Unmarshal([]byte(payload), &e.Payload); err != nil {
			return nil, fmt.Errorf("decode event payload: %w", err)
		}
	}
	e.CreatedAt = fromMillis(created)
	return &e, nil
}

// HasIssueTaskEvent reports whether an issue already has an event of typ
// whose payload names the given task and run.
func (s *Store) HasIssueTaskEvent(ctx context.Context, issueID, typ, taskID, runID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM event
		WHERE issue_id = ? AND type = ?
		  AND json_extract(payload, '$.task') = ?
		  AND json_extract(payload, '$.run') = ?`,
		issueID, typ, taskID, runID).Scan(&n)
	if err != nil {
		return false, wrapID("issue task event", issueID, err)
	}
	return n > 0, nil
}
