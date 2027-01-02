package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// A done task's worktree shared with a task that continued it and is running:
// clean up refuses it with or without force and leaves the folder alone. A
// live task on another machine at the same path does not hold it.
func TestCleanupTaskRefusesAnotherLiveTaskInWorktree(t *testing.T) {
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	const branch = "feature/shared"
	path := filepath.Join(t.TempDir(), "shared")
	gitRun(t, repo, "worktree", "add", "-q", "-b", branch, path)
	now := time.Now().UTC()
	addTask := func(id string, status model.TaskStatus, runnerID string, runStatus model.RunStatus) model.Run {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, ProjectID: project.ID, Title: id, Prompt: "go on", RepoPath: repo,
			AgentKind: "claude", Status: status, Worktree: true, RunnerID: runnerID,
			StartBranch: branch, StartWorktree: path, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
		run := model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
			Status: runStatus, RunnerID: runnerID, WorktreePath: path, Branch: branch,
			BaseBranch: "main", StartedAt: now, LastActivityAt: now,
		}
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatalf("CreateRun(%s): %v", id, err)
		}
		return run
	}
	done := addTask("tsk_done", model.TaskDone, "", model.RunEnded)
	addTask("tsk_live", model.TaskRunning, "", model.RunRunning)

	for _, force := range []bool{false, true} {
		if _, err := o.CleanupTask(ctx, done.TaskID, force); !errors.Is(err, ErrConflict) ||
			!strings.Contains(err.Error(), "live task") {
			t.Fatalf("CleanupTask(force %v) = %v, want live-task conflict", force, err)
		}
	}
	if !worktreeExists(path) {
		t.Fatal("refused cleanup removed the shared worktree")
	}
	if eventTypes(t, st, done.TaskID)["worktree.removed"] != 0 {
		t.Fatal("refused cleanup recorded worktree.removed")
	}

	// Once that run has ended, a live task on another machine with the same
	// path does not hold this machine's cleanup.
	live, err := st.GetRun(ctx, "run_tsk_live")
	if err != nil {
		t.Fatal(err)
	}
	live.Status = model.RunEnded
	if err := st.UpdateRun(ctx, *live); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTaskStatus(ctx, "tsk_live", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	addTask("tsk_elsewhere", model.TaskRunning, "runner_elsewhere", model.RunRunning)
	res, err := o.CleanupTask(ctx, done.TaskID, false)
	if err != nil || res == nil || !res.Removed {
		t.Fatalf("CleanupTask = %+v, %v; want removed", res, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists: %v", err)
	}
}

// A queued task created to continue a worktree holds it against cleanup of
// the done task that left it, with or without force; stopping the queued task
// releases it.
func TestCleanupTaskHoldsWorktreeForQueuedContinuation(t *testing.T) {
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
	if first.Run == nil || first.Run.WorktreePath == "" {
		t.Fatalf("started run has no worktree: %+v", first.Run)
	}
	branch, path := first.Run.Branch, first.Run.WorktreePath
	waitTaskStatus(t, st, "tsk_first", model.TaskReview)
	if _, err := o.MarkDone(ctx, "tsk_first"); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}

	next, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, RepoPath: repo, Prompt: "carry on", StartBranch: branch,
		Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask continuation: %v", err)
	}
	if next.Status != model.TaskQueued || next.StartWorktree != path {
		t.Fatalf("continuation = status %s worktree %q, want queued at %s", next.Status, next.StartWorktree, path)
	}
	for _, force := range []bool{false, true} {
		if _, err := o.CleanupTask(ctx, "tsk_first", force); !errors.Is(err, ErrConflict) ||
			!strings.Contains(err.Error(), next.ID) || !strings.Contains(err.Error(), "continue") {
			t.Fatalf("CleanupTask(force %v) = %v, want conflict naming %s", force, err, next.ID)
		}
		if !worktreeExists(path) {
			t.Fatalf("refused cleanup(force %v) removed the worktree", force)
		}
	}
	if _, err := o.StopTask(ctx, next.ID); err != nil {
		t.Fatalf("StopTask continuation: %v", err)
	}
	res, err := o.CleanupTask(ctx, "tsk_first", false)
	if err != nil || res == nil || !res.Removed {
		t.Fatalf("CleanupTask after stopping continuation = %+v, %v; want removed", res, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists: %v", err)
	}
}
