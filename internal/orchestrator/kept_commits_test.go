//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// oneKept is the one commit that is kept apart of a task.
func oneKept(t *testing.T, o *Orchestrator, id string) (*KeptCommits, gitguard.KeptCommit) {
	t.Helper()
	kept, err := o.KeptCommits(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept.Commits) != 1 {
		t.Fatalf("kept = %+v", kept)
	}
	return kept, kept.Commits[0]
}

// A person uses a rewritten commit, and later drops one: what was held back
// works again, and the agent goes on from the branch.
func TestSettleKeptCommit(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionAsk, nil)
	if l.task.Status == model.TaskFailed {
		t.Fatal(l.task.Error)
	}
	ctx, id := context.Background(), l.task.ID
	a := taskAgent{l.dataDir, id, l.repo, l.repo}
	firstTurn(t, l.o, id)
	one := a.commit(t, "new.txt", "one")
	settle(t, l.o, id, model.TaskReview)
	if kept, err := l.o.KeptCommits(ctx, id); err != nil || len(kept.Commits) != 0 || kept.Commits == nil {
		t.Errorf("kept = %+v, %v", kept, err)
	}
	settle(t, l.o, id, model.TaskRunning)
	two := a.commit(t, "new.txt", "two", "--amend")
	settle(t, l.o, id, model.TaskReview)

	view, err := l.o.GetTask(ctx, id)
	if err != nil || !view.KeptCommits {
		t.Fatalf("the task does not say that a commit is kept: %v", err)
	}
	kept, c := oneKept(t, l.o, id)
	if c.Commit != two || !c.Waiting || c.LoseCount != 1 || c.Loses[0].ID != one || kept.Tip != one || kept.Dir != "" || kept.Busy {
		t.Errorf("kept = %+v", kept)
	}
	if kept.Refused == KeptProtected {
		t.Fatalf("%s is protected by default, so this tests nothing", kept.Branch)
	}
	diff, err := l.o.KeptCommitDiff(ctx, id, two, kept.Tip)
	if err != nil || diff.Mode != model.DiffModeCommits || len(diff.Files) != 1 || !strings.Contains(diff.Patch, "+two") || !strings.Contains(diff.Patch, "-one") || diff.WorktreePath != "" {
		t.Errorf("diff = %+v, %v", diff, err)
	}
	if _, err := l.o.KeptCommitDiff(ctx, id, two, two); !errors.Is(err, ErrKeptCommitChanged) {
		t.Errorf("a diff against another commit = %v", err)
	}

	in := KeptCommitInput{Action: KeptUse, Branch: kept.Branch, Tip: kept.Tip}
	if _, err := l.o.SettleKeptCommit(ctx, Caller{Agent: true, TaskID: id}, id, two, in); !errors.Is(err, ErrHumanGate) {
		t.Errorf("an agent = %v", err)
	}
	if _, err := l.o.SettleKeptCommit(ctx, Caller{}, id, two, KeptCommitInput{Action: "merge", Branch: kept.Branch, Tip: kept.Tip}); !errors.Is(err, ErrInvalid) {
		t.Errorf("another action = %v", err)
	}
	settle(t, l.o, id, model.TaskRunning)
	if kept, _ := oneKept(t, l.o, id); !kept.Busy {
		t.Error("the agent is at work, and it does not say so")
	}
	if _, err := l.o.SettleKeptCommit(ctx, Caller{}, id, two, in); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "at work") {
		t.Errorf("while the agent is at work = %v", err)
	}
	settle(t, l.o, id, model.TaskReview)
	stale := in
	stale.Tip = two
	if _, err := l.o.SettleKeptCommit(ctx, Caller{}, id, two, stale); !errors.Is(err, ErrKeptCommitChanged) {
		t.Errorf("on another tip = %v", err)
	}

	view, err = l.o.SettleKeptCommit(ctx, Caller{}, id, two, in)
	if err != nil || view.KeptCommits {
		t.Fatalf("used = %+v, %v", view, err)
	}
	if got := repoGit(t, l.repo, "rev-parse", "HEAD"); got != two {
		t.Errorf("HEAD = %s, want %s", got, two)
	}
	if err := l.o.settledCommits(ctx, view.Task); err != nil {
		t.Errorf("still held back: %v", err)
	}
	if n := countTaskEvents(t, l.o, id, eventKeptUsed); n != 1 {
		t.Errorf("%d %s events", n, eventKeptUsed)
	}
	if _, err := l.o.SettleKeptCommit(ctx, Caller{}, id, two, in); !errors.Is(err, ErrKeptCommitChanged) {
		t.Errorf("a second person = %v", err)
	}

	// The next turn goes on from it; the one after rewrites again.
	l.o.offerCommits(ctx, id)
	settle(t, l.o, id, model.TaskRunning)
	three := a.commit(t, "three.txt", "three")
	settle(t, l.o, id, model.TaskReview)
	if got := repoGit(t, l.repo, "rev-parse", "HEAD"); got != three {
		t.Errorf("after the next turn HEAD = %s, want %s", got, three)
	}
	settle(t, l.o, id, model.TaskRunning)
	four := a.commit(t, "three.txt", "four", "--amend")
	settle(t, l.o, id, model.TaskReview)
	kept, _ = oneKept(t, l.o, id)
	view, err = l.o.SettleKeptCommit(ctx, Caller{}, id, four, KeptCommitInput{Action: KeptDrop, Branch: kept.Branch, Tip: kept.Tip})
	if err != nil || view.KeptCommits {
		t.Fatalf("dropped = %+v, %v", view, err)
	}
	if got := repoGit(t, l.repo, "rev-parse", "HEAD"); got != three {
		t.Errorf("HEAD = %s, want %s", got, three)
	}
	l.o.offerCommits(ctx, id)
	if got := a.git(t, "rev-parse", "HEAD"); got != three {
		t.Errorf("the agent is at %s, want %s", got, three)
	}
	five := a.commit(t, "five.txt", "five")
	if taken, err := l.o.takeCommits(ctx, view.Task); err != nil || len(taken.Aside) != 0 || taken.To != five {
		t.Errorf("the turn after = %+v, %v", taken, err)
	}

	msgs, _, err := l.st.ListMessages(ctx, l.run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"and 1 commit is no longer on it", "was dropped"} {
		if !slices.ContainsFunc(msgs, func(m model.Message) bool { return strings.Contains(m.Content, want) }) {
			t.Errorf("the conversation lacks %q", want)
		}
	}
}

