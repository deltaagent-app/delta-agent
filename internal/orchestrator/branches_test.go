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
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

func createProjectTask(t *testing.T, st *store.Store, id, projectID, repo string, isolated bool) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: "work " + id, Prompt: "do " + id, RepoPath: repo, AgentKind: "claude",
		Status: model.TaskQueued, Worktree: isolated, ProjectID: projectID,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
}

func commitFile(t *testing.T, dir, name, body, msg string) string {
	t.Helper()
	writeTestFile(t, filepath.Join(dir, name), body)
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "commit", "-q", "-m", msg)
	return strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
}

func findBranch(report *model.BranchReport, name string) *model.GitBranch {
	for _, repo := range report.Repos {
		for i := range repo.Branches {
			if repo.Branches[i].Name == name {
				return &repo.Branches[i]
			}
		}
	}
	return nil
}

// A task in the shared checkout that ran on a feature branch can be merged
// into the default branch. The merge moves only the base ref: the checkout
// stays on the feature branch with its files untouched.
func TestSharedCheckoutTaskOnBranchMerges(t *testing.T) {
	repo := newGitRepo(t)
	gitRun(t, repo, "checkout", "-q", "-b", "feature")
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	createProjectTask(t, st, "tsk_feature", project.ID, repo, false)

	view, err := o.StartTask(ctx, "tsk_feature")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run == nil || view.Run.CheckoutBranch != "feature" {
		t.Fatalf("run = %+v, want checkout_branch feature", view.Run)
	}
	head := commitFile(t, repo, "feature.txt", "feature\n", "feature work")

	tb, err := o.TaskBranch(ctx, "tsk_feature")
	if err != nil {
		t.Fatalf("TaskBranch: %v", err)
	}
	if tb.Isolated || tb.Base != "main" || tb.Branch.Name != "feature" || tb.Branch.Ahead != 1 || tb.Branch.Merged {
		t.Fatalf("task branch = %+v", tb)
	}
	if tb.Branch.Checkout == nil || !tb.Branch.Checkout.Main {
		t.Fatalf("checkout = %+v, want the main checkout", tb.Branch.Checkout)
	}
	if tb.BaseCheckout != nil {
		t.Fatalf("base checkout = %+v, want none: main is checked out nowhere, so the merge moves only the ref", tb.BaseCheckout)
	}
	if len(tb.Branch.Tasks) != 1 || tb.Branch.Tasks[0].ID != "tsk_feature" || tb.Branch.Tasks[0].Isolated {
		t.Fatalf("tasks = %+v", tb.Branch.Tasks)
	}

	waitTaskStatus(t, st, "tsk_feature", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_feature")
	if _, err := o.MergeTask(ctx, "tsk_feature"); !errors.Is(err, ErrConflict) {
		t.Fatalf("MergeTask while running = %v, want ErrConflict", err)
	}
	if _, err := o.StopTask(ctx, "tsk_feature"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	o.branchRefreshWG.Wait()
	res, err := o.MergeTask(ctx, "tsk_feature")
	if err != nil {
		t.Fatalf("MergeTask: %v", err)
	}
	if res.Method != worktree.MergeRef || res.Branch != "feature" || res.BaseBranch != "main" || res.Commit == "" {
		t.Fatalf("merge = %+v", res)
	}
	gitRun(t, repo, "merge-base", "--is-ancestor", head, "main")
	if got := strings.TrimSpace(gitOutput(t, repo, "symbolic-ref", "--short", "HEAD")); got != "feature" {
		t.Fatalf("checkout moved to %q", got)
	}
	if got := gitOutput(t, repo, "status", "--porcelain"); got != "" {
		t.Fatalf("checkout dirty after a ref merge: %q", got)
	}
	if parents := strings.Fields(gitOutput(t, repo, "rev-list", "--parents", "-n", "1", "main")); len(parents) != 3 {
		t.Fatalf("main tip parents = %v, want a merge commit", parents)
	}
	if !hasEvent(t, st, "tsk_feature", "branch.merged") {
		t.Fatal("no branch.merged timeline row")
	}

	again, err := o.MergeTask(ctx, "tsk_feature")
	if err != nil || !again.AlreadyMerged || again.Method != worktree.MergeNone {
		t.Fatalf("second merge = %+v, %v; want already merged", again, err)
	}
	report, err := o.ProjectBranches(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectBranches: %v", err)
	}
	if len(report.Repos) != 1 || report.Repos[0].Base != "main" || report.Repos[0].Current != "feature" {
		t.Fatalf("repos = %+v", report.Repos)
	}
	b := findBranch(report, "feature")
	if b == nil || !b.Merged || b.Ahead != 0 || len(b.Tasks) != 1 || b.Tasks[0].ID != "tsk_feature" {
		t.Fatalf("feature branch = %+v", b)
	}
}

// A shared-checkout task that ran on the base branch has nothing to merge; a
// branch the agent switched to during its turn is picked up when it settles.
func TestSharedCheckoutTaskFollowsBranchSwitch(t *testing.T) {
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	createProjectTask(t, st, "tsk_switch", project.ID, repo, false)
	view, err := o.StartTask(ctx, "tsk_switch")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run.CheckoutBranch != "main" {
		t.Fatalf("checkout_branch = %q, want main", view.Run.CheckoutBranch)
	}
	if _, err := o.TaskBranch(ctx, "tsk_switch"); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("TaskBranch on the base = %v, want ErrNoBranch", err)
	}
	if _, err := o.MergeTask(ctx, "tsk_switch"); !errors.Is(err, ErrNoBranch) && !errors.Is(err, ErrConflict) {
		t.Fatalf("MergeTask on the base = %v", err)
	}

	// The next turn switches to a new branch and commits there; the branch
	// is read again when that turn settles.
	waitTaskStatus(t, st, "tsk_switch", model.TaskReview)
	o.branchRefreshWG.Wait()
	holdRunning(t, o, st, fake, "tsk_switch")
	gitRun(t, repo, "checkout", "-q", "-b", "fix")
	commitFile(t, repo, "fix.txt", "fix\n", "fix")
	settleReview(t, o, st, fake, "tsk_switch")
	o.branchRefreshWG.Wait()
	run, err := st.GetRun(ctx, view.Run.ID)
	if err != nil || run.CheckoutBranch != "fix" {
		t.Fatalf("run after switch = %+v, %v; want checkout_branch fix", run, err)
	}
	tb, err := o.TaskBranch(ctx, "tsk_switch")
	if err != nil || tb.Branch.Name != "fix" || tb.Branch.Ahead != 1 {
		t.Fatalf("TaskBranch after switch = %+v, %v", tb, err)
	}

	// Switching back to the base later (a human, after the task ended) does
	// not erase the recorded branch: only the end of a turn re-reads it.
	gitRun(t, repo, "checkout", "-q", "main")
	tb, err = o.TaskBranch(ctx, "tsk_switch")
	if err != nil || tb.BaseCheckout == nil || !tb.BaseCheckout.Main || tb.BaseCheckout.Path != tb.Repo {
		t.Fatalf("TaskBranch base checkout = %+v, %v; want the main checkout", tb, err)
	}
	res, err := o.MergeTask(ctx, "tsk_switch")
	if err != nil {
		t.Fatalf("MergeTask: %v", err)
	}
	if res.Branch != "fix" || res.Method != worktree.MergeInCheckout {
		t.Fatalf("merge = %+v, want fix merged in the main checkout", res)
	}
	if _, err := os.Stat(filepath.Join(repo, "fix.txt")); err != nil {
		t.Fatalf("fix.txt missing from main after merge: %v", err)
	}
}

// The branches view merges a worktree task's branch into the base checked out
// in the main checkout, refusing while the owning task still works on it.
func TestMergeBranchForWorktreeTask(t *testing.T) {
	repo := newGitRepo(t)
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
	createProjectTask(t, st, "tsk_wt", project.ID, repo, true)
	view, err := o.StartTask(ctx, "tsk_wt")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	branch := view.Run.Branch
	commitFile(t, view.Run.WorktreePath, "wt.txt", "wt\n", "worktree work")

	report, err := o.ProjectBranches(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectBranches: %v", err)
	}
	b := findBranch(report, branch)
	if b == nil || b.Merged || b.Ahead != 1 || b.Checkout == nil || b.Checkout.Main || !b.Checkout.Platform {
		t.Fatalf("branch %s = %+v", branch, b)
	}
	if len(b.Tasks) != 1 || b.Tasks[0].ID != "tsk_wt" || !b.Tasks[0].Isolated {
		t.Fatalf("tasks = %+v", b.Tasks)
	}

	in := BranchMergeInput{ProjectID: project.ID, Repo: repo, Branch: branch}
	waitTaskStatus(t, st, "tsk_wt", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_wt")
	if _, err := o.MergeBranch(ctx, in); !errors.Is(err, ErrConflict) {
		t.Fatalf("MergeBranch while the owner runs = %v, want ErrConflict", err)
	}
	if _, err := o.StopTask(ctx, "tsk_wt"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	res, err := o.MergeBranch(ctx, in)
	if err != nil {
		t.Fatalf("MergeBranch: %v", err)
	}
	if res.Method != worktree.MergeInCheckout || res.BaseBranch != "main" {
		t.Fatalf("merge = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(repo, "wt.txt")); err != nil {
		t.Fatalf("wt.txt missing from the main checkout: %v", err)
	}
	if !hasEvent(t, st, "tsk_wt", "branch.merged") {
		t.Fatal("no branch.merged timeline row on the owner")
	}

	// Remove the worktree and delete the merged branch in one go.
	clean, err := o.CleanupBranch(ctx, BranchCleanupInput{
		ProjectID: project.ID, Repo: repo, Branch: branch, RemoveWorktree: true, DeleteBranch: true,
	})
	if err != nil {
		t.Fatalf("CleanupBranch: %v", err)
	}
	if !clean.WorktreeRemoved || !clean.BranchDeleted || clean.DeletedHead == "" {
		t.Fatalf("cleanup = %+v", clean)
	}
	if _, err := os.Stat(view.Run.WorktreePath); err == nil {
		t.Fatal("worktree folder still exists")
	}
	if out := gitOutput(t, repo, "branch", "--list", branch); strings.TrimSpace(out) != "" {
		t.Fatalf("branch still listed: %q", out)
	}
	if !hasEvent(t, st, "tsk_wt", "worktree.removed") || !hasEvent(t, st, "tsk_wt", "branch.deleted") {
		t.Fatal("cleanup timeline rows missing")
	}
}

// Cleanup never deletes the base or a branch the main checkout has checked
// out, needs force for unmerged work, and changes nothing when refused.
func TestCleanupBranchRefusals(t *testing.T) {
	repo := newGitRepo(t)
	gitRun(t, repo, "checkout", "-q", "-b", "spike")
	spike := commitFile(t, repo, "spike.txt", "spike\n", "spike")
	gitRun(t, repo, "checkout", "-q", "-b", "current")
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	del := func(branch string, force bool) (*BranchCleanupResult, error) {
		return o.CleanupBranch(ctx, BranchCleanupInput{
			ProjectID: project.ID, Repo: repo, Branch: branch, DeleteBranch: true, Force: force,
		})
	}

	if _, err := o.CleanupBranch(ctx, BranchCleanupInput{ProjectID: project.ID, Repo: repo, Branch: "spike"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cleanup with nothing chosen = %v, want ErrInvalid", err)
	}
	if _, err := del("main", true); !errors.Is(err, worktree.ErrSameBranch) {
		t.Fatalf("deleting the base = %v, want ErrSameBranch", err)
	}
	if _, err := del("current", true); !errors.Is(err, worktree.ErrCheckedOut) {
		t.Fatalf("deleting the checked-out branch = %v, want ErrCheckedOut", err)
	}
	if _, err := o.CleanupBranch(ctx, BranchCleanupInput{
		ProjectID: project.ID, Repo: repo, Branch: "current", RemoveWorktree: true,
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("removing the main checkout = %v, want ErrConflict", err)
	}
	if _, err := del("spike", false); !errors.Is(err, worktree.ErrUnmerged) {
		t.Fatalf("deleting unmerged spike = %v, want ErrUnmerged", err)
	}
	if got := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "spike")); got != spike {
		t.Fatalf("spike moved to %s after a refused delete", got)
	}

	// A live task that owns the branch blocks cleanup, even with force.
	gitRun(t, repo, "checkout", "-q", "spike")
	createProjectTask(t, st, "tsk_spike", project.ID, repo, false)
	if _, err := o.StartTask(ctx, "tsk_spike"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_spike", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_spike")
	if _, err := del("spike", true); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "tsk_spike") {
		t.Fatalf("deleting a live task's branch = %v, want ErrConflict naming the task", err)
	}
	if _, err := o.StopTask(ctx, "tsk_spike"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	o.branchRefreshWG.Wait()
	gitRun(t, repo, "checkout", "-q", "current")
	res, err := del("spike", true)
	if err != nil {
		t.Fatalf("forced delete: %v", err)
	}
	if !res.BranchDeleted || res.DeletedHead != spike || res.WorktreeRemoved {
		t.Fatalf("cleanup = %+v", res)
	}
	if !hasEvent(t, st, "tsk_spike", "branch.deleted") {
		t.Fatal("no branch.deleted timeline row on the owner")
	}
}

// Branch actions are scoped to the project's repositories.
func TestBranchActionsRejectForeignRepo(t *testing.T) {
	repo := newGitRepo(t)
	other := newGitRepo(t)
	gitRun(t, other, "checkout", "-q", "-b", "elsewhere")
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	_, err = o.MergeBranch(ctx, BranchMergeInput{ProjectID: project.ID, Repo: other, Branch: "elsewhere"})
	if err == nil || errors.Is(err, ErrConflict) {
		t.Fatalf("merge in a foreign repo = %v, want a rejection", err)
	}
	_, err = o.CleanupBranch(ctx, BranchCleanupInput{ProjectID: project.ID, Repo: other, Branch: "elsewhere", DeleteBranch: true, Force: true})
	if err == nil {
		t.Fatal("cleanup in a foreign repo succeeded")
	}
	if got := strings.TrimSpace(gitOutput(t, other, "branch", "--list", "elsewhere")); got == "" {
		t.Fatal("foreign branch was deleted")
	}
}

// A branch squash-merged elsewhere (its commits never reached the base) is
// listed as merged by patch, and cleanup deletes it without force.
func TestSquashMergedBranchListsMergedAndDeletesWithoutForce(t *testing.T) {
	repo := newGitRepo(t)
	gitRun(t, repo, "checkout", "-q", "-b", "feature")
	commitFile(t, repo, "f1.txt", "one\n", "feature one")
	tip := commitFile(t, repo, "f2.txt", "two\n", "feature two")
	gitRun(t, repo, "checkout", "-q", "main")
	commitFile(t, repo, "other.txt", "main moves on\n", "unrelated")
	gitRun(t, repo, "merge", "--squash", "-q", "feature")
	gitRun(t, repo, "commit", "-q", "-m", "feature (#12)")
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	report, err := o.ProjectBranches(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectBranches: %v", err)
	}
	b := findBranch(report, "feature")
	if b == nil || !b.Merged || b.MergedBy != model.MergedByPatch || b.Ahead != 2 {
		t.Fatalf("feature = %+v; want merged by patch with 2 commits ahead", b)
	}

	res, err := o.CleanupBranch(ctx, BranchCleanupInput{
		ProjectID: project.ID, Repo: repo, Branch: "feature", DeleteBranch: true,
	})
	if err != nil {
		t.Fatalf("unforced cleanup of a squash-merged branch: %v", err)
	}
	if !res.BranchDeleted || res.DeletedHead != tip {
		t.Fatalf("cleanup = %+v; want feature deleted from %s", res, tip)
	}
}

// A subtask starts from, and merges into, the branch of the task that
// delegated it. That task's agent may be live, but not in the middle of a turn.
func TestSubtaskMergesIntoParentBranch(t *testing.T) {
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	o.wt = worktree.New(t.TempDir())
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	createProjectTask(t, st, "tsk_parent", project.ID, repo, true)
	parent, err := o.StartTask(ctx, "tsk_parent")
	if err != nil {
		t.Fatalf("StartTask parent: %v", err)
	}
	if parent.Run.BaseBranch != "main" {
		t.Fatalf("parent base = %q, want main", parent.Run.BaseBranch)
	}
	commitFile(t, parent.Run.WorktreePath, "parent.txt", "parent\n", "parent work")
	mainHead := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main"))

	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_child", Title: "part", Prompt: "do part", RepoPath: repo, AgentKind: "claude",
		Status: model.TaskQueued, Worktree: true, ProjectID: project.ID,
		ParentID: "tsk_parent", SubtaskKey: "part", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	child, err := o.StartTask(ctx, "tsk_child")
	if err != nil {
		t.Fatalf("StartTask child: %v", err)
	}
	if child.Run.BaseBranch != parent.Run.Branch {
		t.Fatalf("child base = %q, want %q", child.Run.BaseBranch, parent.Run.Branch)
	}
	if _, err := os.Stat(filepath.Join(child.Run.WorktreePath, "parent.txt")); err != nil {
		t.Fatalf("the child lacks its parent's commit: %v", err)
	}
	commitFile(t, child.Run.WorktreePath, "child.txt", "child\n", "child work")
	waitTaskStatus(t, st, "tsk_child", model.TaskReview)
	if _, err := o.StopTask(ctx, "tsk_child"); err != nil {
		t.Fatalf("StopTask child: %v", err)
	}

	holdRunning(t, o, st, fake, "tsk_parent")
	if _, err := o.MergeTask(ctx, "tsk_child"); !errors.Is(err, ErrConflict) {
		t.Fatalf("merge during the parent's turn = %v, want ErrConflict", err)
	}
	settleReview(t, o, st, fake, "tsk_parent")
	res, err := o.MergeTask(ctx, "tsk_child")
	if err != nil {
		t.Fatalf("MergeTask: %v", err)
	}
	if res.BaseBranch != parent.Run.Branch || res.Method != worktree.MergeInCheckout {
		t.Fatalf("merge = %+v, want into %s in its worktree", res, parent.Run.Branch)
	}
	if _, err := os.Stat(filepath.Join(parent.Run.WorktreePath, "child.txt")); err != nil {
		t.Fatalf("the parent's worktree lacks the merged work: %v", err)
	}
	if got := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main")); got != mainHead {
		t.Fatal("main moved when a subtask was merged")
	}
}

// A shared-checkout subtask merges into its parent's branch too, and has
// nothing to merge when it ran on that branch or on the default one.
func TestSharedCheckoutSubtaskBase(t *testing.T) {
	repo := newGitRepo(t)
	for _, b := range []string{"parent-work", "child-work"} {
		gitRun(t, repo, "branch", b)
	}
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()
	add := func(id, parentID, key, branch string) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "x", RepoPath: repo, AgentKind: "claude", Status: model.TaskDone,
			ParentID: parentID, SubtaskKey: key, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateRun(ctx, model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
			Status: model.RunEnded, CheckoutBranch: branch, StartedAt: now, LastActivityAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("tsk_shared_parent", "", "", "parent-work")
	add("tsk_shared_own", "tsk_shared_parent", "own", "child-work")
	add("tsk_shared_same", "tsk_shared_parent", "same", "parent-work")
	add("tsk_shared_main", "tsk_shared_parent", "main", "main")
	add("tsk_shared_followup", "tsk_shared_parent", "", "child-work")

	for id, want := range map[string]string{"tsk_shared_own": "parent-work", "tsk_shared_followup": "main"} {
		if tb, err := o.TaskBranch(ctx, id); err != nil || tb.Base != want {
			t.Fatalf("%s: branch = %+v, %v; want base %s", id, tb, err, want)
		}
	}
	for _, id := range []string{"tsk_shared_same", "tsk_shared_main"} {
		if _, err := o.TaskBranch(ctx, id); !errors.Is(err, ErrNoBranch) {
			t.Fatalf("%s: error = %v, want ErrNoBranch", id, err)
		}
	}
}

// Close waits for the branch read of a turn that just settled, so none runs
// git in the checkout or writes to the store after it.
func TestCloseWaitsForBranchRefresh(t *testing.T) {
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, nil)
	createSharedTask(t, st, "tsk_close", repo)
	if _, err := o.StartTask(context.Background(), "tsk_close"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_close", model.TaskReview)

	o.branchRefreshWG.Add(1) // a read still on its way
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		o.Close()
	}()
	select {
	case <-closed:
		t.Error("Close returned while a branch read was running")
	case <-time.After(300 * time.Millisecond):
	}
	o.branchRefreshWG.Done()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not return after the branch read ended")
	}
}
