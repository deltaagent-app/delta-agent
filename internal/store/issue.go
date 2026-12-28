package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// issueSelect reads an issue together with its project's identifier prefix.
// Every issue's project has an issue_project row: CreateIssue makes it.
const issueSelect = `SELECT issue.id, issue.project_id, issue.number, issue.title,
	issue.description, issue.status, issue.priority, issue.labels, issue.assignee,
	COALESCE(issue.parent_id, ''), issue.sort_order, issue.source,
	COALESCE(issue.source_task_id, ''), COALESCE(issue.source_trigger_id, ''),
	COALESCE(issue.fingerprint, ''), issue.created_at, issue.updated_at,
	issue.started_at, issue.completed_at, COALESCE(issue_project.prefix, ''),
	COALESCE(issue.external_provider, ''), COALESCE(issue.external_id, ''),
	COALESCE(issue.external_key, ''), COALESCE(issue.external_url, ''),
	COALESCE(issue.external_snapshot, ''), issue.external_synced_at,
	COALESCE(issue.tracker_held, '')
	FROM issue LEFT JOIN issue_project ON issue_project.project_id = issue.project_id`

// IssueFilter narrows ListIssues. Zero values mean no constraint; list
// fields match any of their values.
type IssueFilter struct {
	ProjectID  string
	Statuses   []model.IssueStatus
	Priorities []int
	// Labels match case-insensitively.
	Labels []string
	// Assignees are "me", "" (nobody), user ids or profile ids.
	Assignees []string
	// ParentID lists one issue's sub-issues; TopLevel lists issues without
	// a parent. Both empty means every issue.
	ParentID string
	TopLevel bool
	// Query is split on whitespace and every word must appear in the title
	// or the description (any order, ignoring case). The whole query also
	// matches the number when it reads as an identifier ("ABC-42", "#42",
	// "42").
	Query string
}

// IssueRefRow is the light shape of every issue in a project: enough to
// resolve parents, children, blockers and counts without loading bodies.
type IssueRefRow struct {
	model.IssueRef
	ParentID  string
	SortOrder float64
}

// IssueTaskRow is one task linked to an issue, in the narrow shape lists use.
type IssueTaskRow struct {
	IssueID   string
	ProfileID string
	Summary   model.IssueTaskSummary
}

// IssueProject is a project's issue numbering row.
type IssueProject struct {
	Prefix     string
	LastNumber int
}

// GetIssueProject returns the project's numbering row; found is false when
// the project has never had an issue or a prefix set.
func (s *Store) GetIssueProject(ctx context.Context, projectID string) (IssueProject, bool, error) {
	var p IssueProject
	err := s.db.QueryRowContext(ctx,
		`SELECT prefix, last_number FROM issue_project WHERE project_id = ?`, projectID).
		Scan(&p.Prefix, &p.LastNumber)
	if errors.Is(err, sql.ErrNoRows) {
		return IssueProject{}, false, nil
	}
	if err != nil {
		return IssueProject{}, false, wrapID("get issue project", projectID, err)
	}
	return p, true, nil
}

