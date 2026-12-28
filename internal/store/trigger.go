package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const triggerColumns = `id, COALESCE(project_id, ''), name, prompt,
	COALESCE(template_id, ''), COALESCE(repo_path, ''),
	COALESCE(agent_kind, ''), COALESCE(agent_model, ''), COALESCE(agent_effort, ''),
	worktree, enabled, secret_hash, skip_while_active, min_interval_seconds,
	last_fired_at, COALESCE(last_task_id, ''), fire_count, created_at, updated_at,
	action, COALESCE(last_issue_id, ''),
	COALESCE((SELECT issue.number FROM issue WHERE issue.id = task_trigger.last_issue_id), 0),
	COALESCE((SELECT issue_project.prefix FROM issue_project
		WHERE issue_project.project_id = task_trigger.project_id), ''),
	permission_mode, kept_settings, paused_reason`

// CreateTrigger inserts an inbound trigger. A missing id is generated and
// CreatedAt/UpdatedAt default to now. SecretHash is required: the orchestrator
// generates the secret and stores only its hash.
func (s *Store) CreateTrigger(ctx context.Context, trg model.Trigger) (*model.Trigger, error) {
	if trg.ID == "" {
		id, err := newID("trg")
		if err != nil {
			return nil, wrap("create trigger", err)
		}
		trg.ID = id
	}
	if err := validateTrigger(trg); err != nil {
		return nil, err
	}
	if strings.TrimSpace(trg.SecretHash) == "" {
		return nil, errors.New("store: trigger: secret hash is required")
	}
	now := time.Now().UTC()
	if trg.CreatedAt.IsZero() {
		trg.CreatedAt = now
	}
	if trg.UpdatedAt.IsZero() {
		trg.UpdatedAt = trg.CreatedAt
	}
	kept, err := encodeKept(trg.KeptSettings)
	if err != nil {
		return nil, wrapID("create trigger", trg.ID, err)
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO task_trigger (id, project_id, name, prompt,
		                          template_id, repo_path, agent_kind, agent_model,
		                          agent_effort, worktree, enabled, secret_hash,
		                          skip_while_active, min_interval_seconds,
		                          last_fired_at, last_task_id, fire_count,
		                          created_at, updated_at, action, permission_mode,
		                          kept_settings)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		trg.ID, nullString(trg.ProjectID), trg.Name, trg.Prompt,
		nullString(trg.TemplateID),
		nullString(trg.RepoPath), nullString(trg.AgentKind),
		nullString(trg.AgentModel), nullString(trg.AgentEffort),
		boolInt(trg.Worktree), boolInt(trg.Enabled), trg.SecretHash,
		boolInt(trg.SkipWhileActive), trg.MinIntervalSeconds,
		millisPtr(trg.LastFiredAt), nullString(trg.LastTaskID), trg.FireCount,
		toMillis(trg.CreatedAt), toMillis(trg.UpdatedAt), triggerAction(trg.Action),
		permissionModeOrCLI(trg.PermissionMode), kept); err != nil {
		return nil, wrapID("create trigger", trg.ID, err)
	}
	return s.GetTrigger(ctx, trg.ID)
}

// GetTrigger returns one trigger, including its secret hash.
func (s *Store) GetTrigger(ctx context.Context, id string) (*model.Trigger, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+triggerColumns+` FROM task_trigger WHERE id = ?`, id)
	trg, err := scanTrigger(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get trigger", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get trigger", id, err)
	}
	return trg, nil
}

// ListTriggers returns triggers ordered by name and id, scoped to one project
// when projectID is non-empty. Disabled triggers are included.
func (s *Store) ListTriggers(ctx context.Context, projectID string) ([]model.Trigger, error) {
	return listTriggers(ctx, s.db, projectID)
}

