package orchestrator

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/worktree"
)

const theAnswer = "The export picks its columns in `src/export.go:42`. I am not certain of the CSV path."

// questionWorld is a project whose questions run against a stand-in for herdr.
// Its loops stand still: a test runs their rounds.
type questionWorld struct {
	o       *Orchestrator
	fake    *resumeFakeHerdr
	project *model.Project
	thread  string
	news    *followLoop
}

func newQuestionWorld(t *testing.T, repo string, edit func(*config.Config)) *questionWorld {
	t.Helper()
	root := t.TempDir()
	o, _, fake := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Allowed = []string{"claude"}
		c.Git.Worktrees, c.Git.WorktreeRoot = true, root
		if edit != nil {
			edit(c)
		}
	})
	o.wt = worktree.New(root)
	w := &questionWorld{o: o, fake: fake}
	w.hold(t)
	w.project = createTestProject(t, o, "Shop", repo)
	w.thread = agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	return w
}

// hold stops the loops of w.o and gives it models to choose from.
func (w *questionWorld) hold(t *testing.T) {
	t.Helper()
	noManagedSettings(t, w.o)
	w.o.modelCatalog = claudeCatalog(t, "opus 5.6", "sonnet 5.6", "haiku 5.5")
	usage := &fakeUsage{}
	usage.set(claudeUsage("default", sessionAt(10)))
	w.o.SetUsageSource(usage)
	w.o.questions.mu.Lock()
	t.Cleanup(w.o.questions.mu.Unlock)
	w.news = holdFollowUpLoop(t, w.o)
}

// ask asks a question and waits until its turn has settled.
func (w *questionWorld) ask(t *testing.T, question string, more map[string]any) string {
	t.Helper()
	w.fake.setStatus("idle")
	id := startedID(t, actingTurn(t, w.o, chatOwner, w.thread, askCall(w.project.ID, question, more))[0])
	w.settled(t, id)
	return id
}

