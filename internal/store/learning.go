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

const learningColumns = `id, COALESCE(project_id, ''), task_id, run_id,
	COALESCE(profile_id, ''), kind, title, summary, content, category,
	importance, when_to_use, group_name, tags, fingerprint, status, COALESCE(accepted_id, ''),
	created_at, updated_at`

// LearningFilter narrows ListLearnings. Zero values mean every proposed row in
// every project.
type LearningFilter struct {
	ProjectID string
	TaskID    string
	ProfileID string
	// Status is proposed, accepted or dismissed. Empty means every status.
	Status string
	Kind   string
	Limit  int
}

// CreateLearning stores one agent proposal. The (task_id, fingerprint) key
// makes re-reading a transcript idempotent: a duplicate returns inserted=false
// and the existing row.
func (s *Store) CreateLearning(ctx context.Context, l model.Learning) (*model.Learning, bool, error) {
	if l.ID == "" {
		id, err := newID("lrn")
		if err != nil {
			return nil, false, wrap("create learning", err)
		}
		l.ID = id
	}
	l.TaskID = strings.TrimSpace(l.TaskID)
	l.RunID = strings.TrimSpace(l.RunID)
	l.ProfileID = strings.TrimSpace(l.ProfileID)
	l.Kind = strings.TrimSpace(l.Kind)
	l.Title = strings.TrimSpace(l.Title)
	l.Summary = strings.TrimSpace(l.Summary)
	l.Content = strings.TrimSpace(l.Content)
	l.Category = strings.TrimSpace(l.Category)
	l.WhenToUse = strings.TrimSpace(l.WhenToUse)
	l.Group = NormalizeSkillGroup(l.Group)
	if l.Kind == model.LearningKindMemory {
		l.Group = ""
	}
	l.Tags = normalizeTags(l.Tags)
	l.Fingerprint = strings.TrimSpace(l.Fingerprint)
	if l.TaskID == "" || l.RunID == "" {
		return nil, false, errors.New("store: create learning: task_id and run_id are required")
	}
	if l.Kind != model.LearningKindMemory && l.Kind != model.LearningKindSkill {
		return nil, false, fmt.Errorf("store: create learning: kind %q must be memory or skill", l.Kind)
	}
	if l.Content == "" {
		return nil, false, errors.New("store: create learning: content is required")
	}
	if l.Fingerprint == "" {
		return nil, false, errors.New("store: create learning: fingerprint is required")
	}
	if l.Status == "" {
		l.Status = model.LearningStatusProposed
	}
	if l.Kind == model.LearningKindMemory {
		if l.Category == "" {
			l.Category = "project"
		}
		if l.Importance == 0 {
			l.Importance = 3
		}
		if l.Importance < 1 || l.Importance > 5 {
			return nil, false, fmt.Errorf("store: create learning: importance %d must be between 1 and 5", l.Importance)
		}
	}
	now := time.Now().UTC()
	if l.CreatedAt.IsZero() {
		l.CreatedAt = now
	}
	if l.UpdatedAt.IsZero() {
		l.UpdatedAt = l.CreatedAt
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO learning (id, project_id, task_id, run_id, profile_id, kind,
		                      title, summary, content, category, importance,
		                      when_to_use, group_name, tags, fingerprint, status,
		                      accepted_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(task_id, fingerprint) DO NOTHING`,
		l.ID, nullString(l.ProjectID), l.TaskID, l.RunID, nullString(l.ProfileID),
		l.Kind, l.Title, l.Summary, l.Content, l.Category, l.Importance,
		l.WhenToUse, l.Group, joinTags(l.Tags), l.Fingerprint, l.Status,
		nullString(l.AcceptedID), toMillis(l.CreatedAt), toMillis(l.UpdatedAt))
	if err != nil {
		return nil, false, wrapID("create learning", l.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, false, wrapID("create learning", l.ID, err)
	}
	if n == 0 {
		existing, err := s.findLearningByFingerprint(ctx, l.TaskID, l.Fingerprint)
		if err != nil {
			return nil, false, err
		}
		return existing, false, nil
	}
	created, err := s.GetLearning(ctx, l.ID)
	if err != nil {
		return nil, false, err
	}
	return created, true, nil
}

// GetLearning returns one proposal.
func (s *Store) GetLearning(ctx context.Context, id string) (*model.Learning, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+learningColumns+` FROM learning WHERE id = ?`, id)
	l, err := scanLearning(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get learning", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get learning", id, err)
	}
	return l, nil
}

func (s *Store) findLearningByFingerprint(ctx context.Context, taskID, fingerprint string) (*model.Learning, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+learningColumns+` FROM learning WHERE task_id = ? AND fingerprint = ?`,
		taskID, fingerprint)
	l, err := scanLearning(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrap("find learning", ErrNotFound)
	}
	if err != nil {
		return nil, wrap("find learning", err)
	}
	return l, nil
}

// CountLearnings counts proposals in one status, scoped to a project when
// projectID is non-empty.
func (s *Store) CountLearnings(ctx context.Context, projectID, status string) (int, error) {
	query := `SELECT COUNT(*) FROM learning WHERE status = ?`
	args := []any{status}
	if projectID != "" {
		query += ` AND project_id = ?`
		args = append(args, projectID)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, wrap("count learnings", err)
	}
	return count, nil
}

// ListLearnings returns proposals newest first.
func (s *Store) ListLearnings(ctx context.Context, f LearningFilter) ([]model.Learning, error) {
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
	if f.ProfileID != "" {
		where = append(where, "profile_id = ?")
		args = append(args, f.ProfileID)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, f.Kind)
	}
	query := `SELECT ` + learningColumns + ` FROM learning`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	query += " ORDER BY created_at DESC, id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list learnings", err)
	}
	defer rows.Close()

	out := make([]model.Learning, 0)
	for rows.Next() {
		l, err := scanLearning(rows)
		if err != nil {
			return nil, wrap("list learnings", err)
		}
		out = append(out, *l)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list learnings", err)
	}
	return out, nil
}

// SetLearningStatus records the human decision. acceptedID is the created
// memory or skill id and is required for accepted.
func (s *Store) SetLearningStatus(ctx context.Context, id, status, acceptedID string) (*model.Learning, error) {
	switch status {
	case model.LearningStatusProposed, model.LearningStatusAccepted, model.LearningStatusDismissed:
	default:
		return nil, fmt.Errorf("store: set learning status: status %q is not valid", status)
	}
	if status == model.LearningStatusAccepted && strings.TrimSpace(acceptedID) == "" {
		return nil, errors.New("store: set learning status: accepted_id is required for accepted")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE learning SET status = ?, accepted_id = ?, updated_at = ?
		WHERE id = ?`,
		status, nullString(strings.TrimSpace(acceptedID)), time.Now().UnixMilli(), id)
	if err != nil {
		return nil, wrapID("set learning status", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("set learning status", id, err)
	}
	if n == 0 {
		return nil, wrapID("set learning status", id, ErrNotFound)
	}
	return s.GetLearning(ctx, id)
}

func scanLearning(sc rowScanner) (*model.Learning, error) {
	var (
		l         model.Learning
		tags      string
		createdAt int64
		updatedAt int64
	)
	if err := sc.Scan(&l.ID, &l.ProjectID, &l.TaskID, &l.RunID, &l.ProfileID,
		&l.Kind, &l.Title, &l.Summary, &l.Content, &l.Category,
		&l.Importance, &l.WhenToUse, &l.Group, &tags, &l.Fingerprint, &l.Status,
		&l.AcceptedID, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	l.Tags = splitTags(tags)
	l.CreatedAt = fromMillis(createdAt)
	l.UpdatedAt = fromMillis(updatedAt)
	return &l, nil
}