// UpdateTrigger replaces the mutable configuration of a trigger. The secret
// hash and the fire state (last_fired_at, last_task_id, fire_count) are never
// changed here: rotation and firing have their own narrow writes.
func (s *Store) UpdateTrigger(ctx context.Context, trg model.Trigger) (*model.Trigger, error) {
	if trg.ID == "" {
		return nil, errors.New("store: update trigger: id is required")
	}
	if err := validateTrigger(trg); err != nil {
		return nil, err
	}
	updatedAt := trg.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	kept, err := encodeKept(trg.KeptSettings)
	if err != nil {
		return nil, wrapID("update trigger", trg.ID, err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_trigger
		SET name = ?, prompt = ?, template_id = ?,
		    repo_path = ?, agent_kind = ?, agent_model = ?, agent_effort = ?,
		    worktree = ?, enabled = ?, skip_while_active = ?,
		    min_interval_seconds = ?, action = ?, updated_at = ?, permission_mode = ?,
		    kept_settings = ?,
		    paused_reason = CASE WHEN ? = 1 THEN '' ELSE paused_reason END
		WHERE id = ?`,
		trg.Name, trg.Prompt,
		nullString(trg.TemplateID), nullString(trg.RepoPath),
		nullString(trg.AgentKind), nullString(trg.AgentModel),
		nullString(trg.AgentEffort), boolInt(trg.Worktree),
		boolInt(trg.Enabled), boolInt(trg.SkipWhileActive),
		trg.MinIntervalSeconds, triggerAction(trg.Action), toMillis(updatedAt),
		permissionModeOrCLI(trg.PermissionMode), kept, boolInt(trg.Enabled), trg.ID)
	if err != nil {
		return nil, wrapID("update trigger", trg.ID, err)
	}
	if err := triggerRowsAffected(res, "update trigger", trg.ID); err != nil {
		return nil, err
	}
	return s.GetTrigger(ctx, trg.ID)
}

// SetTriggerEnabled switches a trigger on or off and changes nothing else.
// Switching it on clears why the upgrade had paused it.
func (s *Store) SetTriggerEnabled(ctx context.Context, id string, enabled bool) error {
	if id == "" {
		return errors.New("store: set trigger enabled: id is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_trigger
		SET enabled = ?1, updated_at = ?2,
		    paused_reason = CASE WHEN ?1 = 1 THEN '' ELSE paused_reason END
		WHERE id = ?3`,
		boolInt(enabled), toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set trigger enabled", id, err)
	}
	return triggerRowsAffected(res, "set trigger enabled", id)
}

// SetTriggerSecret replaces the stored secret hash. The previous secret stops
// working as soon as this returns.
func (s *Store) SetTriggerSecret(ctx context.Context, id, secretHash string) error {
	if id == "" {
		return errors.New("store: set trigger secret: id is required")
	}
	if strings.TrimSpace(secretHash) == "" {
		return errors.New("store: set trigger secret: hash is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE task_trigger SET secret_hash = ?, updated_at = ? WHERE id = ?`,
		secretHash, toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set trigger secret", id, err)
	}
	return triggerRowsAffected(res, "set trigger secret", id)
}

// DeleteTrigger removes a trigger and its idempotency keys in one
// transaction. Tasks it created keep their history and trigger_id.
func (s *Store) DeleteTrigger(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("delete trigger", id, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `DELETE FROM task_trigger WHERE id = ?`, id)
	if err != nil {
		return wrapID("delete trigger", id, err)
	}
	if err := triggerRowsAffected(res, "delete trigger", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM task_trigger_fire WHERE trigger_id = ?`, id); err != nil {
		return wrapID("delete trigger", id, err)
	}
	if err := tx.Commit(); err != nil {
		return wrapID("delete trigger", id, err)
	}
	return nil
}

// TriggerFireByKey returns the task an earlier call with the same
// Idempotency-Key created, when that call happened at or after since. It
// returns "" when there is none.
func (s *Store) TriggerFireByKey(ctx context.Context, triggerID, key string, since time.Time) (string, error) {
	var taskID string
	err := s.db.QueryRowContext(ctx, `
		SELECT task_id FROM task_trigger_fire
		WHERE trigger_id = ? AND idempotency_key = ? AND created_at >= ?`,
		triggerID, key, toMillis(since)).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", wrapID("trigger fire by key", triggerID, err)
	}
	return taskID, nil
}

// RecordTriggerFire records a call that created a task, in one transaction:
// it sets last_fired_at and last_task_id, increments fire_count, remembers the
// Idempotency-Key (when given) and prunes keys older than pruneBefore. A key
// that is still remembered but older than the replay window is replaced.
func (s *Store) RecordTriggerFire(ctx context.Context, triggerID string, firedAt time.Time, taskID, key string, pruneBefore time.Time) error {
	if triggerID == "" || taskID == "" {
		return errors.New("store: record trigger fire: trigger and task ids are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("record trigger fire", triggerID, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE task_trigger
		SET last_fired_at = ?, last_task_id = ?, fire_count = fire_count + 1,
		    updated_at = ?
		WHERE id = ?`,
		toMillis(firedAt), taskID, toMillis(time.Now().UTC()), triggerID)
	if err != nil {
		return wrapID("record trigger fire", triggerID, err)
	}
	if err := triggerRowsAffected(res, "record trigger fire", triggerID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM task_trigger_fire WHERE created_at < ?`, toMillis(pruneBefore)); err != nil {
		return wrapID("record trigger fire", triggerID, err)
	}
	if key != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO task_trigger_fire (trigger_id, idempotency_key, task_id, created_at)
			VALUES (?, ?, ?, ?)`,
			triggerID, key, taskID, toMillis(firedAt)); err != nil {
			return wrapID("record trigger fire", triggerID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrapID("record trigger fire", triggerID, err)
	}
	return nil
}

// validateTrigger enforces the store-level invariants: a name and a prompt
// and a non-negative minimum interval. Template and agent checks
// belong to the orchestrator, which resolves them.
func validateTrigger(trg model.Trigger) error {
	if strings.TrimSpace(trg.Name) == "" {
		return errors.New("store: trigger: name is required")
	}
	if strings.TrimSpace(trg.Prompt) == "" {
		return errors.New("store: trigger: prompt is required")
	}
	if trg.MinIntervalSeconds < 0 {
		return errors.New("store: trigger: min_interval_seconds must be >= 0")
	}
	switch trg.Action {
	case "", model.TriggerActionTask, model.TriggerActionIssue:
	default:
		return errors.New("store: trigger: action must be task or issue")
	}
	return nil
}

// triggerAction stores an empty action as the default, task.
func triggerAction(action string) string {
	if action == "" {
		return model.TriggerActionTask
	}
	return action
}

// TriggerIssueFireByKey returns the issue an earlier call of an issue trigger
// with the same Idempotency-Key filed, when that call happened at or after
// since. It returns "" when there is none.
func (s *Store) TriggerIssueFireByKey(ctx context.Context, triggerID, key string, since time.Time) (string, error) {
	var issueID string
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(issue_id, '') FROM task_trigger_fire
		WHERE trigger_id = ? AND idempotency_key = ? AND created_at >= ?`,
		triggerID, key, toMillis(since)).Scan(&issueID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", wrapID("trigger issue fire by key", triggerID, err)
	}
	return issueID, nil
}

// RecordTriggerIssueFire is RecordTriggerFire for an issue trigger: it sets
// last_fired_at and last_issue_id, increments fire_count, remembers the
// Idempotency-Key against the issue and prunes old keys.
func (s *Store) RecordTriggerIssueFire(ctx context.Context, triggerID string, firedAt time.Time, issueID, key string, pruneBefore time.Time) error {
	if triggerID == "" || issueID == "" {
		return errors.New("store: record trigger issue fire: trigger and issue ids are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("record trigger issue fire", triggerID, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE task_trigger
		SET last_fired_at = ?, last_issue_id = ?, fire_count = fire_count + 1,
		    updated_at = ?
		WHERE id = ?`,
		toMillis(firedAt), issueID, toMillis(time.Now().UTC()), triggerID)
	if err != nil {
		return wrapID("record trigger issue fire", triggerID, err)
	}
	if err := triggerRowsAffected(res, "record trigger issue fire", triggerID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM task_trigger_fire WHERE created_at < ?`, toMillis(pruneBefore)); err != nil {
		return wrapID("record trigger issue fire", triggerID, err)
	}
	if key != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO task_trigger_fire (trigger_id, idempotency_key, task_id, issue_id, created_at)
			VALUES (?, ?, '', ?, ?)`,
			triggerID, key, issueID, toMillis(firedAt)); err != nil {
			return wrapID("record trigger issue fire", triggerID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return wrapID("record trigger issue fire", triggerID, err)
	}
	return nil
}

func listTriggers(ctx context.Context, q sqlQueryer, projectID string) ([]model.Trigger, error) {
	query := `SELECT ` + triggerColumns + ` FROM task_trigger`
	var args []any
	if projectID != "" {
		query += ` WHERE project_id = ?`
		args = append(args, projectID)
	}
	query += ` ORDER BY name ASC, id ASC`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list triggers", err)
	}
	defer rows.Close()
	out := make([]model.Trigger, 0)
	for rows.Next() {
		trg, err := scanTrigger(rows)
		if err != nil {
			return nil, wrap("list triggers", err)
		}
		out = append(out, *trg)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list triggers", err)
	}
	return out, nil
}

func scanTrigger(sc rowScanner) (*model.Trigger, error) {
	var (
		trg       model.Trigger
		worktree  int
		enabled   int
		skip      int
		lastFired sql.NullInt64
		createdAt int64
		updatedAt int64
		issueNum  int
		prefix    string
		kept      sql.NullString
	)
	if err := sc.Scan(&trg.ID, &trg.ProjectID, &trg.Name, &trg.Prompt,
		&trg.TemplateID, &trg.RepoPath, &trg.AgentKind,
		&trg.AgentModel, &trg.AgentEffort, &worktree, &enabled,
		&trg.SecretHash, &skip, &trg.MinIntervalSeconds, &lastFired,
		&trg.LastTaskID, &trg.FireCount, &createdAt, &updatedAt,
		&trg.Action, &trg.LastIssueID, &issueNum, &prefix, &trg.PermissionMode,
		&kept, &trg.PausedReason); err != nil {
		return nil, err
	}
	settings, err := decodeKept(kept)
	if err != nil {
		return nil, err
	}
	trg.KeptSettings = settings
	// The identifier is read live, so a prefix change or a deleted issue shows
	// up here without rewriting the trigger.
	if trg.LastIssueID != "" && issueNum > 0 {
		trg.LastIssueIdentifier = IssueIdentifier(prefix, issueNum)
	}
	trg.Worktree = worktree != 0
	trg.Enabled = enabled != 0
	trg.SkipWhileActive = skip != 0
	trg.LastFiredAt = timePtrFromNull(lastFired)
	trg.CreatedAt = fromMillis(createdAt)
	trg.UpdatedAt = fromMillis(updatedAt)
	return &trg, nil
}

func triggerRowsAffected(res sql.Result, operation, id string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID(operation, id, err)
	}
	if n == 0 {
		return wrapID(operation, id, ErrNotFound)
	}
	return nil
}
