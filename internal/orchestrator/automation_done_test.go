package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// --- helpers ---------------------------------------------------------------

// automationTask describes a task seeded as a live run settled in review.
type automationTask struct {
	id         string
	scheduleID string
	triggerID  string
	createdBy  string
	bakeOffID  string
	rubric     []string
	// userTexts is how many user messages the run holds; 1 is the brief.
	userTexts int
	resumed   bool
	// settledAgo is how long ago the turn settled.
	settledAgo time.Duration
}

// seedAutomationTask stores the task, its run and messages, and registers the
// run as live in review, as attach would after the turn settled.
func seedAutomationTask(t *testing.T, o *Orchestrator, st *store.Store, projectID string, a automationTask) {
	t.Helper()
	ctx := context.Background()
	settled := time.Now().UTC().Add(-a.settledAgo)
	task := model.Task{
		ID: a.id, ProjectID: projectID, Title: "nightly " + a.id, Prompt: "check things",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskReview,
		ScheduleID: a.scheduleID, TriggerID: a.triggerID, CreatedByTaskID: a.createdBy,
		BakeOffID: a.bakeOffID, Rubric: a.rubric, CreatedAt: settled, UpdatedAt: settled,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask %s: %v", a.id, err)
	}
	run := model.Run{
		ID: "run_" + a.id, TaskID: a.id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: settled, LastActivityAt: settled,
		PromptDeliveryID: "seq:1", Resumed: a.resumed,
	}
	if a.resumed {
		run.PromptDeliveryID = "resumed"
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun %s: %v", a.id, err)
	}
	for i := 1; i <= a.userTexts; i++ {
		if _, err := st.AppendMessage(ctx, model.Message{
			RunID: run.ID, Role: model.RoleUser, Kind: model.KindText,
			Content: fmt.Sprintf("message %d", i), CreatedAt: settled, SourceKey: fmt.Sprintf("user:%d", i),
		}); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: run.ID, Role: model.RoleAssistant, Kind: model.KindText,
		Content: "All dependencies are current.", CreatedAt: settled, SourceKey: "assistant:1",
	}); err != nil {
		t.Fatalf("AppendMessage reply: %v", err)
	}
	o.mu.Lock()
	o.active[a.id] = &activeRun{task: task, run: run, turnID: int64(a.userTexts)}
	o.mu.Unlock()
}

func createNamedSchedule(t *testing.T, o *Orchestrator, projectID, name string) *model.Schedule {
	t.Helper()
	sched, err := o.CreateSchedule(context.Background(), projectID, ScheduleInput{
		Name: strp(name), Prompt: strp("check things"), IntervalMinutes: intp(60),
		AgentKind: strp("claude"),
	})
	if err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}
	return sched
}

