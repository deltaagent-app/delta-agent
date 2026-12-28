package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// writeDB changes the database beside the store, for what only time does.
func writeDB(t *testing.T, o *Orchestrator, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", o.st.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
}

// setLimits is the person's own change to the limits of their thread's agent.
func setLimits(t *testing.T, o *Orchestrator, owner, thread string, l model.AgentLimits) string {
	t.Helper()
	agent := must(o.st.GetThread(t.Context(), owner, thread))(t).AgentID
	if _, err := o.UpdateThreadAgent(t.Context(), owner, agent, ThreadAgentPatch{Limits: &l}, everyProject); err != nil {
		t.Fatal(err)
	}
	return agent
}

// spends has a task cost this much from now on.
func spends(t *testing.T, o *Orchestrator, task string, usd float64) {
	t.Helper()
	now := time.Now().UTC().Add(time.Millisecond)
	if err := o.st.CreateRun(t.Context(), model.Run{ID: "run_" + task, TaskID: task, Attempt: 1, AgentKind: "claude", HerdrSession: "test",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now, Usage: &model.Usage{CostUSD: usd}}); err != nil {
		t.Fatal(err)
	}
	writeDB(t, o, `UPDATE run SET billing = 'api_key', cost_usd = ? WHERE id = ?`, usd, "run_"+task)
}

// atOnce has n threads with an agent make a call each at the same moment.
func atOnce(t *testing.T, o *Orchestrator, owner, agent string, n int, call func(i int) toolCall) (states []string) {
	t.Helper()
	reader, _, err := o.ownerReader(t.Context(), owner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	states = make([]string, n)
	for i := range n {
		th := must(o.CreateThreadFor(t.Context(), owner, "At once", agent, reader))(t).ID
		turn, _, err := o.st.StartThreadTurn(t.Context(), owner, th, fmt.Sprintf("turn-%d", i), "go", 0)
		if err != nil {
			t.Fatal(err)
		}
		tools := must(o.openTurnTools(t.Context(), owner, th, turn.Seq, turnTaint{}))(t)
		wg.Go(func() { states[i] = callTool(t, tools, call(i)).State })
	}
	wg.Wait()
	slices.Sort(states)
	return states
}

// Each limit holds over every thread of the person with the agent, on
// Autopilot too, and starts at the same moment do not share its last place.
func TestLimitsHoldAtTheSameMoment(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits model.AgentLimits
		// before readies the world, given a task the agent started.
		before func(t *testing.T, o *Orchestrator, task string)
		starts int
		want   string
	}{
		{"open", model.AgentLimits{TasksBeforeAsking: new(3), TasksPerDay: new(100)}, nil, 2, model.ApprovalManyTasks},
		{"in a day", model.AgentLimits{TasksBeforeAsking: new(50), TasksPerDay: new(4)}, func(t *testing.T, o *Orchestrator, task string) {
			setTask(t, o, task, model.TaskDone) // ended, and it counts today
		}, 3, model.ApprovalTasksToday},
		{"spent", model.AgentLimits{SpendPerDayCents: new(int64(200))}, func(t *testing.T, o *Orchestrator, task string) {
			spends(t, o, task, 2)
		}, 0, model.ApprovalSpentToday},
		{"not spent yet", model.AgentLimits{TasksBeforeAsking: new(50), SpendPerDayCents: new(int64(200))}, func(t *testing.T, o *Orchestrator, task string) {
			spends(t, o, task, 1.99)
		}, 6, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newStartWorld(t)
			o := w.o
			first := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
			agent := setLimits(t, o, chatOwner, first, c.limits)
			task := startedID(t, actingTurn(t, o, chatOwner, first, startTaskCall(w.project.ID, "First", nil))[0])
			if c.before != nil {
				c.before(t, o, task)
			}
			const turns = 6
			states := atOnce(t, o, chatOwner, agent, turns, func(i int) toolCall { return startTaskCall(w.project.ID, fmt.Sprintf("Part %d", i), nil) })
			if n := len(tasksIn(t, o, w.project.ID)) - 1; n != c.starts || slices.Index(append(states, model.ActionWaiting), model.ActionWaiting) != c.starts {
				t.Fatalf("%d started, want %d: %v", n, c.starts, states)
			}
			for _, a := range must(o.AgentActivity(t.Context(), chatOwner, agent, ActivityQuery{}, everyProject))(t).Entries {
				if a.State == model.ActionWaiting && (a.Approval != c.want || a.Limit != c.want) {
					t.Errorf("waits for %q at limit %q, want %q", a.Approval, a.Limit, c.want)
				}
			}
		})
	}
}

