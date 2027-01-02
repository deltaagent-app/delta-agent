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

const runColumns = `id, task_id, attempt, herdr_session,
	COALESCE(workspace_id, ''), COALESCE(pane_id, ''), COALESCE(agent_name, ''),
	agent_kind, COALESCE(agent_account, ''), COALESCE(agent_session_id, ''),
	COALESCE(transcript_path, ''),
	status, started_at, ended_at, COALESCE(exit_reason, ''),
	last_activity_at, COALESCE(prompt_delivery_id, ''),
	tokens_input, tokens_output, tokens_reasoning, tokens_cache_read,
	tokens_cache_write, cost_usd, COALESCE(model, ''), context_window, resumed,
	COALESCE(worktree_path, ''), COALESCE(branch, ''),
	COALESCE(base_commit, ''), COALESCE(base_branch, ''),
	COALESCE(base_tree, ''), COALESCE(pr_url, ''), COALESCE(checkout_branch, ''),
	COALESCE(permission_mode, ''), COALESCE(billing, ''), runner_id, handoff,
	agent_version, agent_compat,
	context_calls, context_start, context_start_cached, context_peak,
	context_compactions, context_compacted, context_cache_rewrites,
	context_cache_rewrite_tokens, agent_model, agent_model_choice, sandbox,
	sandbox_exception, transport`

// CreateRun inserts a new run. StartedAt defaults to now, LastActivityAt to
// StartedAt and Status to starting. Usage and Resumed are copied into their
// dedicated columns; later usage reports go through SetRunUsage.
func (s *Store) CreateRun(ctx context.Context, r model.Run) error {
	return insertRun(ctx, s.db, r)
}

// CreateRunStarting inserts a run and moves its task to starting in one
// transaction. The orchestrator uses it for a start attempt so a failure or a
// cancelled context can never leave a non-ended run row behind for a task that
// is not starting (which would burn a queue slot and can kill a healthy run at
// the next boot reconcile).
func (s *Store) CreateRunStarting(ctx context.Context, r model.Run) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("create run", r.ID, err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := insertRun(ctx, tx, r); err != nil {
		return err
	}
	if err := setTaskStatus(ctx, tx, r.TaskID, model.TaskStarting, ""); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return wrapID("create run", r.ID, err)
	}
	return nil
}

