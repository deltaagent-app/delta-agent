//go:build unix

package gitguard

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TaskView shows a task's folder as it is, all of it read-only, and nothing in
// its place once it is gone.
func TestTaskView(t *testing.T) {
	ctx := context.Background()
	repo, _, store := testRepo(t)
	if _, err := store.TaskView(ctx, TaskSpec{Key: "tsk_a", Dir: repo}); err == nil {
		t.Fatal("a task without a folder was shown something")
	}
	if _, err := store.TaskRepo(ctx, TaskSpec{Key: "tsk_a", Dir: repo}); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(store.taskDir("tsk_a"), "git", "HEAD")
	before, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	view, err := store.Mounts(ctx, repo, TaskSpec{Key: "tsk_a", View: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Mounts) == 0 {
		t.Fatal("no mounts")
	}
	for _, m := range view.Mounts {
		if !m.ReadOnly {
			t.Errorf("writable: %+v", m)
		}
	}
	if after, err := os.Stat(state); err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the folder changed: %v", err)
	}
	if view, err := store.TaskView(ctx, TaskSpec{Key: "tsk_a", Dir: t.TempDir()}); err != nil || len(view.Mounts) != 0 {
		t.Errorf("a folder without a repository: %+v, %v", view, err)
	}
}
