package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// TestEditRefusedOnceAdmitted is the race with queue admission: a task the
// scheduler has reserved, or that is starting, cannot be edited or deleted,
// and a scheduler pass that read the queue before an edit admits nothing.
func TestEditRefusedOnceAdmitted(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_race", model.TaskQueued)

	for name, reserve := range map[string]func(){
		"admitted": func() { o.admitted["tsk_race"] = "/repo" },
		"starting": func() { o.starting["tsk_race"] = &startAttempt{repo: "/repo"} },
	} {
		o.mu.Lock()
		reserve()
		o.mu.Unlock()
		if _, err := o.EditTask(ctx, "tsk_race", EditTaskInput{Prompt: strp("changed")}); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s: EditTask = %v, want a conflict", name, err)
		}
		if _, err := o.DeleteTask(ctx, "tsk_race"); !errors.Is(err, ErrConflict) {
			t.Fatalf("%s: DeleteTask = %v, want a conflict", name, err)
		}
		o.mu.Lock()
		delete(o.admitted, "tsk_race")
		delete(o.starting, "tsk_race")
		o.mu.Unlock()
	}
	if got, _ := st.GetTask(ctx, "tsk_race"); got.Prompt != "do the thing" {
		t.Fatalf("a refused edit changed the prompt to %q", got.Prompt)
	}

	// A pass that read the queue before the edit must not admit from it.
	epoch := o.currentQueueEpoch()
	queued, err := st.QueuedTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued[0].AutoStart = true
	if _, err := o.EditTask(ctx, "tsk_race", EditTaskInput{Prompt: strp("changed")}); err != nil {
		t.Fatalf("EditTask: %v", err)
	}
	admitted, stale, err := o.admitQueued(ctx, epoch, queued, nil, nil, nil)
	if err != nil {
		t.Fatalf("admitQueued stale pass: %v", err)
	}
	if !stale || len(admitted) != 0 {
		t.Fatalf("stale pass admitted %v (stale=%v)", admitted, stale)
	}
	if _, ok := o.admitted["tsk_race"]; ok {
		t.Fatal("stale pass left a reservation behind")
	}
	// A fresh pass admits as usual.
	admitted, stale, err = o.admitQueued(ctx, o.currentQueueEpoch(), queued, nil, nil, nil)
	if err != nil {
		t.Fatalf("admitQueued fresh pass: %v", err)
	}
	if stale || len(admitted) != 1 {
		t.Fatalf("fresh pass admitted %v (stale=%v)", admitted, stale)
	}
}

