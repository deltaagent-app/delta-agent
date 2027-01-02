package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// ExportVersion is the schema version of the JSON export document. Version 2
// adds the Phase 5 knowledge and automation rows.
const ExportVersion = 2

// Export is the complete, secret-free snapshot written by `delta-agent export`
// and GET /api/admin/export. It contains every stored row, not just active
// work, and deliberately excludes configuration (tokens, paths to herdr) and
// credentials: connections, project secrets and secret consent requests are
// not exported. Nor are the reply_capture marks, which only mean something to
// a server that reads the agents' logs; a backup copies the whole database.
type Export struct {
	Version    int                   `json:"version"`
	ExportedAt time.Time             `json:"exported_at"`
	Projects   []model.Project       `json:"projects"`
	Tasks      []model.Task          `json:"tasks"`
	Runs       []model.Run           `json:"runs"`
	Messages   []model.Message       `json:"messages"`
	Templates  []model.Template      `json:"templates"`
	Events     []model.TimelineEvent `json:"events"`
	Profiles   []model.AgentProfile  `json:"profiles"`
	Skills     []model.Skill         `json:"skills"`
	// SkillSources are the GitHub repositories skills were loaded from.
	SkillSources []model.SkillSource `json:"skill_sources"`
	Memories     []model.Memory      `json:"memories"`
	Schedules    []model.Schedule    `json:"schedules"`
	Rubrics      []model.Rubric      `json:"rubrics"`
	Learnings    []model.Learning    `json:"learnings"`
	RubricChecks []ExportRubricCheck `json:"rubric_checks"`
	Artifacts    []ExportArtifact    `json:"artifacts"`
	// ArtifactRevisions are the kept earlier versions of the artifacts,
	// oldest first per artifact, with an image's bytes base64 encoded.
	ArtifactRevisions []ExportArtifactRevision `json:"artifact_revisions"`
	// Triggers never carry their secret hash (model.Trigger omits it).
	Triggers []model.Trigger `json:"triggers"`
	// Checks are the project check definitions. Their executions are not
	// exported; the timeline keeps each pass and fail.
	Checks []model.Check `json:"checks"`
	// DialogRules are the projects' auto-answer rules for approval dialogs.
	DialogRules []model.DialogRule `json:"dialog_rules"`
	// Issues carry their blocker ids; IssueProjects the identifier prefix and
	// last number per project; IssueViews the saved board/backlog views.
	Issues        []model.Issue        `json:"issues"`
	IssueProjects []ExportIssueProject `json:"issue_projects"`
	IssueViews    []model.IssueView    `json:"issue_views"`
	// IssueComments are the comments on the issues, written in Delta Agent or
	// pulled from the project's tracker.
	IssueComments []model.IssueComment `json:"issue_comments"`
	// BakeOffs carry their contender ids and the human's decision; each
	// contender is in Tasks with its bake_off_id.
	BakeOffs []model.BakeOff `json:"bake_offs"`
	// The webhook delivery log is not exported: like check executions it is
	// a capped operational log (30 days / 1000 rows), not user content.
	// Runtime setting overrides (setting_override) are configuration, which
	// the export leaves out, and hold webhook URLs, which are secrets. Their
	// change history is exported with the events (settings.changed). Push
	// devices and the VAPID key (push_device, push_key) are left out for the
	// same reason, and held notifications (notification_hold) are a queue
	// that empties within a day or at the end of quiet hours. A person's
	// notification preferences, watches and what they read in the tray
	// (notify_pref, task_watch, notification_read) belong to their account,
	// which the export leaves out too.
}

// ExportIssueProject is one project's issue numbering in the export.
type ExportIssueProject struct {
	ProjectID  string `json:"project_id"`
	Prefix     string `json:"prefix"`
	LastNumber int    `json:"last_number"`
}

// ExportArtifact is one artifact in the export snapshot. The model keeps an
// image artifact's bytes out of JSON, so the export carries them here, base64
// encoded, to stay a complete copy of the deliverables.
type ExportArtifact struct {
	model.Artifact
	ImageData []byte `json:"image_data,omitempty"`
}

