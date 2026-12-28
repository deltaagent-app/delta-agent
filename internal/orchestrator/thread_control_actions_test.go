package orchestrator

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

func projectCall(name, project string) toolCall {
	return toolCall{name, map[string]any{"project_id": project}}
}

func watchCall(id string, on bool) toolCall {
	return toolCall{watchTaskName, map[string]any{"task_id": id, "watch": on}}
}

// gatewayed calls a tool of an on-demand area the way a model does.
func gatewayed(c toolCall) toolCall {
	return toolCall{callToolName, map[string]any{"name": c.name, "arguments": c.input}}
}

func stopped(t *testing.T, a toolAnswer) stopAllOutcome {
	t.Helper()
	var out struct {
		StopAll *stopAllOutcome `json:"stop_all"`
	}
	if err := json.Unmarshal([]byte(a.text), &out); err != nil || a.failed || out.StopAll == nil {
		t.Fatalf("no stop-all: %s", a.text)
	}
	return *out.StopAll
}

// "Stop everything" from a thread: below Autopilot a card lists what stops,
// accepting it stops that and pauses the project, and the answer says what
// stopped. A repeat makes no second card and stops nothing twice.
func TestStopEverythingFromAThread(t *testing.T) {
	o, fake, project := startWork(t)
	ctx := t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(project.ID, "Export", nil))[0])
	waitTaskStatus(t, o.st, id, model.TaskReview)
	holdRunning(t, o, o.st, fake, id)
	createQueuedIn(t, o, project, "tsk_q")

	got := actingTurn(t, o, chatOwner, thread, gatewayed(projectCall(stopAllName, project.ID)), projectCall(stopAllName, project.ID))
	for _, a := range got {
		if a.failed || a.State != model.ActionWaiting {
			t.Fatalf("below Autopilot: %s", a.text)
		}
	}
	card := lastAction(t, o, chatOwner, thread)
	if card.Approval != model.ApprovalStopAll || card.Queued != 1 || len(card.Tasks) != 1 || card.Tasks[0].ID != id {
		t.Fatalf("the card %+v", card)
	}
	if o.projectPaused(project.ID) || len(tasksIn(t, o, project.ID)) != 2 {
		t.Fatal("a waiting card did something")
	}
	// Asked again later, it is the same card.
	actingTurn(t, o, chatOwner, thread, projectCall(stopAllName, project.ID))
	view := must(o.GetThread(ctx, chatOwner, thread))(t)
	if err := o.DescribeThreadActions(ctx, chatOwner, view, everyProject); err != nil {
		t.Fatal(err)
	}
	if n := len(slices.DeleteFunc(actionsIn(view), func(a model.AgentAction) bool { return a.Name != stopAllName })); n != 1 {
		t.Fatalf("%d cards", n)
	}

	done := must(decide(t, o, chatOwner, thread, card.ID, "accept"))(t)
	record := stopAllRecorded(*done)
	if done.State != model.ActionDone || record == nil || !slices.Equal(record.Stopped, []string{id}) || record.Queued != 1 || len(record.Failed) != 0 ||
		len(done.Tasks) != 1 || done.Tasks[0].Status != model.TaskStopped {
		t.Fatalf("accepted: %+v %+v", done, record)
	}
	if !o.projectPaused(project.ID) {
		t.Fatal("not paused")
	}
	waitTaskStatus(t, o.st, id, model.TaskStopped)
	waitTaskStatus(t, o.st, "tsk_q", model.TaskQueued)
	if again := must(decide(t, o, chatOwner, thread, card.ID, "accept"))(t); again.State != model.ActionDone {
		t.Fatalf("accepted twice: %+v", again)
	}
	// What a restart would ask.
	if made := must(madeStopAll(ctx, o, chatOwner, thread, card.ID))(t); made == "" {
		t.Error("a stop that happened reads as not made")
	}
	// The next turn is told what stopped.
	part, _, err := o.threadActionsPart(WithSourceReader(ctx, everyProject), chatOwner, thread)
	if err != nil || !strings.Contains(part, `"stopped":["Export (`+id+`)"]`) {
		t.Errorf("the next turn: %v\n%s", err, part)
	}
}

