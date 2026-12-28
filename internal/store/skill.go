package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const skillColumns = `id, name, description, when_to_use, instructions, tags,
	archived, created_at, updated_at, COALESCE(project_id, ''),
	COALESCE(builtin_key, ''), builtin_version, group_name,
	COALESCE(source_id, ''), source_path,
	(SELECT COUNT(*) FROM skill_file WHERE skill_file.skill_id = skill.id)`

const qualifiedSkillColumns = `s.id, s.name, s.description, s.when_to_use,
	s.instructions, s.tags, s.archived, s.created_at, s.updated_at,
	COALESCE(s.project_id, ''), COALESCE(s.builtin_key, ''), s.builtin_version,
	s.group_name, COALESCE(s.source_id, ''), s.source_path,
	(SELECT COUNT(*) FROM skill_file WHERE skill_file.skill_id = s.id)`

// SkillFilter narrows ListSkills. Zero values mean "active skills only".
type SkillFilter struct {
	IncludeArchived bool
	// ProjectID scopes the list to one project. Empty means every project.
	ProjectID string
	// SourceID keeps only the skills loaded from one external source.
	SourceID string
	Query    string // case-insensitive match on name/description/when_to_use/tags/group
}

// CreateSkill inserts a reusable method. A missing id is generated and
// CreatedAt/UpdatedAt default to now.
func (s *Store) CreateSkill(ctx context.Context, skill model.Skill) (*model.Skill, error) {
	if skill.ID == "" {
		id, err := newID("skl")
		if err != nil {
			return nil, wrap("create skill", err)
		}
		skill.ID = id
	}
	if strings.TrimSpace(skill.Name) == "" {
		return nil, errors.New("store: create skill: name is required")
	}
	now := time.Now().UTC()
	if skill.CreatedAt.IsZero() {
		skill.CreatedAt = now
	}
	if skill.UpdatedAt.IsZero() {
		skill.UpdatedAt = skill.CreatedAt
	}
	skill.Tags = normalizeTags(skill.Tags)
	skill.Group = NormalizeSkillGroup(skill.Group)
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO skill (id, name, description, when_to_use, instructions, tags,
		                   archived, created_at, updated_at, project_id,
		                   builtin_key, builtin_version, group_name,
		                   source_id, source_path)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		skill.ID, skill.Name, skill.Description, skill.WhenToUse,
		skill.Instructions, joinTags(skill.Tags), boolInt(skill.Archived),
		toMillis(skill.CreatedAt), toMillis(skill.UpdatedAt),
		nullString(skill.ProjectID), nullString(skill.BuiltinKey),
		skill.BuiltinVersion, skill.Group, nullString(skill.SourceID),
		skill.SourcePath); err != nil {
		return nil, wrapID("create skill", skill.ID, err)
	}
	return s.GetSkill(ctx, skill.ID)
}

// GetSkill returns one skill.
func (s *Store) GetSkill(ctx context.Context, id string) (*model.Skill, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+skillColumns+` FROM skill WHERE id = ?`, id)
	skill, err := scanSkill(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get skill", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get skill", id, err)
	}
	return skill, nil
}

// GetSkillByBuiltinKey returns the project's seeded copy of a built-in skill.
func (s *Store) GetSkillByBuiltinKey(ctx context.Context, projectID, key string) (*model.Skill, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+skillColumns+` FROM skill WHERE project_id = ? AND builtin_key = ?`,
		projectID, key)
	skill, err := scanSkill(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get builtin skill", key, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get builtin skill", key, err)
	}
	return skill, nil
}

