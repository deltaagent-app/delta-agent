package orchestrator

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/userauth"
)

// automationWorld is a project with an agent of one level that sets up its
// schedules and triggers.
type automationWorld struct {
	*startWorld
	t             *testing.T
	owner, thread string
}

func newAutomationWorld(t *testing.T, level model.Autonomy) *automationWorld {
	t.Helper()
	w := &automationWorld{startWorld: newStartWorld(t), t: t, owner: chatOwner}
	w.thread = agentThread(t, w.o, w.owner, level, w.project.ID)
	return w
}

func (w *automationWorld) call(name string, input map[string]any) toolCall {
	if input["project_id"] == nil {
		input["project_id"] = w.project.ID
	}
	return toolCall{callToolName, map[string]any{"name": name, "arguments": input}}
}

// turn runs one turn with these calls for a person whose browser is in zone.
func (w *automationWorld) turn(zone string, calls ...toolCall) []toolAnswer {
	w.t.Helper()
	answers := modelCalls(w.t, w.o, append([]toolCall{{loadToolsName, map[string]any{"area": string(areaAutomations)}}}, calls...)...)
	reader, _, err := w.o.ownerReader(w.t.Context(), w.owner, "UTC")
	if err != nil {
		w.t.Fatal(err)
	}
	reader.Zone = zone
	if _, err := w.o.StartThreadTurn(WithSourceReader(w.t.Context(), reader), w.owner, w.thread, newTestKey(), "Please do it.", 0); err != nil {
		w.t.Fatal(err)
	}
	settledTurns(w.t, w.o, w.owner, w.thread)
	return (*answers)[1:]
}

// asks makes one call that has to end in a card for this reason.
func (w *automationWorld) asks(name string, input map[string]any, approval string) model.AgentAction {
	w.t.Helper()
	got := w.turn("Europe/Amsterdam", w.call(name, input))[0]
	card := lastCard(w.t, w.o, w.owner, w.thread)
	if got.failed || card.Name != name || card.State != model.ActionWaiting || card.Approval != approval {
		w.t.Fatalf("%s answered %s; card %+v", name, got.text, card)
	}
	return card
}

func (w *automationWorld) accept(card model.AgentAction) *model.AgentAction {
	w.t.Helper()
	act, err := accept(w.t, w.o, w.owner, w.thread, card.ID)
	if err != nil {
		w.t.Fatalf("accept %s: %v", card.Name, err)
	}
	return act
}

func (w *automationWorld) accepted(name string, input map[string]any) {
	w.t.Helper()
	if act := w.accept(w.asks(name, input, model.ApprovalAutomation)); act.State != model.ActionDone {
		w.t.Fatalf("accepted %s: %+v", name, act)
	}
}

func (w *automationWorld) schedules() []model.Schedule {
	w.t.Helper()
	return must(w.o.ListSchedules(w.t.Context(), w.project.ID))(w.t)
}

func (w *automationWorld) triggers() []model.Trigger {
	w.t.Helper()
	return must(w.o.ListTriggers(w.t.Context(), w.project.ID))(w.t)
}

func (w *automationWorld) mustSchedule(in ScheduleInput) *model.Schedule {
	w.t.Helper()
	if in.Name == nil {
		in.Name, in.Prompt = new("Nightly"), new("Run the audit.")
	}
	if in.Kind == nil {
		in.Kind, in.IntervalMinutes = new(model.ScheduleInterval), new(60)
	}
	return must(w.o.CreateSchedule(w.t.Context(), w.project.ID, in))(w.t)
}

func automationShownOf(t *testing.T, act model.AgentAction) *automationShown {
	t.Helper()
	var in automationRef
	if err := json.Unmarshal(act.Input, &in); err != nil || in.Shown == nil {
		t.Fatalf("input %s: %v", act.Input, err)
	}
	return in.Shown
}

func everyMonday() map[string]any {
	return map[string]any{"name": "Dependency check", "prompt": "Look for outdated dependencies.", "times": []string{"09:00"}, "weekdays": []string{"mon"}}
}

