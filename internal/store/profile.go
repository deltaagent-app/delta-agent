package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const profileColumns = `id, name, role, instructions, COALESCE(emoji, ''),
	COALESCE(accent, ''), COALESCE(agent_kind, ''), COALESCE(repo_path, ''),
	worktree, COALESCE(rubric_id, ''), archived, created_at, updated_at,
	COALESCE(project_id, ''), COALESCE(agent_model, ''),
	COALESCE(agent_effort, ''), COALESCE(agent_account, ''),
	COALESCE(permission_mode, ''), platform_core, autocompact_tokens`

// ProfileFilter narrows ListProfiles. Zero values mean "active profiles only".
type ProfileFilter struct {
	IncludeArchived bool
	// ProjectID scopes the list to one project. Empty means every project.
	ProjectID string
	Query     string // case-insensitive match on name/role
}

// CreateProfile inserts a named agent profile. A missing id is generated;
// CreatedAt/UpdatedAt default to now. Skills are attached separately with
// SetProfileSkills so the profile row and its links stay independent.
func (s *Store) CreateProfile(ctx context.Context, p model.AgentProfile) (*model.AgentProfile, error) {
	if p.ID == "" {
		id, err := newID("prf")
		if err != nil {
			return nil, wrap("create profile", err)
		}
		p.ID = id
	}
	if strings.TrimSpace(p.Name) == "" {
		return nil, errors.New("store: create profile: name is required")
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = p.CreatedAt
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_profile (id, name, role, instructions, emoji, accent,
		                           agent_kind, repo_path, worktree, rubric_id,
		                           archived, created_at, updated_at, project_id,
		                           agent_model, agent_effort, agent_account,
		                           platform_core, autocompact_tokens, permission_mode)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Role, p.Instructions, p.Emoji, p.Accent,
		nullString(p.AgentKind), nullString(p.RepoPath), boolInt(p.Worktree),
		nullString(p.RubricID), boolInt(p.Archived),
		toMillis(p.CreatedAt), toMillis(p.UpdatedAt),
		nullString(p.ProjectID), nullString(p.AgentModel),
		nullString(p.AgentEffort), nullString(p.AgentAccount),
		boolInt(p.PlatformCore), p.AutocompactTokens,
		nullString(p.PermissionMode)); err != nil {
		return nil, wrapID("create profile", p.ID, err)
	}
	return s.GetProfile(ctx, p.ID)
}

// GetProfile returns one profile with its attached skill ids and profile-scoped
// memory ids.
func (s *Store) GetProfile(ctx context.Context, id string) (*model.AgentProfile, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+profileColumns+` FROM agent_profile WHERE id = ?`, id)
	p, err := scanProfile(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get profile", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get profile", id, err)
	}
	if err := s.loadProfileLinks(ctx, p); err != nil {
		return nil, wrapID("get profile links", id, err)
	}
	return p, nil
}

// ListProfiles returns profiles ordered by name and id. Archived profiles are
// excluded unless the filter asks for them.
func (s *Store) ListProfiles(ctx context.Context, f ProfileFilter) ([]model.AgentProfile, error) {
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
	if f.Query != "" {
		where = append(where, `(name LIKE ? ESCAPE '\' OR role LIKE ? ESCAPE '\')`)
		like := "%" + escapeLike(f.Query) + "%"
		args = append(args, like, like)
	}
	query := `SELECT ` + profileColumns + ` FROM agent_profile`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY archived ASC, name ASC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list profiles", err)
	}
	out := make([]model.AgentProfile, 0)
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			_ = rows.Close()
			return nil, wrap("list profiles", err)
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrap("list profiles", err)
	}
	// Close before the per-profile link queries: the store has a single
	// connection and an open *sql.Rows would starve them.
	if err := rows.Close(); err != nil {
		return nil, wrap("list profiles", err)
	}
	for i := range out {
		if err := s.loadProfileLinks(ctx, &out[i]); err != nil {
			return nil, wrapID("list profiles links", out[i].ID, err)
		}
	}
	return out, nil
}

// UpdateProfile replaces the mutable fields of a profile. created_at is never
// changed; updated_at defaults to now when zero. Skill attachments are managed
// by SetProfileSkills and are not touched here.
func (s *Store) UpdateProfile(ctx context.Context, p model.AgentProfile) (*model.AgentProfile, error) {
	if p.ID == "" {
		return nil, errors.New("store: update profile: id is required")
	}
	if strings.TrimSpace(p.Name) == "" {
		return nil, errors.New("store: update profile: name is required")
	}
	updatedAt := p.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE agent_profile
		SET name = ?, role = ?, instructions = ?, emoji = ?, accent = ?,
		    agent_kind = ?, repo_path = ?, worktree = ?, rubric_id = ?,
		    archived = ?, updated_at = ?,
		    project_id = CASE WHEN ? = '' THEN project_id ELSE ? END,
		    agent_model = ?, agent_effort = ?, agent_account = ?,
		    platform_core = ?, autocompact_tokens = ?, permission_mode = ?
		WHERE id = ?`,
		p.Name, p.Role, p.Instructions, p.Emoji, p.Accent,
		nullString(p.AgentKind), nullString(p.RepoPath), boolInt(p.Worktree),
		nullString(p.RubricID), boolInt(p.Archived), toMillis(updatedAt),
		p.ProjectID, p.ProjectID, nullString(p.AgentModel),
		nullString(p.AgentEffort), nullString(p.AgentAccount),
		boolInt(p.PlatformCore), p.AutocompactTokens,
		nullString(p.PermissionMode), p.ID)
	if err != nil {
		return nil, wrapID("update profile", p.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update profile", p.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update profile", p.ID, ErrNotFound)
	}
	return s.GetProfile(ctx, p.ID)
}

// DeleteProfile hard-deletes a profile and its skill links. Tasks that
// reference the profile keep their work history; the API tolerates a missing
// profile reference.
func (s *Store) DeleteProfile(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete profile", id, err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM profile_skill WHERE profile_id = ?`, id); err != nil {
		return wrapID("delete profile", id, err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM agent_profile WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete profile", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete profile", id, err)
	}
	if n == 0 {
		return wrapID("delete profile", id, ErrNotFound)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete profile", id, err)
	}
	return nil
}

