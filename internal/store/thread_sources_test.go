package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// sourceWeek is Monday 16 to Sunday 22 November 2026 in Amsterdam (CET):
// [16 Nov 00:00, 23 Nov 00:00).
func sourceWeek(t *testing.T) (lo, hi time.Time, at func(month time.Month, day, hour, minute, sec int) time.Time) {
	loc := amsterdam(t)
	at = func(month time.Month, day, hour, minute, sec int) time.Time {
		return time.Date(2026, month, day, hour, minute, sec, 0, loc)
	}
	return at(time.November, 16, 0, 0, 0), at(time.November, 23, 0, 0, 0), at
}

func (k *insightSeed) issueProject(project, prefix string) {
	k.t.Helper()
	k.exec(`INSERT INTO issue_project (project_id, prefix, last_number) VALUES (?, ?, 0)`, project, prefix)
}

type seedIssue struct {
	id, project, title, status, assignee string
	number                               int
	created, updated                     time.Time
	completed                            time.Time
}

func (k *insightSeed) issue(i seedIssue) {
	k.t.Helper()
	if i.updated.IsZero() {
		i.updated = i.created
	}
	if !i.completed.IsZero() && i.completed.After(i.updated) {
		i.updated = i.completed
	}
	var completed any
	if !i.completed.IsZero() {
		completed = toMillis(i.completed)
	}
	k.exec(`INSERT INTO issue (id, project_id, number, title, status, assignee, created_at, updated_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, i.id, i.project, i.number, i.title, i.status, i.assignee,
		toMillis(i.created), toMillis(i.updated), completed)
}

func (k *insightSeed) issueEvent(issueID, payload string, at time.Time) {
	k.t.Helper()
	k.exec(`INSERT INTO event (issue_id, type, payload, created_at) VALUES (?, 'issue.status', ?, ?)`,
		issueID, payload, toMillis(at))
}

// seedSourceWorld seeds Atlas (ATL) and Pulse (PUL), the projects a person
// reads, and Orbit (ORB), one they do not, each with activity in and around
// the week.
func seedSourceWorld(t *testing.T) (*insightSeed, time.Time, time.Time) {
	k := newInsightSeed(t)
	lo, hi, at := sourceWeek(t)
	nov := time.November
	k.project("prj_a", "Atlas", "/repos/atlas", false)
	k.project("prj_b", "Pulse", "/repos/pulse", false)
	k.project("prj_c", "Orbit", "/repos/orbit", false)
	k.issueProject("prj_a", "ATL")
	k.issueProject("prj_b", "PUL")
	k.issueProject("prj_c", "ORB")

	// Atlas issues.
	k.issue(seedIssue{id: "iss_a1", project: "prj_a", number: 1, title: "Opened at the first instant", status: "todo",
		created: lo})
	k.issue(seedIssue{id: "iss_a2", project: "prj_a", number: 2, title: "Opened just before, closed at the last second", status: "done",
		created: lo.Add(-time.Second), completed: hi.Add(-time.Second)})
	k.issue(seedIssue{id: "iss_a3", project: "prj_a", number: 3, title: "Closed at the end bound", status: "done",
		created: at(nov, 10, 9, 0, 0), completed: hi})
	k.issue(seedIssue{id: "iss_a4", project: "prj_a", number: 4, title: "Opened and cancelled", status: "cancelled",
		created: at(nov, 17, 9, 0, 0), completed: at(nov, 18, 9, 0, 0)})
	k.issue(seedIssue{id: "iss_a5", project: "prj_a", number: 5, title: "Moved only", status: "in_progress",
		created: at(nov, 1, 9, 0, 0), updated: at(nov, 19, 9, 0, 0), assignee: "me"})
	k.issue(seedIssue{id: "iss_a6", project: "prj_a", number: 6, title: "Untouched", status: "backlog",
		created: at(nov, 1, 9, 0, 0)})
	k.issueEvent("iss_a4", `{"from":"todo","to":"cancelled"}`, at(nov, 18, 9, 0, 0))
	k.issueEvent("iss_a5", `{"from":"todo","to":"in_progress"}`, at(nov, 19, 9, 0, 0))
	k.issueEvent("iss_a2", `{"from":"in_review","to":"done"}`, hi.Add(-time.Second))
	k.issueEvent("iss_a3", `{"from":"in_review","to":"done"}`, hi)
	// Pulse and Orbit issues.
	k.issue(seedIssue{id: "iss_b1", project: "prj_b", number: 1, title: "Pulse issue", status: "todo",
		created: at(nov, 20, 9, 0, 0)})
	k.issue(seedIssue{id: "iss_c1", project: "prj_c", number: 1, title: "Orbit secret plan", status: "done",
		created: at(nov, 18, 9, 0, 0), completed: at(nov, 19, 9, 0, 0)})
	k.issueEvent("iss_c1", `{"from":"todo","to":"done"}`, at(nov, 19, 9, 0, 0))

	// Atlas tasks.
	k.task(seedTask{id: "tsk_a1", project: "prj_a", status: "review", title: "Reviewable",
		created: at(nov, 16, 9, 0, 0), updated: at(nov, 16, 10, 0, 0)})
	k.event("tsk_a1", "", "task.status", `{"from":"running","to":"review"}`, at(nov, 16, 10, 0, 0))
	k.task(seedTask{id: "tsk_a2", project: "prj_a", status: "done", title: "Marked done",
		created: at(nov, 18, 9, 0, 0), updated: at(nov, 19, 12, 0, 1)})
	k.event("tsk_a2", "", "task.status", `{"from":"running","to":"review"}`, at(nov, 18, 11, 0, 0))
	k.event("tsk_a2", "", "task.status", `{"from":"review","to":"done"}`, at(nov, 19, 12, 0, 0))
	k.event("tsk_a2", "", "task.done", `{}`, at(nov, 19, 12, 0, 1))
	k.task(seedTask{id: "tsk_a3", project: "prj_a", status: "failed", title: "Older, failed this week",
		created: at(nov, 1, 9, 0, 0), updated: at(nov, 20, 9, 0, 0)})
	k.event("tsk_a3", "", "task.status", `{"from":"running","to":"failed"}`, at(nov, 20, 9, 0, 0))
	k.task(seedTask{id: "tsk_a4", project: "prj_a", status: "queued", title: "Created at the end bound",
		created: hi})
	k.task(seedTask{id: "tsk_a5", project: "prj_a", status: "stopped", title: "Stopped",
		created: at(nov, 21, 9, 0, 0), updated: at(nov, 21, 13, 0, 0)})
	k.event("tsk_a5", "", "task.stopped", `{}`, at(nov, 21, 13, 0, 0))
	k.task(seedTask{id: "tsk_a6", project: "prj_a", status: "running", title: "Still running",
		created: at(nov, 17, 9, 0, 0), updated: at(nov, 17, 9, 1, 0)})
	k.event("tsk_a6", "", "task.status", `{"from":"queued","to":"running"}`, at(nov, 17, 9, 1, 0))
	k.run(seedRun{id: "run_a1", task: "tsk_a1", started: at(nov, 16, 9, 1, 0), cost: 1.25, input: 1000, output: 200})
	k.run(seedRun{id: "run_a2", task: "tsk_a2", started: at(nov, 18, 9, 1, 0), cost: 0.5, input: 400, output: 100})
	k.run(seedRun{id: "run_a3", task: "tsk_a3", started: at(nov, 1, 9, 1, 0), cost: 9})
	k.exec(`INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, started_at, last_activity_at)
		VALUES ('run_a6', 'tsk_a6', 1, 'platform', 'claude', 'running', ?, ?)`,
		toMillis(at(nov, 17, 9, 1, 0)), toMillis(at(nov, 17, 9, 1, 0)))
	// Pulse: one task, one run without a reported cost.
	k.task(seedTask{id: "tsk_b1", project: "prj_b", status: "done", title: "Pulse task",
		created: at(nov, 20, 9, 0, 0), updated: at(nov, 20, 10, 0, 0)})
	k.run(seedRun{id: "run_b1", task: "tsk_b1", started: at(nov, 20, 9, 1, 0)})
	// Orbit: a task and a costly run.
	k.task(seedTask{id: "tsk_c1", project: "prj_c", status: "review", title: "Orbit secret task",
		created: at(nov, 18, 9, 0, 0), updated: at(nov, 18, 10, 0, 0)})
	k.event("tsk_c1", "", "task.status", `{"from":"running","to":"review"}`, at(nov, 18, 10, 0, 0))
	k.run(seedRun{id: "run_c1", task: "tsk_c1", started: at(nov, 18, 9, 1, 0), cost: 42})
	return k, lo, hi
}

func TestSourceIssuesCountsTheWindow(t *testing.T) {
	k, lo, hi := seedSourceWorld(t)
	ctx := context.Background()
	got, err := k.s.SourceIssues(ctx, "prj_a", lo, hi, 20)
	if err != nil {
		t.Fatal(err)
	}
	// Opened: a1 (at lo, included) and a4; a2 opened a second before lo.
	// Closed: a2 a second before hi (done), a4 (cancelled); a3 at hi is out.
	if got.Opened != 2 || got.Done != 1 || got.Cancelled != 1 {
		t.Fatalf("counts opened %d done %d cancelled %d, want 2 1 1", got.Opened, got.Done, got.Cancelled)
	}
	var ids []string
	for _, r := range got.Records {
		ids = append(ids, r.Identifier)
	}
	if want := []string{"ATL-2", "ATL-5", "ATL-4", "ATL-1"}; !slices.Equal(ids, want) || got.RecordsTotal != 4 {
		t.Fatalf("records %v (total %d), want %v", ids, got.RecordsTotal, want)
	}
	var changes []string
	for _, c := range got.Changes {
		changes = append(changes, c.Ref+":"+c.From+">"+c.To)
	}
	if want := []string{"ATL-2:in_review>done", "ATL-5:todo>in_progress", "ATL-4:todo>cancelled"}; !slices.Equal(changes, want) || got.ChangesTotal != 3 {
		t.Fatalf("changes %v (total %d), want %v", changes, got.ChangesTotal, want)
	}

	// A cap keeps the newest and still counts every record.
	capped, err := k.s.SourceIssues(ctx, "prj_a", lo, hi, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(capped.Records) != 2 || capped.RecordsTotal != 4 || len(capped.Changes) != 2 || capped.ChangesTotal != 3 {
		t.Fatalf("capped: %d/%d records, %d/%d changes", len(capped.Records), capped.RecordsTotal, len(capped.Changes), capped.ChangesTotal)
	}

	// One project never reads another's rows.
	pulse, err := k.s.SourceIssues(ctx, "prj_b", lo, hi, 20)
	if err != nil {
		t.Fatal(err)
	}
	if pulse.Opened != 1 || pulse.Done != 0 || len(pulse.Records) != 1 || pulse.Records[0].Identifier != "PUL-1" || len(pulse.Changes) != 0 {
		t.Fatalf("pulse: %+v", pulse)
	}
}

func TestSourceTasksAndSpend(t *testing.T) {
	k, lo, hi := seedSourceWorld(t)
	ctx := context.Background()
	got, err := k.s.SourceTasks(ctx, "prj_a", lo, hi, 20)
	if err != nil {
		t.Fatal(err)
	}
	// Created in the week: a1 (review), a2 (done), a5 (stopped), a6
	// (running); a3 is older and a4 was created at the end bound.
	c := got.Created
	if c.Tasks != 4 || c.Done != 1 || c.Stopped != 1 || c.Open != 2 || c.Failed != 0 {
		t.Fatalf("created %+v", c)
	}
	var changes []string
	for _, ch := range got.Changes {
		changes = append(changes, ch.RecordID+":"+ch.From+">"+ch.To)
	}
	// task.status and task.done of one change fold into one; running is
	// not a settled change.
	want := []string{"tsk_a5:>stopped", "tsk_a3:running>failed", "tsk_a2:review>done", "tsk_a2:running>review", "tsk_a1:running>review"}
	if !slices.Equal(changes, want) || got.ChangesTotal != 5 {
		t.Fatalf("changes %v (total %d), want %v", changes, got.ChangesTotal, want)
	}
	var ids []string
	for _, r := range got.Records {
		ids = append(ids, r.ID)
	}
	if want := []string{"tsk_a5", "tsk_a3", "tsk_a2", "tsk_a6", "tsk_a1"}; !slices.Equal(ids, want) || got.RecordsTotal != 5 {
		t.Fatalf("records %v (total %d), want %v", ids, got.RecordsTotal, want)
	}

	spend, active, err := k.s.SourceSpend(ctx, "prj_a", lo, hi)
	if err != nil {
		t.Fatal(err)
	}
	// a1 and a2 reported 1.75 in total; a6 is still running without a cost;
	// a3's run started before the week.
	if spend.Runs != 3 || spend.CostReportedRuns != 2 || spend.CostUSD != 1.75 || active != 1 {
		t.Fatalf("spend %+v active %d", spend, active)
	}
	if spend.Tokens.Input != 1400 || spend.Tokens.Output != 300 {
		t.Fatalf("tokens %+v", spend.Tokens)
	}
	pulse, active, err := k.s.SourceSpend(ctx, "prj_b", lo, hi)
	if err != nil || pulse.Runs != 1 || pulse.CostReportedRuns != 0 || active != 0 {
		t.Fatalf("pulse spend %+v active %d: %v", pulse, active, err)
	}
}

// The totals count in SQL: no number of other timeline rows in the window
// hides a settled change, and a project with thousands of them counts
// every one.
func TestSourceTaskChangesCountEveryChange(t *testing.T) {
	k, lo, hi := seedSourceWorld(t)
	ctx := context.Background()
	// 2500 unrelated rows, newer than every settled change of Atlas: a
	// question and its answer, over and over, on the task still running.
	k.exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 2499)
		INSERT INTO event (task_id, type, payload, created_at)
		SELECT 'tsk_a6', 'task.status', CASE i % 2 WHEN 0 THEN '{"from":"running","to":"needs_input"}'
			ELSE '{"from":"needs_input","to":"running"}' END, ? + i * 1000 FROM n`,
		toMillis(hi.Add(-24*time.Hour)))
	// A change whose task.status row falls before the window and its
	// task.done row inside it is counted once, inside.
	k.event("tsk_a1", "", "task.status", `{"from":"review","to":"done"}`, lo.Add(-time.Second))
	k.event("tsk_a1", "", "task.done", `{}`, lo.Add(time.Second))
	got, err := k.s.SourceTasks(ctx, "prj_a", lo, hi, 20)
	if err != nil {
		t.Fatal(err)
	}
	var changes []string
	for _, ch := range got.Changes {
		changes = append(changes, ch.RecordID+":"+ch.From+">"+ch.To)
	}
	want := []string{"tsk_a5:>stopped", "tsk_a3:running>failed", "tsk_a2:review>done", "tsk_a2:running>review", "tsk_a1:running>review", "tsk_a1:>done"}
	if !slices.Equal(changes, want) || got.ChangesTotal != 6 {
		t.Fatalf("changes %v (total %d), want %v", changes, got.ChangesTotal, want)
	}

	// Pulse settles 2400 times in the week, each change written as
	// task.status plus task.done a second later: 2400 changes, not 4800.
	k.exec(`WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 2399)
		INSERT INTO event (task_id, type, payload, created_at)
		SELECT 'tsk_b1', 'task.status', '{"from":"review","to":"done"}', ? + i * 60000 FROM n
		UNION ALL SELECT 'tsk_b1', 'task.done', '{}', ? + i * 60000 + 1000 FROM n`,
		toMillis(lo), toMillis(lo))
	pulse, err := k.s.SourceTasks(ctx, "prj_b", lo, hi, 20)
	if err != nil {
		t.Fatal(err)
	}
	if pulse.ChangesTotal != 2400 || len(pulse.Changes) != 20 || pulse.Changes[0].From != "review" {
		t.Fatalf("pulse %d changes, %d shown, newest %+v", pulse.ChangesTotal, len(pulse.Changes), pulse.Changes[0])
	}
}

