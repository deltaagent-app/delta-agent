package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

const whichFormat = "I can export it.\n\nWhich format do you want?\n\n- CSV\n- PDF"

// says makes the agent answer the next turns with these words, or fail on "".
func says(o *Orchestrator, reply string) {
	o.turns.run = func(context.Context, []turnText, func(string)) (string, *model.Usage, error) {
		if reply == "" {
			return "", nil, errors.New("no answer")
		}
		return reply, nil, nil
	}
}

// writes sends a message of the owner and waits for what comes of it.
func writes(t *testing.T, o *Orchestrator, owner, thread, reply string) {
	t.Helper()
	waitTurnSlots(t, o)
	says(o, reply)
	if _, err := o.StartThreadTurn(t.Context(), owner, thread, newTestKey(), "Go on.", 0); err != nil {
		t.Fatal(err)
	}
	settledTurns(t, o, owner, thread)
	waitTurnSlots(t, o)
}

// inWork gives a task a status as Work does: the status, its timeline event and
// the publish.
func inWork(t *testing.T, o *Orchestrator, id string, status model.TaskStatus) {
	t.Helper()
	time.Sleep(2 * time.Millisecond) // the clock of the store counts milliseconds
	setTask(t, o, id, status)
	o.timeline(t.Context(), id, "", "task.status", map[string]any{"to": status})
	o.publish(events.TaskUpdated, id, "", 0)
}

func threadNow(t *testing.T, o *Orchestrator, owner, thread string) model.AgentThread {
	t.Helper()
	v, err := o.GetThread(t.Context(), owner, thread)
	if err != nil {
		t.Fatal(err)
	}
	// The list and its counts say the same.
	list, err := o.ListThreads(t.Context(), owner, ThreadQuery{Archived: v.Archived})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Threads, func(l model.AgentThread) bool { return l.ID == thread })
	if i < 0 || mustJSON(t, list.Threads[i]) != mustJSON(t, v.AgentThread) {
		t.Fatalf("the list says %s, the thread %s", mustJSON(t, list.Threads), mustJSON(t, v.AgentThread))
	}
	n := 0
	for _, l := range list.Threads {
		if l.State == model.ThreadNeedsYou {
			n++
		}
	}
	if !v.Archived && list.NeedsYou.Total != n {
		t.Fatalf("%d counted, %d in the list", list.NeedsYou.Total, n)
	}
	return v.AgentThread
}

// stateOf is a thread's state, with its reasons in order when it needs them.
func stateOf(t *testing.T, o *Orchestrator, owner, thread string) string {
	t.Helper()
	th := threadNow(t, o, owner, thread)
	if th.NeedsYou == nil {
		return th.State
	}
	n := th.NeedsYou
	if th.State != model.ThreadNeedsYou || n.Count != 1+len(n.Others) || n.Since.IsZero() {
		t.Fatalf("%s: %+v", th.State, n)
	}
	out := []string{n.Reason}
	last := n.Since
	for _, r := range n.Others {
		if r.Since.Before(last) {
			t.Fatalf("%s waits longer than the reason before it: %+v", r.Reason, n)
		}
		last = r.Since
		out = append(out, r.Reason)
	}
	return strings.Join(out, ", ")
}

func wantState(t *testing.T, o *Orchestrator, owner, thread, when, want string) {
	t.Helper()
	if got := stateOf(t, o, owner, thread); got != want {
		t.Fatalf("%s: %q, want %q", when, got, want)
	}
}

func handled(t *testing.T, o *Orchestrator, owner, thread string) {
	t.Helper()
	th := threadNow(t, o, owner, thread)
	if th.NeedsYou == nil || th.NeedsYou.Handle == "" {
		t.Fatalf("nothing to mark as handled: %+v", th.NeedsYou)
	}
	if _, err := o.HandleThread(t.Context(), owner, thread, th.NeedsYou.Handle); err != nil {
		t.Fatal(err)
	}
	// Twice is fine: another device was first.
	if _, err := o.HandleThread(t.Context(), owner, thread, th.NeedsYou.Handle); err != nil {
		t.Fatalf("again: %v", err)
	}
}