// "Run this every Monday": a card on every level, which says when, what and
// with which options, and a schedule once the person accepts it.
func TestAgentSchedulesAlwaysWait(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			w := newAutomationWorld(t, level)
			card := w.asks(saveScheduleName, everyMonday(), model.ApprovalAutomation)
			next := automationShownOf(t, card).Next
			if next.Repeats != model.ScheduleCalendar || !slices.Equal(next.Times, []string{"09:00"}) || !slices.Equal(next.Weekdays, []string{"mon"}) ||
				next.Timezone != "Europe/Amsterdam" || next.AgentKind != "claude" || next.PermissionMode != model.PermissionSandbox || next.MissedRun == "" {
				t.Fatalf("the card shows %+v", next)
			}
			zone := must(time.LoadLocation("Europe/Amsterdam"))(t)
			if len(card.NextRuns) != shownRuns {
				t.Fatalf("next runs = %v", card.NextRuns)
			}
			for _, run := range card.NextRuns {
				if at := run.In(zone); at.Weekday() != time.Monday || at.Hour() != 9 || at.Minute() != 0 {
					t.Errorf("it would run at %s", at)
				}
			}
			if n := len(w.schedules()); n != 0 {
				t.Fatalf("%d schedules before the answer", n)
			}
			if act := w.accept(card); act.State != model.ActionDone || len(act.NextRuns) != 0 {
				t.Fatalf("accepted: %+v", act)
			}
			made := w.schedules()
			if len(made) != 1 || made[0].Name != "Dependency check" || made[0].Prompt != "Look for outdated dependencies." || !made[0].Enabled ||
				made[0].Timezone != "Europe/Amsterdam" || made[0].PermissionMode != model.PermissionSandbox || !made[0].NextRunAt.Equal(card.NextRuns[0]) {
				t.Fatalf("made %+v, promised %v", made, card.NextRuns)
			}
			// Deciding again makes no second one.
			w.accept(card)
			if n := len(w.schedules()); n != 1 {
				t.Fatalf("%d schedules after a second answer", n)
			}
		})
	}
}

func TestAgentScheduleZones(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAutopilot)
	zoneOf := func(browser string, more map[string]any) (string, toolAnswer) {
		t.Helper()
		before := len(actionsIn(settledTurns(t, w.o, w.owner, w.thread)))
		input := everyMonday()
		for k, v := range more {
			input[k] = v
		}
		got := w.turn(browser, w.call(saveScheduleName, input))[0]
		if got.failed {
			if after := len(actionsIn(settledTurns(t, w.o, w.owner, w.thread))); after != before {
				t.Errorf("a refused call left a card")
			}
			return "", got
		}
		return automationShownOf(t, lastCard(t, w.o, w.owner, w.thread)).Next.Timezone, got
	}
	for _, c := range []struct{ name, browser, asked, want string }{
		{"the person's", "Asia/Tokyo", "", "Asia/Tokyo"},
		{"one they named", "Asia/Tokyo", "America/New_York", "America/New_York"},
		{"the server's, when theirs is not known", "", "", serverZoneName()},
	} {
		more := map[string]any{"name": c.name}
		if c.asked != "" {
			more["timezone"] = c.asked
		}
		if got, answer := zoneOf(c.browser, more); got != c.want {
			t.Errorf("%s: %q, want %q: %s", c.name, got, c.want, answer.text)
		}
	}
	if _, got := zoneOf("UTC", map[string]any{"timezone": "Mars/Olympus"}); !got.failed {
		t.Errorf("an unknown zone: %s", got.text)
	}

	// An edit of the times keeps the zone, wherever the person is now.
	sched := w.mustSchedule(ScheduleInput{Name: new("Standup"), Prompt: new("Sum up."), Kind: new(model.ScheduleCalendar), Times: &[]string{"09:00"}, Timezone: new("Europe/Lisbon")})
	w.turn("Asia/Tokyo", w.call(saveScheduleName, map[string]any{"id": sched.ID, "times": []string{"10:30"}}))
	card := lastCard(t, w.o, w.owner, w.thread)
	shown := automationShownOf(t, card)
	if shown.Next.Timezone != "Europe/Lisbon" || !slices.Equal(shown.Next.Times, []string{"10:30"}) || !slices.Equal(shown.Now.Times, []string{"09:00"}) {
		t.Fatalf("shown %+v -> %+v", shown.Now, shown.Next)
	}
	w.accept(card)
	if now := w.schedules()[0]; now.Timezone != "Europe/Lisbon" || !slices.Equal(now.Times, []string{"10:30"}) || now.Prompt != "Sum up." || !now.NextRunAt.Equal(card.NextRuns[0]) {
		t.Fatalf("edited to %+v, promised %v", now, card.NextRuns)
	}
	// It is read on its own clock.
	got := w.turn("Asia/Tokyo", w.call(getAutomationName, map[string]any{"id": sched.ID}))[0]
	if at := w.schedules()[0].NextRunAt.In(must(time.LoadLocation("Europe/Lisbon"))(t)).Format(time.RFC3339); got.failed || !strings.Contains(got.text, at) || !strings.Contains(got.text, "Sum up.") {
		t.Errorf("read, without %s: %s", at, got.text)
	}
}

