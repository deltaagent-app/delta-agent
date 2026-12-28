package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
)

// subIssueFixture is a parent issue with three sub-issues, the second blocked
// by the first and the third by an issue outside the family, and a live
// coordinator task started from the parent issue.
type subIssueFixture struct {
	*handbackFixture
	issue, first, second, third, outside *model.IssueDetail
}

func newSubIssueFixture(t *testing.T) *subIssueFixture {
	t.Helper()
	o, st, fake := newPhase3Test(t, nil)
	o.subIssueGrace = 0
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	f := &subIssueFixture{handbackFixture: &handbackFixture{o: o, st: st, fake: fake, project: project}}
	todo := issueStatusp(model.IssueTodo)
	f.issue = createTestIssue(t, o, project.ID, "Exports", IssueInput{Status: todo})
	f.outside = createTestIssue(t, o, project.ID, "Pick a format", IssueInput{Status: todo})
	f.first = createTestIssue(t, o, project.ID, "Export schema", IssueInput{Status: todo, ParentID: &f.issue.ID})
	f.second = createTestIssue(t, o, project.ID, "Export endpoint", IssueInput{
		Status: todo, ParentID: &f.issue.ID, BlockedBy: &[]string{f.first.ID},
	})
	f.third = createTestIssue(t, o, project.ID, "Export button", IssueInput{
		Status: todo, ParentID: &f.issue.ID, BlockedBy: &[]string{f.outside.ID},
	})
	parent, err := o.CreateTask(ctx, CreateTaskInput{
		Title: "Exports", Prompt: "build the exports", ProjectID: project.ID, IssueID: f.issue.ID,
		AgentKind: "claude", Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask parent: %v", err)
	}
	if _, err := o.StartTask(ctx, parent.ID); err != nil {
		t.Fatalf("StartTask parent: %v", err)
	}
	waitTaskStatus(t, st, parent.ID, model.TaskReview)
	f.parent = parent
	// Subtasks stay queued: the tests settle them by hand.
	o.mu.Lock()
	o.startsStopped = true
	o.mu.Unlock()
	return f
}

func (f *subIssueFixture) runID(t *testing.T) string {
	t.Helper()
	run, err := f.st.LatestRun(context.Background(), f.parent.ID)
	if err != nil || run == nil {
		t.Fatalf("LatestRun: %v", err)
	}
	return run.ID
}

// ask captures one linked block per issue, keyed key-<identifier>-n.
func (f *subIssueFixture) ask(t *testing.T, source, key string, iss *model.IssueDetail, extra string) {
	t.Helper()
	header := "agent: claude\nkey: " + key + "\nissue: " + iss.Identifier + extra
	f.o.captureSubtasksFrom(context.Background(), f.parent.ID, f.runID(t), source,
		subtaskBlock(header, "Do the sub-issue and report."))
}

func (f *subIssueFixture) byKey(t *testing.T, key string) *model.Task {
	t.Helper()
	subs, err := f.st.ListSubtasks(context.Background(), f.parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range subs {
		if subs[i].SubtaskKey == key {
			return &subs[i]
		}
	}
	return nil
}

// settle ends a queued subtask in status with reply as its final text.
func (f *subIssueFixture) settle(t *testing.T, task *model.Task, reply string, status model.TaskStatus) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	runID := "run_" + task.ID
	if err := f.st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: task.ID, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if _, err := f.st.AppendMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleAssistant, Kind: model.KindText, Content: reply, CreatedAt: now,
	}); err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	setStatus(t, f.st, task.ID, status)
	f.o.publish(events.TaskUpdated, task.ID, runID, 0)
	f.o.SyncIssues(ctx)
}

