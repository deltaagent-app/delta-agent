package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The history kept per artifact. UpdateArtifact prunes the oldest revisions
// once either cap is passed; the newest revision is always kept. Image bytes
// count toward the byte budget like HTML does.
const (
	MaxArtifactRevisions     = 50
	MaxArtifactRevisionBytes = 32 << 20
)

// ErrRevisionNotFound is ErrNotFound for a version the history does not
// hold: never made, or pruned. A missing artifact is plain ErrNotFound.
var ErrRevisionNotFound = fmt.Errorf("%w: artifact version", ErrNotFound)

const artifactRevisionColumns = `artifact_id, version, type, title, description,
	COALESCE(mime, ''), size_bytes, COALESCE(created_by, ''),
	COALESCE(task_id, ''), COALESCE(run_id, ''), COALESCE(restored_from, 0),
	created_at, replaced_at`

// insertArtifactRevision copies the outgoing version into the history.
func insertArtifactRevision(ctx context.Context, tx *sql.Tx, cur model.Artifact, replacedAt time.Time) error {
	size := len(cur.HTML)
	if len(cur.Data) > 0 {
		size = len(cur.Data)
	}
	createdAt := cur.VersionAt
	if createdAt.IsZero() {
		createdAt = cur.UpdatedAt
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO artifact_revision (artifact_id, version, type, title,
		    description, html, mime, data, size_bytes, created_by, task_id,
		    run_id, restored_from, created_at, replaced_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		cur.ID, cur.Version, cur.Type, cur.Title, cur.Description, cur.HTML,
		nullString(cur.MIME), nullBlob(cur.Data), size, nullString(cur.VersionBy),
		nullString(cur.VersionTaskID), nullString(cur.VersionRunID),
		nullVersion(cur.RestoredFrom), toMillis(createdAt),
		toMillis(replacedAt)); err != nil {
		return wrapID("record artifact revision", cur.ID, err)
	}
	return nil
}

// pruneArtifactRevisions drops the oldest revisions beyond the count cap and
// maxBytes, keeping at least the newest one.
func pruneArtifactRevisions(ctx context.Context, tx *sql.Tx, artifactID string, maxBytes int) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT version, size_bytes FROM artifact_revision
		WHERE artifact_id = ? ORDER BY version DESC`, artifactID)
	if err != nil {
		return wrapID("prune artifact revisions", artifactID, err)
	}
	cutoff, kept, total := 0, 0, 0
	for rows.Next() {
		var version, size int
		if err := rows.Scan(&version, &size); err != nil {
			_ = rows.Close()
			return wrapID("prune artifact revisions", artifactID, err)
		}
		if kept > 0 && (kept >= MaxArtifactRevisions || total+size > maxBytes) {
			cutoff = version
			break
		}
		kept++
		total += size
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return wrapID("prune artifact revisions", artifactID, err)
	}
	// Close before writing: the store has exactly one connection.
	if err := rows.Close(); err != nil {
		return wrapID("prune artifact revisions", artifactID, err)
	}
	if cutoff == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM artifact_revision WHERE artifact_id = ? AND version <= ?`,
		artifactID, cutoff); err != nil {
		return wrapID("prune artifact revisions", artifactID, err)
	}
	return nil
}

