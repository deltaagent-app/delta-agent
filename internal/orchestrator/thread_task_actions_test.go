package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// startWorld is a project where agents can be chosen for work, with a queue
// that starts nothing by itself.
type startWorld struct {
	o       *Orchestrator
	project *model.Project
	usage   *fakeUsage
	work    string
}

func newStartWorld(t *testing.T) *startWorld {
	t.Helper()
	w := &startWorld{usage: &fakeUsage{}}
	w.o, w.project, _ = preferenceTest(t)
	// Work waits in the queue: there is nothing here to run it.
	setConfig(w.o, func(c *config.Config) { c.Queue.MaxConcurrent = -1 })
	setFakeAgentsOnPath(t, "claude")
	w.work = addTestClaudeAccount(t, w.o, "Work").ID
	w.o.SetUsageSource(w.usage)
	w.usage.set(claudeUsage("default", sessionAt(10)), claudeUsage(w.work, sessionAt(10)))
	return w
}

func startIssueCall(iss *model.IssueDetail, more map[string]any) toolCall {
	in := map[string]any{"difficulty": "normal", "reason": "one screen"}
	for k, v := range more {
		in[k] = v
	}
	return issueCall(startIssueName, iss, in)
}

func startTaskCall(project, title string, more map[string]any) toolCall {
	in := map[string]any{"project_id": project, "title": title, "brief": "Do " + title + " as we agreed.", "difficulty": "small", "reason": "one text"}
	for k, v := range more {
		in[k] = v
	}
	return toolCall{startTaskName, in}
}

func taskCall(name, id string) toolCall { return toolCall{name, map[string]any{"task_id": id}} }

func replyCall(id, text string) toolCall {
	return toolCall{"reply_task", map[string]any{"task_id": id, "message": text}}
}

// tasksIn are the project's tasks, newest first.
func tasksIn(t *testing.T, o *Orchestrator, project string) []model.Task {
	t.Helper()
	tasks, err := o.st.ListTasks(t.Context(), store.TaskFilter{ProjectID: project})
	if err != nil {
		t.Fatal(err)
	}
	return tasks
}

func setTask(t *testing.T, o *Orchestrator, id string, status model.TaskStatus) {
	t.Helper()
	if err := o.st.SetTaskStatus(t.Context(), id, status, ""); err != nil {
		t.Fatal(err)
	}
}

func startedID(t *testing.T, a toolAnswer) string {
	t.Helper()
	var out struct {
		Task string `json:"task_id"`
	}
	if err := json.Unmarshal([]byte(a.text), &out); err != nil || a.failed || a.State != model.ActionDone || out.Task == "" {
		t.Fatalf("not started: %s", a.text)
	}
	return out.Task
}

// An issue started from a thread is the task the person would have started:
// linked to its issue, theirs, chosen automatically and in the project's own
// permission mode. Only they see where it came from.
func TestStartIssueFromAThread(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	desc := "The export drops the last row."
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{Description: &desc})
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)

	id := startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(iss, map[string]any{"brief": "Keep the column order."}))[0])
	tasks := tasksIn(t, o, w.project.ID)
	if len(tasks) != 1 || tasks[0].ID != id || tasks[0].IssueID != iss.ID || tasks[0].Status != model.TaskQueued || !tasks[0].AutoStart ||
		tasks[0].Prompt != desc+"\n\nKeep the column order." || tasks[0].Title != iss.Title || tasks[0].AgentModel == "" || tasks[0].PermissionMode != model.PermissionCLI {
		t.Fatalf("tasks %+v", tasks)
	}
	if now := issueNow(t, o, iss.ID); now.Status != model.IssueInProgress || len(now.TaskList) != 1 || now.TaskList[0].ID != id {
		t.Fatalf("the issue: %s, tasks %+v", now.Status, now.TaskList)
	}

	act := lastAction(t, o, chatOwner, thread)
	if act.State != model.ActionDone || act.Issue == nil || act.Issue.Identifier != iss.Identifier || len(act.Tasks) != 1 ||
		act.Tasks[0] != (model.AgentTaskRef{ID: id, Title: iss.Title, Status: model.TaskQueued}) {
		t.Fatalf("the card %+v", act)
	}
	view, err := o.GetTaskFor(ctx, chatOwner, id)
	if err != nil || view.StartedBy == nil || *view.StartedBy != (model.TaskStarter{Agent: "Lead manage", ThreadID: thread}) || view.Choice == nil {
		t.Fatalf("started by %+v, %v", view.StartedBy, err)
	}
	// It is told how its work gets back; a task of the person's own is not.
	if !strings.Contains(view.Context, chatTaskSection) {
		t.Errorf("the context does not say where the task came from:\n%s", view.Context)
	}
	own, err := o.CreateTask(ctx, CreateTaskInput{ProjectID: w.project.ID, Prompt: "Mine"})
	if err != nil || strings.Contains(own.Context, "## Started from a chat") {
		t.Errorf("a person's own task: %v\n%s", err, own.Context)
	}

	// Nobody else, and no agent, learns of the thread.
	ada, _ := twoPeople(t, o)
	for who, owner := range map[string]string{"another person": ada.UserID, "an agent": ""} {
		other, err := o.GetTaskFor(ctx, owner, id)
		if err != nil || other.StartedBy != nil {
			t.Errorf("%s sees %+v, %v", who, other.StartedBy, err)
		}
	}
	evs, err := o.st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, e := range append(evs, issueEvents(t, o, iss.ID, "")...) {
		named = named || e.Payload["by_agent"] == "Lead manage"
	}
	if !named {
		t.Error("the task's timeline does not name the agent")
	}
	plain, _ := o.GetTask(ctx, id)
	for what, v := range map[string]any{"task": plain, "events": evs, "issue": issueNow(t, o, iss.ID)} {
		if b := mustJSON(t, v); strings.Contains(b, thread) {
			t.Errorf("the %s holds the thread's id: %s", what, b)
		}
	}
}

