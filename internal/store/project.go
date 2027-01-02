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

// ErrProjectNotEmpty is returned when a project still owns durable work and
// therefore cannot be deleted. Tasks are the one thing the operator cannot
// throw away with a project; everything else goes with it.
var ErrProjectNotEmpty = errors.New("project has tasks")

const projectColumns = `id, name, path, COALESCE(description, ''), archived,
	cleanup_claude_scratchpads, created_at, updated_at,
	permission_mode, unattended_permission_mode, modules,
	container_image_source, container_image, runner_id, runner_path, runner_pool,
	protected_branches, close_merged_tasks, close_merged_since, sandbox, sandbox_settings,
	sandbox_personal, sandbox_exception`

// CreateProject inserts a project. A missing id is generated and
// CreatedAt/UpdatedAt default to now. When this is the first project in the
// database, rows written before projects existed are adopted into it so no
// history is orphaned.
func (s *Store) CreateProject(ctx context.Context, p model.Project) (*model.Project, error) {
	if err := prepareProject(&p); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrapID("create project", p.ID, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertProject(ctx, tx, p); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, wrapID("create project", p.ID, err)
	}
	return s.GetProject(ctx, p.ID)
}

// CreateLinkedProject is CreateProject for one that an agent of owner's makes:
// the project and its link to the agent exist together or not at all. It is
// ErrAgentLinksFull when the agent has limit links already.
func (s *Store) CreateLinkedProject(ctx context.Context, p model.Project, owner, agent string, limit int) (*model.Project, error) {
	if err := prepareProject(&p); err != nil {
		return nil, err
	}
	err := s.withSecureDelete(ctx, func(tx *sql.Tx) error {
		a, err := ownedThreadAgent(ctx, tx, owner, agent)
		if err != nil {
			return err
		}
		if len(a.ProjectIDs) >= limit {
			return ErrAgentLinksFull
		}
		if err := insertProject(ctx, tx, p); err != nil {
			return err
		}
		if err := setAgentLinks(ctx, tx, agent, append(a.ProjectIDs, p.ID)); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE thread_agent SET updated_at = ? WHERE id = ?`, time.Now().UnixMilli(), agent)
		return err
	})
	if err != nil {
		return nil, wrapID("create linked project", p.ID, err)
	}
	return s.GetProject(ctx, p.ID)
}

func prepareProject(p *model.Project) error {
	if p.ID == "" {
		id, err := newID("prj")
		if err != nil {
			return wrap("create project", err)
		}
		p.ID = id
	}
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("store: create project: name is required")
	}
	if strings.TrimSpace(p.Path) == "" {
		return errors.New("store: create project: path is required")
	}
	return nil
}

func insertProject(ctx context.Context, tx *sql.Tx, p model.Project) error {
	var existing int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM project`).Scan(&existing); err != nil {
		return wrapID("create project", p.ID, err)
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = p.CreatedAt
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO project (id, name, path, description, archived, cleanup_claude_scratchpads, created_at, updated_at,
		                     permission_mode, unattended_permission_mode, modules,
		                     container_image_source, container_image, runner_id, runner_path, runner_pool,
		                     protected_branches, close_merged_tasks, close_merged_since, sandbox)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Name, p.Path, p.Description, boolInt(p.Archived),
		boolInt(p.CleanupClaudeScratchpads), toMillis(p.CreatedAt), toMillis(p.UpdatedAt),
		permissionModeOr(p.PermissionMode, model.PermissionCLI),
		permissionModeOr(p.UnattendedPermissionMode, model.PermissionSandbox),
		encodeProjectModules(p.Modules), containerSourceOr(p.ContainerImageSource), p.ContainerImage,
		p.RunnerID, p.RunnerPath, EncodeRunnerPool(p.RunnerPool, p.RunnerLabels),
		encodeProtectedBranches(p.ProtectedBranches), boolInt(p.CloseMergedTasks), mergedSince(p),
		boolInt(p.Sandbox)); err != nil {
		return wrapID("create project", p.ID, err)
	}
	if p.Sandbox {
		// It has nothing to go back to; the record says so.
		who, _ := model.ActorFrom(ctx)
		if err := insertSandboxMove(ctx, tx, &model.SandboxMove{ProjectID: p.ID, To: model.SandboxStateOn,
			ByID: who.ID, By: who.Name, At: p.CreatedAt}); err != nil {
			return wrapID("create project", p.ID, err)
		}
	}
	// The first project inherits every row that predates projects.
	if existing == 0 {
		if err := adoptUnfiled(ctx, tx, p.ID); err != nil {
			return wrapID("adopt unfiled", p.ID, err)
		}
	}
	return nil
}

// adoptUnfiled assigns legacy rows to the first project. It is a one-time
// upgrade path, not a general "move everything" operation.
func adoptUnfiled(ctx context.Context, tx *sql.Tx, projectID string) error {
	for _, table := range []string{"task", "agent_profile", "skill", "memory", "schedule", "template"} {
		if _, err := tx.ExecContext(ctx,
			`UPDATE `+table+` SET project_id = ? WHERE project_id IS NULL OR project_id = ''`,
			projectID); err != nil {
			return err
		}
	}
	return nil
}

// GetProject returns one project with its counts.
func (s *Store) GetProject(ctx context.Context, id string) (*model.Project, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+projectColumns+` FROM project WHERE id = ?`, id)
	p, err := scanProject(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get project", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get project", id, err)
	}
	if err := s.attachProjectStats(ctx, p); err != nil {
		return nil, wrapID("project stats", id, err)
	}
	return p, nil
}

