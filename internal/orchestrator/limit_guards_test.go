package orchestrator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

// limitOf is the error that ends a turn of run at a usage limit.
func limitOf(run string) model.Message {
	m := atLimit("You've hit your 5-hour limit")
	m.RunID = run
	return m
}

// Work that a usage limit cut off is never taken for finished work: not by an
// unattended schedule, and not by the parent of a subtask. The agent that
// started it and a merged request are in limit_guards_unix_test.go.
func TestLimitIsNoFinishedTurn(t *testing.T) {
	t.Run("schedule", func(t *testing.T) {
		o, st := newTestOrchestrator(t)
		project := createCheckProject(t, st)
		sched := createNamedSchedule(t, o, project, "Nightly deps")
		seedAutomationTask(t, o, st, project, automationTask{id: "tsk_auto", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute})
		if _, err := st.AppendMessage(t.Context(), limitOf("run_tsk_auto")); err != nil {
			t.Fatal(err)
		}
		o.closeAutomationTasks(t.Context(), time.Now())
		if got := taskStatus(t, st, "tsk_auto"); got != model.TaskReview {
			t.Fatalf("status = %s, want review", got)
		}
		if reply := o.subtaskFinalReply(t.Context(), *must(st.GetTask(t.Context(), "tsk_auto"))(t)); !strings.Contains(reply, "All dependencies are current.") ||
			!strings.Contains(reply, "reached its usage limit") {
			t.Fatalf("the parent reads %q", reply)
		}
	})
}

// The error in the agent's own log is enough: no reading of the plan and no
// screen has to say so first.
func TestLimitFromTheLog(t *testing.T) {
	r := startClaudeTailer(t, pricing.NewCatalog())
	r.append(t, `{"type":"assistant","uuid":"e-1","timestamp":"2026-11-26T10:01:00Z","isApiErrorMessage":true,"error":"rate_limit","message":{"id":"m","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"You've hit your weekly limit · resets 3pm (UTC)"}]}}`+"\n")
	deadline := time.Now().Add(testWaitBound(t))
	for !must(r.st.GetTask(t.Context(), r.taskID))(t).UsageLimited {
		if time.Now().After(deadline) {
			t.Fatal("the limit in the log was not noticed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if last := r.o.limitError(t.Context(), r.runID); last == nil || !strings.Contains(last.Content, "weekly limit") {
		t.Fatalf("the run ended on %+v", last)
	}
}

// A CLI that ends at its start with a used-up plan is stopped by the limit;
// one that ends for another reason just failed.
func TestLimitAtTheStart(t *testing.T) {
	for screen, limited := range map[string]bool{
		"❯ claude --session-id 0f6c\nYou've hit your limit · resets 3pm\n❯ ": true,
		"❯ claude --session-id 0f6c\nerror: unknown option '--bogus'\n❯ ":    false,
	} {
		fastAgentExit(t)
		o, st, fake := newResumeTest(t, false)
		setExit(fake, "all", screen)
		createTestTask(t, st, "tsk_start", model.TaskQueued)
		view := must(o.StartTask(t.Context(), "tsk_start"))(t)
		if view.Status != model.TaskFailed || (view.LimitStop != nil) != limited {
			t.Errorf("%q: %s, limit %+v", screen, view.Status, view.LimitStop)
		}
	}
}

// A switch after a limit goes on in the same worktree, with its commits and
// what was not committed yet.
func TestSwitchAfterALimitKeepsTheWorktree(t *testing.T) {
	repo, path := newGitRepo(t), os.Getenv("PATH")
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, _ := newPhase3Test(t, func(c *config.Config) { c.Git.Worktrees, c.Git.WorktreeRoot = true, root })
	setFakeAgentsOnPath(t, "claude", "codex")
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+path)
	createSwitchRow(t, st, "tsk_wt", func(task *model.Task) {
		task.Status, task.AgentKind, task.RepoPath, task.Worktree = model.TaskQueued, "claude", repo, true
	})
	must(o.StartTask(t.Context(), "tsk_wt"))(t)
	waitTaskStatus(t, st, "tsk_wt", model.TaskReview)
	old := must(st.ListRuns(t.Context(), "tsk_wt"))(t)[0]
	if old.WorktreePath == "" {
		t.Fatalf("no worktree: %+v", old)
	}
	commit := commitFile(t, old.WorktreePath, "done.txt", "done\n", "work")
	if err := os.WriteFile(filepath.Join(old.WorktreePath, "half.txt"), []byte("half\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := atLimit("You've hit your limit")
	m.RunID = old.ID
	must(st.AppendMessage(t.Context(), m))(t)
	o.markUsageLimited(t.Context(), "tsk_wt", "test", "")

	must(o.SwitchTask(t.Context(), "tsk_wt", SwitchTaskInput{AgentKind: "codex"}))(t)
	waitTaskStatus(t, st, "tsk_wt", model.TaskReview)
	runs := must(st.ListRuns(t.Context(), "tsk_wt"))(t)
	next := runs[len(runs)-1]
	if len(runs) != 2 || next.AgentKind != "codex" || next.WorktreePath != old.WorktreePath || next.Branch != old.Branch {
		t.Fatalf("the new run %+v, the old one %+v", next, old)
	}
	if head := strings.TrimSpace(gitOutput(t, next.WorktreePath, "rev-parse", "HEAD")); head != strings.TrimSpace(commit) {
		t.Errorf("HEAD = %s, want %s", head, commit)
	}
	if half, err := os.ReadFile(filepath.Join(next.WorktreePath, "half.txt")); err != nil || string(half) != "half\n" {
		t.Errorf("uncommitted work: %q, %v", half, err)
	}
	if view := must(o.GetTask(t.Context(), "tsk_wt"))(t); view.LimitStop != nil {
		t.Errorf("still stopped by %+v", view.LimitStop)
	}
}

// A thread needs its person for a task that a limit stopped, for that reason
// and no other, until they switch it or say that they wait; then again once
// the limit has reset.
func TestThreadNeedsYouAtALimit(t *testing.T) {
	w := newLimitWorld(t)
	o := w.o
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	w.usage.set(claudeUsage("default", fullWindow(resets)), claudeUsage(w.work, sessionAt(10)))
	hit := atLimit("You've hit your limit")
	hit.CreatedAt = time.Now().Add(-time.Hour)
	id, _ := w.ran("Export", "claude", "claude-opus-5-6", model.TaskReview, hit)
	want := func(when, state string) { t.Helper(); wantState(t, o, chatOwner, w.thread, when, state) }
	before := must(o.shownOfTask(t.Context(), id))(t)
	w.mark(id)
	want("stopped", model.NeedsLimit)
	if must(o.shownOfTask(t.Context(), id))(t) == before {
		t.Error("open pages do not hear of the limit")
	}
	handled(t, o, chatOwner, w.thread)
	want("the person waits", model.ThreadRecent)

	w.usage.set(claudeUsage("default", sessionAt(3)), claudeUsage(w.work, sessionAt(10)))
	expireUsageCache(o)
	o.usage.snapshot(t.Context())
	want("after the reset", model.NeedsLimit)
	setTask(t, o, id, model.TaskRunning)
	want("it goes on", model.ThreadWorking)
}