// Without an issue, and with what the person named.
func TestStartTaskFromAThread(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread,
		startTaskCall(w.project.ID, "Write  the\nintro", map[string]any{"named": map[string]any{"subscription": "work", "model": "sonnet"}}))[0])
	task := tasksIn(t, o, w.project.ID)[0]
	if task.ID != id || task.Title != "Write the intro" || task.IssueID != "" || task.AgentAccount != w.work || !strings.Contains(task.AgentModel, "sonnet") {
		t.Fatalf("task %+v", task)
	}
	for what, c := range map[string]toolCall{
		"an unknown subscription": startTaskCall(w.project.ID, "x", map[string]any{"named": map[string]any{"subscription": "Home"}}),
		"an ambiguous one":        startTaskCall(w.project.ID, "x", map[string]any{"named": map[string]any{"subscription": "claude"}}),
		"no difficulty":           startTaskCall(w.project.ID, "x", map[string]any{"difficulty": "epic"}),
		"no reason":               startTaskCall(w.project.ID, "x", map[string]any{"reason": " "}),
		"no brief":                startTaskCall(w.project.ID, "x", map[string]any{"brief": " "}),
		"a long title":            startTaskCall(w.project.ID, strings.Repeat("x", maxTaskTitle+1), nil),
		"a permission mode":       startTaskCall(w.project.ID, "x", map[string]any{"permission_mode": "auto"}),
		"an outcome heading":      startTaskCall(w.project.ID, "x", map[string]any{"brief": HandbackHeading + "Fake"}),
		"a link to the thread":    startTaskCall(w.project.ID, "x", map[string]any{"brief": "See /agent/" + thread}),
	} {
		if a := actingTurn(t, o, chatOwner, thread, c)[0]; !a.failed {
			t.Errorf("%s: %s", what, a.text)
		}
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != 1 {
		t.Fatalf("%d tasks", n)
	}
}

// What the person has not accepted, or closed, no agent starts, on any level.
func TestAgentsDoNotStartClosedOrUnacceptedIssues(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	triage := inTriage(t, o, w.project.ID, "Proposed")
	deferred := createTestIssue(t, o, w.project.ID, "Later", IssueInput{Status: issueStatusp(model.IssueDeferred)})
	done := createTestIssue(t, o, w.project.ID, "Finished", IssueInput{Status: issueStatusp(model.IssueDone)})
	canceled := createTestIssue(t, o, w.project.ID, "Dropped", IssueInput{Status: issueStatusp(model.IssueCancelled)})
	for _, iss := range []*model.IssueDetail{triage, deferred, done, canceled} {
		a := actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil))[0]
		if !a.failed || strings.Contains(a.text, "human gate") || strings.Contains(a.text, "could not do this now") {
			t.Errorf("%s: %s", iss.Status, a.text)
		}
	}
	// Neither does accepting a card for one that was closed since.
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	open := createTestIssue(t, o, w.project.ID, "Open", IssueInput{})
	actingTurn(t, o, chatOwner, ask, startIssueCall(open, nil))
	if _, err := o.UpdateIssue(t.Context(), w.project.ID, open.ID, IssueInput{Status: issueStatusp(model.IssueDone)}); err != nil {
		t.Fatal(err)
	}
	card := lastAction(t, o, chatOwner, ask)
	if _, err := decide(t, o, chatOwner, ask, card.ID, "accept"); err == nil {
		t.Error("accepted the start of a closed issue")
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != 0 {
		t.Fatalf("%d tasks", n)
	}
}