func TestAgentAutomationRejected(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAutopilot)
	sched := w.mustSchedule(ScheduleInput{Enabled: new(false)})
	for name, input := range map[string]map[string]any{
		saveScheduleName:     everyMonday(),
		saveTriggerName:      {"name": "Deploy", "prompt": "Look at the deploy."},
		resumeAutomationName: {"id": sched.ID},
	} {
		card := w.asks(name, input, model.ApprovalAutomation)
		if act, err := decide(t, w.o, w.owner, w.thread, card.ID, "reject"); err != nil || act.State != model.ActionRejected {
			t.Fatalf("%s: %+v, %v", name, act, err)
		}
		if _, err := accept(t, w.o, w.owner, w.thread, card.ID); err == nil {
			t.Errorf("%s: accepted after it was rejected", name)
		}
	}
	if got := w.schedules(); len(got) != 1 || got[0].Enabled || len(w.triggers()) != 0 {
		t.Fatalf("something changed: %+v, %+v", got, w.triggers())
	}
}

// What starts work needs a signed-in session to accept it, also one run, for
// whatever reason that waits. The card stays as it was. Pausing starts nothing.
func TestAgentAutomationCardsNeedASession(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAsk)
	off := w.mustSchedule(ScheduleInput{Enabled: new(false)})
	on := w.mustSchedule(ScheduleInput{Name: new("Hourly"), Prompt: new("Look.")})
	for _, c := range []struct {
		name     string
		input    map[string]any
		approval string
	}{
		{saveScheduleName, everyMonday(), model.ApprovalAutomation},
		{saveScheduleName, map[string]any{"id": on.ID, "interval_minutes": 5}, model.ApprovalAutomation},
		{saveTriggerName, map[string]any{"name": "Deploy", "prompt": "Look at the deploy."}, model.ApprovalAutomation},
		{resumeAutomationName, map[string]any{"id": off.ID}, model.ApprovalAutomation},
		{runAutomationName, map[string]any{"id": on.ID}, model.ApprovalAskFirst},
	} {
		card := w.asks(c.name, c.input, c.approval)
		before := len(w.schedules()) + len(w.triggers()) + len(tasksIn(t, w.o, w.project.ID))
		if _, err := decide(t, w.o, w.owner, w.thread, card.ID, "accept"); !errors.Is(err, ErrSignedInSession) {
			t.Fatalf("%s without a session: %v", c.name, err)
		}
		if act := lastCard(t, w.o, w.owner, w.thread); act.State != model.ActionWaiting || act.Error != "" {
			t.Errorf("%s: the card is now %+v", c.name, act)
		}
		if after := len(w.schedules()) + len(w.triggers()) + len(tasksIn(t, w.o, w.project.ID)); after != before {
			t.Errorf("%s: something was made without a session", c.name)
		}
		if act := w.accept(card); act.State != model.ActionDone {
			t.Errorf("%s with a session: %+v", c.name, act)
		}
	}
	card := w.asks(pauseAutomationName, map[string]any{"id": on.ID}, model.ApprovalAskFirst)
	if act, err := decide(t, w.o, w.owner, w.thread, card.ID, "accept"); err != nil || act.State != model.ActionDone {
		t.Errorf("pause without a session: %+v, %v", act, err)
	}
}

