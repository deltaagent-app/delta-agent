package orchestrator

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// lastSubtaskCreated is the CreatedAt createTestSubtask gave last.
var lastSubtaskCreated time.Time

// nextSubtaskCreated returns now to the millisecond the store keeps, or one
// millisecond past the previous subtask when that is later. Subtasks list
// by created_at, then id, so two created in the same millisecond would
// otherwise come back in id order instead of creation order.
func nextSubtaskCreated() time.Time {
	at := time.Now().UTC().Truncate(time.Millisecond)
	if !at.After(lastSubtaskCreated) {
		at = lastSubtaskCreated.Add(time.Millisecond)
	}
	lastSubtaskCreated = at
	return at
}

// createTestSubtask stores a subtask of parentID in status, created after
// every subtask stored before it. Nothing is published, so only an explicit
// followSubtasks reacts to it.
func createTestSubtask(t *testing.T, st *store.Store, id, parentID, key string, status model.TaskStatus) {
	t.Helper()
	err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: "sub " + key, Prompt: "do " + key, RepoPath: t.TempDir(),
		AgentKind: "claude", Status: status, ParentID: parentID, SubtaskKey: key,
		CreatedByTaskID: parentID, CreatedAt: nextSubtaskCreated(),
	})
	if err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
}

func setStatus(t *testing.T, st *store.Store, id string, status model.TaskStatus) {
	t.Helper()
	if err := st.SetTaskStatus(context.Background(), id, status, ""); err != nil {
		t.Fatalf("SetTaskStatus(%s): %v", id, err)
	}
}

func subtaskEvents(t *testing.T, st *store.Store, id string) []model.TimelineEvent {
	t.Helper()
	var out []model.TimelineEvent
	for _, ev := range eventsOf(t, st, id, "agent.status") {
		if ev.Payload["reason"] == "subtasks" {
			out = append(out, ev)
		}
	}
	return out
}

// A parent whose turn settles while its subtasks are open waits for them,
// and settles into review once the last one has settled or ended. A retried
// subtask holds it again. A follow-up, which is not a subtask, never does.
func TestSettleWaitsForOpenSubtasks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const parent = "tsk_parent"
	createTestTask(t, st, parent, model.TaskRunning)
	seedLive(o, parent, model.TaskRunning)
	createTestSubtask(t, st, "tsk_sub_a", parent, "a", model.TaskRunning)
	createTestSubtask(t, st, "tsk_sub_b", parent, "b", model.TaskQueued)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_followup", Title: "follow-up", Prompt: "more", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskRunning, ParentID: parent,
	}); err != nil {
		t.Fatal(err)
	}

	if err := o.transition(parent, model.TaskReview, model.RunRunning, ""); err != nil {
		t.Fatalf("transition: %v", err)
	}
	if got := liveStatus(o, parent); got != model.TaskWaiting {
		t.Fatalf("settle with open subtasks = %s, want waiting", got)
	}
	if got := taskStatus(t, st, parent); got != model.TaskWaiting {
		t.Fatalf("stored status = %s, want waiting", got)
	}

	// One settles, one is still queued: the parent keeps waiting.
	setStatus(t, st, "tsk_sub_a", model.TaskReview)
	o.followSubtasks(ctx, parent)
	if got := liveStatus(o, parent); got != model.TaskWaiting {
		t.Fatalf("with a queued subtask left = %s, want waiting", got)
	}

	// The last one ends: review, recorded with its reason.
	setStatus(t, st, "tsk_sub_b", model.TaskStopped)
	o.followSubtasks(ctx, parent)
	if got := liveStatus(o, parent); got != model.TaskReview {
		t.Fatalf("all subtasks settled = %s, want review", got)
	}
	if evs := subtaskEvents(t, st, parent); len(evs) != 1 || evs[0].Payload["to"] != "review" {
		t.Fatalf("timeline = %+v", evs)
	}

	// A retried subtask holds the parent again, until it settles.
	setStatus(t, st, "tsk_sub_a", model.TaskRunning)
	o.followSubtasks(ctx, parent)
	if got := liveStatus(o, parent); got != model.TaskWaiting {
		t.Fatalf("retried subtask = %s, want waiting", got)
	}
	setStatus(t, st, "tsk_sub_a", model.TaskFailed)
	o.followSubtasks(ctx, parent)
	if got := liveStatus(o, parent); got != model.TaskReview {
		t.Fatalf("failed subtask = %s, want review", got)
	}
	if evs := subtaskEvents(t, st, parent); len(evs) != 3 || evs[1].Payload["to"] != "waiting" {
		t.Fatalf("timeline = %+v", evs)
	}

	// Steady state: nothing moves, nothing is recorded.
	o.followSubtasks(ctx, parent)
	if evs := subtaskEvents(t, st, parent); len(evs) != 3 {
		t.Fatalf("steady follow recorded %d events, want 3", len(evs))
	}
}

