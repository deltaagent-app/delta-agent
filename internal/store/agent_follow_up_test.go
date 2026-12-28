package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The upgrade makes no news of what came to rest before it: an old review of a
// task that an agent started is known, and a question that is open is told.
func TestFollowUpUpgradeIsQuiet(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "old.db")
	st := migrateSchema(t, path, 114)
	for _, q := range []string{
		`INSERT INTO agent_thread(id, title, created_at, updated_at) VALUES ('thr_1', 'Week', 1, 1)`,
		`INSERT INTO task(id, title, prompt, repo_path, agent_kind, status, created_at, updated_at) VALUES
			('tsk_review', 'A', 'x', '/r', 'claude', 'review', 1, 1), ('tsk_failed', 'B', 'x', '/r', 'claude', 'failed', 1, 1),
			('tsk_asks', 'C', 'x', '/r', 'claude', 'needs_input', 1, 1), ('tsk_runs', 'D', 'x', '/r', 'claude', 'running', 1, 1)`,
		`INSERT INTO event(id, task_id, type, payload, created_at) VALUES (7, 'tsk_review', 'task.status', '{}', 1), (9, 'tsk_review', 'task.note', '{}', 1)`,
		`INSERT INTO agent_action(id, thread_id, turn, idempotency_key, name, title, input_json, state, task_id, created_at, updated_at)
			SELECT 'act_' || id, 'thr_1', 1, id, 'start_task', title, '{}', 'done', id, 1, 1 FROM task`,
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

	resting, err := st.RestingTasks(ctx)
	if err != nil || len(resting) != 3 {
		t.Fatalf("resting %+v, %v", resting, err)
	}
	for _, r := range resting {
		event := map[string]string{"tsk_review": "review:7", "tsk_failed": "failed", "tsk_asks": "question:0:f00d"}[r.TaskID]
		known, err := st.HasFollowUp(ctx, r.TaskID, r.RunID, event)
		if err != nil || known != (r.TaskID != "tsk_asks") || r.Thread != "thr_1" || r.Owner != model.ActorOperator {
			t.Errorf("%+v is known: %v, %v", r, known, err)
		}
	}
	if some, err := st.RestingTasks(ctx, "tsk_asks", "tsk_runs", "tsk_none"); err != nil || len(some) != 1 || some[0].TaskID != "tsk_asks" {
		t.Errorf("by id %+v, %v", some, err)
	}
	if waiting, err := st.PendingFollowUps(ctx); err != nil || len(waiting) != 0 {
		t.Errorf("waiting %+v, %v", waiting, err)
	}
}

// News is known once, told by one turn, and told again when that turn is cut
// off, but not without end.
func TestFollowUpIsToldOnce(t *testing.T) {
	st, ctx := newTestStore(t), t.Context()
	const owner = model.ActorOperator
	th, err := st.CreateThread(ctx, owner, "Week")
	if err != nil {
		t.Fatal(err)
	}
	news := model.AgentFollowUp{TaskID: "tsk_1", RunID: "run_1", Event: "failed", ThreadID: th.ID, ActionID: "act_1", State: model.FollowUpPending}
	for i := range 2 {
		if added, err := st.AddFollowUp(ctx, news); err != nil || added != (i == 0) {
			t.Fatalf("added %v, %v", added, err)
		}
	}
	gone := news
	gone.TaskID, gone.ThreadID = "tsk_2", "thr_none"
	if added, err := st.AddFollowUp(ctx, gone); err != nil || added {
		t.Fatalf("for a deleted thread: %v, %v", added, err)
	}
	for try := 1; try <= maxFollowUpTries; try++ {
		m, err := st.StartFollowUpTurn(ctx, owner, th.ID, "c"+string(rune('0'+try)), "News.", []model.AgentFollowUp{news})
		if err != nil {
			t.Fatalf("turn %d: %v", try, err)
		}
		if _, err := st.StartFollowUpTurn(ctx, owner, th.ID, "twice", "News.", []model.AgentFollowUp{news}); !errors.Is(err, ErrThreadConflict) {
			t.Fatalf("told twice: %v", err)
		}
		if _, _, err := st.SettleThreadTurn(ctx, owner, th.ID, m.Seq, model.TurnFailed, "", "interrupted", TurnRecord{Again: true}); err != nil {
			t.Fatal(err)
		}
		waiting, err := st.PendingFollowUps(ctx)
		if want := try < maxFollowUpTries; err != nil || (len(waiting) == 1) != want || want && waiting[0].Tries != try {
			t.Fatalf("after turn %d: %+v, %v", try, waiting, err)
		}
	}
	// The last one stands, and counts; those done over do not.
	if n, err := st.CountFollowUps(ctx, owner, th.ID, "", time.Now().Add(-time.Hour)); err != nil || n.InRow != 1 || n.Day != 1 {
		t.Errorf("counted %+v, %v", n, err)
	}
	if ended, err := st.TakeEndedFollowUps(ctx, ""); err != nil || len(ended) != maxFollowUpTries {
		t.Errorf("ended %+v, %v", ended, err)
	}
	if ended, err := st.TakeEndedFollowUps(ctx, ""); err != nil || len(ended) != 0 {
		t.Errorf("announced twice: %+v, %v", ended, err)
	}
}

// News of a usage limit has a name of its own once it is told, and stays the
// same news: it is not recorded again, and an interrupted turn tells it again.
func TestFollowUpOfALimit(t *testing.T) {
	st, ctx := newTestStore(t), t.Context()
	const owner = model.ActorOperator
	th, err := st.CreateThread(ctx, owner, "Week")
	if err != nil {
		t.Fatal(err)
	}
	news := model.AgentFollowUp{TaskID: "tsk_1", RunID: "run_1", Event: "review:7", ThreadID: th.ID, ActionID: "act_1", State: model.FollowUpPending}
	if _, err := st.AddFollowUp(ctx, news); err != nil {
		t.Fatal(err)
	}
	news.Limited = true
	for _, client := range []string{"c1", "c2"} {
		m, err := st.StartFollowUpTurn(ctx, owner, th.ID, client, "News.", []model.AgentFollowUp{news})
		if err != nil {
			t.Fatal(err)
		}
		if known, err := st.HasFollowUp(ctx, "tsk_1", "run_1", "review:7"); err != nil || !known {
			t.Fatalf("known %v, %v", known, err)
		}
		if _, _, err := st.SettleThreadTurn(ctx, owner, th.ID, m.Seq, model.TurnFailed, "", "interrupted", TurnRecord{Again: true}); err != nil {
			t.Fatal(err)
		}
		waiting, err := st.PendingFollowUps(ctx)
		if err != nil || len(waiting) != 1 || waiting[0].Kind() != model.FollowUpLimit || waiting[0].Event != "limit:review:7" {
			t.Fatalf("waiting %+v, %v", waiting, err)
		}
		news = waiting[0].AgentFollowUp
		news.Limited = true
	}
	if known, err := st.HasFollowUp(ctx, "tsk_1", "run_1", "review:9"); err != nil || known {
		t.Errorf("the next review is known: %v, %v", known, err)
	}
}
