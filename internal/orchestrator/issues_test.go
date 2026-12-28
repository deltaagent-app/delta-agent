package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func issueStatusp(s model.IssueStatus) *model.IssueStatus { return &s }

func createTestIssue(t *testing.T, o *Orchestrator, projectID, title string, in IssueInput) *model.IssueDetail {
	t.Helper()
	in.Title = strp(title)
	iss, err := o.CreateIssue(context.Background(), projectID, in)
	if err != nil {
		t.Fatalf("CreateIssue %q: %v", title, err)
	}
	return iss
}

// waitIssueStatus drains the follow loop until the issue reaches want.
func waitIssueStatus(t *testing.T, o *Orchestrator, id string, want model.IssueStatus) *model.Issue {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		o.SyncIssues(context.Background())
		iss, err := o.st.GetIssue(context.Background(), id)
		if err != nil {
			t.Fatalf("GetIssue: %v", err)
		}
		if iss.Status == want {
			return iss
		}
		if time.Now().After(deadline) {
			t.Fatalf("issue %s status = %s, want %s", id, iss.Status, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func setTaskStatus(t *testing.T, o *Orchestrator, id string, status model.TaskStatus) {
	t.Helper()
	if err := o.st.SetTaskStatus(context.Background(), id, status, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	o.publish("task.updated", id, "", 0)
}

func TestIssueCreateResolveAndValidate(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	other := createTestProject(t, o, "Other", t.TempDir())

	settings, err := o.IssueSettings(ctx, project.ID)
	if err != nil || settings.Prefix != "ACM" || settings.NextNumber != 1 {
		t.Fatalf("settings before the first issue = %+v, %v", settings, err)
	}
	a := createTestIssue(t, o, project.ID, "  Add   the board ", IssueInput{
		Labels: &[]string{"ui", "UI", " api "}, Priority: intp(2),
	})
	if a.Identifier != "ACM-1" || a.Title != "Add the board" || a.Status != model.IssueBacklog ||
		a.Source != model.IssueSourceHuman || strings.Join(a.Labels, ",") != "ui,api" {
		t.Fatalf("created = %+v", a.Issue)
	}
	if len(a.Events) != 1 || a.Events[0].Type != "issue.created" {
		t.Fatalf("events = %+v", a.Events)
	}
	for _, ref := range []string{a.ID, "acm-1", "ACM-1", "#1", "1"} {
		if got, err := o.GetIssue(ctx, project.ID, ref); err != nil || got.ID != a.ID {
			t.Fatalf("GetIssue(%q) = %v", ref, err)
		}
	}
	for _, ref := range []string{"XYZ-1", "ACM-9", "nonsense"} {
		if _, err := o.GetIssue(ctx, project.ID, ref); !errors.Is(err, ErrNotFound) {
			t.Fatalf("GetIssue(%q) = %v, want not found", ref, err)
		}
	}
	if _, err := o.GetIssue(ctx, other.ID, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("issue visible from another project: %v", err)
	}
	if _, err := o.CreateIssue(ctx, "", IssueInput{Title: strp("x")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("create without project = %v", err)
	}

	invalid := []IssueInput{
		{Title: strp(strings.Repeat("x", 201))},
		{Title: strp("   ")},
		{Title: strp("ok"), Priority: intp(5)},
		{Title: strp("ok"), Status: issueStatusp("doing")},
		{Title: strp("ok"), Labels: &[]string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m"}},
		{Title: strp("ok"), Labels: &[]string{strings.Repeat("l", 41)}},
		{Title: strp("ok"), Assignee: strp("prf_missing")},
		{Title: strp("ok"), ParentID: strp("ACM-99")},
		{Title: strp("ok"), Description: strp(strings.Repeat("d", 64<<10+1))},
	}
	for i, in := range invalid {
		if _, err := o.CreateIssue(ctx, project.ID, in); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid input %d: err = %v", i, err)
		}
	}

	// Parent and blocker loops are refused.
	b := createTestIssue(t, o, project.ID, "Child", IssueInput{ParentID: strp("ACM-1")})
	if b.ParentID != a.ID {
		t.Fatalf("parent = %q", b.ParentID)
	}
	if _, err := o.UpdateIssue(ctx, project.ID, a.ID, IssueInput{ParentID: strp(b.Identifier)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("parent loop = %v", err)
	}
	if _, err := o.UpdateIssue(ctx, project.ID, b.ID, IssueInput{BlockedBy: &[]string{"ACM-1"}}); err != nil {
		t.Fatalf("blocked_by = %v", err)
	}
	if _, err := o.UpdateIssue(ctx, project.ID, a.ID, IssueInput{BlockedBy: &[]string{b.ID}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blocker loop = %v", err)
	}
	parent, err := o.GetIssue(ctx, project.ID, a.ID)
	if err != nil || parent.SubIssues.Total != 1 || len(parent.Children) != 1 || len(parent.Blocking) != 1 {
		t.Fatalf("parent detail = %+v, %v", parent, err)
	}

	// Done records completed_at; reopening clears it.
	done, err := o.UpdateIssue(ctx, project.ID, a.ID, IssueInput{Status: issueStatusp(model.IssueDone)})
	if err != nil || done.CompletedAt == nil {
		t.Fatalf("done = %+v, %v", done, err)
	}
	child, _ := o.GetIssue(ctx, project.ID, b.ID)
	if child.BlockedOpen != 0 {
		t.Fatalf("a done blocker still counts as open: %d", child.BlockedOpen)
	}
	reopened, err := o.UpdateIssue(ctx, project.ID, a.ID, IssueInput{Status: issueStatusp(model.IssueTodo)})
	if err != nil || reopened.CompletedAt != nil {
		t.Fatalf("reopened = %+v, %v", reopened, err)
	}
	var statusEvents int
	for _, e := range reopened.Events {
		if e.Type == "issue.status" && e.Payload["by"] == "human" {
			statusEvents++
		}
	}
	if statusEvents != 2 {
		t.Fatalf("status events = %d: %+v", statusEvents, reopened.Events)
	}

	// The prefix can change; identifiers follow.
	if _, err := o.SetIssueSettings(ctx, project.ID, "p"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("short prefix = %v", err)
	}
	if s, err := o.SetIssueSettings(ctx, project.ID, "core"); err != nil || s.Prefix != "CORE" || s.NextNumber != 3 {
		t.Fatalf("SetIssueSettings = %+v, %v", s, err)
	}
	if got, err := o.GetIssue(ctx, project.ID, "core-2"); err != nil || got.ID != b.ID {
		t.Fatalf("renamed identifier = %v", err)
	}
	list, err := o.ListIssues(ctx, store.IssueFilter{ProjectID: project.ID, Statuses: []model.IssueStatus{model.IssueTodo}})
	if err != nil || len(list.Issues) != 1 || list.Counts[model.IssueBacklog] != 1 || list.Counts[model.IssueTodo] != 1 {
		t.Fatalf("ListIssues = %+v, %v", list, err)
	}

	id, err := o.DeleteIssue(ctx, project.ID, "CORE-1")
	if err != nil || id != a.ID {
		t.Fatalf("DeleteIssue = %q, %v", id, err)
	}
	if got, _ := o.GetIssue(ctx, project.ID, b.ID); got.ParentID != "" || len(got.BlockedBy) != 0 {
		t.Fatalf("orphan = %+v", got.Issue)
	}
}

func TestDeriveIssuePrefix(t *testing.T) {
	for name, want := range map[string]string{
		"storage": "STR", "Storage": "STR", "price-check-tool": "PCT",
		"web3 notes": "WN", "api": "AP", "io": "IO", "": "ISS", "42": "ISS",
		"a b c d e": "ABCD",
	} {
		if got := deriveIssuePrefix(name); got != want {
			t.Errorf("deriveIssuePrefix(%q) = %q, want %q", name, got, want)
		}
	}
}

// SyncIssues drains: once it returns, every task marked before the call has
// been synced, including one the background loop took first and is still
// working on. Without that, a test that marks a task and calls SyncIssues
// can look before the loop has written anything.
func TestSyncIssuesWaitsForTheLoopsSync(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	iss := createTestIssue(t, o, project.ID, "Follow me", IssueInput{Status: issueStatusp(model.IssueTodo)})
	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "work on it", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), IssueID: iss.Identifier,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	waitIssueStatus(t, o, iss.ID, model.IssueInProgress)

	// Stall the loop inside its sync: it takes the marked task, then waits
	// for issueMu, which this test holds until SyncIssues has been called.
	o.issueMu.Lock()
	setTaskStatus(t, o, task.ID, model.TaskReview)
	deadline := time.Now().Add(testWaitBound(t))
	for {
		o.issueSyncMu.Lock()
		_, marked := o.issueDirty[task.ID]
		o.issueSyncMu.Unlock()
		if !marked {
			break
		}
		if time.Now().After(deadline) {
			o.issueMu.Unlock()
			t.Fatal("the issue loop never took the marked task")
		}
		time.Sleep(time.Millisecond)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		o.issueMu.Unlock()
	}()
	o.SyncIssues(ctx)
	if cur, _ := o.st.GetIssue(ctx, iss.ID); cur.Status != model.IssueInReview {
		t.Fatalf("status right after SyncIssues = %s, want %s", cur.Status, model.IssueInReview)
	}
}

func TestIssueFollowsItsTasks(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	iss := createTestIssue(t, o, project.ID, "Follow me", IssueInput{Status: issueStatusp(model.IssueTodo)})

	task, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "work on it", ProjectID: project.ID, AgentKind: "claude",
		Autostart: boolp(false), IssueID: iss.Identifier,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.IssueID != iss.ID || task.Issue == nil || task.Issue.Identifier != "ACM-1" {
		t.Fatalf("task issue = %q %+v", task.IssueID, task.Issue)
	}
	if !strings.Contains(task.Context, "## Work tracking") || !strings.Contains(task.Context, "ACM-1") ||
		!strings.Contains(task.Context, "delta-agent:issue") {
		t.Fatalf("context lacks the work-tracking section:\n%s", task.Context)
	}
	if !strings.Contains(task.Context, "First check that no open issue already covers it") {
		t.Fatalf("work-tracking section lacks the duplicate check:\n%s", task.Context)
	}
	got := waitIssueStatus(t, o, iss.ID, model.IssueInProgress)
	if got.StartedAt == nil {
		t.Fatal("started_at not recorded")
	}

	setTaskStatus(t, o, task.ID, model.TaskReview)
	waitIssueStatus(t, o, iss.ID, model.IssueInReview)

	// A follow-up inherits the issue and moves it back to in_progress.
	follow, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "follow up", ProjectID: project.ID, ParentID: task.ID, AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("follow-up: %v", err)
	}
	if follow.IssueID != iss.ID {
		t.Fatalf("follow-up issue = %q", follow.IssueID)
	}
	waitIssueStatus(t, o, iss.ID, model.IssueInProgress)
	setTaskStatus(t, o, follow.ID, model.TaskDone)
	waitIssueStatus(t, o, iss.ID, model.IssueInReview)

	// Marking every task done leaves the issue in review: only the human
	// closes it.
	setTaskStatus(t, o, task.ID, model.TaskDone)
	o.SyncIssues(ctx)
	if cur, _ := o.st.GetIssue(ctx, iss.ID); cur.Status != model.IssueInReview {
		t.Fatalf("status after all tasks done = %s", cur.Status)
	}
	if _, err := o.UpdateIssue(ctx, project.ID, iss.ID, IssueInput{Status: issueStatusp(model.IssueDone)}); err != nil {
		t.Fatalf("close: %v", err)
	}
	// A closed issue does not follow new activity.
	late, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "late", ProjectID: project.ID, AgentKind: "claude", Autostart: boolp(false), IssueID: iss.ID,
	})
	if err != nil {
		t.Fatalf("late task: %v", err)
	}
	o.SyncIssues(ctx)
	if cur, _ := o.st.GetIssue(ctx, iss.ID); cur.Status != model.IssueDone {
		t.Fatalf("closed issue moved to %s", cur.Status)
	}

	detail, err := o.GetIssue(ctx, project.ID, iss.ID)
	if err != nil || detail.Tasks.Total != 3 || detail.Tasks.Done != 2 || detail.Tasks.Active != 1 ||
		detail.LatestTask == nil || detail.LatestTask.ID != late.ID || len(detail.TaskList) != 3 {
		t.Fatalf("detail aggregates = %+v, %v", detail.Tasks, err)
	}
	var byTask int
	for _, e := range detail.Events {
		if e.Type == "issue.status" && e.Payload["by"] == "task" {
			byTask++
		}
	}
	if byTask != 4 {
		t.Fatalf("task-driven status events = %d", byTask)
	}

	// Unlinking keeps the status; linking moves a task between issues.
	other := createTestIssue(t, o, project.ID, "Other", IssueInput{})
	if _, err := o.LinkIssueTask(ctx, project.ID, other.ID, late.ID); err != nil {
		t.Fatalf("LinkIssueTask: %v", err)
	}
	if cur, _ := o.st.GetIssue(ctx, other.ID); cur.Status != model.IssueInProgress {
		t.Fatalf("linked issue status = %s", cur.Status)
	}
	if _, err := o.UnlinkIssueTask(ctx, project.ID, iss.ID, late.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlink from the wrong issue = %v", err)
	}
	unlinked, err := o.UnlinkIssueTask(ctx, project.ID, other.ID, late.ID)
	if err != nil || unlinked.Tasks.Total != 0 || unlinked.Status != model.IssueInProgress {
		t.Fatalf("unlink = %+v, %v", unlinked, err)
	}
}

// Deferred stores an issue until the human moves it on: accept and dismiss
// work as from triage, task activity leaves it alone and an agent cannot
// start it, link to it or take it out.
func TestDeferredIssue(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	agent := Caller{Agent: true, TaskID: "tsk_agent"}
	iss := createTestIssue(t, o, project.ID, "Later", IssueInput{Status: issueStatusp(model.IssueTriage)})
	deferIt := func(id string) {
		t.Helper()
		got, err := o.UpdateIssue(ctx, project.ID, id, IssueInput{Status: issueStatusp(model.IssueDeferred)})
		if err != nil || got.Status != model.IssueDeferred || got.CompletedAt != nil {
			t.Fatalf("defer = %+v, %v", got, err)
		}
	}
	deferIt(iss.ID)

	if _, err := o.UpdateIssueAs(ctx, agent, project.ID, iss.ID, IssueInput{Status: issueStatusp(model.IssueTodo)}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent moves a deferred issue: err = %v, want ErrHumanGate", err)
	}
	if _, err := o.StartIssueAs(ctx, agent, project.ID, iss.ID, CreateTaskInput{AgentKind: "claude", Autostart: boolp(false)}); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent starts a deferred issue: err = %v, want ErrHumanGate", err)
	}
	if _, err := o.LinkIssueTaskAs(ctx, agent, project.ID, iss.ID, "tsk_any"); !errors.Is(err, ErrHumanGate) {
		t.Fatalf("agent links to a deferred issue: err = %v, want ErrHumanGate", err)
	}

	moved, err := o.AcceptIssue(ctx, project.ID, iss.ID, model.IssueTodo)
	if err != nil || moved.Status != model.IssueTodo {
		t.Fatalf("move to todo = %+v, %v", moved, err)
	}

	// Put off while a task is live, it stays put off.
	started, err := o.StartIssue(ctx, project.ID, iss.ID, CreateTaskInput{AgentKind: "claude", Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("StartIssue: %v", err)
	}
	deferIt(iss.ID)
	o.noteTaskChanged(started.Task.ID)
	o.SyncIssues(ctx)
	if s := issueStatus(t, o, iss.ID); s != model.IssueDeferred {
		t.Fatalf("task activity moved a deferred issue to %s", s)
	}

	dismissed, err := o.DismissIssue(ctx, project.ID, iss.ID)
	if err != nil || dismissed.Status != model.IssueCancelled {
		t.Fatalf("dismiss = %+v, %v", dismissed, err)
	}
}

func TestStartAcceptAndDismissIssue(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	triage := createTestIssue(t, o, project.ID, "Proposal", IssueInput{
		Status: issueStatusp(model.IssueTriage), Description: strp("Fix the flaky retry test."),
	})
	if _, err := o.AcceptIssue(ctx, project.ID, triage.ID, model.IssueInProgress); !errors.Is(err, ErrInvalid) {
		t.Fatalf("accept into in_progress = %v", err)
	}
	accepted, err := o.AcceptIssue(ctx, project.ID, triage.Identifier, "")
	if err != nil || accepted.Status != model.IssueBacklog {
		t.Fatalf("accept = %+v, %v", accepted, err)
	}
	if _, err := o.AcceptIssue(ctx, project.ID, triage.ID, model.IssueTodo); !errors.Is(err, ErrConflict) {
		t.Fatalf("accept twice = %v", err)
	}
	if _, err := o.DismissIssue(ctx, project.ID, triage.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("dismiss outside triage = %v", err)
	}
	other := createTestIssue(t, o, project.ID, "Noise", IssueInput{Status: issueStatusp(model.IssueTriage)})
	dismissed, err := o.DismissIssue(ctx, project.ID, other.ID)
	if err != nil || dismissed.Status != model.IssueCancelled || dismissed.CompletedAt == nil {
		t.Fatalf("dismiss = %+v, %v", dismissed, err)
	}

	// Starting a cancelled issue reopens it and briefs from the description.
	started, err := o.StartIssue(ctx, project.ID, dismissed.Identifier, CreateTaskInput{AgentKind: "claude", Autostart: boolp(false)})
	if err != nil {
		t.Fatalf("StartIssue: %v", err)
	}
	if started.Issue.Status != model.IssueInProgress || started.Issue.CompletedAt != nil {
		t.Fatalf("started issue = %+v", started.Issue.Issue)
	}
	if started.Task.IssueID != other.ID || started.Task.Title != "Noise" || started.Task.Prompt != "Noise" {
		t.Fatalf("started task = %+v", started.Task.Task)
	}
	var startedEvent bool
	for _, e := range started.Issue.Events {
		startedEvent = startedEvent || e.Type == "issue.started"
	}
	if !startedEvent {
		t.Fatalf("no issue.started event: %+v", started.Issue.Events)
	}
	withDesc, err := o.StartIssue(ctx, project.ID, triage.ID, CreateTaskInput{AgentKind: "claude", Autostart: boolp(false)})
	if err != nil || withDesc.Task.Prompt != "Fix the flaky retry test." {
		t.Fatalf("start with description = %+v, %v", withDesc, err)
	}
}

func TestMoveIssueRanks(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	// Each new issue ranks first: c, b, a.
	a := createTestIssue(t, o, project.ID, "a", IssueInput{})
	b := createTestIssue(t, o, project.ID, "b", IssueInput{})
	c := createTestIssue(t, o, project.ID, "c", IssueInput{})
	order := func() string {
		list, err := o.ListIssues(ctx, store.IssueFilter{ProjectID: project.ID, Statuses: []model.IssueStatus{model.IssueBacklog}})
		if err != nil {
			t.Fatalf("ListIssues: %v", err)
		}
		var titles []string
		for _, iss := range list.Issues {
			titles = append(titles, iss.Title)
		}
		return strings.Join(titles, "")
	}
	if got := order(); got != "cba" {
		t.Fatalf("initial order = %s", got)
	}
	if _, err := o.MoveIssue(ctx, project.ID, c.ID, IssueMoveInput{AfterID: a.Identifier}); err != nil {
		t.Fatalf("move after: %v", err)
	}
	if got := order(); got != "bac" {
		t.Fatalf("after move after = %s", got)
	}
	if _, err := o.MoveIssue(ctx, project.ID, a.ID, IssueMoveInput{BeforeID: b.ID}); err != nil {
		t.Fatalf("move before: %v", err)
	}
	if got := order(); got != "abc" {
		t.Fatalf("after move before = %s", got)
	}
	// Many moves into the same gap eventually renumber; the order holds.
	for i := 0; i < 60; i++ {
		target := b
		if i%2 == 1 {
			target = c
		}
		if _, err := o.MoveIssue(ctx, project.ID, target.ID, IssueMoveInput{AfterID: a.ID}); err != nil {
			t.Fatalf("move %d: %v", i, err)
		}
	}
	if got := order(); got != "acb" {
		t.Fatalf("after many moves = %s", got)
	}
	// A move across columns changes the status and goes first there.
	moved, err := o.MoveIssue(ctx, project.ID, b.ID, IssueMoveInput{Status: issueStatusp(model.IssueTodo)})
	if err != nil || moved.Status != model.IssueTodo {
		t.Fatalf("move to todo = %+v, %v", moved, err)
	}
	if _, err := o.MoveIssue(ctx, project.ID, b.ID, IssueMoveInput{BeforeID: b.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("move next to itself = %v", err)
	}
}

func TestCaptureIssuesFromReply(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	parent := createTestIssue(t, o, project.ID, "Epic", IssueInput{})
	createCheckTask(t, st, project.ID, "tsk_cap", model.TaskRunning, nil)
	reply := "Fixed it.\n\n````delta-agent:issue\ntitle: Retry test is flaky\npriority: high\nlabels: tests\nparent: acm-1\n---\nFails one run in five.\n````\n" +
		"````delta-agent:issue\ntitle: Orphan follow-up\nparent: ACM-77\n````"
	o.captureIssues(ctx, "tsk_cap", "run_tsk_cap", reply)
	o.captureIssues(ctx, "tsk_cap", "run_tsk_cap", reply) // a re-read files nothing twice

	list, err := o.ListIssues(ctx, store.IssueFilter{ProjectID: project.ID, Statuses: []model.IssueStatus{model.IssueTriage}})
	if err != nil || len(list.Issues) != 2 {
		t.Fatalf("triage = %+v, %v", list, err)
	}
	var flaky, orphan *model.Issue
	for i := range list.Issues {
		switch list.Issues[i].Title {
		case "Retry test is flaky":
			flaky = &list.Issues[i]
		case "Orphan follow-up":
			orphan = &list.Issues[i]
		}
	}
	if flaky == nil || orphan == nil {
		t.Fatalf("issues = %+v", list.Issues)
	}
	if flaky.Source != model.IssueSourceAgent || flaky.SourceTaskID != "tsk_cap" || flaky.Priority != 2 ||
		flaky.ParentID != parent.ID || flaky.Description != "Fails one run in five." || flaky.Labels[0] != "tests" {
		t.Fatalf("flaky = %+v", flaky)
	}
	if orphan.ParentID != "" {
		t.Fatalf("unknown parent kept: %+v", orphan)
	}
	detail, err := o.GetIssue(ctx, project.ID, flaky.ID)
	if err != nil || detail.SourceTask == nil || detail.SourceTask.ID != "tsk_cap" {
		t.Fatalf("source task = %+v, %v", detail, err)
	}
	evs, err := st.ListEvents(ctx, "tsk_cap", 50)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	var proposed int
	for _, e := range evs {
		if e.Type == "issue.proposed" {
			proposed++
		}
	}
	if proposed != 2 {
		t.Fatalf("issue.proposed events = %d", proposed)
	}
}

func TestIssueTriggerFilesTriage(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Acme", t.TempDir())
	if _, err := o.CreateTrigger(ctx, project.ID, TriggerInput{
		Name: strp("bad"), Prompt: strp("x"), Action: strp("ticket"),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown action = %v", err)
	}
	trg, err := o.CreateTrigger(ctx, project.ID, TriggerInput{
		Name: strp("Nightly alert"), Prompt: strp("# Build {{payload.build}} failed\n\nSee the log."),
		Action: strp(model.TriggerActionIssue),
	})
	if err != nil || trg.Action != model.TriggerActionIssue {
		t.Fatalf("CreateTrigger = %+v, %v", trg, err)
	}
	fire := TriggerFire{Payload: []byte(`{"build":"42"}`), JSON: true, IdempotencyKey: "b42"}
	_, result, task, err := o.RunTriggerNow(ctx, trg.ID, fire)
	if err != nil || task != nil || result.Status != TriggerFireCreated || result.IssueIdentifier != "ACM-1" {
		t.Fatalf("first fire = %+v %v %v", result, task, err)
	}
	iss, err := o.GetIssue(ctx, project.ID, result.IssueID)
	if err != nil || iss.Status != model.IssueTriage || iss.Title != "Build 42 failed" ||
		iss.Source != model.IssueSourceTrigger || iss.SourceTriggerID != trg.ID || !strings.Contains(iss.Description, "See the log.") {
		t.Fatalf("filed issue = %+v, %v", iss, err)
	}
	// The same key replays the issue.
	if _, again, _, err := o.RunTriggerNow(ctx, trg.ID, fire); err != nil || again.Status != TriggerFireDuplicate || again.IssueID != iss.ID {
		t.Fatalf("replay = %+v, %v", again, err)
	}
	// Skip while the last issue is still in triage.
	fire.IdempotencyKey = ""
	if _, skipped, _, err := o.RunTriggerNow(ctx, trg.ID, fire); err != nil || skipped.Status != TriggerFireSkipped || skipped.ActiveIssueID != iss.ID {
		t.Fatalf("skip = %+v, %v", skipped, err)
	}
	if _, err := o.AcceptIssue(ctx, project.ID, iss.ID, ""); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if _, next, _, err := o.RunTriggerNow(ctx, trg.ID, fire); err != nil || next.Status != TriggerFireCreated || next.IssueIdentifier != "ACM-2" {
		t.Fatalf("after accept = %+v, %v", next, err)
	}
	got, err := o.GetTrigger(ctx, trg.ID)
	if err != nil || got.FireCount != 2 || got.LastIssueID == "" || got.LastIssueIdentifier != "ACM-2" {
		t.Fatalf("trigger state = %+v, %v", got, err)
	}
}