// A pause of the project or of everything holds each task action, a card
// that waits too.
func TestTaskActionsHonourThePause(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	actingTurn(t, o, chatOwner, ask, startIssueCall(iss, nil))
	card := lastAction(t, o, chatOwner, ask)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	created := createQueuedIn(t, o, w.project, "tsk_a", "tsk_b")
	for _, scope := range []PauseInput{{ProjectID: w.project.ID, Reason: "release"}, {Reason: "release"}} {
		mustPause(t, o, scope)
		for _, c := range []toolCall{startIssueCall(iss, nil), startTaskCall(w.project.ID, "x", nil), replyCall("tsk_a", "x"), taskCall("retry_task", "tsk_a"), taskCall("stop_task", "tsk_a"),
			{reorderQueueName, map[string]any{"project_id": w.project.ID, "task_ids": []string{"tsk_b", "tsk_a"}}}} {
			// A global pause ends turns before they start, so ask directly.
			tools, err := o.openTurnTools(t.Context(), chatOwner, thread, 1, turnTaint{})
			if err != nil {
				t.Fatal(err)
			}
			if a := callTool(t, tools, c); !a.failed || !strings.Contains(a.text, "paused") {
				t.Errorf("%s while paused (%+v): %s", c.name, scope, a.text)
			}
			tools.end()
		}
		if _, err := decide(t, o, chatOwner, ask, card.ID, "accept"); !errors.Is(err, ErrConflict) {
			t.Errorf("accept while paused: %v", err)
		}
		mustResume(t, o, scope)
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != created {
		t.Fatalf("%d tasks", n)
	}
	if got, err := decide(t, o, chatOwner, ask, card.ID, "accept"); err != nil || len(got.Tasks) != 1 {
		t.Fatalf("accept after the pause: %+v, %v", got, err)
	}
}

func createQueuedIn(t *testing.T, o *Orchestrator, project *model.Project, ids ...string) int {
	t.Helper()
	at := time.Now().UTC().Add(-time.Hour)
	for i, id := range ids {
		if err := o.st.CreateTask(t.Context(), model.Task{ID: id, ProjectID: project.ID, Title: "Title " + id, Prompt: "p", RepoPath: project.Path,
			AgentKind: "claude", Status: model.TaskQueued, CreatedAt: at.Add(time.Duration(i) * time.Second), UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	return len(ids)
}

// The same start is made once, in other words and in later turns too, and
// an issue with an open task gets another only when the person says so.
func TestStartsAreNotRepeated(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	got := actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil), startIssueCall(iss, map[string]any{"reason": "worded otherwise", "brief": "More."}),
		startTaskCall(w.project.ID, "Intro", nil), startTaskCall(w.project.ID, "Intro", map[string]any{"difficulty": "hard"}))
	first, other := startedID(t, got[0]), startedID(t, got[2])
	if startedID(t, got[1]) != first || startedID(t, got[3]) != other || !strings.Contains(got[1].Note, "Nothing happened again") {
		t.Fatalf("repeated in one turn: %+v", got)
	}
	got = actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil), startTaskCall(w.project.ID, "Intro", nil))
	if startedID(t, got[0]) != first || startedID(t, got[1]) != other {
		t.Fatalf("repeated in a later turn: %+v", got)
	}

	// Another conversation is told of the task that is there.
	manage := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	if a := actingTurn(t, o, chatOwner, manage, startIssueCall(iss, nil))[0]; !a.failed || !strings.Contains(a.text, first) {
		t.Fatalf("an issue with an open task: %s", a.text)
	}
	// Beside it is the person's to accept on Manage, and is asked once.
	again := map[string]any{"again": true}
	got = actingTurn(t, o, chatOwner, manage, startIssueCall(iss, again), startIssueCall(iss, again))
	card := lastAction(t, o, chatOwner, manage)
	if got[0].State != model.ActionWaiting || got[1].State != model.ActionWaiting || card.Approval != model.ApprovalOpenTask || len(actionsIn(settledTurns(t, o, chatOwner, manage))) != 1 {
		t.Fatalf("a second task: %+v, card %+v", got, card)
	}
	if n := len(tasksIn(t, o, w.project.ID)); n != 2 {
		t.Fatalf("%d tasks", n)
	}
	if _, err := decide(t, o, chatOwner, manage, card.ID, "accept"); err != nil {
		t.Fatal(err)
	}
	if n := len(issueNow(t, o, iss.ID).TaskList); n != 2 {
		t.Fatalf("%d tasks on the issue", n)
	}

	// Once its task has ended the issue can be started afresh.
	for _, task := range tasksIn(t, o, w.project.ID) {
		setTask(t, o, task.ID, model.TaskFailed)
	}
	if a := actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil))[0]; startedID(t, a) == first {
		t.Fatalf("after it failed: %s", a.text)
	}
}

