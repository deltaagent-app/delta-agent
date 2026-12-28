package orchestrator

import (
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

func editCall(id string, more map[string]any) toolCall {
	in := map[string]any{"task_id": id}
	for k, v := range more {
		in[k] = v
	}
	return toolCall{editTaskName, in}
}

func linkCall(name, project, issue, task string) toolCall {
	return toolCall{name, map[string]any{"project_id": project, "issue": issue, "task_id": task}}
}

func followUpCall(id, title string) toolCall {
	return toolCall{followUpTaskName, map[string]any{"task_id": id, "title": title, "brief": "Do " + title + "."}}
}

func refusedWith(t *testing.T, call string, a toolAnswer, want string) {
	t.Helper()
	if !a.failed || !strings.Contains(a.text, want) {
		t.Errorf("%s: want a refusal with %q, got %s", call, want, a.text)
	}
}

func TestEditAQueuedTask(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	createQueuedIn(t, o, w.project, "tsk_a", "tsk_b", "tsk_c")
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)

	add := editCall("tsk_a", map[string]any{"title": "New title", "add_to_brief": "Mind the order.", "depends_on": "tsk_b"})
	got := actingTurn(t, o, chatOwner, thread, add, add)
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || !strings.Contains(got[1].Note, "Nothing happened again") {
		t.Fatalf("edit, repeated: %+v", got)
	}
	if now := taskNow(t, o, "tsk_a"); now.Title != "New title" || now.Prompt != "p\n\nMind the order." || now.DependsOn != "tsk_b" {
		t.Fatalf("task %+v", now)
	}
	// Later, the same text is there already.
	refusedWith(t, "again", actingTurn(t, o, chatOwner, thread, editCall("tsk_a", map[string]any{"add_to_brief": "Mind the order."}))[0], "holds that already")

	setTask(t, o, "tsk_c", model.TaskReview)
	calls := map[string]toolCall{
		"has left the queue":     editCall("tsk_c", map[string]any{"title": "x"}),
		"brief or add_to_brief":  editCall("tsk_a", map[string]any{"brief": "x", "add_to_brief": "y"}),
		"say what has to change": editCall("tsk_a", nil),
		"nothing would change":   editCall("tsk_a", map[string]any{"title": "New title"}),
		"not found":              editCall("tsk_a", map[string]any{"depends_on": "tsk_missing"}),
	}
	for want, call := range calls {
		refusedWith(t, want, actingTurn(t, o, chatOwner, thread, call)[0], want)
	}
}

// A card that replaces the brief does not write over a change made meanwhile,
// and does not edit a task that has started.
func TestEditCardIsCheckedAgain(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	createQueuedIn(t, o, w.project, "tsk_a", "tsk_b")
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	for _, id := range []string{"tsk_a", "tsk_b"} {
		if a := actingTurn(t, o, chatOwner, thread, editCall(id, map[string]any{"brief": "All new."}))[0]; a.State != model.ActionWaiting {
			t.Fatalf("on Ask: %s", a.text)
		}
		card := lastAction(t, o, chatOwner, thread)
		if id == "tsk_a" {
			other := "Changed by hand."
			must(o.EditTask(ctx, id, EditTaskInput{Prompt: &other}))(t)
		} else {
			setTask(t, o, id, model.TaskRunning)
		}
		if _, err := decide(t, o, chatOwner, thread, card.ID, "accept"); err == nil {
			t.Errorf("%s: accepted over the change", id)
		}
		if now := taskNow(t, o, id); now.Prompt == "All new." {
			t.Errorf("%s was overwritten", id)
		}
	}
}

func TestStartAQueuedTaskKeepsTheLimits(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	createQueuedIn(t, o, w.project, "tsk_a", "tsk_b", "tsk_c")
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	call := func(id string) toolAnswer {
		t.Helper()
		return actingTurn(t, o, chatOwner, thread, taskCall(startQueuedTaskName, id))[0]
	}
	dep := "tsk_c"
	must(o.EditTask(t.Context(), "tsk_b", EditTaskInput{DependsOn: &dep}))(t)
	refusedWith(t, "dependency", call("tsk_b"), "waits for task")
	setTask(t, o, "tsk_c", model.TaskFailed)
	refusedWith(t, "status", call("tsk_c"), "not queued")

	setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksPerDay: new(0)})
	if a := call("tsk_a"); a.State != model.ActionWaiting || lastAction(t, o, chatOwner, thread).Approval != model.ApprovalTasksToday {
		t.Errorf("at the daily limit: %s", a.text)
	}
}