// insertRun is the shared INSERT used by CreateRun and CreateRunStarting.
func insertRun(ctx context.Context, ex sqlExecer, r model.Run) error {
	if r.ID == "" {
		return errors.New("store: create run: id is required")
	}
	if r.TaskID == "" {
		return errors.New("store: create run: task_id is required")
	}
	now := time.Now().UTC()
	if r.StartedAt.IsZero() {
		r.StartedAt = now
	}
	if r.LastActivityAt.IsZero() {
		r.LastActivityAt = r.StartedAt
	}
	if r.Status == "" {
		r.Status = model.RunStarting
	}

	u := r.Usage
	if u == nil {
		u = &model.Usage{}
	}
	sandbox, err := encodeSandbox(r.Sandbox)
	if err != nil {
		return wrapID("create run", r.ID, err)
	}
	_, err = ex.ExecContext(ctx, `
		INSERT INTO run (id, task_id, attempt, herdr_session, workspace_id, pane_id,
		                 agent_name, agent_kind, agent_account, agent_session_id, transcript_path,
		                 status, started_at, ended_at, exit_reason, last_activity_at,
		                 prompt_delivery_id, tokens_input, tokens_output,
		                 tokens_reasoning, tokens_cache_read, tokens_cache_write,
		                 cost_usd, model, context_window, resumed,
		                 worktree_path, branch, base_commit, base_branch,
		                 base_tree, pr_url, checkout_branch, permission_mode, billing, runner_id, handoff,
		                 agent_version, agent_compat, agent_model, agent_model_choice, sandbox,
		                 transport)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.TaskID, r.Attempt, r.HerdrSession, nullString(r.WorkspaceID),
		nullString(r.PaneID), nullString(r.AgentName), r.AgentKind, r.AgentAccount,
		nullString(r.AgentSessionID), nullString(r.TranscriptPath), string(r.Status),
		toMillis(r.StartedAt), millisPtr(r.EndedAt), nullString(r.ExitReason),
		toMillis(r.LastActivityAt), nullString(r.PromptDeliveryID),
		u.Input, u.Output, u.Reasoning, u.CacheRead, u.CacheWrite,
		u.CostUSD, nullString(u.Model), u.ContextWindow, boolInt(r.Resumed),
		nullString(r.WorktreePath), nullString(r.Branch),
		nullString(r.BaseCommit), nullString(r.BaseBranch),
		nullString(r.BaseTree), nullString(r.PRURL), nullString(r.CheckoutBranch),
		nullString(r.PermissionMode), nullString(r.Billing), r.RunnerID, r.Handoff,
		r.AgentVersion, r.AgentCompat, r.AgentModel, r.AgentModelChoice, sandbox, r.Transport)
	if err != nil {
		return wrapID("create run", r.ID, err)
	}
	return nil
}

// UpdateRun replaces the mutable fields of a run. started_at and task_id are
// immutable and therefore never modified. A zero LastActivityAt preserves the
// stored value; an empty Status preserves the stored status.
//
// Usage and Resumed are deliberately not written here: SetRunUsage is the
// authoritative, narrow usage writer, and resumed is fixed when the row is
// created, as are permission_mode and billing; sandbox is the start's
// (SetRunSandbox). base_tree, pr_url and checkout_branch have their own narrow writers
// too (SetRunBaseTree, SetRunPRURL, SetRunCheckoutBranch). A full-row update from an older copy therefore cannot roll back a
// fresh usage report.
func (s *Store) UpdateRun(ctx context.Context, r model.Run) error {
	if r.ID == "" {
		return errors.New("store: update run: id is required")
	}

	var lastActivity int64
	if !r.LastActivityAt.IsZero() {
		lastActivity = toMillis(r.LastActivityAt)
	}

	res, err := s.db.ExecContext(ctx, `
		UPDATE run
		SET attempt = ?, herdr_session = ?, workspace_id = ?, pane_id = ?,
		    agent_name = ?, agent_kind = ?, agent_session_id = ?,
		    transcript_path = ?,
		    status = CASE WHEN ? = '' THEN status ELSE ? END,
		    ended_at = ?, exit_reason = ?,
		    last_activity_at = CASE WHEN ? = 0 THEN last_activity_at ELSE ? END,
		    prompt_delivery_id = ?,
		    worktree_path = ?, branch = ?, base_commit = ?, base_branch = ?
		WHERE id = ?`,
		r.Attempt, r.HerdrSession, nullString(r.WorkspaceID),
		nullString(r.PaneID), nullString(r.AgentName), r.AgentKind,
		nullString(r.AgentSessionID), nullString(r.TranscriptPath),
		string(r.Status), string(r.Status),
		millisPtr(r.EndedAt), nullString(r.ExitReason),
		lastActivity, lastActivity, nullString(r.PromptDeliveryID),
		nullString(r.WorktreePath), nullString(r.Branch),
		nullString(r.BaseCommit), nullString(r.BaseBranch),
		r.ID)
	if err != nil {
		return wrapID("update run", r.ID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("update run", r.ID, err)
	}
	if n == 0 {
		return wrapID("update run", r.ID, ErrNotFound)
	}
	return nil
}

// TouchRun updates only the activity timestamp of a run. Unlike UpdateRun it
// cannot clobber a concurrent status write from the orchestrator, which is what
// the transcript tailer needs when it records incoming messages.
func (s *Store) TouchRun(ctx context.Context, id string, at time.Time) error {
	if id == "" {
		return errors.New("store: touch run: id is required")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE run SET last_activity_at = ? WHERE id = ?`, toMillis(at), id)
	if err != nil {
		return wrapID("touch run", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("touch run", id, err)
	}
	if n == 0 {
		return wrapID("touch run", id, ErrNotFound)
	}
	return nil
}

// SetRunUsage records the latest token/cost report for a run. It is a narrow
// UPDATE so a concurrent transition (status, activity, session) is never
// rolled back by the transcript tailer, which reports usage while a run is
// live.
func (s *Store) SetRunUsage(ctx context.Context, runID string, u model.Usage) error {
	if runID == "" {
		return errors.New("store: set run usage: id is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE run
		SET tokens_input = ?, tokens_output = ?, tokens_reasoning = ?,
		    tokens_cache_read = ?, tokens_cache_write = ?, cost_usd = ?,
		    model = ?, context_window = ?
		WHERE id = ?`,
		u.Input, u.Output, u.Reasoning, u.CacheRead, u.CacheWrite,
		u.CostUSD, nullString(u.Model), u.ContextWindow, runID)
	if err != nil {
		return wrapID("set run usage", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set run usage", runID, err)
	}
	if n == 0 {
		return wrapID("set run usage", runID, ErrNotFound)
	}
	return nil
}

// SetRunContext records how a run used its agent's context. Like
// SetRunUsage it is a narrow UPDATE, written beside each usage report.
func (s *Store) SetRunContext(ctx context.Context, runID string, c model.RunContext) error {
	if runID == "" {
		return errors.New("store: set run context: id is required")
	}
	compacted := ""
	if len(c.Compacted) > 0 {
		list := c.Compacted
		if len(list) > model.RunContextMaxCompactions {
			list = list[:model.RunContextMaxCompactions]
		}
		raw, err := json.Marshal(list)
		if err != nil {
			return wrapID("set run context", runID, err)
		}
		compacted = string(raw)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE run
		SET context_calls = ?, context_start = ?, context_start_cached = ?,
		    context_peak = ?, context_compactions = ?, context_compacted = ?,
		    context_cache_rewrites = ?, context_cache_rewrite_tokens = ?
		WHERE id = ?`,
		c.Calls, c.StartTokens, c.StartCachedTokens, c.PeakTokens,
		c.Compactions, compacted, c.CacheRewrites, c.CacheRewriteTokens, runID)
	if err != nil {
		return wrapID("set run context", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set run context", runID, err)
	}
	if n == 0 {
		return wrapID("set run context", runID, ErrNotFound)
	}
	return nil
}

// SetRunPromptDeliveryID records the initial-prompt delivery marker without
// touching any other run column. The tailer/marker path uses it so a late
// activity or status write cannot be clobbered by a full-row update.
func (s *Store) SetRunPromptDeliveryID(ctx context.Context, id, marker string) error {
	if id == "" {
		return errors.New("store: set prompt delivery id: id is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE run SET prompt_delivery_id = ? WHERE id = ?`, nullString(marker), id)
	if err != nil {
		return wrapID("set prompt delivery id", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set prompt delivery id", id, err)
	}
	if n == 0 {
		return wrapID("set prompt delivery id", id, ErrNotFound)
	}
	return nil
}

// SetRunTransport records another route for a run that has not started its
// agent yet. It is a narrow UPDATE, as SetRunWorktree is.
func (s *Store) SetRunTransport(ctx context.Context, runID, transport string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE run SET transport = ? WHERE id = ?`, transport, runID)
	if err != nil {
		return wrapID("set run transport", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set run transport", runID, err)
	}
	if n == 0 {
		return wrapID("set run transport", runID, ErrNotFound)
	}
	return nil
}

// SetRunWorktree records the git worktree of a run. It is a narrow UPDATE so a
// concurrent status/activity write is never rolled back when the worktree is
// created after the run row.
func (s *Store) SetRunWorktree(ctx context.Context, runID string, ref model.WorktreeRef) error {
	if runID == "" {
		return errors.New("store: set run worktree: id is required")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE run
		SET worktree_path = ?, branch = ?, base_commit = ?, base_branch = ?
		WHERE id = ?`,
		nullString(ref.Path), nullString(ref.Branch),
		nullString(ref.BaseCommit), nullString(ref.BaseBranch), runID)
	if err != nil {
		return wrapID("set run worktree", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set run worktree", runID, err)
	}
	if n == 0 {
		return wrapID("set run worktree", runID, ErrNotFound)
	}
	return nil
}

// SetRunBaseTree records the checkout snapshot a run's diff starts from. It is
// a narrow UPDATE: the snapshot is taken after the run row exists, while a
// stop or a status write may land concurrently.
func (s *Store) SetRunBaseTree(ctx context.Context, runID, tree string) error {
	return s.setRunText(ctx, "set run base tree", "base_tree", runID, tree)
}

// SetRunPRURL records the pull request opened for a run's worktree branch.
func (s *Store) SetRunPRURL(ctx context.Context, runID, url string) error {
	return s.setRunText(ctx, "set run pr url", "pr_url", runID, url)
}

// SetRunPRURLIfEmpty records a request found for a run's branch, only when the
// run has none yet, so a lookup never replaces a request a human opened in the
// meantime. It reports whether the URL was written.
func (s *Store) SetRunPRURLIfEmpty(ctx context.Context, runID, url string) (bool, error) {
	if runID == "" {
		return false, errors.New("store: set run pr url: id is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE run SET pr_url = ? WHERE id = ? AND COALESCE(pr_url, '') = ''`, nullString(url), runID)
	if err != nil {
		return false, wrapID("set run pr url", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapID("set run pr url", runID, err)
	}
	return n > 0, nil
}

// SetRunCheckoutBranch records the branch a shared-checkout run worked on.
func (s *Store) SetRunCheckoutBranch(ctx context.Context, runID, branch string) error {
	return s.setRunText(ctx, "set run checkout branch", "checkout_branch", runID, branch)
}

// BranchRun is one run that worked on a branch, with the task fields the
// branches view shows next to it.
type BranchRun struct {
	TaskID      string
	TaskTitle   string
	TaskStatus  model.TaskStatus
	TaskIssueID string
	RepoPath    string
	Run         model.Run
}

// latestTaskRunFirst orders the rr rows of ListBranchRuns and
// ListPullRequestRuns: tasks newest first by their latest start, each task's
// rows contiguous and highest attempt first. Callers take the first row per
// task as its latest run, and started_at alone cannot say which that is:
// it is wall-clock time and steps backwards on some hosts (WSL2 does every
// 30 s), while attempts are numbered in start order under the task's start
// guard, as LatestRun selects a task's latest run.
const latestTaskRunFirst = `MAX(rr.started_at) OVER (PARTITION BY rr.task_id) DESC, rr.task_id DESC,
		rr.attempt DESC, rr.id DESC`

// ListBranchRuns returns the runs of a project's tasks that recorded a branch:
// a worktree branch or a shared checkout's branch. Newest task first and each
// task's highest attempt first (latestTaskRunFirst), so the first row per task
// and branch is its latest run.
//
// A task created to continue an existing branch or worktree (start_branch,
// start_worktree) that no run has recorded a checkout for yet comes first,
// as a row whose Run carries only TaskID, Branch, WorktreePath and the
// task's RunnerID (no ID), so
// the branch shows it, and refuses another such task, before it starts.
func (s *Store) ListBranchRuns(ctx context.Context, projectID string) ([]BranchRun, error) {
	pending, err := s.listPendingBranchTasks(ctx, projectID)
	if err != nil {
		return nil, err
	}
	runs, err := s.listBranchRuns(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return append(pending, runs...), nil
}

// StartTargetTask is the part of a task needed to tell whether a task that
// has not recorded its checkout yet will continue an existing worktree.
type StartTargetTask struct {
	ID            string
	RunnerID      string
	RepoPath      string
	StartBranch   string
	StartWorktree string
}

// ListStartTargetTasks returns tasks queued or starting on runnerID's machine
// ("" for this one) that continue an existing branch or worktree
// (start_branch or start_worktree). Their checkout is not on a run until the
// start prepares it.
func (s *Store) ListStartTargetTasks(ctx context.Context, runnerID string) ([]StartTargetTask, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, runner_id, repo_path, start_branch, start_worktree
		FROM task
		WHERE runner_id = ? AND status IN (?, ?)
		  AND (start_branch <> '' OR start_worktree <> '')
		ORDER BY id`,
		runnerID, string(model.TaskQueued), string(model.TaskStarting))
	if err != nil {
		return nil, wrap("list start target tasks", err)
	}
	defer rows.Close()
	out := make([]StartTargetTask, 0)
	for rows.Next() {
		var t StartTargetTask
		if err := rows.Scan(&t.ID, &t.RunnerID, &t.RepoPath, &t.StartBranch, &t.StartWorktree); err != nil {
			return nil, wrap("list start target tasks", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list start target tasks", err)
	}
	return out, nil
}

// listPendingBranchTasks is the pending-start part of ListBranchRuns.
func (s *Store) listPendingBranchTasks(ctx context.Context, projectID string) ([]BranchRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.title, t.status, COALESCE(t.issue_id, ''), t.repo_path,
		       t.start_branch, t.start_worktree, t.runner_id
		FROM task t
		WHERE t.project_id = ? AND (t.start_branch <> '' OR t.start_worktree <> '')
		  AND NOT EXISTS (
			SELECT 1 FROM run r WHERE r.task_id = t.id
			  AND (COALESCE(r.branch, '') <> '' OR COALESCE(r.worktree_path, '') <> ''))
		ORDER BY t.created_at DESC, t.id DESC`, projectID)
	if err != nil {
		return nil, wrap("list pending branch tasks", err)
	}
	defer rows.Close()
	out := make([]BranchRun, 0)
	for rows.Next() {
		var (
			br     BranchRun
			status string
		)
		if err := rows.Scan(&br.TaskID, &br.TaskTitle, &status, &br.TaskIssueID, &br.RepoPath,
			&br.Run.Branch, &br.Run.WorktreePath, &br.Run.RunnerID); err != nil {
			return nil, wrap("list pending branch tasks", err)
		}
		br.TaskStatus = model.TaskStatus(status)
		br.Run.TaskID = br.TaskID
		out = append(out, br)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list pending branch tasks", err)
	}
	return out, nil
}

// listBranchRuns is the recorded-run part of ListBranchRuns.
func (s *Store) listBranchRuns(ctx context.Context, projectID string) ([]BranchRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.title, t.status, COALESCE(t.issue_id, ''), t.repo_path, rr.*
		FROM (
			SELECT `+runColumns+`
			FROM run
			WHERE COALESCE(branch, '') <> '' OR COALESCE(checkout_branch, '') <> ''
		) rr
		JOIN task t ON t.id = rr.task_id
		WHERE t.project_id = ?
		ORDER BY `+latestTaskRunFirst, projectID)
	if err != nil {
		return nil, wrap("list branch runs", err)
	}
	defer rows.Close()
	out := make([]BranchRun, 0)
	for rows.Next() {
		var (
			br     BranchRun
			status string
		)
		run, err := scanRun(prefixScanner{rows, []any{&br.TaskID, &br.TaskTitle, &status, &br.TaskIssueID, &br.RepoPath}})
		if err != nil {
			return nil, wrap("list branch runs", err)
		}
		br.TaskStatus = model.TaskStatus(status)
		br.Run = *run
		out = append(out, br)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list branch runs", err)
	}
	return out, nil
}

// ListProjectWorktreePaths returns the worktree folders recorded for the
// tasks of projectID, plus the start_worktree paths of its queued start
// targets, in no particular order. It is used to let a limited caller name a
// project's own worktree as repo_path.
func (s *Store) ListProjectWorktreePaths(ctx context.Context, projectID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.worktree_path
		FROM run r JOIN task t ON t.id = r.task_id
		WHERE t.project_id = ? AND COALESCE(r.worktree_path, '') <> ''
		UNION
		SELECT t.start_worktree
		FROM task t
		WHERE t.project_id = ? AND COALESCE(t.start_worktree, '') <> ''`,
		projectID, projectID)
	if err != nil {
		return nil, wrap("list project worktrees", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, wrap("list project worktrees", err)
		}
		if strings.TrimSpace(path) != "" {
			out = append(out, path)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list project worktrees", err)
	}
	return out, nil
}

// ListPullRequestRuns returns the runs of a project's tasks that recorded a
// pull or merge request, newest task first and each task's highest attempt
// first (latestTaskRunFirst), so the first row per request is the latest run
// that recorded it.
func (s *Store) ListPullRequestRuns(ctx context.Context, projectID string) ([]BranchRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.title, t.status, COALESCE(t.issue_id, ''), t.repo_path, rr.*
		FROM (
			SELECT `+runColumns+`
			FROM run
			WHERE COALESCE(pr_url, '') <> ''
		) rr
		JOIN task t ON t.id = rr.task_id
		WHERE t.project_id = ?
		ORDER BY `+latestTaskRunFirst, projectID)
	if err != nil {
		return nil, wrap("list pull request runs", err)
	}
	defer rows.Close()
	out := make([]BranchRun, 0)
	for rows.Next() {
		var (
			br     BranchRun
			status string
		)
		run, err := scanRun(prefixScanner{rows, []any{&br.TaskID, &br.TaskTitle, &status, &br.TaskIssueID, &br.RepoPath}})
		if err != nil {
			return nil, wrap("list pull request runs", err)
		}
		br.TaskStatus = model.TaskStatus(status)
		br.Run = *run
		out = append(out, br)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("list pull request runs", err)
	}
	return out, nil
}

// prefixScanner scans leading columns into head before handing the rest to a
// row scanner such as scanRun.
type prefixScanner struct {
	sc   rowScanner
	head []any
}

func (p prefixScanner) Scan(dest ...any) error {
	all := make([]any, 0, len(p.head)+len(dest))
	all = append(all, p.head...)
	return p.sc.Scan(append(all, dest...)...)
}

// SetRunAgentVersion records the version of the run's agent CLI and where it
// fell in the range this build was tested with. It is the column
// pair's only writer after the row is created.
func (s *Store) SetRunAgentVersion(ctx context.Context, runID, version, compat string) error {
	if runID == "" {
		return errors.New("store: set run agent version: id is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE run SET agent_version = ?, agent_compat = ? WHERE id = ?`, version, compat, runID)
	if err != nil {
		return wrapID("set run agent version", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set run agent version", runID, err)
	}
	if n == 0 {
		return wrapID("set run agent version", runID, ErrNotFound)
	}
	return nil
}

// setRunText writes one nullable text column of a run. column is always a
// constant from this file, never caller input.
func (s *Store) setRunText(ctx context.Context, op, column, runID, value string) error {
	if runID == "" {
		return errors.New("store: " + op + ": id is required")
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE run SET `+column+` = ? WHERE id = ?`, nullString(value), runID)
	if err != nil {
		return wrapID(op, runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID(op, runID, err)
	}
	if n == 0 {
		return wrapID(op, runID, ErrNotFound)
	}
	return nil
}

// SetRunSandbox records the recipe a run starts with, once the start knows all
// of it. UpdateRun does not write it.
func (s *Store) SetRunSandbox(ctx context.Context, runID string, recipe *model.SandboxRecipe) error {
	value, err := encodeSandbox(recipe)
	if err != nil {
		return wrapID("set run sandbox", runID, err)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE run SET sandbox = ? WHERE id = ?`, value, runID)
	if err != nil {
		return wrapID("set run sandbox", runID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("set run sandbox", runID, err)
	}
	if n == 0 {
		return wrapID("set run sandbox", runID, ErrNotFound)
	}
	return nil
}

// SetRunHostNote records the note of a project on the host that a run starts
// under. UpdateRun does not write it.
func (s *Store) SetRunHostNote(ctx context.Context, runID string, n *model.HostNote) error {
	value, err := encodeHostNote(n)
	if err != nil {
		return wrapID("set run host note", runID, err)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE run SET sandbox_exception = ? WHERE id = ?`, value, runID)
	if err != nil {
		return wrapID("set run host note", runID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("set run host note", runID, err)
	} else if n == 0 {
		return wrapID("set run host note", runID, ErrNotFound)
	}
	return nil
}

// encodeSandbox is a run's recipe as its column holds it, "" for none.
func encodeSandbox(recipe *model.SandboxRecipe) (string, error) {
	if recipe == nil {
		return "", nil
	}
	b, err := json.Marshal(recipe)
	return string(b), err
}

// decodeSandbox reads a run's recipe. One that does not parse is an empty
// recipe, never none: no engine carries that out and its token only reads,
// where a run without a recipe would count as one without a sandbox.
func decodeSandbox(s string) *model.SandboxRecipe {
	if s == "" {
		return nil
	}
	var recipe model.SandboxRecipe
	if json.Unmarshal([]byte(s), &recipe) != nil {
		return &model.SandboxRecipe{}
	}
	return &recipe
}

// SetRunAgentModel records the exact model a run starts with, once the
// family its task chose is resolved. UpdateRun does not write it.
func (s *Store) SetRunAgentModel(ctx context.Context, runID, mdl string) error {
	if runID == "" {
		return errors.New("store: set run agent model: id is required")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE run SET agent_model = ? WHERE id = ?`, mdl, runID)
	if err != nil {
		return wrapID("set run agent model", runID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return wrapID("set run agent model", runID, err)
	} else if n == 0 {
		return wrapID("set run agent model", runID, ErrNotFound)
	}
	return nil
}

// GetRun returns the run with the given id.
func (s *Store) GetRun(ctx context.Context, id string) (*model.Run, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+runColumns+` FROM run WHERE id = ?`, id)
	r, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get run", id, ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get run", id, err)
	}
	return r, nil
}

// LatestRun returns the most recent run for a task, or (nil, nil) when the
// task has no runs. "Most recent" is the highest attempt: attempts are
// numbered in start order under the task's start guard, while started_at is
// wall-clock time and can go backwards when the host steps its clock (WSL2
// does every 30 s), which would rank a retry below the run it replaced.
func (s *Store) LatestRun(ctx context.Context, taskID string) (*model.Run, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+runColumns+`
		FROM run
		WHERE task_id = ?
		ORDER BY attempt DESC, started_at DESC, id DESC
		LIMIT 1`, taskID)
	r, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, wrapID("latest run", taskID, err)
	}
	return r, nil
}

// ListRuns returns all runs of a task in attempt order.
func (s *Store) ListRuns(ctx context.Context, taskID string) ([]model.Run, error) {
	return listRuns(ctx, s.db, taskID)
}

// listRuns is shared by the store and retention's transaction so a deletion
// snapshot can carry every run without opening a second query on the store's
// single connection.
func listRuns(ctx context.Context, q sqlQueryer, taskID string) ([]model.Run, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT `+runColumns+`
		FROM run
		WHERE task_id = ?
		ORDER BY attempt ASC, started_at ASC, id ASC`, taskID)
	if err != nil {
		return nil, wrapID("list runs", taskID, err)
	}
	defer rows.Close()

	runs := make([]model.Run, 0)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, wrapID("list runs", taskID, err)
		}
		runs = append(runs, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapID("list runs", taskID, err)
	}
	return runs, nil
}

// ActiveRuns returns every run that has not ended.
func (s *Store) ActiveRuns(ctx context.Context) ([]model.Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+runColumns+`
		FROM run
		WHERE status <> ?
		ORDER BY started_at ASC, id ASC`, string(model.RunEnded))
	if err != nil {
		return nil, wrap("active runs", err)
	}
	defer rows.Close()

	runs := make([]model.Run, 0)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, wrap("active runs", err)
		}
		runs = append(runs, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("active runs", err)
	}
	return runs, nil
}

// EndedRuns returns every ended run of one agent kind, grouped by task in
// attempt order so a resumed attempt follows the one it continued.
func (s *Store) EndedRuns(ctx context.Context, agentKind string) ([]model.Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+runColumns+`
		FROM run
		WHERE status = ? AND agent_kind = ?
		ORDER BY task_id ASC, attempt ASC, started_at ASC, id ASC`,
		string(model.RunEnded), agentKind)
	if err != nil {
		return nil, wrap("ended runs", err)
	}
	defer rows.Close()

	runs := make([]model.Run, 0)
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, wrap("ended runs", err)
		}
		runs = append(runs, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("ended runs", err)
	}
	return runs, nil
}

// CountActiveRunsByRepo counts non-ended runs per task repo path.
func (s *Store) CountActiveRunsByRepo(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.repo_path, COUNT(*)
		FROM run r
		JOIN task t ON t.id = r.task_id
		WHERE r.status <> ?
		GROUP BY t.repo_path`, string(model.RunEnded))
	if err != nil {
		return nil, wrap("count active runs by repo", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var repoPath string
		var count int
		if err := rows.Scan(&repoPath, &count); err != nil {
			return nil, wrap("count active runs by repo", err)
		}
		counts[repoPath] = count
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("count active runs by repo", err)
	}
	return counts, nil
}

// CountSlotRunsByRepo counts the runs that hold a queue slot, per task repo
// path: non-ended runs whose task is starting, running or needs_input. A task
// in review keeps its live pane (and is still counted by CountActiveRunsByRepo)
// but its turn has settled, so it does not hold a slot.
func (s *Store) CountSlotRunsByRepo(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.repo_path, COUNT(*)
		FROM run r
		JOIN task t ON t.id = r.task_id
		WHERE r.status <> ? AND t.status IN (?, ?, ?)
		GROUP BY t.repo_path`,
		string(model.RunEnded),
		string(model.TaskStarting), string(model.TaskRunning), string(model.TaskNeedsInput))
	if err != nil {
		return nil, wrap("count slot runs by repo", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var repoPath string
		var count int
		if err := rows.Scan(&repoPath, &count); err != nil {
			return nil, wrap("count slot runs by repo", err)
		}
		counts[repoPath] = count
	}
	if err := rows.Err(); err != nil {
		return nil, wrap("count slot runs by repo", err)
	}
	return counts, nil
}

// CountActiveRunsForRepo counts non-ended runs of tasks checked out at
// repoPath, excluding excludeTaskIDs. MergeTask uses it to refuse folding a
// branch into a checkout another live task is still using; keeping a bake-off
// contender also excludes its rivals, which run in their own worktrees.
func (s *Store) CountActiveRunsForRepo(ctx context.Context, repoPath string, excludeTaskIDs ...string) (int, error) {
	query := `
		SELECT COUNT(*)
		FROM run r
		JOIN task t ON t.id = r.task_id
		WHERE t.repo_path = ? AND r.status <> ?`
	args := []any{repoPath, string(model.RunEnded)}
	if len(excludeTaskIDs) > 0 {
		query += ` AND r.task_id NOT IN (` + placeholders(len(excludeTaskIDs)) + `)`
		for _, id := range excludeTaskIDs {
			args = append(args, id)
		}
	}
	var count int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, wrap("count active runs for repo", err)
	}
	return count, nil
}

func scanRun(sc rowScanner) (*model.Run, error) {
	var (
		r            model.Run
		status       string
		startedAt    sql.NullInt64
		endedAt      sql.NullInt64
		lastActivity sql.NullInt64
		usage        model.Usage
		resumed      int
		rc           model.RunContext
		compacted    string
		sandbox      string
		note         string
	)
	if err := sc.Scan(&r.ID, &r.TaskID, &r.Attempt, &r.HerdrSession,
		&r.WorkspaceID, &r.PaneID, &r.AgentName, &r.AgentKind, &r.AgentAccount,
		&r.AgentSessionID, &r.TranscriptPath, &status, &startedAt, &endedAt,
		&r.ExitReason, &lastActivity, &r.PromptDeliveryID,
		&usage.Input, &usage.Output, &usage.Reasoning, &usage.CacheRead,
		&usage.CacheWrite, &usage.CostUSD, &usage.Model, &usage.ContextWindow,
		&resumed, &r.WorktreePath, &r.Branch, &r.BaseCommit, &r.BaseBranch,
		&r.BaseTree, &r.PRURL, &r.CheckoutBranch, &r.PermissionMode, &r.Billing, &r.RunnerID, &r.Handoff,
		&r.AgentVersion, &r.AgentCompat,
		&rc.Calls, &rc.StartTokens, &rc.StartCachedTokens, &rc.PeakTokens,
		&rc.Compactions, &compacted, &rc.CacheRewrites, &rc.CacheRewriteTokens,
		&r.AgentModel, &r.AgentModelChoice, &sandbox, &note, &r.Transport); err != nil {
		return nil, err
	}
	r.Sandbox = decodeSandbox(sandbox)
	r.HostNote = decodeHostNote(note)
	r.Status = model.RunStatus(status)
	r.StartedAt = timeFromNull(startedAt)
	r.EndedAt = timePtrFromNull(endedAt)
	r.LastActivityAt = timeFromNull(lastActivity)
	// All-zero usage means the agent never reported any; omit it so clients can
	// distinguish "not reported" from "reported zero".
	if usage != (model.Usage{}) {
		r.Usage = &usage
	}
	if rc.Calls > 0 {
		// A list that does not parse is left out; the counts stand.
		if compacted != "" && json.Unmarshal([]byte(compacted), &rc.Compacted) != nil {
			rc.Compacted = nil
		}
		r.Context = &rc
	}
	r.Resumed = resumed != 0
	return &r, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// SetRunAPITokenHash records the hash of the run's own API credential,
// replacing any earlier one: a start that falls back to a fresh agent issues a
// new token and the old one stops working.
func (s *Store) SetRunAPITokenHash(ctx context.Context, runID, hash string) error {
	return s.setRunText(ctx, "set run api token", "api_token_hash", runID, hash)
}

// RunAPITokenHash returns the hash of a run's API credential, "" when it
// has none.
func (s *Store) RunAPITokenHash(ctx context.Context, runID string) (string, error) {
	var hash sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT api_token_hash FROM run WHERE id = ?`, runID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", wrapID("get run api token", runID, ErrNotFound)
	}
	if err != nil {
		return "", wrapID("get run api token", runID, err)
	}
	return hash.String, nil
}

// LiveRunByAPITokenHash returns the run whose API credential hashes to hash,
// while that run has not ended. ErrNotFound covers an unknown hash and an
// ended run alike, so a token dies with its run.
func (s *Store) LiveRunByAPITokenHash(ctx context.Context, hash string) (*model.Run, error) {
	if hash == "" {
		return nil, wrapID("get run by api token", "", ErrNotFound)
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+runColumns+` FROM run WHERE api_token_hash = ? AND status != ?`,
		hash, string(model.RunEnded))
	r, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, wrapID("get run by api token", "", ErrNotFound)
	}
	if err != nil {
		return nil, wrapID("get run by api token", "", err)
	}
	return r, nil
}

// ErrTaskChanged is a task whose status is no longer the one a caller acted
// on.
var ErrTaskChanged = errors.New("task changed")

// MoveTask records a task's move to another machine in one
// transaction: moved, the ended run that holds the task's new checkout
// there, is inserted, and the task's runner and folder become runnerID and
// repoPath; a pooled task is pinned to that machine (runner_pool cleared).
// It is ErrTaskChanged unless the task is still in status from,
// so a start or another move that won the race is never undone.
func (s *Store) MoveTask(ctx context.Context, taskID string, from model.TaskStatus, runnerID, repoPath string, moved model.Run) error {
	if moved.TaskID != taskID {
		return errors.New("store: move task: the run belongs to another task")
	}
	if strings.TrimSpace(repoPath) == "" {
		return errors.New("store: move task: repo_path is required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return wrapID("move task", taskID, err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
		UPDATE task SET runner_id = ?, repo_path = ?, runner_pool = '', updated_at = ?
		WHERE id = ? AND status = ?`,
		runnerID, repoPath, toMillis(time.Now().UTC()), taskID, string(from))
	if err != nil {
		return wrapID("move task", taskID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapID("move task", taskID, err)
	}
	if n == 0 {
		var status string
		switch err := tx.QueryRowContext(ctx, `SELECT status FROM task WHERE id = ?`, taskID).Scan(&status); {
		case errors.Is(err, sql.ErrNoRows):
			return wrapID("move task", taskID, ErrNotFound)
		case err != nil:
			return wrapID("move task", taskID, err)
		}
		return fmt.Errorf("store: move task %s: %w: it is %s, not %s", taskID, ErrTaskChanged, status, from)
	}
	if err := insertRun(ctx, tx, moved); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return wrapID("move task", taskID, err)
	}
	return nil
}
