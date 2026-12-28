//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

// startAttemptFor stores the first run of task as a start would, owned by a
// start attempt prepareWorktree can write through.
func startAttemptFor(t *testing.T, o *Orchestrator, task model.Task) (*startAttempt, model.Run) {
	t.Helper()
	att := &startAttempt{cancel: func() {}}
	o.mu.Lock()
	o.starting[task.ID] = att
	o.mu.Unlock()
	t.Cleanup(func() {
		o.mu.Lock()
		delete(o.starting, task.ID)
		o.mu.Unlock()
	})
	run := o.newStartRun(task, 1, nil, nil, time.Now().UTC())
	if err := o.startCreateRun(context.Background(), task, att, &run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	return att, run
}

// A task on a runner continues one of the runner's branches: a
// branch no worktree has checked out is checked out into the task's own
// worktree there, a branch with a worktree reuses it, and the branch lists
// the task, and refuses a second one, before it starts. A pool and a
// runner of an older build are refused, at creation and at the start.
func TestRunnerTaskContinuesBranch(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	main := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main"))
	gitRun(t, repo, "checkout", "-q", "-b", "spike")
	spike := commitFile(t, repo, "spike.txt", "spike\n", "spike")
	gitRun(t, repo, "checkout", "-q", "main")
	shared := filepath.Join(t.TempDir(), "shared")
	gitRun(t, repo, "worktree", "add", "-q", "-b", "feature/shared", shared)
	commitFile(t, shared, "shared.txt", "shared\n", "shared work")
	// The project's folder is the runner's checkout: this server has no
	// repository there.
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}

	// A branch no worktree has: the task's own worktree on the runner.
	in := CreateTaskInput{
		ProjectID: project.ID, RepoPath: repo, RunnerID: strp(runnerID), Prompt: "carry on",
		StartBranch: "spike", Autostart: boolp(false),
	}
	view, err := o.CreateTask(ctx, in)
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if view.RunnerID != runnerID || view.RepoPath != repo || view.StartBranch != "spike" || view.StartWorktree != "" || !view.Worktree {
		t.Fatalf("task = runner %q repo %q branch %q worktree %q isolated %v",
			view.RunnerID, view.RepoPath, view.StartBranch, view.StartWorktree, view.Worktree)
	}
	report, err := o.ProjectBranches(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectBranches: %v", err)
	}
	if b := findBranch(report, "spike"); b == nil || len(b.Tasks) != 1 || b.Tasks[0].ID != view.ID {
		t.Fatalf("spike = %+v, want the queued task on it", b)
	}
	if _, err := o.CreateTask(ctx, in); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), view.ID) {
		t.Fatalf("second create = %v, want ErrConflict naming the queued task", err)
	}
	task, err := st.GetTask(ctx, view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.refuseRunnerStart(ctx, *task); err != nil {
		t.Fatalf("refuseRunnerStart: %v", err)
	}
	att, run := startAttemptFor(t, o, *task)
	if err := o.prepareWorktree(ctx, task, &run, att); err != nil {
		t.Fatalf("prepareWorktree: %v", err)
	}
	dataDir := o.runnerConn(runnerID).hello.DataDir
	if !worktree.Within(filepath.Join(dataDir, "worktrees"), run.WorktreePath) {
		t.Fatalf("worktree %s is not under the runner's data dir %s", run.WorktreePath, dataDir)
	}
	if run.Branch != "spike" || run.BaseBranch != "main" || run.BaseCommit != main {
		t.Fatalf("run = branch %q base %q at %s, want spike on main at %s", run.Branch, run.BaseBranch, run.BaseCommit, main)
	}
	if got := strings.TrimSpace(gitOutput(t, run.WorktreePath, "rev-parse", "HEAD")); got != spike {
		t.Fatalf("worktree HEAD = %s, want spike %s", got, spike)
	}
	stored, err := st.LatestRun(ctx, view.ID)
	if err != nil || stored == nil || stored.WorktreePath != run.WorktreePath || stored.RunnerID != runnerID {
		t.Fatalf("stored run = %+v, %v", stored, err)
	}
	if ev := runnerEvent(t, o, view.ID, "worktree.continued"); ev == nil || ev["reused"] != false || ev["runner"] != runnerID {
		t.Fatalf("worktree.continued = %v", ev)
	}

	// A branch a worktree has checked out: the task works in it.
	reuse := in
	reuse.StartBranch = "feature/shared"
	view, err = o.CreateTask(ctx, reuse)
	if err != nil {
		t.Fatalf("CreateTask on the worktree's branch: %v", err)
	}
	if !sameDir(view.StartWorktree, shared) {
		t.Fatalf("start worktree = %q, want %s", view.StartWorktree, shared)
	}
	if task, err = st.GetTask(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	att, run = startAttemptFor(t, o, *task)
	if err := o.prepareWorktree(ctx, task, &run, att); err != nil {
		t.Fatalf("prepareWorktree reusing: %v", err)
	}
	if !sameDir(run.WorktreePath, shared) || run.Branch != "feature/shared" || run.BaseBranch != "main" || run.BaseCommit != main {
		t.Fatalf("run = %q on %q base %q at %s", run.WorktreePath, run.Branch, run.BaseBranch, run.BaseCommit)
	}
	if ev := runnerEvent(t, o, view.ID, "worktree.continued"); ev == nil || ev["reused"] != true {
		t.Fatalf("worktree.continued = %v", ev)
	}

	// A branch of this server's repository by the same path is not the
	// runner's: without runner_id the project's runner is the machine, and
	// a missing branch there is refused.
	missing := in
	missing.StartBranch = "nope"
	if _, err := o.CreateTask(ctx, missing); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a branch the runner lacks = %v, want ErrInvalid", err)
	}

	// A pool is several machines: refused.
	pool := in
	pool.RunnerID, pool.RunnerPool = nil, boolp(true)
	if _, err := o.CreateTask(ctx, pool); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "runner_id") {
		t.Fatalf("a start target on a pool = %v, want ErrInvalid asking for runner_id", err)
	}

	// A runner of an older build cannot make the checkout: refused when
	// the task is created, and at the start of one that has no checkout.
	oldID, _ := connectTestRunner(t, o, "old", func(h *tunnel.Hello) {
		kept := h.Features[:0]
		for _, f := range h.Features {
			if f != runnerapi.FeatureStartTarget {
				kept = append(kept, f)
			}
		}
		h.Features = kept
	})
	old := in
	old.RunnerID = strp(oldID)
	var unsupported *RunnerUnsupportedError
	if _, err := o.CreateTask(ctx, old); !errors.As(err, &unsupported) || !strings.Contains(err.Error(), "update Delta Agent") {
		t.Fatalf("an older runner = %v, want runner_unsupported saying to update it", err)
	}
	stale := model.Task{ID: "tsk_stale", RunnerID: oldID, AgentKind: "claude", StartBranch: "spike"}
	if err := o.refuseRunnerStart(ctx, stale); !errors.As(err, &unsupported) {
		t.Fatalf("refuseRunnerStart on an older runner = %v, want runner_unsupported", err)
	}
}