// ProjectFilter narrows ListProjects.
type ProjectFilter struct {
	IncludeArchived bool
	Query           string // case-insensitive match on name/path
}

// ListProjects returns projects ordered by name, with counts.
func (s *Store) ListProjects(ctx context.Context, f ProjectFilter) ([]model.Project, error) {
	var (
		where []string
		args  []any
	)
	if !f.IncludeArchived {
		where = append(where, "archived = 0")
	}
	if f.Query != "" {
		like := "%" + escapeLike(f.Query) + "%"
		where = append(where, `(name LIKE ? ESCAPE '\' OR path LIKE ? ESCAPE '\')`)
		args = append(args, like, like)
	}
	query := `SELECT ` + projectColumns + ` FROM project`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY archived ASC, name ASC, id ASC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, wrap("list projects", err)
	}
	out := make([]model.Project, 0)
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			_ = rows.Close()
			return nil, wrap("list projects", err)
		}
		out = append(out, *p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrap("list projects", err)
	}
	// Close before the per-project count queries: the store has one connection.
	if err := rows.Close(); err != nil {
		return nil, wrap("list projects", err)
	}
	for i := range out {
		if err := s.attachProjectStats(ctx, &out[i]); err != nil {
			return nil, wrapID("list projects stats", out[i].ID, err)
		}
	}
	return out, nil
}

