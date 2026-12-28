package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

func newWorktreeInspectionTest(t *testing.T) (*Orchestrator, *store.Store) {
	t.Helper()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	return o, st
}

func recordWorktreeTask(t *testing.T, st *store.Store, id, path string, status model.TaskStatus, createdAt time.Time) model.Run {
	t.Helper()
	ctx := context.Background()
	finished := createdAt
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: id, Prompt: "inspect the worktree", RepoPath: t.TempDir(),
		AgentKind: "claude", Worktree: true, Status: status,
		CreatedAt: createdAt, UpdatedAt: createdAt, FinishedAt: &finished,
	}); err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
	run := model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunEnded, WorktreePath: path, Branch: "platform/" + id,
		StartedAt: createdAt, LastActivityAt: createdAt,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun(%s): %v", id, err)
	}
	return run
}

func makeWorktreeUninspectable(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	parent := filepath.Dir(path)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "unmerged.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := os.Stat(path); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 parent = %v, want permission denied", err)
	}
}

func TestCleanupTaskRefusesUninspectableWorktree(t *testing.T) {
	for _, force := range []bool{false, true} {
		name := "clean"
		if force {
			name = "force"
		}
		t.Run(name, func(t *testing.T) {
			o, st := newWorktreeInspectionTest(t)
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "worktree")
			run := recordWorktreeTask(t, st, "tsk_cleanup_blocked", path, model.TaskStopped, time.Now().UTC())
			makeWorktreeUninspectable(t, path)

			if _, err := o.CleanupTask(ctx, run.TaskID, force); !errors.Is(err, worktree.ErrInspection) ||
				!errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "restore access") {
				t.Fatalf("CleanupTask = %v, want inspection error with permission cause and restore guidance", err)
			}
			if _, err := st.GetTask(ctx, run.TaskID); err != nil {
				t.Fatalf("refused cleanup removed the task: %v", err)
			}
			if _, err := st.GetRun(ctx, run.ID); err != nil {
				t.Fatalf("refused cleanup removed the run: %v", err)
			}
			if eventTypes(t, st, run.TaskID)["worktree.removed"] != 0 {
				t.Fatal("refused cleanup recorded worktree.removed")
			}
		})
	}
}

func TestTaskDiffRefusesUninspectableWorktree(t *testing.T) {
	o, st := newWorktreeInspectionTest(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "worktree")
	run := recordWorktreeTask(t, st, "tsk_diff_blocked", path, model.TaskStopped, time.Now().UTC())
	makeWorktreeUninspectable(t, path)

	if _, err := o.TaskDiff(ctx, run.TaskID); !errors.Is(err, worktree.ErrInspection) ||
		!errors.Is(err, os.ErrPermission) || errors.Is(err, ErrNotFound) {
		t.Fatalf("TaskDiff = %v, want inspection error rather than not-found", err)
	}
	if _, err := st.GetRun(ctx, run.ID); err != nil {
		t.Fatalf("refused diff removed the run: %v", err)
	}
}

func TestDiscardContenderRecordsUninspectableWorktree(t *testing.T) {
	o, st := newWorktreeInspectionTest(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "worktree")
	run := recordWorktreeTask(t, st, "tsk_discard_blocked", path, model.TaskStopped, time.Now().UTC())
	makeWorktreeUninspectable(t, path)

	d, ok := o.discardContender(ctx, run.TaskID)
	if !ok || d.WorktreeRemoved || !strings.Contains(d.Error, "remove worktree:") ||
		!strings.Contains(d.Error, "restore access") || !strings.Contains(d.Error, "permission denied") {
		t.Fatalf("discardContender = %+v, %v; want recorded inspection error", d, ok)
	}
	if d.WorktreePath != path || d.Branch != run.Branch {
		t.Fatalf("discard worktree metadata = %+v", d)
	}
	if _, err := st.GetRun(ctx, run.ID); err != nil {
		t.Fatalf("discard removed the run record: %v", err)
	}
	if eventTypes(t, st, run.TaskID)["worktree.removed"] != 0 {
		t.Fatal("failed discard recorded worktree.removed")
	}
}

func TestRetentionRefusesUninspectableWorktree(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	path := filepath.Join(t.TempDir(), "worktree")
	run := recordWorktreeTask(t, st, "tsk_retention_blocked", path, model.TaskFailed, time.Now().UTC().AddDate(0, 0, -30))
	makeWorktreeUninspectable(t, path)

	var logs bytes.Buffer
	o.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, run.TaskID); err != nil {
		t.Fatalf("retention deleted a task with an uninspectable worktree: %v", err)
	}
	if _, err := st.GetRun(ctx, run.ID); err != nil {
		t.Fatalf("retention deleted the worktree record: %v", err)
	}
	if text := logs.String(); !strings.Contains(text, "worktree could not be checked") ||
		!strings.Contains(text, "permission denied") {
		t.Fatalf("retention did not log the inspection failure:\n%s", text)
	}
}