// Clean up of a runner task that continued a worktree outside the runner's
// worktree folder removes it as this server would: only a clean one
// unless forced, the branch kept, a missing folder's registration cleared and
// nothing to do once it is gone. A task without a start target keeps the
// runner's refusal, and the main checkout and a folder the repository does
// not list are never removed.
func TestRunnerCleanupOfContinuedWorktree(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	// ended stores a task in review whose ended run worked in path.
	ended := func(id, branch, startWorktree, path string) {
		t.Helper()
		now := time.Now().UTC()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, ProjectID: project.ID, Title: id, Prompt: "go on", RepoPath: repo, AgentKind: "claude",
			Status: model.TaskReview, Worktree: true, StartBranch: branch, StartWorktree: startWorktree,
			RunnerID: runnerID, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.CreateRun(ctx, model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "runner:" + runnerID, AgentKind: "claude",
			Status: model.RunEnded, RunnerID: runnerID, WorktreePath: path, Branch: branch, BaseBranch: "main",
			StartedAt: now, LastActivityAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	addWorktree := func(args ...string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "elsewhere")
		gitRun(t, repo, append([]string{"worktree", "add", "-q", path}, args...)...)
		return path
	}
	listed := func(path string) bool {
		t.Helper()
		return strings.Contains(gitOutput(t, repo, "worktree", "list", "--porcelain"), "worktree "+path+"\n")
	}
	cleanup := func(id string, force, want bool) {
		t.Helper()
		res, err := o.CleanupTask(ctx, id, force)
		if err != nil || res.Removed != want {
			t.Fatalf("CleanupTask(%s, force %v) = %+v, %v; want removed %v", id, force, res, err, want)
		}
	}
	gone := func(path string) {
		t.Helper()
		if _, err := os.Stat(path); !os.IsNotExist(err) || listed(path) {
			t.Fatalf("worktree %s: stat %v, listed %v; want it gone", path, err, listed(path))
		}
	}

	// On a branch: refused while dirty, removed by force, then nothing left.
	shared := addWorktree("-b", "feature/shared")
	ended("tsk_shared", "feature/shared", shared, shared)
	writeTestFile(t, filepath.Join(shared, "scratch.txt"), "left over\n")
	if _, err := o.CleanupTask(ctx, "tsk_shared", false); !errors.Is(err, worktree.ErrDirty) || !strings.Contains(err.Error(), "force:true") {
		t.Fatalf("CleanupTask(dirty) = %v, want worktree.ErrDirty naming force", err)
	}
	if !listed(shared) {
		t.Fatal("a refused cleanup removed the worktree")
	}
	cleanup("tsk_shared", true, true)
	gone(shared)
	if ev := runnerEvent(t, o, "tsk_shared", "worktree.removed"); ev == nil || ev["path"] != shared {
		t.Fatalf("worktree.removed = %v", ev)
	}
	if out := gitOutput(t, repo, "branch", "--list", "feature/shared"); !strings.Contains(out, "feature/shared") {
		t.Fatal("the branch was deleted")
	}
	cleanup("tsk_shared", false, false)

	// A clean detached worktree needs no force.
	detached := addWorktree("--detach")
	ended("tsk_detached", "", detached, detached)
	cleanup("tsk_detached", false, true)
	gone(detached)

	// The folder was deleted by hand: git's registration goes.
	missing := addWorktree("-b", "feature/missing")
	ended("tsk_missing", "feature/missing", missing, missing)
	if err := os.RemoveAll(missing); err != nil {
		t.Fatal(err)
	}
	cleanup("tsk_missing", false, true)
	gone(missing)

	// Only a task with a start target gets past the runner's guard.
	plain := addWorktree("-b", "feature/plain")
	ended("tsk_plain", "", "", plain)
	if _, err := o.CleanupTask(ctx, "tsk_plain", true); !runnerapi.IsCode(err, runnerapi.CodeOutsideWorkspace) {
		t.Fatalf("CleanupTask without a start target = %v, want outside_workspace", err)
	}
	if !listed(plain) {
		t.Fatal("a worktree of a task without a start target was removed")
	}

	// Never the main checkout, and never a folder that is no worktree.
	ended("tsk_main", "main", repo, repo)
	if _, err := o.CleanupTask(ctx, "tsk_main", true); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "main checkout") {
		t.Fatalf("CleanupTask(main checkout) = %v, want its refusal", err)
	}
	stray := t.TempDir()
	ended("tsk_stray", "feature/stray", stray, stray)
	if _, err := o.CleanupTask(ctx, "tsk_stray", true); !runnerapi.IsCode(err, runnerapi.CodeOutsideWorkspace) {
		t.Fatalf("CleanupTask(stray folder) = %v, want outside_workspace", err)
	}
	for _, dir := range []string{repo, stray} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("%s was touched: %v", dir, err)
		}
	}

	// The repository is gone with the worktree: nothing to remove.
	orphan := addWorktree("-b", "feature/orphan")
	ended("tsk_orphan", "feature/orphan", orphan, orphan)
	for _, dir := range []string{orphan, repo} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
	}
	cleanup("tsk_orphan", false, false)
}

