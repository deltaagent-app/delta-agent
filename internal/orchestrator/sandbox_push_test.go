//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// pushingTask is a sandboxed task in a worktree of its own, whose repository
// pushes to a bare one on this machine, and its agent.
func pushingTask(t *testing.T, mode string, change func(*sandboxLaunch, *model.Task)) (l sandboxLaunch, a taskAgent, host string) {
	t.Helper()
	host = filepath.Join(t.TempDir(), "host.git")
	l = launchPrepared(t, true, SandboxProjectInput{}, "claude", mode, func(c *config.Config) {
		c.Git.WorktreeRoot = filepath.Join(c.Storage.DataDir, "worktrees")
	}, func(l *sandboxLaunch, task *model.Task) {
		gitRun(t, l.repo, "init", "-q", "--bare", "-b", "main", host)
		gitRun(t, l.repo, "remote", "add", "origin", host)
		gitRun(t, l.repo, "push", "-q", "origin", "main")
		// What a person may have set for their own pushes.
		gitRun(t, l.repo, "config", "push.followTags", "true")
		task.Worktree = true
		if change != nil {
			change(l, task)
		}
	})
	if l.task.Status == model.TaskFailed {
		t.Fatalf("start failed: %s", l.task.Error)
	}
	settle(t, l.o, l.task.ID, model.TaskRunning)
	return l, taskAgent{l.dataDir, l.task.ID, l.repo, l.run.WorktreePath}, host
}

func hostRefs(t *testing.T, host string) string {
	t.Helper()
	return repoGit(t, host, "for-each-ref", "--format=%(refname) %(objectname)")
}

