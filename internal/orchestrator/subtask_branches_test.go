//go:build unix

package orchestrator

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// see reports whether the agent's git knows name.
func (a taskAgent) see(t *testing.T, name string) bool {
	t.Helper()
	return strings.Contains("\n"+a.git(t, "for-each-ref", "--format=%(refname:lstrip=2)")+"\n", "\n"+name+"\n")
}

// startSubtask starts a subtask of parent in a worktree of its own and
// returns its agent and branch.
func startSubtask(t *testing.T, l sandboxLaunch, parent, key string) (taskAgent, string) {
	t.Helper()
	ctx, id := context.Background(), "tsk_"+key
	if err := l.st.CreateTask(ctx, model.Task{ID: id, ProjectID: l.task.ProjectID, Title: key, Prompt: "do", RepoPath: l.repo,
		AgentKind: "claude", Status: model.TaskQueued, PermissionMode: model.PermissionSandbox, Worktree: true,
		ParentID: parent, SubtaskKey: key}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.o.StartTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	run, err := l.st.LatestRun(ctx, id)
	if err != nil || run.WorktreePath == "" {
		t.Fatalf("run = %+v, %v", run, err)
	}
	t.Cleanup(func() {
		_ = l.o.transition(id, model.TaskStopped, model.RunEnded, "")
		l.o.branchRefreshWG.Wait()
	})
	return taskAgent{l.dataDir, id, l.repo, run.WorktreePath}, run.Branch
}

// An agent that delegated work finds its subtasks' branches by name when their
// outcome reaches it, and can merge them; what it does to those names stays in
// its folder.
func TestParentSeesItsSubtasksBranches(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionSandbox, func(c *config.Config) {
		c.Git.WorktreeRoot = filepath.Join(c.Storage.DataDir, "worktrees")
	})
	if l.task.Status == model.TaskFailed {
		t.Fatal(l.task.Error)
	}
	ctx := context.Background()
	parent := taskAgent{l.dataDir, l.task.ID, l.repo, l.repo}
	waitTaskStatus(t, l.st, l.task.ID, model.TaskReview)
	one, oneBranch := startSubtask(t, l, l.task.ID, "one")
	two, twoBranch := startSubtask(t, l, l.task.ID, "two")
	// A subtask of this subtask is not the parent's.
	deeper, deeperBranch := startSubtask(t, l, "tsk_one", "deeper")
	first, second := one.commit(t, "one.txt", "one"), two.commit(t, "two.txt", "two")
	deeper.commit(t, "deeper.txt", "deeper")

	send := func(ids ...string) string {
		t.Helper()
		if _, err := l.o.SendHandback(ctx, l.task.ID, HandbackInput{SubtaskIDs: ids, Resend: true}); err != nil {
			t.Fatal(err)
		}
		waitTaskStatus(t, l.st, l.task.ID, model.TaskReview)
		l.o.branchRefreshWG.Wait()
		prompts := l.fake.promptsCopy()
		return prompts[len(prompts)-1]
	}
	for _, id := range []string{"tsk_one", "tsk_two", "tsk_deeper"} {
		waitTaskStatus(t, l.st, id, model.TaskReview)
	}
	said := send("tsk_one", "tsk_two")
	for branch, commit := range map[string]string{oneBranch: first, twoBranch: second} {
		if got := parent.git(t, "rev-parse", branch); got != commit {
			t.Errorf("%s = %s, want %s", branch, got, commit)
		}
		if want := "`" + branch + "` is in your Git folder, at " + shortCommit(commit); !strings.Contains(said, want) {
			t.Errorf("the outcome lacks %q:\n%s", want, said)
		}
	}
	if got := parent.git(t, "diff", "--name-only", oneBranch); got != "one.txt" {
		t.Errorf("git diff %s = %q", oneBranch, got)
	}
	if parent.see(t, deeperBranch) || strings.Contains(said, deeperBranch) || one.see(t, twoBranch) {
		t.Error("an agent sees a branch that is not of its own subtask")
	}

	// The subtask goes on; moving its name does not reach the repository.
	first = one.commit(t, "one.txt", "one again")
	parent.git(t, "update-ref", "refs/remotes/"+oneBranch, "HEAD")
	parent.git(t, "branch", "-f", twoBranch, "HEAD")
	settle(t, l.o, l.task.ID, model.TaskRunning)
	settle(t, l.o, l.task.ID, model.TaskReview)
	if got := repoGit(t, l.repo, "rev-parse", twoBranch); got != second {
		t.Errorf("the repository's %s moved to %s", twoBranch, got)
	}
	parent.git(t, "branch", "-D", twoBranch)
	send("tsk_one")
	if got := parent.git(t, "rev-parse", oneBranch); got != first || repoGit(t, l.repo, "rev-parse", oneBranch) != first {
		t.Errorf("after the second outcome %s = %s, want %s", oneBranch, got, first)
	}

	// The merge comes in like any commit of the agent.
	parent.git(t, "merge", "-q", oneBranch)
	parent.git(t, "merge", "-q", "--no-edit", twoBranch)
	merge := parent.git(t, "rev-parse", "HEAD")
	settle(t, l.o, l.task.ID, model.TaskRunning)
	settle(t, l.o, l.task.ID, model.TaskReview)
	if got := repoGit(t, l.repo, "rev-parse", "main"); got != merge {
		t.Errorf("main = %s, want the merge %s", got, merge)
	}
	if n := countTaskEvents(t, l.o, l.task.ID, eventCommitsAside); n != 0 {
		t.Errorf("%d commits were kept apart", n)
	}

	// A rewritten subtask is said to wait; a deleted branch goes.
	one.commit(t, "one.txt", "amended", "--amend")
	settle(t, l.o, "tsk_one", model.TaskReview)
	if said = send("tsk_one"); !strings.Contains(said, "waits for the human") {
		t.Errorf("the outcome does not say that a commit waits:\n%s", said)
	}
	settle(t, l.o, "tsk_two", model.TaskStopped)
	if _, err := l.o.CleanupTask(ctx, "tsk_two", true); err != nil {
		t.Fatal(err)
	}
	gitRun(t, l.repo, "branch", "-D", twoBranch)
	l.o.offerCommits(ctx, l.task.ID)
	if parent.see(t, twoBranch) || !parent.see(t, oneBranch) {
		t.Errorf("the agent sees %q", parent.git(t, "for-each-ref"))
	}

	// A new start has them from the beginning.
	if _, err := l.o.StopTask(ctx, l.task.ID); err != nil {
		t.Fatal(err)
	}
	l.o.branchRefreshWG.Wait()
	l.o.releaseTaskGit(ctx, l.task.ID, "", false)
	if _, err := l.o.RetryTask(ctx, l.task.ID); err != nil {
		t.Fatal(err)
	}
	if !parent.see(t, oneBranch) {
		t.Error("a new folder lacks the subtask's branch")
	}
}

