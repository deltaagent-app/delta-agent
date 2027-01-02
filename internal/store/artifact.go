package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const artifactColumns = `id, COALESCE(project_id, ''), COALESCE(task_id, ''),
	COALESCE(run_id, ''), COALESCE(artifact_key, ''), type, title, description,
	html, COALESCE(mime, ''), data, version, created_by, created_at, updated_at,
	COALESCE(version_by, ''), COALESCE(version_task_id, ''),
	COALESCE(version_run_id, ''), COALESCE(version_at, updated_at),
	COALESCE(restored_from, 0)`

// An image artifact's size is its bytes; every other artifact's is its HTML.
const artifactSummaryColumns = `id, COALESCE(project_id, ''), COALESCE(task_id, ''),
	COALESCE(artifact_key, ''), type, title, description, COALESCE(mime, ''),
	COALESCE(length(data), length(html)), version, created_by, created_at,
	updated_at`

// ArtifactFilter narrows ListArtifacts. Empty strings mean no constraint.
type ArtifactFilter struct {
	ProjectID string
	TaskID    string
	// TouchedByTask lists the artifacts a task produced plus the ones it
	// created or updated by id: every artifact.created/artifact.updated
	// timeline event of the task names one.
	TouchedByTask string
	Type          string
	Query         string // case-insensitive match on title/description
	Limit         int
	Offset        int
}

// CreateArtifact inserts a deliverable. Missing id/version/provenance/timestamps
// are defaulted.
func (s *Store) CreateArtifact(ctx context.Context, a model.Artifact) (*model.Artifact, error) {
	return s.CreateArtifactFrom(ctx, a, nil)
}

// CreateArtifactFrom is CreateArtifact for a block of an agent's reply, which
// it marks applied in the same transaction. A block applied before creates
// nothing and is ErrReplyBlockApplied. A nil from marks nothing.
func (s *Store) CreateArtifactFrom(ctx context.Context, a model.Artifact, from *ReplyBlock) (*model.Artifact, error) {
	if a.ID == "" {
		id, err := newID("art")
		if err != nil {
			return nil, wrap("create artifact", err)
		}
		a.ID = id
	}
	a.Title = strings.TrimSpace(a.Title)
	a.Type = strings.TrimSpace(a.Type)
	a.HTML = strings.TrimSpace(a.HTML)
	if a.Title == "" {
		return nil, errors.New("store: create artifact: title is required")
	}
	if a.Type == "" {
		return nil, errors.New("store: create artifact: type is required")
	}
	if a.HTML == "" && len(a.Data) == 0 {
		return nil, errors.New("store: create artifact: html or image data is required")
	}
	if a.Version <= 0 {
		a.Version = 1
	}
	if a.CreatedBy == "" {
		a.CreatedBy = model.ArtifactByUser
	}
	now := time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = a.CreatedAt
	}
	// The first version is the creator's.
	if a.VersionBy == "" {
		a.VersionBy, a.VersionTaskID, a.VersionRunID = a.CreatedBy, a.TaskID, a.RunID
	}
	if a.VersionAt.IsZero() {
		a.VersionAt = a.CreatedAt
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("create artifact", a.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := claimReplyBlock(ctx, tx, from); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO artifact (id, project_id, task_id, run_id, artifact_key, type,
		                      title, description, html, mime, data, version,
		                      created_by, created_at, updated_at, version_by,
		                      version_task_id, version_run_id, version_at,
		                      restored_from)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, nullString(a.ProjectID), nullString(a.TaskID), nullString(a.RunID),
		nullString(a.Key), a.Type, a.Title, strings.TrimSpace(a.Description),
		a.HTML, nullString(a.MIME), nullBlob(a.Data), a.Version, a.CreatedBy,
		toMillis(a.CreatedAt), toMillis(a.UpdatedAt), nullString(a.VersionBy),
		nullString(a.VersionTaskID), nullString(a.VersionRunID),
		toMillis(a.VersionAt), nullVersion(a.RestoredFrom)); err != nil {
		return nil, wrapID("create artifact", a.ID, err)
	}
	if err := indexArtifact(ctx, tx, a.ID, a.Title, a.Description, a.HTML); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("create artifact", a.ID, err)
	}
	return s.GetArtifact(ctx, a.ID)
}

