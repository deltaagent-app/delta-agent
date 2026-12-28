package store

import (
	"context"
	"encoding/json"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// mergedSince is the close_merged_since of a project: 0 leaves nothing out.
func mergedSince(p model.Project) int64 {
	if !p.CloseMergedTasks || p.CloseMergedSince == nil {
		return 0
	}
	return toMillis(*p.CloseMergedSince)
}

// decodeMergeFollow reads the merge_follow column. A value that cannot be read
// keeps the task open.
func decodeMergeFollow(raw string) *model.MergeFollow {
	if raw == "" {
		return nil
	}
	var f model.MergeFollow
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		return &model.MergeFollow{KeepOpen: true}
	}
	return &f
}

// MergeFollowed are the projects that mark a task done after its merge, each
// with the moment before which a merge does not count (zero for none).
func (s *Store) MergeFollowed(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, close_merged_since FROM project
		WHERE close_merged_tasks <> 0 AND archived = 0`)
	if err != nil {
		return nil, wrap("list projects that follow merges", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var since int64
		if err := rows.Scan(&id, &since); err != nil {
			return nil, wrap("list projects that follow merges", err)
		}
		out[id] = time.Time{}
		if since > 0 {
			out[id] = fromMillis(since)
		}
	}
	return out, wrapNonNil("list projects that follow merges", rows.Err())
}

// setMergeFollow changes one member of what is recorded, in one statement, so
// that a person's choice and what the server notices never undo each other.
func (s *Store) setMergeFollow(ctx context.Context, id, member string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return wrapID("record the merge of task", id, err)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE task SET merge_follow =
		json_set(CASE WHEN json_valid(merge_follow) THEN merge_follow ELSE '{}' END, '$.' || ?, json(?))
		WHERE id = ?`, member, string(b), id)
	return wrapErr("record the merge of task", id, err)
}

// SetKeepOpen records a person's choice to keep a task open after its merge.
func (s *Store) SetKeepOpen(ctx context.Context, id string, keep bool) error {
	return s.setMergeFollow(ctx, id, "keep_open", keep)
}

// SetTaskMerge records the merge that was noticed.
func (s *Store) SetTaskMerge(ctx context.Context, id string, m model.TaskMerge) error {
	return s.setMergeFollow(ctx, id, "merge", m)
}

// SetMergeHeld records the condition that keeps a task open, "" for none.
func (s *Store) SetMergeHeld(ctx context.Context, id, reason, what string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE task SET merge_follow =
		json_set(CASE WHEN json_valid(merge_follow) THEN merge_follow ELSE '{}' END, '$.held', ?, '$.what', ?)
		WHERE id = ?`, reason, what, id); err != nil {
		return wrapID("record why task stays open", id, err)
	}
	return nil
}
