package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const issueTrackerColumns = `project_id, provider, repo, base_url, token_secret,
	import, import_status, export, enabled, cursor, last_sync_at, last_error,
	created_at, updated_at, comment_cursor`

// extArgs are an issue link's column values; all NULL without a link.
type extArgs struct {
	provider, id, key, url, snapshot, syncedAt any
}

func externalArgs(ext *model.IssueExternal) extArgs {
	if ext == nil || ext.ID == "" {
		return extArgs{}
	}
	return extArgs{
		provider: ext.Provider, id: ext.ID, key: ext.Key, url: ext.URL,
		snapshot: ext.Snapshot, syncedAt: millisPtr(ext.SyncedAt),
	}
}

func scanIssueTracker(sc rowScanner) (*model.IssueTracker, error) {
	var (
		t                    model.IssueTracker
		imp, exp, enabled    int
		status               string
		cursor, lastSync     sql.NullInt64
		commentCursor        sql.NullInt64
		createdAt, updatedAt int64
	)
	if err := sc.Scan(&t.ProjectID, &t.Provider, &t.Repo, &t.BaseURL, &t.TokenSecret,
		&imp, &status, &exp, &enabled, &cursor, &lastSync, &t.LastError,
		&createdAt, &updatedAt, &commentCursor); err != nil {
		return nil, err
	}
	t.Import, t.Export, t.Enabled = imp != 0, exp != 0, enabled != 0
	t.ImportStatus = model.IssueStatus(status)
	t.Cursor = timePtrFromNull(cursor)
	t.LastSyncAt = timePtrFromNull(lastSync)
	t.CommentCursor = timePtrFromNull(commentCursor)
	t.CreatedAt = fromMillis(createdAt)
	t.UpdatedAt = fromMillis(updatedAt)
	return &t, nil
}

// GetIssueTracker returns the project's tracker link, ErrNotFound without one.
func (s *Store) GetIssueTracker(ctx context.Context, projectID string) (*model.IssueTracker, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+issueTrackerColumns+` FROM issue_tracker WHERE project_id = ?`, projectID)
	t, err := scanIssueTracker(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get issue tracker", projectID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get issue tracker", projectID, err)
	}
	return t, nil
}

// ListIssueTrackers returns every project's tracker link.
func (s *Store) ListIssueTrackers(ctx context.Context) ([]model.IssueTracker, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+issueTrackerColumns+` FROM issue_tracker ORDER BY project_id`)
	if err != nil {
		return nil, wrap("list issue trackers", err)
	}
	defer rows.Close()
	var out []model.IssueTracker
	for rows.Next() {
		t, err := scanIssueTracker(rows)
		if err != nil {
			return nil, wrap("list issue trackers", err)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list issue trackers", err)
	}
	return out, nil
}