// A parent mid-turn is left alone, and a wait on background work stays the
// tailer's to settle.
func TestFollowSubtasksLeavesOtherWorkAlone(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()

	const busy = "tsk_busy"
	createTestTask(t, st, busy, model.TaskRunning)
	seedLive(o, busy, model.TaskRunning)
	createTestSubtask(t, st, "tsk_busy_sub", busy, "a", model.TaskRunning)
	o.followSubtasks(ctx, busy)
	if got := liveStatus(o, busy); got != model.TaskRunning {
		t.Fatalf("parent mid-turn = %s, want running", got)
	}

	const bg = "tsk_bg"
	createTestTask(t, st, bg, model.TaskWaiting)
	seedLive(o, bg, model.TaskWaiting)
	o.mu.Lock()
	o.active[bg].background = []model.BackgroundJob{devServer(time.Now())}
	o.mu.Unlock()
	createTestSubtask(t, st, "tsk_bg_sub", bg, "a", model.TaskReview)
	o.followSubtasks(ctx, bg)
	if got := liveStatus(o, bg); got != model.TaskWaiting {
		t.Fatalf("parent with background work = %s, want waiting", got)
	}

	// The job ended moments ago: the grace is the tailer's.
	o.mu.Lock()
	o.active[bg].background = nil
	o.active[bg].backgroundIdleSince = time.Now()
	o.mu.Unlock()
	o.followSubtasks(ctx, bg)
	if got := liveStatus(o, bg); got != model.TaskWaiting {
		t.Fatalf("inside the background grace = %s, want waiting", got)
	}
}

// The tailer never ends a wait into review while a subtask is open, and
// records no move it did not make.
func TestSyncBackgroundWaitsForSubtasks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const id = "tsk_bg_subtasks"
	createTestTask(t, st, id, model.TaskWaiting)
	seedLive(o, id, model.TaskWaiting)
	createTestSubtask(t, st, "tsk_bg_subtasks_a", id, "a", model.TaskNeedsInput)
	o.mu.Lock()
	o.active[id].backgroundIdleSince = time.Now().Add(-2 * backgroundSettleGrace)
	o.mu.Unlock()
	src := &fakeBackgroundSource{}

	o.syncBackground(ctx, id, "run_"+id, src)
	if got := liveStatus(o, id); got != model.TaskWaiting {
		t.Fatalf("status = %s, want waiting while a subtask needs input", got)
	}
	if evs := backgroundEvents(t, st, id); len(evs) != 0 {
		t.Fatalf("timeline = %+v, want no move", evs)
	}

	setStatus(t, st, "tsk_bg_subtasks_a", model.TaskReview)
	o.syncBackground(ctx, id, "run_"+id, src)
	if got := liveStatus(o, id); got != model.TaskReview {
		t.Fatalf("status = %s, want review once the subtask settled", got)
	}
}