// ExportArtifactRevision is one earlier artifact version in the export
// snapshot, carrying an image's bytes like ExportArtifact.
type ExportArtifactRevision struct {
	model.ArtifactRevision
	ImageData []byte `json:"image_data,omitempty"`
}

// ExportRubricCheck is one review verdict in the export snapshot. The model
// type is scoped to a task view, so the export adds the task id it belongs to.
type ExportRubricCheck struct {
	TaskID    string    `json:"task_id"`
	Position  int       `json:"position"`
	State     string    `json:"state"`
	Note      string    `json:"note"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Backup writes a consistent copy of the database to path using SQLite's
// VACUUM INTO, readable by its owner only. A path ending in .zst is written
// as the current compressed archive without the search index; a path ending
// in .gz uses the older gzip format for compatibility; any other path is a
// plain SQLite file. The parent directory is created on demand. An existing
// file at path is replaced.
func (s *Store) Backup(ctx context.Context, path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return errors.New("store: backup: path is required")
	}
	path = filepath.Clean(path)
	abs := path
	if resolved, err := filepath.Abs(path); err == nil {
		abs = resolved
	}
	if s.path != "" && abs == s.path {
		return errors.New("store: backup: destination is the live database")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("store: backup %q: create directory: %w", path, err)
		}
	}
	if strings.HasSuffix(path, BackupArchiveExt) {
		return s.BackupCompressed(ctx, path)
	}
	// VACUUM INTO refuses to overwrite; an explicit --out is expected to.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("store: backup %q: remove existing file: %w", path, err)
	}
	if strings.HasSuffix(path, ".gz") {
		return s.backupCompressed(ctx, path)
	}
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, path); err != nil {
		// Do not leave a truncated copy that looks like a usable backup.
		_ = os.Remove(path)
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	// The copy holds every conversation and the sealed secrets: readable by
	// its owner only, like the database.
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	return nil
}

// backupCompressed writes the uncompressed copy next to path, then gzips it
// into path. The schema version recorded in the gzip header lets listing and
// the downgrade guard read it without decompressing the whole copy.
func (s *Store) backupCompressed(ctx context.Context, path string) error {
	schema, _ := s.schemaVersion(ctx)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".platform-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	_ = os.Remove(tmpPath)
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := s.db.ExecContext(ctx, `VACUUM INTO ?`, tmpPath); err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	if err := compressFile(tmpPath, path, schema); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	return nil
}

// BackupAside writes the same copy as Backup on a second, read-only
// connection, so the store's single connection stays free while a large
// database is copied: Backup holds it for the whole VACUUM INTO, which stalls
// every other query of a running server. WAL lets the copy read while the
// server writes. An in-memory store has no second connection and uses Backup.
func (s *Store) BackupAside(ctx context.Context, path string) error {
	if s.path == "" {
		return s.Backup(ctx, path)
	}
	ro, done, err := s.openAside(ctx)
	if err != nil {
		return fmt.Errorf("store: backup %q: %w", path, err)
	}
	defer done()
	return ro.Backup(ctx, path)
}

// Export returns every stored row. All reads run on one read-only transaction
// so retention (or any other writer) cannot interleave and produce a document
// that mixes pre- and post-delete rows. The query order is stable so repeated
// exports of an unchanged database produce the same document (apart from
// exported_at).
func (s *Store) Export(ctx context.Context) (*Export, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, wrap("export", err)
	}
	defer func() { _ = tx.Rollback() }()

	projects, err := listAllProjects(ctx, tx)
	if err != nil {
		return nil, err
	}
	tasks, err := listTasks(ctx, tx, TaskFilter{})
	if err != nil {
		return nil, err
	}
	runs, err := listAllRuns(ctx, tx)
	if err != nil {
		return nil, err
	}
	messages, err := listAllMessages(ctx, tx)
	if err != nil {
		return nil, err
	}
	templates, err := listTemplates(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	events, err := listEvents(ctx, tx, "", 0)
	if err != nil {
		return nil, err
	}
	profiles, err := listAllProfiles(ctx, tx)
	if err != nil {
		return nil, err
	}
	skills, err := listAllSkills(ctx, tx)
	if err != nil {
		return nil, err
	}
	skillSources, err := listSkillSources(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	memories, err := listAllMemories(ctx, tx)
	if err != nil {
		return nil, err
	}
	schedules, err := listSchedules(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	rubrics, err := listRubrics(ctx, tx)
	if err != nil {
		return nil, err
	}
	learnings, err := listLearnings(ctx, tx)
	if err != nil {
		return nil, err
	}
	rubricChecks, err := listAllRubricChecks(ctx, tx)
	if err != nil {
		return nil, err
	}
	allArtifacts, err := listAllArtifacts(ctx, tx)
	if err != nil {
		return nil, err
	}
	artifacts := make([]ExportArtifact, 0, len(allArtifacts))
	for _, a := range allArtifacts {
		artifacts = append(artifacts, ExportArtifact{Artifact: a, ImageData: a.Data})
	}
	allRevisions, err := listAllArtifactRevisions(ctx, tx)
	if err != nil {
		return nil, err
	}
	revisions := make([]ExportArtifactRevision, 0, len(allRevisions))
	for _, r := range allRevisions {
		revisions = append(revisions, ExportArtifactRevision{ArtifactRevision: r, ImageData: r.Data})
	}
	triggers, err := listTriggers(ctx, tx, "")
	if err != nil {
		return nil, err
	}
	checks, err := listAllChecks(ctx, tx)
	if err != nil {
		return nil, err
	}
	dialogRules, err := queryDialogRules(ctx, tx,
		`SELECT `+dialogRuleColumns+` FROM dialog_rule ORDER BY created_at ASC, rowid ASC`)
	if err != nil {
		return nil, wrap("export", err)
	}
	issues, issueProjects, issueViews, err := listAllIssueRows(ctx, tx)
	if err != nil {
		return nil, err
	}
	issueComments, err := listAllIssueComments(ctx, tx)
	if err != nil {
		return nil, err
	}
	bakeOffs, err := listBakeOffs(ctx, tx, "", 0, "")
	if err != nil {
		return nil, err
	}
	if bakeOffs == nil {
		bakeOffs = []model.BakeOff{}
	}
	if err := tx.Commit(); err != nil {
		return nil, wrap("export", err)
	}
	return &Export{
		Version:           ExportVersion,
		ExportedAt:        time.Now().UTC(),
		Projects:          projects,
		Tasks:             tasks,
		Runs:              runs,
		Messages:          messages,
		Templates:         templates,
		Events:            events,
		Profiles:          profiles,
		Skills:            skills,
		SkillSources:      skillSources,
		Memories:          memories,
		Schedules:         schedules,
		Rubrics:           rubrics,
		Learnings:         learnings,
		RubricChecks:      rubricChecks,
		Artifacts:         artifacts,
		ArtifactRevisions: revisions,
		Triggers:          triggers,
		Checks:            checks,
		DialogRules:       dialogRules,
		Issues:            issues,
		IssueProjects:     issueProjects,
		IssueViews:        issueViews,
		IssueComments:     issueComments,
		BakeOffs:          bakeOffs,
	}, nil
}

// listAllProjects reads every project, including archived ones, without the
// aggregate counts attached by ListProjects.
func listAllProjects(ctx context.Context, q sqlQueryer) ([]model.Project, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+projectColumns+` FROM project ORDER BY id ASC`)
	if err != nil {
		return nil, wrap("export projects", err)
	}
	defer rows.Close()

	projects := make([]model.Project, 0)
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, wrap("export projects", err)
		}
		projects = append(projects, *p)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export projects", err)
	}
	return projects, nil
}

// listAllIssueRows reads every issue (with blockers), numbering row and saved
// view for the export, in stable order.
func listAllIssueRows(ctx context.Context, q sqlQueryer) ([]model.Issue, []ExportIssueProject, []model.IssueView, error) {
	issues := make([]model.Issue, 0)
	rows, err := q.QueryContext(ctx, issueSelect+` ORDER BY issue.project_id ASC, issue.number ASC`)
	if err != nil {
		return nil, nil, nil, wrap("export issues", err)
	}
	for rows.Next() {
		iss, err := scanIssue(rows)
		if err != nil {
			rows.Close()
			return nil, nil, nil, wrap("export issues", err)
		}
		issues = append(issues, *iss)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, nil, wrap("export issues", err)
	}
	blockers := make(map[string][]string)
	rows, err = q.QueryContext(ctx, `SELECT issue_id, blocked_by_id FROM issue_blocker
		ORDER BY created_at ASC, blocked_by_id ASC`)
	if err != nil {
		return nil, nil, nil, wrap("export issue blockers", err)
	}
	for rows.Next() {
		var id, by string
		if err := rows.Scan(&id, &by); err != nil {
			rows.Close()
			return nil, nil, nil, wrap("export issue blockers", err)
		}
		blockers[id] = append(blockers[id], by)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, nil, wrap("export issue blockers", err)
	}
	for i := range issues {
		if b := blockers[issues[i].ID]; len(b) > 0 {
			issues[i].BlockedBy = b
		}
	}
	projects := make([]ExportIssueProject, 0)
	rows, err = q.QueryContext(ctx, `SELECT project_id, prefix, last_number FROM issue_project ORDER BY project_id ASC`)
	if err != nil {
		return nil, nil, nil, wrap("export issue projects", err)
	}
	for rows.Next() {
		var p ExportIssueProject
		if err := rows.Scan(&p.ProjectID, &p.Prefix, &p.LastNumber); err != nil {
			rows.Close()
			return nil, nil, nil, wrap("export issue projects", err)
		}
		projects = append(projects, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, nil, nil, wrap("export issue projects", err)
	}
	views := make([]model.IssueView, 0)
	rows, err = q.QueryContext(ctx, `SELECT `+issueViewColumns+` FROM issue_view ORDER BY project_id ASC, name ASC, id ASC`)
	if err != nil {
		return nil, nil, nil, wrap("export issue views", err)
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanIssueView(rows)
		if err != nil {
			return nil, nil, nil, wrap("export issue views", err)
		}
		views = append(views, *v)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, wrap("export issue views", err)
	}
	return issues, projects, views, nil
}

func listAllChecks(ctx context.Context, q sqlQueryer) ([]model.Check, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+checkColumns+` FROM project_check ORDER BY created_at ASC, rowid ASC`)
	if err != nil {
		return nil, wrap("export checks", err)
	}
	defer rows.Close()
	out := make([]model.Check, 0)
	for rows.Next() {
		c, err := scanCheck(rows)
		if err != nil {
			return nil, wrap("export checks", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export checks", err)
	}
	return out, nil
}

func listAllRubricChecks(ctx context.Context, q sqlQueryer) ([]ExportRubricCheck, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT task_id, position, state, COALESCE(note, ''), updated_at
		FROM rubric_check ORDER BY task_id ASC, position ASC`)
	if err != nil {
		return nil, wrap("export rubric checks", err)
	}
	defer rows.Close()

	out := make([]ExportRubricCheck, 0)
	for rows.Next() {
		var (
			c         ExportRubricCheck
			updatedAt int64
		)
		if err := rows.Scan(&c.TaskID, &c.Position, &c.State, &c.Note, &updatedAt); err != nil {
			return nil, wrap("export rubric checks", err)
		}
		c.UpdatedAt = fromMillis(updatedAt)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export rubric checks", err)
	}
	return out, nil
}

