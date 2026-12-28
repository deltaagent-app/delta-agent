package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Each person's notification preferences and the tasks they watch
// (migration 0069).

// ListNotifyPrefs returns every stored preference row. A person without a
// row has the defaults, which the orchestrator fills in.
func (s *Store) ListNotifyPrefs(ctx context.Context) ([]model.NotifyPrefs, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT user_id, tasks, events, push, desktop, quiet_hours, updated_at FROM notify_pref ORDER BY user_id`)
	if err != nil {
		return nil, wrap("list notify prefs", err)
	}
	defer rows.Close()
	out := make([]model.NotifyPrefs, 0)
	for rows.Next() {
		var (
			p             model.NotifyPrefs
			events        string
			push, desktop int
			updated       int64
		)
		if err := rows.Scan(&p.UserID, &p.Tasks, &events, &push, &desktop, &p.QuietHours, &updated); err != nil {
			return nil, wrap("list notify prefs", err)
		}
		p.Events = decodeStringList(events)
		p.Push, p.Desktop = push != 0, desktop != 0
		p.UpdatedAt = fromMillis(updated)
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list notify prefs", err)
	}
	return out, nil
}

// PutNotifyPrefs stores one person's preferences whole, replacing any row.
func (s *Store) PutNotifyPrefs(ctx context.Context, p model.NotifyPrefs) (model.NotifyPrefs, error) {
	if strings.TrimSpace(p.UserID) == "" || p.Tasks == "" {
		return p, errors.New("store: put notify prefs: user and tasks are required")
	}
	events, err := json.Marshal(nonNil(p.Events))
	if err != nil {
		return p, wrap("put notify prefs", err)
	}
	p.UpdatedAt = time.Now().UTC()
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO notify_pref (user_id, tasks, events, push, desktop, quiet_hours, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET tasks = excluded.tasks, events = excluded.events,
		  push = excluded.push, desktop = excluded.desktop, quiet_hours = excluded.quiet_hours,
		  updated_at = excluded.updated_at`,
		p.UserID, p.Tasks, string(events), boolInt(p.Push), boolInt(p.Desktop), p.QuietHours,
		toMillis(p.UpdatedAt)); err != nil {
		return p, wrapID("put notify prefs", p.UserID, err)
	}
	p.UpdatedAt = fromMillis(toMillis(p.UpdatedAt))
	return p, nil
}

// WatchTask records that a person watches a task. Watching again keeps the
// first time; it reports whether the watch is new.
func (s *Store) WatchTask(ctx context.Context, taskID, userID string) (bool, error) {
	if strings.TrimSpace(taskID) == "" || strings.TrimSpace(userID) == "" {
		return false, errors.New("store: watch task: task and user are required")
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO task_watch (task_id, user_id, created_at) VALUES (?, ?, ?)
		ON CONFLICT(task_id, user_id) DO NOTHING`, taskID, userID, toMillis(time.Now().UTC()))
	if err != nil {
		return false, wrapID("watch task", taskID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// UnwatchTask stops a person watching a task; it reports whether they did.
func (s *Store) UnwatchTask(ctx context.Context, taskID, userID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM task_watch WHERE task_id = ? AND user_id = ?`, taskID, userID)
	if err != nil {
		return false, wrapID("unwatch task", taskID, err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// TaskWatchers lists who watches a task, earliest first.
func (s *Store) TaskWatchers(ctx context.Context, taskID string) ([]model.TaskWatch, error) {
	return s.listWatches(ctx, "list task watchers", `task_id = ?`, taskID)
}

// WatchedTasks lists the tasks a person watches, earliest first.
func (s *Store) WatchedTasks(ctx context.Context, userID string) ([]model.TaskWatch, error) {
	return s.listWatches(ctx, "list watched tasks", `user_id = ?`, userID)
}

func (s *Store) listWatches(ctx context.Context, what, cond, arg string) ([]model.TaskWatch, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, user_id, created_at FROM task_watch WHERE `+cond+` ORDER BY created_at, rowid`, arg)
	if err != nil {
		return nil, wrap(what, err)
	}
	defer rows.Close()
	out := make([]model.TaskWatch, 0)
	for rows.Next() {
		var (
			w       model.TaskWatch
			created int64
		)
		if err := rows.Scan(&w.TaskID, &w.UserID, &created); err != nil {
			return nil, wrap(what, err)
		}
		w.CreatedAt = fromMillis(created)
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap(what, err)
	}
	return out, nil
}