// SetProfileSkills replaces a profile's skill attachments in one transaction.
// Unknown ids return ErrNotFound and archived skills are refused, so a stale
// library never attaches silently.
func (s *Store) SetProfileSkills(ctx context.Context, profileID string, skillIDs []string) error {
	if profileID == "" {
		return errors.New("store: set profile skills: profile id is required")
	}
	ids := dedupeStrings(skillIDs)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("set profile skills", profileID, err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM agent_profile WHERE id = ?`, profileID).Scan(&exists); err != nil {
		return wrapID("set profile skills", profileID, err)
	}
	if exists == 0 {
		return wrapID("set profile skills", profileID, ErrNotFound)
	}
	for _, skillID := range ids {
		var archived int
		err := tx.QueryRowContext(ctx,
			`SELECT archived FROM skill WHERE id = ?`, skillID).Scan(&archived)
		if errors.Is(err, sql.ErrNoRows) {
			return wrapID("set profile skills", profileID,
				fmt.Errorf("skill %s: %w", skillID, ErrNotFound))
		}
		if err != nil {
			return wrapID("set profile skills", profileID, err)
		}
		if archived != 0 {
			return fmt.Errorf("store: set profile skills %q: skill %s is archived", profileID, skillID)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM profile_skill WHERE profile_id = ?`, profileID); err != nil {
		return wrapID("set profile skills", profileID, err)
	}
	for _, skillID := range ids {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO profile_skill (profile_id, skill_id) VALUES (?, ?)`,
			profileID, skillID); err != nil {
			return wrapID("set profile skills", profileID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrapID("set profile skills", profileID, err)
	}
	return nil
}

// ListProfileSkills returns the active skills attached to a profile in stable
// (name, id) order. Archived skills are omitted from the attachment list.
func (s *Store) ListProfileSkills(ctx context.Context, profileID string) ([]model.Skill, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+qualifiedSkillColumns+`
		FROM skill s
		JOIN profile_skill ps ON ps.skill_id = s.id
		WHERE ps.profile_id = ? AND s.archived = 0
		ORDER BY s.name ASC, s.id ASC`, profileID)
	if err != nil {
		return nil, wrapID("list profile skills", profileID, err)
	}
	defer rows.Close()

	out := make([]model.Skill, 0)
	for rows.Next() {
		skill, err := scanSkill(rows)
		if err != nil {
			return nil, wrapID("list profile skills", profileID, err)
		}
		out = append(out, *skill)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list profile skills", profileID, err)
	}
	return out, nil
}

// loadProfileLinks fills SkillIDs and MemoryIDs. Profile memories are the rows
// with scope=profile and profile_id=id; there is no memory join table.
func (s *Store) loadProfileLinks(ctx context.Context, p *model.AgentProfile) error {
	return loadProfileLinks(ctx, s.db, p)
}

// loadProfileLinks is the shared reader used by the live store and the export
// snapshot transaction. It must not run while another *sql.Rows is open on the
// single-connection store.
func loadProfileLinks(ctx context.Context, q sqlQueryer, p *model.AgentProfile) error {
	rows, err := q.QueryContext(ctx, `
		SELECT ps.skill_id
		FROM profile_skill ps
		JOIN skill sk ON sk.id = ps.skill_id
		WHERE ps.profile_id = ? AND sk.archived = 0
		ORDER BY sk.name ASC, sk.id ASC`, p.ID)
	if err != nil {
		return err
	}
	p.SkillIDs = make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		p.SkillIDs = append(p.SkillIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	rows, err = q.QueryContext(ctx, `
		SELECT id FROM memory
		WHERE scope = ? AND profile_id = ? AND archived = 0
		ORDER BY pinned DESC, importance DESC, updated_at DESC, id ASC`,
		model.MemoryScopeProfile, p.ID)
	if err != nil {
		return err
	}
	p.MemoryIDs = make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		p.MemoryIDs = append(p.MemoryIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	return rows.Close()
}

func scanProfile(sc rowScanner) (*model.AgentProfile, error) {
	var (
		p         model.AgentProfile
		worktree  int
		archived  int
		platform  int
		createdAt int64
		updatedAt int64
	)
	if err := sc.Scan(&p.ID, &p.Name, &p.Role, &p.Instructions, &p.Emoji,
		&p.Accent, &p.AgentKind, &p.RepoPath, &worktree, &p.RubricID,
		&archived, &createdAt, &updatedAt, &p.ProjectID,
		&p.AgentModel, &p.AgentEffort, &p.AgentAccount,
		&p.PermissionMode, &platform, &p.AutocompactTokens); err != nil {
		return nil, err
	}
	p.Worktree = worktree != 0
	p.PlatformCore = platform != 0
	p.Archived = archived != 0
	p.CreatedAt = fromMillis(createdAt)
	p.UpdatedAt = fromMillis(updatedAt)
	p.SkillIDs = []string{}
	p.MemoryIDs = []string{}
	return &p, nil
}

// dedupeStrings trims, drops empty values and keeps first occurrence order.
func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