// Which branches a folder is offered, and what its agent is told of the rest.
func TestSubtaskBranchesLeftOut(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionSandbox, nil)
	ctx := context.Background()
	other, err := l.st.CreateProject(ctx, model.Project{Name: "Other", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	add := func(key string, change func(*model.Task, *model.Run)) model.Task {
		t.Helper()
		task := model.Task{ID: "tsk_" + key, ProjectID: l.task.ProjectID, Title: key, Prompt: "do", RepoPath: l.repo,
			AgentKind: "claude", Status: model.TaskReview, Worktree: true, ParentID: l.task.ID, SubtaskKey: key}
		run := model.Run{ID: "run_" + key, TaskID: task.ID, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
			Status: model.RunEnded, WorktreePath: "/gone", Branch: "b-" + key, BaseBranch: "main"}
		if change != nil {
			change(&task, &run)
		}
		if err := l.st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		if err := l.st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		gitRun(t, l.repo, "branch", "b-"+key)
		return task
	}
	runner, err := l.o.CreateRunner(ctx, RunnerInput{Name: strp("far")})
	if err != nil {
		t.Fatal(err)
	}
	away := add("away", func(task *model.Task, run *model.Run) {
		task.RunnerID, run.RunnerID = runner.Runner.ID, runner.Runner.ID
	})
	add("foreign", func(task *model.Task, _ *model.Run) { task.ProjectID = other.ID })
	add("followup", func(task *model.Task, _ *model.Run) { task.SubtaskKey = "" })
	shared := add("shared", func(_ *model.Task, run *model.Run) {
		run.WorktreePath, run.Branch, run.CheckoutBranch = "", "", "b-shared"
	})
	old := add("old", func(task *model.Task, _ *model.Run) { task.Status = model.TaskDone })
	var last model.Task
	for i := range gitguard.MaxSubtaskBranches {
		last = add(fmt.Sprintf("n%02d", i), nil)
	}
	l.o.offerCommits(ctx, l.task.ID)
	parent := taskAgent{l.dataDir, l.task.ID, l.repo, l.repo}
	if !parent.see(t, "b-n00") || !parent.see(t, "b-"+last.SubtaskKey) {
		t.Errorf("the agent sees %q", parent.git(t, "for-each-ref"))
	}
	for _, key := range []string{"away", "foreign", "followup", "shared", "old"} {
		if parent.see(t, "b-"+key) {
			t.Errorf("the agent sees the branch of %q", key)
		}
	}
	text, _ := l.o.composeHandback(ctx, []model.Task{last, away, shared, old})
	for _, want := range []string{
		"`b-" + last.SubtaskKey + "` is in your Git folder, at ",
		"`b-away` is on another machine, so your Git folder does not have it.",
		"`b-old` is not in your Git folder, which has the branches of at most 32 subtasks. Use its last commit instead: " + repoGit(t, l.repo, "rev-parse", "b-old") + ".",
		"It lacks those of: old.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the outcome lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "b-shared") || strings.Contains(text, "foreign") {
		t.Errorf("the outcome names a branch that is not a subtask's own:\n%s", text)
	}
}

// On a runner the names come the same way, and an older runner goes without.
func TestSubtaskBranchesOnARunner(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("old=%v", old), func(t *testing.T) {
			o, _, _ := newPhase3Test(t, containerConfig(t, t.TempDir()))
			id, _ := connectTestRunnerWith(t, o, "box", testRunnerOptions{hello: func(h *tunnel.Hello) {
				if old {
					h.Features = slices.DeleteFunc(slices.Clone(h.Features), func(f string) bool { return f == runnerapi.FeatureGitSubtasks })
				}
			}})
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
			run.ID, run.Attempt = run.ID+"_2", 2
			if err := o.st.CreateRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			if err := o.st.CreateTask(ctx, model.Task{ID: "tsk_sub", ProjectID: project.ID, Title: "sub", Prompt: "do", RepoPath: repo,
				AgentKind: "claude", Status: model.TaskReview, Worktree: true, RunnerID: id, ParentID: "tsk_far", SubtaskKey: "sub"}); err != nil {
				t.Fatal(err)
			}
			if err := o.st.CreateRun(ctx, model.Run{ID: "run_sub", TaskID: "tsk_sub", Attempt: 1, HerdrSession: "runner:" + id, AgentKind: "claude",
				Status: model.RunEnded, RunnerID: id, WorktreePath: "/gone", Branch: "sub", BaseBranch: run.Branch}); err != nil {
				t.Fatal(err)
			}
			gitRun(t, repo, "branch", "sub", run.Branch)
			dataDir := o.runnerConn(id).hello.DataDir
			store, err := gitguard.Open(filepath.Join(dataDir, gitguard.Folder))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.TaskRepo(ctx, gitguard.TaskSpec{Key: "tsk_far", Dir: run.WorktreePath, Target: "main"}); err != nil {
				t.Fatal(err)
			}
			a := taskAgent{dataDir, "tsk_far", repo, run.WorktreePath}
			one := a.commit(t, "new.txt", "one")
			o.offerCommits(ctx, "tsk_far")
			if a.see(t, "sub") == old || repoGit(t, repo, "rev-parse", run.Branch) != one {
				t.Errorf("the agent sees %q", a.git(t, "for-each-ref"))
			}
			sub, err := o.st.GetTask(ctx, "tsk_sub")
			if err != nil {
				t.Fatal(err)
			}
			want := "`sub` is in your Git folder"
			if old {
				want = "`sub` is not in your Git folder, because the runner has an older version"
			}
			if text, _ := o.composeHandback(ctx, []model.Task{*sub}); !strings.Contains(text, want) {
				t.Errorf("the outcome lacks %q:\n%s", want, text)
			}
		})
	}
}