// ListSkills returns skills ordered by name and id.
func (s *Store) ListSkills(ctx context.Context, f SkillFilter) ([]model.Skill, error) {
	var (
		where []string
		args  []any
	)
	if !f.IncludeArchived {
		where = append(where, "archived = 0")
	}
	if f.ProjectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.SourceID != "" {
		where = append(where, "source_id = ?")
		args = append(args, f.SourceID)
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		where = append(where, `(name LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\'
			OR when_to_use LIKE ? ESCAPE '\' OR tags LIKE ? ESCAPE '\'
			OR group_name LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like, like, like)
	}
	query := `SELECT ` + skillColumns + ` FROM skill`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY archived ASC, name ASC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list skills", err)
	}
	defer rows.Close()

	out := make([]model.Skill, 0)
	for rows.Next() {
		skill, err := scanSkill(rows)
		if err != nil {
			return nil, wrap("list skills", err)
		}
		out = append(out, *skill)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list skills", err)
	}
	return out, nil
}

// UpdateSkill replaces the mutable fields of a skill. created_at is immutable.
func (s *Store) UpdateSkill(ctx context.Context, skill model.Skill) (*model.Skill, error) {
	if skill.ID == "" {
		return nil, errors.New("store: update skill: id is required")
	}
	if strings.TrimSpace(skill.Name) == "" {
		return nil, errors.New("store: update skill: name is required")
	}
	updatedAt := skill.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	skill.Tags = normalizeTags(skill.Tags)
	skill.Group = NormalizeSkillGroup(skill.Group)
	res, err := s.db.ExecContext(ctx, `
		UPDATE skill
		SET name = ?, description = ?, when_to_use = ?, instructions = ?,
		    tags = ?, group_name = ?, archived = ?, updated_at = ?,
		    project_id = CASE WHEN ? = '' THEN project_id ELSE ? END
		WHERE id = ?`,
		skill.Name, skill.Description, skill.WhenToUse, skill.Instructions,
		joinTags(skill.Tags), skill.Group, boolInt(skill.Archived), toMillis(updatedAt),
		skill.ProjectID, skill.ProjectID, skill.ID)
	if err != nil {
		return nil, wrapID("update skill", skill.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update skill", skill.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update skill", skill.ID, ErrNotFound)
	}
	return s.GetSkill(ctx, skill.ID)
}

// RefreshBuiltinSkill rewrites a built-in skill that nobody has touched with a
// newer seed. "Untouched" means updated_at still equals created_at: an edit or
// an archive moves updated_at, so it is checked in the WHERE clause and a
// concurrent edit wins. The refreshed row keeps updated_at = created_at so a
// later release can refresh it again. It reports whether the row changed.
func (s *Store) RefreshBuiltinSkill(ctx context.Context, skill model.Skill) (bool, error) {
	if skill.ID == "" {
		return false, errors.New("store: refresh builtin skill: id is required")
	}
	skill.Tags = normalizeTags(skill.Tags)
	skill.Group = NormalizeSkillGroup(skill.Group)
	res, err := s.db.ExecContext(ctx, `
		UPDATE skill
		SET name = ?, description = ?, when_to_use = ?, instructions = ?,
		    tags = ?, group_name = ?, builtin_version = ?, updated_at = created_at
		WHERE id = ? AND builtin_key IS NOT NULL AND archived = 0
		  AND updated_at = created_at AND builtin_version < ?`,
		skill.Name, skill.Description, skill.WhenToUse, skill.Instructions,
		joinTags(skill.Tags), skill.Group, skill.BuiltinVersion, skill.ID, skill.BuiltinVersion)
	if err != nil {
		return false, wrapID("refresh builtin skill", skill.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("refresh builtin skill", skill.ID, err)
	}
	return n > 0, nil
}

// SkillProfileNames returns the names of the profiles a skill is attached to,
// archived ones included, in (name, id) order.
func (s *Store) SkillProfileNames(ctx context.Context, skillID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.name
		FROM profile_skill ps
		JOIN agent_profile p ON p.id = ps.profile_id
		WHERE ps.skill_id = ?
		ORDER BY p.name ASC, p.id ASC`, skillID)
	if err != nil {
		return nil, wrapID("list skill profiles", skillID, err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, wrapID("list skill profiles", skillID, err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list skill profiles", skillID, err)
	}
	return names, nil
}

// DeleteSkill removes a skill and its profile attachments.
func (s *Store) DeleteSkill(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete skill", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM profile_skill WHERE skill_id = ?`, id); err != nil {
		return wrapID("delete skill", id, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM skill_file WHERE skill_id = ?`, id); err != nil {
		return wrapID("delete skill", id, err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM skill WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete skill", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete skill", id, err)
	}
	if n == 0 {
		return wrapID("delete skill", id, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete skill", id, err)
	}
	return nil
}

func scanSkill(sc rowScanner) (*model.Skill, error) {
	var (
		skill     model.Skill
		tags      string
		archived  int
		createdAt int64
		updatedAt int64
	)
	if err := sc.Scan(&skill.ID, &skill.Name, &skill.Description,
		&skill.WhenToUse, &skill.Instructions, &tags, &archived,
		&createdAt, &updatedAt, &skill.ProjectID, &skill.BuiltinKey,
		&skill.BuiltinVersion, &skill.Group, &skill.SourceID,
		&skill.SourcePath, &skill.FileCount); err != nil {
		return nil, err
	}
	skill.Tags = splitTags(tags)
	skill.Archived = archived != 0
	skill.CreatedAt = fromMillis(createdAt)
	skill.UpdatedAt = fromMillis(updatedAt)
	return &skill, nil
}

// NormalizeSkillGroup trims a group name and collapses inner whitespace, so
// "  Code   review " and "Code review" land under one heading.
func NormalizeSkillGroup(group string) string {
	return strings.Join(strings.Fields(group), " ")
}

// normalizeTags trims, drops empty values and de-duplicates while preserving
// first occurrence order.
func normalizeTags(tags []string) []string {
	return dedupeStrings(tags)
}

func joinTags(tags []string) string {
	return strings.Join(tags, ", ")
}

func splitTags(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{}
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