// Unlike the queue's own order, a start now is refused while no place for a
// run is free.
func TestStartAQueuedTaskOnAFullQueue(t *testing.T) {
	f := newHandbackFixture(t)
	o := f.o
	// The parent's run holds the only place in this repository.
	setConfig(o, func(c *config.Config) { c.Queue.MaxPerRepo = 1 })
	setTask(t, o, f.parent.ID, model.TaskRunning)
	queued := must(o.CreateTask(t.Context(), CreateTaskInput{Title: "Later", Prompt: "do it", ProjectID: f.project.ID, AgentKind: "claude", Autostart: boolp(false)}))(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, f.project.ID)
	a := actingTurn(t, o, chatOwner, thread, taskCall(startQueuedTaskName, queued.ID))[0]
	if a.State == model.ActionDone || !strings.Contains(a.text, "place") {
		t.Errorf("a full queue: %s", a.text)
	}
	if now := taskNow(t, o, queued.ID); now.Status != model.TaskQueued {
		t.Errorf("status %s", now.Status)
	}
}

func TestStartAQueuedTaskAtTheUsageLimit(t *testing.T) {
	f := newHandbackFixture(t)
	o := f.o
	usage := &fakeUsage{}
	usage.set(claudeUsage("default", sessionAt(100)))
	o.SetUsageSource(usage)
	queued := must(o.CreateTask(t.Context(), CreateTaskInput{Title: "Later", Prompt: "do it", ProjectID: f.project.ID, AgentKind: "claude", Autostart: boolp(false)}))(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, f.project.ID)
	setLimits(t, o, chatOwner, thread, model.AgentLimits{KeptFreePercent: new(0)})
	a := actingTurn(t, o, chatOwner, thread, taskCall(startQueuedTaskName, queued.ID))[0]
	if a.State == model.ActionDone || !strings.Contains(a.text, "only the person starts it anyway") {
		t.Errorf("an exhausted subscription: %s", a.text)
	}
	if now := taskNow(t, o, queued.ID); now.Status != model.TaskQueued {
		t.Errorf("status %s", now.Status)
	}
}

func TestStartAQueuedTaskNow(t *testing.T) {
	f := newHandbackFixture(t)
	o, ctx := f.o, t.Context()
	queued := must(o.CreateTask(ctx, CreateTaskInput{Title: "Later", Prompt: "do it", ProjectID: f.project.ID, AgentKind: "claude", Autostart: boolp(false)}))(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, f.project.ID)
	call := taskCall(startQueuedTaskName, queued.ID)
	got := actingTurn(t, o, chatOwner, thread, call, call)
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || !strings.Contains(got[1].Note, "Nothing happened again") {
		t.Fatalf("start, repeated: %+v", got)
	}
	waitTaskStatus(t, f.st, queued.ID, model.TaskReview)
	if runs := must(f.st.ListRuns(ctx, queued.ID))(t); len(runs) != 1 {
		t.Fatalf("%d runs", len(runs))
	}
}

func TestLinkAndUnlinkATask(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	createQueuedIn(t, o, w.project, "tsk_a")
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	other := createTestProject(t, o, "Pulse", t.TempDir())
	createQueuedIn(t, o, other, "tsk_p")
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID, other.ID)
	call := func(c toolCall) toolAnswer {
		t.Helper()
		return actingTurn(t, o, chatOwner, thread, c)[0]
	}
	link := linkCall(linkTaskName, w.project.ID, iss.Identifier, "tsk_a")
	got := actingTurn(t, o, chatOwner, thread, link, link)
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || taskNow(t, o, "tsk_a").IssueID != iss.ID {
		t.Fatalf("link, repeated: %+v", got)
	}
	refusedWith(t, "linked already", call(link), "linked to "+iss.Identifier+" already")
	refusedWith(t, "other project", call(linkCall(linkTaskName, w.project.ID, iss.Identifier, "tsk_p")), "another project")

	unlink := linkCall(unlinkTaskName, w.project.ID, iss.Identifier, "tsk_a")
	got = actingTurn(t, o, chatOwner, thread, unlink, unlink)
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || taskNow(t, o, "tsk_a").IssueID != "" {
		t.Fatalf("unlink, repeated: %+v", got)
	}
	refusedWith(t, "not linked", call(unlink), "not linked")

	parked := inTriage(t, o, w.project.ID, "Not accepted")
	refusedWith(t, "triage", call(linkCall(linkTaskName, w.project.ID, parked.Identifier, "tsk_a")), "triage")
}

