package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const bakeOffColumns = `id, COALESCE(project_id, ''), title, prompt, repo_path,
	COALESCE(issue_id, ''), task_ids, COALESCE(kept_task_id, ''), kept_at,
	COALESCE(decision, ''), ready_at, created_at, updated_at`

// BakeOffImageCopy is one contender's private copy of a shared brief image.
// SourceID names the upload; ID is the new image id stored on the task's refs.
type BakeOffImageCopy struct {
	SourceID string
	ID       string
}

// CreateBakeOff inserts a bake-off, its contender tasks and their private image
// copies in one transaction, so a bake-off never exists with only some of its
// contenders or images. Each task must carry b.ID as its BakeOffID.
func (s *Store) CreateBakeOff(ctx context.Context, b model.BakeOff, tasks []model.Task, imageCopies map[string][]BakeOffImageCopy) error {
	if b.ID == "" {
		return errors.New("store: create bake-off: id is required")
	}
	if len(tasks) == 0 {
		return errors.New("store: create bake-off: contenders are required")
	}
	now := time.Now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = b.CreatedAt
	}
	ids := make([]string, 0, len(tasks))
	taskIDs := make(map[string]bool, len(tasks))
	for i := range tasks {
		t := &tasks[i]
		if t.ID == "" || t.BakeOffID != b.ID {
			return errors.New("store: create bake-off: every contender needs an id and the bake-off id")
		}
		if t.CreatedAt.IsZero() {
			t.CreatedAt = b.CreatedAt
		}
		if t.UpdatedAt.IsZero() {
			t.UpdatedAt = t.CreatedAt
		}
		if t.Status == "" {
			t.Status = model.TaskQueued
		}
		ids = append(ids, t.ID)
		taskIDs[t.ID] = true
	}
	copyIDs := make(map[string]bool)
	for taskID, copies := range imageCopies {
		if !taskIDs[taskID] {
			return errors.New("store: create bake-off: image copy names a non-contender")
		}
		for _, copy := range copies {
			if copy.ID == "" || copy.SourceID == "" || copyIDs[copy.ID] {
				return errors.New("store: create bake-off: every image copy needs a unique id and a source id")
			}
			copyIDs[copy.ID] = true
		}
	}
	if len(imageCopies) > 0 {
		for _, t := range tasks {
			copies := imageCopies[t.ID]
			if len(copies) != len(t.ImageRefs) {
				return errors.New("store: create bake-off: every contender image ref needs one private copy")
			}
			for i, copy := range copies {
				if t.ImageRefs[i].ID != copy.ID {
					return errors.New("store: create bake-off: image copy id does not match the contender's ref")
				}
			}
		}
	}
	rawIDs, err := json.Marshal(ids)
	if err != nil {
		return wrapID("create bake-off", b.ID, err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("create bake-off", b.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bake_off (id, project_id, title, prompt, repo_path, issue_id,
		                      task_ids, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.ID, nullString(b.ProjectID), b.Title, b.Prompt, b.RepoPath,
		nullString(b.IssueID), string(rawIDs), toMillis(b.CreatedAt),
		toMillis(b.UpdatedAt)); err != nil {
		return wrapID("create bake-off", b.ID, err)
	}
	for _, t := range tasks {
		for _, imageCopy := range imageCopies[t.ID] {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO image (id, project_id, task_id, name, mime, size, data, created_at)
				SELECT ?, project_id, ?, name, mime, size, data, ? FROM image WHERE id = ?`,
				imageCopy.ID, t.ID, toMillis(b.CreatedAt), imageCopy.SourceID)
			if err != nil {
				return wrapID("create bake-off image", imageCopy.ID, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return wrapID("create bake-off image", imageCopy.ID, err)
			}
			if n != 1 {
				return fmt.Errorf("store: create bake-off: source image %q not found", imageCopy.SourceID)
			}
		}
		if err := insertTask(ctx, tx, t); err != nil {
			return wrapID("create bake-off contender", t.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrapID("create bake-off", b.ID, err)
	}
	return nil
}

// GetBakeOff returns one bake-off.
func (s *Store) GetBakeOff(ctx context.Context, id string) (*model.BakeOff, error) {
	b, err := scanBakeOff(s.db.QueryRowContext(ctx,
		`SELECT `+bakeOffColumns+` FROM bake_off WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get bake-off", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get bake-off", id, err)
	}
	return b, nil
}

// ListBakeOffs returns bake-offs newest first. An empty projectID lists every
// project's.
func (s *Store) ListBakeOffs(ctx context.Context, projectID string, limit int) ([]model.BakeOff, error) {
	return listBakeOffs(ctx, s.db, projectID, limit, "")
}

// OpenBakeOffs returns the bake-offs no human has decided yet, newest first.
// An empty projectID lists every project's; limit <= 0 lists all.
func (s *Store) OpenBakeOffs(ctx context.Context, projectID string, limit int) ([]model.BakeOff, error) {
	return listBakeOffs(ctx, s.db, projectID, limit, "decision IS NULL")
}

// UnannouncedBakeOffs returns the undecided bake-offs whose "ready to
// compare" notification has not gone out, newest first.
func (s *Store) UnannouncedBakeOffs(ctx context.Context) ([]model.BakeOff, error) {
	return listBakeOffs(ctx, s.db, "", 0, "decision IS NULL AND ready_at IS NULL")
}

// listBakeOffs lists bake-offs newest first. cond is a fixed SQL condition,
// never user input.
func listBakeOffs(ctx context.Context, q sqlQueryer, projectID string, limit int, cond string) ([]model.BakeOff, error) {
	if limit <= 0 {
		limit = -1
	}
	query := `SELECT ` + bakeOffColumns + ` FROM bake_off`
	var (
		where []string
		args  []any
	)
	if projectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, projectID)
	}
	if cond != "" {
		where = append(where, cond)
	}
	if len(where) > 0 {
		query += ` WHERE ` + strings.Join(where, " AND ")
	}
	query += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list bake-offs", err)
	}
	defer rows.Close()
	var out []model.BakeOff
	for rows.Next() {
		b, err := scanBakeOff(rows)
		if err != nil {
			return nil, wrap("list bake-offs", err)
		}
		out = append(out, *b)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list bake-offs", err)
	}
	return out, nil
}