// settled waits until the turn of a question ended, its prompt delivery
// finished, and nothing of its start is under way, which the end rule waits
// for as well.
func (w *questionWorld) settled(t *testing.T, id string) {
	t.Helper()
	waitTaskStatus(t, w.o.st, id, model.TaskReview)
	until := time.Now().Add(testWaitBound(t))
	for {
		if _, _, ok := w.o.settledTurn(id); ok {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("%s did not settle", id)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// says is a reply of the task's agent.
func (w *questionWorld) says(t *testing.T, id, text string) {
	t.Helper()
	w.adds(t, id, model.Message{Role: model.RoleAssistant, Kind: model.KindText, Content: text})
}

func (w *questionWorld) adds(t *testing.T, id string, m model.Message) {
	t.Helper()
	run := must(w.o.st.LatestRun(t.Context(), id))(t)
	m.RunID, m.CreatedAt, m.SourceKey = run.ID, time.Now(), fmt.Sprint("test-", time.Now().UnixNano())
	if _, err := w.o.st.AppendMessage(t.Context(), m); err != nil {
		t.Fatal(err)
	}
}

// later is a round of the end rule, as at a moment from now.
func (w *questionWorld) later(t *testing.T, in time.Duration) {
	t.Helper()
	w.o.settleQuestions(t.Context(), time.Now().Add(in))
}

// heldFor checks that a question stays in review, for this reason.
func (w *questionWorld) heldFor(t *testing.T, id, reason string) {
	t.Helper()
	task := taskNow(t, w.o, id)
	if task.Status != model.TaskReview || task.Question.Held != reason || task.Question.Answered {
		t.Fatalf("%s, %+v; want it in review for %q", task.Status, task.Question, reason)
	}
	evs := eventsOf(t, w.o.st, id, eventQuestionHeld)
	if reason != "" && (len(evs) == 0 || evs[0].Payload["reason"] != reason && evs[len(evs)-1].Payload["reason"] != reason) {
		t.Errorf("the timeline says %+v, want %q", evs, reason)
	}
}

func (w *questionWorld) closed(t *testing.T, id string) {
	t.Helper()
	task := taskNow(t, w.o, id)
	if task.Status != model.TaskDone || !task.Question.Answered || task.Question.Held != "" {
		t.Fatalf("%s, %+v; want it answered", task.Status, task.Question)
	}
}

// From a question to its answer in the thread: nobody reviews it, the task
// says how it ended and which commit it read, and the repository is as it was.
func TestAQuestionComesBackAnswered(t *testing.T) {
	repo := newGitRepo(t)
	hook, hooks := newWebhookServer(t, http.StatusOK)
	w := newQuestionWorld(t, repo, func(c *config.Config) {
		c.UI.Notifications = true
		c.Notifications.Webhooks = []config.WebhookDestination{{Name: "review", URL: hook.URL, Format: config.WebhookFormatGeneric, Events: []string{config.WebhookEventReview}}}
	})
	o, ctx := w.o, t.Context()
	head := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "HEAD"))
	writeTestFile(t, filepath.Join(repo, "a.txt"), "changed by the person\n")
	before := gitOutput(t, repo, "status", "--porcelain")

	id := w.ask(t, "Where does the export pick its columns?", nil)
	run := must(o.st.LatestRun(ctx, id))(t)
	if run.PermissionMode != model.PermissionReadOnly || run.WorktreePath == "" || run.BaseCommit != head {
		t.Fatalf("run %+v", run)
	}
	if args := strings.Join(w.fake.startArgs()[0], " "); !strings.Contains(args, "--permission-mode dontAsk") || !strings.Contains(args, `"deny":["Edit"`) {
		t.Errorf("started with %q", args)
	}
	if cwds := w.fake.workspaceCwds(); !slices.Equal(cwds, []string{run.WorktreePath}) || run.WorktreePath == repo {
		t.Errorf("it works in %q, not only in its worktree", cwds)
	}
	if b, err := os.ReadFile(filepath.Join(run.WorktreePath, "a.txt")); err != nil || string(b) != "one\n" {
		t.Errorf("it reads %q, %v; want the last commit", b, err)
	}
	if q := taskNow(t, o, id).Question; q.Reads != model.QuestionWorktree || q.Commit != head || !q.Uncommitted {
		t.Errorf("recorded %+v", q)
	}

	// In review for a moment: in no review list or count, and no news yet.
	inReview := store.TaskFilter{Statuses: []model.TaskStatus{model.TaskReview}, ToReview: true}
	if got := must(o.st.ListTasks(ctx, inReview))(t); len(got) != 0 {
		t.Errorf("the review list has %+v", got)
	}
	if c := must(o.st.CountTasksByStatusFilter(ctx, store.TaskFilter{}))(t); c.Counts["review"] != 0 || c.Questions != 1 {
		t.Errorf("counts %+v", c)
	}
	w.news.pass()
	if v := w.news.view(chatOwner, w.thread); len(automatic(v)) != 0 {
		t.Fatalf("news before it ended: %+v", automatic(v))
	}

	// Its last words can still come in.
	w.says(t, id, theAnswer)
	w.later(t, questionQuiet/2)
	w.heldFor(t, id, "")
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
	done := eventsOf(t, o.st, id, "task.done")
	if len(done) != 1 || done[0].Payload["by"] != "question" || done[0].Payload["commit"] != head {
		t.Errorf("task.done %+v", done)
	}
	if lines := statusLines(t, o, id); !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "the question is answered and nothing changed in its worktree")
	}) {
		t.Errorf("status lines %q", lines)
	}
	if n := w.fake.notificationCalls(); len(n) != 0 {
		t.Errorf("notified of %+v", n)
	}
	assertNoWebhook(t, hooks)
	if got := gitOutput(t, repo, "status", "--porcelain"); got != before || strings.TrimSpace(gitOutput(t, repo, "rev-parse", "HEAD")) != head {
		t.Errorf("the checkout changed: %q", got)
	}

	// The thread hears of it once, and that the answer is on the card.
	var asked [][]turnText
	listening(o, &asked)
	w.news.pass()
	w.news.pass(time.Hour)
	auto := automatic(w.news.view(chatOwner, w.thread))
	if len(auto) != 1 || newsOf(auto[0]) != "Where does the export pick its columns? answered" || len(asked) != 1 {
		t.Fatalf("automatic turns %+v", auto)
	}
	if news := newsPart(t, asked[0]); !strings.Contains(news, shortCommit(head)) || strings.Contains(news, "export.go:42") {
		t.Errorf("the news %s", news)
	}
	if msgs, _, err := o.LastReply(ctx, id); err != nil || len(msgs) != 1 || msgs[0].Content != theAnswer {
		t.Errorf("the card shows %+v, %v", msgs, err)
	}
}