func TestSourceWindowAcrossDST(t *testing.T) {
	// The night of Sunday 25 October 2026 has 25 hours in Amsterdam: a run at
	// 23:30 local on the Sunday is in the Sunday window, not in the Monday's.
	k := newInsightSeed(t)
	loc := amsterdam(t)
	k.project("prj_a", "Atlas", "/repos/atlas", false)
	sunday := time.Date(2026, time.October, 25, 0, 0, 0, 0, loc)
	monday := time.Date(2026, time.October, 26, 0, 0, 0, 0, loc)
	if got := monday.Sub(sunday); got != 25*time.Hour {
		t.Fatalf("Sunday lasts %v", got)
	}
	k.task(seedTask{id: "tsk_1", project: "prj_a", status: "done", created: sunday.Add(24*time.Hour + 30*time.Minute)})
	k.run(seedRun{id: "run_1", task: "tsk_1", started: sunday.Add(24*time.Hour + 30*time.Minute), cost: 2})
	ctx := context.Background()
	in, _, err := k.s.SourceSpend(ctx, "prj_a", sunday, monday)
	if err != nil || in.Runs != 1 {
		t.Fatalf("Sunday: %+v %v", in, err)
	}
	out, _, err := k.s.SourceSpend(ctx, "prj_a", monday, monday.AddDate(0, 0, 1))
	if err != nil || out.Runs != 0 {
		t.Fatalf("Monday: %+v %v", out, err)
	}
}