// On Autopilot it stops at once and reports, also in a project that is paused
// already; the same call again in the reply does nothing again.
func TestStopEverythingOnAutopilot(t *testing.T) {
	o, fake, project := startWork(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(project.ID, "Export", nil))[0])
	waitTaskStatus(t, o.st, id, model.TaskReview)
	holdRunning(t, o, o.st, fake, id)
	mustPause(t, o, PauseInput{ProjectID: project.ID, Reason: "release"})

	got := actingTurn(t, o, chatOwner, thread, projectCall(stopAllName, project.ID), projectCall(stopAllName, project.ID))
	for _, a := range got {
		if out := stopped(t, a); a.State != model.ActionDone || len(out.Stopped) != 1 || !strings.Contains(out.Stopped[0], "Export") {
			t.Fatalf("%s", a.text)
		}
	}
	if !strings.Contains(got[1].text, "did exactly this before") {
		t.Errorf("the repeat: %s", got[1].text)
	}
	if state := o.PauseState(t.Context()); len(state.Projects) != 1 || state.Projects[0].Reason != "release" {
		t.Errorf("the first pause is kept: %+v", state)
	}
	waitTaskStatus(t, o.st, id, model.TaskStopped)
	// Nothing runs any more: that is no failure.
	if out := stopped(t, actingTurn(t, o, chatOwner, thread, projectCall(stopAllName, project.ID))[0]); len(out.Stopped) != 0 {
		t.Errorf("stopped again: %+v", out)
	}
}

// An agent pauses at its own level and never lifts a pause without a card.
func TestAgentPausesAndResumesAProject(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	id := w.project.ID

	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, id)
	if a := actingTurn(t, o, chatOwner, ask, projectCall(pauseProjectName, id))[0]; a.State != model.ActionWaiting || o.projectPaused(id) {
		t.Fatalf("on Ask: %s", a.text)
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, id)
	if a := actingTurn(t, o, chatOwner, thread, projectCall(resumeProjectName, id))[0]; !a.failed || !strings.Contains(a.text, "not paused") {
		t.Fatalf("resume of a running project: %s", a.text)
	}
	got := actingTurn(t, o, chatOwner, thread, projectCall(pauseProjectName, id), projectCall(pauseProjectName, id), toolCall{"list_projects", map[string]any{}})
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || !o.projectPaused(id) || !strings.Contains(got[2].text, `"paused":true`) {
		t.Fatalf("pause: %+v", got)
	}
	if n := len(countEvents(t, o.st, "platform.paused")); n != 1 {
		t.Errorf("%d pause events", n)
	}
	got = actingTurn(t, o, chatOwner, thread, projectCall(resumeProjectName, id))
	card := lastAction(t, o, chatOwner, thread)
	if got[0].State != model.ActionWaiting || card.Approval != model.ApprovalResuming || !o.projectPaused(id) {
		t.Fatalf("resume on Autopilot: %s %+v", got[0].text, card)
	}
	if done := must(decide(t, o, chatOwner, thread, card.ID, "accept"))(t); done.State != model.ActionDone || o.projectPaused(id) {
		t.Fatalf("accept: %+v", done)
	}
	if made := must(madeResume(ctx, o, chatOwner, thread, card.ID))(t); made == "" {
		t.Error("a resume that happened reads as not made")
	}
	// Later the same can be asked again.
	if a := actingTurn(t, o, chatOwner, thread, projectCall(pauseProjectName, id))[0]; a.State != model.ActionDone || !o.projectPaused(id) {
		t.Fatalf("pause again: %s", a.text)
	}
}

// The pause of the agent itself is the person's: the agent changes nothing,
// and a card it left to resume a project cannot be accepted meanwhile.
func TestAPausedAgentLiftsNoPause(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	id := w.project.ID
	mustPause(t, o, PauseInput{ProjectID: id})
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, id)
	actingTurn(t, o, chatOwner, thread, projectCall(resumeProjectName, id))
	card := lastAction(t, o, chatOwner, thread)
	agent := must(o.agentOfThread(ctx, chatOwner, thread))(t)
	if err := o.PauseAgent(ctx, chatOwner, agent.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, c := range []toolCall{projectCall(resumeProjectName, id), projectCall(pauseProjectName, id), projectCall(stopAllName, id)} {
		if a := actingTurn(t, o, chatOwner, thread, c)[0]; !a.failed || a.text != ErrAgentPaused.Error() {
			t.Errorf("%s while the agent is paused: %s", c.name, a.text)
		}
	}
	if _, err := decide(t, o, chatOwner, thread, card.ID, "accept"); !errors.Is(err, ErrAgentPaused) {
		t.Errorf("accept while the agent is paused: %v", err)
	}
	if !o.projectPaused(id) {
		t.Fatal("the pause was lifted")
	}
}