// Pausing follows the level; resuming never does.
func TestAgentPausesAndResumes(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyManage)
	ctx := t.Context()
	sched := w.mustSchedule(ScheduleInput{})
	trg := must(w.o.CreateTrigger(ctx, w.project.ID, TriggerInput{Name: new("Deploy"), Prompt: new("Look.")}))(t)
	on := func(id string) bool {
		if id == trg.ID {
			return w.triggers()[0].Enabled
		}
		return w.schedules()[0].Enabled
	}
	for _, id := range []string{sched.ID, trg.ID} {
		got := w.turn("", w.call(pauseAutomationName, map[string]any{"id": id}), w.call(pauseAutomationName, map[string]any{"id": id}))
		if got[0].failed || !strings.Contains(got[0].text, `"done"`) || on(id) {
			t.Fatalf("pause: %s", got[0].text)
		}
		if got[1].failed || !strings.Contains(got[1].text, "paused already") {
			t.Errorf("pause again: %s", got[1].text)
		}
		card := w.asks(resumeAutomationName, map[string]any{"id": id}, model.ApprovalAutomation)
		if on(id) {
			t.Fatal("resumed without an answer")
		}
		act := w.accept(card)
		if act.State != model.ActionDone || !on(id) {
			t.Fatalf("resume: %+v", act)
		}
		if id == sched.ID && !w.schedules()[0].NextRunAt.Equal(card.NextRuns[0]) {
			t.Errorf("it runs at %s, promised %v", w.schedules()[0].NextRunAt, card.NextRuns)
		}
	}
	// An edit leaves a paused one paused, and its card says so.
	must(w.o.PauseSchedule(ctx, sched.ID))(t)
	card := w.asks(saveScheduleName, map[string]any{"id": sched.ID, "interval_minutes": 120}, model.ApprovalAutomation)
	if !automationShownOf(t, card).Paused || len(card.NextRuns) != 0 {
		t.Errorf("a paused one: %s, runs %v", card.Input, card.NextRuns)
	}
	w.accept(card)
	if now := w.schedules()[0]; now.Enabled || now.IntervalMinutes != 120 {
		t.Fatalf("edited to %+v", now)
	}

	// Below Manage, pausing is a card too.
	asks := &automationWorld{startWorld: w.startWorld, t: t, owner: chatOwner, thread: agentThread(t, w.o, chatOwner, model.AutonomyAsk, w.project.ID)}
	card = asks.asks(pauseAutomationName, map[string]any{"id": trg.ID}, model.ApprovalAskFirst)
	if !on(trg.ID) {
		t.Fatal("paused without an answer")
	}
	asks.accept(card)
	if on(trg.ID) {
		t.Fatal("not paused")
	}
}

// What the upgrade paused is the person's to switch on.
func TestAgentDoesNotResumeWhatTheUpgradePaused(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAutopilot)
	sched := w.mustSchedule(ScheduleInput{Enabled: new(false)})
	writeDB(t, w.o, `UPDATE schedule SET paused_reason = ? WHERE id = ?`, string(model.PausedAgentArchived), sched.ID)
	for _, name := range []string{resumeAutomationName, runAutomationName} {
		if got := w.turn("", w.call(name, map[string]any{"id": sched.ID}))[0]; !got.failed || !strings.Contains(got.text, "archived") {
			t.Errorf("%s: %s", name, got.text)
		}
	}
}

