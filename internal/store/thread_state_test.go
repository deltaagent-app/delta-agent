package store

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A thread that exists was last active at its last message, whatever changed it
// since; one without a message when it was made.
func TestThreadActivityUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "old.db")
	st := migrateSchema(t, path, 121)
	for _, q := range []string{
		`INSERT INTO agent_thread(id, title, created_at, updated_at) VALUES ('thr_old', 'Renamed', 10, 900), ('thr_new', 'Talked', 20, 40), ('thr_empty', 'Empty', 25, 800)`,
		`INSERT INTO agent_message(thread_id, seq, turn, role, client_id, content, state, created_at) VALUES
			('thr_old', 1, 1, 'user', 'a', 'Hi', 'completed', 11), ('thr_new', 1, 1, 'user', 'a', 'Hi', 'failed', 40)`,
		`INSERT INTO agent_message(thread_id, seq, turn, role, content, created_at) VALUES ('thr_old', 2, 1, 'assistant', 'Hello', 15)`,
	} {
		if _, err := st.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	list, err := st.ListThreads(ctx, model.ActorOperator, "", false)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, th := range list {
		got += fmt.Sprint(th.ID, " ", th.LastActivityAt.UnixMilli(), "; ")
	}
	if want := "thr_new 40; thr_empty 25; thr_old 15; "; got != want {
		t.Fatalf("%s, want %s", got, want)
	}
}

