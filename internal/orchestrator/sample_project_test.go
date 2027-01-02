package orchestrator

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// newSampleTest is an orchestrator whose data directory holds the worktree
// root, as a finalized config has it, and its secrets key, with task scopes
// off so a start writes nothing else there.
func newSampleTest(t *testing.T) (*Orchestrator, *store.Store, string) {
	t.Helper()
	requireGitBinary(t)
	data := t.TempDir()
	// The folders every task shares, as a running server has them.
	root := filepath.Join(data, "worktrees")
	for _, dir := range []string{root, filepath.Join(data, "task-scope")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = data
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
		off := false
		c.TaskScope.Enabled = &off
	})
	calls, err := o.toolCallsRoot()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(calls, 0o700); err != nil {
		t.Fatal(err)
	}
	// The secrets key belongs to the instance, and a running server has it.
	// It is created the first time anything asks for it (keyLocked, the
	// masker), which a started task's goroutines may do at any moment, so
	// open it before a test lists the data directory.
	if _, err := o.sealer(); err != nil {
		t.Fatal(err)
	}
	return o, st, data
}

// dataEntries lists everything under the data directory, relative to it.
func dataEntries(t *testing.T, data string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(data, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != data {
			rel, _ := filepath.Rel(data, path)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// startSampleTask creates a task in the project and starts it, in a worktree
// when worktree is set.
func startSampleTask(t *testing.T, o *Orchestrator, st *store.Store, p *model.Project, id string, worktree bool) model.Run {
	t.Helper()
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Fix the failing test", Prompt: "fix it", ProjectID: p.ID,
		RepoPath: p.Path, AgentKind: "claude", Status: model.TaskQueued, Worktree: worktree,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	view, err := o.StartTask(ctx, id)
	if err != nil {
		t.Fatalf("StartTask(%s): %v", id, err)
	}
	if view.Run == nil {
		t.Fatalf("StartTask(%s) has no run", id)
	}
	return *view.Run
}

func archiveProject(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	archived := true
	if _, err := o.UpdateProject(context.Background(), id, ProjectInput{Archived: &archived}); err != nil {
		t.Fatalf("archive: %v", err)
	}
}

// An archived sample goes with its tasks, their worktrees (uncommitted work
// included), their wrapper folders and its folder, and leaves the data
// directory as it found it.
func TestDeleteSampleProjectLeavesNothing(t *testing.T) {
	o, st, data := newSampleTest(t)
	ctx := context.Background()
	before := dataEntries(t, data)

	p, err := o.CreateSampleProject(ctx, SampleInput{RunsIn: "host"})
	if err != nil {
		t.Fatalf("CreateSampleProject: %v", err)
	}
	run := startSampleTask(t, o, st, p, "tsk_sample_fix", true)
	if run.WorktreePath == "" || filepath.Dir(run.WorktreePath) != filepath.Join(data, "worktrees") {
		t.Fatalf("worktree = %q, want one in the data directory's worktree root", run.WorktreePath)
	}
	// Uncommitted work in the worktree, as an agent leaves it.
	if err := os.WriteFile(filepath.Join(run.WorktreePath, "shop", "notes.txt"), []byte("draft\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A task that ran in the sample's own checkout, and the wrapper folder
	// a run with task scopes on writes.
	startSampleTask(t, o, st, p, "tsk_sample_shared", false)
	if _, err := o.StopTask(ctx, "tsk_sample_shared"); err != nil {
		t.Fatal(err)
	}
	scope := filepath.Join(data, "task-scope", "tsk_sample_shared", "bin")
	if err := os.MkdirAll(scope, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scope, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Not archived yet.
	if _, err := o.DeleteSampleProject(ctx, p.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "archive") {
		t.Fatalf("delete before archiving = %v, want a conflict asking to archive", err)
	}
	archiveProject(t, o, p.ID)
	// A task still running holds it, and nothing is removed.
	var inUse *TaskInUseError
	if _, err := o.DeleteSampleProject(ctx, p.ID); !errors.As(err, &inUse) ||
		!slices.Equal(inUse.TaskIDs, []string{"tsk_sample_fix"}) {
		t.Fatalf("delete with a running task = %v, want TaskInUseError naming it", err)
	}
	for _, path := range []string{p.Path, run.WorktreePath, scope} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("a refused delete removed %s: %v", path, err)
		}
	}
	if _, err := o.StopTask(ctx, "tsk_sample_fix"); err != nil {
		t.Fatal(err)
	}

	res, err := o.DeleteSampleProject(ctx, p.ID)
	if err != nil {
		t.Fatalf("DeleteSampleProject: %v", err)
	}
	if !res.Deleted || res.ID != p.ID || res.Tasks != 2 {
		t.Fatalf("result = %+v", res)
	}
	if after := dataEntries(t, data); !slices.Equal(after, before) {
		t.Fatalf("data directory after the delete = %v, want %v", after, before)
	}
	if _, err := o.GetProject(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("project after delete = %v, want not found", err)
	}
	for _, id := range []string{"tsk_sample_fix", "tsk_sample_shared"} {
		if task, err := st.GetTask(ctx, id); err == nil && task != nil {
			t.Fatalf("task %s survived", id)
		}
	}
	// The deletion is on the timeline, as DELETE /api/tasks/{id} records it.
	evs, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	gone := 0
	for _, ev := range evs {
		if ev.Type == eventTaskDeleted {
			gone++
		}
	}
	if gone != 2 {
		t.Fatalf("task.deleted events = %d, want 2", gone)
	}
	// A new sample takes the first name again.
	again, err := o.CreateSampleProject(ctx, SampleInput{RunsIn: "host"})
	if err != nil || filepath.Base(again.Path) != "sample-shop" {
		t.Fatalf("a new sample after the delete = %+v, %v", again, err)
	}
}

// A project of one's own is never deleted with its folder, whatever its
// name or state.
func TestDeleteSampleProjectRefusesOwnProject(t *testing.T) {
	o, _, data := newSampleTest(t)
	ctx := context.Background()
	own := filepath.Join(t.TempDir(), "sample-shop")
	if err := os.Mkdir(own, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Path: &own})
	if err != nil {
		t.Fatal(err)
	}
	archiveProject(t, o, p.ID)
	if _, err := o.DeleteSampleProject(ctx, p.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "not a sample") {
		t.Fatalf("delete of an own project = %v, want a conflict", err)
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatalf("the project's folder was touched: %v", err)
	}
	if _, err := o.GetProject(ctx, p.ID); err != nil {
		t.Fatalf("the project was deleted: %v", err)
	}
	// A folder in the samples folder under another name is not a sample.
	other := filepath.Join(data, "samples", "notes")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	q, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Path: &other})
	if err != nil {
		t.Fatal(err)
	}
	archiveProject(t, o, q.ID)
	if _, err := o.DeleteSampleProject(ctx, q.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("delete of a non-sample folder in samples = %v, want a conflict", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("the folder was touched: %v", err)
	}
	if _, err := o.DeleteSampleProject(ctx, "prj_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete of a missing project = %v, want not found", err)
	}
}

// A sample whose folder was deleted by hand still goes, and so does the
// worktree that pointed into it; a folder in the worktree root that belongs
// to another repository stays, and holds the delete.
func TestDeleteSampleProjectAfterFolderRemovedByHand(t *testing.T) {
	o, st, data := newSampleTest(t)
	ctx := context.Background()
	before := dataEntries(t, data)
	p, err := o.CreateSampleProject(ctx, SampleInput{RunsIn: "host"})
	if err != nil {
		t.Fatal(err)
	}
	run := startSampleTask(t, o, st, p, "tsk_sample_orphan", true)
	if _, err := o.StopTask(ctx, "tsk_sample_orphan"); err != nil {
		t.Fatal(err)
	}
	archiveProject(t, o, p.ID)
	if err := os.RemoveAll(p.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(run.WorktreePath); err != nil {
		t.Fatalf("the worktree should outlive its repository here: %v", err)
	}

	// The worktree's .git names a repository elsewhere: not the sample's.
	link := filepath.Join(run.WorktreePath, ".git")
	original, err := os.ReadFile(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(link, []byte("gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "x")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DeleteSampleProject(ctx, p.ID); err == nil {
		t.Fatal("deleted a worktree of another repository")
	}
	if _, err := os.Stat(run.WorktreePath); err != nil {
		t.Fatalf("a worktree of another repository was removed: %v", err)
	}
	if _, err := o.GetProject(ctx, p.ID); err != nil {
		t.Fatalf("a refused delete removed the project: %v", err)
	}

	if err := os.WriteFile(link, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DeleteSampleProject(ctx, p.ID); err != nil {
		t.Fatalf("DeleteSampleProject: %v", err)
	}
	if got := dataEntries(t, data); !slices.Equal(got, before) {
		t.Fatalf("data directory after the delete = %v, want %v", got, before)
	}
}

// A task of the sample that worked in another repository keeps its
// worktree, and the delete waits until it is cleaned up.
func TestDeleteSampleProjectKeepsAnotherRepositorysWorktree(t *testing.T) {
	o, st, _ := newSampleTest(t)
	ctx := context.Background()
	p, err := o.CreateSampleProject(ctx, SampleInput{RunsIn: "host"})
	if err != nil {
		t.Fatal(err)
	}
	repo := newGitRepo(t)
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_sample_elsewhere", Title: "Elsewhere", Prompt: "p", ProjectID: p.ID,
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	view, err := o.StartTask(ctx, "tsk_sample_elsewhere")
	if err != nil || view.Run == nil || view.Run.WorktreePath == "" {
		t.Fatalf("StartTask = %+v, %v", view, err)
	}
	if _, err := o.StopTask(ctx, "tsk_sample_elsewhere"); err != nil {
		t.Fatal(err)
	}
	archiveProject(t, o, p.ID)
	var exists *WorktreeExistsError
	if _, err := o.DeleteSampleProject(ctx, p.ID); !errors.As(err, &exists) {
		t.Fatalf("delete = %v, want WorktreeExistsError", err)
	}
	for _, path := range []string{p.Path, view.Run.WorktreePath} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("a refused delete removed %s: %v", path, err)
		}
	}
	if _, err := o.CleanupTask(ctx, "tsk_sample_elsewhere", false); err != nil {
		t.Fatalf("CleanupTask: %v", err)
	}
	if _, err := o.DeleteSampleProject(ctx, p.ID); err != nil {
		t.Fatalf("DeleteSampleProject after cleanup: %v", err)
	}
	if _, err := os.Stat(repo); err != nil {
		t.Fatalf("the other repository was touched: %v", err)
	}
}

// A queued task of another project that waits for one of the sample's tasks
// holds the delete before any file is removed.
func TestDeleteSampleProjectRefusesHeldTaskFirst(t *testing.T) {
	o, st, _ := newSampleTest(t)
	ctx := context.Background()
	p, err := o.CreateSampleProject(ctx, SampleInput{RunsIn: "host"})
	if err != nil {
		t.Fatal(err)
	}
	createProjectTask := func(id, project, repo string, status model.TaskStatus, dependsOn string) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{
			ID: id, Title: id, Prompt: "p", ProjectID: project, RepoPath: repo,
			AgentKind: "claude", Status: status, DependsOn: dependsOn,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	createProjectTask("tsk_sample_done", p.ID, p.Path, model.TaskDone, "")
	own := t.TempDir()
	mine, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Path: &own})
	if err != nil {
		t.Fatal(err)
	}
	createProjectTask("tsk_mine_waits", mine.ID, own, model.TaskQueued, "tsk_sample_done")
	archiveProject(t, o, p.ID)

	var inUse *TaskInUseError
	if _, err := o.DeleteSampleProject(ctx, p.ID); !errors.As(err, &inUse) ||
		!slices.Equal(inUse.TaskIDs, []string{"tsk_mine_waits"}) {
		t.Fatalf("delete = %v, want TaskInUseError naming the waiting task", err)
	}
	if _, err := os.Stat(p.Path); err != nil {
		t.Fatalf("a refused delete removed the sample's folder: %v", err)
	}
	if _, err := o.GetProject(ctx, p.ID); err != nil {
		t.Fatalf("a refused delete removed the project: %v", err)
	}
}
