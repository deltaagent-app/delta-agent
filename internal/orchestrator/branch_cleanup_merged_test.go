package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// The bulk cleanup removes merged work whose tasks are finished and leaves
// alone, with a reason, a merged branch a task in review still has, unmerged
// work, the main checkout's branch and a worktree Delta Agent did not create.
func TestCleanupMergedBranches(t *testing.T) {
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

	start := func(id string) (branch, path string) {
		t.Helper()
		createProjectTask(t, st, id, project.ID, repo, true)
		view, err := o.StartTask(ctx, id)
		if err != nil {
			t.Fatalf("StartTask %s: %v", id, err)
		}
		commitFile(t, view.Run.WorktreePath, id+".txt", id+"\n", "work of "+id)
		waitTaskStatus(t, st, id, model.TaskReview)
		gitRun(t, repo, "merge", "-q", "--no-ff", "-m", "merge "+id, view.Run.Branch)
		return view.Run.Branch, view.Run.WorktreePath
	}
	doneBranch, donePath := start("tsk_done")
	reviewBranch, reviewPath := start("tsk_review")
	if _, err := o.MarkDone(ctx, "tsk_done"); err != nil {
		t.Fatalf("MarkDone: %v", err)
	}
	o.branchRefreshWG.Wait()

	gitRun(t, repo, "branch", "old")
	gitRun(t, repo, "checkout", "-q", "-b", "spike")
	commitFile(t, repo, "spike.txt", "spike\n", "spike")
	gitRun(t, repo, "checkout", "-q", "-b", "current", "main")
	mine := filepath.Join(t.TempDir(), "mine")
	gitRun(t, repo, "worktree", "add", "-q", "-b", "mine", mine, "main")
	detached := filepath.Join(root, "detached")
	gitRun(t, repo, "worktree", "add", "-q", "--detach", detached, "main")

	foreign := newGitRepo(t)
	gitRun(t, foreign, "branch", "elsewhere")

	res, err := o.CleanupMergedBranches(ctx, BranchCleanupMergedInput{
		ProjectID: project.ID,
		Items: []BranchCleanupItem{
			{Repo: repo, Branch: doneBranch},
			{Repo: repo, Branch: reviewBranch},
			{Repo: repo, Branch: "old"},
			{Repo: repo, Branch: "old"},
			{Repo: repo, Branch: "spike"},
			{Repo: repo, Branch: "current"},
			{Repo: repo, Branch: "mine"},
			{Repo: repo, Worktree: detached},
			{Repo: repo, Branch: "gone"},
			{Repo: foreign, Branch: "elsewhere"},
		},
	})
	if err != nil {
		t.Fatalf("CleanupMergedBranches: %v", err)
	}
	if res.Cleaned != 3 || res.Skipped != 6 || len(res.Items) != 9 {
		t.Fatalf("result = %d cleaned, %d skipped, %d items; want 3, 6, 9 (the duplicate dropped): %+v",
			res.Cleaned, res.Skipped, len(res.Items), res.Items)
	}
	want := []struct {
		cleaned          bool
		worktree, branch bool
		reason           string
	}{
		{cleaned: true, worktree: true, branch: true},
		{reason: "in review"},
		{cleaned: true, branch: true},
		{reason: "not on main"},
		{reason: "main checkout"},
		{reason: "Delta Agent did not create"},
		{cleaned: true, worktree: true},
		{reason: "no longer exists"},
		{reason: "not a repository of this project"},
	}
	for i, w := range want {
		got := res.Items[i]
		if got.Cleaned != w.cleaned || got.WorktreeRemoved != w.worktree || got.BranchDeleted != w.branch ||
			!strings.Contains(got.Reason, w.reason) || (w.cleaned && got.Reason != "") {
			t.Errorf("item %d (%s%s) = %+v; want cleaned=%v worktree=%v branch=%v reason containing %q",
				i, got.Branch, got.Worktree, got, w.cleaned, w.worktree, w.branch, w.reason)
		}
	}

	for _, gone := range []string{donePath, detached} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("worktree %s still exists (%v)", gone, err)
		}
	}
	for _, kept := range []string{reviewPath, mine} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("worktree %s was removed: %v", kept, err)
		}
	}
	for _, name := range []string{doneBranch, "old"} {
		if out := strings.TrimSpace(gitOutput(t, repo, "branch", "--list", name)); out != "" {
			t.Errorf("branch %s still listed: %q", name, out)
		}
	}
	for _, name := range []string{reviewBranch, "spike", "current", "mine"} {
		if out := strings.TrimSpace(gitOutput(t, repo, "branch", "--list", name)); out == "" {
			t.Errorf("branch %s was deleted", name)
		}
	}
	if out := strings.TrimSpace(gitOutput(t, foreign, "branch", "--list", "elsewhere")); out == "" {
		t.Error("the foreign repository's branch was deleted")
	}
	if !hasEvent(t, st, "tsk_done", "worktree.removed") || !hasEvent(t, st, "tsk_done", "branch.deleted") {
		t.Error("cleanup timeline rows missing on the done task")
	}
	if hasEvent(t, st, "tsk_review", "worktree.removed") || hasEvent(t, st, "tsk_review", "branch.deleted") {
		t.Error("the task in review got a cleanup timeline row")
	}

	if _, err := o.CleanupMergedBranches(ctx, BranchCleanupMergedInput{ProjectID: project.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cleanup with no items = %v, want ErrInvalid", err)
	}
}