func TestCleanupTaskClearsMissingWorktreeRegistration(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_cleanup_missing_registration"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Missing registration", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	started, err := o.StartTask(ctx, id)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if started.Run == nil || started.Run.WorktreePath == "" {
		t.Fatalf("started run has no worktree: %+v", started.Run)
	}
	run := *started.Run
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if err := os.RemoveAll(run.WorktreePath); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	res, err := o.CleanupTask(ctx, id, false)
	if err != nil || res == nil || !res.Removed {
		t.Fatalf("CleanupTask = %+v, %v; want removed:true, nil", res, err)
	}
	if eventTypes(t, st, id)["worktree.removed"] != 1 {
		t.Fatalf("cleanup timeline = %v", eventTypes(t, st, id))
	}
	gitRun(t, repo, "checkout", run.Branch)
	gitRun(t, repo, "checkout", "main")
}

func TestENOTDIRWorktreeCountsAsAbsent(t *testing.T) {
	o, st := newWorktreeInspectionTest(t)
	ctx := context.Background()
	ancestor := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(ancestor, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(ancestor, "worktree")
	run := recordWorktreeTask(t, st, "tsk_notdir", path, model.TaskStopped, time.Now().UTC())

	res, err := o.CleanupTask(ctx, run.TaskID, false)
	if err != nil || res == nil || res.Removed {
		t.Fatalf("CleanupTask(ENOTDIR) = %+v, %v; want removed:false, nil", res, err)
	}
	if _, err := o.TaskDiff(ctx, run.TaskID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("TaskDiff(ENOTDIR) = %v, want not-found", err)
	}
}

func TestDeleteTaskAllowsENOTDIRWorktree(t *testing.T) {
	o, st := newWorktreeInspectionTest(t)
	ctx := context.Background()
	ancestor := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(ancestor, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := recordWorktreeTask(t, st, "tsk_delete_notdir", filepath.Join(ancestor, "worktree"),
		model.TaskStopped, time.Now().UTC())

	res, err := o.DeleteTask(ctx, run.TaskID)
	if err != nil || res == nil || !res.Deleted {
		t.Fatalf("DeleteTask(ENOTDIR) = %+v, %v; want deleted", res, err)
	}
	if _, err := st.GetRun(ctx, run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("run after ENOTDIR delete = %v, want not found", err)
	}
}

func TestRetentionDeletesTaskWithENOTDIRWorktree(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	ancestor := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(ancestor, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := recordWorktreeTask(t, st, "tsk_retention_notdir", filepath.Join(ancestor, "worktree"),
		model.TaskFailed, time.Now().UTC().AddDate(0, 0, -30))

	o.runRetention(ctx)
	if _, err := st.GetTask(ctx, run.TaskID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retention kept an ENOTDIR worktree task: %v", err)
	}
	if _, err := st.GetRun(ctx, run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("retention kept an ENOTDIR worktree run: %v", err)
	}
}

// A resumed start whose previous checkout cannot be inspected must fail before
// herdr is handed a cwd it cannot stat: its PTY layer may otherwise start the
// agent in the home directory instead of refusing the workspace.
func TestResumeFailsOnUninspectableWorktreeWithoutWorkspace(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_resume_uninspectable"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Resume uninspectable", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	first, err := o.StartTask(ctx, id)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	wtPath := first.Run.WorktreePath
	if wtPath == "" {
		t.Fatal("first run has no worktree")
	}
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}

	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if _, err := os.Stat(wtPath); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 root = %v, want permission denied", err)
	}

	_, err = o.RetryTask(ctx, id)
	if err == nil || !strings.Contains(err.Error(), "create worktree") || !errors.Is(err, worktree.ErrInspection) {
		t.Fatalf("RetryTask error = %v, want a create worktree failure wrapping ErrInspection", err)
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 1 || cwds[0] != wtPath {
		t.Fatalf("workspace cwds = %v, want only the first start in %q", cwds, wtPath)
	}
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskFailed || !strings.Contains(task.Error, "create worktree") {
		t.Fatalf("task = %s %q, want failed with a create worktree reason", task.Status, task.Error)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The checkout may still hold work: the failed attempt keeps its path so
	// diff, merge and cleanup keep refusing rather than forgetting it.
	if len(runs) != 2 || !runs[1].Resumed || runs[1].WorktreePath != wtPath {
		t.Fatalf("runs = %+v, want a resumed second attempt that kept %q", runs, wtPath)
	}
}

// The reused path is re-inspected when the start prepares it, so a checkout
// that disappeared or became a file after newStartRun fails the start too.
func TestPrepareWorktreeChecksReusedCheckout(t *testing.T) {
	o, _ := newWorktreeInspectionTest(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path, wantErr string
	}{
		{"directory", dir, ""},
		{"missing", filepath.Join(dir, "gone"), "no longer a directory"},
		{"regular file", file, "no longer a directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := model.Task{ID: "tsk_reuse", RepoPath: t.TempDir(), AgentKind: "claude", Worktree: true}
			run := model.Run{ID: "run_reuse", TaskID: task.ID, WorktreePath: tc.path, Branch: "platform/reuse"}
			err := o.prepareWorktree(context.Background(), &task, &run, nil)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("prepareWorktree(%s) = %v, want nil", tc.path, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("prepareWorktree(%s) = %v, want %q", tc.path, err, tc.wantErr)
			}
			if run.WorktreePath != tc.path || run.Branch != "platform/reuse" {
				t.Fatalf("run = %+v, want the reused checkout left as recorded", run)
			}
		})
	}
}