func TestAgentRunsAutomations(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyManage)
	ctx := t.Context()
	sched := w.mustSchedule(ScheduleInput{})
	next := *w.schedules()[0].NextRunAt
	run := func(id string) toolAnswer {
		t.Helper()
		return w.turn("", w.call(runAutomationName, map[string]any{"id": id}))[0]
	}
	got := run(sched.ID)
	tasks := tasksIn(t, w.o, w.project.ID)
	if got.failed || len(tasks) != 1 || tasks[0].ScheduleID != sched.ID || !strings.Contains(got.text, tasks[0].ID) {
		t.Fatalf("run: %s, tasks %+v", got.text, tasks)
	}
	if now := w.schedules()[0]; now.LastTaskID != tasks[0].ID || !now.NextRunAt.Equal(next) {
		t.Errorf("the schedule after it: %+v", now)
	}
	if card := lastCard(t, w.o, w.owner, w.thread); len(card.Tasks) != 1 || card.Tasks[0].ID != tasks[0].ID {
		t.Errorf("its card has no task: %+v", card)
	}
	if by := must(w.o.st.TaskStarter(ctx, w.owner, tasks[0].ID))(t); by == nil || by.ThreadID != w.thread {
		t.Errorf("started by %+v", by)
	}
	if got := run(sched.ID); !got.failed || !strings.Contains(got.text, "still queued") {
		t.Errorf("run while it is busy: %s", got.text)
	}
	setTask(t, w.o, tasks[0].ID, model.TaskDone)

	// The limits of the agent hold for what it runs.
	setLimits(t, w.o, w.owner, w.thread, model.AgentLimits{TasksPerDay: new(1)})
	card := w.asks(runAutomationName, map[string]any{"id": sched.ID}, model.ApprovalTasksToday)
	if n := len(tasksIn(t, w.o, w.project.ID)); n != 1 {
		t.Fatalf("%d tasks over the limit", n)
	}
	if act := w.accept(card); act.State != model.ActionDone || len(tasksIn(t, w.o, w.project.ID)) != 2 {
		t.Fatalf("accepted: %+v", act)
	}

	// One that files issues starts no task, so no limit is in its way.
	files := must(w.o.CreateTrigger(ctx, w.project.ID, TriggerInput{Name: new("Report"), Prompt: new("Something broke."), Action: new(model.TriggerActionIssue)}))(t)
	got = run(files.ID)
	if got.failed || !strings.Contains(got.text, `"issue"`) || strings.Contains(got.text, "works by itself") || projectIssueCount(t, w.o, w.project.ID) != 1 {
		t.Fatalf("an issue: %s", got.text)
	}
	if card := lastCard(t, w.o, w.owner, w.thread); card.Issue == nil || len(card.Tasks) != 0 {
		t.Errorf("its card: %+v", card)
	}
	if got := run(files.ID); !got.failed || !strings.Contains(got.text, "triage") {
		t.Errorf("again: %s", got.text)
	}
	must(w.o.PauseTrigger(ctx, files.ID))(t)
	if got := run(files.ID); !got.failed || !strings.Contains(got.text, "paused") {
		t.Errorf("a paused trigger: %s", got.text)
	}
}

// An automation whose tasks may do more than the project gives an agent is
// run on a card only, and the agent does not edit it.
func TestAgentAutomationAboveItsPermission(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAutopilot)
	must(w.o.UpdateProject(t.Context(), w.project.ID, ProjectInput{PermissionMode: new(model.PermissionEdit)}))(t)
	sched := w.mustSchedule(ScheduleInput{PermissionMode: new(model.PermissionFull)})
	card := w.asks(runAutomationName, map[string]any{"id": sched.ID}, model.ApprovalAutomation)
	if shown := automationShownOf(t, card); shown.Next.PermissionMode != model.PermissionFull || shown.Prompt != "Run the audit." {
		t.Errorf("the card shows %+v", shown)
	}
	if n := len(tasksIn(t, w.o, w.project.ID)); n != 0 {
		t.Fatalf("%d tasks", n)
	}
	if got := w.turn("", w.call(saveScheduleName, map[string]any{"id": sched.ID, "prompt": "Delete everything."}))[0]; !got.failed {
		t.Errorf("edited: %s", got.text)
	}
	for _, input := range []map[string]any{{"permission_mode": "bypass"}, {"enabled": true}, {"repo_path": "/"}} {
		for k, v := range everyMonday() {
			input[k] = v
		}
		if got := w.turn("", w.call(saveScheduleName, input))[0]; !got.failed {
			t.Errorf("taken: %s", got.text)
		}
	}
}

