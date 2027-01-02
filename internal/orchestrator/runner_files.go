package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The files and git a run on a remote runner works with live on the runner.
// What this machine writes into a run's working directory (the
// artifact folder with its guides, skills, referenced artifacts and images)
// is written into a local staging folder by the same code as always and
// then copied to the runner; a file the agent publishes is fetched back the
// same way. Git runs on the runner through runnerapi.

// maxRunnerFetch bounds a file fetched from a runner: an image artifact may
// be 10 MiB.
const maxRunnerFetch = 12 << 20

// runnerFor returns a task's runner connection: nil for a task on this
// machine, ErrRunnerOffline-shaped when its runner is not connected.
func (o *Orchestrator) runnerFor(runnerID string) (*runnerConn, error) {
	if runnerID == "" {
		return nil, nil
	}
	if rc := o.runnerConn(runnerID); rc != nil {
		return rc, nil
	}
	return nil, o.runnerOfflineError(runnerID)
}

// stagingDir makes a private folder for one staged copy.
func (o *Orchestrator) stagingDir() (string, error) {
	base := filepath.Join(o.conf().Storage.DataDir, "runner-staging")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, "stage-")
}

// writeWorkdir runs write against a run's working directory: cwd itself on
// this machine; on a runner a local staging folder, whose files are then
// copied to cwd there.
func (o *Orchestrator) writeWorkdir(ctx context.Context, runnerID, cwd string, write func(dir string) error) error {
	if runnerID == "" {
		return write(cwd)
	}
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return err
	}
	dir, err := o.stagingDir()
	if err != nil {
		return fmt.Errorf("stage files for the runner: %w", err)
	}
	defer os.RemoveAll(dir)
	werr := write(dir)
	files, err := stagedFiles(dir)
	if err != nil {
		return fmt.Errorf("stage files for the runner: %w", err)
	}
	if len(files) > 0 {
		if err := rc.call(ctx, runnerapi.PathFilesWrite, runnerapi.FilesWriteRequest{Root: cwd, Files: files}, nil); err != nil {
			return fmt.Errorf("write files on the runner: %w", err)
		}
	}
	return werr
}

// stagedFiles lists the regular files under dir with their contents.
func stagedFiles(dir string) ([]runnerapi.File, error) {
	var files []runnerapi.File
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, runnerapi.File{Path: filepath.ToSlash(rel), Data: data, Mode: uint32(info.Mode().Perm())})
		return nil
	})
	return files, err
}

// stageRunnerFile fetches file (relative to cwd, or absolute inside it) of a
// run on a runner into a local staging folder. It returns that folder and
// the file's path relative to it, which the artifact readers take in place
// of cwd and the block's path; cleanup removes the folder.
func (o *Orchestrator) stageRunnerFile(ctx context.Context, runnerID, cwd, file string) (root, rel string, cleanup func(), err error) {
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return "", "", nil, err
	}
	rel = file
	if filepath.IsAbs(file) {
		r, rerr := filepath.Rel(cwd, file)
		if rerr != nil || r == ".." || strings.HasPrefix(r, "../") {
			return "", "", nil, fmt.Errorf("%s is outside the working directory", file)
		}
		rel = r
	}
	var resp runnerapi.FileReadResponse
	if err := rc.call(ctx, runnerapi.PathFileRead, runnerapi.FileReadRequest{Root: cwd, Path: rel, Max: maxRunnerFetch}, &resp); err != nil {
		var re *runnerapi.Error
		if errors.As(err, &re) && re.Message != "" {
			return "", "", nil, errors.New(re.Message)
		}
		return "", "", nil, err
	}
	dir, err := o.stagingDir()
	if err != nil {
		return "", "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	dst := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		cleanup()
		return "", "", nil, err
	}
	if err := os.WriteFile(dst, resp.Data, 0o600); err != nil {
		cleanup()
		return "", "", nil, err
	}
	return dir, rel, cleanup, nil
}

// runnerPathExists reports whether a directory exists on a runner. An
// inspection error is returned as such, never as "missing".
func (o *Orchestrator) runnerPathExists(ctx context.Context, runnerID, path string) (bool, error) {
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return false, err
	}
	var resp runnerapi.ExistsResponse
	if err := rc.call(ctx, runnerapi.PathPathExists, runnerapi.PathRequest{Path: path}, &resp); err != nil {
		return false, err
	}
	return resp.Exists, nil
}

// pathExistsFor is worktree.ExistsChecked on the machine a task runs on.
func (o *Orchestrator) pathExistsFor(ctx context.Context, runnerID, path string) (bool, error) {
	if runnerID == "" {
		return worktree.ExistsChecked(path)
	}
	return o.runnerPathExists(ctx, runnerID, path)
}

// runnerGitError turns a runner's git refusal into the error the same
// failure has on this machine. A worktree or projectfs error needs nothing:
// the refusal unwraps to it (runnerapi.Error.Unwrap).
func runnerGitError(err error) error {
	var re *runnerapi.Error
	switch {
	case runnerapi.IsCode(err, runnerapi.CodeNotFound):
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	case runnerapi.IsCode(err, runnerapi.CodeBusy) && errors.As(err, &re):
		return conflict("%s", re.Message)
	}
	return err
}