func TestEditQueuedTaskFieldsAndRename(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_edit", model.TaskQueued)
	createTestTask(t, st, "tsk_other", model.TaskDone)

	sub, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()

	view, err := o.EditTask(ctx, "tsk_edit", EditTaskInput{
		Title: strp("  New title "), Prompt: strp("a new brief"), Autostart: boolp(true),
		DependsOn: strp("tsk_other"),
	})
	if err != nil {
		t.Fatalf("EditTask: %v", err)
	}
	if view.Title != "New title" || view.Prompt != "a new brief" || !view.AutoStart || view.DependsOn != "tsk_other" {
		t.Fatalf("edited view = %+v", view.Task)
	}
	if n := eventTypes(t, st, "tsk_edit")[eventTaskEdited]; n != 1 {
		t.Fatalf("task.edited events = %d, want 1", n)
	}
	select {
	case ev := <-sub:
		if ev.Type != events.TaskUpdated || ev.TaskID != "tsk_edit" {
			t.Fatalf("published %+v, want task.updated", ev)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("no task.updated notification")
	}

	// A no-op patch writes nothing.
	if _, err := o.EditTask(ctx, "tsk_edit", EditTaskInput{Prompt: strp("a new brief")}); err != nil {
		t.Fatal(err)
	}
	if n := eventTypes(t, st, "tsk_edit")[eventTaskEdited]; n != 1 {
		t.Fatalf("a no-op edit wrote an event (%d)", n)
	}

	// Validation matches creation.
	for name, in := range map[string]EditTaskInput{
		"empty title":   {Title: strp(" ")},
		"empty prompt":  {Prompt: strp("")},
		"self":          {DependsOn: strp("tsk_edit")},
		"missing dep":   {DependsOn: strp("tsk_nope")},
		"autostart mix": {Autostart: boolp(true), AutoStart: boolp(false)},
		"bad profile":   {ProfileID: strp("prf_nope")},
	} {
		if _, err := o.EditTask(ctx, "tsk_edit", in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: EditTask = %v, want invalid", name, err)
		}
	}

	// A cycle through depends_on is refused.
	if err := st.SetTaskStatus(ctx, "tsk_other", model.TaskQueued, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := o.EditTask(ctx, "tsk_other", EditTaskInput{DependsOn: strp("tsk_edit")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("cyclic dependency = %v, want invalid", err)
	}

	// Once the task has left the queue only the title can change.
	if err := st.SetTaskStatus(ctx, "tsk_edit", model.TaskReview, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := o.EditTask(ctx, "tsk_edit", EditTaskInput{Prompt: strp("too late")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("edit of a review task = %v, want a conflict", err)
	}
	view, err = o.EditTask(ctx, "tsk_edit", EditTaskInput{Title: strp("Renamed")})
	if err != nil || view.Title != "Renamed" {
		t.Fatalf("rename = %+v, %v", view, err)
	}
	if n := eventTypes(t, st, "tsk_edit")[eventTaskRenamed]; n != 1 {
		t.Fatalf("task.renamed events = %d, want 1", n)
	}
}

// TestEditRerendersContext checks the snapshot follows the inputs it was
// rendered from, and that an edit of one input keeps the others.
func TestEditRerendersContext(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	one, err := o.CreateSkill(ctx, project.ID, SkillInput{Name: strp("Skill One"), WhenToUse: strp("when one"), Instructions: strp("step one")})
	if err != nil {
		t.Fatal(err)
	}
	two, err := o.CreateSkill(ctx, project.ID, SkillInput{Name: strp("Skill Two"), WhenToUse: strp("when two"), Instructions: strp("step two")})
	if err != nil {
		t.Fatal(err)
	}
	attached, err := o.CreateSkill(ctx, project.ID, SkillInput{Name: strp("Attached Skill"), WhenToUse: strp("when attached"), Instructions: strp("step attached")})
	if err != nil {
		t.Fatal(err)
	}
	ops := testAgent(t, o, project.ID, model.AgentProfile{
		Name: "Ops", Role: "Backend engineer", Instructions: "Keep it simple.",
	}, attached.ID)

	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "build it", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), SkillIDs: []string{one.ID}, kept: keptOf(t, o, ops.ID),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if !strings.Contains(view.Context, "Skill One") || !strings.Contains(view.Context, "Attached Skill") {
		t.Fatalf("context lacks a skill:\n%s", view.Context)
	}
	if view.ContextInputs == nil || len(view.ContextInputs.SkillIDs) != 1 {
		t.Fatalf("context inputs = %+v", view.ContextInputs)
	}

	// A brief-only edit leaves the snapshot alone.
	before := view.Context
	view, err = o.EditTask(ctx, view.ID, EditTaskInput{Prompt: strp("build it well")})
	if err != nil || view.Context != before {
		t.Fatalf("brief edit changed the context: %v", err)
	}

	// Swapping the pick drops the old skill, adds the new one and keeps the
	// settings the task was started with.
	view, err = o.EditTask(ctx, view.ID, EditTaskInput{SkillIDs: &[]string{two.ID}})
	if err != nil {
		t.Fatalf("EditTask skills: %v", err)
	}
	if strings.Contains(view.Context, "Skill One") || !strings.Contains(view.Context, "Skill Two") {
		t.Fatalf("skill swap context:\n%s", view.Context)
	}
	if !strings.Contains(view.Context, "Attached Skill") || !strings.Contains(view.Context, "You are Ops") {
		t.Fatalf("skill swap lost the kept settings:\n%s", view.Context)
	}
	if view.ContextInputs == nil || view.ContextInputs.Kept == nil || view.ContextInputs.SkillIDs[0] != two.ID {
		t.Fatalf("after the swap: inputs %+v", view.ContextInputs)
	}

	// Taking the settings off renders again without them and keeps the pick.
	view, err = o.EditTask(ctx, view.ID, EditTaskInput{ProfileID: strp("")})
	if err != nil {
		t.Fatalf("EditTask without the settings: %v", err)
	}
	if strings.Contains(view.Context, "You are Ops") || strings.Contains(view.Context, "Attached Skill") ||
		!strings.Contains(view.Context, "Skill Two") {
		t.Fatalf("context without the settings:\n%s", view.Context)
	}
	if view.ContextInputs == nil || view.ContextInputs.Kept != nil {
		t.Fatalf("inputs without the settings: %+v", view.ContextInputs)
	}
}

// A rubric that came with the kept settings goes with them; one that was
// picked for the task stays.
func TestEditWithoutKeptSettingsDropsTheirRubric(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	rubric := func(name string) string {
		r, err := o.CreateRubric(ctx, project.ID, RubricInput{Name: strp(name), Criteria: &[]string{name + " holds"}})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	theirs, picked := rubric("Theirs"), rubric("Picked")
	ops := testAgent(t, o, project.ID, model.AgentProfile{Name: "Ops", Role: "Backend engineer", RubricID: theirs})

	for _, c := range []struct{ name, pick, before, after string }{
		{"came with the settings", "", theirs, ""},
		{"picked for the task", picked, picked, picked},
	} {
		view, err := o.CreateTask(ctx, CreateTaskInput{
			Prompt: "build it", ProjectID: project.ID, AgentKind: "claude",
			Autostart: boolp(false), RubricID: c.pick, kept: keptOf(t, o, ops.ID),
		})
		if err != nil {
			t.Fatalf("%s: CreateTask: %v", c.name, err)
		}
		if view.RubricID != c.before {
			t.Fatalf("%s: rubric = %q, want %q", c.name, view.RubricID, c.before)
		}
		view, err = o.EditTask(ctx, view.ID, EditTaskInput{ProfileID: strp("")})
		if err != nil {
			t.Fatalf("%s: EditTask: %v", c.name, err)
		}
		if view.RubricID != c.after || (len(view.Rubric) > 0) != (c.after != "") {
			t.Errorf("%s: without the settings the rubric is %q %v, want %q", c.name, view.RubricID, view.Rubric, c.after)
		}
	}
}

func TestDeleteTaskRules(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_running", model.TaskRunning)
	if _, err := o.DeleteTask(ctx, "tsk_running"); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete running = %v, want a conflict", err)
	}

	// A queued dependant blocks the delete with task_in_use.
	createTestTask(t, st, "tsk_dep", model.TaskDone)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_waiter", Title: "w", Prompt: "w", RepoPath: t.TempDir(), AgentKind: "claude",
		Status: model.TaskQueued, DependsOn: "tsk_dep",
	}); err != nil {
		t.Fatal(err)
	}
	var inUse *TaskInUseError
	if _, err := o.DeleteTask(ctx, "tsk_dep"); !errors.As(err, &inUse) || !errors.Is(err, ErrConflict) {
		t.Fatalf("delete with a dependant = %v, want TaskInUseError", err)
	}

	// A worktree still on disk blocks the delete with worktree_exists.
	createTestTask(t, st, "tsk_wt", model.TaskStopped)
	wt := t.TempDir()
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_wt", TaskID: "tsk_wt", Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunEnded, WorktreePath: wt, Branch: "platform/tsk_wt", StartedAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	var wtErr *WorktreeExistsError
	if _, err := o.DeleteTask(ctx, "tsk_wt"); !errors.As(err, &wtErr) || wtErr.Path != wt {
		t.Fatalf("delete with a worktree = %v, want WorktreeExistsError", err)
	}
	if !strings.Contains(wtErr.Error(), "/cleanup") {
		t.Fatalf("the refusal does not say how to clean up: %s", wtErr.Error())
	}

	// A queued task goes, with a notification; then its dependency can too.
	sub, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()
	before := o.currentQueueEpoch()
	res, err := o.DeleteTask(ctx, "tsk_waiter")
	if err != nil || !res.Deleted || res.ID != "tsk_waiter" {
		t.Fatalf("delete queued = %+v, %v", res, err)
	}
	if o.currentQueueEpoch() == before {
		t.Fatal("deleting a queued task did not void in-flight scheduler passes")
	}
	select {
	case ev := <-sub:
		if ev.Type != events.TaskDeleted || ev.TaskID != "tsk_waiter" {
			t.Fatalf("published %+v, want task.deleted", ev)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("no task.deleted notification")
	}
	if _, err := o.DeleteTask(ctx, "tsk_dep"); err != nil {
		t.Fatalf("delete after the dependant left: %v", err)
	}
	if _, err := o.GetTask(ctx, "tsk_dep"); !errors.Is(err, store.ErrNotFound) && !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTask after delete = %v, want not found", err)
	}
}

func TestDeleteTaskRefusesUninspectableWorktree(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_wt_unreadable", model.TaskStopped)
	parent := t.TempDir()
	wt := filepath.Join(parent, "worktree")
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(wt, "unmerged.txt")
	if err := os.WriteFile(marker, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_wt_unreadable", TaskID: "tsk_wt_unreadable", Attempt: 1,
		HerdrSession: "test", AgentKind: "claude", Status: model.RunEnded,
		WorktreePath: wt, Branch: "platform/unreadable", StartedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := os.Stat(wt); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 parent = %v, want permission denied", err)
	}

	var wtErr *WorktreeExistsError
	if _, err := o.DeleteTask(ctx, "tsk_wt_unreadable"); !errors.As(err, &wtErr) ||
		!errors.Is(err, ErrConflict) || wtErr.Path != wt || wtErr.Branch != "platform/unreadable" ||
		!errors.Is(wtErr.Err, os.ErrPermission) {
		t.Fatalf("delete with an uninspectable worktree = %v, want WorktreeExistsError with permission cause", err)
	}
	if !strings.Contains(wtErr.Error(), "could not be inspected") {
		t.Fatalf("the refusal does not explain the inspection failure: %s", wtErr.Error())
	}
	if _, err := st.GetTask(ctx, "tsk_wt_unreadable"); err != nil {
		t.Fatalf("refused delete removed the task: %v", err)
	}
	if _, err := st.GetRun(ctx, "run_wt_unreadable"); err != nil {
		t.Fatalf("refused delete removed the worktree record: %v", err)
	}

	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "keep me\n" {
		t.Fatalf("worktree after refused delete = %q, %v", data, err)
	}
}

func TestDeleteTaskKeepsIssueActivity(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	issue, _, err := st.CreateIssue(ctx, model.Issue{ProjectID: project.ID, Title: "Fix it", Status: model.IssueTodo}, "ATL")
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "fix it", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), IssueID: issue.ID,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.DeleteTask(ctx, view.ID); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	evs, err := st.ListIssueEvents(ctx, issue.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		if e.Type == eventIssueTaskGone {
			found = true
		}
	}
	if !found {
		t.Fatalf("issue events = %+v, want %s", evs, eventIssueTaskGone)
	}
	if _, err := st.GetIssue(ctx, issue.ID); err != nil {
		t.Fatalf("the issue must survive: %v", err)
	}
}

// TestReorderChangesAdmission is the reorder end to end: with one slot, the
// task moved to the front is the one the scheduler starts.
func TestReorderChangesAdmission(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_holder", t.TempDir(), base, true, "")
	o.kickQueue()
	waitTaskStatus(t, st, "tsk_holder", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_holder")

	createQueued(t, st, "tsk_first", t.TempDir(), base.Add(time.Minute), true, "")
	createQueued(t, st, "tsk_second", t.TempDir(), base.Add(2*time.Minute), true, "")
	wakeQueue(o)

	queue, err := o.ReorderQueue(ctx, "", QueueOrderInput{TaskIDs: []string{"tsk_second", "tsk_first"}})
	if err != nil {
		t.Fatalf("ReorderQueue: %v", err)
	}
	if len(queue) != 2 || queue[0].ID != "tsk_second" || queue[0].QueuePosition != 1 {
		t.Fatalf("queue after reorder = %+v", queue)
	}
	if _, err := o.ReorderQueue(ctx, "", QueueOrderInput{TaskIDs: []string{"tsk_holder"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("reorder of a running task = %v, want a conflict", err)
	}
	if _, err := o.ReorderQueue(ctx, "", QueueOrderInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty reorder = %v, want invalid", err)
	}

	fake.setStatus("idle")
	if _, err := o.StopTask(ctx, "tsk_holder"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	// A task in review frees its slot, so both start in turn; the reordered
	// one must start first. Neither had a timeline row before its start.
	waitTaskStatus(t, st, "tsk_second", model.TaskReview)
	waitTaskStatus(t, st, "tsk_first", model.TaskReview)
	if a, b := firstEventID(t, st, "tsk_second"), firstEventID(t, st, "tsk_first"); a >= b {
		t.Fatalf("tsk_second started at event %d, after tsk_first at %d", a, b)
	}
}

// firstEventID returns the id of a task's oldest timeline row.
func firstEventID(t *testing.T, st *store.Store, taskID string) int64 {
	t.Helper()
	evs, err := st.ListEvents(context.Background(), taskID, 0)
	if err != nil || len(evs) == 0 {
		t.Fatalf("ListEvents(%s) = %d rows, %v", taskID, len(evs), err)
	}
	first := evs[0].ID
	for _, e := range evs {
		if e.ID < first {
			first = e.ID
		}
	}
	return first
}
