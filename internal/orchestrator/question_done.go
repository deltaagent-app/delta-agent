package orchestrator

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// How a question about the code ends (task_question.go).
//
// Its answer goes to the thread that asked, so nobody has a review to do: the
// server marks it done. This is a rule of its own beside the one for
// automations (automation_done.go), and as narrow. All of it has to hold:
//
//   - an agent of Agent mode started the task as a question;
//   - it and every run of it was in read_only;
//   - its turn settled, stayed quiet for questionQuiet, and ended with an
//     answer: the agent's own words after the last message it got;
//   - what it read is as it was: a worktree on its commit without changes, a
//     shared checkout on the same commit with the same content;
//   - no person wrote in it, pressed keys, answered a dialog, edited its brief
//     or opened it again;
//   - it has no subtasks, no background work and no next question waiting.
//
// Anything else leaves it in review with the reason in it, in its conversation
// and on its timeline. A folder without git cannot be compared, so its question
// always ends that way. A new turn starts the judgement over, except once a
// person has the conversation.
//
// The loop also asks a next question once the session it goes on in is back,
// and removes the worktree of a question some time after it ended.

const (
	questionTick = 2 * time.Second
	// questionQuiet is how long the turn must have been settled with nothing
	// read from its transcript. It covers the last words of the answer, and
	// background work that is only read a moment after the turn.
	questionQuiet = 8 * time.Second
	// questionPatience is how long what may still come right is waited for: an
	// answer the transcript has not shown, git that does not answer, a session
	// that does not take the next question.
	questionPatience = time.Minute
	// questionKeep is how long the worktree of a question that ended stays for
	// a next question. questionCleanEvery is how often it is looked at.
	questionKeep       = 24 * time.Hour
	questionCleanEvery = 10 * time.Minute
	questionGitTimeout = 20 * time.Second

	// eventQuestionHeld is the timeline row of a question left in review.
	eventQuestionHeld = "task.question_held"
)

var (
	msgQuestionDone = i18n.Define("server.status.questionDone",
		"Marked done by Delta Agent: the question is answered and nothing changed in {reads, select, worktree {its worktree} other {the folder}}.",
		"Status line in the conversation of a task that answered a question about the code.")
	msgQuestionHeld = i18n.Define("server.status.questionHeld",
		"Delta Agent did not close this question: {reason, select, "+
			"mode {it did not run in read-only the whole time} "+
			"subtasks {it has subtasks} "+
			"no_answer {its turn ended without an answer} "+
			"changed {the code changed while it ran} "+
			"no_git {its folder has no git, so nobody can say for certain that nothing changed} "+
			"other {Delta Agent could not check that nothing changed}}. Look at it and mark it done.",
		"Status line in the conversation of a task that answers a question about the code, which waits for a person.")
)

// questionHeldWords is msgQuestionHeld for an agent.
func questionHeldWords(reason string) string {
	switch reason {
	case model.QuestionHeldPerson:
		return "the person took its conversation over"
	case model.QuestionHeldMode:
		return "it did not run in read-only the whole time"
	case model.QuestionHeldSubtasks:
		return "it has subtasks"
	case model.QuestionHeldNoAnswer:
		return "its turn ended without an answer"
	case model.QuestionHeldChanged:
		return "the code changed while it ran"
	case model.QuestionHeldNoGit:
		return "its folder has no git, so nobody can say for certain that nothing changed; the answer is on its card"
	}
	return "it could not be checked that nothing changed; the answer is on its card"
}

// questionLoop is the state of the loop.
type questionLoop struct {
	once sync.Once
	// mu runs one pass at a time and guards the rest: when worktrees were
	// last looked at, and when to try one again that could not be removed.
	mu      sync.Mutex
	cleaned time.Time
	retry   map[string]time.Time
}

func (o *Orchestrator) startQuestionLoop() {
	o.questions.once.Do(func() {
		go func() {
			ticker := time.NewTicker(questionTick)
			defer ticker.Stop()
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case now := <-ticker.C:
					o.questionPass(o.schedCtx, now)
				}
			}
		}()
	})
}

// questionPass is one round of the loop.
func (o *Orchestrator) questionPass(ctx context.Context, now time.Time) {
	o.questions.mu.Lock()
	defer o.questions.mu.Unlock()
	o.settleQuestions(ctx, now)
	o.cleanQuestions(ctx, now)
}

// settleQuestions looks at every question whose turn has settled. Only live
// runs count: marking one done ends its agent. The caller holds questions.mu,
// as tests do to keep the loop still.
func (o *Orchestrator) settleQuestions(ctx context.Context, now time.Time) {
	o.mu.Lock()
	var ids []string
	for id, ar := range o.active {
		if ar.task.IsQuestion() && ar.task.Status == model.TaskReview {
			ids = append(ids, id)
		}
	}
	o.mu.Unlock()
	for _, id := range ids {
		if ctx.Err() != nil || o.isClosed() {
			return
		}
		task, err := o.st.GetTask(ctx, id)
		if err != nil || !task.IsQuestion() || task.Status != model.TaskReview {
			continue
		}
		o.settleQuestion(ctx, *task, now)
	}
}