// UpdateProject replaces the mutable fields of a project. created_at is
// immutable, and the sandbox columns have writers of their own
// (MoveProjectSandbox, SetProjectSandboxSettings, SetProjectSandboxPersonal).
func (s *Store) UpdateProject(ctx context.Context, p model.Project) (*model.Project, error) {
	if p.ID == "" {
		return nil, errors.New("store: update project: id is required")
	}
	if strings.TrimSpace(p.Name) == "" {
		return nil, errors.New("store: update project: name is required")
	}
	if strings.TrimSpace(p.Path) == "" {
		return nil, errors.New("store: update project: path is required")
	}
	updatedAt := p.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE project
		SET name = ?, path = ?, description = ?, archived = ?,
		    cleanup_claude_scratchpads = ?, updated_at = ?,
		    permission_mode = ?, unattended_permission_mode = ?, modules = ?,
		    container_image_source = ?, container_image = ?,
		    runner_id = ?, runner_path = ?, runner_pool = ?, protected_branches = ?,
		    close_merged_tasks = ?, close_merged_since = ?
		WHERE id = ?`,
		p.Name, p.Path, p.Description, boolInt(p.Archived),
		boolInt(p.CleanupClaudeScratchpads), toMillis(updatedAt),
		permissionModeOr(p.PermissionMode, model.PermissionCLI),
		permissionModeOr(p.UnattendedPermissionMode, model.PermissionSandbox),
		encodeProjectModules(p.Modules), containerSourceOr(p.ContainerImageSource), p.ContainerImage,
		p.RunnerID, p.RunnerPath, EncodeRunnerPool(p.RunnerPool, p.RunnerLabels),
		encodeProtectedBranches(p.ProtectedBranches), boolInt(p.CloseMergedTasks), mergedSince(p), p.ID)
	if err != nil {
		return nil, wrapID("update project", p.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, wrapID("update project", p.ID, err)
	}
	if n == 0 {
		return nil, wrapID("update project", p.ID, ErrNotFound)
	}
	return s.GetProject(ctx, p.ID)
}

// SetProjectSandbox writes the column alone that runs a project's new tasks in
// the sandbox, without a preview, a record or a way back. People move a project
// with MoveProjectSandbox; this sets one up for a test.
func (s *Store) SetProjectSandbox(ctx context.Context, id string, on bool) error {
	return s.setProjectSwitch(ctx, "sandbox", id, on)
}

// SetProjectSandboxPersonal switches whether a project's sandboxed tasks get
// the person's own instructions and skills. Nothing else writes the column.
func (s *Store) SetProjectSandboxPersonal(ctx context.Context, id string, on bool) error {
	return s.setProjectSwitch(ctx, "sandbox_personal", id, on)
}

// setProjectSwitch writes one boolean column of a project.
func (s *Store) setProjectSwitch(ctx context.Context, column, id string, on bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE project SET `+column+` = ?, updated_at = ? WHERE id = ?`,
		boolInt(on), toMillis(time.Now().UTC()), id)
	if err != nil {
		return wrapID("set project "+column, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set project "+column, id, err)
	}
	if n == 0 {
		return wrapID("set project "+column, id, ErrNotFound)
	}
	return nil
}

// DeleteProject removes a project and the rows that belong to it. It refuses
// while any task still references the project: work history is not something a
// project deletion should silently discard. Deleting a profile also removes its
// skill links.
//
// It runs through erase: what people answered to set up agents for the
// project (thread_agent_setup) is private and goes with it.
func (s *Store) DeleteProject(ctx context.Context, id string) error {
	return s.erase(ctx, func(tx *sql.Tx) error { return deleteEmptyProject(ctx, tx, id) })
}