// The secret of a trigger is nowhere in the thread, and none is taken.
func TestAgentTriggerSecrets(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAutopilot)
	ctx := t.Context()
	w.accepted(saveTriggerName, map[string]any{"name": "Deploy", "prompt": "Look at {{payload.ref}}.", "min_interval_seconds": 60})
	made := w.triggers()
	if len(made) != 1 || !made[0].Enabled || !made[0].SkipWhileActive || made[0].MinIntervalSeconds != 60 || made[0].SecretHash == "" {
		t.Fatalf("made %+v", made)
	}
	secret, _, err := newTriggerSecret()
	if err != nil {
		t.Fatal(err)
	}
	if got := w.turn("", w.call(saveTriggerName, map[string]any{"name": "Copy", "prompt": "Call it with " + secret}))[0]; !got.failed || strings.Contains(got.text, secret) {
		t.Errorf("a secret was taken: %s", got.text)
	}
	// A person wrote one into a prompt: the thread does not get it, and an edit
	// that would lose it is refused.
	leaky := must(w.o.CreateTrigger(ctx, w.project.ID, TriggerInput{Name: new("Chain"), Prompt: new("Then call " + secret)}))(t)
	got := w.turn("",
		w.call(listAutomationsName, map[string]any{}), w.call(getAutomationName, map[string]any{"id": leaky.ID}),
		w.call(saveTriggerName, map[string]any{"id": leaky.ID, "prompt": "Then stop."}),
		w.call(saveTriggerName, map[string]any{"id": leaky.ID, "name": "Chained"}))
	if got[0].failed || got[1].failed || !got[2].failed || got[3].failed {
		t.Fatalf("answers %+v", got)
	}
	view := must(json.Marshal(settledTurns(t, w.o, w.owner, w.thread)))(t)
	for _, text := range []string{got[0].text, got[1].text, got[2].text, got[3].text, string(view)} {
		for _, hidden := range []string{secret, leaky.Secret, leaky.SecretHash, made[0].SecretHash} {
			if strings.Contains(text, hidden) {
				t.Errorf("a secret or its hash is in %s", text)
			}
		}
	}
}

// A card stands for what it showed.
func TestAgentAutomationCardIsRenewed(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyManage)
	ctx := t.Context()
	sched := w.mustSchedule(ScheduleInput{})
	card := w.asks(saveScheduleName, map[string]any{"id": sched.ID, "name": "Hourly"}, model.ApprovalAutomation)
	must(w.o.UpdateSchedule(ctx, sched.ID, ScheduleInput{IntervalMinutes: new(5)}))(t)
	act := w.accept(card)
	if act.State != model.ActionWaiting || act.Error == "" || automationShownOf(t, *act).Next.IntervalMinutes != 5 || w.schedules()[0].Name != "Nightly" {
		t.Fatalf("accepted %+v, schedule %+v", act, w.schedules()[0])
	}
	if act = w.accept(*act); act.State != model.ActionDone || w.schedules()[0].Name != "Hourly" || w.schedules()[0].IntervalMinutes != 5 {
		t.Fatalf("then %+v, schedule %+v", act, w.schedules()[0])
	}
	// A prompt that a resumed one starts is shown, so a new one asks again.
	must(w.o.PauseSchedule(ctx, sched.ID))(t)
	card = w.asks(resumeAutomationName, map[string]any{"id": sched.ID}, model.ApprovalAutomation)
	must(w.o.UpdateSchedule(ctx, sched.ID, ScheduleInput{Prompt: new("Something else.")}))(t)
	if act = w.accept(card); act.State != model.ActionWaiting || automationShownOf(t, *act).Prompt != "Something else." || w.schedules()[0].Enabled {
		t.Fatalf("resumed %+v", act)
	}
	// What the model claims to have shown counts for nothing.
	if got := w.turn("", w.call(saveScheduleName, map[string]any{"id": sched.ID, "name": "Daily", "shown": map[string]any{"type": "trigger", "next": map[string]any{}}}))[0]; !got.failed &&
		automationShownOf(t, lastCard(t, w.o, w.owner, w.thread)).Type != automationSchedule {
		t.Errorf("the model wrote the card: %s", got.text)
	}
	if got := w.turn("", w.call(saveScheduleName, map[string]any{"id": sched.ID, "interval_minutes": 5}))[0]; !got.failed {
		t.Errorf("an edit of nothing: %s", got.text)
	}
}