// An agent that closes issues by itself does not choose alone which tasks an
// issue is judged by.
func TestLinkingAsksAnAgentThatClosesIssues(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	createQueuedIn(t, o, w.project, "tsk_a")
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	setTask(t, o, "tsk_a", model.TaskDone)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	agent := must(o.st.GetThread(t.Context(), chatOwner, thread))(t).AgentID
	must(o.UpdateThreadAgent(t.Context(), chatOwner, agent, ThreadAgentPatch{CloseIssues: new(true)}, everyProject))(t)
	a := actingTurn(t, o, chatOwner, thread, linkCall(linkTaskName, w.project.ID, iss.Identifier, "tsk_a"))[0]
	if a.State != model.ActionWaiting || lastAction(t, o, chatOwner, thread).Approval != model.ApprovalIssueWork {
		t.Fatalf("done work put under an issue: %s", a.text)
	}
}

func TestFollowUpATask(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	createQueuedIn(t, o, w.project, "tsk_a")
	setTask(t, o, "tsk_a", model.TaskReview)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	call := followUpCall("tsk_a", "Docs")
	got := actingTurn(t, o, chatOwner, thread, call, call)
	id := startedID(t, got[0])
	// Asked again in a later turn it is still the one task.
	if startedID(t, got[1]) != id || startedID(t, actingTurn(t, o, chatOwner, thread, call)[0]) != id || len(tasksIn(t, o, w.project.ID)) != 2 {
		t.Fatalf("repeated: %+v", got)
	}
	now := taskNow(t, o, id)
	if now.ParentID != "tsk_a" || now.DependsOn != "tsk_a" || now.Status != model.TaskQueued || !strings.Contains(now.Context, chatTaskSection) {
		t.Fatalf("task %+v", now)
	}
	if view := must(o.GetTaskFor(t.Context(), chatOwner, id))(t); view.StartedBy == nil || view.StartedBy.ThreadID != thread {
		t.Errorf("started by %+v", view.StartedBy)
	}
	refusedWith(t, "no brief", actingTurn(t, o, chatOwner, thread, toolCall{followUpTaskName, map[string]any{"task_id": "tsk_a", "title": "x", "brief": " "}})[0], "brief is required")

	setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksPerDay: new(1)})
	if a := actingTurn(t, o, chatOwner, thread, followUpCall("tsk_a", "More"))[0]; a.State != model.ActionWaiting || len(tasksIn(t, o, w.project.ID)) != 2 {
		t.Errorf("at the daily limit: %s", a.text)
	}
}

