package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const issueCommentColumns = `id, issue_id, source, author, body, COALESCE(task_id, ''),
	COALESCE(external_provider, ''), COALESCE(external_id, ''), COALESCE(external_url, ''),
	pushed_at, created_at, updated_at`

// maxIssueComments bounds the comments one issue lists.
const maxIssueComments = 500

func scanIssueComment(sc rowScanner) (*model.IssueComment, error) {
	var (
		c                    model.IssueComment
		provider, extID, url string
		pushed               sql.NullInt64
		createdAt, updatedAt int64
	)
	if err := sc.Scan(&c.ID, &c.IssueID, &c.Source, &c.Author, &c.Body, &c.TaskID,
		&provider, &extID, &url, &pushed, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	if extID != "" {
		c.External = &model.CommentExternal{Provider: provider, ID: extID, URL: url}
	}
	c.PushedAt = timePtrFromNull(pushed)
	c.CreatedAt = fromMillis(createdAt)
	c.UpdatedAt = fromMillis(updatedAt)
	return &c, nil
}

// CreateIssueComment stores a new comment. A pulled comment whose tracker id
// the issue already holds is ErrDuplicate.
func (s *Store) CreateIssueComment(ctx context.Context, c model.IssueComment) (*model.IssueComment, error) {
	if err := insertIssueComment(ctx, s.db, &c); err != nil {
		return nil, err
	}
	return s.GetIssueComment(ctx, c.ID)
}

// insertIssueComment writes a comment with ex and fills in its id and times.
func insertIssueComment(ctx context.Context, ex sqlExecer, c *model.IssueComment) error {
	if strings.TrimSpace(c.IssueID) == "" || (c.Source != model.CommentSourcePlatform && c.Source != model.CommentSourceTracker) {
		return errors.New("store: create issue comment: issue and source are required")
	}
	if c.ID == "" {
		id, err := newID("icm")
		if err != nil {
			return wrap("create issue comment", err)
		}
		c.ID = id
	}
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	var provider, extID, url any
	if c.External != nil && c.External.ID != "" {
		provider, extID, url = c.External.Provider, c.External.ID, c.External.URL
	}
	var taskID any
	if c.TaskID != "" {
		taskID = c.TaskID
	}
	if _, err := ex.ExecContext(ctx, `
		INSERT INTO issue_comment (id, issue_id, source, author, body, task_id,
		  external_provider, external_id, external_url, pushed_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.IssueID, c.Source, c.Author, c.Body, taskID, provider, extID, url,
		millisPtr(c.PushedAt), toMillis(c.CreatedAt), toMillis(c.UpdatedAt)); err != nil {
		if isUniqueViolation(err) {
			return wrapID("create issue comment", c.IssueID, ErrDuplicate)
		}
		return wrapID("create issue comment", c.IssueID, err)
	}
	return nil
}

// GetIssueComment returns one comment.
func (s *Store) GetIssueComment(ctx context.Context, id string) (*model.IssueComment, error) {
	c, err := scanIssueComment(s.db.QueryRowContext(ctx,
		`SELECT `+issueCommentColumns+` FROM issue_comment WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get issue comment", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get issue comment", id, err)
	}
	return c, nil
}

// GetIssueCommentByExternal returns the issue's comment whose tracker copy
// has the given id: a pulled comment, or a Delta Agent comment posted there.
func (s *Store) GetIssueCommentByExternal(ctx context.Context, issueID, provider, externalID string) (*model.IssueComment, error) {
	c, err := scanIssueComment(s.db.QueryRowContext(ctx, `SELECT `+issueCommentColumns+`
		FROM issue_comment WHERE issue_id = ? AND external_provider = ? AND external_id = ?`,
		issueID, provider, externalID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get issue comment by link", externalID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get issue comment by link", externalID, err)
	}
	return c, nil
}