func TestThreadSourcesSelectionAndRecords(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const owner = model.ActorOperator
	th, err := s.CreateThread(ctx, owner, "Week")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.ThreadSources(ctx, owner, th.ID); err != nil || got != nil {
		t.Fatalf("no selection: %+v %v", got, err)
	}
	sel := &model.ThreadSources{Projects: []string{"prj_a", "prj_b"},
		Range: model.SourceRange{Preset: model.SourceThisWeek, Timezone: "Europe/Amsterdam"}}
	if _, changed, err := s.SetThreadSources(ctx, owner, th.ID, sel); err != nil || !changed {
		t.Fatalf("set: %v %v", changed, err)
	}
	if _, changed, err := s.SetThreadSources(ctx, owner, th.ID, sel); err != nil || changed {
		t.Fatalf("same again changed %v: %v", changed, err)
	}
	if got, err := s.ThreadSources(ctx, owner, th.ID); err != nil || !slices.Equal(got.Projects, sel.Projects) || got.Range != sel.Range {
		t.Fatalf("read back %+v %v", got, err)
	}
	// Another owner neither reads nor writes it.
	if _, err := s.ThreadSources(ctx, "usr_other", th.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner read: %v", err)
	}
	if _, _, err := s.SetThreadSources(ctx, "usr_other", th.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner write: %v", err)
	}

	m, _, err := s.StartThreadTurn(ctx, owner, th.ID, "c1", "What changed?", 0)
	if err != nil {
		t.Fatal(err)
	}
	rec := &model.TurnSources{Projects: []model.TurnSourceProject{{ID: "prj_a", Cites: map[string]string{"ATL-1": "iss_a1"}}}, Bytes: 120}
	if err := s.RecordTurnSources(ctx, th.ID, m.Seq, rec); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnSources(ctx, th.ID, m.Seq+7, rec); err != nil {
		t.Fatal(err) // no opener: nothing recorded
	}
	turns, err := s.TurnSources(ctx, owner, th.ID)
	if err != nil || len(turns) != 1 || turns[m.Seq] == nil || turns[m.Seq].Projects[0].Cites["ATL-1"] != "iss_a1" {
		t.Fatalf("turns %+v %v", turns, err)
	}
	if other, err := s.TurnSources(ctx, "usr_other", th.ID); err != nil || len(other) != 0 {
		t.Fatalf("other owner turns %+v %v", other, err)
	}

	// Clearing removes the selection; the records stay with their turns.
	if _, changed, err := s.SetThreadSources(ctx, owner, th.ID, nil); err != nil || !changed {
		t.Fatalf("clear: %v %v", changed, err)
	}
	if got, err := s.ThreadSources(ctx, owner, th.ID); err != nil || got != nil {
		t.Fatalf("cleared: %+v %v", got, err)
	}
	// Deleting the thread deletes both.
	if err := s.DeleteThread(ctx, owner, th.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM agent_turn_source) + (SELECT COUNT(*) FROM agent_thread_source)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("left %d rows: %v", n, err)
	}
}
