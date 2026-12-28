package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// newScopeCleanupTest is a test orchestrator with a data directory, so a
// task's wrapper folder has somewhere to be.
func newScopeCleanupTest(t *testing.T) (*Orchestrator, string) {
	t.Helper()
	o, _ := newTestOrchestrator(t)
	data := t.TempDir()
	setConfig(o, func(c *config.Config) { c.Storage.DataDir = data })
	return o, data
}

// writeScopeDir writes the wrapper folder a run of the task named name
// leaves, <data>/task-scope/<name>/bin/claude, and returns
// <data>/task-scope/<name>.
func writeScopeDir(t *testing.T, data, name string) string {
	t.Helper()
	dir := filepath.Join(data, taskScopeRootName, name)
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func requireGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is still there: %v", path, err)
	}
}

func requireKept(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("%s was removed: %v", path, err)
	}
}

// Deleting a task removes its wrapper folder and no other; a refused delete
// keeps it.
func TestDeleteTaskRemovesItsWrapperFolder(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	ctx := context.Background()
	createTestTask(t, o.st, "tsk_scope_gone", model.TaskDone)
	createTestTask(t, o.st, "tsk_scope_kept", model.TaskDone)
	createTestTask(t, o.st, "tsk_scope_live", model.TaskRunning)
	gone := writeScopeDir(t, data, "tsk_scope_gone")
	kept := writeScopeDir(t, data, "tsk_scope_kept")
	live := writeScopeDir(t, data, "tsk_scope_live")

	if _, err := o.DeleteTask(ctx, "tsk_scope_live"); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete running = %v, want a conflict", err)
	}
	requireKept(t, live)

	if _, err := o.DeleteTask(ctx, "tsk_scope_gone"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	requireGone(t, gone)
	requireKept(t, kept)
	requireKept(t, filepath.Join(data, taskScopeRootName))
}

// Retention removes the wrapper folder of each task it deletes and keeps
// those of the tasks it keeps.
func TestRetentionRemovesWrapperFolders(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old := now.AddDate(0, 0, -30)
	recent := now.Add(-time.Hour)
	for _, task := range []model.Task{
		{ID: "tsk_scope_old", Title: "old", Prompt: "old", RepoPath: t.TempDir(), AgentKind: "claude",
			Status: model.TaskDone, CreatedAt: old, UpdatedAt: old, FinishedAt: &old},
		{ID: "tsk_scope_recent", Title: "recent", Prompt: "recent", RepoPath: t.TempDir(), AgentKind: "claude",
			Status: model.TaskDone, CreatedAt: recent, UpdatedAt: recent, FinishedAt: &recent},
	} {
		if err := o.st.CreateTask(ctx, task); err != nil {
			t.Fatalf("CreateTask(%s): %v", task.ID, err)
		}
	}
	oldDir := writeScopeDir(t, data, "tsk_scope_old")
	recentDir := writeScopeDir(t, data, "tsk_scope_recent")

	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.runRetention(ctx)

	if _, err := o.st.GetTask(ctx, "tsk_scope_old"); err == nil {
		t.Fatal("retention kept the old task")
	}
	requireGone(t, oldDir)
	requireKept(t, recentDir)
}

// The sweep removes the folders no task owns, a container wrapper's link
// without what it points to, and keeps every task's folder, an id's folder
// whose name is not the id, and anything that is not a folder.
func TestSweepTaskScopeDirs(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	ctx := context.Background()

	// No wrapper written yet: nothing to sweep, nothing created.
	o.sweepTaskScopeDirs(ctx)
	requireGone(t, filepath.Join(data, taskScopeRootName))

	createTestTask(t, o.st, "tsk_scope_here", model.TaskReview)
	createTestTask(t, o.st, "tsk_scope/odd", model.TaskDone)
	here := writeScopeDir(t, data, "tsk_scope_here")
	odd := writeScopeDir(t, data, fsSafe("tsk_scope/odd"))
	deleted := writeScopeDir(t, data, "tsk_scope_deleted")
	// A container run's wrapper links the engine binary as the agent.
	engine := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(engine, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	boxed := writeScopeDir(t, data, "tsk_scope_boxed")
	if err := os.MkdirAll(filepath.Join(boxed, "bin", ".container"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(engine, filepath.Join(boxed, "bin", ".container", "claude")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	notes := filepath.Join(data, taskScopeRootName, "notes.txt")
	if err := os.WriteFile(notes, []byte("not a task\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	o.sweepTaskScopeDirs(ctx)
	requireKept(t, here)
	requireKept(t, odd)
	requireGone(t, deleted)
	requireGone(t, boxed)
	requireKept(t, engine)
	requireKept(t, notes)
}

// The retention loop sweeps at boot even with retention off, which clears
// the folders deletions left behind before they removed them.
func TestRetentionLoopSweepsWrapperFoldersAtBoot(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	createTestTask(t, o.st, "tsk_scope_alive", model.TaskDone)
	alive := writeScopeDir(t, data, "tsk_scope_alive")
	orphan := writeScopeDir(t, data, "tsk_scope_orphan")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	o.StartRetention(ctx)
	deadline := time.Now().Add(testWaitBound(t))
	for {
		if _, err := os.Lstat(orphan); errors.Is(err, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the boot sweep left %s", orphan)
		}
		time.Sleep(10 * time.Millisecond)
	}
	requireKept(t, alive)
}