// A day ends at midnight UTC: what was started and spent before counts no
// more, while tasks that are open still do.
func TestLimitsOfADayThatEnds(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksBeforeAsking: new(3), TasksPerDay: new(1), SpendPerDayCents: new(int64(100))})
	ask := func(title, want string) {
		t.Helper()
		a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, title, nil))[0]
		if act := lastAction(t, o, chatOwner, thread); a.failed || act.Approval != want || (a.State == model.ActionWaiting) != (want != "") {
			t.Fatalf("%s: want approval %q: %s", title, want, a.text)
		}
	}
	yesterday := func() {
		t.Helper()
		const day = int64(24 * time.Hour / time.Millisecond)
		writeDB(t, o, `UPDATE agent_action SET created_at = created_at - ?1, updated_at = updated_at - ?1`, day)
		writeDB(t, o, `UPDATE run SET started_at = started_at - ?1, last_activity_at = last_activity_at - ?1`, day)
	}
	ask("One", "")
	spends(t, o, tasksIn(t, o, w.project.ID)[0].ID, 5)
	ask("Two", model.ApprovalTasksToday)
	yesterday()
	ask("Three", "")
	spends(t, o, tasksIn(t, o, w.project.ID)[0].ID, 1)
	yesterday()
	ask("Four", "")
	yesterday()
	ask("Five", model.ApprovalManyTasks)
}

// Accepting a card at a limit makes that one change, and the next start waits
// again. What limits the project still refuses it, and the card stays.
func TestAcceptingAtALimit(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		thread := agentThread(t, o, chatOwner, level, w.project.ID)
		setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksPerDay: new(0)})
		for i := range 2 {
			a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, fmt.Sprintf("%s %d", level, i), nil))[0]
			card := lastAction(t, o, chatOwner, thread)
			if a.State != model.ActionWaiting || card.Approval != model.ApprovalTasksToday || !strings.Contains(a.Note, "as many tasks today") {
				t.Fatalf("%s: %s; card %+v", level, a.text, card)
			}
			if act, err := decide(t, o, chatOwner, thread, card.ID, "accept"); err != nil || act.State != model.ActionDone || len(act.Tasks) != 1 {
				t.Fatalf("%s: accepted %+v, %v", level, act, err)
			}
		}
	}
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksBeforeAsking: new(0)})
	actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Over the project", nil))
	if err := o.SetProjectCostPolicy(ctx, w.project.ID, 1, model.ProjectCostPolicy{MonthlyLimitCents: new(int64(0))}); err != nil {
		t.Fatal(err)
	}
	var cost *ProjectCostError
	card := lastAction(t, o, chatOwner, thread)
	if _, err := decide(t, o, chatOwner, thread, card.ID, "accept"); !errors.As(err, &cost) {
		t.Fatalf("over the project's limit: %v", err)
	}
	if act := lastAction(t, o, chatOwner, thread); act.State != model.ActionWaiting || act.Approval != model.ApprovalManyTasks || act.Error == "" {
		t.Fatalf("the card %+v", act)
	}
}