// SetBakeOffDecision records a keep or close once. It reports false when the
// bake-off already has a decision (or no longer exists), and never overwrites
// one. A close has no kept task or kept_at; decision.decided_at timestamps both
// outcomes. decision IS NULL is the once-only guard for both outcomes. Closed
// must agree with whether TaskID names a kept contender.
func (s *Store) SetBakeOffDecision(ctx context.Context, id string, d model.BakeOffDecision, at time.Time) (bool, error) {
	// A decision either closes without a task or keeps a named contender.
	if d.Closed == (d.TaskID != "") {
		return false, errors.New("store: decide bake-off: a close cannot name a task and a keep must name one")
	}
	if d.Discarded == nil {
		d.Discarded = []model.BakeOffDiscard{}
	}
	at = at.Truncate(time.Millisecond)
	d.DecidedAt = &at
	var keptID, keptAt any
	if !d.Closed {
		keptID = d.TaskID
		keptAt = toMillis(at)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return false, wrapID("decide bake-off", id, err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE bake_off SET kept_task_id = ?, kept_at = ?, decision = ?, updated_at = ?
		WHERE id = ? AND decision IS NULL`,
		keptID, keptAt, string(raw), toMillis(at), id)
	if err != nil {
		return false, wrapID("decide bake-off", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("keep bake-off", id, err)
	}
	return n == 1, nil
}

// ClaimBakeOffReady records that an undecided bake-off is ready to compare.
// It reports true only for the call that recorded it, so its notification
// goes out once even across a restart.
func (s *Store) ClaimBakeOffReady(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE bake_off SET ready_at = ? WHERE id = ? AND ready_at IS NULL AND decision IS NULL`,
		toMillis(at), id)
	if err != nil {
		return false, wrapID("claim bake-off ready", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("claim bake-off ready", id, err)
	}
	return n == 1, nil
}

// BakeOffTasks returns the contenders that still exist of the given
// bake-offs, by bake-off id. Each task carries only what its lamp, its name
// and its owner need: ids, project, title, status, agent configuration,
// creator and times. The brief and the context stay unread, so a long list
// stays cheap.
func (s *Store) BakeOffTasks(ctx context.Context, bakeOffIDs []string) (map[string][]model.Task, error) {
	out := make(map[string][]model.Task, len(bakeOffIDs))
	for start := 0; start < len(bakeOffIDs); start += deleteChunk {
		chunk := bakeOffIDs[start:min(start+deleteChunk, len(bakeOffIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, `
			SELECT id, bake_off_id, COALESCE(project_id, ''), title, status, agent_kind,
			       COALESCE(agent_model, ''), COALESCE(agent_effort, ''), COALESCE(agent_account, ''),
			       COALESCE(created_by_user_id, ''), COALESCE(created_by_task_id, ''),
			       created_at, updated_at
			FROM task WHERE bake_off_id IN (`+placeholders(len(chunk))+`)
			ORDER BY created_at, rowid`, args...)
		if err != nil {
			return nil, wrap("bake-off tasks", err)
		}
		for rows.Next() {
			var (
				t                  model.Task
				created, updatedAt int64
			)
			if err := rows.Scan(&t.ID, &t.BakeOffID, &t.ProjectID, &t.Title, &t.Status, &t.AgentKind,
				&t.AgentModel, &t.AgentEffort, &t.AgentAccount, &t.CreatedByUserID, &t.CreatedByTaskID,
				&created, &updatedAt); err != nil {
				rows.Close()
				return nil, wrap("bake-off tasks", err)
			}
			t.CreatedAt, t.UpdatedAt = fromMillis(created), fromMillis(updatedAt)
			out[t.BakeOffID] = append(out[t.BakeOffID], t)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, wrap("bake-off tasks", err)
		}
	}
	return out, nil
}

// SetBakeOffIssue records the issue the contenders now share ("" for none).
func (s *Store) SetBakeOffIssue(ctx context.Context, id, issueID string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE bake_off SET issue_id = ?, updated_at = ? WHERE id = ?`,
		nullString(issueID), toMillis(time.Now().UTC()), id); err != nil {
		return wrapID("set bake-off issue", id, err)
	}
	return nil
}

func scanBakeOff(sc rowScanner) (*model.BakeOff, error) {
	var (
		b            model.BakeOff
		idsJSON      string
		keptAt       sql.NullInt64
		decisionJSON string
		readyAt      sql.NullInt64
		createdAt    int64
		updatedAt    int64
	)
	if err := sc.Scan(&b.ID, &b.ProjectID, &b.Title, &b.Prompt, &b.RepoPath,
		&b.IssueID, &idsJSON, &b.KeptTaskID, &keptAt, &decisionJSON,
		&readyAt, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(idsJSON), &b.TaskIDs); err != nil || b.TaskIDs == nil {
		b.TaskIDs = []string{}
	}
	if strings.TrimSpace(decisionJSON) != "" {
		var d model.BakeOffDecision
		if err := json.Unmarshal([]byte(decisionJSON), &d); err == nil {
			if d.Discarded == nil {
				d.Discarded = []model.BakeOffDiscard{}
			}
			b.Decision = &d
		}
	}
	b.KeptAt = timePtrFromNull(keptAt)
	b.ReadyAt = timePtrFromNull(readyAt)
	b.CreatedAt = fromMillis(createdAt)
	b.UpdatedAt = fromMillis(updatedAt)
	return &b, nil
}

// deleteOrphanBakeOffs removes the bake-offs among ids that no task links to
// any more. deleteTaskRows calls it after deleting tasks, so a bake-off goes
// with its last contender.
func deleteOrphanBakeOffs(ctx context.Context, tx *sql.Tx, ids []string) error {
	for start := 0; start < len(ids); start += deleteChunk {
		chunk := ids[start:min(start+deleteChunk, len(ids))]
		args, items := make([]any, len(chunk)), make([]any, len(chunk))
		for i, id := range chunk {
			args[i], items[i] = id, model.NotificationBakeOffPrefix+id
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM bake_off WHERE id IN (`+placeholders(len(chunk))+`)
			  AND NOT EXISTS (SELECT 1 FROM task WHERE task.bake_off_id = bake_off.id)`,
			args...); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM notification_read
			WHERE item IN (`+placeholders(len(chunk))+`)
			  AND NOT EXISTS (SELECT 1 FROM bake_off WHERE notification_read.item = '`+model.NotificationBakeOffPrefix+`' || bake_off.id)`,
			items...); err != nil {
			return err
		}
	}
	return nil
}

// bakeOffIDsOf returns the distinct bake-offs the given tasks belong to.
func bakeOffIDsOf(ctx context.Context, tx *sql.Tx, taskIDs []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for start := 0; start < len(taskIDs); start += deleteChunk {
		chunk := taskIDs[start:min(start+deleteChunk, len(taskIDs))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT DISTINCT bake_off_id FROM task
			WHERE bake_off_id IS NOT NULL AND id IN (`+placeholders(len(chunk))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// WaitSpan is one stretch a task spent waiting on the human: needs input or
// review. Open reports that the task is still waiting (End is now).
type WaitSpan struct {
	State      model.TaskStatus
	Start, End time.Time
	Open       bool
}

// TaskWaitSpans reconstructs, from the timeline, the stretches each task
// spent waiting on the human. It reads the same signals as the insights
// page's waiting figures (see waitSignalSQL), for a fixed set of tasks.
func (s *Store) TaskWaitSpans(ctx context.Context, taskIDs []string, now time.Time) (map[string][]WaitSpan, error) {
	out := make(map[string][]WaitSpan, len(taskIDs))
	if len(taskIDs) == 0 {
		return out, nil
	}
	args := make([]any, len(taskIDs))
	for i, id := range taskIDs {
		args[i] = id
	}
	cte := `tk AS (SELECT id, status, updated_at FROM task WHERE id IN (` + placeholders(len(taskIDs)) + `))`

	type taskState struct {
		status  string
		updated int64
	}
	tasks := map[string]taskState{}
	rows, err := s.db.QueryContext(ctx, `WITH `+cte+` SELECT id, status, updated_at FROM tk`, args...)
	if err != nil {
		return nil, wrap("task wait spans", err)
	}
	for rows.Next() {
		var id string
		var ts taskState
		if err := rows.Scan(&id, &ts.status, &ts.updated); err != nil {
			rows.Close()
			return nil, wrap("task wait spans", err)
		}
		tasks[id] = ts
	}
	if err := rows.Close(); err != nil {
		return nil, wrap("task wait spans", err)
	}
	if len(tasks) == 0 {
		return out, nil
	}
	rows, err = s.db.QueryContext(ctx, `WITH `+cte+waitSignalSQL, args...)
	if err != nil {
		return nil, wrap("task wait spans", err)
	}
	signals := map[string][]waitSignal{}
	for rows.Next() {
		var sig waitSignal
		if err := rows.Scan(&sig.taskID, &sig.at, &sig.seq, &sig.state, &sig.prior); err != nil {
			rows.Close()
			return nil, wrap("task wait spans", err)
		}
		signals[sig.taskID] = append(signals[sig.taskID], sig)
	}
	if err := rows.Close(); err != nil {
		return nil, wrap("task wait spans", err)
	}
	nowMS := toMillis(now)
	for id, ts := range tasks {
		sigs := signals[id]
		sort.Slice(sigs, func(i, j int) bool {
			if sigs[i].at != sigs[j].at {
				return sigs[i].at < sigs[j].at
			}
			return sigs[i].seq < sigs[j].seq
		})
		for _, occ := range taskWaits(sigs, ts.status, ts.updated, nowMS) {
			out[id] = append(out[id], WaitSpan{
				State: model.TaskStatus(occ.state),
				Start: fromMillis(occ.start),
				End:   fromMillis(occ.end),
				Open:  occ.open,
			})
		}
	}
	return out, nil
}