// How a conversation ended: only a full reply and a real failure count, until
// the person writes. What nobody typed does not answer for them.
func TestThreadFactsOfTurns(t *testing.T) {
	st, ctx := newTestStore(t), t.Context()
	const owner = model.ActorOperator
	type turn struct {
		by, state, failure string // by: "" the person, else schedule, news or again
		reply              string
	}
	for name, c := range map[string]struct {
		turns         []turn
		pending       bool
		reply, failed int64
		content       string
	}{
		"nothing":             {},
		"a reply":             {turns: []turn{{state: "completed", reply: "Which?"}}, reply: 2, content: "Which?"},
		"no question in it":   {turns: []turn{{state: "completed", reply: "Fine."}}, reply: 2},
		"the person answers":  {turns: []turn{{state: "completed", reply: "Which?"}, {state: "pending"}}, pending: true},
		"stopped":             {turns: []turn{{state: "cancelled", reply: "Whi?"}}},
		"news comes":          {turns: []turn{{state: "completed", reply: "Which?"}, {by: "news", state: "pending"}}, pending: true, reply: 2, content: "Which?"},
		"news was told":       {turns: []turn{{state: "completed", reply: "Which?"}, {by: "news", state: "completed", reply: "Done."}}, reply: 4},
		"a schedule asks":     {turns: []turn{{by: "schedule", state: "completed", reply: "Which?"}}, reply: 2, content: "Which?"},
		"failed":              {turns: []turn{{state: "failed", failure: "provider_failed"}}, failed: 1},
		"failed twice":        {turns: []turn{{state: "failed"}, {state: "failed"}}, failed: 2},
		"retried":             {turns: []turn{{state: "failed"}, {state: "completed", reply: "Fine."}}, reply: 3},
		"tries again":         {turns: []turn{{state: "failed"}, {state: "pending"}}, pending: true},
		"stopped the retry":   {turns: []turn{{state: "failed"}, {state: "cancelled"}}},
		"news failed":         {turns: []turn{{state: "completed", reply: "Which?"}, {by: "news", state: "failed"}}, reply: 2, content: "Which?", failed: 3},
		"news is done over":   {turns: []turn{{by: "again", state: "failed", failure: "interrupted"}}},
		"a run failed":        {turns: []turn{{by: "schedule", state: "failed", failure: "provider_failed"}}, failed: 1},
		"a run was skipped":   {turns: []turn{{by: "schedule", state: "failed", failure: model.AgentSkipBusy}}},
		"a skip hides no one": {turns: []turn{{state: "failed"}, {by: "schedule", state: "failed", failure: model.AgentSkipPaused}}, failed: 1},
	} {
		t.Run(name, func(t *testing.T) {
			th, err := st.CreateThread(ctx, owner, name)
			if err != nil {
				t.Fatal(err)
			}
			run := func(q string, args ...any) {
				t.Helper()
				if _, err := st.db.ExecContext(ctx, q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			seq := int64(1)
			for _, x := range c.turns {
				run(`INSERT INTO agent_message(thread_id, seq, turn, role, client_id, content, state, failure, created_at) VALUES (?, ?, ?, 'user', ?, 'x', ?, ?, ?)`,
					th.ID, seq, seq, fmt.Sprint(seq), x.state, x.failure, seq)
				switch x.by {
				case "schedule":
					run(`INSERT INTO agent_turn_schedule(thread_id, turn, schedule_id, due_at, missed) VALUES (?, ?, 'sch', 1, 0)`, th.ID, seq)
				case "news", "again":
					run(`INSERT INTO agent_turn_follow_up(thread_id, turn, again) VALUES (?, ?, ?)`, th.ID, seq, x.by == "again")
				}
				seq++
				if x.reply != "" {
					run(`INSERT INTO agent_message(thread_id, seq, turn, role, content, created_at) VALUES (?, ?, ?, 'assistant', ?, ?)`, th.ID, seq, seq-1, x.reply, seq)
					seq++
				}
			}
			all, err := st.ThreadFacts(ctx, owner, "")
			if err != nil {
				t.Fatal(err)
			}
			one, err := st.ThreadFacts(ctx, owner, th.ID)
			if err != nil || len(one) != 1 {
				t.Fatalf("%d threads, %v", len(one), err)
			}
			for _, f := range []*ThreadFacts{all[th.ID], one[th.ID]} {
				var reply, failed int64
				content := ""
				if f.Reply != nil {
					reply, content = f.Reply.Seq, f.Reply.Content
				}
				if f.Failed != nil {
					failed = f.Failed.Turn
				}
				if f.Pending != c.pending || reply != c.reply || failed != c.failed || content != c.content {
					t.Errorf("pending %v, reply %d %q, failed %d", f.Pending, reply, content, failed)
				}
			}
		})
	}
	if other, err := st.ThreadFacts(ctx, "usr_other", ""); err != nil || len(other) != 0 {
		t.Errorf("another person's: %v, %v", other, err)
	}
}

// The list stays fast with thousands of threads and tasks.
func BenchmarkThreadFacts(b *testing.B) {
	path := filepath.Join(b.TempDir(), "many.db")
	st, err := Open(path)
	if err != nil {
		b.Fatal(err)
	}
	defer st.Close()
	const n = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 2000), m(j) AS (SELECT 1 UNION ALL SELECT j+2 FROM m WHERE j < 39)`
	now := time.Now().UnixMilli()
	for _, q := range []string{
		n + ` INSERT INTO agent_thread(id, title, created_at, updated_at, active_at) SELECT 'thr_' || i, 'T', ?1, ?1, ?1 + i FROM n`,
		n + ` INSERT INTO agent_message(thread_id, seq, turn, role, client_id, content, state, created_at) SELECT 'thr_' || i, j, j, 'user', j, 'Hi', 'completed', ?1 FROM n, m`,
		n + ` INSERT INTO agent_message(thread_id, seq, turn, role, content, created_at) SELECT 'thr_' || i, j+1, j, 'assistant', printf('%.2000c', 'x') || '?', ?1 FROM n, m`,
		n + ` INSERT INTO task(id, title, prompt, repo_path, agent_kind, status, created_at, updated_at) SELECT 'tsk_' || i, 'K', 'x', '/r', 'claude', CASE i % 5 WHEN 0 THEN 'failed' ELSE 'done' END, ?1, ?1 FROM n`,
		n + ` INSERT INTO event(task_id, type, payload, created_at) SELECT 'tsk_' || i, 'task.status', '{}', ?1 FROM n, m`,
		n + ` INSERT INTO agent_action(id, thread_id, turn, idempotency_key, name, title, input_json, state, task_id, created_at, updated_at)
			SELECT 'act_' || i, 'thr_' || i, 1, i, 'start_task', 'K', '{}', 'done', 'tsk_' || i, ?1, ?1 FROM n`,
	} {
		if _, err := st.db.ExecContext(b.Context(), q, now); err != nil {
			b.Fatalf("%s: %v", q, err)
		}
	}
	for b.Loop() {
		if f, err := st.ThreadFacts(b.Context(), model.ActorOperator, ""); err != nil || len(f) != 2000 {
			b.Fatal(len(f), err)
		}
	}
}