// A reply costs money without starting a task: it waits once the day's money
// is spent, and no other limit holds it.
func TestReplyAtTheSpendLimit(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "One", nil))[0])
	setTask(t, o, id, model.TaskReview)
	setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksBeforeAsking: new(0), TasksPerDay: new(0), SpendPerDayCents: new(int64(100))})
	actingTurn(t, o, chatOwner, thread, replyCall(id, "Go on."))
	if act := lastAction(t, o, chatOwner, thread); act.Limit != "" || act.State == model.ActionWaiting {
		t.Fatalf("before it: %+v", act)
	}
	spends(t, o, id, 1)
	actingTurn(t, o, chatOwner, thread, replyCall(id, "Now the rest."))
	if act := lastAction(t, o, chatOwner, thread); act.State != model.ActionWaiting || act.Approval != model.ApprovalSpentToday {
		t.Fatalf("after it: %+v", act)
	}
}

// Answering the question of a task that works lets it go on and starts nothing:
// no limit holds it. The pause does, as every change.
func TestAnswerUnderLimitsAndPause(t *testing.T) {
	o, fake, project := startWork(t)
	holdFollowUpLoop(t, o)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, project.ID)
	id := asksIn(t, o, fake, chatOwner, thread, project.ID, colourQuestion())
	agent := setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksBeforeAsking: new(0), TasksPerDay: new(0), SpendPerDayCents: new(int64(0)), KeptFreePercent: new(90)})
	call := answerCall(o, id, map[string]any{"options": []int{1}})
	if err := o.PauseAgent(t.Context(), chatOwner, agent, true); err != nil {
		t.Fatal(err)
	}
	if got := actingTurn(t, o, chatOwner, thread, call)[0]; !got.failed || !strings.Contains(got.text, "paused") || len(fake.answers()) != 0 {
		t.Fatalf("while paused: %+v, the task got %v", got, fake.answers())
	}
	if err := o.PauseAgent(t.Context(), chatOwner, agent, false); err != nil {
		t.Fatal(err)
	}
	if got := actingTurn(t, o, chatOwner, thread, call)[0]; got.State != model.ActionDone || !slices.Equal(fake.answers(), []string{"Blue"}) {
		t.Fatalf("at every limit: %+v, the task got %v", got, fake.answers())
	}
}