// A task paused at its spend limit gets no new limit from any of this: not
// from a resume of its project, and not from stopping it and trying it again.
func TestAgentBrakesLeaveASpendPause(t *testing.T) {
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
	mustPause(t, o, PauseInput{ProjectID: project.ID})
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, project.ID)
	actingTurn(t, o, chatOwner, thread, projectCall(resumeProjectName, project.ID))
	must(decide(t, o, chatOwner, thread, lastAction(t, o, chatOwner, thread).ID, "accept"))(t)
	if view := must(o.GetTask(ctx, id))(t); view.Spend == nil || !view.Spend.Paused || view.Status != model.TaskNeedsInput {
		t.Fatalf("after the resume: %s %+v", view.Status, view.Spend)
	}

	stopped(t, actingTurn(t, o, chatOwner, thread, projectCall(stopAllName, project.ID))[0])
	waitTaskStatus(t, o.st, id, model.TaskStopped)
	actingTurn(t, o, chatOwner, thread, projectCall(resumeProjectName, project.ID))
	must(decide(t, o, chatOwner, thread, lastAction(t, o, chatOwner, thread).ID, "accept"))(t)
	_, before, err := o.st.TaskSpend(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	actingTurn(t, o, chatOwner, thread, taskCall("retry_task", id))
	if _, after, err := o.st.TaskSpend(ctx, id); err != nil || after != before || len(spendEvents(t, o, id, eventSpendTaskResumed)) != 0 {
		t.Fatalf("the agent gave a new limit: the base was %v (%v)", before, err)
	}
}

// The brakes need the person's role to change the project; watching needs
// only that they can open it.
func TestAgentBrakesAndWatchingFollowRoles(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	pulse, orbit := createTestProject(t, o, "Pulse", t.TempDir()), createTestProject(t, o, "Orbit", t.TempDir())
	cas := limitedPerson(t, o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: pulse.ID, Role: userauth.RoleViewer})
	createQueuedIn(t, o, pulse, "tsk_p1")
	createQueuedIn(t, o, orbit, "tsk_o1")
	mustPause(t, o, PauseInput{ProjectID: pulse.ID})
	thread := agentThread(t, o, cas, model.AutonomyAutopilot, w.project.ID, pulse.ID)
	for _, c := range []toolCall{projectCall(pauseProjectName, pulse.ID), projectCall(resumeProjectName, pulse.ID), projectCall(stopAllName, pulse.ID)} {
		if a := actingTurn(t, o, cas, thread, c)[0]; !a.failed || !strings.Contains(a.text, "only look") {
			t.Errorf("%s as a viewer: %s", c.name, a.text)
		}
	}
	for _, c := range []toolCall{projectCall(stopAllName, orbit.ID), watchCall("tsk_o1", true)} {
		if a := actingTurn(t, o, cas, thread, c)[0]; !a.failed || !strings.Contains(a.text, "not found") {
			t.Errorf("%s out of reach: %s", c.name, a.text)
		}
	}

	person := Person{UserID: cas}
	watching := func() bool { return must(o.TaskWatchers(ctx, person, "tsk_p1"))(t).Watching }
	got := actingTurn(t, o, cas, thread, watchCall("tsk_p1", true), watchCall("tsk_p1", true))
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || !watching() {
		t.Fatalf("watch: %+v", got)
	}
	if a := actingTurn(t, o, cas, thread, taskCall("get_task", "tsk_p1"))[0]; !strings.Contains(a.text, `"watching":true`) {
		t.Errorf("get_task: %s", a.text)
	}
	if a := actingTurn(t, o, cas, thread, watchCall("tsk_p1", false))[0]; a.State != model.ActionDone || watching() {
		t.Fatalf("unwatch: %s", a.text)
	}
	if a := actingTurn(t, o, cas, thread, watchCall("tsk_p1", true))[0]; a.State != model.ActionDone || !watching() {
		t.Fatalf("watch again: %s", a.text)
	}
}
