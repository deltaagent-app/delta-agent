package store

import (
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func testAgentSchedule(question string, next time.Time) model.AgentSchedule {
	return model.AgentSchedule{
		Question: question, Output: model.AgentScheduleReport, Weekdays: []string{"mon"}, Times: []string{"09:00"},
		Timezone: "Europe/Amsterdam", MissedRun: model.ScheduleMissedRunOnce, Enabled: true, Notify: true, NextRunAt: next,
	}
}

func testScheduleThread(t *testing.T, s *Store, owner string) string {
	t.Helper()
	th, err := s.CreateThread(t.Context(), owner, "Weekly")
	if err != nil {
		t.Fatal(err)
	}
	return th.ID
}

// An occurrence is started or skipped once: the opener, its mark and the
// schedule's next run are one transaction.
func TestScheduledTurnMovesItsScheduleOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	id := testScheduleThread(t, s, op)
	due := time.UnixMilli(1_700_000_000_000).UTC()
	next := due.Add(7 * 24 * time.Hour)
	sched, err := s.CreateAgentSchedule(ctx, op, id, testAgentSchedule("What changed?", due), 20)
	if err != nil {
		t.Fatal(err)
	}
	if sched.ThreadTitle != "Weekly" || sched.LastRun != nil || !sched.NextRunAt.Equal(due) {
		t.Fatalf("created %+v", sched)
	}
	run := ScheduledRun{ScheduleID: sched.ID, Due: due, Next: next, Was: due, Missed: 2}

	// While a turn runs, nothing is written and the occurrence stays due.
	busy, _, err := s.StartThreadTurn(ctx, op, id, "mine", "hello", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, skip := range []string{"", model.AgentSkipPaused} {
		run.Skip = skip
		if _, err := s.StartScheduledTurn(ctx, op, id, "c0"+skip, run); !errors.Is(err, ErrThreadConflict) {
			t.Fatalf("with a turn running (skip %q): %v", skip, err)
		}
	}
	if list, err := s.DueAgentSchedules(ctx, due); err != nil || len(list) != 1 || list[0].Owner != op {
		t.Fatalf("still due: %+v, %v", list, err)
	}
	if _, _, err := s.SettleThreadTurn(ctx, op, id, busy.Seq, model.TurnCompleted, "hi", "", TurnRecord{}); err != nil {
		t.Fatal(err)
	}

	run.Skip = ""
	m, err := s.StartScheduledTurn(ctx, op, id, "c1", run)
	if err != nil || m.State != model.TurnPending || m.Content != "What changed?" {
		t.Fatalf("start: %+v, %v", m, err)
	}
	if _, err := s.StartScheduledTurn(ctx, op, id, "c2", run); !errors.Is(err, ErrScheduleMoved) {
		t.Fatalf("the same occurrence again: %v, want moved", err)
	}
	if list, err := s.DueAgentSchedules(ctx, due); err != nil || len(list) != 0 {
		t.Fatalf("due after the run started: %+v, %v", list, err)
	}
	if ended, err := s.TakeEndedScheduledTurns(ctx); err != nil || len(ended) != 0 {
		t.Fatalf("a running turn is not announced: %+v, %v", ended, err)
	}

	rep := ScheduledReport{Title: "Week 46", Sections: reportSections("quoll"), Limit: 20, Revisions: 2, MaxBytes: 64 << 10}
	if changed, err := s.SettleScheduledReport(ctx, op, id, m.Seq, "Short.", TurnRecord{Run: &model.ChatRun{Kind: "codex"}}, rep); err != nil || !changed {
		t.Fatalf("settle: %v, %v", changed, err)
	}
	got, err := s.GetAgentSchedule(ctx, op, id, sched.ID)
	if err != nil || got.LastRun == nil || got.LastRun.State != model.TurnCompleted || got.LastRun.Missed != 2 ||
		got.LastRun.DueAt == nil || !got.LastRun.DueAt.Equal(due) || got.LastRun.Revision != 1 ||
		got.ReportID == "" || got.LastRun.ReportID != got.ReportID || !got.NextRunAt.Equal(next) {
		t.Fatalf("after the run: %+v (%+v), %v", got, got.LastRun, err)
	}
	if got.LastRun.Run == nil || got.LastRun.Run.Kind != "codex" {
		t.Fatalf("the run does not say who answered: %+v", got.LastRun.Run)
	}
	ended, err := s.TakeEndedScheduledTurns(ctx)
	if err != nil || len(ended) != 1 || ended[0].Answer != "Short." || !ended[0].Notify || ended[0].NotifyText || ended[0].Owner != op || ended[0].AgentKind != "codex" {
		t.Fatalf("ended: %+v, %v", ended, err)
	}
	if again, err := s.TakeEndedScheduledTurns(ctx); err != nil || len(again) != 0 {
		t.Fatalf("announced twice: %+v, %v", again, err)
	}

	// The next runs add revisions until the report is full, then a new one.
	settle := func(clientID string) model.AgentScheduleRun {
		t.Helper()
		m, err := s.StartScheduledTurn(ctx, op, id, clientID, ScheduledRun{ScheduleID: sched.ID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SettleScheduledReport(ctx, op, id, m.Seq, "Again.", TurnRecord{}, rep); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetAgentSchedule(ctx, op, id, sched.ID)
		if err != nil {
			t.Fatal(err)
		}
		return *got.LastRun
	}
	first := got.ReportID
	if r := settle("c3"); r.ReportID != first || r.Revision != 2 || r.DueAt != nil {
		t.Fatalf("second run by hand: %+v", r)
	}
	if r := settle("c4"); r.ReportID == first || r.Revision != 1 {
		t.Fatalf("after a full report: %+v", r)
	}
	marks, err := s.TurnSchedules(ctx, op, id)
	if err != nil || len(marks) != 3 {
		t.Fatalf("marks: %+v, %v", marks, err)
	}
	if other, err := s.TurnSchedules(ctx, "usr_other", id); err != nil || len(other) != 0 {
		t.Fatalf("another person's marks: %+v, %v", other, err)
	}
}

func TestAgentScheduleStopsAfterFailures(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	id := testScheduleThread(t, s, op)
	due := time.UnixMilli(1_700_000_000_000).UTC()
	sched, err := s.CreateAgentSchedule(ctx, op, id, testAgentSchedule("q", due), 20)
	if err != nil {
		t.Fatal(err)
	}
	was := due
	occurrence := func(skip string) model.AgentMessage {
		t.Helper()
		next := was.Add(time.Hour)
		m, err := s.StartScheduledTurn(ctx, op, id, was.String(), ScheduledRun{ScheduleID: sched.ID, Due: was, Was: was, Next: next, Skip: skip})
		if err != nil {
			t.Fatal(err)
		}
		was = next
		return m
	}
	state := func() *model.AgentSchedule {
		t.Helper()
		got, err := s.GetAgentSchedule(ctx, op, id, sched.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	fail := func() {
		t.Helper()
		m := occurrence("")
		if _, _, err := s.SettleThreadTurn(ctx, op, id, m.Seq, model.TurnFailed, "", "provider_failed", TurnRecord{}); err != nil {
			t.Fatal(err)
		}
	}
	fail()
	for _, skip := range []string{model.AgentSkipPaused, model.AgentSkipMissed, model.AgentSkipBusy} {
		if m := occurrence(skip); m.State != model.TurnFailed || m.Failure != skip {
			t.Fatalf("skip %s: %+v", skip, m)
		}
	}
	if got := state(); got.Failures != 1 || !got.Enabled {
		t.Fatalf("skips do not count: %+v", got)
	}
	m := occurrence("")
	if _, _, err := s.SettleThreadTurn(ctx, op, id, m.Seq, model.TurnCompleted, "fine", "", TurnRecord{}); err != nil {
		t.Fatal(err)
	}
	if got := state(); got.Failures != 0 {
		t.Fatalf("an answer clears the failures: %+v", got)
	}
	for range model.AgentScheduleMaxFailures - 1 {
		fail()
	}
	if got := state(); !got.Enabled || got.Stopped {
		t.Fatalf("one below the limit: %+v", got)
	}
	occurrence(model.AgentSkipAccount)
	if got := state(); got.Enabled || !got.Stopped {
		t.Fatalf("at the limit: %+v", got)
	}
	if list, err := s.DueAgentSchedules(ctx, was.Add(time.Hour)); err != nil || len(list) != 0 {
		t.Fatalf("a stopped schedule is due: %+v, %v", list, err)
	}
}

// Schedules die with their thread and with their owner's account, and leave
// no text on disk; another person never reaches them.
func TestDeletingThreadOrAccountRemovesSchedules(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	bob, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "bob", Role: "operator"}, PasswordHash: "x"})
	if err != nil {
		t.Fatal(err)
	}
	const (
		deleted = "wombatquestion3312"
		thread  = "bettongquestion7754"
		account = "potorooquestion9981"
		kept    = "quokkaquestion1020"
	)
	next := time.Now().Add(time.Hour)
	create := func(owner, question string) (string, string) {
		t.Helper()
		id := testScheduleThread(t, s, owner)
		sched, err := s.CreateAgentSchedule(ctx, owner, id, testAgentSchedule(question, next), 20)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.StartScheduledTurn(ctx, owner, id, "c", ScheduledRun{ScheduleID: sched.ID, Skip: model.AgentSkipPaused}); err != nil {
			t.Fatal(err)
		}
		return id, sched.ID
	}
	keptThread, keptSchedule := create(op, kept)
	extra, err := s.CreateAgentSchedule(ctx, op, keptThread, testAgentSchedule(deleted, next), 20)
	if err != nil {
		t.Fatal(err)
	}
	goneThread, _ := create(op, thread)
	bobThread, bobSchedule := create(bob.ID, account)

	if _, err := s.GetAgentSchedule(ctx, op, bobThread, bobSchedule); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another person's schedule: %v", err)
	}
	if err := s.DeleteAgentSchedule(ctx, op, keptThread, bobSchedule); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting through another thread: %v", err)
	}
	if _, err := s.CreateAgentSchedule(ctx, op, keptThread, testAgentSchedule("one more", next), 3); !errors.Is(err, ErrSchedulesFull) {
		t.Fatalf("over the limit: %v", err)
	}
	for _, word := range []string{deleted, thread, account} {
		if onDisk(t, s, word) == 0 {
			t.Fatalf("%s is not on disk: the checks below would prove nothing", word)
		}
	}
	if err := s.DeleteAgentSchedule(ctx, op, keptThread, extra.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteThread(ctx, op, goneThread); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{deleted, thread, account} {
		if n := onDisk(t, s, word); n != 0 {
			t.Errorf("%s is on disk %d times after its deletion", word, n)
		}
	}
	var schedules, marks int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM agent_schedule), (SELECT count(*) FROM agent_turn_schedule)`).
		Scan(&schedules, &marks); err != nil || schedules != 1 || marks != 1 {
		t.Fatalf("left: %d schedules, %d marks, %v", schedules, marks, err)
	}
	if list, err := s.ListAgentSchedules(ctx, op, ""); err != nil || len(list) != 1 || list[0].ID != keptSchedule {
		t.Fatalf("list: %+v, %v", list, err)
	}
}