// Each person has their own limits for a shared agent, beside its owner's, and
// neither uses up the other's.
func TestLimitsOfASharedAgentArePersonal(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator})
	agent := must(o.CreateThreadAgent(ctx, chatOwner, ThreadAgentInput{Name: "Lead", Shared: true, ProjectIDs: []string{w.project.ID},
		Autonomy: new(model.AutonomyAutopilot), Limits: &model.AgentLimits{TasksPerDay: new(1)}}, everyProject))(t)
	reader, _, err := o.ownerReader(ctx, cas, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	hers := must(o.CreateThreadFor(ctx, cas, "Hers", agent.ID, reader))(t).ID
	his := must(o.CreateThreadFor(ctx, chatOwner, "His", agent.ID, everyProject))(t).ID
	level := func(l model.AgentLimits) {
		t.Helper()
		if _, err := o.SetThreadAgentLevel(ctx, cas, agent.ID, ThreadAgentLevel{Limits: &l, InstructionsVersion: agent.InstructionsVersion}); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	start := func(person, thread, want string) {
		t.Helper()
		n++
		actingTurn(t, o, person, thread, startTaskCall(w.project.ID, fmt.Sprintf("Part %d", n), nil))
		if act := lastAction(t, o, person, thread); act.Approval != want {
			t.Fatalf("%s: approval %q, want %q", person, act.Approval, want)
		}
	}
	level(model.AgentLimits{TasksPerDay: new(2)})
	start(cas, hers, "")
	start(cas, hers, "")
	start(cas, hers, model.ApprovalTasksToday)
	start(chatOwner, his, "")
	start(chatOwner, his, model.ApprovalTasksToday)
	level(model.AgentLimits{})
	start(cas, hers, "")
	if a := must(o.st.AnyThreadAgent(ctx, chatOwner, agent.ID))(t); a.Limits.TasksPerDay == nil || *a.Limits.TasksPerDay != 1 {
		t.Errorf("the owner's limits %+v", a.Limits)
	}
}

// Pausing holds from the next call on, in a turn that runs too: nothing more
// changes and no card is accepted, while reading, answering and what already
// runs go on.
func TestPauseDuringATurn(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	iss := createTestIssue(t, o, w.project.ID, "Fix the export", IssueInput{})
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.project.ID)
	agent := setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksBeforeAsking: new(1)})
	pause := func(on bool) {
		t.Helper()
		if err := o.PauseAgent(ctx, chatOwner, agent, on); err != nil {
			t.Fatal(err)
		}
	}
	var got []toolAnswer
	o.turns.run = func(ctx context.Context, _ []turnText, _ func(string)) (string, *model.Usage, error) {
		tools := turnToolsFrom(ctx)
		call := func(c toolCall) { got = append(got, callTool(t, tools, c)) }
		call(startTaskCall(w.project.ID, "Before", nil))
		call(startTaskCall(w.project.ID, "Waits", nil))
		pause(true)
		call(startTaskCall(w.project.ID, "After", nil))
		call(issueCall("update_issue", iss, map[string]any{"title": "Late"}))
		call(saveNoteCall("Reports go out on Friday.", ""))
		call(issueCall("get_issue", iss, nil))
		return "Reply.", nil, nil
	}
	if _, err := o.StartThreadTurn(WithSourceReader(ctx, everyProject), chatOwner, thread, "k", "Please do it.", 0); err != nil {
		t.Fatal(err)
	}
	v := settledTurns(t, o, chatOwner, thread)
	running := startedID(t, got[0])
	if got[1].State != model.ActionWaiting || got[5].failed || v.Messages[len(v.Messages)-1].Content != "Reply." {
		t.Fatalf("around the pause: %+v", got)
	}
	for _, a := range got[2:5] {
		if !a.failed || !strings.Contains(a.text, "paused") {
			t.Errorf("while paused: %s", a.text)
		}
	}
	acts := actionsIn(v)
	if len(acts) != 2 || issueNow(t, o, iss.ID).Title != "Fix the export" || must(o.st.GetTask(ctx, running))(t).Status != model.TaskQueued {
		t.Fatalf("it left %+v", acts)
	}
	if _, err := decide(t, o, chatOwner, thread, acts[1].ID, "accept"); !errors.Is(err, ErrAgentPaused) || !errors.Is(err, ErrConflict) {
		t.Fatalf("accepting while paused: %v", err)
	}
	if act := lastAction(t, o, chatOwner, thread); act.State != model.ActionWaiting {
		t.Fatalf("the card %+v", act)
	}
	pause(false)
	if act, err := decide(t, o, chatOwner, thread, acts[1].ID, "accept"); err != nil || act.State != model.ActionDone {
		t.Fatalf("after it: %+v, %v", act, err)
	}
	// Rejecting asks nothing of the agent.
	actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Never", nil))
	pause(true)
	if act, err := decide(t, o, chatOwner, thread, lastAction(t, o, chatOwner, thread).ID, "reject"); err != nil || act.State != model.ActionRejected {
		t.Fatalf("rejecting while paused: %+v, %v", act, err)
	}
}