// deleteEmptyProject is DeleteProject inside tx.
func deleteEmptyProject(ctx context.Context, tx *sql.Tx, id string) error {
	var tasks int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM task WHERE project_id = ?`, id).Scan(&tasks); err != nil {
		return wrapID("delete project", id, err)
	}
	if tasks > 0 {
		return fmt.Errorf("store: delete project %q: %w", id, ErrProjectNotEmpty)
	}
	if err := deleteProjectRows(ctx, tx, id); err != nil {
		return wrapID("delete project", id, err)
	}
	return nil
}

// DeleteProjectAndTasks removes a project together with every task it owns,
// in one transaction: the tasks as DeleteTask removes them (deleteTaskRows),
// then the project's own rows as DeleteProject does. It is for a project
// whose history is throwaway, the sample project. It refuses, with a
// *DeleteRefusedError and nothing written, while any of the project's tasks is
// not done, failed or stopped (DeleteRefusedOpen), while a queued task of
// another project depends on one of them, or while an unfinished task
// elsewhere reports back to one of them. It returns the deleted tasks.
func (s *Store) DeleteProjectAndTasks(ctx context.Context, id string) ([]model.Task, error) {
	if id == "" {
		return nil, errors.New("store: delete project and tasks: id is required")
	}
	var tasks []model.Task
	err := s.erase(ctx, func(tx *sql.Tx) error {
		var err error
		if tasks, err = listTasks(ctx, tx, TaskFilter{ProjectID: id}); err != nil {
			return wrapID("delete project and tasks", id, err)
		}
		var open []string
		ids := make([]string, 0, len(tasks))
		for _, t := range tasks {
			ids = append(ids, t.ID)
			if !t.Status.Terminal() {
				open = append(open, t.ID)
			}
		}
		if len(open) > 0 {
			return &DeleteRefusedError{Reason: DeleteRefusedOpen, TaskIDs: open}
		}
		if refused, err := projectTasksHeld(ctx, tx, id); err != nil {
			return wrapID("delete project and tasks", id, err)
		} else if refused != nil {
			return refused
		}
		if len(ids) > 0 {
			if _, err := deleteTaskRows(ctx, tx, ids); err != nil {
				return wrapID("delete project and tasks", id, err)
			}
		}
		if err := deleteProjectRows(ctx, tx, id); err != nil {
			return wrapID("delete project and tasks", id, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tasks, nil
}

// ProjectTasksHeld reports a task of another project that keeps the
// project's tasks from being deleted: a queued task waiting for one of them
// (DeleteRefusedDependants) or an unfinished one reporting back to one
// (DeleteRefusedChildren). Nil when there is none. DeleteProjectAndTasks
// checks the same inside its transaction; this read lets a caller refuse
// before it removes any file.
func (s *Store) ProjectTasksHeld(ctx context.Context, id string) (*DeleteRefusedError, error) {
	refused, err := projectTasksHeld(ctx, s.db, id)
	if err != nil {
		return nil, wrapID("project tasks held", id, err)
	}
	return refused, nil
}

// projectTasksHeld is ProjectTasksHeld on q. With every task of the project
// finished, a task still waiting for or reporting to one of them belongs to
// another project.
func projectTasksHeld(ctx context.Context, q sqlQueryer, id string) (*DeleteRefusedError, error) {
	owned := `(SELECT id FROM task WHERE project_id = ?)`
	dependants, err := taskIDsWhere(ctx, q,
		`depends_on IN `+owned+` AND status = ? AND COALESCE(project_id, '') <> ?`,
		id, string(model.TaskQueued), id)
	if err != nil {
		return nil, err
	}
	if len(dependants) > 0 {
		return &DeleteRefusedError{Reason: DeleteRefusedDependants, TaskIDs: dependants}, nil
	}
	children, err := taskIDsWhere(ctx, q,
		`parent_id IN `+owned+` AND status NOT IN ('done', 'failed', 'stopped') AND COALESCE(project_id, '') <> ?`,
		id, id)
	if err != nil {
		return nil, err
	}
	if len(children) > 0 {
		return &DeleteRefusedError{Reason: DeleteRefusedChildren, TaskIDs: children}, nil
	}
	return nil, nil
}

// projectTables are the tables whose rows go with their project. What people
// would miss is counted in ProjectContents too, so that whoever accepts an
// agent's card reads of it.
var projectTables = []string{
	"agent_profile",
	"skill",
	"memory",
	"schedule",
	"template",
	"artifact",
	"agent_setup",
	"image",
	"task_trigger",
	"project_check",
	"dialog_rule",
	"folder_trust",
	"agent_proposal",
	"issue",
	"issue_project",
	"issue_view",
	"issue_tracker",
	"secret",
	"secret_request",
	"sandbox_question",
	"sandbox_move",
	"secret_project",
	"connection_opt_out",
	"connection_project",
	"connection_tool",
	"registry_login_project",
	"skill_source",
	"pause",
	"rubric",
	"project_member",
	"thread_agent_setup",
	"agent_plan",
}

// deleteProjectRows deletes the project row and the rows that belong to it,
// inside tx. The caller has made sure no task references the project any
// more. A missing project row is ErrNotFound.
func deleteProjectRows(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM profile_skill
		WHERE profile_id IN (SELECT id FROM agent_profile WHERE project_id = ?)`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM skill_file
		WHERE skill_id IN (SELECT id FROM skill WHERE project_id = ?)`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM task_trigger_fire
		WHERE trigger_id IN (SELECT id FROM task_trigger WHERE project_id = ?)`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM issue_blocker
		WHERE issue_id IN (SELECT id FROM issue WHERE project_id = ?)
		   OR blocked_by_id IN (SELECT id FROM issue WHERE project_id = ?)`, id, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM issue_comment
		WHERE issue_id IN (SELECT id FROM issue WHERE project_id = ?)`, id); err != nil {
		return err
	}
	for _, table := range projectTables {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM `+table+` WHERE project_id = ?`, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM project WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountProjectTasks reports how much durable work a project owns.
func (s *Store) CountProjectTasks(ctx context.Context, id string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM task WHERE project_id = ?`, id).Scan(&n); err != nil {
		return 0, wrapID("count project tasks", id, err)
	}
	return n, nil
}