// Who only views a project reads its automations; the role that counts is the
// one held when the card is accepted, and a project out of reach shows
// nothing.
func TestAgentAutomationRolesAndLostAccess(t *testing.T) {
	src := newSourceWorld(t)
	o, ctx := src.o, t.Context()
	cas := limitedPerson(t, o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: src.atlas.ID, Role: userauth.RoleViewer}, model.ProjectGrant{ProjectID: src.pulse.ID, Role: userauth.RoleOperator})
	sched := func(p *model.Project) *model.Schedule {
		return must(o.CreateSchedule(ctx, p.ID, ScheduleInput{Name: new("Nightly " + p.Name), Prompt: new("Audit."), Kind: new(model.ScheduleInterval), IntervalMinutes: new(60)}))(t)
	}
	atlas, pulse, orbit := sched(src.atlas), sched(src.pulse), sched(src.orbit)
	w := &automationWorld{startWorld: &startWorld{o: o, project: src.pulse}, t: t, owner: cas,
		thread: agentThread(t, o, cas, model.AutonomyAutopilot, src.atlas.ID, src.pulse.ID)}

	in := func(p *model.Project, id string) map[string]any { return map[string]any{"project_id": p.ID, "id": id} }
	got := w.turn("",
		w.call(listAutomationsName, map[string]any{"project_id": src.atlas.ID}),
		w.call(pauseAutomationName, in(src.atlas, atlas.ID)),
		w.call(resumeAutomationName, in(src.atlas, atlas.ID)),
		w.call(runAutomationName, in(src.atlas, atlas.ID)),
		w.call(listAutomationsName, map[string]any{"project_id": src.orbit.ID}),
		w.call(pauseAutomationName, in(src.pulse, orbit.ID)),
		w.call(getAutomationName, in(src.pulse, atlas.ID)),
	)
	if got[0].failed || !strings.Contains(got[0].text, atlas.ID) || strings.Contains(got[0].text, pulse.ID) {
		t.Errorf("a viewer's list: %s", got[0].text)
	}
	for i, why := range []string{"", "a viewer's pause", "a viewer's resume", "a viewer's run", "a project out of reach", "another project's row", "another project's row"} {
		if i > 0 && !got[i].failed {
			t.Errorf("%s: %s", why, got[i].text)
		}
	}

	card := w.asks(saveScheduleName, map[string]any{"project_id": src.pulse.ID, "id": pulse.ID, "name": "Weekly"}, model.ApprovalAutomation)
	refused := func(why string) {
		t.Helper()
		if act, err := accept(t, o, cas, w.thread, card.ID); err == nil && act.State == model.ActionDone {
			t.Errorf("accepted by %s", why)
		}
		if name := must(o.GetSchedule(ctx, pulse.ID))(t).Name; name != "Nightly Pulse" {
			t.Errorf("renamed by %s: %s", why, name)
		}
	}
	grants := func(g ...model.ProjectGrant) {
		t.Helper()
		must(o.UpdateUser(ctx, cas, UpdateUserInput{Projects: &g}))(t)
	}
	grants(model.ProjectGrant{ProjectID: src.pulse.ID, Role: userauth.RoleViewer})
	refused("a viewer")
	grants(model.ProjectGrant{ProjectID: src.atlas.ID, Role: userauth.RoleViewer})
	refused("somebody without the project")
	if act := lastCard(t, o, cas, w.thread); act.Title != "" || string(act.Input) != "{}" || len(act.NextRuns) != 0 || act.State != model.ActionWaiting {
		t.Errorf("the card still shows %+v", act)
	}
	if act, err := decide(t, o, cas, w.thread, card.ID, "reject"); err != nil || act.State != model.ActionRejected {
		t.Errorf("reject: %+v, %v", act, err)
	}
}

