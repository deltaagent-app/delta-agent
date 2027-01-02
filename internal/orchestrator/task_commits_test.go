//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// taskAgent is the agent of a task with a Git folder of its own. Its git runs
// without a container, on that folder and the workspace dir of repo.
type taskAgent struct{ dataDir, task, repo, dir string }

func (a taskAgent) folder() string {
	return filepath.Join(a.dataDir, gitguard.TasksFolder, a.task, "git")
}

func (a taskAgent) git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = a.dir
	cmd.Env = append(os.Environ(), "GIT_DIR="+a.folder(), "GIT_WORK_TREE="+a.dir,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+filepath.Join(a.repo, ".git", "objects"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("agent: git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit writes name and commits it, with further arguments for git commit.
func (a taskAgent) commit(t *testing.T, name, text string, args ...string) string {
	t.Helper()
	if a.dir == "" {
		t.Fatal("the task has no work folder: did it start?")
	}
	if err := os.WriteFile(filepath.Join(a.dir, name), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	a.git(t, "add", name)
	a.git(t, append([]string{"commit", "-q", "-m", text}, args...)...)
	return a.git(t, "rev-parse", "HEAD")
}

// repoGit is what git answers in the repository itself.
func repoGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return strings.TrimSpace(gitOutput(t, dir, args...))
}

func settle(t *testing.T, o *Orchestrator, id string, status model.TaskStatus) {
	t.Helper()
	run := model.RunRunning
	if status.Terminal() {
		run = model.RunEnded
	}
	if err := o.transition(id, status, run, ""); err != nil {
		t.Fatal(err)
	}
	o.branchRefreshWG.Wait()
}

// firstTurn waits until the launch has settled, which the idle fake agent does
// at once, and then starts a turn: else that settle can end the turn of the
// test before it committed anything.
func firstTurn(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	waitUntil(t, "the launch did not settle", func() bool { return countTaskEvents(t, o, id, "turn.settled") > 0 })
	o.branchRefreshWG.Wait()
	settle(t, o, id, model.TaskRunning)
}

func countTaskEvents(t *testing.T, o *Orchestrator, id, kind string) int {
	t.Helper()
	events, err := o.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Type == kind {
			n++
		}
	}
	return n
}

// In a plain project folder, the agent's commits are on the branch after each
// turn; those of a rewritten branch are kept apart, said once, and hold back
// whatever would act on the branch until a person decided.
func TestCommitsOfASandboxedTask(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionAsk, nil)
	if l.task.Status == model.TaskFailed {
		t.Fatal(l.task.Error)
	}
	ctx := context.Background()
	a := taskAgent{l.dataDir, l.task.ID, l.repo, l.repo}
	if strings.Contains(l.wrapper, "source="+filepath.Join(l.repo, ".git")+",") || !strings.Contains(l.wrapper, "source="+a.folder()+",target="+filepath.Join(l.repo, ".git")) {
		t.Errorf("the repository's Git folder is mounted, or the task's is not:\n%s", l.wrapper)
	}
	firstTurn(t, l.o, l.task.ID)
	one := a.commit(t, "new.txt", "one")
	if repoGit(t, l.repo, "rev-parse", "HEAD") == one {
		t.Fatal("the agent wrote in the repository")
	}
	settle(t, l.o, l.task.ID, model.TaskReview)
	if got := repoGit(t, l.repo, "rev-parse", "HEAD"); got != one {
		t.Errorf("after the turn HEAD = %s, want %s", got, one)
	}
	if out := repoGit(t, l.repo, "status", "--short", "-uno"); out != "" {
		t.Errorf("status = %q", out)
	}
	if diff, err := l.o.TaskDiff(ctx, l.task.ID); err != nil || !strings.Contains(diff.Patch, "new.txt") {
		t.Errorf("the review lacks the commit: %+v, %v", diff, err)
	}
	if n := countTaskEvents(t, l.o, l.task.ID, eventCommitsTaken); n != 1 {
		t.Errorf("%d %s events", n, eventCommitsTaken)
	}

	// The next turn rewrites it.
	settle(t, l.o, l.task.ID, model.TaskRunning)
	two := a.commit(t, "new.txt", "two", "--amend")
	settle(t, l.o, l.task.ID, model.TaskReview)
	if got := repoGit(t, l.repo, "rev-parse", "HEAD"); got != one {
		t.Errorf("the branch moved to %s", got)
	}
	ref := "refs/delta-agent/kept/" + l.task.ID + "/" + two[:12]
	if got := repoGit(t, l.repo, "rev-parse", ref); got != two {
		t.Errorf("kept = %q", got)
	}
	msgs, _, err := l.st.ListMessages(ctx, l.run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	said := 0
	for _, m := range msgs {
		if strings.Contains(m.Content, ref) {
			said++
		}
	}
	if _, err := l.o.TaskDiff(ctx, l.task.ID); err != nil {
		t.Error(err)
	}
	if said != 1 || countTaskEvents(t, l.o, l.task.ID, eventCommitsAside) != 1 {
		t.Errorf("said %d times in %+v", said, msgs)
	}
	if _, err := l.o.MergeTask(ctx, l.task.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), ref) {
		t.Errorf("merge = %v", err)
	}
	if _, err := l.o.MarkDoneWithOptions(ctx, l.task.ID, MarkDoneOptions{expect: model.TaskReview}); !errors.Is(err, ErrConflict) {
		t.Errorf("Delta Agent's own completion = %v", err)
	}
	// A person takes it over and commits; the agent gets both.
	gitRun(t, l.repo, "reset", "-q", ref)
	gitRun(t, l.repo, "commit", "-q", "--allow-empty", "-m", "person")
	l.o.offerCommits(ctx, l.task.ID)
	if got, want := a.git(t, "rev-parse", "HEAD"), repoGit(t, l.repo, "rev-parse", "HEAD"); got != want {
		t.Errorf("the agent has %s, want %s", got, want)
	}

	// Done takes what came last and leaves nothing but the commits.
	three := a.commit(t, "new.txt", "three")
	if _, err := l.o.MarkDone(ctx, l.task.ID); err != nil {
		t.Fatal(err)
	}
	if got := repoGit(t, l.repo, "rev-parse", "HEAD"); got != three {
		t.Errorf("after done HEAD = %s, want %s", got, three)
	}
	if l.o.guard.HasTask(l.task.ID) || repoGit(t, l.repo, "for-each-ref", "refs/delta-agent") != "" {
		t.Error("the Git folder or its refs are left")
	}
}

// A worktree: stopped in the middle of a turn, retried, then cleaned up.
func TestCommitsOfASandboxedWorktree(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionSandbox, func(c *config.Config) {
		c.Git.WorktreeRoot = filepath.Join(c.Storage.DataDir, "worktrees")
	})
	ctx := context.Background()
	project := l.task.ProjectID
	const id = "tsk_tree"
	if err := l.st.CreateTask(ctx, model.Task{ID: id, ProjectID: project, Title: "tree", Prompt: "do", RepoPath: l.repo,
		AgentKind: "claude", Status: model.TaskQueued, PermissionMode: model.PermissionSandbox, Worktree: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.o.StartTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	run, err := l.st.LatestRun(ctx, id)
	if err != nil || run.WorktreePath == "" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	a := taskAgent{l.dataDir, id, l.repo, run.WorktreePath}
	if got := a.git(t, "for-each-ref", "--format=%(refname:short)"); got != run.Branch+"\nmain" && got != "main\n"+run.Branch {
		t.Errorf("the agent sees %q", got)
	}
	one := a.commit(t, "new.txt", "one")
	if _, err := l.o.StopTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	l.o.branchRefreshWG.Wait()
	if got := repoGit(t, l.repo, "rev-parse", run.Branch); got != one {
		t.Errorf("after the stop %s = %s, want %s", run.Branch, got, one)
	}
	// What the container still wrote after that is there for the next look.
	two := a.commit(t, "new.txt", "two")
	l.o.sweepTaskGits(ctx)
	if got := repoGit(t, l.repo, "rev-parse", run.Branch); got != two {
		t.Errorf("after the sweep %s = %s, want %s", run.Branch, got, two)
	}
	three := a.commit(t, "new.txt", "three")
	if _, err := l.o.CleanupTask(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if got := repoGit(t, l.repo, "rev-parse", run.Branch); got != three || l.o.guard.HasTask(id) {
		t.Errorf("after the cleanup %s = %s, want %s; folder left: %v", run.Branch, got, three, l.o.guard.HasTask(id))
	}
}

// A task that starts again after the project's switch went off works in the
// repository itself.
func TestTaskGitFolderGoesWithTheSwitch(t *testing.T) { switchOffAndRetry(t, nil) }

func switchOffAndRetry(t *testing.T, mutate func(*config.Config)) {
	t.Helper()
	l := launchInProject(t, true, "claude", model.PermissionAsk, mutate)
	if l.task.Status == model.TaskFailed {
		t.Fatal(l.task.Error)
	}
	ctx := context.Background()
	a := taskAgent{l.dataDir, l.task.ID, l.repo, l.repo}
	one := a.commit(t, "new.txt", "one")
	if _, err := l.o.StopTask(ctx, l.task.ID); err != nil {
		t.Fatal(err)
	}
	l.o.branchRefreshWG.Wait()
	if _, err := l.o.SetProjectSandbox(ctx, l.task.ProjectID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := l.o.RetryTask(ctx, l.task.ID); err != nil {
		t.Fatal(err)
	}
	if l.o.guard.HasTask(l.task.ID) || repoGit(t, l.repo, "rev-parse", "HEAD") != one {
		t.Error("the folder is left, or its commit is not in the repository")
	}
}

// The folder of a task that is gone is swept, and its commits come in.
func TestTaskGitFolderGoesWithTheTask(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionAsk, nil)
	ctx := context.Background()
	if _, err := l.o.guard.TaskRepo(ctx, gitguard.TaskSpec{Key: "tsk_gone", Dir: l.repo}); err != nil {
		t.Fatal(err)
	}
	gone := taskAgent{l.dataDir, "tsk_gone", l.repo, l.repo}
	two := gone.commit(t, "new.txt", "two")
	l.o.sweepTaskGits(ctx)
	if l.o.guard.HasTask("tsk_gone") || repoGit(t, l.repo, "rev-parse", "HEAD") != two {
		t.Error("the folder of a task that is gone stays, or its commit was lost")
	}
}

// A task's commits on a runner go the same way, through the runner.
func TestCommitsOfASandboxedTaskOnARunner(t *testing.T) {
	o, _, _ := newPhase3Test(t, containerConfig(t, t.TempDir()))
	id, disconnect := connectTestRunnerWith(t, o, "box", testRunnerOptions{})
	repo := newGitRepo(t)
	ctx := context.Background()
	project, err := o.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, id, "tsk_far", repo)
	if run.Sandbox, err = sandboxRecipe(model.PermissionAsk, sandboxValues{}, sandboxTask{AgentKind: "claude"}); err != nil {
		t.Fatal(err)
	}
	// A run keeps the recipe it was made with, so this is another attempt.
	run.ID, run.Attempt = run.ID+"_2", 2
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	store, err := gitguard.Open(filepath.Join(o.runnerConn(id).hello.DataDir, gitguard.Folder))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TaskRepo(ctx, gitguard.TaskSpec{Key: "tsk_far", Dir: run.WorktreePath, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	a := taskAgent{o.runnerConn(id).hello.DataDir, "tsk_far", repo, run.WorktreePath}
	one := a.commit(t, "new.txt", "one")
	if _, err := o.TaskDiff(ctx, "tsk_far"); err != nil {
		t.Fatal(err)
	}
	if got := repoGit(t, repo, "rev-parse", run.Branch); got != one {
		t.Errorf("%s = %s, want %s", run.Branch, got, one)
	}
	a.commit(t, "new.txt", "two", "--amend")
	if _, err := o.MergeTask(ctx, "tsk_far"); !errors.Is(err, ErrConflict) {
		t.Errorf("merge = %v", err)
	}
	out, err := o.gitTask(ctx, id, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskList})
	if err != nil || len(out.Tasks) != 1 {
		t.Errorf("list = %+v, %v", out, err)
	}
	o.releaseTaskGit(ctx, "tsk_far", id, false)
	if store.HasTask("tsk_far") {
		t.Error("the folder stays")
	}

	// With the runner away nothing acts on commits nobody can see, and the
	// folder stays.
	if _, err := store.TaskRepo(ctx, gitguard.TaskSpec{Key: "tsk_far", Dir: run.WorktreePath, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	task, err := o.st.GetTask(ctx, "tsk_far")
	if err != nil {
		t.Fatal(err)
	}
	disconnect()
	var away *RunnerOfflineError
	if err := o.settledCommits(ctx, *task); !errors.As(err, &away) {
		t.Errorf("with the runner away = %v", err)
	}
	if n := countTaskEvents(t, o, "tsk_far", eventCommitsFailed); n != 0 {
		t.Error("a runner that is away is told as a failure of the commits")
	}
	o.releaseTaskGit(ctx, "tsk_far", id, false)
	if !store.HasTask("tsk_far") {
		t.Error("the folder is gone")
	}
}
