package store

import (
	"context"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
)

// The tool output trim ([storage] trim_tool_output_days) cuts the tool
// results of tasks that finished long ago down to their first and last
// kilobyte. The orchestrator words the cut; the store finds the tasks and
// their long results, rewrites them with their search rows in bounded
// transactions, marks each task it has been through, and merges the search
// index afterwards so that the replaced text leaves it.

// trimTaskSQL selects the finished tasks a trim with a cutoff covers and has
// not been through since they last finished. Only a terminal task has a
// finished_at; one that runs again loses it, and gets a newer one when it
// finishes again. Unlike retention's, it spares no task with dependants:
// no follow-up, subtask, hand-back or move reads a tool result back.
const trimTaskSQL = `t.status IN ('done', 'failed', 'stopped')
	AND t.finished_at IS NOT NULL
	AND t.finished_at < ?
	AND (t.output_trimmed_at IS NULL OR t.output_trimmed_at < t.finished_at)`

// TrimTask is a finished task whose tool output a trim covers.
type TrimTask struct {
	ID         string
	FinishedAt time.Time
}

// TrimTasks returns at most limit finished tasks whose tool output a trim
// with cutoff covers, oldest finish first, after the task after when given.
// A task stays listed until MarkOutputTrimmed records the trim, so after
// lets a caller page past one it skipped.
func (s *Store) TrimTasks(ctx context.Context, cutoff time.Time, after *TrimTask, limit int) ([]TrimTask, error) {
	if cutoff.IsZero() || limit <= 0 {
		return nil, errors.New("store: trim tasks: cutoff and limit are required")
	}
	query := `SELECT t.id, t.finished_at FROM task t WHERE ` + trimTaskSQL
	args := []any{toMillis(cutoff)}
	if after != nil {
		at := toMillis(after.FinishedAt)
		query += ` AND (t.finished_at > ? OR (t.finished_at = ? AND t.id > ?))`
		args = append(args, at, at, after.ID)
	}
	query += ` ORDER BY t.finished_at ASC, t.id ASC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("trim tasks", err)
	}
	defer rows.Close()
	out := make([]TrimTask, 0)
	for rows.Next() {
		var (
			t        TrimTask
			finished int64
		)
		if err := rows.Scan(&t.ID, &finished); err != nil {
			return nil, wrap("trim tasks", err)
		}
		t.FinishedAt = fromMillis(finished)
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("trim tasks", err)
	}
	return out, nil
}

// TrimOutput is one tool result a trim may cut: its rowid and its size in
// bytes.
type TrimOutput struct {
	RowID int64
	Bytes int64
}

// trimOutputSQL selects a task's tool results longer than a size that no
// trim has cut yet. octet_length reads a value's size without reading the
// value, so the scan stays on the table's leaf pages.
const trimOutputSQL = `m.run_id IN (SELECT id FROM run WHERE task_id = ?)
	AND m.kind = 'tool_result'
	AND m.content_msg IS NULL
	AND octet_length(m.content) > ?`

// TrimOutputs lists the tool results of a task's runs longer than over bytes
// that are not trimmed yet, in rowid order.
func (s *Store) TrimOutputs(ctx context.Context, taskID string, over int) ([]TrimOutput, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.rowid, octet_length(m.content) FROM message m
		WHERE `+trimOutputSQL+`
		ORDER BY m.rowid`, taskID, over)
	if err != nil {
		return nil, wrapID("list tool output to trim of task", taskID, err)
	}
	defer rows.Close()
	out := make([]TrimOutput, 0)
	for rows.Next() {
		var o TrimOutput
		if err := rows.Scan(&o.RowID, &o.Bytes); err != nil {
			return nil, wrapID("list tool output to trim of task", taskID, err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list tool output to trim of task", taskID, err)
	}
	return out, nil
}

// TrimCut words the trim of one tool result: the content to keep and the
// note that marks the row as trimmed. ok false leaves the row as it is.
type TrimCut func(content string) (cut string, note *i18n.Msg, ok bool)

// TrimResult counts what one TrimRewrite changed.
type TrimResult struct {
	Rows int
	// Saved is how many bytes of content the rewritten rows lost.
	Saved int64
}

// TrimRewrite cuts the tool results rowids names, of task taskID, with cut,
// together with their search rows, in one transaction. It checks inside the
// transaction that the task is still finished before cutoff, and returns
// ErrTaskChanged, changing nothing, when it is not (it was revived meanwhile).
// A row that is no longer one of the task's untrimmed tool results over
// over bytes is skipped.
//
// The search rows go with FTS5's ordinary delete, which leaves the old terms
// in the index until its segments merge: MergeMessageSearch, after a pass,
// takes them out. A secure delete, as the secret scrub uses, measured about
// seventy times slower on long output and held the connection for seconds.
func (s *Store) TrimRewrite(ctx context.Context, taskID string, cutoff time.Time, over int, rowids []int64, cut TrimCut) (TrimResult, error) {
	var res TrimResult
	if len(rowids) == 0 {
		return res, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, wrapID("trim tool output of task", taskID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var covered bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM task t WHERE t.id = ?
			AND t.status IN ('done', 'failed', 'stopped')
			AND t.finished_at IS NOT NULL AND t.finished_at < ?)`,
		taskID, toMillis(cutoff)).Scan(&covered); err != nil {
		return res, wrapID("trim tool output of task", taskID, err)
	}
	if !covered {
		return res, wrapID("trim tool output of task", taskID, ErrTaskChanged)
	}

	args := make([]any, 0, len(rowids)+2)
	args = append(args, taskID, over)
	for _, id := range rowids {
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT m.rowid, m.content FROM message m
		WHERE `+trimOutputSQL+` AND m.rowid IN (`+placeholders(len(rowids))+`)
		ORDER BY m.rowid`, args...)
	if err != nil {
		return res, wrapID("trim tool output of task", taskID, err)
	}
	type rewrite struct {
		rowid   int64
		content string
		note    string
		saved   int64
	}
	var changed []rewrite
	for rows.Next() {
		var (
			rowid   int64
			content string
		)
		if err := rows.Scan(&rowid, &content); err != nil {
			_ = rows.Close()
			return res, wrapID("trim tool output of task", taskID, err)
		}
		next, note, ok := cut(content)
		if !ok || len(next) >= len(content) || note == nil {
			continue
		}
		encoded, err := encodeContentMsg(note)
		if err != nil {
			_ = rows.Close()
			return res, wrapID("trim tool output of task", taskID, err)
		}
		text, _ := encoded.(string)
		if text == "" {
			// A note without a code would not mark the row as trimmed.
			continue
		}
		changed = append(changed, rewrite{rowid: rowid, content: next, note: text, saved: int64(len(content) - len(next))})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return res, wrapID("trim tool output of task", taskID, err)
	}
	if err := rows.Close(); err != nil {
		return res, wrapID("trim tool output of task", taskID, err)
	}
	if len(changed) == 0 {
		return res, tx.Commit()
	}

	// message_fts follows the rewrite through its update trigger, with
	// FTS5's ordinary delete: the merge afterwards drops the old terms.
	for _, r := range changed {
		if _, err := tx.ExecContext(ctx,
			`UPDATE message SET content = ?, content_msg = ? WHERE rowid = ?`,
			r.content, r.note, r.rowid); err != nil {
			return res, wrapID("trim tool output of task", taskID, err)
		}
		res.Rows++
		res.Saved += r.saved
	}
	if err := tx.Commit(); err != nil {
		return TrimResult{}, wrapID("trim tool output of task", taskID, err)
	}
	return res, nil
}

// MarkOutputTrimmed records that the trim has been through a task that
// finished at finishedAt, so later passes skip it. A task that has run again
// since keeps no mark for its newer finish. It reports whether the mark was
// set.
func (s *Store) MarkOutputTrimmed(ctx context.Context, taskID string, finishedAt, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE task SET output_trimmed_at = ?
		WHERE id = ? AND finished_at = ?`,
		toMillis(at), taskID, toMillis(finishedAt))
	if err != nil {
		return false, wrapID("mark tool output trimmed of task", taskID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("mark tool output trimmed of task", taskID, err)
	}
	return n > 0, nil
}

// MergeMessageSearch does one bounded step of merging the message search
// index's segments into one, writing about pages index pages, and reports
// whether there was work to do. start begins a merge of every segment
// (FTS5's 'merge' with a negative count); the steps after it pass start
// false, which carries that merge on even while new messages add segments.
// A merge drops the terms of deleted rows, which FTS5's ordinary delete
// leaves in place, and frees their pages for reuse. Merging a 680 MB index
// whole took 300 steps of 500 pages, none above 50 ms.
//
// The step and the change counts that tell whether it did work run in one
// transaction, so no other statement on the store's one connection counts
// in between.
func (s *Store) MergeMessageSearch(ctx context.Context, pages int, start bool) (bool, error) {
	if pages <= 0 {
		return false, errors.New("store: merge message search: pages must be positive")
	}
	if start {
		pages = -pages
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, wrap("merge message search", err)
	}
	defer func() { _ = tx.Rollback() }()
	var before, after int64
	if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
		return false, wrap("merge message search", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO message_fts(message_fts, rank) VALUES ('merge', ?)`, pages); err != nil {
		return false, wrap("merge message search", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after); err != nil {
		return false, wrap("merge message search", err)
	}
	if err := tx.Commit(); err != nil {
		return false, wrap("merge message search", err)
	}
	// FTS5's documented test: a step that changed fewer than two rows of
	// the index found nothing to merge.
	return after-before >= 2, nil
}