// Clean up of a runner task's worktree refuses while another task on the
// runner has a live run in it (or is queued to continue it), with or without
// force; a live task on this server at the same path does not hold it.
func TestRunnerCleanupRefusesWorktreeInUse(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rbusyw", repo)
	if err := st.SetTaskStatus(ctx, "tsk_rbusyw", model.TaskDone, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	add := func(id string, status model.TaskStatus, startBranch, startWorktree string, runStatus model.RunStatus) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, ProjectID: project.ID, Title: id, Prompt: "go on", RepoPath: repo,
			AgentKind: "claude", Status: status, Worktree: true, RunnerID: runnerID,
			StartBranch: startBranch, StartWorktree: startWorktree, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatalf("CreateTask(%s): %v", id, err)
		}
		if runStatus == "" {
			return
		}
		if err := st.CreateRun(ctx, model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "runner:" + runnerID,
			AgentKind: "claude", Status: runStatus, RunnerID: runnerID, WorktreePath: run.WorktreePath,
			Branch: run.Branch, BaseBranch: run.BaseBranch, StartedAt: now, LastActivityAt: now,
		}); err != nil {
			t.Fatalf("CreateRun(%s): %v", id, err)
		}
	}
	add("tsk_rcont", model.TaskRunning, run.Branch, run.WorktreePath, model.RunRunning)
	for _, force := range []bool{false, true} {
		if _, err := o.CleanupTask(ctx, "tsk_rbusyw", force); !errors.Is(err, ErrConflict) ||
			!strings.Contains(err.Error(), "live task") {
			t.Fatalf("CleanupTask(force %v) = %v, want live-task conflict", force, err)
		}
	}
	if _, err := os.Stat(run.WorktreePath); err != nil {
		t.Fatalf("refused cleanup removed the worktree: %v", err)
	}

	// End the runner task's run; a queued task on the runner continuing the
	// worktree holds it too.
	cont, err := st.GetRun(ctx, "run_tsk_rcont")
	if err != nil {
		t.Fatal(err)
	}
	cont.Status = model.RunEnded
	if err := st.UpdateRun(ctx, *cont); err != nil {
		t.Fatal(err)
	}
	if err := st.SetTaskStatus(ctx, "tsk_rcont", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	add("tsk_rnext", model.TaskQueued, run.Branch, run.WorktreePath, "")
	if _, err := o.CleanupTask(ctx, "tsk_rbusyw", true); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "tsk_rnext") || !strings.Contains(err.Error(), "continue") {
		t.Fatalf("CleanupTask with queued continuation = %v, want conflict naming tsk_rnext", err)
	}

	// Stop the continuations. A live task on this server at the same path is
	// another machine and does not hold the runner's cleanup.
	if err := st.SetTaskStatus(ctx, "tsk_rnext", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	liveTask(t, o, project.ID, "", "tsk_rlocal_same", run.WorktreePath)
	res, err := o.CleanupTask(ctx, "tsk_rbusyw", false)
	if err != nil || res == nil || !res.Removed {
		t.Fatalf("CleanupTask = %+v, %v; want removed", res, err)
	}
	if _, err := os.Stat(run.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree still exists: %v", err)
	}
}