// SetIssuePrefix stores the project's identifier prefix, creating the
// numbering row when the project has none yet. Numbers are not touched.
func (s *Store) SetIssuePrefix(ctx context.Context, projectID, prefix string) error {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(prefix) == "" {
		return errors.New("store: set issue prefix: project and prefix are required")
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO issue_project (project_id, prefix, last_number) VALUES (?, ?, 0)
		ON CONFLICT(project_id) DO UPDATE SET prefix = excluded.prefix`,
		projectID, prefix); err != nil {
		return wrapID("set issue prefix", projectID, err)
	}
	return nil
}

// CreateIssue inserts an issue with the project's next number, ranked first
// in the project, and its blocker links, in one transaction. defaultPrefix
// seeds the project's numbering row on its first issue. When the issue has a
// fingerprint already filed by the same source task, nothing is written and
// the existing issue is returned with created false.
func (s *Store) CreateIssue(ctx context.Context, iss model.Issue, defaultPrefix string) (*model.Issue, bool, error) {
	if err := prepareIssue(&iss); err != nil {
		return nil, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, wrapID("create issue", iss.ID, err)
	}
	defer func() { _ = tx.Rollback() }()

	if iss.Fingerprint != "" && iss.SourceTaskID != "" {
		var existing string
		err := tx.QueryRowContext(ctx, `
			SELECT id FROM issue WHERE source_task_id = ? AND fingerprint = ?`,
			iss.SourceTaskID, iss.Fingerprint).Scan(&existing)
		switch {
		case err == nil:
			_ = tx.Rollback()
			found, err := s.GetIssue(ctx, existing)
			return found, false, err
		case !errors.Is(err, sql.ErrNoRows):
			return nil, false, wrapID("create issue", iss.ID, err)
		}
	}
	if err := insertIssue(ctx, tx, &iss, defaultPrefix); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, wrapID("create issue", iss.ID, err)
	}
	created, err := s.GetIssue(ctx, iss.ID)
	return created, true, err
}

// prepareIssue gives a new issue its id and defaults and validates it.
func prepareIssue(iss *model.Issue) error {
	if iss.ID == "" {
		id, err := newID("iss")
		if err != nil {
			return wrap("create issue", err)
		}
		iss.ID = id
	}
	if err := validateIssue(*iss); err != nil {
		return err
	}
	now := time.Now().UTC()
	if iss.CreatedAt.IsZero() {
		iss.CreatedAt = now
	}
	if iss.UpdatedAt.IsZero() {
		iss.UpdatedAt = iss.CreatedAt
	}
	if iss.Source == "" {
		iss.Source = model.IssueSourceHuman
	}
	return nil
}

// insertIssue numbers a prepared issue in its project, ranks it first and
// writes it with its blockers, inside tx.
func insertIssue(ctx context.Context, tx *sql.Tx, iss *model.Issue, defaultPrefix string) error {
	ext := externalArgs(iss.External)
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO issue_project (project_id, prefix, last_number)
		VALUES (?, ?, 0)`, iss.ProjectID, defaultPrefix); err != nil {
		return wrapID("create issue", iss.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE issue_project SET last_number = last_number + 1 WHERE project_id = ?`,
		iss.ProjectID); err != nil {
		return wrapID("create issue", iss.ID, err)
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT last_number FROM issue_project WHERE project_id = ?`, iss.ProjectID).
		Scan(&iss.Number); err != nil {
		return wrapID("create issue", iss.ID, err)
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(MIN(sort_order), 1) - 1 FROM issue WHERE project_id = ?`,
		iss.ProjectID).Scan(&iss.SortOrder); err != nil {
		return wrapID("create issue", iss.ID, err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO issue (id, project_id, number, title, description, status,
		                   priority, labels, assignee, parent_id, sort_order,
		                   source, source_task_id, source_trigger_id, fingerprint,
		                   created_at, updated_at, started_at, completed_at,
		                   external_provider, external_id, external_key,
		                   external_url, external_snapshot, external_synced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		iss.ID, iss.ProjectID, iss.Number, iss.Title, iss.Description,
		string(iss.Status), iss.Priority, encodeLabels(iss.Labels), iss.Assignee,
		nullString(iss.ParentID), iss.SortOrder, iss.Source,
		nullString(iss.SourceTaskID), nullString(iss.SourceTriggerID),
		nullString(iss.Fingerprint), toMillis(iss.CreatedAt), toMillis(iss.UpdatedAt),
		millisPtr(iss.StartedAt), millisPtr(iss.CompletedAt),
		ext.provider, ext.id, ext.key, ext.url, ext.snapshot, ext.syncedAt); err != nil {
		if isUniqueViolation(err) && iss.External != nil {
			return wrapID("create issue", iss.ID, ErrDuplicate)
		}
		return wrapID("create issue", iss.ID, err)
	}
	if err := replaceBlockers(ctx, tx, iss.ID, iss.BlockedBy, iss.CreatedAt); err != nil {
		return wrapID("create issue", iss.ID, err)
	}
	return nil
}

// GetIssue returns one issue with its blocker ids.
func (s *Store) GetIssue(ctx context.Context, id string) (*model.Issue, error) {
	row := s.db.QueryRowContext(ctx, issueSelect+` WHERE issue.id = ?`, id)
	iss, err := scanIssue(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get issue", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get issue", id, err)
	}
	blockers, err := s.IssueBlockersOf(ctx, id)
	if err != nil {
		return nil, err
	}
	iss.BlockedBy = blockers
	return iss, nil
}

// GetIssueByNumber returns the project's issue with that number.
func (s *Store) GetIssueByNumber(ctx context.Context, projectID string, number int) (*model.Issue, error) {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM issue WHERE project_id = ? AND number = ?`, projectID, number).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get issue", strconv.Itoa(number), ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get issue", strconv.Itoa(number), err)
	}
	return s.GetIssue(ctx, id)
}