func eventsOf(t *testing.T, st *store.Store, taskID, typ string) []model.TimelineEvent {
	t.Helper()
	all, err := st.ListEvents(context.Background(), taskID, 200)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var out []model.TimelineEvent
	for _, e := range all {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

func triageIssues(t *testing.T, st *store.Store, projectID string) []model.Issue {
	t.Helper()
	issues, err := st.ListIssues(context.Background(), store.IssueFilter{
		ProjectID: projectID, Statuses: []model.IssueStatus{model.IssueTriage},
	})
	if err != nil {
		t.Fatalf("ListIssues: %v", err)
	}
	return issues
}

// --- closing ---------------------------------------------------------------

// A scheduled task whose turn settled is marked done once the grace has
// passed, with the reason on its timeline and in its conversation, and
// nothing filed when it left nothing behind.
func TestAutomationTaskClosesAfterItsTurnSettles(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_auto", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})

	o.closeAutomationTasks(ctx, time.Now())

	if got := taskStatus(t, st, "tsk_auto"); got != model.TaskDone {
		t.Fatalf("status = %s, want done", got)
	}
	done := eventsOf(t, st, "tsk_auto", "task.done")
	if len(done) != 1 || done[0].Payload["by"] != "automation" || done[0].Payload["schedule"] != sched.ID {
		t.Fatalf("task.done events = %+v", done)
	}
	lines := statusLines(t, o, "tsk_auto")
	if len(lines) != 1 || !strings.Contains(lines[0], `Marked done by Delta Agent: the schedule "Nightly deps" started this task`) {
		t.Fatalf("status lines = %q", lines)
	}
	if issues := triageIssues(t, st, project); len(issues) != 0 {
		t.Fatalf("filed %d issues for a task that left nothing", len(issues))
	}
}

// Nothing closes before the grace, while a person took the conversation
// over, on a resumed retry, for a task a person started, for a task outside
// a project, or for a bake-off contender.
func TestAutomationTaskStaysInReviewWhenNotUnattended(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	cases := []automationTask{
		{id: "tsk_fresh", scheduleID: sched.ID, userTexts: 1, settledAgo: 5 * time.Second},
		{id: "tsk_replied", scheduleID: sched.ID, userTexts: 2, settledAgo: time.Minute},
		{id: "tsk_resumed", scheduleID: sched.ID, userTexts: 0, resumed: true, settledAgo: time.Minute},
		{id: "tsk_human", userTexts: 1, settledAgo: time.Minute},
	}
	for _, c := range cases {
		seedAutomationTask(t, o, st, project, c)
	}
	seedAutomationTask(t, o, st, "", automationTask{
		id: "tsk_unfiled", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_contender", scheduleID: sched.ID, bakeOffID: "bko_x", userTexts: 1, settledAgo: time.Minute,
	})

	o.closeAutomationTasks(ctx, time.Now())

	for _, id := range []string{"tsk_fresh", "tsk_replied", "tsk_resumed", "tsk_human", "tsk_unfiled", "tsk_contender"} {
		if got := taskStatus(t, st, id); got != model.TaskReview {
			t.Errorf("%s: status = %s, want review", id, got)
		}
	}
	// The fresh one closes once its grace has passed.
	o.closeAutomationTasks(ctx, time.Now().Add(autoDoneGrace))
	if got := taskStatus(t, st, "tsk_fresh"); got != model.TaskDone {
		t.Fatalf("tsk_fresh after the grace: status = %s, want done", got)
	}
}

// A task that went back to work, or whose transcript is still being read,
// is left alone.
func TestAutomationTaskWaitsForLiveWork(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_busy", triggerID: "trg_ci", userTexts: 1, settledAgo: time.Minute,
	})
	o.mu.Lock()
	o.active["tsk_busy"].run.LastActivityAt = time.Now().UTC()
	o.mu.Unlock()
	o.closeAutomationTasks(ctx, time.Now())
	if got := taskStatus(t, st, "tsk_busy"); got != model.TaskReview {
		t.Fatalf("status while the transcript is read = %s, want review", got)
	}

	// The guard is evaluated when done is applied: a reply that sent the
	// task back to work wins.
	o.mu.Lock()
	o.active["tsk_busy"].task.Status = model.TaskRunning
	o.mu.Unlock()
	if _, err := o.MarkDoneWithOptions(ctx, "tsk_busy", MarkDoneOptions{expect: model.TaskReview}); !errors.Is(err, ErrConflict) {
		t.Fatalf("guarded done on a running task = %v, want conflict", err)
	}
	if got := taskStatus(t, st, "tsk_busy"); got != model.TaskReview {
		t.Fatalf("status after the refused done = %s", got)
	}
}

// A definition of done is a human sign-off: the task stays in review, and
// the reason is written once.
func TestAutomationTaskWithRubricIsHeld(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_gated", scheduleID: sched.ID, rubric: []string{"Tests pass", "Docs updated"},
		userTexts: 1, settledAgo: time.Minute,
	})

	o.closeAutomationTasks(ctx, time.Now())
	o.closeAutomationTasks(ctx, time.Now())

	if got := taskStatus(t, st, "tsk_gated"); got != model.TaskReview {
		t.Fatalf("status = %s, want review", got)
	}
	held := eventsOf(t, st, "tsk_gated", autoDoneHeldEvent)
	if len(held) != 1 || held[0].Payload["reason"] != autoDoneHeldRubric {
		t.Fatalf("held events = %+v", held)
	}
	lines := statusLines(t, o, "tsk_gated")
	if len(lines) != 1 || !strings.Contains(lines[0], "0 of 2 criteria confirmed") {
		t.Fatalf("status lines = %q", lines)
	}
	// A restart forgets the in-memory note; the timeline keeps it written once.
	o.autoDoneMu.Lock()
	o.autoDoneHeld = nil
	o.autoDoneMu.Unlock()
	o.closeAutomationTasks(ctx, time.Now())
	if lines := statusLines(t, o, "tsk_gated"); len(lines) != 1 {
		t.Fatalf("status lines after a restart = %q", lines)
	}
}