// A task that continues a branch and has no checkout of it moves without
// one: the new machine continues the branch by its name at the start, and
// a runner there must be able to. A detached worktree is a folder of its
// machine and does not move.
func TestMoveStartTargetWithoutCheckout(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	oldID, _ := connectTestRunner(t, o, "old", func(h *tunnel.Hello) {
		kept := h.Features[:0]
		for _, f := range h.Features {
			if f != runnerapi.FeatureStartTarget {
				kept = append(kept, f)
			}
		}
		h.Features = kept
	})
	repo := newGitRepo(t)
	gitRun(t, repo, "branch", "spike")
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	unstarted := func(id, branch, worktreePath, runner string) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, ProjectID: project.ID, Title: "Continue", Prompt: "go on", RepoPath: repo,
			AgentKind: "claude", Status: model.TaskStopped, Worktree: true, StartBranch: branch,
			StartWorktree: worktreePath, RunnerID: runner, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	unstarted("tsk_detached", "", filepath.Join(t.TempDir(), "detached"), runnerID)
	_, err = o.moveTask(ctx, "tsk_detached", MoveTaskInput{RepoPath: t.TempDir()})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "detached") || !strings.Contains(err.Error(), "box") {
		t.Fatalf("moving a detached worktree's task = %v, want ErrConflict naming it and its runner", err)
	}

	unstarted("tsk_branch", "spike", "", runnerID)
	if _, err := o.moveTask(ctx, "tsk_branch", MoveTaskInput{RunnerID: oldID, RepoPath: repo}); err == nil ||
		!strings.Contains(err.Error(), "update Delta Agent") {
		t.Fatalf("moving to an older runner = %v, want runner_unsupported saying to update it", err)
	}
	here := newGitRepo(t)
	if _, err := o.moveTask(ctx, "tsk_branch", MoveTaskInput{RepoPath: here}); err != nil {
		t.Fatalf("moving a branch's task to this server: %v", err)
	}
	moved, err := st.GetTask(ctx, "tsk_branch")
	if err != nil {
		t.Fatal(err)
	}
	if moved.RunnerID != "" || moved.RepoPath != here || moved.StartBranch != "spike" {
		t.Fatalf("moved task = runner %q repo %q branch %q", moved.RunnerID, moved.RepoPath, moved.StartBranch)
	}
}