// Every reason that a thread itself gives, from its start to each of its ends.
func TestThreadNeedsYouForItself(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	want := func(when, state string) { t.Helper(); wantState(t, o, chatOwner, thread, when, state) }
	want("a new thread", model.ThreadRecent)

	writes(t, o, chatOwner, thread, whichFormat)
	want("a reply with answers to choose from", model.NeedsReply)
	want("the same, after it was read", model.NeedsReply)
	writes(t, o, chatOwner, thread, "Done, as CSV.")
	want("answered", model.ThreadRecent)
	writes(t, o, chatOwner, thread, whichFormat)
	handled(t, o, chatOwner, thread)
	want("handled", model.ThreadRecent)
	writes(t, o, chatOwner, thread, whichFormat)
	want("the same question in a new reply", model.NeedsReply)

	writes(t, o, chatOwner, thread, "")
	want("a failed reply", model.NeedsReplyFailed)
	old := threadNow(t, o, chatOwner, thread).NeedsYou.Handle
	writes(t, o, chatOwner, thread, "")
	want("failed again", model.NeedsReplyFailed)
	if _, err := o.HandleThread(ctx, chatOwner, thread, old); !errors.Is(err, ErrConflict) {
		t.Fatalf("a failure that passed: %v", err)
	}
	handled(t, o, chatOwner, thread)
	want("handled", model.ThreadRecent)
	writes(t, o, chatOwner, thread, "")
	writes(t, o, chatOwner, thread, "There it is.")
	want("retried", model.ThreadRecent)

	for _, decision := range []string{"accept", "reject"} {
		actingTurn(t, o, chatOwner, thread, createIssueCall(w.project.ID, "Look into it, "+decision))
		want("a proposed action", model.NeedsApproval)
		if h := threadNow(t, o, chatOwner, thread).NeedsYou.Handle; h != "" {
			t.Fatalf("an approval can be marked as handled: %q", h)
		}
		act := lastAction(t, o, chatOwner, thread)
		must(decide(t, o, chatOwner, thread, act.ID, decision))(t)
		want(decision, model.ThreadRecent)
	}

	plan := drafted(t, o, chatOwner, thread, draftCall(w.project.ID, planItemOf("cart", "The cart")))
	want("a plan", model.NeedsPlan)
	if th := threadNow(t, o, chatOwner, thread); th.NeedsYou.Handle != "" {
		t.Fatalf("a plan can be marked as handled: %+v", th.NeedsYou)
	}
	if err := o.DiscardThreadPlan(ctx, chatOwner, thread, plan.ID); err != nil {
		t.Fatal(err)
	}
	want("discarded", model.ThreadRecent)
	approved(t, o, chatOwner, thread, drafted(t, o, chatOwner, thread, draftCall(w.project.ID, planItemOf("cart", "The cart"))), false)
	want("approved", model.ThreadRecent)

	for _, handle := range []string{"", "reply:1", "task:tsk_none:1", "nonsense"} {
		if _, err := o.HandleThread(ctx, chatOwner, thread, handle); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrConflict) {
			t.Errorf("handled %q: %v", handle, err)
		}
	}
}