// A pause is one person's, for one agent, the built-in one included.
func TestPauseIsPersonal(t *testing.T) {
	w := newShareWorld(t, model.AutonomyAutopilot)
	o, ctx := w.o, t.Context()
	act := func(person, thread string, refused bool) {
		t.Helper()
		a := actingTurn(t, o, person, thread, createIssueCall(w.atlas.ID, "Check "+newTestKey()))[0]
		if a.failed != refused || refused && !strings.Contains(a.text, "paused") {
			t.Errorf("%s: %s", person, a.text)
		}
	}
	bobs, cass := w.thread(t, w.bob), w.thread(t, w.cas)
	if err := o.PauseAgent(ctx, w.cas, w.agent.ID, true); err != nil {
		t.Fatal(err)
	}
	act(w.cas, cass, true)
	act(w.bob, bobs, false)
	if a := w.seen(t, w.bob); a.Paused {
		t.Error("the owner is told of a member's pause")
	}
	if a := w.seen(t, w.cas); !a.Paused {
		t.Error("the member's pause does not show")
	}
	// The owner's says nothing to the member either.
	if err := errors.Join(o.PauseAgent(ctx, w.cas, w.agent.ID, false), o.PauseAgent(ctx, w.bob, w.agent.ID, true)); err != nil {
		t.Fatal(err)
	}
	act(w.cas, cass, false)
	act(w.bob, bobs, true)

	if err := o.PauseAgent(ctx, w.cas, BuiltinAgentID, true); err != nil {
		t.Fatal(err)
	}
	plain := must(o.CreateThreadFor(ctx, w.cas, "Plain", "", w.as(t, w.cas)))(t).ID
	act(w.cas, plain, true)
	act(w.cas, cass, false)
	if b := must(o.BuiltinAgent(ctx, w.cas))(t); !b.Paused {
		t.Error("the built-in Agent does not show its pause")
	}
	w.share(t, false)
	if err := o.PauseAgent(ctx, w.cas, w.agent.ID, true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("pausing an agent they cannot use: %v", err)
	}
}

// Whether an agent may begin a turn by itself: its person's limit for the day
// and their pause decide.
func TestAgentMayGoOn(t *testing.T) {
	w := newShareWorld(t, model.AutonomyAutopilot)
	o, ctx := w.o, t.Context()
	def := model.DefaultAgentLimits(model.AutonomyManage).TurnsPerDay
	check := func(person, agent string, begun int, want error) {
		t.Helper()
		if err := o.agentMayGoOn(ctx, person, agent, begun); !errors.Is(err, want) || (err == nil) != (want == nil) {
			t.Errorf("%s with %q after %d: %v, want %v", person, agent, begun, err, want)
		}
	}
	check(w.cas, w.agent.ID, def-1, nil)
	check(w.cas, w.agent.ID, def, errTurnsToday)
	check(w.bob, w.agent.ID, def, nil) // on Autopilot for its owner
	check(w.cas, "", def, errTurnsToday)
	if _, err := o.UpdateBuiltinAgent(ctx, w.cas, BuiltinAgentPatch{Limits: &model.AgentLimits{TurnsPerDay: new(0)}}); err != nil {
		t.Fatal(err)
	}
	check(w.cas, "", 0, errNoTurns)
	// No limit wins over the number, which is kept, and a pause over both.
	if _, err := o.UpdateBuiltinAgent(ctx, w.cas, BuiltinAgentPatch{Limits: &model.AgentLimits{TurnsPerDay: new(0), TurnsUnlimited: true}}); err != nil {
		t.Fatal(err)
	}
	check(w.cas, "", 10*model.MaxTurnsPerDay, nil)
	check(w.cas, w.agent.ID, def, errTurnsToday)
	if err := o.PauseAgent(ctx, w.cas, BuiltinAgentID, true); err != nil {
		t.Fatal(err)
	}
	check(w.cas, "", 0, ErrAgentPaused)
	if err := o.PauseAgent(ctx, w.cas, w.agent.ID, true); err != nil {
		t.Fatal(err)
	}
	check(w.cas, w.agent.ID, 0, ErrAgentPaused)
	check(w.bob, w.agent.ID, 0, nil)
	w.share(t, false)
	if err := o.agentMayGoOn(ctx, w.cas, w.agent.ID, 0); err == nil {
		t.Error("an agent they cannot use may go on")
	}
}

