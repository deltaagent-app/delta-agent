package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const skillSourceColumns = `id, project_id, owner, repo, ref, path, commit_sha,
	created_at, updated_at, pulled_at`

// CreateSkillSource inserts an external skill source. A missing id is
// generated; the timestamps default to now.
func (s *Store) CreateSkillSource(ctx context.Context, src model.SkillSource) (*model.SkillSource, error) {
	if src.ID == "" {
		id, err := newID("sks")
		if err != nil {
			return nil, wrap("create skill source", err)
		}
		src.ID = id
	}
	if src.ProjectID == "" || src.Owner == "" || src.Repo == "" {
		return nil, errors.New("store: create skill source: project, owner and repo are required")
	}
	now := time.Now().UTC()
	if src.CreatedAt.IsZero() {
		src.CreatedAt = now
	}
	if src.UpdatedAt.IsZero() {
		src.UpdatedAt = src.CreatedAt
	}
	if src.PulledAt.IsZero() {
		src.PulledAt = src.CreatedAt
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO skill_source (`+skillSourceColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		src.ID, src.ProjectID, src.Owner, src.Repo, src.Ref, src.Path, src.CommitSHA,
		toMillis(src.CreatedAt), toMillis(src.UpdatedAt), toMillis(src.PulledAt)); err != nil {
		return nil, wrapID("create skill source", src.ID, err)
	}
	return s.GetSkillSource(ctx, src.ID)
}

// GetSkillSource returns one source with its skill count.
func (s *Store) GetSkillSource(ctx context.Context, id string) (*model.SkillSource, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+skillSourceColumns+`,
		       (SELECT COUNT(*) FROM skill WHERE skill.source_id = skill_source.id)
		FROM skill_source WHERE id = ?`, id)
	src, err := scanSkillSource(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get skill source", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get skill source", id, err)
	}
	return src, nil
}

// FindSkillSource returns the project's source for one repository, ref and
// folder. Owner and repo match case-insensitively.
func (s *Store) FindSkillSource(ctx context.Context, projectID, owner, repo, ref, path string) (*model.SkillSource, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+skillSourceColumns+`,
		       (SELECT COUNT(*) FROM skill WHERE skill.source_id = skill_source.id)
		FROM skill_source
		WHERE project_id = ? AND owner = ? AND repo = ? AND ref = ? AND path = ?`,
		projectID, owner, repo, ref, path)
	src, err := scanSkillSource(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrap("find skill source", ErrNotFound)
	}
	if err != nil {
		return nil, wrap("find skill source", err)
	}
	return src, nil
}

// ListSkillSources returns a project's sources ordered by owner/repo. An
// empty projectID lists every project's.
func (s *Store) ListSkillSources(ctx context.Context, projectID string) ([]model.SkillSource, error) {
	return listSkillSources(ctx, s.db, projectID)
}

func listSkillSources(ctx context.Context, q sqlQueryer, projectID string) ([]model.SkillSource, error) {
	query := `
		SELECT ` + skillSourceColumns + `,
		       (SELECT COUNT(*) FROM skill WHERE skill.source_id = skill_source.id)
		FROM skill_source`
	var args []any
	if projectID != "" {
		query += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY owner ASC, repo ASC, ref ASC, path ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list skill sources", err)
	}
	defer rows.Close()
	out := make([]model.SkillSource, 0)
	for rows.Next() {
		src, err := scanSkillSource(rows)
		if err != nil {
			return nil, wrap("list skill sources", err)
		}
		out = append(out, *src)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list skill sources", err)
	}
	return out, nil
}

// MarkSkillSourcePulled records the commit a source was last read from.
func (s *Store) MarkSkillSourcePulled(ctx context.Context, id, commit string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE skill_source SET commit_sha = ?, pulled_at = ?, updated_at = ?
		WHERE id = ?`, commit, toMillis(at), toMillis(at), id)
	if err != nil {
		return wrapID("mark skill source pulled", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("mark skill source pulled", id, err)
	}
	if n == 0 {
		return wrapID("mark skill source pulled", id, ErrNotFound)
	}
	return nil
}

// UpdateSkillFromSource rewrites the text a source owns — name, description,
// when to use and instructions — and keeps everything the human decides in
// Delta Agent: tags, group, archived and profile attachments. It reports whether
// anything changed; an unchanged skill keeps its updated_at.
func (s *Store) UpdateSkillFromSource(ctx context.Context, skill model.Skill) (bool, error) {
	if skill.ID == "" {
		return false, errors.New("store: update skill from source: id is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE skill
		SET name = ?, description = ?, when_to_use = ?, instructions = ?, updated_at = ?
		WHERE id = ? AND (name <> ? OR description <> ? OR when_to_use <> ? OR instructions <> ?)`,
		skill.Name, skill.Description, skill.WhenToUse, skill.Instructions,
		toMillis(time.Now().UTC()), skill.ID,
		skill.Name, skill.Description, skill.WhenToUse, skill.Instructions)
	if err != nil {
		return false, wrapID("update skill from source", skill.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("update skill from source", skill.ID, err)
	}
	return n > 0, nil
}

func scanSkillSource(sc rowScanner) (*model.SkillSource, error) {
	var (
		src                            model.SkillSource
		createdAt, updatedAt, pulledAt int64
	)
	if err := sc.Scan(&src.ID, &src.ProjectID, &src.Owner, &src.Repo, &src.Ref,
		&src.Path, &src.CommitSHA, &createdAt, &updatedAt, &pulledAt,
		&src.SkillCount); err != nil {
		return nil, err
	}
	src.CreatedAt = fromMillis(createdAt)
	src.UpdatedAt = fromMillis(updatedAt)
	src.PulledAt = fromMillis(pulledAt)
	src.URL = SkillSourceURL(src.Owner, src.Repo, src.Ref, src.Path)
	return &src, nil
}

// SkillSourceURL is the GitHub page of a repository, ref and folder.
func SkillSourceURL(owner, repo, ref, path string) string {
	u := "https://github.com/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	if ref == "" && path == "" {
		return u
	}
	if ref == "" {
		ref = "HEAD"
	}
	u += "/tree/" + escapeSegments(ref)
	if path != "" {
		u += "/" + escapeSegments(path)
	}
	return u
}

func escapeSegments(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