// Every reason a started task gives, each ended in Work, where nobody looks at
// the thread.
func TestThreadNeedsYouForItsTasks(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	l := holdFollowUpLoop(t, o)
	o.timing.followUpQuiet, o.timing.followUpWait = time.Hour, time.Hour // no automatic turns
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	id := startTasks(t, o, chatOwner, thread, w.project.ID, "Export")[0]
	want := func(when, state string) { t.Helper(); wantState(t, o, chatOwner, thread, when, state) }
	want("queued", model.ThreadWorking)
	for _, s := range []model.TaskStatus{model.TaskStarting, model.TaskRunning, model.TaskWaiting} {
		inWork(t, o, id, s)
		want(string(s), model.ThreadWorking)
	}

	// What it waits for is what Work's card shows.
	shows := func(d *model.Dialog, spend bool) {
		task := must(o.st.GetTask(t.Context(), id))(t)
		ar := &activeRun{task: *task, run: model.Run{ID: "run_1", TaskID: id, AgentKind: "claude"}, dialog: d}
		ar.spend.paused = spend
		o.mu.Lock()
		o.active[id] = ar
		o.mu.Unlock()
	}
	inWork(t, o, id, model.TaskNeedsInput)
	want("it asks something nobody could read", model.NeedsInput)
	shows(&model.Dialog{ID: "f00d", Question: "Do you want to proceed?", Request: &model.DialogRequest{}}, false)
	want("a permission prompt", model.NeedsPermission)
	shows(nil, true)
	want("a spend limit", model.NeedsSpendLimit)
	if n := threadNow(t, o, chatOwner, thread).NeedsYou; n.Handle != "" || n.Task == nil || n.Task.ID != id || n.Task.Title != "Export" || n.Task.Status != model.TaskNeedsInput {
		t.Fatalf("it says %+v", n)
	}
	o.mu.Lock()
	delete(o.active, id)
	o.mu.Unlock()
	inWork(t, o, id, model.TaskRunning)
	want("answered in Work", model.ThreadWorking)

	inWork(t, o, id, model.TaskReview)
	want("ready for review", model.NeedsReview)
	if h := threadNow(t, o, chatOwner, thread).NeedsYou.Handle; h != "" {
		t.Fatalf("a review can be marked as handled: %q", h)
	}
	inWork(t, o, id, model.TaskRunning)
	want("sent back in Work", model.ThreadWorking)
	inWork(t, o, id, model.TaskReview)
	inWork(t, o, id, model.TaskDone)
	want("marked done in Work", model.ThreadRecent)

	inWork(t, o, id, model.TaskFailed)
	want("failed", model.NeedsTaskFailed)
	inWork(t, o, id, model.TaskQueued)
	want("retried in Work", model.ThreadWorking)
	inWork(t, o, id, model.TaskFailed)
	handled(t, o, chatOwner, thread)
	want("handled", model.ThreadRecent)
	inWork(t, o, id, model.TaskQueued)
	inWork(t, o, id, model.TaskFailed)
	want("failed again", model.NeedsTaskFailed)
	inWork(t, o, id, model.TaskStopped)
	want("stopped in Work", model.ThreadRecent)

	inWork(t, o, id, model.TaskFailed)
	want("before it is deleted", model.NeedsTaskFailed)
	l.pass()
	if _, err := o.DeleteTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	want("deleted in Work", model.ThreadRecent)
}

// A question of a task's agent, answered on its card in Work, and one whose
// answer waits for approval in the thread: the same question counts once.
func TestThreadNeedsYouForAQuestion(t *testing.T) {
	o, fake, project := startWork(t)
	holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, project.ID)
	id := asksIn(t, o, fake, chatOwner, thread, project.ID, colourQuestion())
	wantState(t, o, chatOwner, thread, "a question", model.NeedsQuestion)
	actingTurn(t, o, chatOwner, thread, answerCall(o, id, map[string]any{"text": "Purple"}))
	if act := lastAction(t, o, chatOwner, thread); act.State != model.ActionWaiting {
		t.Fatalf("the answer is %+v", act)
	}
	wantState(t, o, chatOwner, thread, "with an answer to approve", model.NeedsQuestion)
	two := 2
	if err := o.AnswerDialog(t.Context(), id, DialogAnswer{DialogID: o.taskWaitsFor(id).dialog.ID, Option: &two}); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, o.st, id, model.TaskReview)
	if got := stateOf(t, o, chatOwner, thread); strings.Contains(got, model.NeedsQuestion) || !strings.Contains(got, model.NeedsReview) {
		t.Fatalf("answered in Work: %q", got)
	}
}

