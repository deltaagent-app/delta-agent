package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestClaimBakeOffReadyOnce: an undecided bake-off is claimed by one call
// only, and a decided one never.
func TestClaimBakeOffReadyOnce(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	for _, id := range []string{"one", "two"} {
		b := model.BakeOff{ID: "bko_" + id, ProjectID: "prj_" + id, Title: id, Prompt: "compare", RepoPath: "/repo"}
		tasks := []model.Task{
			{ID: "tsk_" + id + "_a", ProjectID: b.ProjectID, Title: "A", Prompt: "a long brief", RepoPath: "/repo",
				AgentKind: "claude", AgentModel: "opus", BakeOffID: b.ID, CreatedByUserID: "usr_ada", Status: model.TaskReview},
			{ID: "tsk_" + id + "_b", ProjectID: b.ProjectID, Title: "B", Prompt: "a long brief", RepoPath: "/repo",
				AgentKind: "codex", BakeOffID: b.ID, Status: model.TaskFailed},
		}
		if err := st.CreateBakeOff(ctx, b, tasks, nil); err != nil {
			t.Fatal(err)
		}
	}

	list, err := st.UnannouncedBakeOffs(ctx)
	if err != nil || len(list) != 2 || list[0].ReadyAt != nil {
		t.Fatalf("UnannouncedBakeOffs = %+v, %v", list, err)
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	if ok, err := st.ClaimBakeOffReady(ctx, "bko_one", at); err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	if ok, err := st.ClaimBakeOffReady(ctx, "bko_one", at.Add(time.Hour)); err != nil || ok {
		t.Fatalf("second claim = %v, %v", ok, err)
	}
	b, err := st.GetBakeOff(ctx, "bko_one")
	if err != nil || b.ReadyAt == nil || !b.ReadyAt.Equal(at) {
		t.Fatalf("claimed bake-off = %+v, %v", b, err)
	}
	if list, _ = st.UnannouncedBakeOffs(ctx); len(list) != 1 || list[0].ID != "bko_two" {
		t.Fatalf("after the claim UnannouncedBakeOffs = %+v", list)
	}
	// Announced is not decided: it stays open, per project.
	if list, _ = st.OpenBakeOffs(ctx, "prj_one", 0); len(list) != 1 || list[0].ID != "bko_one" {
		t.Fatalf("OpenBakeOffs(prj_one) = %+v", list)
	}

	if _, err := st.SetBakeOffDecision(ctx, "bko_two", model.BakeOffDecision{Closed: true}, at); err != nil {
		t.Fatalf("SetBakeOffDecision: %v", err)
	}
	if ok, err := st.ClaimBakeOffReady(ctx, "bko_two", at); err != nil || ok {
		t.Fatalf("claim of a closed bake-off = %v, %v", ok, err)
	}
	if list, _ = st.OpenBakeOffs(ctx, "", 0); len(list) != 1 {
		t.Fatalf("OpenBakeOffs after closing one = %+v", list)
	}

	tasks, err := st.BakeOffTasks(ctx, []string{"bko_one", "bko_two", "bko_gone"})
	if err != nil || len(tasks) != 2 || len(tasks["bko_one"]) != 2 {
		t.Fatalf("BakeOffTasks = %+v, %v", tasks, err)
	}
	a := tasks["bko_one"][0]
	if a.ID != "tsk_one_a" || a.Status != model.TaskReview || a.AgentModel != "opus" || a.CreatedByUserID != "usr_ada" ||
		a.ProjectID != "prj_one" || a.UpdatedAt.IsZero() || a.Prompt != "" {
		t.Fatalf("contender = %+v", a)
	}
	if none, err := st.BakeOffTasks(ctx, nil); err != nil || len(none) != 0 {
		t.Fatalf("BakeOffTasks(nil) = %+v, %v", none, err)
	}
}

// TestMigration0072BakeOffReady: a bake-off that had settled before the
// upgrade counts as announced, one still under way does not, and whoever
// hears about reviews hears about a ready bake-off too.
func TestMigration0072BakeOffReady(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v71.db")
	raw := openSchema(t, path, 71)
	now := toMillis(time.Now().UTC())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := raw.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	for _, b := range []struct{ id, first, second string }{
		{"settled", "review", "failed"},
		{"working", "review", "waiting"},
	} {
		exec(`INSERT INTO bake_off (id, title, prompt, repo_path, task_ids, created_at, updated_at)
			VALUES (?, 'T', 'P', '/repo', ?, ?, ?)`, "bko_"+b.id, `["tsk_`+b.id+`_1","tsk_`+b.id+`_2"]`, now, now)
		for i, status := range []string{b.first, b.second} {
			exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at, bake_off_id)
				VALUES (?, 'T', 'P', '/repo', 'claude', ?, ?, ?, ?)`,
				"tsk_"+b.id+"_"+string(rune('1'+i)), status, now, now, "bko_"+b.id)
		}
	}
	exec(`INSERT INTO push_device (id, endpoint, p256dh, auth, events, created_at, updated_at)
		VALUES ('psh_review', 'https://push.example/1', 'k', 'a', '["needs_input","review"]', ?, ?),
		       ('psh_failed', 'https://push.example/2', 'k', 'a', '["failed"]', ?, ?)`, now, now, now, now)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer st.Close()
	if b, err := st.GetBakeOff(ctx, "bko_settled"); err != nil || b.ReadyAt == nil {
		t.Fatalf("settled bake-off = %+v, %v", b, err)
	}
	if list, err := st.UnannouncedBakeOffs(ctx); err != nil || len(list) != 1 || list[0].ID != "bko_working" {
		t.Fatalf("UnannouncedBakeOffs = %+v, %v", list, err)
	}
	for id, want := range map[string]string{
		// Migrations 0099 and 0116 add theirs the same way.
		"psh_review": `["needs_input","review","bake_off_ready","agent_schedule","agent_waiting"]`,
		"psh_failed": `["failed"]`,
	} {
		var events string
		if err := st.db.QueryRowContext(ctx, `SELECT events FROM push_device WHERE id = ?`, id).Scan(&events); err != nil || events != want {
			t.Fatalf("%s events = %s, %v; want %s", id, events, err, want)
		}
	}
}
