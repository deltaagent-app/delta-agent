package orchestrator

import (
	"context"
	"fmt"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

// unlimitedLoop is a thread whose person lifted the limit on automatic turns,
// with tasks it started. news settles a task once more and lets the thread
// hear it; turns are the automatic turns so far.
type unlimitedLoop struct {
	*followLoop
	ctx    context.Context
	thread string
	asked  [][]turnText
}

func newUnlimitedLoop(t *testing.T, w *startWorld, l model.AgentLimits) *unlimitedLoop {
	t.Helper()
	u := &unlimitedLoop{followLoop: holdFollowUpLoop(t, w.o), ctx: t.Context()}
	u.thread = agentThread(t, w.o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	setLimits(t, w.o, chatOwner, u.thread, l)
	return u
}

func (u *unlimitedLoop) news(id string, status model.TaskStatus) {
	u.t.Helper()
	if err := u.o.st.AppendEvent(u.ctx, model.TimelineEvent{TaskID: id, Type: "task.status"}); err != nil {
		u.t.Fatal(err)
	}
	u.settle(id, status)
	u.pass()
	u.view(chatOwner, u.thread)
	waitTurnSlots(u.t, u.o)
}

func (u *unlimitedLoop) wants(what string, turns int, why string) {
	u.t.Helper()
	v := u.view(chatOwner, u.thread)
	if n := len(automatic(v)); n != turns || held(v) != why {
		u.t.Fatalf("%s: %d automatic turns, held %q, want %d and %q", what, n, held(v), turns, why)
	}
}

// Without a limit an agent tells of its tasks all day, and a loop still stops:
// turns about the same news of the same task, however often it comes.
func TestFollowUpsWithoutALimit(t *testing.T) {
	w := newStartWorld(t)
	u := newUnlimitedLoop(t, w, model.AgentLimits{TurnsUnlimited: true, TasksBeforeAsking: new(50), TasksPerDay: new(500)})
	var ids []string
	for i := range 2 {
		var titles []string
		for j := range 18 {
			titles = append(titles, fmt.Sprintf("Task %d.%d", i, j))
		}
		ids = append(ids, startTasks(t, w.o, chatOwner, u.thread, w.project.ID, titles...)...)
	}
	listening(w.o, &u.asked)
	turns := 0
	for _, status := range []model.TaskStatus{model.TaskFailed, model.TaskReview} {
		for _, id := range ids[1:] {
			u.news(id, status)
			turns++
		}
	}
	if turns <= model.DefaultAgentLimits(model.AutonomyAutopilot).TurnsPerDay {
		t.Fatalf("only %d turns are no test of a day", turns)
	}
	u.wants("a day of news", turns, "")

	// The same task comes to review over and over: its agent sends it back.
	loop := ids[1]
	stuck := func(what string) {
		t.Helper()
		for range model.MaxFollowUpsInRow {
			u.news(loop, model.TaskReview)
			turns++
		}
		u.wants(what, turns, "")
		u.news(loop, model.TaskReview)
		u.wants(what+", once more", turns, model.FollowUpHeldLoop)
	}
	stuck("a loop")

	// Real news goes on, in one turn with what waited.
	u.news(ids[0], model.TaskFailed)
	turns++
	u.wants("news of another task", turns, "")
	if auto := automatic(u.view(chatOwner, u.thread)); len(auto[len(auto)-1].FollowUp.Tasks) != 2 {
		t.Fatalf("told of %+v", auto[len(auto)-1].FollowUp.Tasks)
	}
	stuck("a loop after news")

	// So does a task the person did something in, and not one the agent did.
	act := func(payload map[string]any) {
		t.Helper()
		if err := w.o.st.AppendEvent(u.ctx, model.TimelineEvent{TaskID: loop, Type: "dialog.answer", ActorID: "usr_1", ActorName: "Ada", Payload: payload}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		u.news(loop, model.TaskReview)
	}
	act(map[string]any{"by_agent": "Lead"})
	u.wants("the agent's own act", turns, model.FollowUpHeldLoop)
	act(nil)
	turns++
	u.wants("the person's act", turns, "")
	stuck("a loop after the person's act")

	// And their message in the thread starts anew.
	if _, err := w.o.StartThreadTurn(u.ctx, chatOwner, u.thread, newTestKey(), "Go on.", 0); err != nil {
		t.Fatal(err)
	}
	u.view(chatOwner, u.thread)
	waitTurnSlots(t, w.o)
	u.pass()
	u.wants("after their message", turns+1, "")
}

// What waited at a limit goes out in one turn once it is lifted, and the
// number holds again when the person switches back.
func TestLiftingTheLimitTellsWhatWaited(t *testing.T) {
	for _, c := range []struct {
		name, held string
		limits     model.AgentLimits
		before     int
	}{
		{"of the day", model.FollowUpHeldDay, model.AgentLimits{TurnsPerDay: new(1)}, 1},
		{"off", model.FollowUpHeldOff, model.AgentLimits{TurnsPerDay: new(0)}, 0},
		{"in a row", model.FollowUpHeldRow, model.AgentLimits{}, model.MaxFollowUpsInRow},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newStartWorld(t)
			c.limits.TasksBeforeAsking = new(50)
			u := newUnlimitedLoop(t, w, c.limits)
			ids := startTasks(t, w.o, chatOwner, u.thread, w.project.ID, "1", "2", "3", "4", "5", "6", "7", "8", "9")
			listening(w.o, &u.asked)
			for _, id := range ids[:c.before] {
				u.news(id, model.TaskReview)
			}
			waiting := ids[c.before : c.before+3]
			for _, id := range waiting {
				u.news(id, model.TaskReview)
			}
			u.wants("at the limit", c.before, c.held)

			lifted := c.limits
			lifted.TurnsUnlimited = true
			setLimits(t, w.o, chatOwner, u.thread, lifted)
			u.pass()
			u.wants("lifted", c.before+1, "")
			if auto := automatic(u.view(chatOwner, u.thread)); len(auto[len(auto)-1].FollowUp.Tasks) != len(waiting) {
				t.Errorf("told of %+v", auto[len(auto)-1].FollowUp.Tasks)
			}
			waitTurnSlots(t, w.o)

			setLimits(t, w.o, chatOwner, u.thread, c.limits)
			u.news(ids[len(ids)-1], model.TaskReview)
			u.wants("with the number again", c.before+1, c.held)
		})
	}
}

// Lifting the limit is one person's choice, also for an agent they share.
func TestLiftedLimitIsPersonal(t *testing.T) {
	w := newStartWorld(t)
	o, ctx := w.o, t.Context()
	l := holdFollowUpLoop(t, o)
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator})
	agent := must(o.CreateThreadAgent(ctx, chatOwner, ThreadAgentInput{Name: "Lead", Shared: true, ProjectIDs: []string{w.project.ID},
		Limits: &model.AgentLimits{TurnsPerDay: new(1), TurnsUnlimited: true}}, everyProject))(t)
	if _, err := o.SetThreadAgentLevel(ctx, cas, agent.ID, ThreadAgentLevel{Limits: &model.AgentLimits{TurnsPerDay: new(1)}, InstructionsVersion: agent.InstructionsVersion}); err != nil {
		t.Fatal(err)
	}
	type side struct {
		thread string
		ids    []string
	}
	sides := map[string]side{}
	for _, person := range []string{chatOwner, cas} {
		reader, _, err := o.ownerReader(ctx, person, "UTC")
		if err != nil {
			t.Fatal(err)
		}
		thread := must(o.CreateThreadFor(ctx, person, "Work", agent.ID, reader))(t).ID
		sides[person] = side{thread, startTasks(t, o, person, thread, w.project.ID, "One", "Two", "Three")}
	}
	var asked [][]turnText
	listening(o, &asked)
	for i := range 3 {
		for person, s := range sides {
			l.settle(s.ids[i], model.TaskReview)
			l.pass()
			l.view(person, s.thread)
			waitTurnSlots(t, o)
		}
	}
	for person, want := range map[string]struct {
		turns int
		held  string
	}{chatOwner: {3, ""}, cas: {1, model.FollowUpHeldDay}} {
		if v := l.view(person, sides[person].thread); len(automatic(v)) != want.turns || held(v) != want.held {
			t.Errorf("%s: %d automatic turns, held %q", person, len(automatic(v)), held(v))
		}
	}
}

