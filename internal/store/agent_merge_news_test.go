package store

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Merges from before the upgrade are known; what is watched, and which merge a
// thread has not heard of, follow from what is on record.
func TestMergesForThreads(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "old.db")
	st := migrateSchema(t, path, 127)
	now := time.Now()
	run := func(q string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	add := func(id, status, url, merged string, at time.Time) {
		t.Helper()
		run(`INSERT INTO task(id, title, prompt, repo_path, agent_kind, status, created_at, updated_at) VALUES (?, 'A', 'x', '/r', 'claude', ?, ?, ?)`,
			id, status, at.UnixMilli(), at.UnixMilli())
		run(`INSERT INTO run(id, task_id, attempt, herdr_session, agent_name, agent_kind, status, started_at, last_activity_at, pr_url)
			VALUES ('run_' || ?1, ?1, 1, 's', 'a', 'claude', 'review', ?2, ?2, nullif(?3, ''))`,
			id, at.UnixMilli(), url)
		run(`INSERT INTO agent_action(id, thread_id, turn, idempotency_key, name, title, input_json, state, task_id, created_at, updated_at)
			VALUES ('act_' || ?1, 'thr_1', 1, ?1, 'start_task', 'A', '{}', 'done', ?1, 1, 1)`, id)
		if merged != "" {
			run(`UPDATE task SET merge_follow = json_object('merge', json_object('url', ?, 'provider', 'gitlab', 'number', 1, 'branch', 'b',
				'target', 'main', 'commit', 'c', 'merged_at', ?)) WHERE id = ?`, merged, at.UTC().Format(time.RFC3339), id)
		}
	}
	run(`INSERT INTO agent_thread(id, title, created_at, updated_at) VALUES ('thr_1', 'Week', 1, 1)`)
	day := now.Add(-24 * time.Hour)
	add("tsk_old", "review", "https://h/1", "https://h/1", day)
	run(`INSERT INTO agent_builtin(owner_user_id, autonomy, push_branches, updated_at) VALUES (NULL, 'manage', 1, 1)`)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if b, err := st.BuiltinAgent(ctx, model.ActorOperator); err != nil || !b.PushBranches {
		t.Errorf("after the upgrade the agent may push: %+v, %v", b, err)
	}
	soon := now.Add(time.Minute)
	add("tsk_merged", "review", "https://h/2", "https://h/2", soon)
	add("tsk_again", "review", "https://h/4", "https://h/3", soon) // a second request after a merged one
	add("tsk_done", "done", "https://h/5", "", soon)
	add("tsk_queued", "queued", "https://h/6", "", soon)
	add("tsk_elsewhere", "review", "", "", soon)
	add("tsk_running", "running", "", "", soon)
	add("tsk_idle", "review", "https://h/7", "", now.Add(-100*24*time.Hour))

	watched, err := st.TasksToWatch(ctx, now.Add(-90*24*time.Hour), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := watched[""]
	slices.Sort(got)
	if want := []string{"tsk_again", "tsk_done", "tsk_elsewhere"}; !slices.Equal(got, want) || len(watched) != 1 {
		t.Errorf("watched %v, want %v", watched, want)
	}

	unheard, err := st.UnheardMerges(ctx)
	if err != nil || len(unheard) != 3 {
		t.Fatalf("unheard %+v, %v", unheard, err)
	}
	for _, m := range unheard {
		if m.Old != (m.TaskID == "tsk_old") || m.Thread != "thr_1" || m.Owner != model.ActorOperator || m.RunID != "run_"+m.TaskID {
			t.Errorf("%+v", m)
		}
	}
	if _, err := st.AddFollowUp(ctx, model.AgentFollowUp{ThreadID: "thr_1", ActionID: "act_tsk_merged", TaskID: "tsk_merged", RunID: "run_tsk_merged",
		Event: model.FollowUpMerged + ":https://h/2", State: model.FollowUpPending, At: now}); err != nil {
		t.Fatal(err)
	}
	if left, err := st.UnheardMerges(ctx, "tsk_merged", "tsk_again"); err != nil || len(left) != 1 || left[0].TaskID != "tsk_again" {
		t.Errorf("left %+v, %v", left, err)
	}

	knows := func(url string) bool {
		t.Helper()
		k, err := st.KnowsOfMerge(ctx, "thr_1", "tsk_merged", url)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	if knows("https://h/2") {
		t.Error("the agent knows without having closed the task")
	}
	run(`INSERT INTO agent_action(id, thread_id, turn, idempotency_key, name, title, input_json, state, task_id, created_at, updated_at)
		VALUES ('act_close', 'thr_1', 2, 'close', 'close_task', 'A', '{}', 'done', 'tsk_merged', 2, 2)`)
	run(`INSERT INTO event(task_id, type, payload, created_at) VALUES ('tsk_merged', 'task.done', '{"by":"agent_close","url":"https://h/2"}', 2)`)
	if !knows("https://h/2") || knows("https://h/9") {
		t.Error("the agent knows of the merge it closed the task for, and of no other")
	}
}
