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

const memoryColumns = `id, content, category, importance, pinned, tags,
	when_to_use, scope, COALESCE(profile_id, ''), COALESCE(repo_path, ''),
	source, archived, created_at, updated_at, COALESCE(project_id, '')`

// MemoryFilter narrows ListMemories. Zero values mean "every active memory".
type MemoryFilter struct {
	Scope string
	// ProjectID scopes the list to one project. Empty means every project.
	ProjectID       string
	ProfileID       string
	RepoPath        string
	Category        string
	Query           string // case-insensitive match on content/when_to_use/tags
	Pinned          *bool
	IncludeArchived bool
	Limit           int
	Offset          int
}

// CreateMemory inserts a standing fact. Missing id, category, importance,
// scope and source are defaulted and then validated.
func (s *Store) CreateMemory(ctx context.Context, m model.Memory) (*model.Memory, error) {
	if m.ID == "" {
		id, err := newID("mem")
		if err != nil {
			return nil, wrap("create memory", err)
		}
		m.ID = id
	}
	m.Content = strings.TrimSpace(m.Content)
	m.Category = strings.TrimSpace(m.Category)
	m.Scope = strings.TrimSpace(m.Scope)
	m.Source = strings.TrimSpace(m.Source)
	m.ProfileID = strings.TrimSpace(m.ProfileID)
	m.RepoPath = strings.TrimSpace(m.RepoPath)
	if m.Category == "" {
		m.Category = "project"
	}
	if m.Scope == "" {
		m.Scope = model.MemoryScopeGlobal
	}
	if m.Source == "" {
		m.Source = model.MemorySourceUser
	}
	if m.Importance == 0 {
		m.Importance = 3
	}
	m.Tags = normalizeTags(m.Tags)
	if err := validateMemory(m); err != nil {
		return nil, fmt.Errorf("store: create memory: %w", err)
	}
	now := time.Now().UTC()
	if m.CreatedAt.IsZero() {
		m.CreatedAt = now
	}
	if m.UpdatedAt.IsZero() {
		m.UpdatedAt = m.CreatedAt
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO memory (id, content, category, importance, pinned, tags,
		                    when_to_use, scope, profile_id, repo_path, source,
		                    archived, created_at, updated_at, project_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.Content, m.Category, m.Importance, boolInt(m.Pinned),
		joinTags(m.Tags), m.WhenToUse, m.Scope, nullString(m.ProfileID),
		nullString(m.RepoPath), m.Source, boolInt(m.Archived),
		toMillis(m.CreatedAt), toMillis(m.UpdatedAt),
		nullString(m.ProjectID)); err != nil {
		return nil, wrapID("create memory", m.ID, err)
	}
	return s.GetMemory(ctx, m.ID)
}

// GetMemory returns one memory.
func (s *Store) GetMemory(ctx context.Context, id string) (*model.Memory, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+memoryColumns+` FROM memory WHERE id = ?`, id)
	m, err := scanMemory(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get memory", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get memory", id, err)
	}
	return m, nil
}