func listRubrics(ctx context.Context, q sqlQueryer) ([]model.Rubric, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+rubricColumns+` FROM rubric ORDER BY name ASC, id ASC`)
	if err != nil {
		return nil, wrap("export rubrics", err)
	}
	defer rows.Close()

	out := make([]model.Rubric, 0)
	for rows.Next() {
		r, err := scanRubric(rows)
		if err != nil {
			return nil, wrap("export rubrics", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export rubrics", err)
	}
	return out, nil
}

func listLearnings(ctx context.Context, q sqlQueryer) ([]model.Learning, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+learningColumns+` FROM learning ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, wrap("export learnings", err)
	}
	defer rows.Close()

	out := make([]model.Learning, 0)
	for rows.Next() {
		l, err := scanLearning(rows)
		if err != nil {
			return nil, wrap("export learnings", err)
		}
		out = append(out, *l)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export learnings", err)
	}
	return out, nil
}

func listAllProfiles(ctx context.Context, q sqlQueryer) ([]model.AgentProfile, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT `+profileColumns+` FROM agent_profile ORDER BY name ASC, id ASC`)
	if err != nil {
		return nil, wrap("export profiles", err)
	}
	profiles := make([]model.AgentProfile, 0)
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			_ = rows.Close()
			return nil, wrap("export profiles", err)
		}
		profiles = append(profiles, *p)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrap("export profiles", err)
	}
	if err := rows.Close(); err != nil {
		return nil, wrap("export profiles", err)
	}
	for i := range profiles {
		if err := loadProfileLinks(ctx, q, &profiles[i]); err != nil {
			return nil, wrapID("export profile links", profiles[i].ID, err)
		}
	}
	return profiles, nil
}