// ListIssueComments returns an issue's comments, oldest first, at most the
// newest maxIssueComments.
func (s *Store) ListIssueComments(ctx context.Context, issueID string) ([]model.IssueComment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT * FROM (SELECT `+issueCommentColumns+`
		FROM issue_comment WHERE issue_id = ? ORDER BY created_at DESC, id DESC LIMIT ?)
		ORDER BY created_at ASC, id ASC`, issueID, maxIssueComments)
	if err != nil {
		return nil, wrapID("list issue comments", issueID, err)
	}
	defer rows.Close()
	out := []model.IssueComment{}
	for rows.Next() {
		c, err := scanIssueComment(rows)
		if err != nil {
			return nil, wrapID("list issue comments", issueID, err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list issue comments", issueID, err)
	}
	return out, nil
}

// ListPendingIssueComments returns the Delta Agent comments of one issue that
// have not been posted to the tracker yet, oldest first.
func (s *Store) ListPendingIssueComments(ctx context.Context, issueID string) ([]model.IssueComment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+issueCommentColumns+` FROM issue_comment
		WHERE issue_id = ? AND source = ? AND external_id IS NULL
		ORDER BY created_at ASC, id ASC`, issueID, model.CommentSourcePlatform)
	if err != nil {
		return nil, wrapID("list pending issue comments", issueID, err)
	}
	defer rows.Close()
	var out []model.IssueComment
	for rows.Next() {
		c, err := scanIssueComment(rows)
		if err != nil {
			return nil, wrapID("list pending issue comments", issueID, err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list pending issue comments", issueID, err)
	}
	return out, nil
}

// IssuesWithPendingComments returns the project's linked issues that hold a
// Delta Agent comment not yet posted to the tracker.
func (s *Store) IssuesWithPendingComments(ctx context.Context, projectID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT c.issue_id FROM issue_comment c
		JOIN issue i ON i.id = c.issue_id
		WHERE i.project_id = ? AND i.external_id IS NOT NULL
		  AND c.source = ? AND c.external_id IS NULL
		ORDER BY c.issue_id`, projectID, model.CommentSourcePlatform)
	if err != nil {
		return nil, wrapID("list issues with pending comments", projectID, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, wrapID("list issues with pending comments", projectID, err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list issues with pending comments", projectID, err)
	}
	return out, nil
}

// SetIssueCommentExternal records a Delta Agent comment's copy in the tracker
// after it was posted.
func (s *Store) SetIssueCommentExternal(ctx context.Context, id string, ext model.CommentExternal, pushedAt time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE issue_comment
		SET external_provider = ?, external_id = ?, external_url = ?, pushed_at = ?
		WHERE id = ?`, ext.Provider, ext.ID, ext.URL, toMillis(pushedAt), id)
	if err != nil {
		if isUniqueViolation(err) {
			return wrapID("set issue comment link", id, ErrDuplicate)
		}
		return wrapID("set issue comment link", id, err)
	}
	return rowsAffected(res, "set issue comment link", id)
}

// UpdateIssueCommentBody replaces a pulled comment's text after it was
// edited in the tracker.
func (s *Store) UpdateIssueCommentBody(ctx context.Context, id, body string, updatedAt time.Time) error {
	res, err := s.db.ExecContext(ctx, `UPDATE issue_comment SET body = ?, updated_at = ? WHERE id = ?`,
		body, toMillis(updatedAt), id)
	if err != nil {
		return wrapID("update issue comment", id, err)
	}
	return rowsAffected(res, "update issue comment", id)
}

func listAllIssueComments(ctx context.Context, q sqlQueryer) ([]model.IssueComment, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+issueCommentColumns+` FROM issue_comment
		ORDER BY issue_id ASC, created_at ASC, id ASC`)
	if err != nil {
		return nil, wrap("list issue comments", err)
	}
	defer rows.Close()
	out := []model.IssueComment{}
	for rows.Next() {
		c, err := scanIssueComment(rows)
		if err != nil {
			return nil, wrap("list issue comments", err)
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}