// Of several reasons the one that waited longest shows, with how many there
// are, and each ends by itself.
func TestThreadWithSeveralReasons(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	ids := startTasks(t, o, chatOwner, thread, w.project.ID, "One", "Two", "Three")
	inWork(t, o, ids[1], model.TaskFailed)
	time.Sleep(2 * time.Millisecond)
	inWork(t, o, ids[0], model.TaskReview)
	time.Sleep(2 * time.Millisecond)
	writes(t, o, chatOwner, thread, whichFormat)
	want := func(when, state string) { t.Helper(); wantState(t, o, chatOwner, thread, when, state) }
	want("three, and one that works", "task_failed, review, reply")
	n := threadNow(t, o, chatOwner, thread).NeedsYou
	if n.Count != 3 || n.Task.ID != ids[1] || n.Others[0].Task.ID != ids[0] || n.Others[1].Task != nil {
		t.Fatalf("%+v", n)
	}
	// One behind the first can be marked too.
	if _, err := o.HandleThread(t.Context(), chatOwner, thread, n.Others[1].Handle); err != nil {
		t.Fatal(err)
	}
	want("the reply is handled", "task_failed, review")
	inWork(t, o, ids[1], model.TaskQueued)
	want("the failed one is retried", "review")
	inWork(t, o, ids[0], model.TaskDone)
	want("the other is done", model.ThreadWorking)
	inWork(t, o, ids[1], model.TaskDone)
	inWork(t, o, ids[2], model.TaskDone)
	want("all are done", model.ThreadRecent)
}

// Who loses a project sees nothing of its tasks, and who may only look at it is
// not asked to act.
func TestThreadStateWithoutAccess(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	l := holdFollowUpLoop(t, o)
	o.timing.followUpQuiet, o.timing.followUpWait = time.Hour, time.Hour
	grant := func(role string) model.ProjectGrant { return model.ProjectGrant{ProjectID: w.project.ID, Role: role} }
	cas := limitedPerson(t, o, userauth.RoleOperator, grant(userauth.RoleOperator))
	may := func(grants ...model.ProjectGrant) {
		t.Helper()
		if _, err := o.UpdateUser(t.Context(), cas, UpdateUserInput{Projects: &grants}); err != nil {
			t.Fatal(err)
		}
	}
	thread := agentThread(t, o, cas, model.AutonomyManage, w.project.ID)
	ids := startTasks(t, o, cas, thread, w.project.ID, "Secret plan", "Secret work")
	inWork(t, o, ids[0], model.TaskReview)
	wantState(t, o, cas, thread, "with the project", model.NeedsReview)

	may()
	wantState(t, o, cas, thread, "without it", model.ThreadRecent)
	list := must(o.ListThreads(t.Context(), cas, ThreadQuery{}))(t)
	if raw := mustJSON(t, list); strings.Contains(raw, "Secret") || strings.Contains(raw, ids[0]) || list.NeedsYou.Total != 0 {
		t.Fatalf("it still tells of the task: %s", raw)
	}
	at := threadNow(t, o, cas, thread).LastActivityAt
	time.Sleep(2 * time.Millisecond)
	inWork(t, o, ids[1], model.TaskFailed)
	l.pass()
	wantState(t, o, cas, thread, "a failure without it", model.ThreadRecent)
	if now := threadNow(t, o, cas, thread).LastActivityAt; !now.Equal(at) {
		t.Fatalf("news out of reach moved it from %s to %s", at, now)
	}
	may(grant(userauth.RoleViewer))
	wantState(t, o, cas, thread, "as a viewer of it", model.ThreadRecent)
	may(grant(userauth.RoleOperator))
	wantState(t, o, cas, thread, "with it again", "review, task_failed")
}

// The state is what is stored, so a restart changes nothing, a mark included.
func TestThreadStateSurvivesARestart(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	starter := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	ids := startTasks(t, o, chatOwner, starter, w.project.ID, "One", "Two")
	inWork(t, o, ids[0], model.TaskFailed)
	handled(t, o, chatOwner, starter)
	inWork(t, o, ids[1], model.TaskReview)
	actingTurn(t, o, chatOwner, thread, createIssueCall(w.project.ID, "Look into it"))
	waitTurnSlots(t, o)
	before := mustJSON(t, must(o.ListThreads(t.Context(), chatOwner, ThreadQuery{}))(t))
	if !strings.Contains(before, model.NeedsReview) || !strings.Contains(before, model.NeedsApproval) {
		t.Fatal(before)
	}
	o.Close()
	next := New(Deps{Config: *o.conf(), Store: o.st, Bus: events.New()})
	t.Cleanup(next.Close)
	holdFollowUpLoop(t, next)
	if after := mustJSON(t, must(next.ListThreads(t.Context(), chatOwner, ThreadQuery{}))(t)); after != before {
		t.Fatalf("after a restart\n%s\nbefore\n%s", after, before)
	}
}

