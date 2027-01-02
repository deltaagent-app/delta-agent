package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sampleproject"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The sample project: a throwaway practice repository Delta Agent
// writes into its own data directory, so someone trying it out can watch an
// agent ask, change code in a worktree and publish an artifact without
// pointing it at their own code. The panel suggests the briefs that do that
// (web/src/lib/sampleBriefs.ts).

// sampleAuthor makes the sample's first commit, so it needs no git identity.
var sampleAuthor = worktree.Author{Name: "Delta Agent", Email: "platform@localhost"}

const sampleCommitMessage = "Start the sample shop\n\nA practice project for trying out Delta Agent: one test fails and cart.py has a TODO."

const sampleDescription = "A practice project Delta Agent made for trying it out: a small Python shop with a failing test and a TODO. None of your own code is here."

// SampleInput is POST /api/projects/sample.
type SampleInput struct {
	// PermissionMode is the mode for tasks people start in the sample.
	// Empty keeps a new project's default (cli), whose approval dialogs
	// the sample is meant to show.
	PermissionMode string `json:"permission_mode,omitempty"`
	// RunsIn is ProjectInput.RunsIn, required here too.
	RunsIn string `json:"runs_in"`
}

// samplesDir is the folder in the data directory that holds sample projects.
func (o *Orchestrator) samplesDir() string {
	data := strings.TrimSpace(o.conf().Storage.DataDir)
	if data == "" {
		return ""
	}
	return filepath.Join(data, sampleproject.Folder)
}

// CreateSampleProject writes a fresh copy of the sample into the data
// directory, commits it on main and creates a project for it. Each call makes
// a new folder (sample-shop, sample-shop-2, …); a failure removes the folder
// it wrote.
func (o *Orchestrator) CreateSampleProject(ctx context.Context, in SampleInput) (*model.Project, error) {
	o.samplesMu.Lock()
	defer o.samplesMu.Unlock()
	mode := strings.TrimSpace(in.PermissionMode)
	if mode != "" {
		if _, err := normalizePermissionMode(mode, false); err != nil {
			return nil, err
		}
	}
	// Before its folder is written.
	if _, err := o.canRunIn(ctx, in.RunsIn, sandboxPlace{}, "the sample project was not created"); err != nil {
		return nil, err
	}
	parent := o.samplesDir()
	if parent == "" {
		return nil, fmt.Errorf("%w: the data directory is not configured", ErrUnavailable)
	}
	// The worktrees and merges the sample is meant to show need git.
	if _, err := exec.LookPath("git"); err != nil {
		return nil, fmt.Errorf("%w: the sample project needs git, which is not on the server's PATH", ErrUnavailable)
	}
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, fmt.Errorf("create %s: %w", parent, err)
	}
	dir, err := sampleproject.FreeDir(parent)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrConflict, err)
	}
	if err := sampleproject.Write(dir); err != nil {
		if errors.Is(err, fs.ErrExist) {
			// Another request took the same name between FreeDir and Write.
			return nil, fmt.Errorf("%w: %s was just created by another request; try again", ErrConflict, filepath.Base(dir))
		}
		return nil, fmt.Errorf("write the sample project: %w", err)
	}
	if err := worktree.InitRepository(ctx, dir, sampleCommitMessage, sampleAuthor); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("commit the sample project: %w", err)
	}
	name, desc := filepath.Base(dir), sampleDescription
	input := ProjectInput{Name: &name, Path: &dir, Description: &desc, RunsIn: in.RunsIn}
	if mode != "" {
		input.PermissionMode = &mode
	}
	p, err := o.CreateProject(ctx, input)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	o.log.Info("created a sample project", "project", p.ID, "path", dir)
	return p, nil
}

// markSampleProject fills the response-only Sample flag: the project's folder
// is one the sample project wrote into the data directory.
func (o *Orchestrator) markSampleProject(p *model.Project) {
	if p == nil {
		return
	}
	p.Sample = o.isSampleDir(p.Path)
}

// isSampleDir reports whether path is a sample's folder: directly in the
// samples folder and named like one. It decides the Sample flag, and it is
// the one test the sample's folder passes before DeleteSampleProject removes
// it.
func (o *Orchestrator) isSampleDir(path string) bool {
	parent := o.samplesDir()
	if parent == "" || strings.TrimSpace(path) == "" {
		return false
	}
	path = filepath.Clean(path)
	return filepath.Dir(path) == filepath.Clean(parent) &&
		strings.HasPrefix(filepath.Base(path), sampleproject.Name)
}

