package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const rubricColumns = `id, COALESCE(project_id, ''), name, description,
	criteria, archived, created_at, updated_at, COALESCE(check_ids, '')`

// encodeCriteria serializes an ordered criteria list for storage. An empty list
// is stored as NULL by callers so a task without a rubric is indistinguishable
// from a legacy row.
func encodeCriteria(criteria []string) string {
	clean := make([]string, 0, len(criteria))
	for _, c := range criteria {
		if c = strings.TrimSpace(c); c != "" {
			clean = append(clean, c)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeCriteria reads a stored JSON array. A malformed or legacy value reads
// as no rubric instead of failing the whole task row.
func decodeCriteria(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var criteria []string
	if err := json.Unmarshal([]byte(raw), &criteria); err != nil {
		return nil
	}
	clean := make([]string, 0, len(criteria))
	for _, c := range criteria {
		if c = strings.TrimSpace(c); c != "" {
			clean = append(clean, c)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	return clean
}

// RubricFilter narrows ListRubrics.
type RubricFilter struct {
	ProjectID       string
	Query           string // case-insensitive match on name/description/criteria
	IncludeArchived bool
}

// CreateRubric stores a definition-of-done checklist.
func (s *Store) CreateRubric(ctx context.Context, r model.Rubric) (*model.Rubric, error) {
	if r.ID == "" {
		id, err := newID("rbc")
		if err != nil {
			return nil, wrap("create rubric", err)
		}
		r.ID = id
	}
	r.Name = strings.TrimSpace(r.Name)
	r.Description = strings.TrimSpace(r.Description)
	if r.Name == "" {
		return nil, errors.New("store: create rubric: name is required")
	}
	if len(r.Criteria) == 0 {
		return nil, errors.New("store: create rubric: at least one criterion is required")
	}
	now := time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO rubric (id, project_id, name, description, criteria,
		                    archived, created_at, updated_at, check_ids)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, nullString(r.ProjectID), r.Name, r.Description,
		encodeCriteria(r.Criteria), boolInt(r.Archived),
		toMillis(r.CreatedAt), toMillis(r.UpdatedAt),
		nullString(encodeCheckIDs(r.CheckIDs))); err != nil {
		return nil, wrapID("create rubric", r.ID, err)
	}
	return s.GetRubric(ctx, r.ID)
}

// GetRubric returns one rubric.
func (s *Store) GetRubric(ctx context.Context, id string) (*model.Rubric, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+rubricColumns+` FROM rubric WHERE id = ?`, id)
	r, err := scanRubric(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get rubric", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get rubric", id, err)
	}
	return r, nil
}

// ListRubrics returns rubrics in name order.
func (s *Store) ListRubrics(ctx context.Context, f RubricFilter) ([]model.Rubric, error) {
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
		like := "%" + escapeLike(f.Query) + "%"
		where = append(where, `(name LIKE ? ESCAPE '\' OR description LIKE ? ESCAPE '\'
			OR criteria LIKE ? ESCAPE '\')`)
		args = append(args, like, like, like)
	}
	query := `SELECT ` + rubricColumns + ` FROM rubric`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY archived ASC, name ASC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list rubrics", err)
	}
	defer rows.Close()

	out := make([]model.Rubric, 0)
	for rows.Next() {
		r, err := scanRubric(rows)
		if err != nil {
			return nil, wrap("list rubrics", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list rubrics", err)
	}
	return out, nil
}

// UpdateRubric replaces the mutable fields of a rubric. created_at is
// immutable; project_id is only written when non-empty.
func (s *Store) UpdateRubric(ctx context.Context, r model.Rubric) (*model.Rubric, error) {
	if r.ID == "" {
		return nil, errors.New("store: update rubric: id is required")
	}
	r.Name = strings.TrimSpace(r.Name)
	r.Description = strings.TrimSpace(r.Description)
	if r.Name == "" {
		return nil, errors.New("store: update rubric: name is required")
	}
	if len(r.Criteria) == 0 {
		return nil, errors.New("store: update rubric: at least one criterion is required")
	}
	updatedAt := r.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE rubric
		SET name = ?, description = ?, criteria = ?, archived = ?,
		    updated_at = ?, check_ids = ?,
		    project_id = CASE WHEN ? = '' THEN project_id ELSE ? END
		WHERE id = ?`,
		r.Name, r.Description, encodeCriteria(r.Criteria), boolInt(r.Archived),
		toMillis(updatedAt), nullString(encodeCheckIDs(r.CheckIDs)),
		r.ProjectID, r.ProjectID, r.ID)
	if err != nil {
		return nil, wrapID("update rubric", r.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update rubric", r.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update rubric", r.ID, ErrNotFound)
	}
	return s.GetRubric(ctx, r.ID)
}

// DeleteRubric removes one rubric. Profiles and tasks keep their dangling id;
// a task's snapshot is unaffected. Checks for tasks that used it remain.
func (s *Store) DeleteRubric(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM rubric WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete rubric", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("delete rubric", id, err)
	}
	if n == 0 {
		return wrapID("delete rubric", id, ErrNotFound)
	}
	return nil
}

// ListRubricChecks returns the recorded review state for a task, in position
// order. Criteria without a row are simply absent and read as open.
func (s *Store) ListRubricChecks(ctx context.Context, taskID string) ([]model.RubricCheck, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT position, state, COALESCE(note, ''), updated_at
		FROM rubric_check WHERE task_id = ? ORDER BY position ASC`, taskID)
	if err != nil {
		return nil, wrapID("list rubric checks", taskID, err)
	}
	defer rows.Close()

	out := make([]model.RubricCheck, 0)
	for rows.Next() {
		var (
			c         model.RubricCheck
			updatedAt int64
		)
		if err := rows.Scan(&c.Position, &c.State, &c.Note, &updatedAt); err != nil {
			return nil, wrapID("list rubric checks", taskID, err)
		}
		at := fromMillis(updatedAt)
		c.UpdatedAt = &at
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list rubric checks", taskID, err)
	}
	return out, nil
}

// SetRubricCheck records one verdict. The caller validates the position
// against the task's rubric snapshot.
func (s *Store) SetRubricCheck(ctx context.Context, taskID string, position int, state, note string) error {
	if taskID == "" {
		return errors.New("store: set rubric check: task id is required")
	}
	if position < 0 {
		return errors.New("store: set rubric check: position must be >= 0")
	}
	if state != model.RubricStatePass && state != model.RubricStateOpen {
		return fmt.Errorf("store: set rubric check: state %q must be open or pass", state)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO rubric_check (task_id, position, state, note, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(task_id, position) DO UPDATE SET
			state = excluded.state, note = excluded.note,
			updated_at = excluded.updated_at`,
		taskID, position, state, strings.TrimSpace(note), time.Now().UnixMilli()); err != nil {
		return wrapID("set rubric check", taskID, err)
	}
	return nil
}

// ResetRubricChecks clears every verdict for a task. A new attempt means the
// previous human sign-off no longer applies; the criteria snapshot stays.
func (s *Store) ResetRubricChecks(ctx context.Context, taskID string) error {
	if taskID == "" {
		return errors.New("store: reset rubric checks: task id is required")
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM rubric_check WHERE task_id = ?`, taskID); err != nil {
		return wrapID("reset rubric checks", taskID, err)
	}
	return nil
}

// CountRubricKept counts the schedules and triggers whose kept settings take
// the rubric.
func (s *Store) CountRubricKept(ctx context.Context, id string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM schedule WHERE json_extract(kept_settings, '$.rubric_id') = ?1)
		     + (SELECT COUNT(*) FROM task_trigger WHERE json_extract(kept_settings, '$.rubric_id') = ?1)`,
		id).Scan(&count); err != nil {
		return 0, wrapID("count kept rubrics", id, err)
	}
	return count, nil
}

func scanRubric(sc rowScanner) (*model.Rubric, error) {
	var (
		r         model.Rubric
		criteria  string
		archived  int
		createdAt int64
		updatedAt int64
		checkIDs  string
	)
	if err := sc.Scan(&r.ID, &r.ProjectID, &r.Name, &r.Description,
		&criteria, &archived, &createdAt, &updatedAt, &checkIDs); err != nil {
		return nil, err
	}
	r.Criteria = decodeCriteria(criteria)
	if r.Criteria == nil {
		r.Criteria = []string{}
	}
	// A binding that no longer lines up with the criteria reads as unbound.
	if ids := decodeCheckIDs(checkIDs); len(ids) == len(r.Criteria) {
		r.CheckIDs = ids
	}
	r.Archived = archived != 0
	r.CreatedAt = fromMillis(createdAt)
	r.UpdatedAt = fromMillis(updatedAt)
	return &r, nil
}