func (l sandboxLaunch) askPush(t *testing.T) *SandboxPush {
	t.Helper()
	p, err := l.o.RequestTaskPush(context.Background(), l.task.ID, "CI has to run on it")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// In Ask first a person allows one commit: that one goes to the branch of the
// same name, without the agent's tags and without what it committed since.
func TestSandboxPushWaitsForAPerson(t *testing.T) {
	l, a, host := pushingTask(t, model.PermissionAsk, nil)
	ctx := context.Background()
	before := hostRefs(t, host)
	one := a.commit(t, "new.txt", "one")
	a.git(t, "tag", "-a", "-m", "v9", "v9")
	p := l.askPush(t)
	if p.Status != PushAsked || p.Commit != one || p.Branch != l.run.Branch || p.Question == nil || p.Question.Commits != 1 || p.Question.Reason != "CI has to run on it" {
		t.Fatalf("asked = %+v", p)
	}
	if got := hostRefs(t, host); got != before {
		t.Fatalf("pushed before the answer:\n%s", got)
	}
	if again := l.askPush(t); again.Question.ID != p.Question.ID {
		t.Errorf("a second question: %+v", again)
	}
	a.commit(t, "more.txt", "two")
	if _, err := l.o.AnswerSandboxQuestion(ctx, Human, p.Question.ID, SandboxAnswerInput{Answer: SandboxAnswerProject, Admin: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a push for the whole project: %v", err)
	}
	if _, err := l.o.AnswerSandboxQuestion(ctx, AgentCaller(l.task.ID), p.Question.ID, SandboxAnswerInput{Answer: SandboxAnswerTask}); !errors.Is(err, ErrHumanGate) {
		t.Errorf("the agent answered: %v", err)
	}
	out := l.answer(t, p.Question.ID, SandboxAnswerTask)
	if out.Question.Outcome != "" || out.Question.Status != model.SandboxQuestionAllowed {
		t.Fatalf("answer = %+v", out)
	}
	if got, want := hostRefs(t, host), before+"\nrefs/heads/"+l.run.Branch+" "+one; !sameLines(got, want) {
		t.Errorf("the host has\n%s\nwant\n%s", got, want)
	}
	if n := countTaskEvents(t, l.o, l.task.ID, "sandbox.pushed"); n != 1 {
		t.Errorf("%d sandbox.pushed events", n)
	}
	settle(t, l.o, l.task.ID, model.TaskReview)
	waitUntil(t, "the agent never heard of the push", func() bool { return l.told("allowed, and it is pushed") })
}

func sameLines(a, b string) bool {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	in := map[string]int{}
	for _, l := range x {
		in[l]++
	}
	for _, l := range y {
		in[l]--
	}
	for _, n := range in {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestSandboxPushRefusedByAPerson(t *testing.T) {
	l, a, host := pushingTask(t, model.PermissionAsk, nil)
	before := hostRefs(t, host)
	a.commit(t, "new.txt", "one")
	l.answer(t, l.askPush(t).Question.ID, SandboxAnswerNo)
	if got := hostRefs(t, host); got != before {
		t.Errorf("the host has\n%s", got)
	}
	if _, err := l.o.RequestTaskPush(context.Background(), l.task.ID, "please"); !errors.Is(err, ErrHumanGate) {
		t.Errorf("the same commit again: %v", err)
	}
	a.commit(t, "new.txt", "two")
	if p := l.askPush(t); p.Status != PushAsked {
		t.Errorf("a new commit = %+v", p)
	}
	settle(t, l.o, l.task.ID, model.TaskReview)
	waitUntil(t, "the agent never heard the no", func() bool { return l.told("not allowed. Go on without it.") })
}

// What an agent may try: nothing of it reaches the host, or even a person.
func TestSandboxPushNeverGoesElsewhere(t *testing.T) {
	type world struct {
		l    sandboxLaunch
		a    taskAgent
		host string
	}
	for name, tc := range map[string]struct {
		change func(*sandboxLaunch, *model.Task)
		do     func(*testing.T, world)
		says   string
	}{
		"protected branch": {do: func(t *testing.T, w world) {
			w.a.commit(t, "new.txt", "one")
			if _, err := w.l.o.UpdateProject(context.Background(), w.l.task.ProjectID, ProjectInput{ProtectedBranches: &[]string{w.l.run.Branch}}); err != nil {
				t.Fatal(err)
			}
		}, says: "protected branch"},
		"another branch": {do: func(t *testing.T, w world) {
			w.a.git(t, "checkout", "-q", "-b", "elsewhere")
			w.a.commit(t, "new.txt", "one")
		}, says: "not on " /* the branch of this task */},
		"no commits": {do: func(*testing.T, world) {}, says: "no commits"},
		"rewritten commit": {do: func(t *testing.T, w world) {
			w.a.commit(t, "new.txt", "one")
			settle(t, w.l.o, w.l.task.ID, model.TaskReview)
			settle(t, w.l.o, w.l.task.ID, model.TaskRunning)
			w.a.commit(t, "new.txt", "two", "--amend")
		}, says: "a person has to look at it"},
		"a host that moved on": {do: func(t *testing.T, w world) {
			other := filepath.Join(t.TempDir(), "other")
			gitRun(t, w.l.repo, "worktree", "add", "-q", "-b", "theirs", other, "main")
			gitRun(t, other, "commit", "-q", "--allow-empty", "-m", "theirs")
			gitRun(t, other, "push", "-q", "origin", "theirs:"+w.l.run.Branch)
			w.a.commit(t, "new.txt", "one")
		}, says: "never overwrites"},
		"on the main branch": {
			change: func(_ *sandboxLaunch, task *model.Task) { task.Worktree = false },
			do: func(t *testing.T, w world) {
				a := taskAgent{w.l.dataDir, w.l.task.ID, w.l.repo, w.l.repo}
				a.commit(t, "new.txt", "one")
			}, says: "not pushed"},
	} {
		t.Run(name, func(t *testing.T) {
			l, a, host := pushingTask(t, model.PermissionAsk, tc.change)
			tc.do(t, world{l, a, host})
			before := hostRefs(t, host)
			_, err := l.o.RequestTaskPush(context.Background(), l.task.ID, "please")
			if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("request = %v, want %q", err, tc.says)
			}
			if got := hostRefs(t, host); got != before {
				t.Errorf("the host has\n%s\nwant\n%s", got, before)
			}
			l.waitQuestions(t, 0)
		})
	}
}

// What changes between the question and the yes stops the push.
func TestSandboxPushLooksAgainAfterTheYes(t *testing.T) {
	for name, tc := range map[string]struct {
		do   func(*testing.T, sandboxLaunch, taskAgent)
		says string
	}{
		"rewritten": {func(t *testing.T, _ sandboxLaunch, a taskAgent) { a.commit(t, "new.txt", "two", "--amend") }, "a person has to look at it"},
		"protected": {func(t *testing.T, l sandboxLaunch, _ taskAgent) {
			if _, err := l.o.UpdateProject(context.Background(), l.task.ProjectID, ProjectInput{ProtectedBranches: &[]string{l.run.Branch}}); err != nil {
				t.Fatal(err)
			}
		}, "protected branch"},
		"somebody else pushed": {func(t *testing.T, l sandboxLaunch, _ taskAgent) {
			other := filepath.Join(t.TempDir(), "other")
			gitRun(t, l.repo, "worktree", "add", "-q", "-b", "theirs", other, "main")
			gitRun(t, other, "commit", "-q", "--allow-empty", "-m", "theirs")
			gitRun(t, other, "push", "-q", "origin", "theirs:"+l.run.Branch)
		}, "never overwrites"},
	} {
		t.Run(name, func(t *testing.T) {
			l, a, host := pushingTask(t, model.PermissionAsk, nil)
			a.commit(t, "new.txt", "one")
			id := l.askPush(t).Question.ID
			tc.do(t, l, a)
			before := hostRefs(t, host)
			out := l.answer(t, id, SandboxAnswerTask)
			if !strings.Contains(out.Question.Outcome, tc.says) {
				t.Errorf("outcome = %q, want %q", out.Question.Outcome, tc.says)
			}
			if got := hostRefs(t, host); got != before {
				t.Errorf("the host has\n%s\nwant\n%s", got, before)
			}
			settle(t, l.o, l.task.ID, model.TaskReview)
			waitUntil(t, "the agent never heard it was not pushed", func() bool { return l.told("it was not pushed: ") })
		})
	}
}

// Full auto pushes its own branch at once, and the modes that ask nobody
// nothing at all.
func TestSandboxPushPerMode(t *testing.T) {
	ctx := context.Background()
	l, a, host := pushingTask(t, model.PermissionFull, nil)
	one := a.commit(t, "new.txt", "one")
	if p := l.askPush(t); p.Status != PushDone || p.Question != nil || !strings.Contains(hostRefs(t, host), "refs/heads/"+l.run.Branch+" "+one) {
		t.Errorf("Full auto = %+v; the host has\n%s", p, hostRefs(t, host))
	}
	l.waitQuestions(t, 0)
	for _, mode := range []string{model.PermissionReadOnly, model.PermissionSandbox} {
		l, _, host := pushingTask(t, mode, nil)
		before := hostRefs(t, host)
		if _, err := l.o.RequestTaskPush(ctx, l.task.ID, "please"); !errors.Is(err, ErrHumanGate) {
			t.Errorf("%s: %v", mode, err)
		}
		if got := hostRefs(t, host); got != before {
			t.Errorf("%s: the host has\n%s", mode, got)
		}
		l.waitQuestions(t, 0)
	}
}

// A secret that asks first is refused at once where nobody is asked.
func TestUnattendedRefusesAskSecrets(t *testing.T) {
	for mode, asks := range map[string]bool{model.PermissionSandbox: false, model.PermissionAsk: true} {
		l := launchInProject(t, true, "claude", mode, nil)
		ctx := context.Background()
		if _, err := l.o.CreateSecret(ctx, l.task.ProjectID, SecretInput{Name: strp("PROD_DB"), Value: strp("prod-value"), AlwaysAsk: boolp(true)}); err != nil {
			t.Fatal(err)
		}
		_, err := l.o.ReadTaskSecret(ctx, AgentCaller(l.task.ID), l.task.ID, "PROD_DB")
		if want := map[bool]string{true: ConsentRequired, false: ConsentDenied}[asks]; consentOf(err) != want {
			t.Errorf("%s: read = %v, want %s", mode, err, want)
		}
		access, created, err := l.o.RequestTaskSecret(ctx, l.task.ID, "PROD_DB", "to migrate")
		if !asks {
			if consentOf(err) != ConsentDenied || created {
				t.Errorf("%s: request = %+v, %v", mode, access, err)
			}
			if reqs, err := l.st.ListTaskSecretRequests(ctx, l.task.ID); err != nil || len(reqs) != 0 {
				t.Errorf("%s: %d requests, %v", mode, len(reqs), err)
			}
			continue
		}
		if err != nil || !created {
			t.Fatalf("%s: request = %+v, %v", mode, access, err)
		}
		// The answer comes in the middle of a turn: told when it ends, once.
		settle(t, l.o, l.task.ID, model.TaskRunning)
		l.fake.setStatus("working")
		if _, err := l.o.DecideSecretRequest(ctx, access.Request.ID, DecisionApprove); err != nil {
			t.Fatal(err)
		}
		if l.told("PROD_DB") {
			t.Errorf("%s: told in the middle of a turn", mode)
		}
		l.fake.setStatus("idle")
		settle(t, l.o, l.task.ID, model.TaskReview)
		waitUntil(t, "the agent never heard of its secret", func() bool { return l.told("PROD_DB: allowed") })
	}
}

func consentOf(err error) string {
	var refused *ConsentError
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

// An agent that asks many times at once raises one question.
func TestSandboxPushOneAtATime(t *testing.T) {
	l, a, _ := pushingTask(t, model.PermissionAsk, nil)
	a.commit(t, "new.txt", "one")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := l.o.RequestTaskPush(context.Background(), l.task.ID, "please"); err != nil && !errors.Is(err, ErrConflict) {
				t.Errorf("a push beside another: %v", err)
			}
		})
	}
	wg.Wait()
	if all, err := l.st.ListTaskSandboxQuestions(context.Background(), l.task.ID); err != nil || len(all) != 1 {
		t.Errorf("%d questions, %v, want 1", len(all), err)
	}
}