// Without a limit the pauses and a full plan hold as ever.
func TestPausesHoldWithoutALimit(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	u := newUnlimitedLoop(t, w, model.AgentLimits{TurnsUnlimited: true})
	ids := startTasks(t, o, chatOwner, u.thread, w.project.ID, "One", "Two", "Three")
	agent := must(o.st.GetThread(u.ctx, chatOwner, u.thread))(t).AgentID
	listening(o, &u.asked)
	for i, c := range []struct {
		held       string
		hold, lift func() error
	}{
		{model.AgentSkipAgentPaused, func() error { return o.PauseAgent(u.ctx, chatOwner, agent, true) },
			func() error { return o.PauseAgent(u.ctx, chatOwner, agent, false) }},
		{model.AgentSkipPaused, func() error { _, err := o.Pause(u.ctx, PauseInput{}); return err },
			func() error { _, err := o.Resume(u.ctx, PauseInput{}); return err }},
		{model.FollowUpHeldUsage, func() error {
			w.usage.set(claudeUsage("default", sessionAt(100)), claudeUsage(w.work, sessionAt(100)))
			expireUsageCache(o)
			return nil
		}, func() error {
			w.usage.set(claudeUsage("default", sessionAt(10)), claudeUsage(w.work, sessionAt(10)))
			expireUsageCache(o)
			return nil
		}},
	} {
		if err := c.hold(); err != nil {
			t.Fatal(err)
		}
		u.news(ids[i], model.TaskReview)
		u.wants(c.held, i, c.held)
		if err := c.lift(); err != nil {
			t.Fatal(err)
		}
		u.pass(time.Hour)
		u.wants("after "+c.held, i+1, "")
		waitTurnSlots(t, o)
	}
}