func (f *subIssueFixture) waitPrompt(t *testing.T, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		f.o.SyncSubtaskParents(context.Background())
		if p := f.lastPrompt(t); strings.Contains(p, want) {
			return p
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no prompt with %q reached the coordinator; last:\n%s", want, f.lastPrompt(t))
	return ""
}

func (f *subIssueFixture) issueStatus(t *testing.T, id string) model.IssueStatus {
	t.Helper()
	iss, err := f.st.GetIssue(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return iss.Status
}

func TestCoordinatorContextListsSubIssues(t *testing.T) {
	f := newSubIssueFixture(t)
	for _, want := range []string{
		"## Sub-issues",
		"This task coordinates " + f.issue.Identifier,
		fmt.Sprintf("- %s \"Export schema\" (todo): can start now", f.first.Identifier),
		fmt.Sprintf("- %s \"Export endpoint\" (todo): blocked by %s", f.second.Identifier, f.first.Identifier),
		fmt.Sprintf("- %s \"Export button\" (todo): blocked by %s", f.third.Identifier, f.outside.Identifier),
		"issue: <the sub-issue's identifier>",
	} {
		if !strings.Contains(f.parent.Context, want) {
			t.Errorf("context lacks %q:\n%s", want, f.parent.Context)
		}
	}

	ctx := context.Background()
	// A subtask that shares the coordinator's issue does a part of it.
	part, err := f.o.CreateTask(ctx, CreateTaskInput{
		Prompt: "a part", ProjectID: f.project.ID, AgentKind: "claude", Autostart: boolp(false),
		ParentID: f.parent.ID, SubtaskKey: "part",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(part.Context, "## Sub-issues") {
		t.Fatal("a subtask on the coordinator's own issue was told to coordinate")
	}
	// Nor does an issue without open sub-issues get the section.
	leaf, err := f.o.CreateTask(ctx, CreateTaskInput{
		Prompt: "x", ProjectID: f.project.ID, AgentKind: "claude", Autostart: boolp(false), IssueID: f.outside.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(leaf.Context, "## Sub-issues") {
		t.Fatal("an issue without sub-issues got the section")
	}
}

func TestLinkedSubtasksFollowBlockersAndReportBack(t *testing.T) {
	f := newSubIssueFixture(t)
	ctx := context.Background()

	f.ask(t, "m1", "schema", f.first, "")
	schema := f.byKey(t, "schema")
	if schema == nil || schema.IssueID != f.first.ID {
		t.Fatalf("schema subtask = %+v", schema)
	}
	if !strings.Contains(schema.Context, "Delta Agent sends that reply to the delegating agent") {
		t.Fatalf("subtask context:\n%s", schema.Context)
	}
	f.o.SyncIssues(ctx)
	if got := f.issueStatus(t, f.first.ID); got != model.IssueInProgress {
		t.Fatalf("first sub-issue is %s, want in_progress", got)
	}

	// The blocked one is refused and the agent is told, once.
	f.ask(t, "m2", "endpoint", f.second, "")
	if f.byKey(t, "endpoint") != nil {
		t.Fatal("a blocked sub-issue was started")
	}
	p := f.waitPrompt(t, refusalHeading+"endpoint")
	if !strings.Contains(p, f.second.Identifier+" is still blocked by "+f.first.Identifier) {
		t.Fatalf("refusal:\n%s", p)
	}
	waitTaskStatus(t, f.st, f.parent.ID, model.TaskWaiting)

	f.settle(t, schema, "Schema added.", model.TaskReview)
	p = f.waitPrompt(t, HandbackHeading+"schema")
	for _, want := range []string{
		"Schema added.",
		fmt.Sprintf("- %s \"Export endpoint\": can start now", f.second.Identifier),
		fmt.Sprintf("- %s \"Export button\": blocked by %s", f.third.Identifier, f.outside.Identifier),
	} {
		if !strings.Contains(p, want) {
			t.Errorf("outcome lacks %q:\n%s", want, p)
		}
	}
	if got := f.issueStatus(t, f.first.ID); got != model.IssueInReview {
		t.Fatalf("first sub-issue is %s, want in_review", got)
	}
	waitTaskStatus(t, f.st, f.parent.ID, model.TaskReview)
	count := f.fake.promptCount()
	f.o.noteSubtaskParent(f.parent.ID)
	f.o.SyncSubtaskParents(ctx)
	if f.fake.promptCount() != count {
		t.Fatal("the outcome was sent twice")
	}

	// A restart reads the refused message again: it must not start late.
	f.ask(t, "m2", "endpoint", f.second, "")
	if f.byKey(t, "endpoint") != nil {
		t.Fatal("a block refused earlier was started on a second read")
	}
	f.ask(t, "m3", "endpoint", f.second, "")
	if got := f.byKey(t, "endpoint"); got == nil || got.IssueID != f.second.ID {
		t.Fatalf("endpoint subtask = %+v", got)
	}
}

func TestLinkedSubtaskRefusals(t *testing.T) {
	f := newSubIssueFixture(t)
	ctx := context.Background()
	refused := func(source, key string, iss *model.IssueDetail, extra, want string) {
		t.Helper()
		f.ask(t, source, key, iss, extra)
		for _, r := range f.o.pendingRefusals(f.parent.ID) {
			if r.key == key && r.source == source && strings.Contains(r.reason, want) {
				return
			}
		}
		// Already delivered by the loop.
		f.waitPrompt(t, want)
	}
	refused("m1", "other", f.outside, "", "is not a sub-issue")
	refused("m2", "late", f.first, "\nafter: schema", "leave out after:")

	for i := 1; i <= maxSubIssueAttempts; i++ {
		key := fmt.Sprintf("try-%d", i)
		f.ask(t, "a"+key, key, f.first, "")
		sub := f.byKey(t, key)
		if sub == nil {
			t.Fatalf("attempt %d was not started", i)
		}
		if i == 1 {
			refused("dup", "again", f.first, "", "already working on")
		}
		f.settle(t, sub, "It broke.", model.TaskFailed)
		f.waitPrompt(t, HandbackHeading+key)
		waitTaskStatus(t, f.st, f.parent.ID, model.TaskReview)
	}
	refused("last", "try-4", f.first, "", "the limit")
	refused("reuse", "try-1", f.second, "", "was used before")
	if f.byKey(t, "try-4") != nil {
		t.Fatal("the attempt limit did not hold")
	}
	// Ordinary subtasks still wait for the human's handback.
	before := f.fake.promptCount()
	f.subtask(t, f.parent.ID, "plain", "Plain work.", model.TaskReview, "")
	f.o.SyncSubtaskParents(ctx)
	for _, p := range f.fake.promptsCopy()[before:] {
		if strings.Contains(p, "Plain work.") {
			t.Fatal("an ordinary subtask's outcome was sent by itself")
		}
	}
}

func TestStoppedSubIssueStaysStopped(t *testing.T) {
	f := newSubIssueFixture(t)
	f.ask(t, "m1", "schema", f.first, "")
	f.settle(t, f.byKey(t, "schema"), "Half done.", model.TaskStopped)
	p := f.waitPrompt(t, HandbackHeading+"schema")
	if !strings.Contains(p, "stopped by the human; leave it to them") {
		t.Fatalf("outcome:\n%s", p)
	}
	waitTaskStatus(t, f.st, f.parent.ID, model.TaskReview)
	f.ask(t, "m2", "schema-2", f.first, "")
	if f.byKey(t, "schema-2") != nil {
		t.Fatal("a sub-issue the human stopped was started again")
	}
}

func TestPauseHoldsOutcomes(t *testing.T) {
	f := newSubIssueFixture(t)
	ctx := context.Background()
	f.ask(t, "m1", "schema", f.first, "")
	if _, err := f.o.Pause(ctx, PauseInput{ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	count := f.fake.promptCount()
	f.settle(t, f.byKey(t, "schema"), "Schema added.", model.TaskReview)
	f.o.SyncSubtaskParents(ctx)
	if f.fake.promptCount() != count {
		t.Fatal("an outcome woke the agent during a pause")
	}
	waitTaskStatus(t, f.st, f.parent.ID, model.TaskWaiting)
	if _, err := f.o.Resume(ctx, PauseInput{ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	f.o.noteSubtaskParent(f.parent.ID)
	f.waitPrompt(t, HandbackHeading+"schema")
}

func TestHumanVerdictCoversSubIssues(t *testing.T) {
	f := newSubIssueFixture(t)
	ctx := context.Background()
	f.ask(t, "m1", "schema", f.first, "")
	f.settle(t, f.byKey(t, "schema"), "Schema added.", model.TaskReview)
	f.waitPrompt(t, HandbackHeading+"schema")
	waitTaskStatus(t, f.st, f.parent.ID, model.TaskReview)

	if _, err := f.o.MarkDone(ctx, f.parent.ID); err != nil {
		t.Fatal(err)
	}
	if got := f.byKey(t, "schema").Status; got != model.TaskDone {
		t.Fatalf("subtask is %s, want done", got)
	}
	f.o.SyncIssues(ctx)
	if got := f.issueStatus(t, f.first.ID); got != model.IssueInReview {
		t.Fatalf("marking the task done moved the sub-issue to %s", got)
	}

	done := issueStatusp(model.IssueDone)
	if _, err := f.o.UpdateIssue(ctx, f.project.ID, f.issue.ID, IssueInput{Status: done}); err != nil {
		t.Fatal(err)
	}
	if got := f.issueStatus(t, f.first.ID); got != model.IssueDone {
		t.Fatalf("sub-issue is %s, want done with its parent", got)
	}
	if got := f.issueStatus(t, f.second.ID); got != model.IssueTodo {
		t.Fatalf("a sub-issue nobody worked on moved to %s", got)
	}
}

func TestLinkedSubtaskBranchesFromCoordinator(t *testing.T) {
	f := newSubIssueFixture(t)
	ctx := context.Background()
	f.ask(t, "m1", "schema", f.first, "")
	run, err := f.st.LatestRun(ctx, f.parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	run.Branch = "delta-agent/exports-abc123"
	// The live run writes its whole row from memory, so set the branch there too.
	f.o.mu.Lock()
	if ar := f.o.active[f.parent.ID]; ar != nil {
		ar.run.Branch = run.Branch
	}
	f.o.mu.Unlock()
	if err := f.st.UpdateRun(ctx, *run); err != nil {
		t.Fatal(err)
	}
	if got, err := f.o.subtaskBase(ctx, *f.byKey(t, "schema")); err != nil || got != run.Branch {
		t.Fatalf("base = %q, %v; want the coordinator's branch", got, err)
	}
	plain := f.subtask(t, f.parent.ID, "plain", "x", model.TaskReview, "")
	if got, err := f.o.subtaskBase(ctx, plain.Task); err != nil || got != run.Branch {
		t.Fatalf("an ordinary subtask starts from %q, %v; want its parent's branch", got, err)
	}
}