func (s *Store) attachProjectStats(ctx context.Context, p *model.Project) error {
	stats := &model.ProjectStats{}
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN status IN ('starting','running','needs_input','waiting') THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status IN ('needs_input','review') AND `+toReviewSQL+` THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN status = 'done' THEN 1 ELSE 0 END), 0)
		FROM task WHERE project_id = ?`, p.ID).
		Scan(&stats.Tasks, &stats.Active, &stats.NeedsInput, &stats.Done)
	if err != nil {
		return err
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM skill WHERE project_id = ? AND archived = 0`,
		p.ID).Scan(&stats.Skills); err != nil {
		return err
	}
	p.Stats = stats
	return nil
}

func scanProject(sc rowScanner) (*model.Project, error) {
	var (
		p         model.Project
		archived  int
		cleanup   int
		createdAt int64
		updatedAt int64
		mods      string
		pool      string
		protected string
		since     int64
		sandbox   string
		exception string
	)
	if err := sc.Scan(&p.ID, &p.Name, &p.Path, &p.Description, &archived,
		&cleanup, &createdAt, &updatedAt, &p.PermissionMode, &p.UnattendedPermissionMode, &mods,
		&p.ContainerImageSource, &p.ContainerImage, &p.RunnerID, &p.RunnerPath, &pool, &protected,
		&p.CloseMergedTasks, &since, &p.Sandbox, &sandbox, &p.SandboxPersonal,
		&exception); err != nil {
		return nil, err
	}
	p.Modules = decodeProjectModules(mods)
	p.SandboxSettings = decodeSandboxSettings(sandbox)
	p.SandboxException = decodeSandboxException(exception)
	p.ProtectedBranches = decodeProtectedBranches(protected)
	if p.CloseMergedTasks && since > 0 {
		at := fromMillis(since)
		p.CloseMergedSince = &at
	}
	p.RunnerPool, p.RunnerLabels = DecodeRunnerPool(pool)
	p.Archived = archived != 0
	p.CleanupClaudeScratchpads = cleanup != 0
	p.CreatedAt = fromMillis(createdAt)
	p.UpdatedAt = fromMillis(updatedAt)
	return &p, nil
}

// containerSourceOr is s, or the default source (the repository's
// devcontainer, else the instance's image) when s is empty.
func containerSourceOr(s string) string {
	if s == "" {
		return model.ContainerImageAuto
	}
	return s
}

// ProjectModules returns one project's own module switches without the
// stats GetProject adds: the orchestrator reads it whenever it decides what a
// task is taught or whether an automation fires.
func (s *Store) ProjectModules(ctx context.Context, id string) (map[string]bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT modules FROM project WHERE id = ?`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("project modules", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("project modules", id, err)
	}
	return decodeProjectModules(raw), nil
}

// encodeProjectModules stores a project's module switches as a JSON object.
func encodeProjectModules(m map[string]bool) string {
	if len(m) == 0 {
		return "{}"
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// decodeProjectModules reads the stored switches. A value that does not
// parse (a hand-edited row) reads as none, so the project follows the global
// set rather than failing every read.
func decodeProjectModules(raw string) map[string]bool {
	out := map[string]bool{}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string]bool{}
	}
	return out
}

// encodeProtectedBranches stores the branches no agent merges into as a JSON
// array.
func encodeProtectedBranches(names []string) string {
	if len(names) == 0 {
		return "[]"
	}
	raw, _ := json.Marshal(names) // strings always marshal
	return string(raw)
}

// decodeProtectedBranches reads them. A value that does not parse (a
// hand-edited row) protects every branch: what is unknown is not merged into.
func decodeProtectedBranches(raw string) []string {
	out := []string{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{"*"}
	}
	return out
}

// permissionModeOr is m, or def when m is empty: a project written without
// its permission defaults keeps the documented ones.
func permissionModeOr(m, def string) string {
	if m == "" {
		return def
	}
	return m
}