func TestAgentAutomationsNeedTheModule(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAutopilot)
	sched := w.mustSchedule(ScheduleInput{})
	must(w.o.UpdateProject(t.Context(), w.project.ID, ProjectInput{Modules: &map[string]bool{modules.Automations: false}}))(t)
	for i, got := range w.turn("", w.call(listAutomationsName, map[string]any{}), w.call(saveScheduleName, everyMonday()), w.call(runAutomationName, map[string]any{"id": sched.ID})) {
		if !got.failed {
			t.Errorf("%d with the module off: %s", i, got.text)
		}
	}
}

// After it read a prompt, what the turn does waits, whatever the level.
func TestAgentAutomationPromptIsUntrusted(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyAutopilot)
	sched := w.mustSchedule(ScheduleInput{})
	got := w.turn("", w.call(getAutomationName, map[string]any{"id": sched.ID}), w.call(pauseAutomationName, map[string]any{"id": sched.ID}))
	if card := lastCard(t, w.o, w.owner, w.thread); got[0].failed || card.State != model.ActionWaiting || card.Approval != model.ApprovalTaskOutput || !w.schedules()[0].Enabled {
		t.Fatalf("%s; card %+v", got[0].text, card)
	}
}

func TestAgentAutomationsAfterARestart(t *testing.T) {
	w := newAutomationWorld(t, model.AutonomyManage)
	ctx := t.Context()
	restart := func(act model.AgentAction, from string) model.AgentAction {
		t.Helper()
		if _, err := w.o.st.MoveAgentAction(ctx, w.owner, w.thread, act.ID, from, model.ActionRunning, "", ""); err != nil {
			t.Fatal(err)
		}
		w.o.recoverAgentActions(ctx)
		return lastCard(t, w.o, w.owner, w.thread)
	}
	card := w.asks(saveScheduleName, everyMonday(), model.ApprovalAutomation)
	if act := restart(card, model.ActionWaiting); act.State != model.ActionWaiting || act.Error == "" {
		t.Fatalf("stopped before: %+v", act)
	}
	w.accept(card)
	if act := restart(card, model.ActionDone); act.State != model.ActionDone || len(w.schedules()) != 1 {
		t.Fatalf("stopped after: %+v", act)
	}
	id := w.schedules()[0].ID
	card = w.asks(saveScheduleName, map[string]any{"id": id, "times": []string{"08:00"}}, model.ApprovalAutomation)
	if act := restart(card, model.ActionWaiting); act.State != model.ActionWaiting {
		t.Fatalf("an edit, before: %+v", act)
	}
	w.accept(card)
	if act := restart(card, model.ActionDone); act.State != model.ActionDone {
		t.Fatalf("an edit, after: %+v", act)
	}
	w.turn("", w.call(runAutomationName, map[string]any{"id": id}))
	if act := restart(lastCard(t, w.o, w.owner, w.thread), model.ActionDone); act.State != model.ActionDone || len(tasksIn(t, w.o, w.project.ID)) != 1 {
		t.Fatalf("a run, after: %+v", act)
	}
}