// Deleting the last open subtask (a queued one) releases its parent.
func TestDeletedSubtaskReleasesParent(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	const parent = "tsk_del_parent"
	createTestTask(t, st, parent, model.TaskWaiting)
	seedLive(o, parent, model.TaskWaiting)
	createTestSubtask(t, st, "tsk_del_sub", parent, "a", model.TaskQueued)

	if _, err := o.DeleteTask(ctx, "tsk_del_sub"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	waitTaskStatus(t, st, parent, model.TaskReview)
}

// Delta Agent never closes an automation task before the subtasks its agent
// delegated have ended, even when they have settled in review.
func TestAutomationParentWaitsForItsSubtasks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_auto_parent", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})
	createTestSubtask(t, st, "tsk_auto_sub", "tsk_auto_parent", "a", model.TaskReview)

	o.closeAutomationTasks(ctx, time.Now())
	if got := taskStatus(t, st, "tsk_auto_parent"); got != model.TaskReview {
		t.Fatalf("parent with a subtask in review = %s, want review", got)
	}

	setStatus(t, st, "tsk_auto_sub", model.TaskDone)
	o.closeAutomationTasks(ctx, time.Now())
	if got := taskStatus(t, st, "tsk_auto_parent"); got != model.TaskDone {
		t.Fatalf("parent once its subtask is done = %s, want done", got)
	}
}

// The task list carries each parent's whole family, also when its search
// leaves the subtasks themselves out, so a waiting parent's row can say
// what it waits on.
func TestListTasksLinksSubtasks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_list_parent", model.TaskWaiting)
	createTestSubtask(t, st, "tsk_list_a", "tsk_list_parent", "build", model.TaskRunning)
	createTestSubtask(t, st, "tsk_list_b", "tsk_list_parent", "docs", model.TaskReview)
	sent := time.Now().UTC().Truncate(time.Millisecond)
	if err := st.MarkHandedBack(ctx, []string{"tsk_list_b"}, sent); err != nil {
		t.Fatalf("MarkHandedBack: %v", err)
	}
	createTestTask(t, st, "tsk_list_plain", model.TaskRunning)

	// The search names the parent only: its subtasks are not on the list.
	views, err := o.ListTasks(ctx, store.TaskFilter{Query: "tsk_list_parent"})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	if len(views) != 1 || views[0].ID != "tsk_list_parent" {
		t.Fatalf("searched list = %d rows, want the parent alone", len(views))
	}
	subs := views[0].Subtasks
	if len(subs) != 2 || subs[0].ID != "tsk_list_a" || subs[0].Status != model.TaskRunning ||
		subs[1].ID != "tsk_list_b" || subs[1].Status != model.TaskReview || subs[1].Key != "docs" {
		t.Fatalf("parent subtasks = %+v", subs)
	}
	if subs[0].HandedBackAt != nil || subs[1].HandedBackAt == nil || !subs[1].HandedBackAt.Equal(sent) {
		t.Fatalf("handbacks = %v, %v; want only the second, at %v", subs[0].HandedBackAt, subs[1].HandedBackAt, sent)
	}
	if subs[0].Profile != nil {
		t.Fatalf("list subtask carries a profile: %+v", subs[0].Profile)
	}

	all, err := o.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	for _, v := range all {
		if v.ID != "tsk_list_parent" && len(v.Subtasks) != 0 {
			t.Fatalf("%s lists subtasks it did not delegate: %+v", v.ID, v.Subtasks)
		}
	}
}