// DeleteSampleResult is the DELETE /api/projects/{id}/sample response.
type DeleteSampleResult struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"id"`
	// Tasks is how many of the sample's tasks were deleted with it.
	Tasks int `json:"tasks"`
}

// DeleteSampleProject removes an archived sample project with everything it
// left in the data directory: its tasks' worktrees, its tasks with
// their history, the project with its library, its tasks' wrapper folders
// and the sample's folder. DELETE /api/projects/{id} keeps the history of a
// project of one's own and refuses one with tasks; a sample's history is
// practice, so it goes too.
//
// It refuses a project that is not a sample, one that is not archived, and
// one with a task that is not done, failed or stopped. Files are removed
// only where the sample put them: the folder inside <data dir>/samples,
// through an os.Root there, and worktrees of the sample's own repository,
// forced, because their branches live in that repository and go with it. A
// task of the project that worked in another repository keeps its worktree:
// the delete refuses while that worktree is on disk, as DeleteTask does.
//
// The files go first and the rows last, in one transaction, so a failure
// part way leaves the project in place for another try, and never a folder
// that no project names.
func (o *Orchestrator) DeleteSampleProject(ctx context.Context, id string) (*DeleteSampleResult, error) {
	o.samplesMu.Lock()
	defer o.samplesMu.Unlock()
	p, err := o.getProject(ctx, id)
	if err != nil {
		return nil, err
	}
	if !o.isSampleDir(p.Path) {
		return nil, conflict("%s is not a sample project; only a sample is deleted with its folder", p.Name)
	}
	if !p.Archived {
		return nil, conflict("archive %s before deleting it", p.Name)
	}
	tasks, err := o.st.ListTasks(ctx, store.TaskFilter{ProjectID: p.ID})
	if err != nil {
		return nil, err
	}
	if err := openSampleTasks(tasks); err != nil {
		return nil, err
	}
	// Refuse what the transaction below would refuse before any file goes.
	if err := o.sampleTasksBusy(tasks); err != nil {
		return nil, err
	}
	if held, err := o.st.ProjectTasksHeld(ctx, p.ID); err != nil {
		return nil, err
	} else if held != nil {
		return nil, sampleHeldError(p.Name, held)
	}
	var runIDs []string
	for _, task := range tasks {
		ids, err := o.removeSampleWorktrees(ctx, *p, task)
		if err != nil {
			return nil, err
		}
		runIDs = append(runIDs, ids...)
	}
	if err := o.removeSampleFolder(ctx, p.Path); err != nil {
		return nil, err
	}

	o.mu.Lock()
	if err := o.sampleTasksBusyLocked(tasks); err != nil {
		o.mu.Unlock()
		return nil, err
	}
	deleted, err := o.st.DeleteProjectAndTasks(ctx, p.ID)
	if err == nil {
		for _, task := range deleted {
			o.cancelChecks(task.ID, errTaskDeleted)
		}
	}
	o.mu.Unlock()
	if err != nil {
		var refused *store.DeleteRefusedError
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
		case errors.As(err, &refused) && refused.Reason == store.DeleteRefusedOpen:
			// A task was started again while the files were removed.
			return nil, &TaskInUseError{TaskIDs: refused.TaskIDs, Message: fmt.Sprintf(
				"task %s of %s started again while it was being deleted; stop it and try again",
				strings.Join(refused.TaskIDs, ", "), p.Name)}
		case errors.As(err, &refused):
			return nil, sampleHeldError(p.Name, refused)
		}
		return nil, err
	}
	o.cancelThreadAgentSetups(p.ID)
	failedRunners := make(map[string]bool)
	for i := range deleted {
		o.recordTaskDeleted(ctx, &deleted[i])
		o.removeTaskScopeDir(deleted[i].ID)
		o.removeRunnerTaskScopeDirs(context.WithoutCancel(ctx), deleted[i].ID, scopeRunners(deleted[i], nil), failedRunners)
	}
	for _, id := range runIDs {
		// The sweep would remove an ended run's MCP call records later.
		for _, h := range o.sharedHomes(o.localHost()) {
			if dir, err := o.toolCallsDirOn(h, id); err == nil {
				_ = homefs.RemoveAll(dir)
			}
		}
	}
	o.removeEmptySamplesDir()
	o.log.Info("deleted a sample project", "project", p.ID, "path", p.Path, "tasks", len(deleted))
	return &DeleteSampleResult{Deleted: true, ID: p.ID, Tasks: len(deleted)}, nil
}

// sampleTasksBusy refuses the delete while one of the tasks is being
// admitted, started, run or finalized, whatever its stored status says.
func (o *Orchestrator) sampleTasksBusy(tasks []model.Task) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sampleTasksBusyLocked(tasks)
}

func (o *Orchestrator) sampleTasksBusyLocked(tasks []model.Task) error {
	for _, task := range tasks {
		if err := o.queuedTaskBusyLocked(task.ID, "be deleted"); err != nil {
			return err
		}
	}
	return nil
}

// sampleHeldError is the refusal for a task of another project that waits
// for, or reports to, one of the sample's tasks.
func sampleHeldError(name string, held *store.DeleteRefusedError) error {
	return &TaskInUseError{TaskIDs: held.TaskIDs, Message: fmt.Sprintf(
		"task %s of another project waits for or reports to a task of %s; finish, stop or delete it first",
		strings.Join(held.TaskIDs, ", "), name)}
}

// openSampleTasks refuses the delete while any task of the sample is not
// done, failed or stopped: an agent may still work in the folder, and
// stopping one is the person's call.
func openSampleTasks(tasks []model.Task) error {
	var ids, names []string
	for _, task := range tasks {
		if task.Status.Terminal() {
			continue
		}
		ids = append(ids, task.ID)
		names = append(names, fmt.Sprintf("%q (%s)", task.Title, task.Status))
	}
	if len(ids) == 0 {
		return nil
	}
	return &TaskInUseError{TaskIDs: ids, Message: fmt.Sprintf(
		"stop the sample's open tasks before deleting it: %s", strings.Join(names, ", "))}
}

// removeSampleWorktrees removes every worktree the task's runs recorded and
// returns the runs' ids. A worktree of the sample's own repository is
// removed even with uncommitted changes; any other worktree must already be
// gone.
func (o *Orchestrator) removeSampleWorktrees(ctx context.Context, p model.Project, task model.Task) ([]string, error) {
	runs, err := o.st.ListRuns(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(runs))
	for _, run := range runs {
		ids = append(ids, run.ID)
	}
	own := task.RunnerID == "" && o.wt != nil && within(filepath.Clean(task.RepoPath), filepath.Clean(p.Path))
	seen := make(map[string]bool)
	for i := len(runs) - 1; i >= 0; i-- {
		path := runs[i].WorktreePath
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		if !own {
			exists, err := worktree.ExistsChecked(path)
			if err != nil || exists {
				return nil, &WorktreeExistsError{TaskID: task.ID, Path: path, Branch: runs[i].Branch, Err: err}
			}
			continue
		}
		removed, err := o.removeWorktree(ctx, o.wt, task.RepoPath, path, true)
		if errors.Is(err, worktree.ErrNotRepository) {
			// The sample's folder was deleted by hand: git no longer knows
			// the worktree, so remove the checkout that still points into it.
			removed, err = o.removeOrphanSampleWorktree(ctx, p.Path, path)
		}
		if err != nil {
			return nil, fmt.Errorf("remove the worktree of task %s: %w", task.ID, err)
		}
		if removed {
			o.log.Info("sample: removed a task's worktree", "task", task.ID, "path", path)
		}
	}
	return ids, nil
}

// removeOrphanSampleWorktree removes a worktree whose repository, the
// sample's folder, is gone. It acts only on a folder directly in the
// worktree root whose .git file names a git directory inside the sample's
// folder, and removes it through an os.Root on the worktree root.
func (o *Orchestrator) removeOrphanSampleWorktree(ctx context.Context, sampleDir, path string) (bool, error) {
	exists, err := worktree.ExistsChecked(path)
	if err != nil || !exists {
		return false, err
	}
	root := filepath.Clean(o.wt.Root)
	path = filepath.Clean(path)
	refuse := fmt.Errorf("%w: %s is not a worktree of the sample", worktree.ErrNotRepository, path)
	if filepath.Dir(path) != root {
		return false, refuse
	}
	link := filepath.Join(path, ".git")
	if info, err := os.Lstat(link); err != nil || !info.Mode().IsRegular() {
		return false, refuse
	}
	raw, err := os.ReadFile(link)
	if err != nil {
		return false, refuse
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir:")
	gitdir = filepath.Clean(strings.TrimSpace(gitdir))
	if !ok || !filepath.IsAbs(gitdir) || !within(gitdir, filepath.Clean(sampleDir)) {
		return false, refuse
	}
	if err := o.reclaimAgentWorktree(ctx, path); err != nil {
		o.log.Warn("sample: reclaim agent user's folders", "path", path, "err", err)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return false, err
	}
	defer r.Close()
	if err := r.RemoveAll(filepath.Base(path)); err != nil {
		return false, err
	}
	o.guard.Forget(path)
	return true, nil
}

// removeSampleFolder removes the sample's folder through an os.Root on the
// samples folder, so nothing outside it is touched. An absent folder is
// already removed.
func (o *Orchestrator) removeSampleFolder(ctx context.Context, dir string) error {
	parent := o.samplesDir()
	if !o.isSampleDir(dir) {
		return conflict("%s is not a sample's folder", dir)
	}
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	// With [agent_user] set, the folders an agent made in the sample are
	// its own; let the server's user empty them first.
	if err := o.reclaimAgentWorktree(ctx, dir); err != nil {
		o.log.Warn("sample: reclaim agent user's folders", "path", dir, "err", err)
	}
	r, err := os.OpenRoot(parent)
	if err != nil {
		return fmt.Errorf("open %s: %w", parent, err)
	}
	defer r.Close()
	if err := r.RemoveAll(filepath.Base(filepath.Clean(dir))); err != nil {
		return fmt.Errorf("remove the sample's folder: %w", err)
	}
	o.guard.Forget(dir)
	return nil
}

// removeEmptySamplesDir removes the samples folder once its last sample is
// gone. A folder that still holds anything stays.
func (o *Orchestrator) removeEmptySamplesDir() {
	parent := o.samplesDir()
	if parent == "" {
		return
	}
	if err := os.Remove(parent); err != nil && !errors.Is(err, fs.ErrNotExist) {
		o.log.Debug("sample: keep the samples folder", "path", parent, "err", err)
	}
}
