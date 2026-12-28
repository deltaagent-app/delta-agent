package orchestrator

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// The board and the Tasks list carry each task's permission mode, so a scan
// shows which tasks run unconfined. A board card names the mode its
// run launched with, and the task's for a run from before modes existed.
func TestDashboardAndListCarryPermissionMode(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	now := time.Now().UTC()
	create := func(id string, status model.TaskStatus, taskMode, runMode string) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: "test " + id, Prompt: "p", RepoPath: t.TempDir(),
			AgentKind: "claude", Status: status, PermissionMode: taskMode,
		}); err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
		if err := st.CreateRun(ctx, model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
			Status: model.RunRunning, StartedAt: now, LastActivityAt: now, PermissionMode: runMode,
		}); err != nil {
			t.Fatalf("CreateRun %s: %v", id, err)
		}
	}
	create("tsk_perm_full", model.TaskRunning, model.PermissionFull, model.PermissionFull)
	// The card says what the agent launched with, even where the task's own
	// field reads otherwise.
	create("tsk_perm_review", model.TaskReview, model.PermissionEdit, model.PermissionSandbox)
	// A run recorded before permission modes existed has no mode of its own.
	create("tsk_perm_old", model.TaskRunning, model.PermissionEdit, "")

	d, err := o.Dashboard(ctx, "")
	if err != nil {
		t.Fatalf("Dashboard: %v", err)
	}
	modes := map[string]string{}
	for _, list := range [][]model.DashboardRun{d.NeedsInput, d.Active, d.RecentlyDone} {
		for _, r := range list {
			modes[r.TaskID] = r.PermissionMode
		}
	}
	want := map[string]string{
		"tsk_perm_full":   model.PermissionFull,
		"tsk_perm_review": model.PermissionSandbox,
		"tsk_perm_old":    model.PermissionEdit,
	}
	for id, mode := range want {
		if modes[id] != mode {
			t.Errorf("board %s permission_mode = %q, want %q", id, modes[id], mode)
		}
	}

	list, err := o.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatalf("ListTasks: %v", err)
	}
	listed := map[string]string{}
	for _, v := range list {
		listed[v.ID] = v.PermissionMode
	}
	// The list is the task's own setting.
	want["tsk_perm_review"] = model.PermissionEdit
	for id, mode := range want {
		if listed[id] != mode {
			t.Errorf("list %s permission_mode = %q, want %q", id, listed[id], mode)
		}
	}
}