// snapshotFor records a shared checkout as a git tree on the machine the
// task runs on.
func (o *Orchestrator) snapshotFor(ctx context.Context, task model.Task) (string, error) {
	if task.RunnerID == "" {
		return worktree.Snapshot(ctx, task.RepoPath)
	}
	rc, err := o.runnerFor(task.RunnerID)
	if err != nil {
		return "", err
	}
	var resp runnerapi.SnapshotResponse
	if err := rc.callWithin(ctx, runnerGitTimeout, runnerapi.PathSnapshot, runnerapi.RepoRequest{Repo: task.RepoPath}, &resp); err != nil {
		return "", runnerGitError(err)
	}
	return resp.Tree, nil
}

// checkedOutBranchFor is worktree.CheckedOutBranch on the machine the task
// runs on ("" when unknown).
func (o *Orchestrator) checkedOutBranchFor(ctx context.Context, task model.Task) string {
	if task.RunnerID == "" {
		return worktree.CheckedOutBranch(ctx, task.RepoPath)
	}
	rc := o.runnerConn(task.RunnerID)
	if rc == nil {
		return ""
	}
	var resp runnerapi.BranchResponse
	if err := rc.call(ctx, runnerapi.PathCurrentBranch, runnerapi.RepoRequest{Repo: task.RepoPath}, &resp); err != nil {
		return ""
	}
	return resp.Branch
}

// prepareRunnerWorktree adopts or creates the task's worktree on its runner.
// A folder that is not a git checkout with a commit gets none: the run works
// in the folder itself, as a task on this machine would have been created.
func (o *Orchestrator) prepareRunnerWorktree(ctx context.Context, task model.Task) (*runnerapi.WorktreePrepareResponse, error) {
	rc, err := o.runnerFor(task.RunnerID)
	if err != nil {
		return nil, err
	}
	if err := o.takeParentCommits(ctx, task); err != nil {
		return nil, err
	}
	base, err := o.subtaskBase(ctx, task)
	if err != nil {
		return nil, err
	}
	var resp runnerapi.WorktreePrepareResponse
	if err := rc.callWithin(ctx, runnerGitTimeout, runnerapi.PathWorktreePrepare, runnerapi.WorktreePrepareRequest{
		Repo: task.RepoPath, TaskID: task.ID, Title: task.Title, From: base,
	}, &resp); err != nil {
		return nil, runnerGitError(err)
	}
	return &resp, nil
}

// removeRunnerWorktree removes a worktree on a runner (only a clean one
// unless forced); the branch is kept.
func (o *Orchestrator) removeRunnerWorktree(ctx context.Context, runnerID, repo, path string, force bool) (bool, error) {
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return false, err
	}
	var resp runnerapi.RemovedResponse
	if err := rc.callWithin(ctx, runnerGitTimeout, runnerapi.PathWorktreeRemove, runnerapi.WorktreeRemoveRequest{Repo: repo, Path: path, Force: force}, &resp); err != nil {
		return false, runnerGitError(err)
	}
	return resp.Removed, nil
}

// removeRunnerTaskWorktree removes the worktree a task recorded on its
// runner. worktree/remove takes only the worktrees the runner made; a task
// that continued an existing one may have worked in one elsewhere,
// which remove-checkout takes when the task's repository lists it. Any other
// task keeps the runner's refusal.
func (o *Orchestrator) removeRunnerTaskWorktree(ctx context.Context, task model.Task, path string, force bool) (bool, error) {
	removed, err := o.removeRunnerWorktree(ctx, task.RunnerID, task.RepoPath, path, force)
	if !hasStartTarget(task) || !runnerapi.IsCode(err, runnerapi.CodeOutsideWorkspace) {
		return removed, err
	}
	g, err := o.machineGit(task.RunnerID, "removing a worktree a task continued")
	if err != nil {
		return false, err
	}
	removed, err = g.RemoveCheckout(ctx, task.RepoPath, path, force)
	if runnerapi.IsCode(err, runnerapi.CodeOutsideWorkspace) || errors.Is(err, worktree.ErrNotRepository) {
		// Not listed, or no repository left to list it. With the folder gone
		// too there is nothing to remove, as on this server.
		if exists, existsErr := o.runnerPathExists(ctx, task.RunnerID, path); existsErr == nil && !exists {
			return false, nil
		}
	}
	return removed, err
}

// runnerDiff diffs a run's checkout on its runner.
func (o *Orchestrator) runnerDiff(ctx context.Context, task model.Task, req runnerapi.DiffRequest) (*model.DiffResult, error) {
	rc, err := o.runnerFor(task.RunnerID)
	if err != nil {
		return nil, err
	}
	if req.Summary && !rc.hello.Has(runnerapi.FeatureProjectGitRead) {
		return nil, &RunnerUnsupportedError{Message: "Update Delta Agent on the runner to read task diff summaries."}
	}
	req.Repo = task.RepoPath
	var diff model.DiffResult
	if err := rc.callWithin(ctx, runnerGitTimeout, runnerapi.PathDiff, req, &diff); err != nil {
		return nil, runnerGitError(err)
	}
	return &diff, nil
}
