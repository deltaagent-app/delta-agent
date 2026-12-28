package store

import (
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The checks of an action are news once all of them are finished, until that is
// recorded. Checks that no action ran never are.
func TestUnheardChecks(t *testing.T) {
	st, ctx := newTestStore(t), t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO agent_thread(id, title, created_at, updated_at) VALUES ('thr_1', 'Week', 1, 1)`)
	exec(`INSERT INTO task(id, title, prompt, repo_path, agent_kind, status, created_at, updated_at) VALUES ('tsk_1', 'A', 'x', '/r', 'claude', 'review', 1, 1)`)
	exec(`INSERT INTO agent_action(id, thread_id, turn, idempotency_key, name, title, input_json, state, task_id, created_at, updated_at)
		VALUES ('act_1', 'thr_1', 1, 'k', 'run_checks', 'A', '{}', 'done', 'tsk_1', 1, 1)`)
	rows, err := st.QueueCheckRuns(ctx, []model.CheckRun{
		{TaskID: "tsk_1", CheckID: "chk_a", Name: "a", Command: "true", ActionID: "act_1"},
		{TaskID: "tsk_1", CheckID: "chk_b", Name: "b", Command: "true", ActionID: "act_1"},
		{TaskID: "tsk_1", CheckID: "chk_c", Name: "c", Command: "true"},
	})
	if err != nil {
		t.Fatal(err)
	}
	unheard := func(want int, ids ...string) []FinishedAgentChecks {
		t.Helper()
		got, err := st.UnheardChecks(ctx, ids...)
		if err != nil || len(got) != want {
			t.Fatalf("%+v, %v; want %d", got, err, want)
		}
		return got
	}
	finish := func(r model.CheckRun, status model.CheckRunStatus) {
		t.Helper()
		exec(`UPDATE check_run SET status = ?, finished_at = ? WHERE id = ?`, status, time.Now().UnixMilli(), r.ID)
	}
	unheard(0)
	finish(rows[0], model.CheckPassed)
	finish(rows[2], model.CheckPassed)
	unheard(0)
	finish(rows[1], model.CheckTimeout)
	for _, ids := range [][]string{nil, {"tsk_1"}, {"tsk_0", "tsk_1"}} {
		if c := unheard(1, ids...)[0]; c.TaskID != "tsk_1" || c.Action != "act_1" || c.Thread != "thr_1" || c.Owner != model.ActorOperator || c.At.IsZero() {
			t.Fatalf("%+v", c)
		}
	}
	unheard(0, "tsk_other")
	if runs, err := st.ActionCheckRuns(ctx, "act_1"); err != nil || len(runs) != 2 || runs[0].Name != "a" || runs[1].Status != model.CheckTimeout {
		t.Fatalf("%+v, %v", runs, err)
	}
	if runs, err := st.ActionCheckRuns(ctx, ""); err != nil || len(runs) != 0 {
		t.Fatalf("of no action: %+v, %v", runs, err)
	}
}
