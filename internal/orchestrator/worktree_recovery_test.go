package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// pauseGitAfterWorktreeAdd lets a test cancel a start after git has finished the
// checkout but before Manager.Create returns to the orchestrator.
func pauseGitAfterWorktreeAdd(t *testing.T) (createdPath, releasePath string, release func()) {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	createdPath = filepath.Join(binDir, "created")
	releasePath = filepath.Join(binDir, "release")
	t.Setenv("PLATFORM_TEST_REAL_GIT", realGit)
	t.Setenv("PLATFORM_TEST_WORKTREE_CREATED", createdPath)
	t.Setenv("PLATFORM_TEST_WORKTREE_RELEASE", releasePath)
	script := `#!/bin/sh
if [ "$1" = "-C" ] && [ "$3" = "worktree" ] && [ "$4" = "add" ]; then
  "$PLATFORM_TEST_REAL_GIT" "$@"
  status=$?
  if [ "$status" -eq 0 ]; then
    : > "$PLATFORM_TEST_WORKTREE_CREATED"
    while [ ! -f "$PLATFORM_TEST_WORKTREE_RELEASE" ]; do
      sleep 0.01
    done
  fi
  exit "$status"
fi
exec "$PLATFORM_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	release = func() { _ = os.WriteFile(releasePath, []byte("release"), 0o644) }
	return createdPath, releasePath, release
}

func waitForTestFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestWorktreePersistFailureRemovesCheckout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	dbPath := filepath.Join(t.TempDir(), "test.db")
	writeTestStoreTemplate(t, dbPath)
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Defaults()
	cfg.Git.Worktrees = true
	cfg.Git.WorktreeRoot = root
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	t.Cleanup(o.Close)
	ctx := context.Background()
	const id = "tsk_persist_fail_wt"
	task := model.Task{
		ID: id, Title: "Fail before persist", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	att := &startAttempt{cancel: func() {}}
	// The queue loop New started reads o.starting under o.mu.
	o.mu.Lock()
	o.starting[id] = att
	o.mu.Unlock()
	run := o.newStartRun(task, 1, nil, nil, time.Now().UTC())
	if err := o.startCreateRun(ctx, task, att, &run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	task.Status = model.TaskStarting

	// Closing SQLite after the run row exists makes the narrow worktree write
	// fail for a reason other than cancellation.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	persistErr := o.prepareWorktree(ctx, &task, &run, att)
	if persistErr == nil || !strings.Contains(persistErr.Error(), "database is closed") {
		t.Fatalf("prepareWorktree error = %v, want a database write failure", persistErr)
	}
	wtPath := filepath.Join(root, id)
	if worktreeExists(wtPath) {
		t.Fatalf("failed worktree persist left checkout %s behind", wtPath)
	}
	if run.WorktreePath != "" || run.Branch != "" || run.BaseCommit != "" || run.BaseBranch != "" {
		t.Fatalf("failed persist left worktree fields on the run: %+v", run)
	}

	// Reopen the database and follow the real failStart path. Its full-row run
	// update must not record the path after the narrow write failed. The
	// background loops New started still read o.st, so the check runs on a
	// second orchestrator built on the reopened store instead of swapping it.
	verify, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = verify.Close() })
	fail := New(Deps{Config: cfg, Store: verify, Bus: events.New()})
	t.Cleanup(fail.Close)
	fail.mu.Lock()
	fail.starting[id] = att
	fail.mu.Unlock()
	if _, err := fail.failStart(ctx, &task, run, att, "create worktree: persist failed", persistErr); err == nil {
		t.Fatal("failStart returned no persistence error")
	}
	persisted, err := verify.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.WorktreePath != "" || persisted.Branch != "" ||
		persisted.BaseCommit != "" || persisted.BaseBranch != "" {
		t.Fatalf("failStart recorded an unrecorded worktree: %+v", persisted)
	}
}

func TestWorktreeCallerCancellationDuringCreateAllowsRetry(t *testing.T) {
	repo := newGitRepo(t)
	createdPath, _, release := pauseGitAfterWorktreeAdd(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_cancel_caller"
	const title = "Caller cancellation"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: title, Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	startCtx, cancelStart := context.WithCancel(ctx)
	type startResult struct {
		view *model.TaskView
		err  error
	}
	started := make(chan startResult, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		view, err := o.StartTask(startCtx, id)
		started <- startResult{view: view, err: err}
	}()
	t.Cleanup(func() {
		release()
		select {
		case <-done:
		case <-time.After(testWaitBound(t)):
			t.Error("StartTask did not return after releasing worktree creation")
		}
	})

	waitForTestFile(t, createdPath)
	cancelStart()
	release()
	var result startResult
	select {
	case result = <-started:
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return after caller cancellation")
	}
	if result.err != nil && !errors.Is(result.err, context.Canceled) {
		t.Fatalf("cancelled StartTask error = %v, want context cancellation", result.err)
	}
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStopped {
		t.Fatalf("cancelled task status = %s, want stopped", task.Status)
	}
	wtPath := filepath.Join(root, id)
	if worktreeExists(wtPath) {
		t.Fatalf("cancelled start left worktree %s behind", wtPath)
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 0 {
		t.Fatalf("cancelled start created workspace(s): %v", cwds)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Status != model.RunEnded || runs[0].WorktreePath != "" {
		t.Fatalf("cancelled runs = %+v, want one ended run without a worktree", runs)
	}

	// The branch survives cleanup, so a later retry can recreate the checkout
	// at the same deterministic path and finish starting.
	retried, err := o.RetryTask(ctx, id)
	if err != nil {
		t.Fatalf("RetryTask after caller cancellation: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	if retried.Run == nil || retried.Run.WorktreePath != wtPath {
		t.Fatalf("retry run = %+v, want worktree %q", retried.Run, wtPath)
	}
	if !strings.HasPrefix(retried.Run.Branch, "caller-cancellation-") {
		t.Fatalf("retry branch = %q", retried.Run.Branch)
	}
	cwds := fake.workspaceCwds()
	if len(cwds) != 1 || cwds[0] != wtPath {
		t.Fatalf("retry workspace cwd = %v, want %q", cwds, wtPath)
	}
}

func TestWorktreeCancelledDirtyCheckoutRecordsCleanupFailure(t *testing.T) {
	repo := newGitRepo(t)
	hooksDir := t.TempDir()
	hook := "#!/bin/sh\nprintf 'dirty\\n' > post-checkout-dirty.txt\n"
	if err := os.WriteFile(filepath.Join(hooksDir, "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "config", "core.hooksPath", hooksDir)
	createdPath, _, release := pauseGitAfterWorktreeAdd(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_cancel_dirty_wt"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Stop with dirty checkout", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	var startView *model.TaskView
	var startErr error
	started := make(chan struct{})
	go func() {
		defer close(started)
		startView, startErr = o.StartTask(ctx, id)
	}()
	t.Cleanup(func() {
		release()
		select {
		case <-started:
		case <-time.After(testWaitBound(t)):
			t.Error("StartTask did not return after releasing worktree creation")
		}
	})

	waitForTestFile(t, createdPath)
	view, err := o.StopTask(ctx, id)
	if err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if view.Status != model.TaskStopped {
		t.Fatalf("task status = %s, want stopped", view.Status)
	}
	release()
	select {
	case <-started:
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return after cancellation")
	}
	if startErr != nil {
		t.Fatalf("StartTask: %v", startErr)
	}
	if startView == nil || startView.Status != model.TaskStopped {
		t.Fatalf("start result = %+v, want stopped task", startView)
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 0 {
		t.Fatalf("cancelled start created workspace(s): %v", cwds)
	}

	wtPath := filepath.Join(root, id)
	if !worktreeExists(wtPath) {
		t.Fatalf("dirty checkout %s was removed", wtPath)
	}
	if _, err := os.Stat(filepath.Join(wtPath, "post-checkout-dirty.txt")); err != nil {
		t.Fatalf("post-checkout hook did not dirty the checkout: %v", err)
	}
	evs, err := st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cleanupFailure *model.TimelineEvent
	for i := range evs {
		if evs[i].Type == "worktree.cleanup_failed" {
			if cleanupFailure != nil {
				t.Fatal("recorded more than one worktree.cleanup_failed event")
			}
			cleanupFailure = &evs[i]
		}
	}
	if cleanupFailure == nil {
		t.Fatal("missing worktree.cleanup_failed timeline event")
	}
	if cleanupFailure.Payload["path"] != wtPath {
		t.Fatalf("cleanup failure path = %v, want %s", cleanupFailure.Payload["path"], wtPath)
	}
	message, _ := cleanupFailure.Payload["error"].(string)
	if !strings.Contains(message, "uncommitted changes") {
		t.Fatalf("cleanup failure error = %q, want dirty checkout diagnostic", message)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Status != model.RunEnded || runs[0].WorktreePath != "" {
		t.Fatalf("cancelled runs = %+v, want one ended run without a worktree", runs)
	}
}

func TestWorktreeRetryAdoptsUnrecordedCheckoutAfterRename(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_adopt_checkout"
	const title = "Recover unrecorded checkout"
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: title, Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskFailed, Worktree: true,
		Error: "previous start failed", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	ended := now
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_previous", TaskID: id, Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunEnded, ExitReason: "previous start failed",
		StartedAt: now, EndedAt: &ended, LastActivityAt: ended,
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate a process crash after Manager.Create returned but before
	// SetRunWorktree: the checkout exists, but no run row records its path.
	wt, err := o.wt.Create(ctx, repo, id, title)
	if err != nil {
		t.Fatalf("Create unrecorded checkout: %v", err)
	}
	// A task can be renamed after a failed attempt. The checkout's branch keeps
	// the original slug, but its immutable task-id suffix still owns the path.
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	task.Title = "Renamed after the crash"
	task.UpdatedAt = time.Now().UTC()
	if err := st.UpdateTask(ctx, *task); err != nil {
		t.Fatal(err)
	}
	if _, err := o.RetryTask(ctx, id); err != nil {
		t.Fatalf("RetryTask with unrecorded checkout: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	// Look the retry up by attempt, not through the returned view. The view's
	// run is LatestRun, which orders by wall-clock started_at first, so a
	// backward clock step between the fixture row and the retry surfaces the
	// previous attempt there instead.
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].ID != "run_previous" {
		t.Fatalf("runs = %+v, want the previous attempt and one retry", runs)
	}
	retry := runs[1]
	if retry.WorktreePath != wt.Path || retry.Branch != wt.Branch {
		t.Fatalf("retry run = %+v, want adopted checkout %+v", retry, wt)
	}
	if retry.BaseCommit != wt.BaseCommit || retry.BaseBranch != wt.BaseBranch {
		t.Fatalf("adopted base = %q/%q, want %q/%q",
			retry.BaseCommit, retry.BaseBranch, wt.BaseCommit, wt.BaseBranch)
	}
	cwds := fake.workspaceCwds()
	if len(cwds) != 1 || cwds[0] != wt.Path {
		t.Fatalf("retry workspace cwd = %v, want %q", cwds, wt.Path)
	}
}

func TestWorktreeCancellationAfterPersistStopsBeforeWorkspace(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_cancel_after_persist"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Cancel after persist", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	startCtx, cancel := context.WithCancel(ctx)
	previousHook := afterWorktreePersist
	afterWorktreePersist = cancel
	t.Cleanup(func() { afterWorktreePersist = previousHook })
	_, err := o.StartTask(startCtx, id)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled StartTask error = %v, want context cancellation", err)
	}
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStopped {
		t.Fatalf("task status = %s, want stopped", task.Status)
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 0 {
		t.Fatalf("workspace created after cancellation: %v", cwds)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].WorktreePath == "" {
		t.Fatalf("runs = %+v, want the persisted worktree", runs)
	}
	wtPath := runs[0].WorktreePath
	retried, err := o.RetryTask(ctx, id)
	if err != nil {
		t.Fatalf("RetryTask after post-persist cancellation: %v", err)
	}
	waitTaskStatus(t, st, id, model.TaskReview)
	if retried.Run == nil || retried.Run.WorktreePath != wtPath {
		t.Fatalf("retry run = %+v, want reused worktree %q", retried.Run, wtPath)
	}
	runs, err = st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].WorktreePath != wtPath || runs[1].WorktreePath != wtPath {
		t.Fatalf("retained checkout ownership = %+v, want both attempts linked to %q", runs, wtPath)
	}
}

func TestCloseWaitsForWorktreeCreationCleanup(t *testing.T) {
	repo := newGitRepo(t)
	createdPath, _, release := pauseGitAfterWorktreeAdd(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_close_during_create"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Close during create", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	started := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := o.StartTask(ctx, id)
		started <- err
	}()
	t.Cleanup(func() {
		release()
		select {
		case <-done:
		case <-time.After(testWaitBound(t)):
			t.Error("StartTask did not return after releasing worktree creation")
		}
	})
	waitForTestFile(t, createdPath)
	closed := make(chan struct{})
	go func() {
		o.Close()
		close(closed)
	}()
	deadline := time.Now().Add(testWaitBound(t))
	for !o.isClosed() {
		if time.Now().After(deadline) {
			t.Fatal("Close did not mark the orchestrator closed")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-closed:
		t.Fatal("Close returned while worktree creation was still running")
	case <-time.After(100 * time.Millisecond):
	}
	release()
	select {
	case <-closed:
	case <-time.After(testWaitBound(t)):
		t.Fatal("Close did not return after worktree creation finished")
	}
	select {
	case err := <-started:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("StartTask during Close error = %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return after Close")
	}
	task, err := st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStopped {
		t.Fatalf("task status after Close = %s, want stopped", task.Status)
	}
	if worktreeExists(filepath.Join(root, id)) {
		t.Fatal("Close left an unrecorded worktree behind")
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 0 {
		t.Fatalf("workspace created during Close: %v", cwds)
	}
}

// TestBeginShutdownCancelsStartInFlight covers a start from the UI, which runs
// inside its HTTP request: http.Server.Shutdown never cancels that request's
// context, so BeginShutdown alone, before Close, has to end the start and
// refuse new ones.
func TestBeginShutdownCancelsStartInFlight(t *testing.T) {
	repo := newGitRepo(t)
	createdPath, _, release := pauseGitAfterWorktreeAdd(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_shutdown_during_create"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Shutdown during create", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	createQueued(t, st, "tsk_shutdown_manual", repo, time.Now().UTC(), false, "")

	started := make(chan error, 1)
	go func() {
		// The request context of a start: Shutdown never cancels it.
		_, err := o.StartTask(ctx, id)
		started <- err
	}()
	t.Cleanup(release)
	waitForTestFile(t, createdPath)

	o.BeginShutdown()
	if o.isClosed() {
		t.Fatal("BeginShutdown closed the orchestrator; live runs must keep their transitions until Close")
	}
	if _, err := o.StartTask(ctx, "tsk_shutdown_manual"); !errors.Is(err, ErrConflict) {
		t.Fatalf("StartTask after BeginShutdown error = %v, want conflict", err)
	}
	// Queued only now: the scheduler runs all along, and on a busy machine the
	// worktree create above outlasts its tick, so it would rightly start a
	// task queued earlier.
	createQueued(t, st, "tsk_shutdown_auto", repo, time.Now().UTC(), true, "")
	queued, err := st.QueuedTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A pass that got past drainQueue's own check before BeginShutdown is
	// refused under the lock.
	admitted, stale, err := o.admitQueued(ctx, o.currentQueueEpoch(), queued, nil, nil, nil)
	if err != nil || stale || len(admitted) != 0 {
		t.Fatalf("queue admitted %d task(s) after BeginShutdown (stale %v, err %v)", len(admitted), stale, err)
	}
	o.drainQueue(ctx)
	o.mu.Lock()
	reserved := len(o.admitted)
	o.mu.Unlock()
	if reserved != 0 {
		t.Fatalf("queue holds %d reservation(s) after BeginShutdown", reserved)
	}

	release()
	select {
	case err := <-started:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("StartTask cancelled by BeginShutdown error = %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return after BeginShutdown and the worktree create finishing")
	}
	for id, want := range map[string]model.TaskStatus{
		id:                    model.TaskStopped,
		"tsk_shutdown_manual": model.TaskQueued,
		"tsk_shutdown_auto":   model.TaskQueued,
	} {
		task, err := st.GetTask(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != want {
			t.Fatalf("task %s status after BeginShutdown = %s, want %s", id, task.Status, want)
		}
	}
	if worktreeExists(filepath.Join(root, id)) {
		t.Fatal("cancelled start left an unrecorded worktree behind")
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 0 {
		t.Fatalf("workspace created after BeginShutdown: %v", cwds)
	}
}

func TestCancelledWorktreeCleanupFailureIsRecorded(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based cleanup failure requires a non-root Unix user")
	}
	repo := newGitRepo(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	readyPath := filepath.Join(binDir, "ready")
	releasePath := filepath.Join(binDir, "release")
	t.Setenv("PLATFORM_TEST_REAL_GIT", realGit)
	t.Setenv("PLATFORM_TEST_CLEANUP_READY", readyPath)
	t.Setenv("PLATFORM_TEST_CLEANUP_RELEASE", releasePath)
	t.Setenv("PLATFORM_TEST_FAIL_WORKTREE_REMOVE", "1")
	script := `#!/bin/sh
if [ "$1" = "-C" ] && [ "$3" = "worktree" ] && [ "$4" = "add" ]; then
  "$PLATFORM_TEST_REAL_GIT" "$@" || exit $?
  : > "$PLATFORM_TEST_CLEANUP_READY"
  while [ ! -f "$PLATFORM_TEST_CLEANUP_RELEASE" ]; do
    sleep 0.01
  done
  echo "add failed on purpose" >&2
  exit 1
fi
if [ "$1" = "-C" ] && [ "$3" = "worktree" ] && [ "$4" = "remove" ] && [ "$PLATFORM_TEST_FAIL_WORKTREE_REMOVE" = "1" ]; then
  echo "remove failed on purpose" >&2
  exit 1
fi
exec "$PLATFORM_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(binDir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_cleanup_failure_cancel"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Cleanup failure", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	startCtx, cancel := context.WithCancel(ctx)
	started := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := o.StartTask(startCtx, id)
		started <- err
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(releasePath, []byte("release"), 0o644)
		select {
		case <-done:
		case <-time.After(testWaitBound(t)):
			t.Error("StartTask did not return after releasing failed creation")
		}
	})
	waitForTestFile(t, readyPath)
	wtPath := filepath.Join(root, id)
	if err := os.Chmod(wtPath, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(wtPath, 0o755) })
	cancel()
	_ = os.WriteFile(releasePath, []byte("release"), 0o644)
	select {
	case err := <-started:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled StartTask error = %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return after failed creation")
	}
	events, err := st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Type != "worktree.create_failed" {
			continue
		}
		found = true
		if event.Payload["cancelled"] != true || !strings.Contains(fmt.Sprint(event.Payload["error"]), "remove failed on purpose") {
			t.Fatalf("cleanup failure event = %+v", event)
		}
	}
	if !found {
		t.Fatal("cancelled cleanup failure was not recorded on the timeline")
	}
	// Restore the wrapper and clean the fixture after proving the diagnostic.
	t.Setenv("PLATFORM_TEST_FAIL_WORKTREE_REMOVE", "")
	if err := os.Chmod(wtPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := o.wt.RemoveForce(ctx, repo, wtPath); err != nil {
		t.Fatalf("fixture cleanup: %v", err)
	}
}
