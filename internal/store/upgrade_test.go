package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestMigrationLegacyUpgradeChain checks that rows written by old schemas stay
// readable through the current Store API once Open has applied every later
// migration. Under -race the chain from v1 costs seconds of CPU, so the
// legacy rows share one database: each set is inserted at its own schema
// version on the way up (v1 for 0002, v2 for 0003, v3 for 0004, v15 for 0016),
// and a single Open runs the remaining migrations. The subtests then check
// each upgrade as a separate upgrade test would. Their rows use distinct ids,
// and none of them matches another subtest's queries.
func TestMigrationLegacyUpgradeChain(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	now := toMillis(time.Now().UTC())

	exec := func(st *Store, label, query string, args ...any) {
		t.Helper()
		if _, err := st.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	}

	// v1, before run usage existed (0002).
	raw := openSchema(t, path, 1)
	if err := raw.Close(); err != nil {
		t.Fatalf("close v1 db: %v", err)
	}
	staged, err := openDB(ctx, path)
	if err != nil {
		t.Fatalf("open v1 db: %v", err)
	}
	exec(staged, "insert v1 task", `
		INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES ('tsk_legacy', 'legacy', 'p', '/repo', 'claude', 'running', ?, ?)`,
		testBase.UnixMilli(), testBase.UnixMilli())
	exec(staged, "insert v1 run", `
		INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status,
		                 started_at, last_activity_at)
		VALUES ('run_legacy', 'tsk_legacy', 1, 's', 'claude', 'running', ?, ?)`,
		testBase.UnixMilli(), testBase.UnixMilli())

	// v2, before the search index existed (0003 backfills it).
	if err := staged.migrateTo(ctx, 2); err != nil {
		t.Fatalf("migrate to 2: %v", err)
	}
	exec(staged, "insert v2 task", `
		INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES ('tsk_old', 'Legacy migration needle', 'old prompt body', '/tmp/repo', 'claude', 'running', ?, ?)`,
		now, now)
	exec(staged, "insert v2 run", `
		INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, last_activity_at)
		VALUES ('run_old', 'tsk_old', 1, 'platform', 'claude', 'running', ?)`, now)
	exec(staged, "insert v2 message", `
		INSERT INTO message (id, run_id, seq, role, kind, content, partial, created_at)
		VALUES ('msg_old', 'run_old', 1, 'assistant', 'text', 'legacy message needle', 0, ?)`, now)

	// v3, before profiles, skills, memories and schedules (0004).
	if err := staged.migrateTo(ctx, 3); err != nil {
		t.Fatalf("migrate to 3: %v", err)
	}
	exec(staged, "insert v3 task", `
		INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at)
		VALUES ('tsk_v3', 'Legacy task', 'legacy prompt', '/tmp/repo', 'claude', 'queued', ?, ?)`,
		now, now)

	// v15, before triggers (0016).
	if err := staged.migrateTo(ctx, 15); err != nil {
		t.Fatalf("migrate to 15: %v", err)
	}
	exec(staged, "insert v15 task", `
		INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at, schedule_id)
		VALUES ('tsk_pre', 'legacy', 'p', '/repo', 'claude', 'review', ?, ?, 'sch_old')`,
		testBase.UnixMilli(), testBase.UnixMilli())
	if err := staged.Close(); err != nil {
		t.Fatalf("close v15 db: %v", err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open after upgrade: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.migrate(ctx); err != nil {
		t.Fatalf("migrate after upgrade: %v", err)
	}
	var version int
	if err := st.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("max schema version: %v", err)
	}
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatalf("loadMigrations: %v", err)
	}
	if want := migrations[len(migrations)-1].version; version != want {
		t.Fatalf("schema version = %d, want %d", version, want)
	}

	t.Run("0002 run usage", func(t *testing.T) {
		run, err := st.GetRun(ctx, "run_legacy")
		if err != nil {
			t.Fatalf("GetRun(legacy): %v", err)
		}
		if run.Usage != nil {
			t.Fatalf("legacy run usage = %+v, want none", run.Usage)
		}
		if run.Resumed {
			t.Fatal("legacy run was reported as resumed")
		}
		if run.Status != model.RunRunning || run.AgentSessionID != "" {
			t.Fatalf("legacy run = %+v", run)
		}

		usage := model.Usage{
			Input: 11, Output: 22, Reasoning: 3, CacheRead: 44, CacheWrite: 5,
			CostUSD: 0.125, Model: "claude-sonnet", ContextWindow: 200000,
		}
		if err := st.SetRunUsage(ctx, "run_legacy", usage); err != nil {
			t.Fatalf("SetRunUsage: %v", err)
		}
		got, err := st.GetRun(ctx, "run_legacy")
		if err != nil {
			t.Fatalf("GetRun after usage: %v", err)
		}
		if got.Usage == nil || *got.Usage != usage {
			t.Fatalf("usage after migration = %+v, want %+v", got.Usage, usage)
		}
	})

	t.Run("0003 search backfill", func(t *testing.T) {
		hits, err := st.Search(ctx, "", "needle", 10)
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		if len(hits.Tasks) != 1 || hits.Tasks[0].Task.ID != "tsk_old" {
			t.Fatalf("task hits = %+v, want the pre-existing task", hits.Tasks)
		}
		if len(hits.Messages) != 1 || hits.Messages[0].MessageID != "msg_old" {
			t.Fatalf("message hits = %+v, want the pre-existing message", hits.Messages)
		}
		if hits.Messages[0].TaskID != "tsk_old" || hits.Messages[0].RunID != "run_old" || hits.Messages[0].Seq != 1 {
			t.Fatalf("message hit context = %+v", hits.Messages[0])
		}

		// The task columns 0003 adds must be readable on the upgraded row.
		task, err := st.GetTask(ctx, "tsk_old")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.ParentID != "" || task.DependsOn != "" || task.AutoStart || task.Worktree {
			t.Fatalf("legacy task new columns = %+v", task)
		}
	})

	t.Run("0004 knowledge schema", func(t *testing.T) {
		for _, table := range []string{"agent_profile", "skill", "profile_skill", "memory", "schedule"} {
			var count int
			if err := st.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`,
				table).Scan(&count); err != nil {
				t.Fatalf("check table %s: %v", table, err)
			}
			if count != 1 {
				t.Errorf("table %s was not created", table)
			}
		}
		for _, index := range []string{
			"idx_task_profile_id", "idx_schedule_enabled_next",
			"idx_memory_scope", "idx_profile_skill_skill",
		} {
			var count int
			if err := st.db.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?`,
				index).Scan(&count); err != nil {
				t.Fatalf("check index %s: %v", index, err)
			}
			if count != 1 {
				t.Errorf("index %s was not created", index)
			}
		}

		task, err := st.GetTask(ctx, "tsk_v3")
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.ProfileID != "" || task.Context != "" || task.ScheduleID != "" {
			t.Fatalf("legacy task new columns = %+v", task)
		}

		// The schedule table is usable directly by the automation layer.
		if _, err := st.db.ExecContext(ctx, `
			INSERT INTO schedule (id, name, prompt, interval_minutes, enabled, created_at, updated_at)
			VALUES ('sch_1', 'Nightly', 'run the checks', 60, 1, ?, ?)`,
			now, now); err != nil {
			t.Fatalf("insert schedule: %v", err)
		}
	})

	// Last: it closes the shared store and checks the trigger rows survive a
	// reopen.
	t.Run("0016 triggers", func(t *testing.T) {
		legacy, err := st.GetTask(ctx, "tsk_pre")
		if err != nil {
			t.Fatalf("GetTask(legacy): %v", err)
		}
		if legacy.TriggerID != "" || legacy.ScheduleID != "sch_old" {
			t.Fatalf("legacy task after upgrade = %+v", legacy)
		}
		created := mustCreateTrigger(t, st, model.Trigger{
			ID: "trg_upgrade", ProjectID: "prj_a", Name: "Deploy hook", Prompt: "check the deploy",
			Enabled: true, SkipWhileActive: true,
		})
		if err := st.CreateTask(ctx, model.Task{
			ID: "tsk_from_trigger", Title: "t", Prompt: "p", RepoPath: "/repo",
			AgentKind: "claude", TriggerID: created.ID, CreatedAt: testBase, UpdatedAt: testBase,
		}); err != nil {
			t.Fatalf("CreateTask with trigger: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		reopened, err := Open(path)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		if err := reopened.migrate(ctx); err != nil {
			t.Fatalf("migrate after reopen: %v", err)
		}
		got, err := reopened.GetTrigger(ctx, "trg_upgrade")
		if err != nil {
			t.Fatalf("GetTrigger after reopen: %v", err)
		}
		if got.Name != "Deploy hook" || got.SecretHash != testTriggerHash || !got.SkipWhileActive {
			t.Fatalf("trigger after reopen = %+v", got)
		}
		task, err := reopened.GetTask(ctx, "tsk_from_trigger")
		if err != nil || task.TriggerID != "trg_upgrade" {
			t.Fatalf("task trigger_id after reopen = %+v, %v", task, err)
		}
	})
}