// A protected branch is not rewritten, and a commit can still be dropped once
// the task is done.
func TestKeptCommitOfAProtectedBranch(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionAsk, nil)
	ctx, id := context.Background(), l.task.ID
	a := taskAgent{l.dataDir, id, l.repo, l.repo}
	firstTurn(t, l.o, id)
	one := a.commit(t, "new.txt", "one")
	settle(t, l.o, id, model.TaskReview)
	two := a.commit(t, "new.txt", "two", "--amend")
	l.o.takeEndedTurn(id)
	project, err := l.st.GetProject(ctx, l.task.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	branch := repoGit(t, l.repo, "symbolic-ref", "--short", "HEAD")
	project.ProtectedBranches = []string{branch}
	if _, err := l.st.UpdateProject(ctx, *project); err != nil {
		t.Fatal(err)
	}
	if kept, _ := oneKept(t, l.o, id); kept.Refused != KeptProtected {
		t.Errorf("kept = %+v", kept)
	}
	if _, err := l.o.SettleKeptCommit(ctx, Caller{}, id, two, KeptCommitInput{Action: KeptUse, Branch: branch, Tip: one}); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "protected") {
		t.Errorf("used = %v", err)
	}
	if _, err := l.o.MarkDone(ctx, id); err != nil {
		t.Fatal(err)
	}
	if kept, c := oneKept(t, l.o, id); c.Waiting || kept.Tip != one {
		t.Errorf("kept of a done task = %+v", kept)
	}
	if _, err := l.o.SettleKeptCommit(ctx, Caller{}, id, two, KeptCommitInput{Action: KeptDrop, Branch: branch, Tip: one}); err != nil {
		t.Fatal(err)
	}
	if repoGit(t, l.repo, "for-each-ref", "refs/delta-agent") != "" || repoGit(t, l.repo, "rev-parse", "HEAD") != one {
		t.Error("the ref is left, or the branch moved")
	}
}