// GetArtifact returns one artifact with its HTML body.
func (s *Store) GetArtifact(ctx context.Context, id string) (*model.Artifact, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+artifactColumns+` FROM artifact WHERE id = ?`, id)
	a, err := scanArtifact(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get artifact", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get artifact", id, err)
	}
	return a, nil
}

// GetArtifactByKey returns a task's keyed artifact, used to revise in place.
func (s *Store) GetArtifactByKey(ctx context.Context, taskID, key string) (*model.Artifact, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+artifactColumns+` FROM artifact
		 WHERE task_id = ? AND artifact_key = ?`, taskID, key)
	a, err := scanArtifact(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get artifact by key", key, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get artifact by key", key, err)
	}
	return a, nil
}

// ListArtifacts returns summaries newest-first. The HTML body is not loaded.
func (s *Store) ListArtifacts(ctx context.Context, f ArtifactFilter) ([]model.ArtifactSummary, error) {
	var (
		where []string
		args  []any
	)
	if f.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.TaskID != "" {
		where = append(where, "task_id = ?")
		args = append(args, f.TaskID)
	}
	if f.TouchedByTask != "" {
		where = append(where, `(task_id = ? OR id IN (
			SELECT json_extract(payload, '$.artifact') FROM event
			WHERE task_id = ? AND type IN ('artifact.created', 'artifact.updated')))`)
		args = append(args, f.TouchedByTask, f.TouchedByTask)
	}
	if f.Type != "" {
		where = append(where, "type = ?")
		args = append(args, f.Type)
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		where = append(where, `(title LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	query := `SELECT ` + artifactSummaryColumns + ` FROM artifact`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	query += " ORDER BY updated_at DESC, id DESC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list artifacts", err)
	}
	defer rows.Close()

	out := make([]model.ArtifactSummary, 0)
	for rows.Next() {
		a, err := scanArtifactSummary(rows)
		if err != nil {
			return nil, wrap("list artifacts", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list artifacts", err)
	}
	return out, nil
}

// UpdateArtifact replaces the mutable fields. created_at is immutable.
//
// A new body (HTML, or an image's bytes) is a new version. When the version
// moves past the stored one, the outgoing version is copied into
// artifact_revision in the same transaction, the history is pruned to its
// cap, and a.VersionBy/VersionTaskID/VersionRunID/VersionAt/RestoredFrom
// describe the new version (VersionBy defaults to user, VersionAt to the
// update time). A changed body that does not raise Version still gets the
// next version, so no body is ever overwritten without a revision. A change
// of title, description or type alone updates the current version in place
// and keeps its recorded author.
func (s *Store) UpdateArtifact(ctx context.Context, a model.Artifact) (*model.Artifact, error) {
	return s.UpdateArtifactFrom(ctx, a, nil)
}

// UpdateArtifactFrom is UpdateArtifact for a block of an agent's reply, which
// it marks applied in the same transaction, as CreateArtifactFrom does.
func (s *Store) UpdateArtifactFrom(ctx context.Context, a model.Artifact, from *ReplyBlock) (*model.Artifact, error) {
	if a.ID == "" {
		return nil, errors.New("store: update artifact: id is required")
	}
	a.Title = strings.TrimSpace(a.Title)
	a.HTML = strings.TrimSpace(a.HTML)
	if a.Title == "" || a.Type == "" || (a.HTML == "" && len(a.Data) == 0) {
		return nil, errors.New("store: update artifact: title, type and html or image data are required")
	}
	updatedAt := a.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("update artifact", a.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := claimReplyBlock(ctx, tx, from); err != nil {
		return nil, err
	}

	cur, err := scanArtifact(tx.QueryRowContext(ctx,
		`SELECT `+artifactColumns+` FROM artifact WHERE id = ?`, a.ID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("update artifact", a.ID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("update artifact", a.ID, err)
	}
	if a.HTML != cur.HTML || !bytes.Equal(a.Data, cur.Data) {
		if a.Version <= cur.Version {
			a.Version = cur.Version + 1
		}
	}
	if a.Version > cur.Version {
		if err := insertArtifactRevision(ctx, tx, *cur, updatedAt); err != nil {
			return nil, err
		}
		if err := pruneArtifactRevisions(ctx, tx, a.ID, s.maxRevisionBytes); err != nil {
			return nil, err
		}
		if a.VersionBy == "" {
			a.VersionBy = model.ArtifactByUser
		}
		if a.VersionAt.IsZero() {
			a.VersionAt = updatedAt
		}
	} else {
		a.Version = cur.Version
		a.VersionBy, a.VersionTaskID, a.VersionRunID = cur.VersionBy, cur.VersionTaskID, cur.VersionRunID
		a.VersionAt, a.RestoredFrom = cur.VersionAt, cur.RestoredFrom
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE artifact
		SET type = ?, title = ?, description = ?, html = ?, mime = ?, data = ?,
		    version = ?, updated_at = ?, version_by = ?, version_task_id = ?,
		    version_run_id = ?, version_at = ?, restored_from = ?
		WHERE id = ?`,
		a.Type, a.Title, strings.TrimSpace(a.Description), a.HTML,
		nullString(a.MIME), nullBlob(a.Data), a.Version, toMillis(updatedAt),
		nullString(a.VersionBy), nullString(a.VersionTaskID),
		nullString(a.VersionRunID), toMillis(a.VersionAt), nullVersion(a.RestoredFrom),
		a.ID); err != nil {
		return nil, wrapID("update artifact", a.ID, err)
	}
	if err := indexArtifact(ctx, tx, a.ID, a.Title, a.Description, a.HTML); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("update artifact", a.ID, err)
	}
	return s.GetArtifact(ctx, a.ID)
}

