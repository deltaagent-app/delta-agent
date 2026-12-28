package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

const scheduleQuestion = "What changed last week and what is waiting on me?"

// weeklyInput asks scheduleQuestion every Monday at 09:00 in Amsterdam.
func weeklyInput() AgentScheduleInput {
	return AgentScheduleInput{Question: strp(scheduleQuestion), Weekdays: &[]string{"mon"}, Times: &[]string{"09:00"}, Timezone: strp("Europe/Amsterdam")}
}

func addSchedule(t *testing.T, o *Orchestrator, owner, thread string, in AgentScheduleInput) *model.AgentSchedule {
	t.Helper()
	s, err := o.CreateAgentSchedule(t.Context(), owner, thread, in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// dueAt makes the schedule's next run fall at at.
func dueAt(t *testing.T, o *Orchestrator, owner string, s *model.AgentSchedule, at time.Time) {
	t.Helper()
	if _, err := o.st.UpdateAgentSchedule(t.Context(), owner, s.ThreadID, s.ID, func(s *model.AgentSchedule) error {
		s.NextRunAt = at
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// ranSchedule waits until the thread's newest turn ended and returns the
// schedule with it.
func ranSchedule(t *testing.T, o *Orchestrator, owner string, s *model.AgentSchedule) *model.AgentSchedule {
	t.Helper()
	until := time.Now().Add(testWaitBound(t))
	for time.Now().Before(until) {
		got, err := o.st.GetAgentSchedule(t.Context(), owner, s.ThreadID, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.LastRun != nil && got.LastRun.State != model.TurnPending {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the scheduled run did not end")
	return nil
}

// TestWeeklyScheduleDropsAProjectAfterAccessIsRemoved is the issue's "done
// when": a weekly schedule reports from the projects its owner reaches when
// it runs, says which one dropped out, and creates no task.
func TestWeeklyScheduleDropsAProjectAfterAccessIsRemoved(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	twoPeople(t, o)
	grant := func(ids ...string) (out []model.ProjectGrant) {
		for _, id := range ids {
			out = append(out, model.ProjectGrant{ProjectID: id, Role: userauth.RoleViewer})
		}
		return out
	}
	no := false
	cas, err := o.CreateUser(ctx, CreateUserInput{Username: "cas", Role: userauth.RoleOperator, Password: "cas-password-1",
		AllProjects: &no, Projects: grant(w.atlas.ID, w.pulse.ID, w.orbit.ID)})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := o.CreateThread(ctx, cas.ID, "Weekly")
	if err != nil {
		t.Fatal(err)
	}
	all := SourceReader{Reaches: func(string) bool { return true }, Person: Person{UserID: cas.ID}}
	if _, err := o.SetThreadSources(ctx, cas.ID, thread.ID, ThreadSourcesInput{
		Projects: []string{w.atlas.ID, w.pulse.ID, w.orbit.ID},
		Range:    model.SourceRange{Preset: model.SourceThisWeek, Timezone: "Europe/Amsterdam"},
	}, all); err != nil {
		t.Fatal(err)
	}
	var asked [][]turnText
	o.turns.run = func(_ context.Context, in []turnText, _ func(string)) (string, *model.Usage, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		asked = append(asked, slices.Clone(in))
		return wellFormed, &model.Usage{Output: 5}, nil
	}
	tasks, err := o.st.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}

	s := addSchedule(t, o, cas.ID, thread.ID, weeklyInput())
	zone, _ := time.LoadLocation("Europe/Amsterdam")
	if at := s.NextRunAt.In(zone); at.Weekday() != time.Monday || at.Hour() != 9 || at.Minute() != 0 {
		t.Fatalf("next run %s", at)
	}

	// The week with all three.
	dueAt(t, o, cas.ID, s, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	first := ranSchedule(t, o, cas.ID, s)
	if first.LastRun.State != model.TurnCompleted || first.ReportID == "" || first.LastRun.Revision != 1 || !first.NextRunAt.After(time.Now()) {
		t.Fatalf("first run: %+v %+v", first, first.LastRun)
	}
	if raw := asked[0][0].Content; !strings.Contains(raw, "Orbit") {
		t.Fatalf("the first run did not read Orbit: %s", raw)
	}

	// Orbit is taken away; the next week reads the other two.
	left := grant(w.atlas.ID, w.pulse.ID)
	if _, err := o.UpdateUser(ctx, cas.ID, UpdateUserInput{Projects: &left}); err != nil {
		t.Fatal(err)
	}
	dueAt(t, o, cas.ID, s, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	until := time.Now().Add(testWaitBound(t))
	var second *model.AgentSchedule
	for second = ranSchedule(t, o, cas.ID, s); second.LastRun.Turn == first.LastRun.Turn; second = ranSchedule(t, o, cas.ID, s) {
		if time.Now().After(until) {
			t.Fatal("no second run")
		}
	}
	if second.LastRun.State != model.TurnCompleted || second.ReportID != first.ReportID || second.LastRun.Revision != 2 {
		t.Fatalf("second run: %+v", second.LastRun)
	}
	input := asked[1]
	if len(input) != 2 || input[0].Role != sourceRole || !strings.HasPrefix(input[1].Content, scheduleQuestion) {
		t.Fatalf("input: %+v", input)
	}
	data, raw := sourceData(t, input)
	if projectIn(data, w.atlas.ID) == nil || projectIn(data, w.pulse.ID) == nil {
		t.Fatalf("a permitted project is missing: %s", raw)
	}
	for _, private := range []string{w.orbitRef, "Orbit", "42.42"} {
		if strings.Contains(raw, private) {
			t.Fatalf("the run read %q after access was removed", private)
		}
	}
	// The turn and the report both say so.
	dropped := func(src *model.TurnSources) string {
		for _, p := range src.Dropped {
			if p.ID == w.orbit.ID {
				return p.Reason
			}
		}
		return ""
	}
	records, err := o.st.TurnSources(ctx, cas.ID, thread.ID)
	if err != nil || records[second.LastRun.Turn] == nil || dropped(records[second.LastRun.Turn]) != model.SourceDroppedNoAccess {
		t.Fatalf("turn record: %+v, %v", records[second.LastRun.Turn], err)
	}
	reader, allowed, err := o.ownerReader(ctx, cas.ID, "UTC")
	if err != nil || !allowed {
		t.Fatalf("ownerReader: %v %v", allowed, err)
	}
	rep, err := o.GetReport(WithSourceReader(ctx, reader), cas.ID, thread.ID, second.ReportID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Revision == nil || len(rep.Revision.Basis.Work) != 1 || dropped(rep.Revision.Basis.Work[0]) != model.SourceDroppedNoAccess {
		t.Fatalf("report basis: %+v", rep.Revision)
	}
	// The thread holds the summary and the mark.
	view, err := o.GetThread(ctx, cas.ID, thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := view.Messages[len(view.Messages)-1]
	opener := view.Messages[len(view.Messages)-2]
	if last.Content != "North sold the most units." || opener.Schedule == nil || opener.Schedule.ReportID != rep.ID || opener.Schedule.DueAt == nil {
		t.Fatalf("thread: %+v %+v", opener, last)
	}
	after, err := o.st.ListTasks(ctx, store.TaskFilter{})
	if err != nil || len(after) != len(tasks) {
		t.Fatalf("tasks went from %d to %d: %v", len(tasks), len(after), err)
	}

	// An account that may no longer ask gets a turn that says so.
	viewer := userauth.RoleViewer
	if _, err := o.UpdateUser(ctx, cas.ID, UpdateUserInput{Role: &viewer}); err != nil {
		t.Fatal(err)
	}
	dueAt(t, o, cas.ID, s, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	if got := ranSchedule(t, o, cas.ID, s); got.LastRun.Failure != model.AgentSkipAccount || got.Failures != 1 || len(asked) != 2 {
		t.Fatalf("a viewer's run: %+v, %d asked", got.LastRun, len(asked))
	}
}

func TestPausedServerSkipsAgentSchedule(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := t.Context()
	o.turns.run = func(context.Context, []turnText, func(string)) (string, *model.Usage, error) {
		t.Error("a paused server asked the model")
		return "", nil, errors.New("no")
	}
	id := testThread(t, o)
	s := addSchedule(t, o, chatOwner, id, weeklyInput())
	if _, err := o.Pause(ctx, PauseInput{}); err != nil {
		t.Fatal(err)
	}
	dueAt(t, o, chatOwner, s, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	got := ranSchedule(t, o, chatOwner, s)
	if got.LastRun.State != model.TurnFailed || got.LastRun.Failure != model.AgentSkipPaused || got.Failures != 0 || !got.Enabled || !got.NextRunAt.After(time.Now()) {
		t.Fatalf("paused run: %+v %+v", got, got.LastRun)
	}
	o.runDueAgentSchedules(ctx)
	if v, err := o.GetThread(ctx, chatOwner, id); err != nil || len(v.Messages) != 1 || v.Messages[0].Content != scheduleQuestion || v.Messages[0].Schedule == nil {
		t.Fatalf("thread after the skip: %+v, %v", v, err)
	}
	var paused *PausedError
	if _, err := o.RunAgentSchedule(ctx, chatOwner, id, s.ID); !errors.As(err, &paused) {
		t.Fatalf("Run now while paused: %v", err)
	}
	assertNoWork(t, st)
}

func TestMissedAgentScheduleRuns(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := t.Context()
	var inputs [][]turnText
	o.turns.run = func(_ context.Context, in []turnText, _ func(string)) (string, *model.Usage, error) {
		inputs = append(inputs, in)
		return "Nothing changed.", nil, nil
	}
	daily := weeklyInput()
	daily.Weekdays, daily.Timezone, daily.Output = &[]string{}, strp("UTC"), strp(model.AgentScheduleReply)
	// Down since three and a half days ago, back an hour after or before 09:00.
	nine := time.Now().UTC().Add(-6 * time.Hour).Format("15:04")
	daily.Times = &[]string{nine}
	ago := time.Now().UTC().Add(-6*time.Hour).Truncate(time.Minute).AddDate(0, 0, -3)

	skip := daily
	skip.MissedRun = strp(model.ScheduleMissedSkip)
	skipping := addSchedule(t, o, chatOwner, testThread(t, o), skip)
	dueAt(t, o, chatOwner, skipping, ago)
	o.runDueAgentSchedules(ctx)
	if got := ranSchedule(t, o, chatOwner, skipping); got.LastRun.Failure != model.AgentSkipMissed || got.LastRun.Missed != 3 || got.Failures != 0 || len(inputs) != 0 {
		t.Fatalf("skip policy: %+v", got.LastRun)
	}
	once := addSchedule(t, o, chatOwner, testThread(t, o), daily)
	dueAt(t, o, chatOwner, once, ago)
	o.runDueAgentSchedules(ctx)
	if got := ranSchedule(t, o, chatOwner, once); got.LastRun.State != model.TurnCompleted || got.LastRun.Missed != 3 || got.LastRun.ReportID != "" || len(inputs) != 1 {
		t.Fatalf("run once: %+v, %d runs", got.LastRun, len(inputs))
	}
	// Asked as any question: it follows the conversation.
	if last := inputs[0][len(inputs[0])-1]; last.Content != scheduleQuestion {
		t.Fatalf("a reply was asked as %q", last.Content)
	}
}

// TestBusyAgentScheduleGivesUp: a due run waits for the thread and for a
// slot, and gives up visibly after agentScheduleWait.
func TestBusyAgentScheduleGivesUp(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := t.Context()
	release := make(chan struct{})
	o.turns.run = func(ctx context.Context, _ []turnText, _ func(string)) (string, *model.Usage, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return wellFormed, nil, ctx.Err()
	}
	o.setConfigForTest(func(c *config.Config) { c.Queue.MaxConcurrent = 1 })
	id := testThread(t, o)
	s := addSchedule(t, o, chatOwner, id, weeklyInput())
	if _, err := o.RunAgentSchedule(ctx, chatOwner, id, s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.RunAgentSchedule(ctx, chatOwner, id, s.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("a second run at once: %v", err)
	}

	other := addSchedule(t, o, chatOwner, testThread(t, o), weeklyInput())
	due := time.Now().Add(-time.Second)
	dueAt(t, o, chatOwner, s, due)
	dueAt(t, o, chatOwner, other, due)
	o.runDueAgentSchedules(ctx)
	if got, _ := o.st.GetAgentSchedule(ctx, chatOwner, other.ThreadID, other.ID); got.LastRun != nil || got.NextRunAt.After(time.Now()) {
		t.Fatalf("without a slot the run must stay due: %+v", got)
	}
	o.agentWaitMu.Lock()
	if len(o.agentWaiting) != 2 {
		t.Errorf("waiting: %v", o.agentWaiting)
	}
	for k := range o.agentWaiting {
		o.agentWaiting[k] = time.Now().Add(-agentScheduleWait - time.Minute)
	}
	o.agentWaitMu.Unlock()
	o.runDueAgentSchedules(ctx)
	if got := ranSchedule(t, o, chatOwner, other); got.LastRun.Failure != model.AgentSkipBusy || got.Failures != 0 {
		t.Fatalf("gave up as %+v", got.LastRun)
	}
	// Its own thread is busy: nothing can be written there until the turn
	// ends, then the occurrence is settled.
	if v, _ := o.GetThread(ctx, chatOwner, id); len(v.Messages) != 1 {
		t.Fatalf("a row was written into a running turn: %+v", v.Messages)
	}
	close(release)
	if got := settledThread(t, o, id); got[len(got)-1].Role != "assistant" {
		t.Fatalf("the running turn: %+v", got)
	}
}

func TestScheduledReportFailures(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := t.Context()
	answer := ""
	o.turns.run = func(context.Context, []turnText, func(string)) (string, *model.Usage, error) { return answer, nil, nil }
	id := testThread(t, o)
	s := addSchedule(t, o, chatOwner, id, weeklyInput())
	for _, tc := range []struct{ answer, failure string }{
		{"# T\n\n## Summary\n" + strings.Repeat("x", maxReportBytes), "too_long"},
		{wellFormed, ""},
	} {
		answer = tc.answer
		if _, err := o.RunAgentSchedule(ctx, chatOwner, id, s.ID); err != nil {
			t.Fatal(err)
		}
		got := ranSchedule(t, o, chatOwner, s)
		if got.LastRun.Failure != tc.failure || !got.NextRunAt.Equal(s.NextRunAt) || got.LastRun.DueAt != nil {
			t.Fatalf("%q: %+v", tc.failure, got.LastRun)
		}
		waitTurnSlots(t, o)
	}

	// While a run writes the schedule's report, nothing else starts on it.
	release := make(chan struct{})
	o.turns.run = func(context.Context, []turnText, func(string)) (string, *model.Usage, error) {
		<-release
		return wellFormed, nil, nil
	}
	got, err := o.RunAgentSchedule(ctx, chatOwner, id, s.ID)
	if err != nil {
		t.Fatal(err)
	}
	var refused *ReportError
	_, err = o.StartReportJob(ctx, chatOwner, id, got.ReportID, ReportJobInput{Kind: model.ReportJobGenerate})
	close(release)
	if !errors.As(err, &refused) || refused.Code != "report_busy" {
		t.Fatalf("a job on the report being written: %v", err)
	}
	waitTurnSlots(t, o)
	if got = ranSchedule(t, o, chatOwner, s); got.LastRun.Revision != 2 {
		t.Fatalf("the run that wrote it: %+v", got.LastRun)
	}
}

// A stopped run keeps the text it streamed, as any stopped reply does: no
// report, no failure, no news, and not in the next run's history until the
// owner continues from it.
func TestStoppedAgentScheduleRunKeepsItsText(t *testing.T) {
	for _, output := range []string{model.AgentScheduleReport, model.AgentScheduleReply} {
		t.Run(output, func(t *testing.T) {
			o, _ := newTestOrchestrator(t)
			ctx := t.Context()
			streamed := make(chan struct{})
			o.turns.run = func(ctx context.Context, _ []turnText, emit func(string)) (string, *model.Usage, error) {
				emit("North sold")
				close(streamed)
				<-ctx.Done()
				return "", nil, ctx.Err()
			}
			id := testThread(t, o)
			in := weeklyInput()
			in.Output = &output
			s := addSchedule(t, o, chatOwner, id, in)
			got, err := o.RunAgentSchedule(ctx, chatOwner, id, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			<-streamed
			seen, unsubscribe := o.bus.Subscribe()
			defer unsubscribe()
			turn := got.LastRun.Turn
			if _, err := o.StopThreadTurn(ctx, chatOwner, id, turn); err != nil {
				t.Fatal(err)
			}
			waitTurnSlots(t, o)
			o.runDueAgentSchedules(ctx)
			got = ranSchedule(t, o, chatOwner, s)
			if got.LastRun.State != model.TurnCancelled || got.Failures != 0 || !got.Enabled || got.ReportID != "" {
				t.Fatalf("schedule after a stop: %+v, run %+v", got, got.LastRun)
			}
			for len(seen) > 0 {
				if ev := <-seen; ev.Type == events.AgentScheduleRun {
					t.Errorf("a stop was announced: %+v", ev)
				}
			}
			ms := settledThread(t, o, id)
			if len(ms) != 2 || ms[1].Content != "North sold" || !ms[1].Stopped {
				t.Fatalf("kept: %+v", ms)
			}
			if h := turnInput(ms, "next"); len(h) != 1 {
				t.Fatalf("sent before continuing: %+v", h)
			}
			var sent []turnText
			o.turns.run = func(_ context.Context, h []turnText, _ func(string)) (string, *model.Usage, error) {
				sent = h
				return "the most", nil, nil
			}
			if _, err := o.StartThreadTurn(ctx, chatOwner, id, "on", "go on", turn); err != nil {
				t.Fatal(err)
			}
			settledThread(t, o, id)
			if len(sent) != 3 || sent[1].Content != "North sold" {
				t.Fatalf("sent on continuing: %+v", sent)
			}
		})
	}
}

// waitTurnSlots waits until no Agent turn holds a slot.
func waitTurnSlots(t *testing.T, o *Orchestrator) {
	t.Helper()
	until := time.Now().Add(testWaitBound(t))
	for time.Now().Before(until) {
		o.turns.mu.Lock()
		live := len(o.turns.live)
		o.turns.mu.Unlock()
		if live == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("a turn is still live")
}

func TestAgentScheduleRules(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := t.Context()
	id := testThread(t, o)
	for name, change := range map[string]func(*AgentScheduleInput){
		"no question": func(in *AgentScheduleInput) { in.Question = strp("  ") },
		"long":        func(in *AgentScheduleInput) { in.Question = strp(strings.Repeat("x", maxScheduleQuestion+1)) },
		"no times":    func(in *AgentScheduleInput) { in.Times = nil },
		"many times": func(in *AgentScheduleInput) {
			in.Times = &[]string{"01:00", "02:00", "03:00", "04:00", "05:00", "06:00", "07:00"}
		},
		"weekday": func(in *AgentScheduleInput) { in.Weekdays = &[]string{"someday"} },
		"zone":    func(in *AgentScheduleInput) { in.Timezone = strp("Mars/Olympus") },
		"output":  func(in *AgentScheduleInput) { in.Output = strp("email") },
		"missed":  func(in *AgentScheduleInput) { in.MissedRun = strp("later") },
	} {
		in := weeklyInput()
		change(&in)
		if _, err := o.CreateAgentSchedule(ctx, chatOwner, id, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}

	in := weeklyInput()
	in.Timezone = nil
	s, err := o.CreateAgentSchedule(WithSourceReader(ctx, SourceReader{Zone: "Asia/Tokyo"}), chatOwner, id, in)
	if err != nil || s.Timezone != "Asia/Tokyo" || s.Output != model.AgentScheduleReport || !s.Enabled || !s.Notify || s.NotifyText || s.MissedRun != model.ScheduleMissedRunOnce {
		t.Fatalf("defaults: %+v, %v", s, err)
	}
	for range MaxAgentSchedules - 1 {
		addSchedule(t, o, chatOwner, id, weeklyInput())
	}
	if _, err := o.CreateAgentSchedule(ctx, chatOwner, testThread(t, o), weeklyInput()); !errors.Is(err, ErrConflict) {
		t.Fatalf("one too many, in another thread: %v", err)
	}
	if _, err := o.UpdateAgentSchedule(ctx, chatOwner, id, s.ID, AgentScheduleInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an empty change: %v", err)
	}
	if _, err := o.UpdateAgentSchedule(ctx, "usr_other", id, s.ID, weeklyInput()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another person's schedule: %v", err)
	}

	// Paused over its time and resumed: what it missed while off never runs.
	off, on := false, true
	if _, err := o.UpdateAgentSchedule(ctx, chatOwner, id, s.ID, AgentScheduleInput{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	dueAt(t, o, chatOwner, s, time.Now().Add(-time.Hour))
	got, err := o.UpdateAgentSchedule(ctx, chatOwner, id, s.ID, AgentScheduleInput{Enabled: &on})
	if err != nil || !got.NextRunAt.After(time.Now()) {
		t.Fatalf("resumed: %+v, %v", got, err)
	}
	// Another question keeps the time, another time moves it.
	before := got.NextRunAt
	if got, err = o.UpdateAgentSchedule(ctx, chatOwner, id, s.ID, AgentScheduleInput{Question: strp("And now?")}); err != nil || !got.NextRunAt.Equal(before) {
		t.Fatalf("new question: %+v, %v", got, err)
	}
	if got, err = o.UpdateAgentSchedule(ctx, chatOwner, id, s.ID, AgentScheduleInput{Times: &[]string{"10:30"}}); err != nil || got.NextRunAt.Equal(before) {
		t.Fatalf("new time: %+v, %v", got, err)
	}

	// An archived thread's schedule passes its time without a trace.
	archived := true
	if _, err := o.UpdateThread(ctx, chatOwner, id, ThreadPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	dueAt(t, o, chatOwner, s, time.Now().Add(-time.Second))
	o.runDueAgentSchedules(ctx)
	if got, err := o.st.GetAgentSchedule(ctx, chatOwner, id, s.ID); err != nil || got.LastRun != nil || !got.NextRunAt.After(time.Now()) {
		t.Fatalf("archived: %+v, %v", got, err)
	}
}

// TestAgentScheduleNotification: a run tells its owner alone, and holds
// neither the question, the thread's title nor the answer unless they chose
// to include it.
func TestAgentScheduleNotification(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	srv, ch := newWebhookServer(t, http.StatusOK)
	limited, limitedCh := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, nil)
	ctx := t.Context()
	project := createProject(t, st, "shop")
	o.setConfigForTest(func(c *config.Config) {
		c.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "team", URL: srv.URL, Format: config.WebhookFormatGeneric, Events: config.WebhookEventNames()},
			{Name: "shop", URL: limited.URL, Format: config.WebhookFormatGeneric, Events: config.WebhookEventNames(), Projects: []string{project}},
		}
	})
	ada, bob := twoPeople(t, o)
	for p, name := range map[Person]string{ada: "ada", bob: "bob"} {
		if _, _, err := o.SubscribePush(ctx, p, PushSubscribeInput{Endpoint: ps.srv.URL + "/push/" + name,
			Keys: newBrowserKeys(t).keys(), Events: &[]string{config.WebhookEventAgentSchedule}}); err != nil {
			t.Fatal(err)
		}
	}
	o.turns.run = func(context.Context, []turnText, func(string)) (string, *model.Usage, error) {
		return wellFormed, nil, nil
	}
	thread, err := o.CreateThread(ctx, bob.UserID, "Secret plans")
	if err != nil {
		t.Fatal(err)
	}
	s := addSchedule(t, o, bob.UserID, thread.ID, weeklyInput())
	seen, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()

	run := func() string {
		t.Helper()
		if _, err := o.RunAgentSchedule(ctx, bob.UserID, thread.ID, s.ID); err != nil {
			t.Fatal(err)
		}
		ranSchedule(t, o, bob.UserID, s)
		waitTurnSlots(t, o)
		o.runDueAgentSchedules(ctx)
		return string(waitWebhook(t, ch).body)
	}
	body := run()
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/bob"}) {
		t.Fatalf("pushed to %v", got)
	}
	var sent struct {
		Event    string
		Schedule struct{ State, Output, Text string }
	}
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Event != config.WebhookEventAgentSchedule || sent.Schedule.State != model.TurnCompleted || sent.Schedule.Text != "" {
		t.Fatalf("sent %s", body)
	}
	for _, private := range []string{scheduleQuestion, "Secret plans", "North", "Regional"} {
		if strings.Contains(body, private) {
			t.Fatalf("the notification holds %q: %s", private, body)
		}
	}
	yes, no := true, false
	if _, err := o.UpdateAgentSchedule(ctx, bob.UserID, thread.ID, s.ID, AgentScheduleInput{NotifyText: &yes}); err != nil {
		t.Fatal(err)
	}
	if body = run(); !strings.Contains(body, "North sold the most units.") || strings.Contains(body, scheduleQuestion) {
		t.Fatalf("with the answer: %s", body)
	}
	pushPaths(t, ps, 1)
	o.runDueAgentSchedules(ctx)
	assertNoWebhook(t, ch) // each run once

	if _, err := o.UpdateAgentSchedule(ctx, bob.UserID, thread.ID, s.ID, AgentScheduleInput{Notify: &no}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.RunAgentSchedule(ctx, bob.UserID, thread.ID, s.ID); err != nil {
		t.Fatal(err)
	}
	waitTurnSlots(t, o)
	o.runDueAgentSchedules(ctx)
	assertNoWebhook(t, ch)
	assertNoWebhook(t, limitedCh)
	ps.none(t)

	told := 0
	for len(seen) > 0 {
		if ev := <-seen; ev.Type == events.AgentScheduleRun {
			told++
			if ev.ThreadOwner != bob.UserID || ev.ThreadID != thread.ID || ev.Seq == 0 {
				t.Errorf("event %+v", ev)
			}
		}
	}
	if told != 2 {
		t.Errorf("%d agent_schedule.run events, want 2", told)
	}
}

// A run that could not reach Claude says which of the causes it was, as
// the thread does.
func TestScheduledTurnFailureText(t *testing.T) {
	for failure, want := range map[string]string{
		errTurnDisabled.Error():    "Claude is turned off on this server.",
		errTurnCredentials.Error(): "The Claude account the thread runs on is not signed in, or its sign-in expired.",
		errTurnIsolation.Error():   "The Agent is not available on this server.",
		errTurnLimit.Error():       "The usage limit is reached.",
		"provider_failed":          "Open the thread to see why.",
	} {
		title, line := scheduledTurnText(store.EndedScheduledTurn{State: model.TurnFailed, Failure: failure})
		if title != "A scheduled Agent run failed" || line != want {
			t.Errorf("%s: %q, %q; want %q", failure, title, line, want)
		}
	}
	for _, failure := range []string{errTurnDisabled.Error(), errTurnCredentials.Error()} {
		if _, line := scheduledTurnText(store.EndedScheduledTurn{State: model.TurnFailed, Failure: failure, AgentKind: "codex"}); !strings.HasPrefix(line, "Codex is ") {
			t.Errorf("%s on Codex: %q", failure, line)
		}
	}
	for _, skip := range []string{model.AgentSkipCodexNotChosen, model.AgentSkipCodexNotAllowed, model.AgentSkipCodexUnavailable, model.AgentSkipModelUnpriced} {
		if title, line := scheduledTurnText(store.EndedScheduledTurn{State: model.TurnFailed, Failure: skip}); title != "A scheduled Agent run was skipped" || strings.HasPrefix(line, "Open") {
			t.Errorf("%s: %q, %q", skip, title, line)
		}
	}
}