// A schedule of a paused agent's thread is skipped, which is no failure.
func TestPausedAgentSkipsItsSchedule(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := t.Context()
	id := testThread(t, o)
	s := addSchedule(t, o, chatOwner, id, weeklyInput())
	if err := o.PauseAgent(ctx, chatOwner, BuiltinAgentID, true); err != nil {
		t.Fatal(err)
	}
	dueAt(t, o, chatOwner, s, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	if got := ranSchedule(t, o, chatOwner, s); got.LastRun.Failure != model.AgentSkipAgentPaused || got.Failures != 0 || !got.Enabled {
		t.Fatalf("%+v %+v", got, got.LastRun)
	}
}

// What is kept free of a subscription: a window that counts for the model and
// has less left passes it over, and only a subscription the person named, or
// one that is the last, asks.
func TestChooseModelKeepsFree(t *testing.T) {
	for _, tc := range []struct {
		name string
		keep int
		set  func(c choiceCase)
		// want is the subscription, "" when it asks; spared the ones named.
		want   model.UsagePlan
		asks   bool
		spared []string
	}{
		{"room enough", 10, func(c choiceCase) { c.usage(planClaude, session(90), weekly(90)); c.only(planClaude) }, planClaude, false, nil},
		{"the short window", 11, func(c choiceCase) { c.usage(planClaude, session(90), weekly(10)); c.only(planClaude, planWork) }, planWork, false, []string{`the Claude account "Personal"`}},
		{"the long window", 30, func(c choiceCase) { c.usage(planClaude, session(10), weekly(75)); c.only(planClaude, planWork) }, planWork, false, []string{`the Claude account "Personal"`}},
		{"one of another model", 30, func(c choiceCase) {
			c.usage(planClaude, session(10), limits.Window{Key: "weekly-fable", Label: "Weekly · Fable", Percent: 95, ResetsAt: choiceIn(72 * time.Hour)})
			c.only(planClaude)
		}, planClaude, false, nil},
		{"usage nobody knows", 90, func(c choiceCase) { c.edit(planClaude, func(p *choicePlan) { p.Known = false }); c.only(planClaude) }, planClaude, false, nil},
		{"nothing kept", 0, func(c choiceCase) { c.usage(planClaude, session(96)); c.only(planClaude) }, planClaude, false, nil},
		{"every one of them", 50, func(c choiceCase) {
			c.usage(planClaude, session(60))
			c.usage(planWork, weekly(60))
			c.only(planClaude, planWork)
		}, model.UsagePlan{}, true, []string{`the Claude account "Personal"`, `the Claude account "Work"`}},
		{"the one they named", 50, func(c choiceCase) {
			c.usage(planWork, session(60))
			c.Request.Named.Subscription = &planWork
		}, model.UsagePlan{}, true, []string{`the Claude account "Work"`}},
		{"another than they named", 50, func(c choiceCase) {
			c.usage(planClaude, session(60))
			c.Request.Named.Subscription = &planWork
		}, planWork, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newChoiceCase(t, model.DifficultyHard)
			c.Request.KeepFree = tc.keep
			tc.set(c)
			got, err := chooseModel(c.choiceSnapshot)
			if tc.asks {
				if !errors.Is(err, errKeptFree) || !errors.Is(err, ErrConflict) {
					t.Fatalf("chose %+v, %v", got, err)
				}
				for _, label := range tc.spared {
					if !strings.Contains(err.Error(), label) {
						t.Errorf("%q does not name %s", err, label)
					}
				}
				return
			}
			if err != nil || got.Subscription != tc.want || !slices.Equal(c.spared, tc.spared) {
				t.Fatalf("chose %+v, spared %v, %v", got, c.spared, err)
			}
		})
	}
}