// Every task that worked on a branch must be finished, and no run anywhere
// may still work on it.
func TestMergedCleanupBlock(t *testing.T) {
	merged := func(tasks ...model.TaskStatus) *model.GitBranch {
		b := &model.GitBranch{Name: "feature", Merged: true}
		for i, s := range tasks {
			b.Tasks = append(b.Tasks, model.BranchTask{ID: "tsk_" + string(rune('a'+i)), Title: "work", Status: s})
		}
		return b
	}
	withCheckout := func(b *model.GitBranch, c model.BranchCheckout) *model.GitBranch {
		b.Checkout = &c
		return b
	}
	cases := []struct {
		name   string
		branch *model.GitBranch
		live   string
		want   string
	}{
		{"merged, no task", merged(), "", ""},
		{"finished tasks", merged(model.TaskDone, model.TaskFailed, model.TaskStopped), "", ""},
		{"a task in review", merged(model.TaskDone, model.TaskReview), "", "in review"},
		{"a waiting task", merged(model.TaskWaiting), "", "background work"},
		{"a queued task", merged(model.TaskQueued), "", "queued"},
		{"a running task", merged(model.TaskRunning), "", "running"},
		{"a task needing input", merged(model.TaskNeedsInput), "", "waiting for input"},
		{"a live run elsewhere", merged(model.TaskDone), "tsk_other", "tsk_other still has a live run"},
		{"unmerged", &model.GitBranch{Name: "feature", Ahead: 2}, "", "2 commit(s)"},
		{"main checkout", withCheckout(merged(), model.BranchCheckout{Main: true}), "", "main checkout"},
		{"dirty", withCheckout(merged(), model.BranchCheckout{Platform: true, Dirty: true}), "", "uncommitted"},
		{"own worktree", withCheckout(merged(), model.BranchCheckout{Path: "/src/mine"}), "", "did not create"},
		{"locked", withCheckout(merged(), model.BranchCheckout{Platform: true, Locked: true}), "", "locked"},
		{"missing folder", withCheckout(merged(), model.BranchCheckout{Missing: true, Locked: true}), "", ""},
		{"platform worktree", withCheckout(merged(), model.BranchCheckout{Platform: true}), "", ""},
	}
	for _, c := range cases {
		got := mergedCleanupBlock(c.branch, "main", c.live)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: block = %q, want %q", c.name, got, c.want)
		}
	}
}