// A review check that failed after the turn is filed as one follow-up issue
// in triage before the task closes; a second pass files nothing new.
func TestAutomationTaskFilesFollowUpForFailedChecks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	createCheck(t, o, project, "verify", "echo boom >&2; exit 3", testCheckTimeoutSeconds, true)
	createCheck(t, o, project, "lint", "true", testCheckTimeoutSeconds, true)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_red", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})
	if _, err := o.RunChecks(ctx, "tsk_red", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, st, "tsk_red", func(runs []model.CheckRun) bool {
		return len(runs) == 2 && !runs[0].Status.Pending() && !runs[1].Status.Pending()
	})
	// The batch releases its slot just after recording the last result.
	deadline := time.Now().Add(testWaitBound(t))
	for o.checks.running("tsk_red") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	o.closeAutomationTasks(ctx, time.Now())

	if got := taskStatus(t, st, "tsk_red"); got != model.TaskDone {
		t.Fatalf("status = %s, want done", got)
	}
	issues := triageIssues(t, st, project)
	if len(issues) != 1 {
		t.Fatalf("triage issues = %+v, want one follow-up", issues)
	}
	iss := issues[0]
	if iss.Title != "Follow up on nightly tsk_red" || iss.SourceTaskID != "tsk_red" ||
		len(iss.Labels) != 1 || iss.Labels[0] != autoDoneLabel {
		t.Fatalf("follow-up = %+v", iss)
	}
	if !strings.Contains(iss.Description, "**verify** (failed, exit 3)") || strings.Contains(iss.Description, "lint") ||
		!strings.Contains(iss.Description, "All dependencies are current.") {
		t.Fatalf("follow-up description = %q", iss.Description)
	}
	done := eventsOf(t, st, "tsk_red", "task.done")
	if len(done) != 1 || done[0].Payload["follow_up_issue"] != iss.ID {
		t.Fatalf("task.done events = %+v", done)
	}
	lines := statusLines(t, o, "tsk_red")
	if len(lines) == 0 || !strings.Contains(lines[len(lines)-1], "Filed "+iss.Identifier+" in triage") {
		t.Fatalf("status lines = %q", lines)
	}

	// Filing is keyed on the run: the same follow-up is never filed twice.
	again, err := o.fileAutomationFollowUp(ctx, model.Task{ID: "tsk_red", ProjectID: project, Title: "nightly tsk_red"},
		model.Run{ID: "run_tsk_red"}, &automationOrigin{ScheduleID: sched.ID}, []string{"x"})
	if err != nil || again.ID != iss.ID {
		t.Fatalf("second filing = %+v, %v; want the first issue", again, err)
	}
	if issues := triageIssues(t, st, project); len(issues) != 1 {
		t.Fatalf("triage issues after a second filing = %d", len(issues))
	}
}

// failCheckOf runs one failing review check, verify, on a seeded task and
// waits until its batch has let go of the task.
func failCheckOf(t *testing.T, o *Orchestrator, st *store.Store, projectID, taskID string) {
	t.Helper()
	ctx := context.Background()
	createCheck(t, o, projectID, "verify", "echo boom >&2; exit 3", testCheckTimeoutSeconds, true)
	if _, err := o.RunChecks(ctx, taskID, RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, st, taskID, func(runs []model.CheckRun) bool {
		return len(runs) == 1 && !runs[0].Status.Pending()
	})
	deadline := time.Now().Add(testWaitBound(t))
	for o.checks.running(taskID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
}

// With the Issues module off, triage is a page the project hid, so
// a task that left something for a person stays in review with a status line
// naming it, files nothing, and raises the review alert its settle held back.
// It stays the person's to close: switching Issues back on, or a restart,
// does not close it. A task that left nothing closes as before.
func TestAutomationTaskWithIssuesOffStaysInReview(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	setModules(t, o, project, map[string]bool{modules.Issues: false})
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_red", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_clean", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})
	failCheckOf(t, o, st, project, "tsk_red")
	if !o.closesItself(ctx, "tsk_red") {
		t.Fatal("closesItself before the hold = false, want true")
	}

	o.closeAutomationTasks(ctx, time.Now())
	o.closeAutomationTasks(ctx, time.Now())

	if got := taskStatus(t, st, "tsk_red"); got != model.TaskReview {
		t.Fatalf("status = %s, want review", got)
	}
	if got := taskStatus(t, st, "tsk_clean"); got != model.TaskDone {
		t.Fatalf("a task that left nothing: status = %s, want done", got)
	}
	if issues := triageIssues(t, st, project); len(issues) != 0 {
		t.Fatalf("filed %+v with Issues off", issues)
	}
	held := eventsOf(t, st, "tsk_red", autoDoneHeldEvent)
	if len(held) != 1 || held[0].Payload["reason"] != autoDoneHeldIssuesOff {
		t.Fatalf("held events = %+v", held)
	}
	lines := statusLines(t, o, "tsk_red")
	if len(lines) != 1 {
		t.Fatalf("status lines = %q, want one", lines)
	}
	for _, want := range []string{
		`Left in review: the schedule "Nightly deps" started this task, but the Issues module is off in this project`,
		"Check failed after its last turn: verify (failed, exit 3).",
		"Mark it done once you have dealt with it.",
	} {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("status line %q lacks %q", lines[0], want)
		}
	}
	if strings.ContainsAny(lines[0], "*`") {
		t.Fatalf("status line keeps Markdown marks: %q", lines[0])
	}
	// Now it waits for a person, its review alert is no longer held back.
	if o.closesItself(ctx, "tsk_red") {
		t.Fatal("closesItself after the hold = true, want false")
	}

	// Switching Issues back on does not take the task back from the person,
	// not even after a restart forgot the in-memory note.
	setModules(t, o, project, map[string]bool{modules.Issues: true})
	o.closeAutomationTasks(ctx, time.Now())
	o.autoDoneMu.Lock()
	o.autoDoneHeld = nil
	o.autoDoneMu.Unlock()
	o.closeAutomationTasks(ctx, time.Now())
	if got := taskStatus(t, st, "tsk_red"); got != model.TaskReview {
		t.Fatalf("status after Issues came back on = %s, want review", got)
	}
	if issues := triageIssues(t, st, project); len(issues) != 0 {
		t.Fatalf("filed %+v after Issues came back on", issues)
	}
	if lines := statusLines(t, o, "tsk_red"); len(lines) != 1 {
		t.Fatalf("status lines after a restart = %q", lines)
	}
}