// ListMemories returns memories matching f, pinned/high-importance first.
func (s *Store) ListMemories(ctx context.Context, f MemoryFilter) ([]model.Memory, error) {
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
	if f.Scope != "" {
		where = append(where, "scope = ?")
		args = append(args, f.Scope)
	}
	if f.ProfileID != "" {
		where = append(where, "profile_id = ?")
		args = append(args, f.ProfileID)
	}
	if f.RepoPath != "" {
		where = append(where, "repo_path = ?")
		args = append(args, f.RepoPath)
	}
	if f.Category != "" {
		where = append(where, "category = ?")
		args = append(args, f.Category)
	}
	if f.Pinned != nil {
		where = append(where, "pinned = ?")
		args = append(args, boolInt(*f.Pinned))
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		where = append(where, `(content LIKE ? ESCAPE '\' OR when_to_use LIKE ? ESCAPE '\'
			OR tags LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}
	query := `SELECT ` + memoryColumns + ` FROM memory`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = -1
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	query += " ORDER BY pinned DESC, importance DESC, updated_at DESC, id ASC LIMIT ? OFFSET ?"
	args = append(args, limit, offset)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list memories", err)
	}
	defer rows.Close()

	out := make([]model.Memory, 0)
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, wrap("list memories", err)
		}
		out = append(out, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list memories", err)
	}
	return out, nil
}

// UpdateMemory replaces the mutable fields of a memory. created_at is
// immutable. Out-of-range importance or an unknown scope/source is refused.
func (s *Store) UpdateMemory(ctx context.Context, m model.Memory) (*model.Memory, error) {
	if m.ID == "" {
		return nil, errors.New("store: update memory: id is required")
	}
	m.Content = strings.TrimSpace(m.Content)
	m.Category = strings.TrimSpace(m.Category)
	m.Scope = strings.TrimSpace(m.Scope)
	m.Source = strings.TrimSpace(m.Source)
	m.ProfileID = strings.TrimSpace(m.ProfileID)
	m.RepoPath = strings.TrimSpace(m.RepoPath)
	if m.Category == "" {
		m.Category = "project"
	}
	if m.Scope == "" {
		m.Scope = model.MemoryScopeGlobal
	}
	if m.Source == "" {
		m.Source = model.MemorySourceUser
	}
	if m.Importance == 0 {
		m.Importance = 3
	}
	m.Tags = normalizeTags(m.Tags)
	if err := validateMemory(m); err != nil {
		return nil, fmt.Errorf("store: update memory: %w", err)
	}
	updatedAt := m.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE memory
		SET content = ?, category = ?, importance = ?, pinned = ?, tags = ?,
		    when_to_use = ?, scope = ?, profile_id = ?, repo_path = ?,
		    source = ?, archived = ?, updated_at = ?,
		    project_id = CASE WHEN ? = '' THEN project_id ELSE ? END
		WHERE id = ?`,
		m.Content, m.Category, m.Importance, boolInt(m.Pinned),
		joinTags(m.Tags), m.WhenToUse, m.Scope, nullString(m.ProfileID),
		nullString(m.RepoPath), m.Source, boolInt(m.Archived),
		toMillis(updatedAt), m.ProjectID, m.ProjectID, m.ID)
	if err != nil {
		return nil, wrapID("update memory", m.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update memory", m.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update memory", m.ID, ErrNotFound)
	}
	return s.GetMemory(ctx, m.ID)
}

// DeleteMemory removes one memory.
func (s *Store) DeleteMemory(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM memory WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete memory", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete memory", id, err)
	}
	if n == 0 {
		return wrapID("delete memory", id, ErrNotFound)
	}
	return nil
}

func validateMemory(m model.Memory) error {
	if m.Content == "" {
		return errors.New("content is required")
	}
	switch m.Scope {
	case model.MemoryScopeGlobal, model.MemoryScopeProfile, model.MemoryScopeRepo:
	default:
		return fmt.Errorf("scope %q must be global, profile or repo", m.Scope)
	}
	switch m.Source {
	case model.MemorySourceUser, model.MemorySourceManual, model.MemorySourceLearned:
	default:
		return fmt.Errorf("source %q must be user, manual or learned", m.Source)
	}
	if m.Importance < 1 || m.Importance > 5 {
		return fmt.Errorf("importance %d must be between 1 and 5", m.Importance)
	}
	if m.Scope == model.MemoryScopeProfile && m.ProfileID == "" {
		return errors.New("profile_id is required for a profile-scoped memory")
	}
	if m.Scope == model.MemoryScopeRepo && m.RepoPath == "" {
		return errors.New("repo_path is required for a repo-scoped memory")
	}
	return nil
}

func scanMemory(sc rowScanner) (*model.Memory, error) {
	var (
		m         model.Memory
		pinned    int
		tags      string
		archived  int
		createdAt int64
		updatedAt int64
	)
	if err := sc.Scan(&m.ID, &m.Content, &m.Category, &m.Importance,
		&pinned, &tags, &m.WhenToUse, &m.Scope, &m.ProfileID, &m.RepoPath,
		&m.Source, &archived, &createdAt, &updatedAt, &m.ProjectID); err != nil {
		return nil, err
	}
	m.Pinned = pinned != 0
	m.Tags = splitTags(tags)
	m.Archived = archived != 0
	m.CreatedAt = fromMillis(createdAt)
	m.UpdatedAt = fromMillis(updatedAt)
	return &m, nil
}
