package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// addAction has a turn of a new question change something, waiting when
// approval says why.
func addAction(t *testing.T, s *Store, owner, thread, key string, a model.AgentAction) model.AgentAction {
	t.Helper()
	turn, _, err := s.StartThreadTurn(t.Context(), owner, thread, "turn-"+key, "Why "+key, 0)
	if err != nil {
		t.Fatal(err)
	}
	a.Turn = turn.Seq
	if a.Input == nil {
		a.Input = []byte(`{}`)
	}
	out, added, err := s.AddAgentAction(t.Context(), owner, thread, key, a)
	if err != nil || !added {
		t.Fatalf("add %s: %v, %v", key, added, err)
	}
	if _, _, err := s.SettleThreadTurn(t.Context(), owner, thread, turn.Seq, model.TurnCompleted, "Done", "", TurnRecord{}); err != nil {
		t.Fatal(err)
	}
	return out
}

func finishAction(t *testing.T, s *Store, owner, thread, id, target string) {
	t.Helper()
	if _, err := s.MoveAgentAction(t.Context(), owner, thread, id, model.ActionRunning, model.ActionDone, target, ""); err != nil {
		t.Fatal(err)
	}
}

// Limits and a pause belong to a person and an agent: everyone who uses a
// shared one has their own, and so has the built-in Agent.
func TestAgentLimitsArePersonal(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ada, bob := shareUser(t, s, "ada"), shareUser(t, s, "bob")
	a := sharedAgent(t, s, ada, "A", "one")
	mine, theirs := model.AgentLimits{TasksPerDay: new(4), SpendPerDayCents: new(int64(0))}, model.AgentLimits{KeptFreePercent: new(30), TurnsUnlimited: true}
	if _, err := s.UpdateThreadAgent(ctx, ada, a.ID, ThreadAgentPatch{Limits: &mine}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetThreadAgentChoice(ctx, bob, a.ID, nil, &theirs, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateBuiltinAgent(ctx, bob, BuiltinAgentPatch{Limits: &model.AgentLimits{TurnsPerDay: new(0)}}); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseAgent(ctx, bob, a.ID, true); err != nil {
		t.Fatal(err)
	}
	look := func(person string) (model.AgentLimitValues, bool) {
		t.Helper()
		got, err := s.AnyThreadAgent(ctx, person, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Limits.On(model.AutonomyManage), got.Paused
	}
	def := model.DefaultAgentLimits(model.AutonomyManage)
	want := def
	want.TasksPerDay, want.SpendPerDayCents = 4, 0
	if got, paused := look(ada); got != want || paused {
		t.Errorf("the owner's %+v, paused %v", got, paused)
	}
	want = def
	want.KeptFreePercent, want.TurnsUnlimited = 30, true
	if got, paused := look(bob); got != want || !paused {
		t.Errorf("the member's %+v, paused %v", got, paused)
	}
	if got, paused := look(model.ActorOperator); got != def || paused {
		t.Errorf("somebody else's %+v, paused %v", got, paused)
	}
	if b, err := s.BuiltinAgent(ctx, bob); err != nil || b.Limits.On(b.Autonomy).TurnsPerDay != 0 || b.Paused {
		t.Errorf("the built-in one %+v, %v", b, err)
	}

	// A pause holds in every thread with the agent and nowhere else, keeps the
	// limits, and ends as asked.
	held, builtin, others := threadWith(t, s, bob, "Bob's", a.ID), threadWith(t, s, bob, "Plain", ""), threadWith(t, s, ada, "Ada's", a.ID)
	for _, c := range []struct {
		person, thread string
		want           bool
	}{{bob, held.ID, true}, {bob, builtin.ID, false}, {ada, others.ID, false}, {ada, held.ID, false}} {
		if got, err := s.ThreadAgentPaused(ctx, c.person, c.thread); err != nil || got != c.want {
			t.Errorf("%s in %s: paused %v, %v", c.person, c.thread, got, err)
		}
	}
	turn, _, err := s.StartThreadTurn(ctx, bob, held.ID, "c1", "Change it", 0)
	if err != nil {
		t.Fatal(err)
	}
	change := model.AgentAction{Turn: turn.Seq, Name: "create_issue", Title: "Late", Input: []byte(`{}`)}
	if _, _, err := s.AddAgentAction(ctx, bob, held.ID, "k", change); !errors.Is(err, ErrAgentPaused) {
		t.Fatalf("a change while paused: %v", err)
	}
	if acts, err := s.AgentActions(ctx, bob, held.ID); err != nil || len(acts) != 0 {
		t.Fatalf("it left %+v, %v", acts, err)
	}
	if err := s.PauseAgent(ctx, bob, a.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, paused := look(bob); got.KeptFreePercent != 30 || !got.TurnsUnlimited || paused {
		t.Errorf("resumed: %+v, paused %v", got, paused)
	}
	if _, added, err := s.AddAgentAction(ctx, bob, held.ID, "k", change); err != nil || !added {
		t.Fatalf("resumed: %v, %v", added, err)
	}
}

// Deleting an agent takes everyone's limits for it along, and a thread that
// outlives it is not taken for one of the built-in Agent.
func TestAgentLimitsGoWithTheAgent(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ada, bob := shareUser(t, s, "ada"), shareUser(t, s, "bob")
	a := sharedAgent(t, s, ada, "A", "one")
	th := threadWith(t, s, bob, "Bob's", a.ID)
	for _, p := range []struct{ person, agent string }{{ada, a.ID}, {bob, a.ID}, {bob, ""}} {
		if err := s.PauseAgent(ctx, p.person, p.agent, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.DeleteThreadAgent(ctx, ada, a.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM agent_limit`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("%d rows left, %v", left, err)
	}
	if paused, err := s.ThreadAgentPaused(ctx, bob, th.ID); err != nil || paused {
		t.Fatalf("a thread of a deleted agent: paused %v, %v", paused, err)
	}
	if rows, err := s.AgentActivity(ctx, bob, "", ActivityFilter{Limit: 5}); err != nil || len(rows) != 0 {
		t.Fatalf("the built-in Agent's log %+v, %v", rows, err)
	}
}

// Numbers people chose before 0117 stay theirs, but for one that never had an
// effect. Everything else starts on the defaults.
func TestAgentLimitsUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "limits.db")
	st := migrateSchema(t, path, 114)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO app_user(id, username, role, created_at, updated_at) VALUES ('usr_b', 'bob', 'operator', 1, 1)`)
	agent := func(id, level string, tasks int) {
		exec(`INSERT INTO thread_agent(id, name, autonomy, tasks_before_asking, shared, created_at, updated_at) VALUES (?, ?, ?, ?, 1, 1, 1)`, id, id, level, tasks)
	}
	agent("tag_five", "manage", 5)
	agent("tag_three", "manage", 3)
	agent("tag_auto", "autopilot", 0)
	exec(`INSERT INTO thread_agent_choice(agent_id, user_id, autonomy, tasks_before_asking, instructions_version, updated_at) VALUES ('tag_five', 'usr_b', NULL, 0, 1, 1)`)
	exec(`INSERT INTO agent_builtin(owner_user_id, autonomy, tasks_before_asking, updated_at) VALUES (NULL, 'ask', 8, 1)`)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	number := func(person, id string) *int {
		t.Helper()
		a, err := st.AnyThreadAgent(ctx, person, id)
		if err != nil {
			t.Fatal(err)
		}
		if a.Paused || a.Limits.TasksPerDay != nil {
			t.Errorf("%s: %+v, paused %v", id, a.Limits, a.Paused)
		}
		return a.Limits.TasksBeforeAsking
	}
	for _, c := range []struct {
		person, agent string
		want          *int
	}{
		{model.ActorOperator, "tag_five", new(5)}, {"usr_b", "tag_five", new(0)}, {model.ActorOperator, "tag_three", nil}, {model.ActorOperator, "tag_auto", nil},
	} {
		if got := number(c.person, c.agent); (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s for %s: %v", c.agent, c.person, got)
		}
	}
	if b, err := st.BuiltinAgent(ctx, model.ActorOperator); err != nil || b.Limits.TasksBeforeAsking == nil || *b.Limits.TasksBeforeAsking != 8 {
		t.Errorf("the built-in one %+v, %v", b, err)
	}
}

// A day of an agent is what it set to work and what that cost, for one person
// and over all their threads with it.
func TestAgentDay(t *testing.T) {
	k := newInsightSeed(t)
	s, ctx := k.s, t.Context()
	ada := shareUser(t, s, "ada")
	a := sharedAgent(t, s, ada, "A", "one")
	one, two := threadWith(t, s, ada, "One", a.ID), threadWith(t, s, ada, "Two", a.ID)
	from := time.Now().UTC().Truncate(24 * time.Hour)
	to := from.Add(24 * time.Hour)
	start := func(thread, name, task string) {
		t.Helper()
		act := addAction(t, s, ada, thread, name+task, model.AgentAction{Name: name, Title: task, TaskID: task})
		finishAction(t, s, ada, thread, act.ID, "")
	}
	now := time.Now()
	k.task(seedTask{id: "tsk_1", created: from.Add(-48 * time.Hour), status: "done"})
	k.task(seedTask{id: "tsk_2", created: now, status: "review"})
	k.task(seedTask{id: "tsk_other", created: now, status: "review"})
	k.exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at, created_by_task_id)
		VALUES ('tsk_sub', 't', 'b', '/repo', 'claude', 'done', 1, 1, 'tsk_2')`)
	// What a task cost before the agent had anything to do with it is not its.
	k.run(seedRun{id: "r0", task: "tsk_1", started: from.Add(-time.Hour), cost: 100})
	start(one.ID, "retry_task", "tsk_1")
	start(two.ID, "start_issue", "tsk_2")
	addAction(t, s, ada, two.ID, "waits", model.AgentAction{Name: "start_task", Title: "Later", TaskID: "tsk_later", Approval: model.ApprovalAskFirst})
	later := time.Now().Add(time.Second)
	k.run(seedRun{id: "r1", task: "tsk_1", attempt: 2, resumed: true, started: later, cost: 101})
	k.run(seedRun{id: "r2", task: "tsk_2", started: later, cost: 2})
	k.run(seedRun{id: "r3", task: "tsk_sub", started: later, cost: 4})
	k.run(seedRun{id: "r4", task: "tsk_other", started: later, cost: 8})
	k.run(seedRun{id: "r5", task: "tsk_2", attempt: 2, started: to.Add(time.Hour), cost: 16})

	for _, c := range []struct {
		name, person, agent string
		from                time.Time
		started             int
		spent               float64
	}{
		{"today", ada, a.ID, from, 2, 7},
		{"tomorrow", ada, a.ID, to, 0, 16},
		{"yesterday", ada, a.ID, from.Add(-24 * time.Hour), 0, 0},
		{"the built-in one", ada, "", from, 0, 0},
		{"somebody else", model.ActorOperator, a.ID, from, 0, 0},
	} {
		started, spent, err := s.AgentDay(ctx, c.person, c.agent, c.from, c.from.Add(24*time.Hour))
		if err != nil || started != c.started || spent != c.spent {
			t.Errorf("%s: %d started, %v spent, %v; want %d and %v", c.name, started, spent, err, c.started, c.spent)
		}
	}
}

// The log reads the actions of a person's threads with an agent, newest
// first, a page at a time, and goes with them.
func TestAgentActivityPages(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	ada, bob := shareUser(t, s, "ada"), shareUser(t, s, "bob")
	a := sharedAgent(t, s, ada, "A", "one")
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	one, two, theirs := threadWith(t, s, ada, "One", a.ID), threadWith(t, s, ada, "Two", a.ID), threadWith(t, s, bob, "Bob's", a.ID)
	for i, th := range []string{one.ID, two.ID, one.ID, two.ID, one.ID} {
		in := project.ID
		if i%2 == 1 {
			in = "prj_gone"
		}
		addAction(t, s, ada, th, string(rune('a'+i)), model.AgentAction{Name: "comment_issue", Title: string(rune('A' + i)), ProjectID: in})
	}
	// Actions of one millisecond sort by their random id: space these out.
	if _, err := s.db.ExecContext(ctx, `UPDATE agent_action SET created_at = created_at + 10 * (unicode(title) - 65)`); err != nil {
		t.Fatal(err)
	}
	addAction(t, s, bob, theirs.ID, "z", model.AgentAction{Name: "comment_issue", Title: "Bob's", ProjectID: project.ID})
	list := func(person, agent string, f ActivityFilter) (titles []string, last ActivityRow) {
		t.Helper()
		rows, err := s.AgentActivity(ctx, person, agent, f)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			titles, last = append(titles, r.Title), r
		}
		return titles, last
	}
	first, last := list(ada, a.ID, ActivityFilter{Limit: 2})
	rest, _ := list(ada, a.ID, ActivityFilter{Limit: 9, Before: last.CreatedAt, BeforeID: last.ID})
	if all := append(first, rest...); !slices.Equal(slices.Sorted(slices.Values(all)), []string{"A", "B", "C", "D", "E"}) || first[0] != "E" {
		t.Errorf("pages %v and %v", first, rest)
	}
	if last.ThreadID != two.ID || last.Asked != "Why d" || last.Scheduled {
		t.Errorf("the row %+v", last)
	}
	if got, _ := list(ada, a.ID, ActivityFilter{Limit: 9, Project: project.ID}); !slices.Equal(got, []string{"E", "C", "A"}) {
		t.Errorf("one project: %v", got)
	}
	if got, _ := list(bob, a.ID, ActivityFilter{Limit: 9}); !slices.Equal(got, []string{"Bob's"}) {
		t.Errorf("another person: %v", got)
	}
	if got, err := s.AgentActivityProjects(ctx, ada, a.ID); err != nil || !slices.Equal(got, []string{project.ID}) {
		t.Errorf("projects %v, %v", got, err)
	}
	if err := s.DeleteThread(ctx, ada, one.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := list(ada, a.ID, ActivityFilter{Limit: 9}); !slices.Equal(got, []string{"D", "B"}) {
		t.Errorf("after a thread went: %v", got)
	}
}

// Putting back writes the issue, its events and the mark together, once.
func TestUndoAgentActionIsWhole(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	iss, _, err := s.CreateIssue(ctx, model.Issue{ProjectID: project.ID, Title: "Before", Status: model.IssueBacklog, Source: model.IssueSourceHuman}, "ATL")
	if err != nil {
		t.Fatal(err)
	}
	th := threadWith(t, s, op, "Plans", "")
	act := addAction(t, s, op, th.ID, "k", model.AgentAction{Name: "update_issue", Title: iss.Identifier, ProjectID: project.ID, TargetID: iss.ID})
	next := *iss
	next.Title = "After"
	if err := s.MakeIssueChange(ctx, op, th.ID, act.ID, IssueChange{Issues: []model.Issue{next}, Was: 1, Events: []model.TimelineEvent{
		{IssueID: iss.ID, Type: "issue.other", CreatedAt: time.Now()},
		{IssueID: iss.ID, Type: "issue.updated", CreatedAt: time.Now(), Payload: map[string]any{"was": map[string]any{"title": "Before"}}},
	}}); err != nil {
		t.Fatal(err)
	}
	made, err := s.GetAgentAction(ctx, op, th.ID, act.ID)
	if err != nil {
		t.Fatal(err)
	}
	if e, err := s.IssueEvent(ctx, iss.ID, made.EventID); err != nil || e.Type != "issue.updated" {
		t.Fatalf("the event kept is %+v, %v", e, err)
	}
	if _, err := s.IssueEvent(ctx, "iss_other", made.EventID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the event of another issue: %v", err)
	}
	gone := *iss
	gone.ID = "iss_none"
	if _, err := s.UndoAgentAction(ctx, op, th.ID, act.ID, gone, nil); err == nil {
		t.Fatal("an issue that is gone was put back")
	}
	if a, err := s.GetAgentAction(ctx, op, th.ID, act.ID); err != nil || a.UndoneAt != nil {
		t.Fatalf("half an undo stayed: %+v, %v", a, err)
	}
	if _, err := s.UndoAgentAction(ctx, "usr_other", th.ID, act.ID, *iss, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("someone else's thread: %v", err)
	}
	undone, err := s.UndoAgentAction(ctx, op, th.ID, act.ID, *iss, nil)
	if err != nil || undone.UndoneAt == nil || undone.State != model.ActionDone {
		t.Fatalf("undone %+v, %v", undone, err)
	}
	if got, err := s.GetIssue(ctx, iss.ID); err != nil || got.Title != "Before" {
		t.Fatalf("the issue %+v, %v", got, err)
	}
	if _, err := s.UndoAgentAction(ctx, op, th.ID, act.ID, next, nil); !errors.Is(err, ErrActionState) {
		t.Fatalf("a second time: %v", err)
	}
}