// An issue block the tailer kept in the reply because Issues was off holds
// the task too, even once Issues is back on: it was never filed.
func TestAutomationTaskWithUnfiledIssueBlocksStaysInReview(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_blocks", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})
	// What the tailer records for a reply whose issue block it kept.
	o.heldBlocks(ctx, "tsk_blocks", "run_tsk_blocks", []string{modules.Issues})

	o.closeAutomationTasks(ctx, time.Now())

	if got := taskStatus(t, st, "tsk_blocks"); got != model.TaskReview {
		t.Fatalf("status = %s, want review", got)
	}
	if issues := triageIssues(t, st, project); len(issues) != 0 {
		t.Fatalf("filed %+v", issues)
	}
	held := eventsOf(t, st, "tsk_blocks", autoDoneHeldEvent)
	if len(held) != 1 || held[0].Payload["reason"] != autoDoneHeldIssuesOff {
		t.Fatalf("held events = %+v", held)
	}
	lines := statusLines(t, o, "tsk_blocks")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "Issue not filed") ||
		!strings.Contains(lines[1], "the Issues module was off when its reply was read") ||
		!strings.Contains(lines[1], "Its agent wrote follow-ups as delta-agent:issue blocks; they stay in its reply above.") {
		t.Fatalf("status lines = %q", lines)
	}
}

// A task an agent of an automation task created closes too; a task a
// person's agent created does not, even when it claims a schedule.
func TestAutomationOriginFollowsTheCreatingTask(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	now := time.Now().UTC()
	for _, parent := range []model.Task{
		{ID: "tsk_root", ProjectID: project, Title: "root", Prompt: "p", RepoPath: t.TempDir(),
			AgentKind: "claude", Status: model.TaskDone, ScheduleID: sched.ID, CreatedAt: now, UpdatedAt: now},
		{ID: "tsk_person", ProjectID: project, Title: "person", Prompt: "p", RepoPath: t.TempDir(),
			AgentKind: "claude", Status: model.TaskReview, CreatedAt: now, UpdatedAt: now},
	} {
		if err := st.CreateTask(ctx, parent); err != nil {
			t.Fatalf("CreateTask %s: %v", parent.ID, err)
		}
	}
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_child", createdBy: "tsk_root", userTexts: 1, settledAgo: time.Minute,
	})
	seedAutomationTask(t, o, st, project, automationTask{
		id: "tsk_claims", createdBy: "tsk_person", scheduleID: sched.ID, userTexts: 1, settledAgo: time.Minute,
	})

	o.closeAutomationTasks(ctx, time.Now())

	if got := taskStatus(t, st, "tsk_child"); got != model.TaskDone {
		t.Fatalf("child of an automation task: status = %s, want done", got)
	}
	done := eventsOf(t, st, "tsk_child", "task.done")
	if len(done) != 1 || done[0].Payload["via_task"] != "tsk_root" {
		t.Fatalf("child task.done = %+v", done)
	}
	if got := taskStatus(t, st, "tsk_claims"); got != model.TaskReview {
		t.Fatalf("task claiming a schedule: status = %s, want review", got)
	}
}

