package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// An active task working in the project's work tree blocks a branch switch. A
// task isolated in a worktree of its own does not, and neither does one whose
// turn settled (review).
func TestSwitchProjectBranchWaitsForActiveTasks(t *testing.T) {
	repo := newGitRepo(t)
	gitRun(t, repo, "branch", "feature")
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	createProjectTask(t, st, "tsk_iso", project.ID, repo, true)
	createProjectTask(t, st, "tsk_shared", project.ID, repo, false)
	iso, err := o.StartTask(ctx, "tsk_iso")
	if err != nil {
		t.Fatalf("StartTask iso: %v", err)
	}
	if _, err := o.StartTask(ctx, "tsk_shared"); err != nil {
		t.Fatalf("StartTask shared: %v", err)
	}
	waitTaskStatus(t, st, "tsk_iso", model.TaskReview)
	waitTaskStatus(t, st, "tsk_shared", model.TaskReview)
	o.branchRefreshWG.Wait()

	// Only the isolated task works: the project's work tree is free.
	holdRunning(t, o, st, fake, "tsk_iso")
	state, err := o.ProjectCheckout(ctx, project.ID)
	if err != nil {
		t.Fatalf("ProjectCheckout: %v", err)
	}
	if !state.Git || state.Branch != "main" || len(state.Busy) != 0 {
		t.Fatalf("checkout = %+v; want main with nothing busy", state)
	}
	held := ""
	for _, b := range state.Branches {
		if b.Name == iso.Run.Branch {
			held = b.CheckedOutAt
		}
	}
	if held == "" || !worktree.Within(held, iso.Run.WorktreePath) {
		t.Fatalf("branches = %+v; want %s checked out at %s", state.Branches, iso.Run.Branch, iso.Run.WorktreePath)
	}
	if _, err := o.SwitchProjectBranch(ctx, project.ID, iso.Run.Branch); !errors.Is(err, worktree.ErrCheckedOut) {
		t.Fatalf("switching to the isolated task's branch = %v; want ErrCheckedOut", err)
	}
	if _, err := o.SwitchProjectBranch(ctx, project.ID, " "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("switching to no branch = %v; want ErrInvalid", err)
	}

	// The shared-checkout task works: the switch is refused and nothing moves.
	holdRunning(t, o, st, fake, "tsk_shared")
	if state, err = o.ProjectCheckout(ctx, project.ID); err != nil {
		t.Fatalf("ProjectCheckout: %v", err)
	}
	if len(state.Busy) != 1 || state.Busy[0].ID != "tsk_shared" || state.Busy[0].Status != model.TaskRunning || state.Busy[0].Isolated {
		t.Fatalf("busy = %+v; want only tsk_shared, running", state.Busy)
	}
	if _, err := o.SwitchProjectBranch(ctx, project.ID, "feature"); !errors.Is(err, ErrCheckoutBusy) || !strings.Contains(err.Error(), "tsk_shared") {
		t.Fatalf("switch while tsk_shared runs = %v; want ErrCheckoutBusy naming it", err)
	}
	if got := strings.TrimSpace(gitOutput(t, repo, "symbolic-ref", "--short", "HEAD")); got != "main" {
		t.Fatalf("HEAD moved to %q after a refused switch", got)
	}

	// Its turn settles: the switch goes through and reports the new state.
	settleReview(t, o, st, fake, "tsk_shared")
	o.branchRefreshWG.Wait()
	if state, err = o.SwitchProjectBranch(ctx, project.ID, "feature"); err != nil {
		t.Fatalf("SwitchProjectBranch after the turn settled: %v", err)
	}
	if state.Branch != "feature" || len(state.Busy) != 0 {
		t.Fatalf("after the switch = %+v; want feature with nothing busy", state)
	}
	if got := strings.TrimSpace(gitOutput(t, repo, "symbolic-ref", "--short", "HEAD")); got != "feature" {
		t.Fatalf("HEAD = %q; want feature", got)
	}
}

// A project folder outside git reports git false and cannot switch.
func TestProjectCheckoutOutsideGit(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Loose"), Path: strp(t.TempDir())})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	state, err := o.ProjectCheckout(ctx, project.ID)
	if err != nil || state.Git || state.Busy == nil || state.Branches == nil {
		t.Fatalf("ProjectCheckout = %+v, %v; want git false with empty lists", state, err)
	}
	if _, err := o.SwitchProjectBranch(ctx, project.ID, "main"); !errors.Is(err, worktree.ErrNotRepository) {
		t.Fatalf("SwitchProjectBranch outside git = %v; want ErrNotRepository", err)
	}
	if _, err := o.ProjectCheckout(ctx, "prj_nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown project = %v; want ErrNotFound", err)
	}
}

// A shared-checkout start that lands while a branch switch runs waits for the
// switch before its agent starts; a worktree start does not wait.
func TestSharedStartWaitsForBranchSwitch(t *testing.T) {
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
	createProjectTask(t, st, "tsk_wt_start", project.ID, repo, true)
	createProjectTask(t, st, "tsk_shared_start", project.ID, repo, false)

	o.switchMu.Lock() // a switch in flight
	if _, err := o.StartTask(ctx, "tsk_wt_start"); err != nil {
		o.switchMu.Unlock()
		t.Fatalf("worktree StartTask during a switch: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := o.StartTask(ctx, "tsk_shared_start")
		done <- err
	}()
	waitTaskStatus(t, st, "tsk_shared_start", model.TaskStarting)
	select {
	case err := <-done:
		o.switchMu.Unlock()
		t.Fatalf("shared StartTask returned during a switch: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	o.switchMu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("shared StartTask after the switch: %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("shared StartTask still waiting after the switch ended")
	}
}