// DeleteArtifact removes one deliverable.
func (s *Store) DeleteArtifact(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM artifact WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete artifact", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete artifact", id, err)
	}
	if n == 0 {
		return wrapID("delete artifact", id, ErrNotFound)
	}
	return nil
}

// listAllArtifacts is the export reader: every row including HTML.
func listAllArtifacts(ctx context.Context, q sqlQueryer) ([]model.Artifact, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+artifactColumns+` FROM artifact ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, wrap("export artifacts", err)
	}
	defer rows.Close()

	out := make([]model.Artifact, 0)
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, wrap("export artifacts", err)
		}
		out = append(out, *a)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export artifacts", err)
	}
	return out, nil
}

func scanArtifact(sc rowScanner) (*model.Artifact, error) {
	var (
		a         model.Artifact
		createdAt int64
		updatedAt int64
	)
	var versionAt int64
	if err := sc.Scan(&a.ID, &a.ProjectID, &a.TaskID, &a.RunID, &a.Key,
		&a.Type, &a.Title, &a.Description, &a.HTML, &a.MIME, &a.Data, &a.Version,
		&a.CreatedBy, &createdAt, &updatedAt, &a.VersionBy, &a.VersionTaskID,
		&a.VersionRunID, &versionAt, &a.RestoredFrom); err != nil {
		return nil, err
	}
	a.CreatedAt = fromMillis(createdAt)
	a.UpdatedAt = fromMillis(updatedAt)
	a.VersionAt = fromMillis(versionAt)
	a.SizeBytes = len(a.HTML)
	if len(a.Data) > 0 {
		a.SizeBytes = len(a.Data)
	}
	return &a, nil
}

func scanArtifactSummary(sc rowScanner) (*model.ArtifactSummary, error) {
	var (
		a         model.ArtifactSummary
		createdAt int64
		updatedAt int64
	)
	if err := sc.Scan(&a.ID, &a.ProjectID, &a.TaskID, &a.Key, &a.Type,
		&a.Title, &a.Description, &a.MIME, &a.SizeBytes, &a.Version, &a.CreatedBy,
		&createdAt, &updatedAt); err != nil {
		return nil, err
	}
	a.CreatedAt = fromMillis(createdAt)
	a.UpdatedAt = fromMillis(updatedAt)
	return &a, nil
}