func TestSettleKeptCommitOnARunner(t *testing.T) {
	for _, old := range []bool{false, true} {
		o, _, _ := newPhase3Test(t, containerConfig(t, t.TempDir()))
		ctx, repo := context.Background(), newGitRepo(t)
		project, err := o.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: repo})
		if err != nil {
			t.Fatal(err)
		}
		opts := testRunnerOptions{}
		if old {
			opts.hello = func(h *tunnel.Hello) {
				h.Features = slices.DeleteFunc(h.Features, func(f string) bool { return f == runnerapi.FeatureGitKept })
			}
		}
		id, stop := connectTestRunnerWith(t, o, "far", opts)
		defer stop()
		run := runnerWorktreeTask(t, o, project.ID, id, "tsk_far", repo)
		if run.Sandbox, err = sandboxRecipe(model.PermissionAsk, sandboxValues{}, sandboxTask{AgentKind: "claude"}); err != nil {
			t.Fatal(err)
		}
		run.ID, run.Attempt = run.ID+"_2", 2
		if err := o.st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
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
		o.takeEndedTurn("tsk_far")
		two := a.commit(t, "new.txt", "two", "--amend")
		o.takeEndedTurn("tsk_far")
		in := KeptCommitInput{Action: KeptUse, Branch: run.Branch, Tip: one}
		if old {
			var unsupported *RunnerUnsupportedError
			if _, err := o.KeptCommits(ctx, "tsk_far"); !errors.As(err, &unsupported) {
				t.Errorf("list = %v", err)
			}
			if _, err := o.SettleKeptCommit(ctx, Caller{}, "tsk_far", two, in); !errors.As(err, &unsupported) || !strings.Contains(err.Error(), "update Delta Agent there") {
				t.Errorf("settle = %v", err)
			}
			if got := repoGit(t, repo, "rev-parse", run.Branch); got != one {
				t.Errorf("the branch moved to %s", got)
			}
			continue
		}
		kept, c := oneKept(t, o, "tsk_far")
		if c.Commit != two || kept.Tip != one || kept.Branch != run.Branch {
			t.Errorf("kept = %+v", kept)
		}
		if diff, err := o.KeptCommitDiff(ctx, "tsk_far", two, one); err != nil || !strings.Contains(diff.Patch, "+two") {
			t.Errorf("diff = %+v, %v", diff, err)
		}
		if _, err := o.MergeTask(ctx, "tsk_far"); !errors.Is(err, ErrConflict) {
			t.Errorf("merge = %v", err)
		}
		stale := in
		stale.Tip = two
		if _, err := o.SettleKeptCommit(ctx, Caller{}, "tsk_far", two, stale); !errors.Is(err, ErrKeptCommitChanged) {
			t.Errorf("on another tip = %v", err)
		}
		if _, err := o.SettleKeptCommit(ctx, Caller{}, "tsk_far", two, in); err != nil {
			t.Fatal(err)
		}
		if got := repoGit(t, repo, "rev-parse", run.Branch); got != two {
			t.Errorf("%s = %s, want %s", run.Branch, got, two)
		}
		if _, err := o.MergeTask(ctx, "tsk_far"); err != nil {
			t.Errorf("merge after the choice = %v", err)
		}
	}
}

// A push of the agent's is refused while a commit waits, and goes on after the
// choice.
func TestSandboxPushAfterAKeptCommit(t *testing.T) {
	l, a, host := pushingTask(t, model.PermissionAsk, nil)
	ctx, id := context.Background(), l.task.ID
	a.commit(t, "new.txt", "one")
	settle(t, l.o, id, model.TaskReview)
	settle(t, l.o, id, model.TaskRunning)
	two := a.commit(t, "new.txt", "two", "--amend")
	if _, err := l.o.RequestTaskPush(ctx, id, "please"); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "a person has to look at it") {
		t.Fatalf("push = %v", err)
	}
	settle(t, l.o, id, model.TaskReview)
	kept, c := oneKept(t, l.o, id)
	if kept.Refused != "" || c.PushRefused {
		t.Errorf("kept = %+v", kept)
	}
	if _, err := l.o.SettleKeptCommit(ctx, Caller{}, id, two, KeptCommitInput{Action: KeptUse, Branch: kept.Branch, Tip: kept.Tip}); err != nil {
		t.Fatal(err)
	}
	settle(t, l.o, id, model.TaskRunning)
	p := l.askPush(t)
	if p.Commit != two {
		t.Errorf("asked = %+v, want %s", p, two)
	}
	if out := l.answer(t, p.Question.ID, SandboxAnswerTask); out.Question.Outcome != "" {
		t.Fatalf("answer = %+v", out.Question)
	}
	if got := hostRefs(t, host); !strings.Contains(got, "refs/heads/"+l.run.Branch+" "+two) {
		t.Errorf("the host has\n%s", got)
	}

	// Once it is pushed, rewriting it means that a push is refused.
	a.commit(t, "new.txt", "three", "--amend")
	settle(t, l.o, id, model.TaskReview)
	if _, c := oneKept(t, l.o, id); !c.PushRefused {
		t.Errorf("kept = %+v", c)
	}
}