// --- context ---------------------------------------------------------------

func TestUnattendedSectionInAutomationContext(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createCheckProject(t, st)
	sched := createNamedSchedule(t, o, project, "Nightly deps")
	repo := t.TempDir()

	_, text, err := o.resolveTaskContext(ctx, CreateTaskInput{ProjectID: project, ScheduleID: sched.ID}, repo, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext: %v", err)
	}
	if !strings.Contains(text, "## Unattended run") ||
		!strings.Contains(text, `The schedule "Nightly deps" started this task`) ||
		!strings.Contains(text, "Delta Agent marks the task done without waiting for a reply") ||
		!strings.Contains(text, "delta-agent:issue block") {
		t.Fatalf("unattended section missing: %q", text)
	}

	_, plain, err := o.resolveTaskContext(ctx, CreateTaskInput{ProjectID: project}, repo, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext plain: %v", err)
	}
	if strings.Contains(plain, "## Unattended run") {
		t.Fatalf("a person's task got the unattended section: %q", plain)
	}

	// With Issues off the blocks are still asked for, as the agent's way to
	// keep the task in review, but not promised to triage.
	other := createCheckProject(t, st)
	setModules(t, o, other, map[string]bool{modules.Issues: false})
	offSched := createNamedSchedule(t, o, other, "Nightly deps")
	_, off, err := o.resolveTaskContext(ctx, CreateTaskInput{ProjectID: other, ScheduleID: offSched.ID}, repo, "claude")
	if err != nil {
		t.Fatalf("resolveTaskContext with Issues off: %v", err)
	}
	if !strings.Contains(off, "delta-agent:issue block") || strings.Contains(off, "Delta Agent files them in triage") ||
		!strings.Contains(off, "The Issues module is off in this\nproject, so Delta Agent files none of them: the task waits in review instead") {
		t.Fatalf("unattended section with Issues off: %q", off)
	}

	// A scheduled task carries it, and an edit renders it again.
	view, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project, Prompt: "check things", AgentKind: "claude",
		ScheduleID: sched.ID, Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if !strings.Contains(view.Context, "## Unattended run") {
		t.Fatalf("scheduled task context: %q", view.Context)
	}
	edited, err := o.EditTask(ctx, view.ID, EditTaskInput{SkillIDs: &[]string{}})
	if err != nil {
		t.Fatalf("EditTask: %v", err)
	}
	if !strings.Contains(edited.Context, "## Unattended run") {
		t.Fatalf("edited task context lost the section: %q", edited.Context)
	}
}

// --- end to end ------------------------------------------------------------

// A scheduled task that ran in its own worktree and committed work closes
// after its turn, and the unmerged branch is filed for a person.
func TestAutomationTaskInWorktreeFilesUnmergedWork(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("Shop"), Path: strp(repo)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	sched := createNamedSchedule(t, o, project.ID, "Nightly deps")
	// Started by hand rather than by the queue, so the test owns the start.
	created, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, Prompt: "bump the dependencies", AgentKind: "claude",
		ScheduleID: sched.ID, Autostart: boolp(false), Worktree: boolp(true),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	view, err := o.StartTask(ctx, created.ID)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run == nil || view.Run.WorktreePath == "" {
		t.Fatalf("scheduled task has no worktree: %+v", view.Run)
	}
	commitFile(t, view.Run.WorktreePath, "deps.txt", "bumped\n", "bump deps")
	waitTaskStatus(t, st, created.ID, model.TaskReview)

	o.closeAutomationTasks(ctx, time.Now().Add(time.Minute))

	if got := taskStatus(t, st, created.ID); got != model.TaskDone {
		t.Fatalf("status = %s, want done", got)
	}
	issues := triageIssues(t, st, project.ID)
	if len(issues) != 1 {
		t.Fatalf("triage issues = %+v, want one follow-up", issues)
	}
	want := fmt.Sprintf("branch `%s` has 1 commit that `main` lacks", view.Run.Branch)
	if !strings.Contains(issues[0].Description, want) {
		t.Fatalf("follow-up description = %q, want %q", issues[0].Description, want)
	}
	// The branch stays for the human to merge from the done task.
	if _, err := o.MergeTask(ctx, created.ID); err != nil {
		t.Fatalf("MergeTask after the close: %v", err)
	}
}