// PutIssueTracker creates or replaces the project's tracker link. When the
// provider, repository or base URL changes, every issue link of the project
// is cleared and the cursor reset in the same transaction: the old ids name
// issues of another tracker.
func (s *Store) PutIssueTracker(ctx context.Context, t model.IssueTracker) (*model.IssueTracker, error) {
	if strings.TrimSpace(t.ProjectID) == "" || t.Provider == "" || t.Repo == "" {
		return nil, errors.New("store: put issue tracker: project, provider and repo are required")
	}
	now := time.Now().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("put issue tracker", t.ProjectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	prev, err := scanIssueTracker(tx.QueryRowContext(ctx,
		`SELECT `+issueTrackerColumns+` FROM issue_tracker WHERE project_id = ?`, t.ProjectID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		prev = nil
	case err != nil:
		return nil, wrapID("put issue tracker", t.ProjectID, err)
	}
	t.CreatedAt = now
	if prev != nil {
		t.CreatedAt = prev.CreatedAt
		t.Cursor, t.LastSyncAt, t.LastError = prev.Cursor, prev.LastSyncAt, prev.LastError
		t.CommentCursor = prev.CommentCursor
		if prev.Provider != t.Provider || prev.Repo != t.Repo || prev.BaseURL != t.BaseURL {
			t.Cursor, t.LastSyncAt, t.LastError, t.CommentCursor = nil, nil, "", nil
			t.CreatedAt = now
			if err := clearIssueLinks(ctx, tx, t.ProjectID); err != nil {
				return nil, wrapID("put issue tracker", t.ProjectID, err)
			}
		}
	}
	t.UpdatedAt = now
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO issue_tracker (`+issueTrackerColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET provider = excluded.provider,
		  repo = excluded.repo, base_url = excluded.base_url,
		  token_secret = excluded.token_secret, import = excluded.import,
		  import_status = excluded.import_status, export = excluded.export,
		  enabled = excluded.enabled, cursor = excluded.cursor,
		  last_sync_at = excluded.last_sync_at, last_error = excluded.last_error,
		  created_at = excluded.created_at, updated_at = excluded.updated_at,
		  comment_cursor = excluded.comment_cursor`,
		t.ProjectID, t.Provider, t.Repo, t.BaseURL, t.TokenSecret, boolInt(t.Import),
		string(t.ImportStatus), boolInt(t.Export), boolInt(t.Enabled),
		millisPtr(t.Cursor), millisPtr(t.LastSyncAt), t.LastError,
		toMillis(t.CreatedAt), toMillis(t.UpdatedAt), millisPtr(t.CommentCursor)); err != nil {
		return nil, wrapID("put issue tracker", t.ProjectID, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("put issue tracker", t.ProjectID, err)
	}
	return s.GetIssueTracker(ctx, t.ProjectID)
}

// DeleteIssueTracker removes the project's tracker link and clears every
// issue link of the project. The issues stay.
func (s *Store) DeleteIssueTracker(ctx context.Context, projectID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete issue tracker", projectID, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM issue_tracker WHERE project_id = ?`, projectID)
	if err != nil {
		return wrapID("delete issue tracker", projectID, err)
	}
	if err := rowsAffected(res, "delete issue tracker", projectID); err != nil {
		return err
	}
	if err := clearIssueLinks(ctx, tx, projectID); err != nil {
		return wrapID("delete issue tracker", projectID, err)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete issue tracker", projectID, err)
	}
	return nil
}

func clearIssueLinks(ctx context.Context, tx *sql.Tx, projectID string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE issue SET external_provider = NULL, external_id = NULL,
		  external_key = NULL, external_url = NULL, external_snapshot = NULL,
		  external_synced_at = NULL
		WHERE project_id = ? AND external_id IS NOT NULL`, projectID)
	return err
}

// RecordIssueTrackerSync stores the outcome of one sync. A nil cursor keeps
// the stored one.
func (s *Store) RecordIssueTrackerSync(ctx context.Context, projectID string, cursor *time.Time, at time.Time, lastError string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE issue_tracker SET cursor = COALESCE(?, cursor), last_sync_at = ?, last_error = ?
		WHERE project_id = ?`, millisPtr(cursor), toMillis(at), lastError, projectID)
	if err != nil {
		return wrapID("record issue tracker sync", projectID, err)
	}
	return nil
}

// RecordIssueCommentCursor stores the newest remote comment update a pull
// saw.
func (s *Store) RecordIssueCommentCursor(ctx context.Context, projectID string, cursor time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE issue_tracker SET comment_cursor = ? WHERE project_id = ?`,
		toMillis(cursor), projectID)
	if err != nil {
		return wrapID("record issue comment cursor", projectID, err)
	}
	return nil
}

// SetIssueExternal sets or (nil) clears one issue's tracker link without
// touching its other fields or updated_at. A link another issue of the
// project already holds is ErrDuplicate.
func (s *Store) SetIssueExternal(ctx context.Context, issueID string, ext *model.IssueExternal) error {
	a := externalArgs(ext)
	res, err := s.db.ExecContext(ctx, `
		UPDATE issue SET external_provider = ?, external_id = ?, external_key = ?,
		  external_url = ?, external_snapshot = ?, external_synced_at = ?
		WHERE id = ?`, a.provider, a.id, a.key, a.url, a.snapshot, a.syncedAt, issueID)
	if err != nil {
		if isUniqueViolation(err) {
			return wrapID("set issue link", issueID, ErrDuplicate)
		}
		return wrapID("set issue link", issueID, err)
	}
	return rowsAffected(res, "set issue link", issueID)
}

// SetIssueTrackerHeld replaces the record of agent-made field values that
// wait for the human's push (model.Issue.TrackerHeld). An empty map clears it.
func (s *Store) SetIssueTrackerHeld(ctx context.Context, issueID string, held map[string]string) error {
	var raw any
	if len(held) > 0 {
		b, err := json.Marshal(held)
		if err != nil {
			return wrapID("set issue held fields", issueID, err)
		}
		raw = string(b)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE issue SET tracker_held = ? WHERE id = ?`, raw, issueID)
	if err != nil {
		return wrapID("set issue held fields", issueID, err)
	}
	return rowsAffected(res, "set issue held fields", issueID)
}

// GetIssueByExternal returns the project's issue linked to the tracker's id.
func (s *Store) GetIssueByExternal(ctx context.Context, projectID, provider, externalID string) (*model.Issue, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `
		SELECT id FROM issue WHERE project_id = ? AND external_provider = ? AND external_id = ?`,
		projectID, provider, externalID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get issue by link", externalID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get issue by link", externalID, err)
	}
	return s.GetIssue(ctx, id)
}