// A change in Work reaches the open pages of the thread's owner, once per
// change that shows.
func TestWorkChangesReachTheThread(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	l := holdFollowUpLoop(t, o)
	o.timing.followUpQuiet, o.timing.followUpWait = time.Hour, time.Hour
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	id := startTasks(t, o, chatOwner, thread, w.project.ID, "One")[0]
	l.pass()
	seen, stop := o.bus.Subscribe()
	defer stop()
	told := func() (n int) {
		for {
			select {
			case e := <-seen:
				if e.Type == events.ThreadUpdated && e.ThreadID == thread && e.ThreadOwner == chatOwner {
					n++
				}
			default:
				return n
			}
		}
	}
	told()
	for _, s := range []model.TaskStatus{model.TaskRunning, model.TaskReview, model.TaskRunning, model.TaskFailed, model.TaskDone} {
		inWork(t, o, id, s)
		l.pass()
		if told() == 0 {
			t.Errorf("nobody heard of %s", s)
		}
	}
	inWork(t, o, id, model.TaskRunning)
	l.pass()
	told()
	o.publish(events.TaskUpdated, id, "", 0) // a running task changes all the time
	l.pass()
	if n := told(); n != 0 {
		t.Errorf("told %d times of nothing", n)
	}
	inWork(t, o, id, model.TaskStopped)
	l.pass()
	told()
	if _, err := o.DeleteTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	l.pass()
	if told() == 0 {
		t.Error("nobody heard that it was deleted")
	}
}

func idsOf(list *model.ThreadList) (ids []string) {
	for _, t := range list.Threads {
		ids = append(ids, t.ID)
	}
	return ids
}

// Only a message or news of a task moves a thread up.
func TestOnlyActivityMovesAThreadUp(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	l := holdFollowUpLoop(t, o)
	o.timing.followUpQuiet, o.timing.followUpWait = time.Hour, time.Hour
	list := func() []string { t.Helper(); return idsOf(must(o.ListThreads(ctx, chatOwner, ThreadQuery{}))(t)) }
	var ids []string
	for range 3 {
		thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
		writes(t, o, chatOwner, thread, "Fine.")
		time.Sleep(2 * time.Millisecond)
		ids = append([]string{thread}, ids...)
	}
	if got := list(); !slices.Equal(got, ids) {
		t.Fatalf("%v, want %v", got, ids)
	}
	oldest := ids[2]
	at := threadNow(t, o, chatOwner, oldest).LastActivityAt
	yes, no, title := true, false, "Another name"
	for name, change := range map[string]func() error{
		"rename": func() error { _, err := o.UpdateThread(ctx, chatOwner, oldest, ThreadPatch{Title: &title}); return err },
		"archive": func() error {
			_, err := o.UpdateThread(ctx, chatOwner, oldest, ThreadPatch{Archived: &yes})
			return err
		},
		"read": func() error { _, err := o.GetThread(ctx, chatOwner, oldest); return err },
	} {
		if err := change(); err != nil {
			t.Fatal(name, err)
		}
	}
	if got := list(); !slices.Equal(got, ids[:2]) {
		t.Fatalf("archived: %v", got)
	}
	if _, err := o.UpdateThread(ctx, chatOwner, oldest, ThreadPatch{Archived: &no}); err != nil {
		t.Fatal(err)
	}
	if got := list(); !slices.Equal(got, ids) {
		t.Fatalf("restored: %v, want %v", got, ids)
	}
	if th := threadNow(t, o, chatOwner, oldest); !th.LastActivityAt.Equal(at) || !th.UpdatedAt.After(at) {
		t.Fatalf("active at %s, was %s; updated at %s", th.LastActivityAt, at, th.UpdatedAt)
	}

	writes(t, o, chatOwner, oldest, whichFormat)
	at = threadNow(t, o, chatOwner, oldest).LastActivityAt
	time.Sleep(2 * time.Millisecond)
	handled(t, o, chatOwner, oldest)
	if th := threadNow(t, o, chatOwner, oldest); !th.LastActivityAt.Equal(at) {
		t.Fatal("marking as handled is activity")
	}
	if got := list(); got[0] != oldest {
		t.Fatalf("after a message: %v", got)
	}

	task := startTasks(t, o, chatOwner, ids[1], w.project.ID, "One")[0]
	waitTurnSlots(t, o)
	writes(t, o, chatOwner, ids[0], "Fine.")
	inWork(t, o, task, model.TaskFailed)
	l.pass()
	handled(t, o, chatOwner, ids[1])
	if got := list(); got[0] != ids[1] {
		t.Fatalf("after news of a task: %v, want %s first", got, ids[1])
	}
}