// ListIssues returns the issues matching f in rank order (sort_order, then
// creation), each with its blocker ids.
func (s *Store) ListIssues(ctx context.Context, f IssueFilter) ([]model.Issue, error) {
	var (
		where []string
		args  []any
	)
	if f.ProjectID != "" {
		where = append(where, "issue.project_id = ?")
		args = append(args, f.ProjectID)
	}
	if len(f.Statuses) > 0 {
		where = append(where, "issue.status IN ("+placeholders(len(f.Statuses))+")")
		for _, st := range f.Statuses {
			args = append(args, string(st))
		}
	}
	if len(f.Priorities) > 0 {
		where = append(where, "issue.priority IN ("+placeholders(len(f.Priorities))+")")
		for _, p := range f.Priorities {
			args = append(args, p)
		}
	}
	if len(f.Assignees) > 0 {
		where = append(where, "issue.assignee IN ("+placeholders(len(f.Assignees))+")")
		for _, a := range f.Assignees {
			args = append(args, a)
		}
	}
	if len(f.Labels) > 0 {
		where = append(where, `EXISTS (SELECT 1 FROM json_each(issue.labels)
			WHERE lower(json_each.value) IN (`+placeholders(len(f.Labels))+`))`)
		for _, l := range f.Labels {
			args = append(args, strings.ToLower(strings.TrimSpace(l)))
		}
	}
	switch {
	case f.ParentID != "":
		where = append(where, "issue.parent_id = ?")
		args = append(args, f.ParentID)
	case f.TopLevel:
		where = append(where, "issue.parent_id IS NULL")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		words := strings.Fields(q)
		parts := make([]string, 0, len(words))
		for _, w := range words {
			like := "%" + escapeLike(w) + "%"
			parts = append(parts, `(issue.title LIKE ? ESCAPE '\' OR issue.description LIKE ? ESCAPE '\')`)
			args = append(args, like, like)
		}
		cond := "(" + strings.Join(parts, " AND ")
		if n, ok := identifierNumber(q); ok {
			cond += ` OR issue.number = ?`
			args = append(args, n)
		}
		where = append(where, cond+")")
	}
	query := issueSelect
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY issue.sort_order ASC, issue.created_at ASC, issue.id ASC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list issues", err)
	}
	defer rows.Close()
	out := make([]model.Issue, 0)
	for rows.Next() {
		iss, err := scanIssue(rows)
		if err != nil {
			return nil, wrap("list issues", err)
		}
		out = append(out, *iss)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list issues", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	blockers, err := s.projectBlockers(ctx, f.ProjectID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].BlockedBy = append([]string{}, blockers[out[i].ID]...)
	}
	return out, nil
}

// UpdateIssue writes an issue's mutable fields. The number, project, source
// and creation time never change; blockers have their own write.
func (s *Store) UpdateIssue(ctx context.Context, iss model.Issue) (*model.Issue, error) {
	if err := updateIssue(ctx, s.db, iss); err != nil {
		return nil, err
	}
	return s.GetIssue(ctx, iss.ID)
}

// updateIssue is UpdateIssue with ex.
func updateIssue(ctx context.Context, ex sqlExecer, iss model.Issue) error {
	if iss.ID == "" {
		return errors.New("store: update issue: id is required")
	}
	if err := validateIssue(iss); err != nil {
		return err
	}
	updatedAt := iss.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := ex.ExecContext(ctx, `
		UPDATE issue
		SET title = ?, description = ?, status = ?, priority = ?, labels = ?,
		    assignee = ?, parent_id = ?, sort_order = ?, started_at = ?,
		    completed_at = ?, updated_at = ?
		WHERE id = ?`,
		iss.Title, iss.Description, string(iss.Status), iss.Priority,
		encodeLabels(iss.Labels), iss.Assignee, nullString(iss.ParentID),
		iss.SortOrder, millisPtr(iss.StartedAt), millisPtr(iss.CompletedAt),
		toMillis(updatedAt), iss.ID)
	if err != nil {
		return wrapID("update issue", iss.ID, err)
	}
	return rowsAffected(res, "update issue", iss.ID)
}