// The board links subtasks to their parent both ways: a parent lists its
// subtasks wherever they are on the board, and each subtask (on the board
// or in the queue) names its parent, also when the parent is not listed.
func TestDashboardLinksSubtasks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()
	withRun := func(id string) {
		t.Helper()
		if err := st.CreateRun(ctx, model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
			Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
		}); err != nil {
			t.Fatalf("CreateRun %s: %v", id, err)
		}
	}
	createTestTask(t, st, "tsk_dash_parent", model.TaskWaiting)
	withRun("tsk_dash_parent")
	createTestSubtask(t, st, "tsk_dash_running", "tsk_dash_parent", "running", model.TaskRunning)
	withRun("tsk_dash_running")
	createTestSubtask(t, st, "tsk_dash_queued", "tsk_dash_parent", "queued", model.TaskQueued)
	// A parent the board does not list (stopped) still names its subtask.
	createTestTask(t, st, "tsk_dash_gone", model.TaskStopped)
	createTestSubtask(t, st, "tsk_dash_orphan", "tsk_dash_gone", "late", model.TaskReview)
	withRun("tsk_dash_orphan")
	createTestTask(t, st, "tsk_dash_plain", model.TaskRunning)
	withRun("tsk_dash_plain")

	d, err := o.Dashboard(ctx, "")
	if err != nil {
		t.Fatalf("Dashboard: %v", err)
	}
	find := func(list []model.DashboardRun, id string) model.DashboardRun {
		t.Helper()
		for _, r := range list {
			if r.TaskID == id {
				return r
			}
		}
		t.Fatalf("%s is not on the board", id)
		return model.DashboardRun{}
	}

	parent := find(d.Active, "tsk_dash_parent")
	if len(parent.Subtasks) != 2 || parent.Subtasks[0].ID != "tsk_dash_running" ||
		parent.Subtasks[0].Status != model.TaskRunning || parent.Subtasks[1].Status != model.TaskQueued {
		t.Fatalf("parent subtasks = %+v", parent.Subtasks)
	}
	if parent.ParentID != "" || parent.SubtaskKey != "" {
		t.Fatalf("parent marked as a subtask: %+v", parent)
	}
	sub := find(d.Active, "tsk_dash_running")
	if sub.ParentID != "tsk_dash_parent" || sub.SubtaskKey != "running" || sub.ParentTitle != "test tsk_dash_parent" {
		t.Fatalf("subtask link = %q %q %q", sub.ParentID, sub.SubtaskKey, sub.ParentTitle)
	}
	orphan := find(d.NeedsInput, "tsk_dash_orphan")
	if orphan.ParentTitle != "test tsk_dash_gone" {
		t.Fatalf("subtask of an unlisted parent: parent title = %q", orphan.ParentTitle)
	}
	if plain := find(d.Active, "tsk_dash_plain"); plain.ParentID != "" || len(plain.Subtasks) != 0 {
		t.Fatalf("plain task = %+v", plain)
	}
	var queued *model.TaskSummary
	for i := range d.Queued {
		if d.Queued[i].ID == "tsk_dash_queued" {
			queued = &d.Queued[i]
		}
	}
	if queued == nil || queued.ParentTitle != "test tsk_dash_parent" {
		t.Fatalf("queued subtask = %+v", queued)
	}
}

// The task list names the parent of every subtask on it, also when a filter
// left the parent out. A follow-up is not a subtask and stays unnamed.
func TestListTasksNamesSubtaskParents(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_list_parent", model.TaskWaiting)
	createTestSubtask(t, st, "tsk_list_sub", "tsk_list_parent", "copy", model.TaskRunning)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_list_follow", Title: "sub follow-up", Prompt: "again", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskQueued, ParentID: "tsk_list_parent",
	}); err != nil {
		t.Fatalf("CreateTask follow-up: %v", err)
	}

	titles := func(f store.TaskFilter) map[string]string {
		t.Helper()
		list, err := o.ListTasks(ctx, f)
		if err != nil {
			t.Fatalf("ListTasks: %v", err)
		}
		out := make(map[string]string, len(list))
		for _, v := range list {
			out[v.ID] = v.ParentTitle
		}
		return out
	}

	all := titles(store.TaskFilter{})
	if all["tsk_list_sub"] != "test tsk_list_parent" {
		t.Fatalf("subtask beside its parent: parent title = %q", all["tsk_list_sub"])
	}
	if all["tsk_list_parent"] != "" || all["tsk_list_follow"] != "" {
		t.Fatalf("parent or follow-up named a parent: %+v", all)
	}

	// The search matches the subtask and the follow-up, not the parent.
	found := titles(store.TaskFilter{Query: "sub "})
	if _, listed := found["tsk_list_parent"]; listed {
		t.Fatalf("the filter kept the parent: %+v", found)
	}
	if found["tsk_list_sub"] != "test tsk_list_parent" {
		t.Fatalf("subtask without its parent: parent title = %q", found["tsk_list_sub"])
	}
	if found["tsk_list_follow"] != "" {
		t.Fatalf("follow-up named as a subtask: %q", found["tsk_list_follow"])
	}
}