func listAllSkills(ctx context.Context, q sqlQueryer) ([]model.Skill, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+skillColumns+` FROM skill ORDER BY name ASC, id ASC`)
	if err != nil {
		return nil, wrap("export skills", err)
	}
	defer rows.Close()
	out := make([]model.Skill, 0)
	for rows.Next() {
		skill, err := scanSkill(rows)
		if err != nil {
			return nil, wrap("export skills", err)
		}
		out = append(out, *skill)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export skills", err)
	}
	return out, nil
}

func listAllMemories(ctx context.Context, q sqlQueryer) ([]model.Memory, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+memoryColumns+` FROM memory ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, wrap("export memories", err)
	}
	defer rows.Close()
	out := make([]model.Memory, 0)
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, wrap("export memories", err)
		}
		out = append(out, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export memories", err)
	}
	return out, nil
}

func listAllRuns(ctx context.Context, q sqlQueryer) ([]model.Run, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT `+runColumns+` FROM run
		ORDER BY started_at ASC, attempt ASC, id ASC`)
	if err != nil {
		return nil, wrap("export runs", err)
	}
	defer rows.Close()

	runs := make([]model.Run, 0)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, wrap("export runs", err)
		}
		runs = append(runs, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export runs", err)
	}
	return runs, nil
}