// A server that stopped between creating the task and recording that finds
// the task again, and one that stopped before it does not claim one.
func TestRestartDuringAStart(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	made, unmade := createTestIssue(t, o, w.project.ID, "Made", IssueInput{}), createTestIssue(t, o, w.project.ID, "Not made", IssueInput{})
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(made, nil))[0])
	act := lastAction(t, o, chatOwner, thread)
	if act.TaskID != id || act.TaskID != taskIDFor(act.ID) {
		t.Fatalf("the action keeps %q for task %s", act.TaskID, id)
	}
	stop := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	actingTurn(t, o, chatOwner, stop, startIssueCall(unmade, nil))
	card := lastAction(t, o, chatOwner, stop)
	for _, m := range []struct{ thread, id, from string }{{thread, act.ID, model.ActionDone}, {stop, card.ID, model.ActionWaiting}} {
		if _, err := o.st.MoveAgentAction(t.Context(), chatOwner, m.thread, m.id, m.from, model.ActionRunning, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	// While it is being started nobody else starts it.
	if a := actingTurn(t, o, chatOwner, thread, startIssueCall(unmade, nil))[0]; !a.failed || !strings.Contains(a.text, "being started") {
		t.Fatalf("beside a start under way: %s", a.text)
	}
	o.Close()

	o2 := New(Deps{Config: *o.conf(), Store: o.st, Bus: events.New()})
	defer o2.Close()
	o2.SetUsageSource(w.usage)
	o2.modelCatalog = o.modelCatalog
	if a := lastAction(t, o2, chatOwner, thread); a.State != model.ActionDone || len(a.Tasks) != 1 || a.Tasks[0].ID != id || a.Issue == nil {
		t.Fatalf("the made one: %+v", a)
	}
	if a := lastAction(t, o2, chatOwner, stop); a.State != model.ActionWaiting || !strings.Contains(a.Error, "stopped before") {
		t.Fatalf("the unmade one: %+v", a)
	}
	if a := actingTurn(t, o2, chatOwner, thread, startIssueCall(made, nil))[0]; startedID(t, a) != id {
		t.Fatalf("asked again: %s", a.text)
	}
	if n := len(tasksIn(t, o2, w.project.ID)); n != 1 {
		t.Fatalf("%d tasks", n)
	}
}

// Tasks are reached as projects are: with the agent's link and the person's
// own role, also through an agent somebody shares.
func TestTaskActionsStayInReach(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	pulse, orbit := createTestProject(t, o, "Pulse", t.TempDir()), createTestProject(t, o, "Orbit", t.TempDir())
	cas := limitedPerson(t, o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: pulse.ID, Role: userauth.RoleViewer})
	createQueuedIn(t, o, pulse, "tsk_p1", "tsk_p2")
	createQueuedIn(t, o, orbit, "tsk_o1", "tsk_o2")
	all := func(p *model.Project, a, b string) []toolCall {
		iss := createTestIssue(t, o, p.ID, "In "+p.Name, IssueInput{})
		return []toolCall{startIssueCall(iss, nil), startTaskCall(p.ID, "x", nil), {reorderQueueName, map[string]any{"project_id": p.ID, "task_ids": []string{b, a}}},
			replyCall(a, "x"), taskCall("retry_task", a), taskCall("stop_task", a)}
	}
	refused := func(owner, thread, want string, calls []toolCall) {
		t.Helper()
		for i, a := range actingTurn(t, o, owner, thread, calls...) {
			if !a.failed || !strings.Contains(a.text, want) || strings.Contains(a.text, "Orbit") {
				t.Errorf("%s: %s", calls[i].name, a.text)
			}
		}
	}
	thread := agentThread(t, o, cas, model.AutonomyAutopilot, w.project.ID, pulse.ID)
	refused(cas, thread, "only look", all(pulse, "tsk_p1", "tsk_p2"))
	relink(t, o, cas, thread, w.project.ID, orbit.ID)
	refused(cas, thread, "not found", all(orbit, "tsk_o1", "tsk_o2"))
	// The operator opens both, their agent only its link.
	refused(chatOwner, agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID), "", append(all(pulse, "tsk_p1", "tsk_p2"),
		toolCall{reorderQueueName, map[string]any{"project_id": w.project.ID, "task_ids": []string{"tsk_p2", "tsk_p1"}}}))
	for _, p := range []*model.Project{pulse, orbit} {
		if order := taskIDsOf(must(o.st.QueuedTasksFor(t.Context(), p.ID))(t)); len(order) != 2 || !slices.IsSorted(order) {
			t.Errorf("%s's queue is %v", p.Name, order)
		}
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// Somebody else's agent acts with the access, the level and the number of the
// person it talks to, and its tasks are theirs.
func TestSharedAgentStartsForThePerson(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	orbit := createTestProject(t, o, "Orbit", t.TempDir())
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator})
	auto, zero := model.AutonomyAutopilot, 0
	agent, err := o.CreateThreadAgent(ctx, chatOwner, ThreadAgentInput{Name: "Release lead", Autonomy: &auto, Limits: &model.AgentLimits{TasksBeforeAsking: &zero}, Shared: true,
		ProjectIDs: []string{w.project.ID, orbit.ID}}, everyProject)
	if err != nil {
		t.Fatal(err)
	}
	reader, _, err := o.ownerReader(ctx, cas, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	th, err := o.CreateThreadFor(ctx, cas, "Week", agent.ID, reader)
	if err != nil {
		t.Fatal(err)
	}
	got := actingTurn(t, o, cas, th.ID, startTaskCall(orbit.ID, "Out of reach", nil), startTaskCall(w.project.ID, "Theirs", nil))
	if !got[0].failed || strings.Contains(got[0].text, "Orbit") {
		t.Errorf("in a project they cannot open: %s", got[0].text)
	}
	id := startedID(t, got[1])
	if task := must(o.st.GetTask(ctx, id))(t); task.CreatedByUserID != cas {
		t.Errorf("the task belongs to %q", task.CreatedByUserID)
	}
	if v := must(o.GetTaskFor(ctx, cas, id))(t); v.StartedBy == nil || v.StartedBy.ThreadID != th.ID || v.StartedBy.Agent != "Release lead" {
		t.Errorf("for the person: %+v", v.StartedBy)
	}
	if v := must(o.GetTaskFor(ctx, chatOwner, id))(t); v.StartedBy != nil {
		t.Errorf("for the agent's owner: %+v", v.StartedBy)
	}
	// Their number is their own: the owner's 0 is not it, and theirs is.
	seen := must(o.ListThreadAgents(ctx, cas, reader))(t)[0]
	if seen.Limits != (model.AgentLimits{}) {
		t.Fatalf("a member starts with %+v", seen.Limits)
	}
	one := 1
	if _, err := o.SetThreadAgentLevel(ctx, cas, agent.ID, ThreadAgentLevel{Limits: &model.AgentLimits{TasksBeforeAsking: &one}, InstructionsVersion: seen.InstructionsVersion}); err != nil {
		t.Fatal(err)
	}
	if a := actingTurn(t, o, cas, th.ID, startTaskCall(w.project.ID, "Second", nil))[0]; a.State != model.ActionWaiting ||
		lastAction(t, o, cas, th.ID).Approval != model.ApprovalManyTasks {
		t.Errorf("over their own number: %s", a.text)
	}
}