func (o *Orchestrator) settleQuestion(ctx context.Context, task model.Task, now time.Time) {
	live, ok := o.autoDoneLive(task.ID)
	ran, turn, settled := o.settledTurn(task.ID)
	if !ok || !settled || ran.ID != live.run.ID {
		return
	}
	q, run, quiet := task.Question, live.run, now.Sub(live.quietSince)
	if q.Pending != "" {
		o.askNext(ctx, task, run, quiet)
		return
	}
	// The tailer reads nothing while the secrets key is locked. What was held
	// stays held, but an answer can still come in late.
	if q.TakenOver || quiet < questionQuiet || o.maskBlocked(ctx, task.ProjectID) ||
		q.Held != "" && q.Held != model.QuestionHeldNoAnswer {
		return
	}
	held, err := o.questionVerdict(ctx, task, run)
	if err != nil {
		o.log.Debug("question: judge", "task", task.ID, "err", err)
		return
	}
	switch held {
	case "":
		o.closeQuestion(ctx, task, run, turn)
		return
	case q.Held:
		return
	case model.QuestionHeldNoAnswer, model.QuestionHeldNotCompared:
		if quiet < questionPatience {
			return
		}
	}
	o.holdQuestion(ctx, task, run, held)
}

// questionVerdict is why the settled turn of a question does not close it, ""
// when it does. Who has the conversation, and what still runs, was checked.
func (o *Orchestrator) questionVerdict(ctx context.Context, task model.Task, run model.Run) (string, error) {
	runs, err := o.st.ListRuns(ctx, task.ID)
	if err != nil {
		return "", err
	}
	if task.PermissionMode != model.PermissionReadOnly ||
		slices.ContainsFunc(runs, func(r model.Run) bool { return r.PermissionMode != model.PermissionReadOnly }) {
		return model.QuestionHeldMode, nil
	}
	subs, err := o.st.ListSubtasks(ctx, task.ID)
	if err != nil {
		return "", err
	}
	if len(subs) > 0 {
		return model.QuestionHeldSubtasks, nil
	}
	answered, err := o.st.QuestionAnswered(ctx, run.ID)
	if err != nil {
		return "", err
	}
	if !answered {
		return model.QuestionHeldNoAnswer, nil
	}
	ctx, cancel := context.WithTimeout(ctx, questionGitTimeout)
	defer cancel()
	return o.questionChanged(ctx, task, run), nil
}

// questionChanged compares what a question read with what it is now, "" when
// nothing changed. Ignored files do not count.
func (o *Orchestrator) questionChanged(ctx context.Context, task model.Task, run model.Run) string {
	q := task.Question
	dir, commit := task.RepoPath, q.Commit
	switch q.Reads {
	case model.QuestionWorktree:
		dir, commit = run.WorktreePath, run.BaseCommit
	case model.QuestionCheckout:
	case model.QuestionFolder:
		return model.QuestionHeldNoGit
	default:
		return model.QuestionHeldNotCompared
	}
	g, err := o.gitFor(task)
	if err != nil || dir == "" || commit == "" {
		return model.QuestionHeldNotCompared
	}
	st, err := g.Status(ctx, dir)
	switch {
	case err != nil || !st.Git:
		return model.QuestionHeldNotCompared
	case st.Head != commit:
		return model.QuestionHeldChanged
	case q.Reads == model.QuestionWorktree:
		if hasChanges(st) {
			return model.QuestionHeldChanged
		}
		return ""
	}
	// A shared checkout can have had changes before: compare its content.
	tree, err := o.snapshotFor(ctx, task)
	switch {
	case err != nil || run.BaseTree == "":
		return model.QuestionHeldNotCompared
	case tree != run.BaseTree:
		return model.QuestionHeldChanged
	}
	return ""
}

// hasChanges reports whether a checkout differs from its commit.
func hasChanges(st *model.GitStatus) bool {
	return st.Truncated || slices.ContainsFunc(st.Entries, func(e model.GitPathStatus) bool {
		return e.Status != model.GitIgnored
	})
}

// closeQuestion marks a question done, in the turn that was judged and no
// other.
func (o *Orchestrator) closeQuestion(ctx context.Context, task model.Task, run model.Run, turn int64) {
	// The row says answered before the task is done, so whoever sees it done
	// knows that no person did it. It refuses a question a person took over
	// since it was read.
	ok, err := o.st.CloseTaskQuestion(ctx, task.ID)
	if err != nil || !ok {
		o.log.Debug("question: close", "task", task.ID, "closed", ok, "err", err)
		return
	}
	event := map[string]any{"by": "question"}
	if task.Question.Commit != "" {
		event["commit"] = task.Question.Commit
	}
	if _, err := o.MarkDoneWithOptions(ctx, task.ID, MarkDoneOptions{expect: model.TaskReview, only: &turnRef{run.ID, turn}, event: event}); err != nil {
		// A message won the race: its turn is judged when it settles.
		o.log.Debug("question: mark done", "task", task.ID, "err", err)
		if err := o.st.PatchTaskQuestion(context.WithoutCancel(ctx), task.ID, store.TaskQuestionPatch{Answered: new(false)}); err != nil {
			o.log.Warn("question: open again", "task", task.ID, "err", err)
		}
		return
	}
	o.appendRunStatus(ctx, task.ID, run.ID, msgQuestionDone, i18n.Args{"reads": task.Question.Reads})
}