// A start by an agent leaves the share of a subscription its person keeps:
// another one is taken, and said, or the person is asked. Accepting takes it
// this once, and what a person starts themselves is not held.
func TestAgentStartsKeepShareFree(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	setLimits(t, o, chatOwner, thread, model.AgentLimits{KeptFreePercent: new(20)})
	used := func(def, work float64) {
		t.Helper()
		w.usage.set(claudeUsage("default", sessionAt(def)), claudeUsage(w.work, sessionAt(work)))
		expireUsageCache(o)
	}
	start := func(title string, more map[string]any) (toolAnswer, model.AgentAction) {
		t.Helper()
		a := actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, title, more))[0]
		return a, lastAction(t, o, chatOwner, thread)
	}
	used(85, 10)
	a, _ := start("Rework the export", nil)
	id := startedID(t, a)
	if task := must(o.st.GetTask(t.Context(), id))(t); task.AgentAccount != w.work || !strings.Contains(a.text, "keep") {
		t.Fatalf("on %q: %s", task.AgentAccount, a.text)
	} else if strings.Contains(mustJSON(t, task), "keep") {
		t.Errorf("everyone in the project reads of it: %s", mustJSON(t, task))
	}
	// The one the person named asks, whatever room another has.
	a, card := start("Rework the import", map[string]any{"named": map[string]any{"subscription": "Work"}})
	if a.State != model.ActionDone {
		t.Fatalf("named, with room: %s", a.text)
	}
	used(10, 85)
	a, card = start("Rework the list", map[string]any{"named": map[string]any{"subscription": "Work"}})
	if a.failed || a.State != model.ActionWaiting || card.Approval != model.ApprovalKeptFree || card.Limit != model.ApprovalKeptFree || !strings.Contains(card.Error, "Work") {
		t.Fatalf("named, kept: %s; card %+v", a.text, card)
	}
	act, err := decide(t, o, chatOwner, thread, card.ID, "accept")
	if err != nil || act.State != model.ActionDone || len(act.Tasks) != 1 {
		t.Fatalf("accepted: %+v, %v", act, err)
	}
	if task := must(o.st.GetTask(t.Context(), act.Tasks[0].ID))(t); task.AgentAccount != w.work {
		t.Errorf("accepted, and it runs on %q", task.AgentAccount)
	}
	// All of them, and a card that waited for another reason asks again.
	setLimits(t, o, chatOwner, thread, model.AgentLimits{KeptFreePercent: new(20), TasksPerDay: new(0)})
	_, card = start("Rework the menu", nil)
	used(85, 85)
	if act, err := decide(t, o, chatOwner, thread, card.ID, "accept"); card.Approval != model.ApprovalTasksToday || err != nil ||
		act.State != model.ActionWaiting || act.Approval != model.ApprovalKeptFree {
		t.Fatalf("a second reason: %+v, %v", act, err)
	}
	if act, err := decide(t, o, chatOwner, thread, card.ID, "accept"); err != nil || act.State != model.ActionDone {
		t.Fatalf("accepted for that too: %+v, %v", act, err)
	}
	// Nothing known about the usage is no reason to ask.
	setLimits(t, o, chatOwner, thread, model.AgentLimits{KeptFreePercent: new(90)})
	old := time.Now().Add(-2 * usageStaleAfter)
	stale := claudeUsage("default", sessionAt(95))
	stale.UpdatedAt = &old
	w.usage.set(stale)
	expireUsageCache(o)
	if a, _ := start("Rework the footer", map[string]any{"named": map[string]any{"subscription": "Default"}}); a.State != model.ActionDone {
		t.Fatalf("usage unknown: %s", a.text)
	}
	used(30, 30)
	in := chooseInput(w.project, model.DifficultyNormal)
	if _, err := o.CreateTask(t.Context(), in); err != nil {
		t.Fatalf("a person's own start: %v", err)
	}
}

// Going on with a task uses its subscription as a start does.
func TestRetryKeepsShareFree(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	id := startedID(t, actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "Rework the export", nil))[0])
	setTask(t, o, id, model.TaskFailed)
	w.usage.set(claudeUsage("default", sessionAt(95)), claudeUsage(w.work, sessionAt(95)))
	expireUsageCache(o)
	for _, c := range []toolCall{taskCall("retry_task", id), replyCall(id, "Go on.")} {
		if c.name == "reply_task" {
			setTask(t, o, id, model.TaskReview)
		}
		a := actingTurn(t, o, chatOwner, thread, c)[0]
		if act := lastAction(t, o, chatOwner, thread); a.State != model.ActionWaiting || act.Approval != model.ApprovalKeptFree || act.Error == "" {
			t.Fatalf("%s: %s; card %+v", c.name, a.text, act)
		}
	}
	if task := must(o.st.GetTask(t.Context(), id))(t); task.Status != model.TaskReview {
		t.Errorf("the task is %s", task.Status)
	}
}