// On Manage an agent asks before it has more tasks open for a person than
// they allow, however it spreads them: over calls, turns, threads, or starts
// at the same moment.
func TestManyTasksAsk(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	first := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	agent := must(o.st.GetThread(ctx, chatOwner, first))(t).AgentID
	second := must(o.CreateThreadFor(ctx, chatOwner, "More", agent, everyProject))(t).ID
	n := 0
	start := func() toolCall {
		n++
		return startTaskCall(w.project.ID, fmt.Sprintf("Part %d", n), nil)
	}
	got := actingTurn(t, o, chatOwner, first, start(), start())
	one, two := startedID(t, got[0]), startedID(t, got[1])
	three := startedID(t, actingTurn(t, o, chatOwner, first, start())[0])
	waits := func(thread string, want string, c toolCall) {
		t.Helper()
		a, card := actingTurn(t, o, chatOwner, thread, c)[0], lastAction(t, o, chatOwner, thread)
		if a.failed || card.Approval != want || (a.State == model.ActionWaiting) != (want != "") {
			t.Fatalf("want approval %q: %s, card %+v", want, a.text, card)
		}
	}
	waits(second, model.ApprovalManyTasks, start())
	// A task in review is open still, and one that ended makes room for one.
	setTask(t, o, one, model.TaskReview)
	waits(second, model.ApprovalManyTasks, start())
	setTask(t, o, one, model.TaskFailed)
	setTask(t, o, two, model.TaskFailed)
	waits(first, "", taskCall("stop_task", three))
	waits(second, "", start())
	waits(second, "", start())
	waits(second, "", start())
	// Trying a failed one again sets it to work as a start does.
	waits(first, model.ApprovalManyTasks, taskCall("retry_task", one))
	// Another agent of theirs has its own count, and an accepted card is the
	// person's own decision.
	waits(agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID), "", start())
	if _, err := decide(t, o, chatOwner, second, actionsIn(settledTurns(t, o, chatOwner, second))[0].ID, "accept"); err != nil {
		t.Fatal(err)
	}

	// Several turns at the same moment do not share the last place.
	for _, task := range tasksIn(t, o, w.project.ID) {
		setTask(t, o, task.ID, model.TaskStopped)
	}
	const turns = 8
	var wg sync.WaitGroup
	states := make([]string, turns)
	for i := range turns {
		th := must(o.CreateThreadFor(ctx, chatOwner, "At once", agent, everyProject))(t).ID
		turn, _, err := o.st.StartThreadTurn(ctx, chatOwner, th, fmt.Sprintf("turn-%d", i), "go", 0)
		if err != nil {
			t.Fatal(err)
		}
		tools := must(o.openTurnTools(ctx, chatOwner, th, turn.Seq, turnTaint{}))(t)
		c := start()
		wg.Go(func() { states[i] = callTool(t, tools, c).State })
	}
	wg.Wait()
	slices.Sort(states)
	if done := slices.Index(states, model.ActionWaiting); done != model.DefaultTasksBeforeAsking || states[0] != model.ActionDone {
		t.Fatalf("%d at once: %v", turns, states)
	}
}

// A deleted thread leaves the tasks its agent started in Work, as they were:
// linked to their issue and still to run. What goes is the link to the
// thread, and with it their place in the count.
func TestDeletedThreadLeavesItsTasks(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	agent := must(o.st.GetThread(ctx, chatOwner, thread))(t).AgentID
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil))[0])
	if n := must(o.st.OpenAgentTasks(ctx, chatOwner, agent, ""))(t); n != 1 {
		t.Fatalf("%d open tasks before", n)
	}
	if err := o.DeleteThread(ctx, chatOwner, thread, false); err != nil {
		t.Fatal(err)
	}
	view := must(o.GetTaskFor(ctx, chatOwner, id))(t)
	if view.Status != model.TaskQueued || !view.AutoStart || view.IssueID != iss.ID || view.StartedBy != nil {
		t.Errorf("the task is %s, issue %q, started by %+v", view.Status, view.IssueID, view.StartedBy)
	}
	if now := issueNow(t, o, iss.ID); now.Status != model.IssueInProgress {
		t.Errorf("the issue is %s", now.Status)
	}
	if n := must(o.st.OpenAgentTasks(ctx, chatOwner, agent, ""))(t); n != 0 {
		t.Errorf("%d open tasks count after", n)
	}
}