// ListArtifactVersions returns an artifact's history without bodies, newest
// first: the current version, then the kept revisions. Both are read in one
// transaction so a concurrent update cannot list a version twice.
func (s *Store) ListArtifactVersions(ctx context.Context, artifactID string) ([]model.ArtifactVersion, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, wrapID("list artifact versions", artifactID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var (
		cur       = model.ArtifactVersion{Current: true}
		versionAt int64
	)
	err = tx.QueryRowContext(ctx, `
		SELECT version, type, title, description, COALESCE(mime, ''),
		       COALESCE(length(data), length(CAST(html AS BLOB))),
		       COALESCE(version_by, ''), COALESCE(version_task_id, ''),
		       COALESCE(version_run_id, ''), COALESCE(restored_from, 0),
		       COALESCE(version_at, updated_at)
		FROM artifact WHERE id = ?`, artifactID).Scan(&cur.Version, &cur.Type,
		&cur.Title, &cur.Description, &cur.MIME, &cur.SizeBytes, &cur.CreatedBy,
		&cur.TaskID, &cur.RunID, &cur.RestoredFrom, &versionAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("list artifact versions", artifactID, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("list artifact versions", artifactID, err)
	}
	cur.CreatedAt = fromMillis(versionAt)
	out := []model.ArtifactVersion{cur}

	rows, err := tx.QueryContext(ctx, `SELECT `+artifactRevisionColumns+`
		FROM artifact_revision WHERE artifact_id = ? ORDER BY version DESC`, artifactID)
	if err != nil {
		return nil, wrapID("list artifact versions", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			r          model.ArtifactRevision
			created    int64
			replacedAt int64
		)
		if err := rows.Scan(&r.ArtifactID, &r.Version, &r.Type, &r.Title,
			&r.Description, &r.MIME, &r.SizeBytes, &r.CreatedBy, &r.TaskID,
			&r.RunID, &r.RestoredFrom, &created, &replacedAt); err != nil {
			return nil, wrapID("list artifact versions", artifactID, err)
		}
		r.CreatedAt, r.ReplacedAt = fromMillis(created), fromMillis(replacedAt)
		out = append(out, r.ArtifactVersion)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list artifact versions", artifactID, err)
	}
	return out, nil
}

// GetArtifactRevision returns one version with its body. The current version
// is read from the artifact itself. A pruned or unknown version is
// ErrRevisionNotFound.
func (s *Store) GetArtifactRevision(ctx context.Context, artifactID string, version int) (*model.ArtifactRevision, error) {
	cur, err := s.GetArtifact(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	if version == cur.Version {
		return &model.ArtifactRevision{
			ArtifactID: cur.ID, ArtifactVersion: currentVersion(*cur),
			HTML: cur.HTML, Data: cur.Data,
		}, nil
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+artifactRevisionColumns+`, html, data
		FROM artifact_revision WHERE artifact_id = ? AND version = ?`, artifactID, version)
	r, err := scanArtifactRevision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get artifact revision", artifactID, ErrRevisionNotFound)
	}
	if err != nil {
		return nil, wrapID("get artifact revision", artifactID, err)
	}
	return r, nil
}

// listAllArtifactRevisions is the export reader: every revision with its body.
func listAllArtifactRevisions(ctx context.Context, q sqlQueryer) ([]model.ArtifactRevision, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+artifactRevisionColumns+`, html, data
		FROM artifact_revision ORDER BY artifact_id ASC, version ASC`)
	if err != nil {
		return nil, wrap("export artifact revisions", err)
	}
	defer rows.Close()
	out := make([]model.ArtifactRevision, 0)
	for rows.Next() {
		r, err := scanArtifactRevision(rows)
		if err != nil {
			return nil, wrap("export artifact revisions", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export artifact revisions", err)
	}
	return out, nil
}

func scanArtifactRevision(sc rowScanner) (*model.ArtifactRevision, error) {
	var (
		r          model.ArtifactRevision
		created    int64
		replacedAt int64
	)
	if err := sc.Scan(&r.ArtifactID, &r.Version, &r.Type, &r.Title,
		&r.Description, &r.MIME, &r.SizeBytes, &r.CreatedBy, &r.TaskID, &r.RunID,
		&r.RestoredFrom, &created, &replacedAt, &r.HTML, &r.Data); err != nil {
		return nil, err
	}
	r.CreatedAt, r.ReplacedAt = fromMillis(created), fromMillis(replacedAt)
	return &r, nil
}

// currentVersion is the history entry of the artifact's current version.
func currentVersion(a model.Artifact) model.ArtifactVersion {
	return model.ArtifactVersion{
		Version: a.Version, Current: true, Type: a.Type, Title: a.Title,
		Description: a.Description, MIME: a.MIME, SizeBytes: a.SizeBytes,
		CreatedBy: a.VersionBy, TaskID: a.VersionTaskID, RunID: a.VersionRunID,
		RestoredFrom: a.RestoredFrom, CreatedAt: a.VersionAt,
	}
}

// nullVersion stores a version number, or NULL for 0 (none).
func nullVersion(v int) any {
	if v <= 0 {
		return nil
	}
	return v
}