// Pages never hide a thread that needs the person, a filter still counts the
// others, and following the pages gives each of the rest once.
func TestThreadPagesAndFilter(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	holdFollowUpLoop(t, o)
	var needs, rest []string
	add := func(reply string) string {
		th := must(o.CreateThread(ctx, chatOwner, fmt.Sprintf("Thread %d", len(needs)+len(rest))))(t)
		writes(t, o, chatOwner, th.ID, reply)
		time.Sleep(2 * time.Millisecond)
		return th.ID
	}
	for i := range 9 {
		if i%3 == 0 {
			needs = append(needs, add(whichFormat)) // the longest waiting first
		} else {
			rest = append([]string{add("Fine.")}, rest...)
		}
	}
	other := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	writes(t, o, chatOwner, other, whichFormat)
	agent := threadNow(t, o, chatOwner, other).AgentID

	var got []string
	q := ThreadQuery{Agent: BuiltinAgentID, Limit: 2}
	for page := 0; ; page++ {
		list := must(o.ListThreads(ctx, chatOwner, q))(t)
		if c := list.NeedsYou; c.Total != 4 || c.OtherAgents != 1 || c.Agents[BuiltinAgentID] != 3 || c.Agents[agent] != 1 {
			t.Fatalf("counts %+v", c)
		}
		if page == 0 && len(list.Threads) != 5 {
			t.Fatalf("%d threads on the first page", len(list.Threads))
		}
		got = append(got, idsOf(list)...)
		if q.Cursor = list.NextCursor; q.Cursor == "" {
			break
		}
	}
	if want := append(slices.Clone(needs), rest...); !slices.Equal(got, want) {
		t.Fatalf("pages\n%v, want\n%v", got, want)
	}
	for name, c := range map[string]struct {
		q           ThreadQuery
		threads     int
		total, away int
	}{
		"all":       {ThreadQuery{}, 10, 4, 0},
		"one agent": {ThreadQuery{Agent: agent}, 1, 4, 3},
		"no agent":  {ThreadQuery{Agent: "tag_none"}, 0, 4, 4},
		"a search":  {ThreadQuery{Q: "Thread 1"}, 1, 4, 0},
		"archived":  {ThreadQuery{Archived: true}, 0, 4, 0},
	} {
		list := must(o.ListThreads(ctx, chatOwner, c.q))(t)
		if len(list.Threads) != c.threads || list.NeedsYou.Total != c.total || list.NeedsYou.OtherAgents != c.away || list.NextCursor != "" {
			t.Errorf("%s: %d threads, %+v", name, len(list.Threads), list.NeedsYou)
		}
	}
	for _, bad := range []ThreadQuery{{Limit: maxThreadPage + 1}, {Limit: -1}, {Cursor: "nonsense"}} {
		if _, err := o.ListThreads(ctx, chatOwner, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	yes := true
	if _, err := o.UpdateThread(ctx, chatOwner, other, ThreadPatch{Archived: &yes}); err != nil {
		t.Fatal(err)
	}
	if list := must(o.ListThreads(ctx, chatOwner, ThreadQuery{}))(t); list.NeedsYou.Total != 3 {
		t.Errorf("an archived thread counts: %+v", list.NeedsYou)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(mustJSON(t, must(o.ListThreads(ctx, "usr_none", ThreadQuery{}))(t))), &raw); err != nil || string(raw["threads"]) != "[]" {
		t.Errorf("without threads: %s, %v", raw, err)
	}
}