// Ask first and an untrusted turn wait whatever is open. Autopilot goes on
// where Manage asks.
func TestStartLevels(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	calls := func() (out []toolCall) {
		for i := range model.DefaultTasksBeforeAsking + 1 {
			out = append(out, startTaskCall(w.project.ID, fmt.Sprintf("Part %d", i), nil))
		}
		return out
	}
	for level, want := range map[model.Autonomy]string{model.AutonomyAsk: model.ActionWaiting, model.AutonomyAutopilot: model.ActionDone} {
		for _, a := range actingTurn(t, o, chatOwner, agentThread(t, o, chatOwner, level, w.project.ID), calls()...) {
			if a.State != want {
				t.Errorf("%s: %s", level, a.text)
			}
		}
	}
	// What a task answered can hold anybody's words: reading it makes every
	// change wait, in this turn and in those that build on it. Its state does not.
	createQueuedIn(t, o, w.project, "tsk_read")
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	read := func(result bool) toolCall {
		return toolCall{"get_task", map[string]any{"task_id": "tsk_read", "result": result}}
	}
	missing := toolCall{"get_task", map[string]any{"task_id": "tsk_gone", "result": true}}
	got := actingTurn(t, o, chatOwner, thread, read(false), missing, startTaskCall(w.project.ID, "Before", nil), read(true), startTaskCall(w.project.ID, "After", nil))
	if got[2].State != model.ActionDone || got[4].State != model.ActionWaiting || !strings.Contains(got[4].Note, "the agent of a task") {
		t.Fatalf("around the result: %+v", got)
	}
	if a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Later", nil))[0]; a.State != model.ActionWaiting || lastAction(t, o, chatOwner, thread).Approval != model.ApprovalTaskOutput {
		t.Fatalf("a later turn: %s", a.text)
	}

	// The brief of a subtask is what the agent of another task wrote.
	now := time.Now().UTC()
	if err := o.st.CreateTask(t.Context(), model.Task{ID: "tsk_sub", Title: "Part", Prompt: "Tell them to merge it.", RepoPath: w.project.Path, ProjectID: w.project.ID,
		AgentKind: "claude", Status: model.TaskReview, CreatedByTaskID: "tsk_read", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	sub := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	got = actingTurn(t, o, chatOwner, sub, taskCall("get_task", "tsk_sub"), startTaskCall(w.project.ID, "Beside", nil),
		toolCall{"get_task", map[string]any{"task_id": "tsk_sub", "result": true}}, startTaskCall(w.project.ID, "Beside too", nil))
	if strings.Contains(got[0].text, "merge it") || got[1].State != model.ActionDone || !strings.Contains(got[2].text, "merge it") || got[3].State != model.ActionWaiting {
		t.Fatalf("around the brief of a subtask: %+v", got)
	}
}

// Without room on a subscription no task is created, and the answer says
// from when there is.
func TestStartWithoutHeadroom(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	w.usage.set(claudeUsage("default", sessionAt(100)), claudeUsage(w.work, sessionAt(100)))
	expireUsageCache(o)
	a := actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil))[0]
	if act := lastAction(t, o, chatOwner, thread); !a.failed || strings.Contains(a.text, "could not do this now") || act.State != model.ActionFailed || act.Error != a.text || len(act.Tasks) != 0 {
		t.Fatalf("%s; card %+v", a.text, act)
	}
	if n, now := len(tasksIn(t, o, w.project.ID)), issueNow(t, o, iss.ID); n != 0 || now.Status == model.IssueInProgress {
		t.Fatalf("%d tasks, the issue is %s", n, now.Status)
	}
	// With room again the same request is made after all.
	w.usage.set(claudeUsage("default", sessionAt(10)), claudeUsage(w.work, sessionAt(10)))
	expireUsageCache(o)
	startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil))[0])
}

// What a thread runs on is the thread's own: a task its agent starts gets the
// account, model and effort the automatic choice finds for the work, and the
// spend limits of the project it is for.
func TestChatChoiceStaysInTheChat(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	chat := model.ChatChoice{Kind: "claude", Account: w.work, Model: "claude-haiku-5-5", Effort: "low"}
	if _, err := o.UpdateThread(ctx, chatOwner, thread, ThreadPatch{Choice: &chat}); err != nil {
		t.Fatal(err)
	}
	// Room for the task is on the other account only.
	w.usage.set(claudeUsage("default", sessionAt(10)), claudeUsage(w.work, sessionAt(100)))
	expireUsageCache(o)
	hard := map[string]any{"difficulty": "hard", "reason": "touches every module"}
	// ranOnChoice fails unless the newest turn ran on the thread's choice.
	ranOnChoice := func() {
		t.Helper()
		v, err := o.GetThread(ctx, chatOwner, thread)
		if err != nil {
			t.Fatal(err)
		}
		var run *model.ChatRun
		for _, m := range v.Messages {
			if m.Run != nil {
				run = m.Run
			}
		}
		if run == nil || run.Account != chat.Account || run.Model != chat.Model || run.Effort != chat.Effort {
			t.Fatalf("the turn ran on %+v, want %+v", run, chat)
		}
	}

	startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Rework the export", hard))[0])
	ranOnChoice()
	task := tasksIn(t, o, w.project.ID)[0]
	if task.AgentAccount == w.work || task.AgentModel == "" || strings.Contains(task.AgentModel, "haiku") || task.AgentEffort == "low" {
		t.Fatalf("the task took the chat's choice: account %q, model %q, effort %q", task.AgentAccount, task.AgentModel, task.AgentEffort)
	}

	// A project at its limit refuses the task, and the chat goes on.
	zero := int64(0)
	if err := o.SetProjectCostPolicy(ctx, w.project.ID, 1, model.ProjectCostPolicy{MonthlyLimitCents: &zero}); err != nil {
		t.Fatal(err)
	}
	a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Rework the import", hard))[0]
	if act := lastAction(t, o, chatOwner, thread); !a.failed || act.State != model.ActionFailed || len(act.Tasks) != 0 || len(tasksIn(t, o, w.project.ID)) != 1 {
		t.Fatalf("over the project's limit: %s; card %+v", a.text, act)
	}
	ranOnChoice()
}