func listAllMessages(ctx context.Context, q sqlQueryer) ([]model.Message, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT `+messageColumns+` FROM message
		ORDER BY run_id ASC, seq ASC, id ASC`)
	if err != nil {
		return nil, wrap("export messages", err)
	}
	defer rows.Close()

	messages := make([]model.Message, 0)
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, wrap("export messages", err)
		}
		messages = append(messages, *m)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("export messages", err)
	}
	return messages, nil
}

// retentionCutoffSQL selects terminal tasks whose finished_at predates the
// cutoff. It deliberately spares a task that a non-terminal task still depends
// on, or that has an unfinished subtask or follow-up: either link would be
// stranded if the task disappeared. It never matches queued/active tasks.
const retentionCutoffSQL = `t.status IN ('done', 'failed', 'stopped')
	AND t.finished_at IS NOT NULL
	AND t.finished_at < ?
	AND NOT EXISTS (
		SELECT 1 FROM task d
		WHERE d.depends_on = t.id
		  AND d.status IN ('queued', 'starting', 'running', 'needs_input', 'review', 'waiting')
	)
	AND NOT EXISTS (
		SELECT 1 FROM task c
		WHERE c.parent_id = t.id
		  AND c.status NOT IN ('done', 'failed', 'stopped')
	)`

// RetentionWorktreeCheck reports whether a task must be kept because one of its
// recorded worktrees still exists. The store calls it outside any transaction,
// once per distinct non-empty worktree path, newest run first. Returning true
// keeps the task and all of its runs for a later cleanup attempt. When no check
// is supplied, the store keeps tasks whose recorded directories still exist and
// fails closed when a path cannot be inspected.
type RetentionWorktreeCheck func(taskID string, run model.Run) bool

// DeletedTask is a committed retention deletion together with the run snapshots
// needed for post-commit filesystem cleanup. The task and runs are already gone
// from SQLite when the orchestrator receives it.
type DeletedTask struct {
	Task model.Task
	Runs []model.Run
}

// DeleteTerminalTasksBefore removes at most limit terminal tasks finished before
// cutoff and all of their dependent rows through deleteTaskRows, the cleanup
// DELETE /api/tasks/{id} uses too. It returns the deleted task snapshots in
// deletion order so the caller can publish their audit and notification events
// after the transaction commits.
//
// Recorded worktree paths are checked before the transaction; an existing
// directory keeps its task. An optional RetentionWorktreeCheck can add logging.
// Skipped tasks are paged past so they cannot starve later batches. The
// transaction re-checks the cutoff, status, dependency and child guards before
// deleting anything. Queued and active tasks are never candidates, even when a
// stale finished_at is present. Calling it with a zero cutoff or a non-positive
// limit is refused.
// It is the compatibility form used by callers that do not need run metadata.
func (s *Store) DeleteTerminalTasksBefore(ctx context.Context, cutoff time.Time, limit int, worktreeChecks ...RetentionWorktreeCheck) ([]model.Task, error) {
	deleted, err := s.deleteTerminalTasksBefore(ctx, cutoff, limit, false, worktreeChecks...)
	if err != nil {
		return nil, err
	}
	tasks := make([]model.Task, 0, len(deleted))
	for i := range deleted {
		tasks = append(tasks, deleted[i].Task)
	}
	return tasks, nil
}

// DeleteTerminalTasksBeforeWithRuns is DeleteTerminalTasksBefore with each run
// snapshot included. Retention uses it to clean Claude scratchpads after the
// deletion commits, when ListRuns can no longer recover their session ids.
func (s *Store) DeleteTerminalTasksBeforeWithRuns(ctx context.Context, cutoff time.Time, limit int, worktreeChecks ...RetentionWorktreeCheck) ([]DeletedTask, error) {
	return s.deleteTerminalTasksBefore(ctx, cutoff, limit, true, worktreeChecks...)
}

func (s *Store) deleteTerminalTasksBefore(ctx context.Context, cutoff time.Time, limit int, includeRuns bool, worktreeChecks ...RetentionWorktreeCheck) ([]DeletedTask, error) {
	if cutoff.IsZero() {
		return nil, errors.New("store: delete terminal tasks: cutoff is required")
	}
	if limit <= 0 {
		return nil, errors.New("store: delete terminal tasks: limit is required")
	}
	if len(worktreeChecks) > 1 {
		return nil, errors.New("store: delete terminal tasks: at most one worktree check is allowed")
	}
	var keepWorktree RetentionWorktreeCheck
	if len(worktreeChecks) == 1 {
		keepWorktree = worktreeChecks[0]
	}

	// Select and check candidates without a transaction. Besides keeping stat
	// calls outside the write transaction, closing each page before ListRuns is
	// required by the store's single-connection model.
	selected := make([]model.Task, 0, limit)
	var cursor *model.Task
	for len(selected) < limit {
		page, err := retentionTasksPage(ctx, s.db, cutoff, limit, cursor)
		if err != nil {
			return nil, wrap("delete terminal tasks", err)
		}
		if len(page) == 0 {
			break
		}
		for i := range page {
			cursor = &page[i]
			keep, err := s.retentionKeepsWorktree(ctx, page[i].ID, keepWorktree)
			if err != nil {
				return nil, wrap("delete terminal tasks", err)
			}
			if keep {
				continue
			}
			selected = append(selected, page[i])
			if len(selected) == limit {
				break
			}
		}
		if len(page) < limit || len(selected) == limit {
			break
		}
	}
	if len(selected) == 0 {
		return []DeletedTask{}, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, wrap("delete terminal tasks", err)
	}
	defer func() { _ = tx.Rollback() }()

	ids := make([]string, 0, len(selected))
	args := make([]any, 0, len(selected)+1)
	args = append(args, toMillis(cutoff))
	for i := range selected {
		ids = append(ids, selected[i].ID)
		args = append(args, selected[i].ID)
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT `+taskColumns+` FROM task t
		WHERE `+retentionCutoffSQL+`
		  AND t.id IN (`+placeholders(len(ids))+`)
		ORDER BY t.created_at ASC, t.id ASC`, args...)
	if err != nil {
		return nil, wrap("delete terminal tasks", err)
	}
	tasks := make([]model.Task, 0, len(ids))
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			_ = rows.Close()
			return nil, wrap("delete terminal tasks", err)
		}
		tasks = append(tasks, *task)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, wrap("delete terminal tasks", err)
	}
	if err := rows.Close(); err != nil {
		return nil, wrap("delete terminal tasks", err)
	}
	if len(tasks) == 0 {
		return []DeletedTask{}, nil
	}
	ids = ids[:0]
	for i := range tasks {
		ids = append(ids, tasks[i].ID)
	}
	deleted := make([]DeletedTask, 0, len(tasks))
	for i := range tasks {
		item := DeletedTask{Task: tasks[i]}
		if includeRuns {
			item.Runs, err = listRuns(ctx, tx, tasks[i].ID)
			if err != nil {
				return nil, wrap("delete terminal tasks", err)
			}
		}
		deleted = append(deleted, item)
	}
	if _, err := deleteTaskRows(ctx, tx, ids); err != nil {
		return nil, wrap("delete terminal tasks", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, wrap("delete terminal tasks", err)
	}
	return deleted, nil
}

