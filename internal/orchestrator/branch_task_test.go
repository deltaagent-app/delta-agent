package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// A new task continues a branch an earlier task left unmerged: it is refused
// while that task is not done, then runs in the very same worktree, shows on
// the branch while queued, and refuses a second such task.
func TestTaskContinuesExistingWorktree(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	createProjectTask(t, st, "tsk_first", project.ID, repo, true)
	first, err := o.StartTask(ctx, "tsk_first")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	branch, path := first.Run.Branch, first.Run.WorktreePath
	commitFile(t, path, "first.txt", "first\n", "first work")
	waitTaskStatus(t, st, "tsk_first", model.TaskReview)

	in := CreateTaskInput{
		ProjectID: project.ID, RepoPath: repo, Prompt: "carry on", StartBranch: branch,
		Autostart: boolp(false),
	}
	if _, err := o.CreateTask(ctx, in); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "tsk_first") {
		t.Fatalf("create while the owner is in review = %v, want ErrConflict naming it", err)
	}
	if _, err := o.MarkDone(ctx, "tsk_first"); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	next, err := o.CreateTask(ctx, in)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if next.StartBranch != branch || next.StartWorktree != path || !next.Worktree {
		t.Fatalf("task = branch %q worktree %q isolated %v", next.StartBranch, next.StartWorktree, next.Worktree)
	}

	report, err := o.ProjectBranches(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectBranches: %v", err)
	}
	b := findBranch(report, branch)
	if b == nil || len(b.Tasks) != 2 || b.Tasks[0].ID != next.ID || b.Tasks[0].Status != model.TaskQueued {
		t.Fatalf("branch tasks = %+v", b)
	}
	if _, err := o.CreateTask(ctx, in); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), next.ID) {
		t.Fatalf("second create = %v, want ErrConflict naming the queued task", err)
	}

	started, err := o.StartTask(ctx, next.ID)
	if err != nil {
		t.Fatalf("StartTask continued: %v", err)
	}
	if started.Run.WorktreePath != path || started.Run.Branch != branch || started.Run.BaseBranch != "main" {
		t.Fatalf("run = path %q branch %q base %q", started.Run.WorktreePath, started.Run.Branch, started.Run.BaseBranch)
	}
	if want := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main")); started.Run.BaseCommit != want {
		t.Fatalf("base commit = %s, want the merge base %s", started.Run.BaseCommit, want)
	}
	if !hasEvent(t, st, next.ID, "worktree.continued") {
		t.Fatal("no worktree.continued timeline row")
	}
}

// A branch no worktree has checked out is checked out into the task's own
// worktree, without moving it; the main checkout's branch is refused.
func TestTaskContinuesBranchWithoutCheckout(t *testing.T) {
	repo := newGitRepo(t)
	gitRun(t, repo, "checkout", "-q", "-b", "spike")
	spike := commitFile(t, repo, "spike.txt", "spike\n", "spike")
	gitRun(t, repo, "checkout", "-q", "-b", "current")
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	base := CreateTaskInput{ProjectID: project.ID, RepoPath: repo, Prompt: "carry on", Autostart: boolp(false)}

	main := base
	main.StartBranch = "current"
	if _, err := o.CreateTask(ctx, main); !errors.Is(err, ErrConflict) {
		t.Fatalf("continuing the main checkout's branch = %v, want ErrConflict", err)
	}
	missing := base
	missing.StartBranch = "nope"
	if _, err := o.CreateTask(ctx, missing); !errors.Is(err, ErrInvalid) {
		t.Fatalf("continuing a missing branch = %v, want ErrInvalid", err)
	}

	in := base
	in.StartBranch = "spike"
	view, err := o.CreateTask(ctx, in)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if view.StartWorktree != "" {
		t.Fatalf("start worktree = %q, want none", view.StartWorktree)
	}
	started, err := o.StartTask(ctx, view.ID)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if started.Run.Branch != "spike" || started.Run.WorktreePath != filepath.Join(root, view.ID) {
		t.Fatalf("run = branch %q path %q", started.Run.Branch, started.Run.WorktreePath)
	}
	if got := strings.TrimSpace(gitOutput(t, started.Run.WorktreePath, "rev-parse", "HEAD")); got != spike {
		t.Fatalf("worktree HEAD = %s, want spike %s", got, spike)
	}
	if got := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main")); started.Run.BaseCommit != got {
		t.Fatalf("base commit = %s, want main %s", started.Run.BaseCommit, got)
	}
	waitTaskStatus(t, st, view.ID, model.TaskReview)
}

// Without worktrees a task cannot continue a branch.
func TestTaskContinuesBranchNeedsWorktrees(t *testing.T) {
	repo := newGitRepo(t)
	gitRun(t, repo, "branch", "spike")
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	_, err = o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, RepoPath: repo, Prompt: "carry on", StartBranch: "spike", Autostart: boolp(false),
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("create = %v, want ErrInvalid", err)
	}
}