// SetIssueBlockers replaces the issues that block issueID.
func (s *Store) SetIssueBlockers(ctx context.Context, issueID string, blockedBy []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("set issue blockers", issueID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := replaceBlockers(ctx, tx, issueID, blockedBy, time.Now().UTC()); err != nil {
		return wrapID("set issue blockers", issueID, err)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("set issue blockers", issueID, err)
	}
	return nil
}

// IssueBlockersOf returns the ids of the issues that block issueID, oldest
// link first.
func (s *Store) IssueBlockersOf(ctx context.Context, issueID string) ([]string, error) {
	return s.blockerColumn(ctx, `SELECT blocked_by_id FROM issue_blocker
		WHERE issue_id = ? ORDER BY created_at ASC, blocked_by_id ASC`, issueID)
}

// IssueBlocking returns the ids of the issues issueID blocks.
func (s *Store) IssueBlocking(ctx context.Context, issueID string) ([]string, error) {
	return s.blockerColumn(ctx, `SELECT issue_id FROM issue_blocker
		WHERE blocked_by_id = ? ORDER BY created_at ASC, issue_id ASC`, issueID)
}

func (s *Store) blockerColumn(ctx context.Context, query, issueID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, issueID)
	if err != nil {
		return nil, wrapID("issue blockers", issueID, err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrapID("issue blockers", issueID, err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("issue blockers", issueID, err)
	}
	return out, nil
}

// ProjectBlockers maps every blocked issue of a project to its blockers.
func (s *Store) ProjectBlockers(ctx context.Context, projectID string) (map[string][]string, error) {
	return s.projectBlockers(ctx, projectID)
}

func (s *Store) projectBlockers(ctx context.Context, projectID string) (map[string][]string, error) {
	query := `SELECT issue_blocker.issue_id, issue_blocker.blocked_by_id
		FROM issue_blocker JOIN issue ON issue.id = issue_blocker.issue_id`
	var args []any
	if projectID != "" {
		query += ` WHERE issue.project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY issue_blocker.created_at ASC, issue_blocker.blocked_by_id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("project blockers", err)
	}
	defer rows.Close()
	out := make(map[string][]string)
	for rows.Next() {
		var issueID, by string
		if err := rows.Scan(&issueID, &by); err != nil {
			return nil, wrap("project blockers", err)
		}
		out[issueID] = append(out[issueID], by)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("project blockers", err)
	}
	return out, nil
}

// DeleteIssue removes an issue in one transaction: its tasks keep their
// history with issue_id cleared, its sub-issues become top-level and its
// blocker links in both directions are dropped. Activity events stay.
func (s *Store) DeleteIssue(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete issue", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := deleteIssueRows(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete issue", id, err)
	}
	return nil
}

// deleteIssueRows is DeleteIssue inside tx.
func deleteIssueRows(ctx context.Context, tx *sql.Tx, id string) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM issue WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete issue", id, err)
	}
	if err := rowsAffected(res, "delete issue", id); err != nil {
		return err
	}
	for _, stmt := range []string{
		`UPDATE task SET issue_id = NULL WHERE issue_id = ?`,
		`UPDATE issue SET parent_id = NULL WHERE parent_id = ?`,
		`DELETE FROM issue_blocker WHERE issue_id = ?1 OR blocked_by_id = ?1`,
		`DELETE FROM issue_comment WHERE issue_id = ?`,
		// The text an Agent's change replaced goes with the issue.
		`UPDATE event SET payload = json_remove(payload, '$.was') WHERE issue_id = ? AND type = 'issue.updated'`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return wrapID("delete issue", id, err)
		}
	}
	return nil
}

// RenumberIssueRanks rewrites a project's sort_order as 1, 2, 3, … in the
// current rank order. Moving an issue between two neighbours halves the gap;
// this restores room once a gap gets too small to split.
func (s *Store) RenumberIssueRanks(ctx context.Context, projectID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("renumber issue ranks", projectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT id FROM issue WHERE project_id = ?
		ORDER BY sort_order ASC, created_at ASC, id ASC`, projectID)
	if err != nil {
		return wrapID("renumber issue ranks", projectID, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return wrapID("renumber issue ranks", projectID, err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return wrapID("renumber issue ranks", projectID, err)
	}
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx,
			`UPDATE issue SET sort_order = ? WHERE id = ?`, float64(i+1), id); err != nil {
			return wrapID("renumber issue ranks", projectID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrapID("renumber issue ranks", projectID, err)
	}
	return nil
}

// ProjectIssueRefs returns the light shape of every issue in a project, in
// rank order.
func (s *Store) ProjectIssueRefs(ctx context.Context, projectID string) ([]IssueRefRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT issue.id, issue.number, issue.title, issue.status, issue.priority,
		       COALESCE(issue.parent_id, ''), COALESCE(issue_project.prefix, ''),
		       issue.sort_order
		FROM issue LEFT JOIN issue_project ON issue_project.project_id = issue.project_id
		WHERE issue.project_id = ?
		ORDER BY issue.sort_order ASC, issue.created_at ASC, issue.id ASC`, projectID)
	if err != nil {
		return nil, wrapID("project issue refs", projectID, err)
	}
	defer rows.Close()
	out := make([]IssueRefRow, 0)
	for rows.Next() {
		var (
			r      IssueRefRow
			number int
			status string
			prefix string
		)
		if err := rows.Scan(&r.ID, &number, &r.Title, &status, &r.Priority,
			&r.ParentID, &prefix, &r.SortOrder); err != nil {
			return nil, wrapID("project issue refs", projectID, err)
		}
		r.Status = model.IssueStatus(status)
		r.Identifier = IssueIdentifier(prefix, number)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("project issue refs", projectID, err)
	}
	return out, nil
}

// IssueTaskRows returns the tasks linked to the project's issues (or to one
// issue when issueID is set), newest first, in the narrow list shape.
func (s *Store) IssueTaskRows(ctx context.Context, projectID, issueID string) ([]IssueTaskRow, error) {
	query := `SELECT task.id, task.issue_id, task.title, task.status, task.agent_kind,
		COALESCE(task.profile_id, ''), COALESCE(task.parent_id, ''),
		COALESCE(task.subtask_key, ''), task.created_at, task.updated_at
		FROM task`
	var args []any
	if issueID != "" {
		query += ` WHERE task.issue_id = ?`
		args = append(args, issueID)
	} else {
		query += ` WHERE task.issue_id IN (SELECT id FROM issue WHERE project_id = ?)`
		args = append(args, projectID)
	}
	query += ` ORDER BY task.created_at DESC, task.id DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("issue tasks", err)
	}
	defer rows.Close()
	out := make([]IssueTaskRow, 0)
	for rows.Next() {
		var (
			r                    IssueTaskRow
			status               string
			createdAt, updatedAt int64
		)
		if err := rows.Scan(&r.Summary.ID, &r.IssueID, &r.Summary.Title, &status,
			&r.Summary.AgentKind, &r.ProfileID, &r.Summary.ParentID,
			&r.Summary.SubtaskKey, &createdAt, &updatedAt); err != nil {
			return nil, wrap("issue tasks", err)
		}
		r.Summary.Status = model.TaskStatus(status)
		r.Summary.CreatedAt = fromMillis(createdAt)
		r.Summary.UpdatedAt = fromMillis(updatedAt)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("issue tasks", err)
	}
	return out, nil
}

// SetTaskIssue links a task to an issue, or unlinks it when issueID is "".
func (s *Store) SetTaskIssue(ctx context.Context, taskID, issueID string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE task SET issue_id = ? WHERE id = ?`, nullString(issueID), taskID)
	if err != nil {
		return wrapID("set task issue", taskID, err)
	}
	return rowsAffected(res, "set task issue", taskID)
}

// ProjectIssueLabels returns the labels of a project's issues, most used
// first. Labels that differ only in case are one label, spelled as first
// seen in rank order.
func (s *Store) ProjectIssueLabels(ctx context.Context, projectID string) ([]model.IssueLabel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT labels FROM issue WHERE project_id = ?
		ORDER BY sort_order ASC, created_at ASC`, projectID)
	if err != nil {
		return nil, wrapID("issue labels", projectID, err)
	}
	defer rows.Close()
	index := make(map[string]int)
	out := make([]model.IssueLabel, 0)
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, wrapID("issue labels", projectID, err)
		}
		for _, label := range decodeLabels(raw) {
			key := strings.ToLower(label)
			if i, ok := index[key]; ok {
				out[i].Count++
				continue
			}
			index[key] = len(out)
			out = append(out, model.IssueLabel{Name: label, Count: 1})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("issue labels", projectID, err)
	}
	sortLabels(out)
	return out, nil
}

func sortLabels(labels []model.IssueLabel) {
	// Insertion sort: label lists are short and the order must be stable.
	for i := 1; i < len(labels); i++ {
		for j := i; j > 0; j-- {
			a, b := labels[j-1], labels[j]
			if a.Count > b.Count || (a.Count == b.Count && strings.ToLower(a.Name) <= strings.ToLower(b.Name)) {
				break
			}
			labels[j-1], labels[j] = b, a
		}
	}
}

// --- saved views -----------------------------------------------------------

const issueViewColumns = `id, project_id, name, layout, group_by, filters,
	created_at, updated_at`

// CreateIssueView inserts a saved view.
func (s *Store) CreateIssueView(ctx context.Context, v model.IssueView) (*model.IssueView, error) {
	if v.ID == "" {
		id, err := newID("ivw")
		if err != nil {
			return nil, wrap("create issue view", err)
		}
		v.ID = id
	}
	if strings.TrimSpace(v.Name) == "" || strings.TrimSpace(v.ProjectID) == "" {
		return nil, errors.New("store: issue view: name and project are required")
	}
	now := time.Now().UTC()
	if v.CreatedAt.IsZero() {
		v.CreatedAt = now
	}
	if v.UpdatedAt.IsZero() {
		v.UpdatedAt = v.CreatedAt
	}
	filters, err := json.Marshal(v.Filters)
	if err != nil {
		return nil, wrapID("create issue view", v.ID, err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO issue_view (`+issueViewColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.ProjectID, v.Name, v.Layout, v.GroupBy, string(filters),
		toMillis(v.CreatedAt), toMillis(v.UpdatedAt)); err != nil {
		return nil, wrapID("create issue view", v.ID, err)
	}
	return s.GetIssueView(ctx, v.ID)
}

// GetIssueView returns one saved view.
func (s *Store) GetIssueView(ctx context.Context, id string) (*model.IssueView, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+issueViewColumns+` FROM issue_view WHERE id = ?`, id)
	v, err := scanIssueView(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get issue view", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get issue view", id, err)
	}
	return v, nil
}

// ListIssueViews returns a project's saved views by name.
func (s *Store) ListIssueViews(ctx context.Context, projectID string) ([]model.IssueView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+issueViewColumns+` FROM issue_view
		WHERE project_id = ? ORDER BY name COLLATE NOCASE ASC, id ASC`, projectID)
	if err != nil {
		return nil, wrapID("list issue views", projectID, err)
	}
	defer rows.Close()
	out := make([]model.IssueView, 0)
	for rows.Next() {
		v, err := scanIssueView(rows)
		if err != nil {
			return nil, wrapID("list issue views", projectID, err)
		}
		out = append(out, *v)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list issue views", projectID, err)
	}
	return out, nil
}

// UpdateIssueView replaces a saved view's name, layout, grouping and filters.
func (s *Store) UpdateIssueView(ctx context.Context, v model.IssueView) (*model.IssueView, error) {
	if strings.TrimSpace(v.Name) == "" {
		return nil, errors.New("store: issue view: name is required")
	}
	filters, err := json.Marshal(v.Filters)
	if err != nil {
		return nil, wrapID("update issue view", v.ID, err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE issue_view SET name = ?, layout = ?, group_by = ?, filters = ?, updated_at = ?
		WHERE id = ?`,
		v.Name, v.Layout, v.GroupBy, string(filters), toMillis(time.Now().UTC()), v.ID)
	if err != nil {
		return nil, wrapID("update issue view", v.ID, err)
	}
	if err := rowsAffected(res, "update issue view", v.ID); err != nil {
		return nil, err
	}
	return s.GetIssueView(ctx, v.ID)
}

// DeleteIssueView removes a saved view.
func (s *Store) DeleteIssueView(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM issue_view WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete issue view", id, err)
	}
	return rowsAffected(res, "delete issue view", id)
}

func scanIssueView(sc rowScanner) (*model.IssueView, error) {
	var (
		v                    model.IssueView
		filters              string
		createdAt, updatedAt int64
	)
	if err := sc.Scan(&v.ID, &v.ProjectID, &v.Name, &v.Layout, &v.GroupBy,
		&filters, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	if filters != "" {
		// A filter the current model does not know is dropped, not fatal.
		_ = json.Unmarshal([]byte(filters), &v.Filters)
	}
	v.CreatedAt = fromMillis(createdAt)
	v.UpdatedAt = fromMillis(updatedAt)
	return &v, nil
}

// --- helpers ---------------------------------------------------------------

// IssueIdentifier renders "ABC-42". A project without a prefix (only
// possible for rows written outside CreateIssue) falls back to "#42".
func IssueIdentifier(prefix string, number int) string {
	if prefix == "" {
		return "#" + strconv.Itoa(number)
	}
	return prefix + "-" + strconv.Itoa(number)
}

// identifierNumber reads "ABC-42", "#42" or "42" as 42.
func identifierNumber(q string) (int, bool) {
	q = strings.TrimSpace(q)
	if i := strings.LastIndexByte(q, '-'); i >= 0 {
		q = q[i+1:]
	}
	q = strings.TrimPrefix(q, "#")
	if q == "" {
		return 0, false
	}
	n, err := strconv.Atoi(q)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func validateIssue(iss model.Issue) error {
	if strings.TrimSpace(iss.ProjectID) == "" {
		return errors.New("store: issue: project is required")
	}
	if strings.TrimSpace(iss.Title) == "" {
		return errors.New("store: issue: title is required")
	}
	if !iss.Status.Valid() {
		return errors.New("store: issue: unknown status " + string(iss.Status))
	}
	if iss.Priority < model.PriorityNone || iss.Priority > model.PriorityLow {
		return errors.New("store: issue: priority must be 0-4")
	}
	if iss.ParentID != "" && iss.ParentID == iss.ID {
		return errors.New("store: issue: an issue cannot be its own parent")
	}
	return nil
}

func replaceBlockers(ctx context.Context, tx *sql.Tx, issueID string, blockedBy []string, at time.Time) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM issue_blocker WHERE issue_id = ?`, issueID); err != nil {
		return err
	}
	for i, by := range blockedBy {
		if by == "" || by == issueID {
			continue
		}
		// Keep the given order: created_at orders the list.
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO issue_blocker (issue_id, blocked_by_id, created_at)
			VALUES (?, ?, ?)`, issueID, by, toMillis(at)+int64(i)); err != nil {
			return err
		}
	}
	return nil
}

func scanIssue(sc rowScanner) (*model.Issue, error) {
	var (
		iss                  model.Issue
		status               string
		labels               string
		prefix               string
		createdAt, updatedAt int64
		startedAt, completed sql.NullInt64
		ext                  model.IssueExternal
		extSynced            sql.NullInt64
		held                 string
	)
	if err := sc.Scan(&iss.ID, &iss.ProjectID, &iss.Number, &iss.Title,
		&iss.Description, &status, &iss.Priority, &labels, &iss.Assignee,
		&iss.ParentID, &iss.SortOrder, &iss.Source, &iss.SourceTaskID,
		&iss.SourceTriggerID, &iss.Fingerprint, &createdAt, &updatedAt,
		&startedAt, &completed, &prefix, &ext.Provider, &ext.ID, &ext.Key,
		&ext.URL, &ext.Snapshot, &extSynced, &held); err != nil {
		return nil, err
	}
	if ext.ID != "" {
		ext.SyncedAt = timePtrFromNull(extSynced)
		iss.External = &ext
	}
	iss.Status = model.IssueStatus(status)
	iss.Labels = decodeLabels(labels)
	if held != "" {
		_ = json.Unmarshal([]byte(held), &iss.TrackerHeld)
		iss.HeldFields = iss.ActiveHeldFields()
	}
	iss.Identifier = IssueIdentifier(prefix, iss.Number)
	iss.BlockedBy = []string{}
	iss.CreatedAt = fromMillis(createdAt)
	iss.UpdatedAt = fromMillis(updatedAt)
	iss.StartedAt = timePtrFromNull(startedAt)
	iss.CompletedAt = timePtrFromNull(completed)
	return &iss, nil
}

func encodeLabels(labels []string) string {
	if len(labels) == 0 {
		return "[]"
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func decodeLabels(raw string) []string {
	out := []string{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		out = []string{}
	}
	return out
}

func rowsAffected(res sql.Result, operation, id string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID(operation, id, err)
	}
	if n == 0 {
		return wrapID(operation, id, ErrNotFound)
	}
	return nil
}