// retentionTasksPage returns one oldest-first page of retention candidates after
// the optional cursor. It holds no transaction and closes its rows before return.
func retentionTasksPage(ctx context.Context, q sqlQueryer, cutoff time.Time, limit int, after *model.Task) ([]model.Task, error) {
	query := `SELECT ` + taskColumns + ` FROM task t WHERE ` + retentionCutoffSQL
	args := []any{toMillis(cutoff)}
	if after != nil {
		query += ` AND (t.created_at > ? OR (t.created_at = ? AND t.id > ?))`
		args = append(args, toMillis(after.CreatedAt), toMillis(after.CreatedAt), after.ID)
	}
	query += ` ORDER BY t.created_at ASC, t.id ASC LIMIT ?`
	args = append(args, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := make([]model.Task, 0)
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, *task)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tasks, nil
}

// retentionKeepsWorktree checks every recorded worktree path for one candidate,
// newest attempt first. A task stays while any of its checkouts still exists.
func (s *Store) retentionKeepsWorktree(ctx context.Context, taskID string, check RetentionWorktreeCheck) (bool, error) {
	if check == nil {
		check = func(_ string, run model.Run) bool {
			info, err := os.Stat(run.WorktreePath)
			if err == nil {
				return info.IsDir()
			}
			// An unreadable path is not evidence that the checkout is gone.
			return !errors.Is(err, os.ErrNotExist)
		}
	}
	runs, err := s.ListRuns(ctx, taskID)
	if err != nil {
		return false, err
	}
	seen := make(map[string]bool, len(runs))
	for i := len(runs) - 1; i >= 0; i-- {
		path := runs[i].WorktreePath
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		if check(taskID, runs[i]) {
			return true, nil
		}
	}
	return false, nil
}