// holdQuestion leaves a question in review and says why.
func (o *Orchestrator) holdQuestion(ctx context.Context, task model.Task, run model.Run, reason string) {
	if err := o.st.PatchTaskQuestion(ctx, task.ID, store.TaskQuestionPatch{Held: &reason}); err != nil {
		o.log.Warn("question: hold", "task", task.ID, "err", err)
		return
	}
	o.timeline(ctx, task.ID, run.ID, eventQuestionHeld, map[string]any{"reason": reason})
	o.appendRunStatus(ctx, task.ID, run.ID, msgQuestionHeld, i18n.Args{"reason": reason})
	// Its thread hears of it now (followUpEvent).
	o.publish(events.TaskUpdated, task.ID, run.ID, 0)
}

// askNext gives the agent of a question the next one, once its session is
// back. A fresh session got it with its brief (questionHandoff). Until the
// agent has it the row keeps it, so a restart loses nothing; the message in
// the conversation keeps it from being asked twice.
func (o *Orchestrator) askNext(ctx context.Context, task model.Task, run model.Run, quiet time.Duration) {
	q, asked := task.Question, !run.Resumed
	if !asked {
		n, err := o.st.CountUserText(ctx, run.ID)
		if err != nil {
			return
		}
		asked = n > 0
	}
	gaveUp := false
	if !asked {
		text := q.Pending
		if q.PendingFrom != "" {
			text = agentMessage(q.PendingFrom, text)
		}
		sender := context.WithValue(ctx, actingAgentKey{}, cmp.Or(q.PendingFrom, "Delta Agent"))
		if _, err := o.sendMessage(sender, task.ID, text, nil, nil, false, false); err != nil {
			o.log.Info("question: ask the next one", "task", task.ID, "err", err)
			if n, cerr := o.st.CountUserText(ctx, run.ID); cerr != nil || n == 0 {
				if quiet < questionPatience {
					return
				}
				gaveUp = true
			}
		}
	}
	if err := o.st.PatchTaskQuestion(ctx, task.ID, store.TaskQuestionPatch{Pending: new(""), PendingFrom: new("")}); err != nil {
		o.log.Warn("question: asked the next one", "task", task.ID, "err", err)
		return
	}
	if gaveUp {
		o.holdQuestion(ctx, task, run, model.QuestionHeldNoAnswer)
	}
}

// cleanQuestions removes the worktrees of questions that ended a while ago,
// the way a person cleans up a task's and never by force: one with changes or
// commits in it stays. It tries such a one again a day later. The caller holds
// questions.mu.
func (o *Orchestrator) cleanQuestions(ctx context.Context, now time.Time) {
	l := &o.questions
	if now.Sub(l.cleaned) < questionCleanEvery {
		return
	}
	l.cleaned = now
	ids, err := o.st.EndedQuestions(ctx, now.Add(-questionKeep), 200)
	if err != nil {
		o.log.Debug("question: list ended ones", "err", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil || o.isClosed() {
			return
		}
		if now.Before(l.retry[id]) {
			continue
		}
		if err := o.cleanQuestion(ctx, id); err != nil {
			o.log.Info("question: worktree stays", "task", id, "err", err)
			if l.retry == nil {
				l.retry = map[string]time.Time{}
			}
			l.retry[id] = now.Add(questionKeep)
			continue
		}
		delete(l.retry, id)
		if err := o.st.PatchTaskQuestion(ctx, id, store.TaskQuestionPatch{Cleaned: new(true)}); err != nil {
			o.log.Warn("question: cleaned up", "task", id, "err", err)
		}
	}
}

func (o *Orchestrator) cleanQuestion(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, worktreeCreateTimeout)
	defer cancel()
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		return err
	}
	run, err := o.taskWorktreeRun(ctx, *task)
	if err != nil {
		return err
	}
	if strings.TrimSpace(run.Branch) != "" {
		// Its branch holds nothing of its own, so it goes too.
		if _, err = o.CleanupBranch(ctx, BranchCleanupInput{
			ProjectID: task.ProjectID, RunnerID: task.RunnerID, Repo: task.RepoPath,
			Branch: run.Branch, Base: run.BaseBranch, RemoveWorktree: true, DeleteBranch: true,
		}); err == nil {
			return nil
		}
		o.log.Debug("question: branch stays", "task", id, "branch", run.Branch, "err", err)
	}
	_, err = o.CleanupTask(ctx, id, false)
	return err
}