// No tool reads or changes the limits, or the agent's pause, and their names in
// a call are refused as any unknown field. A project's pause has tools of its
// own, which the list of loadable tools names.
func TestAgentCannotChangeItsLimits(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	want := model.AgentLimits{TasksPerDay: new(1), SpendPerDayCents: new(int64(4321))}
	agent := setLimits(t, o, chatOwner, thread, want)
	turn, _, err := o.st.StartThreadTurn(ctx, chatOwner, thread, "k", "go", 0)
	if err != nil {
		t.Fatal(err)
	}
	tools := must(o.openTurnTools(ctx, chatOwner, thread, turn.Seq, turnTaint{}))(t)
	others := strings.NewReplacer(pauseProjectName, "", pauseAutomationName, "", liftSpendPauseName, "") // these pause something else
	for _, tool := range tools.List() {
		if text := strings.ToLower(others.Replace(tool.Name + " " + tool.Description)); strings.Contains(text, "limit of the agent") || strings.Contains(text, "pause") || strings.Contains(text, "tasks_per_day") {
			t.Errorf("%s: %s", tool.Name, tool.Description)
		}
	}
	for _, c := range []toolCall{
		{"update_agent", map[string]any{"limits": map[string]any{"tasks_per_day": 500}}},
		{"pause_agent", map[string]any{"paused": false}},
		startTaskCall(w.project.ID, "More", map[string]any{"limits": map[string]any{"tasks_per_day": 500}}),
		startTaskCall(w.project.ID, "More", map[string]any{"kept_free_percent": 0}),
		startTaskCall(w.project.ID, "More", map[string]any{"turns_unlimited": true}),
	} {
		if a := callTool(t, tools, c); !a.failed {
			t.Errorf("%s: %s", c.name, a.text)
		}
	}
	first, second := callTool(t, tools, startTaskCall(w.project.ID, "One", nil)), callTool(t, tools, startTaskCall(w.project.ID, "Two", nil))
	if first.State != model.ActionDone || second.State != model.ActionWaiting {
		t.Fatalf("%s then %s", first.text, second.text)
	}
	// It learns that it met a limit, never which number the person set.
	if strings.Contains(first.text+second.text, "4321") || strings.Contains(first.text+second.text, "43.21") {
		t.Errorf("told the numbers: %s", second.text)
	}
	if a := must(o.st.AnyThreadAgent(ctx, chatOwner, agent))(t); a.Limits.TurnsUnlimited || a.Limits.TasksPerDay == nil || *a.Limits.TasksPerDay != 1 || *a.Limits.SpendPerDayCents != 4321 {
		t.Errorf("the limits are %+v", a.Limits)
	}
}

// A start waits its turn at the same check whether the person's queue is full
// or not: accepting several cards at once starts each of them once.
func TestAcceptingAtOnce(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	setConfig(o, func(c *config.Config) { c.Queue.MaxConcurrent = -1 })
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	setLimits(t, o, chatOwner, thread, model.AgentLimits{TasksPerDay: new(0)})
	actingTurn(t, o, chatOwner, thread, startTaskCall(w.project.ID, "One", nil))
	card := lastAction(t, o, chatOwner, thread)
	reader, _, err := o.ownerReader(t.Context(), chatOwner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := o.DecideAgentAction(t.Context(), chatOwner, thread, card.ID, "accept", reader); err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, store.ErrActionState) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(tasksIn(t, o, w.project.ID)); n != 1 {
		t.Fatalf("%d tasks", n)
	}
}
