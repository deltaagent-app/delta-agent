package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Remembered folder trust.
//
// Each Delta Agent task can run in its own git worktree, so an agent CLI that
// remembers trust by exact directory path (Antigravity CLI) asks again for
// every new task. When a human approves a recognised folder-trust dialog
// through Delta Agent for a task belonging to a project, Delta Agent records trust
// for (project_id, agent_kind, repo_path). Later tasks in that project and
// repository auto-answer the same dialog for their own workspace directory
// through the same verified answerClaimed path auto-answer rules use.
//
// Claude Code and Codex remember it themselves, except in the project sandbox:
// a task of Codex has a home of its own there, and Claude Code sees a folder
// it does not know in each worktree. Their dialogs count only there.
//
// Delta Agent never edits the CLI's own configuration file, never shares trust
// across projects or unfiled tasks, and leaves any unrecognised or mismatched
// dialog to a human.

// folderTrustDialog is the folder-trust dialog d of run, nil for any other
// dialog and for one the agent remembers the answer to itself.
func folderTrustDialog(run model.Run, d *model.Dialog) *prompt.FolderTrust {
	if run.AgentKind != transcript.AgentAgy && run.Sandbox == nil {
		return nil
	}
	return prompt.ParseFolderTrust(run.AgentKind, d)
}

// claimFolderTrust checks whether d is a recognised folder-trust dialog for
// the run's own working directory in a project whose human already trusted
// this agent and repository path. When it matches, it claims the dialog and
// its notifications the same way claimRule does for auto-answer rules.
func (o *Orchestrator) claimFolderTrust(taskID, runID, projectID string, d *model.Dialog) (*ruleClaim, ruleOutcome) {
	if o.st == nil || d == nil || projectID == "" {
		return nil, ruleNone
	}
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || o.closed {
		o.mu.Unlock()
		return nil, ruleNone
	}
	if ar.ruleAnswering == d.ID {
		o.mu.Unlock()
		return nil, ruleBusy
	}
	kind := ar.run.AgentKind
	repoPath := ar.task.RepoPath
	workdir := workspaceCwd(ar.task, ar.run)
	ft := folderTrustDialog(ar.run, d)
	o.mu.Unlock()

	if ft == nil || repoPath == "" || !sameWorkspacePath(ft.Path, workdir) {
		return nil, ruleNone
	}
	ctx, cancel := context.WithTimeout(o.schedCtx, ruleLookupTimeout)
	trusted, err := o.st.HasFolderTrust(ctx, projectID, kind, filepath.Clean(repoPath))
	cancel()
	if err != nil {
		o.log.Warn("folder trust: read", "task", taskID, "project", projectID, "err", err)
		return nil, ruleNone
	}
	if !trusted {
		return nil, ruleNone
	}
	o.mu.Lock()
	ar, ok = o.active[taskID]
	switch {
	case !ok || ar.run.ID != runID || o.closed:
		o.mu.Unlock()
		return nil, ruleNone
	case ar.ruleAnswering == d.ID:
		o.mu.Unlock()
		return nil, ruleBusy
	}
	ar.ruleAnswering = d.ID
	o.mu.Unlock()

	o.claimNotice(dialogNoticeKey(noticeChannels, taskID, runID, d), dialogNoticeTTL)
	o.claimNotice(dialogNoticeKey(noticeDesktop, taskID, runID, d), dialogNoticeTTL)
	return &ruleClaim{folderTrust: ft, dialog: d}, ruleClaimed
}

// trustRetryAfter is how long a start gets to take a key it has not read yet,
// before the folder-trust dialog is answered once more.
const trustRetryAfter = 2 * time.Second

// answerFolderTrust answers claim's dialog, and once more when the highlight
// did not move: a CLI drops a key that comes right after it drew the dialog.
// Nothing was confirmed then, and the second try reads the screen again.
func (o *Orchestrator) answerFolderTrust(ctx context.Context, taskID, runID string, claim *ruleClaim) error {
	err := o.answerAsRule(ctx, taskID, runID, claim)
	if late := (focusLateError{}); !errors.As(err, &late) {
		return err
	}
	if sleepCtx(ctx, trustRetryAfter) != nil {
		return err
	}
	return o.answerAsRule(ctx, taskID, runID, claim)
}

