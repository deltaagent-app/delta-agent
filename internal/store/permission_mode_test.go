package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestMigration0053PinsExistingRows checks the permission migration on rows
// written before it: projects get the cli/sandbox defaults, tasks and
// automations keep running with the agent's own settings (cli), and library
// rows and runs carry no mode until one is chosen.
func TestMigration0053PinsExistingRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v52.db")
	raw := openSchema(t, path, 52)
	now := toMillis(time.Now().UTC())
	for _, stmt := range []string{
		`INSERT INTO project (id, name, path, description, archived, cleanup_claude_scratchpads, created_at, updated_at)
		 VALUES ('prj_old', 'Old', '/repo', '', 0, 1, ?, ?)`,
		`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at, project_id)
		 VALUES ('tsk_old', 'T', 'P', '/repo', 'claude', 'review', ?, ?, 'prj_old')`,
		`INSERT INTO template (id, name, prompt, agent_kind, created_at, updated_at)
		 VALUES ('tpl_old', 'Old', 'prompt', 'claude', ?, ?)`,
		`INSERT INTO agent_profile (id, name, agent_kind, created_at, updated_at)
		 VALUES ('prf_old', 'Old', 'claude', ?, ?)`,
		`INSERT INTO schedule (id, name, prompt, repo_path, agent_kind, worktree, interval_minutes, enabled, created_at, updated_at)
		 VALUES ('sch_old', 'Nightly', 'check', '/repo', 'claude', 0, 15, 1, ?, ?)`,
		`INSERT INTO task_trigger (id, name, prompt, secret_hash, created_at, updated_at)
		 VALUES ('trg_old', 'Hook', 'go', 'hash', ?, ?)`,
	} {
		if _, err := raw.Exec(stmt, now, now); err != nil {
			t.Fatalf("insert legacy row: %v\n%s", err, stmt)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer st.Close()

	project, err := st.GetProject(ctx, "prj_old")
	if err != nil || project.PermissionMode != model.PermissionCLI || project.UnattendedPermissionMode != model.PermissionSandbox {
		t.Fatalf("project = %+v, %v", project, err)
	}
	task, err := st.GetTask(ctx, "tsk_old")
	if err != nil || task.PermissionMode != model.PermissionCLI {
		t.Fatalf("task = %+v, %v", task, err)
	}
	tpl, err := st.GetTemplate(ctx, "tpl_old")
	if err != nil || tpl.PermissionMode != "" {
		t.Fatalf("template = %+v, %v", tpl, err)
	}
	profile, err := st.GetProfile(ctx, "prf_old")
	if err != nil || profile.PermissionMode != "" {
		t.Fatalf("profile = %+v, %v", profile, err)
	}
	sched, err := st.GetSchedule(ctx, "sch_old")
	if err != nil || sched.PermissionMode != model.PermissionCLI {
		t.Fatalf("schedule = %+v, %v; existing automations must keep the CLI's settings", sched, err)
	}
	trg, err := st.GetTrigger(ctx, "trg_old")
	if err != nil || trg.PermissionMode != model.PermissionCLI {
		t.Fatalf("trigger = %+v, %v; existing automations must keep the CLI's settings", trg, err)
	}
}

// TestPermissionModeRoundTrip writes each row with a mode and reads it back.
func TestPermissionModeRoundTrip(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	project, err := st.CreateProject(ctx, model.Project{
		Name: "P", Path: t.TempDir(),
		PermissionMode: model.PermissionEdit, UnattendedPermissionMode: model.PermissionReadOnly,
	})
	if err != nil || project.PermissionMode != model.PermissionEdit || project.UnattendedPermissionMode != model.PermissionReadOnly {
		t.Fatalf("CreateProject = %+v, %v", project, err)
	}
	project.PermissionMode = model.PermissionFull
	project.UpdatedAt = time.Now().UTC()
	if got, err := st.UpdateProject(ctx, *project); err != nil || got.PermissionMode != model.PermissionFull {
		t.Fatalf("UpdateProject = %+v, %v", got, err)
	}

	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_perm", Title: "T", Prompt: "P", RepoPath: "/r", AgentKind: "codex",
		Status: model.TaskQueued, PermissionMode: model.PermissionSandbox,
	}); err != nil {
		t.Fatal(err)
	}
	task, err := st.GetTask(ctx, "tsk_perm")
	if err != nil || task.PermissionMode != model.PermissionSandbox {
		t.Fatalf("task = %+v, %v", task, err)
	}
	mode := model.PermissionAsk
	if applied, _, err := st.EditQueuedTask(ctx, task.ID, TaskEdit{PermissionMode: &mode}); err != nil || !applied {
		t.Fatalf("EditQueuedTask = %v, %v", applied, err)
	}
	if task, err = st.GetTask(ctx, "tsk_perm"); err != nil || task.PermissionMode != model.PermissionAsk {
		t.Fatalf("edited task = %+v, %v", task, err)
	}

	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_perm", TaskID: "tsk_perm", Attempt: 1, HerdrSession: "s", AgentKind: "codex",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now, PermissionMode: model.PermissionAsk,
	}); err != nil {
		t.Fatal(err)
	}
	if run, err := st.GetRun(ctx, "run_perm"); err != nil || run.PermissionMode != model.PermissionAsk {
		t.Fatalf("run = %+v, %v", run, err)
	}

	tpl, err := st.CreateTemplate(ctx, model.Template{Name: "T", Prompt: "p", AgentKind: "claude", PermissionMode: model.PermissionReadOnly})
	if err != nil || tpl.PermissionMode != model.PermissionReadOnly {
		t.Fatalf("template = %+v, %v", tpl, err)
	}
	tpl.PermissionMode = ""
	if got, err := st.UpdateTemplate(ctx, *tpl); err != nil || got.PermissionMode != "" {
		t.Fatalf("cleared template = %+v, %v", got, err)
	}
}