// Each condition on its own keeps a question in review, with the reason, and
// no person is asked to review it.
func TestAQuestionIsHeld(t *testing.T) {
	const quiet = 2 * questionQuiet
	for _, c := range []struct {
		name, reason string
		noAnswer     bool
		do           func(t *testing.T, w *questionWorld, id string, run *model.Run)
		in           time.Duration
	}{
		{name: "no answer yet", noAnswer: true, in: quiet},
		{name: "no answer", reason: model.QuestionHeldNoAnswer, noAnswer: true, in: 2 * questionPatience},
		{name: "cut off after a tool", reason: model.QuestionHeldNoAnswer, in: 2 * questionPatience, do: func(t *testing.T, w *questionWorld, id string, _ *model.Run) {
			w.adds(t, id, model.Message{Role: model.RoleAssistant, Kind: model.KindToolUse, Content: "Read"})
		}},
		{name: "a changed file", reason: model.QuestionHeldChanged, in: quiet, do: func(t *testing.T, _ *questionWorld, _ string, run *model.Run) {
			writeTestFile(t, filepath.Join(run.WorktreePath, "a.txt"), "two\n")
		}},
		{name: "a new file", reason: model.QuestionHeldChanged, in: quiet, do: func(t *testing.T, _ *questionWorld, _ string, run *model.Run) {
			writeTestFile(t, filepath.Join(run.WorktreePath, "new.txt"), "x\n")
		}},
		{name: "a commit", reason: model.QuestionHeldChanged, in: quiet, do: func(t *testing.T, _ *questionWorld, _ string, run *model.Run) {
			commitFile(t, run.WorktreePath, "new.txt", "x\n", "sneaky")
		}},
		{name: "a worktree that is gone", reason: model.QuestionHeldNotCompared, in: 2 * questionPatience, do: func(t *testing.T, w *questionWorld, id string, run *model.Run) {
			// Moved aside, not deleted.
			if err := os.Rename(run.WorktreePath, run.WorktreePath+"-moved"); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a subtask", reason: model.QuestionHeldSubtasks, in: quiet, do: func(t *testing.T, w *questionWorld, id string, _ *model.Run) {
			now := time.Now()
			if err := w.o.st.CreateTask(t.Context(), model.Task{ID: "tsk_child", ParentID: id, SubtaskKey: "part", ProjectID: w.project.ID, Title: "c", Prompt: "p", RepoPath: w.project.Path,
				AgentKind: "claude", Status: model.TaskDone, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a run in another mode", reason: model.QuestionHeldMode, in: quiet, do: func(t *testing.T, w *questionWorld, id string, _ *model.Run) {
			if err := w.o.st.CreateRun(t.Context(), model.Run{ID: "run_before", TaskID: id, Attempt: 99, AgentKind: "claude", Status: model.RunEnded,
				PermissionMode: model.PermissionEdit, StartedAt: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "background work", in: quiet, do: func(t *testing.T, w *questionWorld, id string, _ *model.Run) {
			w.o.mu.Lock()
			w.o.active[id].background = []model.BackgroundJob{{ID: "b1", Kind: "shell"}}
			w.o.mu.Unlock()
		}},
		{name: "a person's message", reason: model.QuestionHeldPerson, in: quiet, do: func(t *testing.T, w *questionWorld, id string, _ *model.Run) {
			if _, err := w.o.SendMessageAs(t.Context(), Human, id, "And the tests?", nil, nil); err != nil {
				t.Fatal(err)
			}
			w.settled(t, id)
			w.says(t, id, "Those are in `src/export_test.go:9`.")
		}},
		{name: "a person's keys", reason: model.QuestionHeldPerson, in: quiet, do: func(t *testing.T, w *questionWorld, id string, _ *model.Run) {
			w.o.personActsIn(t.Context(), id)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newQuestionWorld(t, newGitRepo(t), nil)
			id := w.ask(t, "Where?", nil)
			if !c.noAnswer {
				w.says(t, id, theAnswer)
			}
			if c.do != nil {
				c.do(t, w, id, must(w.o.st.LatestRun(t.Context(), id))(t))
			}
			w.later(t, c.in)
			w.later(t, c.in)
			w.heldFor(t, id, c.reason)
			if n := len(eventsOf(t, w.o.st, id, eventQuestionHeld)); c.reason != "" && n != 1 {
				t.Errorf("%d timeline rows", n)
			}
			if got := must(w.o.st.ListTasks(t.Context(), store.TaskFilter{Statuses: []model.TaskStatus{model.TaskReview}, ToReview: true}))(t); len(got) != 0 {
				t.Errorf("it is in the review list: %+v", got)
			}
			// The thread hears that it was not closed, and why.
			var asked [][]turnText
			listening(w.o, &asked)
			w.news.pass()
			auto := automatic(w.news.view(chatOwner, w.thread))
			if c.reason == "" {
				if len(auto) != 0 {
					t.Errorf("news %+v", auto)
				}
			} else if len(auto) != 1 || newsOf(auto[0]) != "Where? review" || !strings.Contains(newsPart(t, asked[0]), questionHeldWords(c.reason)) {
				t.Errorf("news %+v, %+v", auto, asked)
			}
		})
	}
}

// An answer that comes in late still closes a question that was held for
// having none; one held for a change stays held.
func TestALateAnswerCloses(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	id := w.ask(t, "Where?", nil)
	w.later(t, 2*questionPatience)
	w.heldFor(t, id, model.QuestionHeldNoAnswer)
	w.says(t, id, theAnswer)
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
}

// A task that nobody asked as a question is not touched, however it looks.
func TestOnlyQuestionsAreClosed(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	w.fake.setStatus("idle")
	read := model.PermissionReadOnly
	id := must(w.o.CreateTask(t.Context(), CreateTaskInput{ProjectID: w.project.ID, Prompt: "Where?", PermissionMode: &read}))(t).ID
	w.settled(t, id)
	w.says(t, id, theAnswer)
	w.later(t, time.Hour)
	if got := taskStatus(t, w.o.st, id); got != model.TaskReview {
		t.Fatalf("a normal read-only task is %s", got)
	}
	if got := must(w.o.st.ListTasks(t.Context(), store.TaskFilter{Statuses: []model.TaskStatus{model.TaskReview}, ToReview: true}))(t); len(got) != 1 {
		t.Errorf("the review list has %d", len(got))
	}
}

// With worktrees off a question reads the checkout itself, which can have
// changes of the person's: only what changes while it runs counts.
func TestAQuestionInTheCheckout(t *testing.T) {
	for _, changes := range []bool{false, true} {
		t.Run(fmt.Sprint("changes ", changes), func(t *testing.T) {
			repo := newGitRepo(t)
			w := newQuestionWorld(t, repo, func(c *config.Config) { c.Git.Worktrees = false })
			writeTestFile(t, filepath.Join(repo, "a.txt"), "the person's\n")
			id := w.ask(t, "Where?", nil)
			if q := taskNow(t, w.o, id).Question; q.Reads != model.QuestionCheckout || q.Commit == "" || !q.Uncommitted {
				t.Fatalf("recorded %+v", q)
			}
			w.says(t, id, theAnswer)
			if !changes {
				w.later(t, 2*questionQuiet)
				w.closed(t, id)
				return
			}
			writeTestFile(t, filepath.Join(repo, "a.txt"), "changed again\n")
			w.later(t, 2*questionQuiet)
			w.heldFor(t, id, model.QuestionHeldChanged)
		})
	}
}

// A folder without git answers too, but nobody can say that nothing changed.
func TestAQuestionWithoutGit(t *testing.T) {
	w := newQuestionWorld(t, t.TempDir(), nil)
	id := w.ask(t, "Where?", nil)
	if q := taskNow(t, w.o, id).Question; q.Reads != model.QuestionFolder || q.Commit != "" {
		t.Fatalf("recorded %+v", q)
	}
	w.says(t, id, theAnswer)
	w.later(t, 2*questionQuiet)
	w.heldFor(t, id, model.QuestionHeldNoGit)
}

// The card's stop and a failure end a question as any task, with their own
// news; trying it again asks for the answer and can still close it.
func TestAQuestionStopsAndFails(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	o, ctx := w.o, t.Context()
	id := w.ask(t, "Where?", nil)
	holdRunning(t, o, o.st, w.fake, id)
	if a := actingTurn(t, o, chatOwner, w.thread, taskCall("stop_task", id))[0]; a.State != model.ActionDone {
		t.Fatalf("stop: %s", a.text)
	}
	w.later(t, time.Hour)
	if task := taskNow(t, o, id); task.Status != model.TaskStopped || task.Question.Answered {
		t.Fatalf("%s, %+v", task.Status, task.Question)
	}

	w.fake.setStatus("idle")
	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	w.settled(t, id)
	if task := taskNow(t, o, id); task.Question.Pending != goOn || task.Question.TakenOver {
		t.Fatalf("after the retry %+v", task.Question)
	}
	w.later(t, 2*questionQuiet)
	w.settled(t, id)
	if got := w.fake.lastPrompt(); got != goOn {
		t.Errorf("the session heard %q", got)
	}
	w.says(t, id, theAnswer)
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
	for _, r := range must(o.st.ListRuns(ctx, id))(t) {
		if r.PermissionMode != model.PermissionReadOnly {
			t.Errorf("run %d ran in %q", r.Attempt, r.PermissionMode)
		}
	}

	failed := w.ask(t, "And who calls it?", nil)
	if err := o.transition(failed, model.TaskFailed, model.RunEnded, "crashed"); err != nil {
		t.Fatal(err)
	}
	w.later(t, time.Hour)
	if got := taskStatus(t, o.st, failed); got != model.TaskFailed {
		t.Errorf("a failed question is %s", got)
	}
}

// A run that would not be held to reading does not start, whatever is stored.
func TestAQuestionStartsInNoOtherMode(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	o, ctx := w.o, t.Context()
	id := w.ask(t, "Where?", nil)
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	starts := len(w.fake.startArgs())
	edit := model.PermissionEdit
	task := taskNow(t, o, id)
	task.PermissionMode = edit
	if err := o.st.UpdateTask(ctx, *task); err != nil {
		t.Fatal(err)
	}
	w.fake.setStatus("idle")
	_, err := o.RetryTask(ctx, id)
	if err == nil {
		waitTaskStatus(t, o.st, id, model.TaskFailed)
	}
	if got := len(w.fake.startArgs()); got != starts {
		t.Fatalf("it started an agent in edit mode: %v", w.fake.startArgs()[starts:])
	}
}

// A next question goes to the session that answered the one before, while it
// is live and after it was closed.
func TestANextQuestionInTheSameSession(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	o, ctx := w.o, t.Context()
	id := w.ask(t, "Where?", nil)
	w.says(t, id, theAnswer)
	more := map[string]any{"task_id": id}

	// Live: as a message, which starts the judgement over.
	if got := startedID(t, actingTurn(t, o, chatOwner, w.thread, askCall(w.project.ID, "Who calls it?", more))[0]); got != id {
		t.Fatalf("a live one went to %s", got)
	}
	w.settled(t, id)
	if got := w.fake.lastPrompt(); !strings.Contains(got, "Who calls it?") || !strings.Contains(got, "Lead manage") {
		t.Errorf("the session heard %q", got)
	}
	w.later(t, 2*questionPatience)
	w.heldFor(t, id, model.QuestionHeldNoAnswer)
	w.says(t, id, "`src/api.go:7` does.")
	w.later(t, 2*questionQuiet)
	w.closed(t, id)

	// Closed: its session is taken up again and then gets it.
	if got := startedID(t, actingTurn(t, o, chatOwner, w.thread, askCall(w.project.ID, "Since when?", more))[0]); got != id {
		t.Fatalf("a closed one went to %s", got)
	}
	w.settled(t, id)
	run := must(o.st.LatestRun(ctx, id))(t)
	if !run.Resumed || run.PermissionMode != model.PermissionReadOnly {
		t.Fatalf("run %+v", run)
	}
	if q := taskNow(t, o, id).Question; q.Pending != "Since when?" || q.PendingFrom != "Lead manage" || q.Answered || q.TakenOver {
		t.Fatalf("before it was asked %+v", q)
	}
	w.later(t, 0)
	w.settled(t, id)
	if got := w.fake.lastPrompt(); !strings.Contains(got, "Since when?") {
		t.Errorf("the session heard %q", got)
	}
	if q := taskNow(t, o, id).Question; q.Pending != "" {
		t.Errorf("still to ask %+v", q)
	}
	w.says(t, id, "Since the first commit.")
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
	if n := len(tasksIn(t, o, w.project.ID)); n != 1 {
		t.Errorf("%d tasks", n)
	}
	if n := len(must(o.st.ListRuns(ctx, id))(t)); n != 2 {
		t.Errorf("%d runs", n)
	}
}

// When the session cannot go on, a new task gets the question and the answer
// before it.
func TestANextQuestionInANewTask(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	o, ctx := w.o, t.Context()
	first := w.ask(t, "Where?", nil)
	w.says(t, first, theAnswer)
	w.later(t, 2*questionQuiet)
	w.closed(t, first)

	// Its worktree goes a day after it ended, by the ordinary path.
	run := must(o.st.LatestRun(ctx, first))(t)
	o.cleanQuestions(ctx, time.Now().Add(questionKeep/2))
	if _, err := os.Stat(run.WorktreePath); err != nil {
		t.Fatalf("cleaned up too soon: %v", err)
	}
	o.cleanQuestions(ctx, time.Now().Add(2*questionKeep))
	if _, err := os.Stat(run.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("the worktree stays: %v", err)
	}
	if strings.Contains(gitOutput(t, w.project.Path, "branch", "--list"), run.Branch) || !taskNow(t, o, first).Question.Cleaned {
		t.Errorf("the branch %s stays", run.Branch)
	}

	next := w.ask(t, "Who calls it?", map[string]any{"task_id": first})
	task := taskNow(t, o, next)
	if next == first || task.Question.Follows != first || task.PermissionMode != model.PermissionReadOnly {
		t.Fatalf("task %s, %+v", next, task.Question)
	}
	for _, want := range []string{"Who calls it?", "Where?", "src/export.go:42"} {
		if !strings.Contains(task.Prompt, want) {
			t.Errorf("the brief lacks %q", want)
		}
	}

	// One that a person took over is theirs: the next goes elsewhere too.
	w.says(t, next, theAnswer)
	o.personActsIn(ctx, next)
	if third := w.ask(t, "And why?", map[string]any{"task_id": next}); third == next {
		t.Error("it went to the person's conversation")
	}
}

// A worktree with changes in it is never cleaned up.
func TestAChangedWorktreeStays(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	o, ctx := w.o, t.Context()
	id := w.ask(t, "Where?", nil)
	run := must(o.st.LatestRun(ctx, id))(t)
	kept := filepath.Join(run.WorktreePath, "new.txt")
	writeTestFile(t, kept, "x\n")
	if _, err := o.MarkDone(ctx, id); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		o.cleanQuestions(ctx, time.Now().Add(time.Duration(i+2)*questionKeep))
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("its change is gone: %v", err)
	}
	if taskNow(t, o, id).Question.Cleaned {
		t.Error("it counts as cleaned up")
	}
}

// A session that cannot be resumed answers the next question in a fresh one,
// whose brief has the earlier answers.
func TestANextQuestionWhenTheResumeFails(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	o, ctx := w.o, t.Context()
	id := w.ask(t, "Where?", nil)
	w.says(t, id, theAnswer)
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
	w.fake.mu.Lock()
	w.fake.failResume = true
	w.fake.mu.Unlock()
	if got := startedID(t, actingTurn(t, o, chatOwner, w.thread, askCall(w.project.ID, "Who calls it?", map[string]any{"task_id": id}))[0]); got != id {
		t.Fatalf("it went to %s", got)
	}
	w.settled(t, id)
	run := must(o.st.LatestRun(ctx, id))(t)
	got := w.fake.lastPrompt()
	if run.Resumed || run.PermissionMode != model.PermissionReadOnly || !strings.Contains(got, "Who calls it?") || !strings.Contains(got, "src/export.go:42") {
		t.Fatalf("run %+v heard %q", run, got)
	}
	prompts := w.fake.promptCount()
	w.later(t, 0)
	if q := taskNow(t, o, id).Question; q.Pending != "" || w.fake.promptCount() != prompts {
		t.Fatalf("asked twice: %+v", q)
	}
	w.says(t, id, "`src/api.go:7` does.")
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
}

// A server that restarts between the answer and the end closes the question
// then, and tells the thread once.
func TestAQuestionSurvivesARestart(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	id := w.ask(t, "Where?", nil)
	w.says(t, id, theAnswer)
	old, run := w.o, must(w.o.st.LatestRun(t.Context(), id))(t)
	old.Close()

	client, err := herdr.New(herdr.Config{Session: "test", Socket: w.fake.socket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	w.o = New(Deps{Config: *old.conf(), Store: old.st, Bus: events.New(), Herdr: client, Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()})})
	stubScratchpadCleanup(w.o)
	w.o.wt = old.wt
	t.Cleanup(w.o.Close)
	w.hold(t)
	w.fake.setSnapshot(herdr.Snapshot{
		Agents:     []herdr.Agent{{PaneID: run.PaneID, WorkspaceID: run.WorkspaceID, Agent: "claude", AgentStatus: "idle", Session: &herdr.AgentSession{Value: "sess_1"}}},
		Workspaces: []herdr.Workspace{{WorkspaceID: run.WorkspaceID, Label: WorkspaceLabel(id)}},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := w.o.StartReconcile(ctx); err != nil {
		t.Fatal(err)
	}
	w.settled(t, id)
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
	var asked [][]turnText
	listening(w.o, &asked)
	w.news.pass()
	w.news.pass(time.Hour)
	if auto := automatic(w.news.view(chatOwner, w.thread)); len(auto) != 1 || newsOf(auto[0]) != "Where? answered" {
		t.Fatalf("automatic turns %+v", auto)
	}
}

// A person who reopens a question that was closed has it from then on: Delta
// Agent no longer closes it.
func TestAPersonTakesAQuestionOver(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	o, ctx := w.o, t.Context()
	id := w.ask(t, "Where?", nil)
	w.says(t, id, theAnswer)
	w.later(t, 2*questionQuiet)
	w.closed(t, id)
	w.fake.setStatus("idle")
	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	w.settled(t, id)
	w.says(t, id, theAnswer)
	w.later(t, 2*questionQuiet)
	w.heldFor(t, id, model.QuestionHeldPerson)
	if run := must(o.st.LatestRun(ctx, id))(t); run.PermissionMode != model.PermissionReadOnly {
		t.Errorf("reopened in %q", run.PermissionMode)
	}
}

// So does one who changes the question before it starts.
func TestAPersonEditsAQuestion(t *testing.T) {
	w := newStartWorld(t).withRepo(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, askCall(w.project.ID, "Who calls it?", nil))[0])
	title, brief := "Who calls the export?", "Change the export instead."
	if _, err := o.EditTask(ctx, id, EditTaskInput{Title: &title}); err != nil || taskNow(t, o, id).Question.TakenOver {
		t.Errorf("another title takes it over: %v", err)
	}
	if _, err := o.EditTask(ctx, id, EditTaskInput{Prompt: &brief}); err != nil {
		t.Fatal(err)
	}
	if task := taskNow(t, o, id); !task.Question.TakenOver || task.PermissionMode != model.PermissionReadOnly {
		t.Errorf("with another brief %+v in %s", task.Question, task.PermissionMode)
	}
}

// A question that a person closes is done as any task, and is not said to be
// answered by the rule.
func TestAPersonClosesAQuestion(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	id := w.ask(t, "Where?", nil)
	if _, err := w.o.MarkDone(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	w.later(t, time.Hour)
	if task := taskNow(t, w.o, id); task.Status != model.TaskDone || task.Question.Answered {
		t.Fatalf("%s, %+v", task.Status, task.Question)
	}
	w.news.pass()
	if auto := automatic(w.news.view(chatOwner, w.thread)); len(auto) != 0 {
		t.Errorf("news %+v", auto)
	}
}

// The end belongs to the turn that was judged: a reply that was answered in
// the meantime is another one.
func TestAQuestionClosesInTheJudgedTurn(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	id := w.ask(t, "Where is the export?", nil)
	w.says(t, id, theAnswer)
	run, turn, settled := w.o.settledTurn(id)
	if !settled {
		t.Fatal("the turn did not settle")
	}
	w.o.closeQuestion(t.Context(), *taskNow(t, w.o, id), run, turn-1)
	w.heldFor(t, id, "")
	w.later(t, time.Minute)
	w.closed(t, id)
}

// What answers a question is no work: an agent on Autopilot does not merge it
// or mark it done.
func TestAutopilotFinishesNoQuestion(t *testing.T) {
	w := newQuestionWorld(t, newGitRepo(t), nil)
	w.thread = agentThread(t, w.o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	createCheck(t, w.o, w.project.ID, "unit", "true", testCheckTimeoutSeconds, false)
	id := w.ask(t, "Where is the export?", nil)
	actingTurn(t, w.o, chatOwner, w.thread, toolCall{finishTaskName, map[string]any{"task_id": id}})
	if got := taskNow(t, w.o, id); got.Status != model.TaskReview || len(eventsOf(t, w.o.st, id, "worktree.merged")) != 0 {
		t.Fatalf("the question is %s", got.Status)
	}
	p, err := w.o.actionPerson(t.Context(), chatOwner, w.thread)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.o.finishableBy(t.Context(), p, id); err == nil || !strings.Contains(err.Error(), "only answers a question") {
		t.Errorf("refused with %v", err)
	}
	w.says(t, id, theAnswer)
	w.later(t, time.Minute)
	w.closed(t, id)
}