// maybeRememberFolderTrust saves a project's folder trust after a human
// approves a recognised folder-trust dialog for the task's own working
// directory. It never fails the already-delivered dialog answer.
func (o *Orchestrator) maybeRememberFolderTrust(ctx context.Context, la liveAgent, d *model.Dialog, option int) {
	if o.st == nil || d == nil {
		return
	}
	o.mu.Lock()
	ar, ok := o.active[la.taskID]
	var projectID, repoPath, workdir string
	var ft *prompt.FolderTrust
	if ok && ar.run.ID == la.runID {
		ft = folderTrustDialog(ar.run, d)
		projectID = ar.task.ProjectID
		repoPath = ar.task.RepoPath
		workdir = workspaceCwd(ar.task, ar.run)
	}
	o.mu.Unlock()
	if ft == nil || option != ft.Allow || projectID == "" || repoPath == "" || !sameWorkspacePath(ft.Path, workdir) {
		return
	}
	cleanRepo := filepath.Clean(repoPath)
	wctx := context.WithoutCancel(ctx)
	created, err := o.st.GrantFolderTrust(wctx, projectID, la.kind, cleanRepo, time.Now().UTC())
	if err != nil {
		o.log.Warn("folder trust: save", "task", la.taskID, "project", projectID, "agent", la.kind, "err", err)
		return
	}
	if !created {
		return
	}
	masker := o.maskerForTask(wctx, la.taskID)
	o.timeline(wctx, la.taskID, la.runID, "folder_trust.remembered", map[string]any{
		"agent":     la.kind,
		"repo_path": masker.Mask(cleanRepo),
		"folder":    masker.Mask(ft.Path),
	})
	o.answerWaitingFolderTrust(projectID, la.kind, cleanRepo)
}

// answerWaitingFolderTrust answers any other task in projectID that is
// already waiting on the same agent and repository's folder-trust dialog.
func (o *Orchestrator) answerWaitingFolderTrust(projectID, agentKind, cleanRepo string) {
	if projectID == "" {
		return
	}
	type waiting struct {
		taskID, runID string
		d             *model.Dialog
	}
	var list []waiting
	o.mu.Lock()
	for id, ar := range o.active {
		if ar.task.ProjectID == projectID &&
			ar.run.AgentKind == agentKind &&
			ar.task.RepoPath != "" &&
			filepath.Clean(ar.task.RepoPath) == cleanRepo &&
			ruleCandidateLocked(ar, ar.dialog, false) &&
			ar.dialog.Request == nil {
			list = append(list, waiting{taskID: id, runID: ar.run.ID, d: ar.dialog})
		}
	}
	o.mu.Unlock()
	for _, w := range list {
		if claim, outcome := o.claimFolderTrust(w.taskID, w.runID, projectID, w.d); outcome == ruleClaimed {
			o.startRuleAnswer(w.taskID, w.runID, claim)
		}
	}
}

// sameWorkspacePath reports whether shown, read from a folder-trust dialog,
// names the exact same directory as workdir. Both must be absolute paths.
// Symlinks are resolved only when plain cleaned comparison does not match, so
// remote runner paths still match directly.
func sameWorkspacePath(shown, workdir string) bool {
	if shown == "" || workdir == "" {
		return false
	}
	shown = filepath.Clean(shown)
	workdir = filepath.Clean(workdir)
	if !filepath.IsAbs(shown) || !filepath.IsAbs(workdir) {
		return false
	}
	if shown == workdir {
		return true
	}
	realWorkdir, err := filepath.EvalSymlinks(workdir)
	if err != nil {
		return false
	}
	realShown, err := filepath.EvalSymlinks(shown)
	if err != nil {
		return filepath.Clean(realWorkdir) == shown
	}
	return filepath.Clean(realWorkdir) == filepath.Clean(realShown)
}