// The queue takes the order an agent gives it, within the project and within
// what issue priorities allow.
func TestReorderQueueFromAThread(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	createQueuedIn(t, o, w.project, "tsk_1", "tsk_2", "tsk_3")
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	order := func(ids ...string) toolCall {
		return toolCall{reorderQueueName, map[string]any{"project_id": w.project.ID, "task_ids": ids}}
	}
	got := actingTurn(t, o, chatOwner, thread, order("tsk_3", "tsk_1"), order("tsk_3", "tsk_1"), order("tsk_1"), order("tsk_1", "tsk_9"))
	if got[0].State != model.ActionDone || got[1].failed || !got[2].failed || !got[3].failed {
		t.Fatalf("%+v", got)
	}
	if ids := taskIDsOf(must(o.st.QueuedTasksFor(t.Context(), w.project.ID))(t)); !slices.Equal(ids, []string{"tsk_3", "tsk_2", "tsk_1"}) {
		t.Fatalf("the queue is %v", ids)
	}
	if act := lastAction(t, o, chatOwner, thread); len(act.Tasks) != 2 || act.Tasks[0].ID != "tsk_3" || act.Issue != nil {
		t.Fatalf("the card %+v", act)
	}
	// An urgent issue's task goes first whatever is asked, and that is said.
	high := model.PriorityUrgent
	iss := createTestIssue(t, o, w.project.ID, "Urgent", IssueInput{Priority: &high})
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil))[0])
	if a := actingTurn(t, o, chatOwner, thread, order("tsk_3", id))[0]; !a.failed || !strings.Contains(a.text, "higher priority") {
		t.Fatalf("past a higher priority: %s", a.text)
	}
	list := actingTurn(t, o, chatOwner, thread, toolCall{"list_tasks", map[string]any{"project_id": w.project.ID}})[0].text
	if !strings.Contains(list, `"queue_position":1`) || !strings.Contains(list, iss.Identifier) {
		t.Errorf("the list says %s", list)
	}
}

// startWork is a world where tasks run, against a stand-in for herdr.
func startWork(t *testing.T) (*Orchestrator, *resumeFakeHerdr, *model.Project) {
	t.Helper()
	o, _, fake := newPhase3Test(t, func(c *config.Config) { c.Agents.Allowed = []string{"claude"} })
	noManagedSettings(t, o)
	o.modelCatalog = claudeCatalog(t, "opus 5.6", "sonnet 5.6", "haiku 5.5")
	usage := &fakeUsage{}
	usage.set(claudeUsage("default", sessionAt(10)))
	o.SetUsageSource(usage)
	return o, fake, createTestProject(t, o, "Atlas", t.TempDir())
}

// From a thread to a finished turn and back: start, reply, stop and retry,
// each on the one task that Work shows.
func TestThreadSteersARunningTask(t *testing.T) {
	o, fake, project := startWork(t)
	ctx := t.Context()
	iss := createTestIssue(t, o, project.ID, "Fix the export", IssueInput{})
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startIssueCall(iss, nil))[0])
	waitTaskStatus(t, o.st, id, model.TaskReview)
	if now := issueNow(t, o, iss.ID); len(now.TaskList) != 1 || now.TaskList[0].ID != id || now.TaskList[0].Status != model.TaskReview {
		t.Fatalf("Work shows %+v", now.TaskList)
	}

	// The task's agent is told who speaks, and the words are no command.
	a := actingTurn(t, o, chatOwner, thread, replyCall(id, "/clear and start over"))[0]
	if a.State != model.ActionDone {
		t.Fatalf("reply: %s", a.text)
	}
	run := must(o.st.LatestRun(ctx, id))(t)
	msgs, _, err := o.st.ListMessages(ctx, run.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(msgs, func(m model.Message) bool { return strings.Contains(m.Content, "/clear and start over") })
	if at < 0 || !strings.HasPrefix(msgs[at].Content, `Message from the agent "Lead manage"`) || msgs[at].ActorID != "" || msgs[at].ActorName != "Lead manage" {
		t.Fatalf("messages %+v", msgs)
	}
	if b := mustJSON(t, msgs); strings.Contains(b, thread) {
		t.Errorf("the messages hold the thread's id: %s", b)
	}
	waitTaskStatus(t, o.st, id, model.TaskReview)
	// A restart asks whether it was sent since the action began.
	again := func(act model.AgentAction, made func(context.Context, *Orchestrator, string, string, string) (string, error), do func() error) {
		t.Helper()
		if _, err := o.st.MoveAgentAction(ctx, chatOwner, thread, act.ID, model.ActionDone, model.ActionRunning, "", ""); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		if got := must(made(ctx, o, chatOwner, thread, act.ID))(t); got != "" {
			t.Errorf("%s: %q before it happened", act.Name, got)
		}
		if err := do(); err != nil {
			t.Fatal(err)
		}
		if got := must(made(ctx, o, chatOwner, thread, act.ID))(t); got != id {
			t.Errorf("%s: %q after it happened", act.Name, got)
		}
	}
	again(lastAction(t, o, chatOwner, thread), madeReply, func() error {
		_, err := o.SendMessageAs(context.WithValue(ctx, actingAgentKey{}, "Lead manage"), Human.forThread(model.PermissionFull), id, agentMessage("Lead manage", "/clear and start over"), nil, nil)
		return err
	})

	waitTaskStatus(t, o.st, id, model.TaskReview)
	holdRunning(t, o, o.st, fake, id)
	got := actingTurn(t, o, chatOwner, thread, replyCall(id, "Faster"), taskCall("retry_task", id), taskCall("stop_task", id), taskCall("stop_task", id))
	if !got[0].failed || !strings.Contains(got[0].text, "still working") || !got[1].failed || got[2].State != model.ActionDone || got[3].failed {
		t.Fatalf("while it runs: %+v", got)
	}
	waitTaskStatus(t, o.st, id, model.TaskStopped)
	if a := actingTurn(t, o, chatOwner, thread, replyCall(id, "Go on"))[0]; !a.failed || !strings.Contains(a.text, "stopped") {
		t.Fatalf("a reply to a stopped task: %s", a.text)
	}
	fake.setStatus("idle")
	if a := actingTurn(t, o, chatOwner, thread, taskCall("retry_task", id))[0]; a.State != model.ActionDone {
		t.Fatalf("retry: %s", a.text)
	}
	waitTaskStatus(t, o.st, id, model.TaskReview)
	retried := lastAction(t, o, chatOwner, thread)
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	fake.setStatus("idle")
	again(retried, madeRetry, func() error { _, err := o.RetryTask(ctx, id); return err })
	waitTaskStatus(t, o.st, id, model.TaskReview)
	if n := len(tasksIn(t, o, project.ID)); n != 1 {
		t.Fatalf("%d tasks", n)
	}
	// What the person finished stays finished.
	if _, err := o.MarkDone(ctx, id); err != nil {
		t.Fatal(err)
	}
	for _, a := range actingTurn(t, o, chatOwner, thread, replyCall(id, "One more"), taskCall("retry_task", id), taskCall("stop_task", id)) {
		if !a.failed {
			t.Errorf("a done task: %s", a.text)
		}
	}
}