func TestHandBackSubtasksFromAThread(t *testing.T) {
	f := newHandbackFixture(t)
	o := f.o
	sub := f.subtask(t, f.parent.ID, "api", "Added the endpoint.", model.TaskReview, "")
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, f.project.ID)
	call := taskCall(handBackName, f.parent.ID)
	// At the day's spending limit it waits for the person.
	setLimits(t, o, chatOwner, thread, model.AgentLimits{SpendPerDayCents: new(int64(0))})
	if a := actingTurn(t, o, chatOwner, thread, call)[0]; a.State != model.ActionWaiting || lastAction(t, o, chatOwner, thread).Approval != model.ApprovalSpentToday {
		t.Fatalf("at the spending limit: %s", a.text)
	}
	setLimits(t, o, chatOwner, thread, model.AgentLimits{})
	thread = agentThread(t, o, chatOwner, model.AutonomyAutopilot, f.project.ID)
	got := actingTurn(t, o, chatOwner, thread, call, call)
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || !strings.Contains(got[1].Note, "Nothing happened again") {
		t.Fatalf("hand back, repeated: %+v", got)
	}
	if prompt := f.lastPrompt(t); !strings.Contains(prompt, "Added the endpoint.") {
		t.Fatalf("delivered %q", prompt)
	}
	if now := taskNow(t, o, sub.ID); now.Status == model.TaskDone {
		t.Fatal("the subtask was marked done")
	}
	waitTaskStatus(t, f.st, f.parent.ID, model.TaskReview)
	n := len(f.fake.promptsCopy())
	refusedWith(t, "sent already", actingTurn(t, o, chatOwner, thread, call)[0], "no outcome is ready")
	refusedWith(t, "named again", actingTurn(t, o, chatOwner, thread, toolCall{handBackName, map[string]any{"task_id": f.parent.ID, "subtask_ids": []string{sub.ID}}})[0], "sent already")
	f.subtask(t, f.parent.ID, "ui", "Built it.", model.TaskReview, "")
	must(o.MarkDone(t.Context(), f.parent.ID))(t)
	refusedWith(t, "ended parent", actingTurn(t, o, chatOwner, thread, call)[0], "done")
	if len(f.fake.promptsCopy()) != n {
		t.Error("something was sent")
	}
}

// Every new action is refused to a person who may only look at the project,
// and a project out of their reach reads as not there.
func TestTaskManageActionsStayInReach(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	pulse, orbit := createTestProject(t, o, "Pulse", t.TempDir()), createTestProject(t, o, "Orbit", t.TempDir())
	cas := limitedPerson(t, o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: pulse.ID, Role: userauth.RoleViewer})
	createQueuedIn(t, o, pulse, "tsk_p")
	createQueuedIn(t, o, orbit, "tsk_o")
	all := func(p *model.Project, id string) []toolCall {
		iss := createTestIssue(t, o, p.ID, "In "+p.Name, IssueInput{})
		return []toolCall{editCall(id, map[string]any{"title": "x"}), taskCall(startQueuedTaskName, id),
			linkCall(linkTaskName, p.ID, iss.Identifier, id), linkCall(unlinkTaskName, p.ID, iss.Identifier, id),
			followUpCall(id, "More"), taskCall(handBackName, id)}
	}
	refused := func(thread, want string, calls []toolCall) {
		t.Helper()
		for i, a := range actingTurn(t, o, cas, thread, calls...) {
			if !a.failed || !strings.Contains(a.text, want) || strings.Contains(a.text, "Orbit") {
				t.Errorf("%s: %s", calls[i].name, a.text)
			}
		}
	}
	thread := agentThread(t, o, cas, model.AutonomyAutopilot, w.project.ID, pulse.ID)
	refused(thread, "only look", all(pulse, "tsk_p"))
	relink(t, o, cas, thread, w.project.ID, orbit.ID)
	refused(thread, "not found", all(orbit, "tsk_o"))
	if n := len(tasksIn(t, o, pulse.ID)) + len(tasksIn(t, o, orbit.ID)); n != 2 {
		t.Errorf("%d tasks", n)
	}
}

// A task that runs with more freedom than its project gives by default is the
// person's to edit and start.
func TestTaskManageKeepsThePermissionMode(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	setConfig(o, func(c *config.Config) { c.Queue.MaxConcurrent = -1 })
	task := must(o.CreateTask(ctx, CreateTaskInput{ProjectID: w.project.ID, Prompt: "Mine", AgentKind: "claude",
		PermissionMode: strp(model.PermissionFull)}))(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	calls := []toolCall{editCall(task.ID, map[string]any{"add_to_brief": "Also this."}), taskCall(startQueuedTaskName, task.ID)}
	for i, a := range actingTurn(t, o, chatOwner, thread, calls...) {
		refusedWith(t, calls[i].name, a, "more than")
	}
	next := startedID(t, actingTurn(t, o, chatOwner, thread, followUpCall(task.ID, "Next"))[0])
	if now := taskNow(t, o, next); now.PermissionMode == model.PermissionFull {
		t.Errorf("the follow-up took the freedom: %s", now.PermissionMode)
	}
}