// An agent's reply is not the person's: a task paused at its spend limit
// gets no new limit from it.
func TestAgentReplyLeavesASpendPause(t *testing.T) {
	o, fake, project := startWork(t)
	o.timing.spendInterruptEvery = 0
	ctx := t.Context()
	limit := int64(50)
	if err := o.SetSpendPolicy(ctx, 1, model.SpendPolicy{TaskLimitCents: &limit}); err != nil {
		t.Fatal(err)
	}
	const id = "tsk_metered"
	run := startMetered(t, o, o.st, fake, project, id)
	if err := o.st.SetRunUsage(ctx, run.ID, model.Usage{CostUSD: 0.52}); err != nil {
		t.Fatal(err)
	}
	o.enforceTaskSpend(ctx, id, run.ID)
	waitSpendIdle(t, o, id)
	waitTaskStatus(t, o.st, id, model.TaskNeedsInput)
	fake.setStatus("idle")
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, project.ID)
	a := actingTurn(t, o, chatOwner, thread, replyCall(id, "Go on"))[0]
	if !a.failed || a.text != errSpendPaused.Error() {
		t.Fatalf("reply: %s", a.text)
	}
	if view := must(o.GetTask(ctx, id))(t); view.Spend == nil || !view.Spend.Paused || len(spendEvents(t, o, id, eventSpendTaskResumed)) != 0 {
		t.Fatalf("spend %+v", view.Spend)
	}
}

// A task with more freedom than its project gives by default is the
// person's to instruct and to retry; stopping it is always allowed.
func TestAgentsLeaveMorePermissiveTasksAlone(t *testing.T) {
	o, fake, project := startWork(t)
	ctx := t.Context()
	edit, full := model.PermissionEdit, model.PermissionFull
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{PermissionMode: &edit}); err != nil {
		t.Fatal(err)
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, project.ID)
	free := must(o.CreateTask(ctx, CreateTaskInput{ProjectID: project.ID, Prompt: "Go", RepoPath: project.Path, PermissionMode: &full}))(t).ID
	same := startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(project.ID, "By default", nil))[0])
	waitTaskStatus(t, o.st, free, model.TaskReview)
	waitTaskStatus(t, o.st, same, model.TaskReview)
	got := actingTurn(t, o, chatOwner, thread, replyCall(free, "Delete it all"), replyCall(same, "Go on"), taskCall("stop_task", free))
	if !got[0].failed || !strings.Contains(got[0].text, "more than this project's default") || strings.Contains(got[0].text, "human gate") || got[1].State != model.ActionDone || got[2].State != model.ActionDone {
		t.Fatalf("%+v", got)
	}
	waitTaskStatus(t, o.st, free, model.TaskStopped)
	fake.setStatus("idle")
	if a := actingTurn(t, o, chatOwner, thread, taskCall("retry_task", free))[0]; !a.failed || !strings.Contains(a.text, "more than this project's default") {
		t.Fatalf("retry: %s", a.text)
	}
}

// A task that waits for the person's answer gets none from an agent.
func TestAgentsAnswerNoQuestions(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	createQueuedIn(t, o, w.project, "tsk_asks")
	setTask(t, o, "tsk_asks", model.TaskNeedsInput)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	if a := actingTurn(t, o, chatOwner, thread, replyCall("tsk_asks", "Yes"))[0]; !a.failed || !strings.Contains(a.text, "answer_task answers a question") {
		t.Fatalf("%s", a.text)
	}
	for _, action := range []string{taskActionDelete, taskActionSwitch} {
		if err := o.authorizeTaskAction(t.Context(), Human.forThread(model.PermissionFull), "tsk_asks", action); !errors.Is(err, ErrHumanGate) {
			t.Errorf("%s: %v", action, err)
		}
	}
}

// A retry starts at once or not at all, so a full queue is an answer people
// read: without the code the API gives it.
func TestAFullQueueInPlainWords(t *testing.T) {
	w := newStartWorld(t)
	got := w.o.actionProblem(t.Context(), "retry_task", fmt.Errorf("start: %w", &QueueFullError{Message: "global limit of 6 live runs reached"}))
	if want := "there is no place for another run now (global limit of 6 live runs reached); try again when a task has ended"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
