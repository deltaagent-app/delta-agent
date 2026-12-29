package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

func newPhase3Test(t *testing.T, mutate func(*config.Config)) (*Orchestrator, *store.Store, *resumeFakeHerdr) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	installFakeAgent(t, "claude")
	fake := newResumeFakeHerdr(t, false)
	st := newTestStore(t)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatalf("herdr.New: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.Herdr.Session = "test"
	cfg.UI.Notifications = false
	if mutate != nil {
		mutate(&cfg)
	}
	o := New(Deps{
		Config:     cfg,
		Store:      st,
		Bus:        events.New(),
		Herdr:      client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()}),
	})
	stubScratchpadCleanup(o)
	t.Cleanup(o.Close)
	return o, st, fake
}

func createQueued(t *testing.T, st *store.Store, id, repo string, created time.Time, auto bool, deps string) {
	t.Helper()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: "do " + id, RepoPath: repo, AgentKind: "claude",
		Status: model.TaskQueued, AutoStart: auto, DependsOn: deps,
		CreatedAt: created, UpdatedAt: created,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
}

// createModeTask queues a task of kind in mode.
func createModeTask(t *testing.T, o *Orchestrator, id, repo, kind, mode string) {
	t.Helper()
	if err := o.st.CreateTask(context.Background(), model.Task{ID: id, Title: id, Prompt: "do", RepoPath: repo,
		AgentKind: kind, Status: model.TaskQueued, PermissionMode: mode}); err != nil {
		t.Fatal(err)
	}
}

func wakeQueue(o *Orchestrator) {
	o.drainQueue(context.Background())
}

func TestQueueAdmitsOnePerGlobalSlot(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	repoA := t.TempDir()
	repoB := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_q_first", repoA, base, true, "")
	o.kickQueue()
	waitTaskStatus(t, st, "tsk_q_first", model.TaskReview)
	// A running task holds the only slot; a task in review would not.
	holdRunning(t, o, st, fake, "tsk_q_first")
	createQueued(t, st, "tsk_q_second", repoB, base.Add(time.Minute), true, "")

	// Force an evaluation while the first run still occupies the only slot.
	wakeQueue(o)
	second, err := o.GetTask(ctx, "tsk_q_second")
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if second.Status != model.TaskQueued {
		t.Fatalf("second status = %s, want queued", second.Status)
	}
	if second.QueuePosition != 1 {
		t.Fatalf("second queue position = %d, want 1", second.QueuePosition)
	}

	fake.setStatus("idle")
	if _, err := o.StopTask(ctx, "tsk_q_first"); err != nil {
		t.Fatalf("StopTask first: %v", err)
	}
	waitTaskStatus(t, st, "tsk_q_second", model.TaskReview)
	third, err := o.GetTask(ctx, "tsk_q_second")
	if err != nil {
		t.Fatal(err)
	}
	if third.QueuePosition != 0 {
		t.Fatalf("started task queue position = %d, want 0", third.QueuePosition)
	}
}

func TestQueuePerRepoLimitAllowsOtherRepos(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 1
	})
	ctx := context.Background()
	repoA := t.TempDir()
	repoB := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_ra1", repoA, base, true, "")
	createQueued(t, st, "tsk_rb1", repoB, base.Add(2*time.Minute), true, "")
	o.kickQueue()
	waitTaskStatus(t, st, "tsk_ra1", model.TaskReview)
	waitTaskStatus(t, st, "tsk_rb1", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_ra1", "tsk_rb1")

	createQueued(t, st, "tsk_ra2", repoA, base.Add(time.Minute), true, "")
	wakeQueue(o)
	second, err := o.GetTask(ctx, "tsk_ra2")
	if err != nil {
		t.Fatal(err)
	}
	if second.Status != model.TaskQueued {
		t.Fatalf("second task in a full repo = %s, want queued", second.Status)
	}
	if second.QueuePosition == 0 {
		t.Fatalf("per-repo-blocked task lost its queue position: %+v", second)
	}
}

func TestQueueDependencyGating(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	repo := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_dep", repo, base, false, "")
	createQueued(t, st, "tsk_child", repo, base.Add(time.Minute), true, "tsk_dep")

	wakeQueue(o)
	child, err := o.GetTask(ctx, "tsk_child")
	if err != nil {
		t.Fatal(err)
	}
	if child.Status != model.TaskQueued {
		t.Fatalf("child status = %s, want queued while dependency is open", child.Status)
	}
	if !strings.Contains(child.Warning, "waiting for dependency tsk_dep") {
		t.Fatalf("child warning = %q", child.Warning)
	}

	// A failed dependency keeps the child queued and changes the warning.
	if err := st.SetTaskStatus(ctx, "tsk_dep", model.TaskFailed, "boom"); err != nil {
		t.Fatal(err)
	}
	wakeQueue(o)
	child, err = o.GetTask(ctx, "tsk_child")
	if err != nil {
		t.Fatal(err)
	}
	if child.Status != model.TaskQueued {
		t.Fatalf("child status after failed dependency = %s, want queued", child.Status)
	}
	if !strings.Contains(child.Warning, "dependency tsk_dep failed") {
		t.Fatalf("failed dependency warning = %q", child.Warning)
	}

	// Completing the dependency releases the child.
	if err := st.SetTaskStatus(ctx, "tsk_dep", model.TaskDone, ""); err != nil {
		t.Fatal(err)
	}
	o.kickQueue()
	waitTaskStatus(t, st, "tsk_child", model.TaskReview)
}

func TestQueueStopQueuedTaskWins(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	repoA := t.TempDir()
	repoB := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_hold", repoA, base, true, "")
	o.kickQueue()
	waitTaskStatus(t, st, "tsk_hold", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_hold")
	createQueued(t, st, "tsk_waiting", repoB, base.Add(time.Minute), true, "")

	if _, err := o.StopTask(ctx, "tsk_waiting"); err != nil {
		t.Fatalf("StopTask queued: %v", err)
	}
	if _, err := o.StopTask(ctx, "tsk_hold"); err != nil {
		t.Fatalf("StopTask active: %v", err)
	}
	wakeQueue(o)
	time.Sleep(100 * time.Millisecond)
	wakeQueue(o)

	task, err := st.GetTask(ctx, "tsk_waiting")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskStopped {
		t.Fatalf("stopped queued task revived as %s", task.Status)
	}
	runs, err := st.ListRuns(ctx, "tsk_waiting")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 0 {
		t.Fatalf("stopped queued task got %d run(s)", len(runs))
	}
}

func TestManualStartRefusesWhenQueueFull(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	repo := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_owner", repo, base, true, "")
	o.kickQueue()
	waitTaskStatus(t, st, "tsk_owner", model.TaskReview)
	holdRunning(t, o, st, fake, "tsk_owner")

	createQueued(t, st, "tsk_manual", repo, base.Add(time.Minute), false, "")
	_, err := o.StartTask(ctx, "tsk_manual")
	var full *QueueFullError
	if !errors.As(err, &full) || !errors.Is(err, ErrConflict) {
		t.Fatalf("StartTask error = %v, want QueueFullError", err)
	}
	task, err := st.GetTask(ctx, "tsk_manual")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskQueued {
		t.Fatalf("manual task status = %s, want queued", task.Status)
	}

	// Once the owner's turn settles into review its slot is free again.
	settleReview(t, o, st, fake, "tsk_owner")
	if _, err := o.StartTask(ctx, "tsk_manual"); err != nil {
		t.Fatalf("StartTask with the owner in review: %v", err)
	}
	waitTaskStatus(t, st, "tsk_manual", model.TaskReview)
}

// holdRunning puts tasks whose turn already settled back into running, as a
// follow-up message does, and keeps the fake agent working so the sweep does
// not settle them again. Running tasks hold a queue slot.
//
// The fake agent settles a turn before the start call that launched it has
// returned, and that call's queue reservation is only released on return. It
// waits for the release first, so from here on only the task's status decides
// whether it holds a slot.
func holdRunning(t *testing.T, o *Orchestrator, st *store.Store, fake *resumeFakeHerdr, ids ...string) {
	t.Helper()
	for _, id := range ids {
		waitStartReleased(t, o, id)
	}
	fake.setStatus("working")
	for _, id := range ids {
		if err := o.transition(id, model.TaskRunning, model.RunRunning, ""); err != nil {
			t.Fatalf("transition %s to running: %v", id, err)
		}
		waitTaskStatus(t, st, id, model.TaskRunning)
	}
}

// waitStartReleased waits until no start attempt or scheduler reservation for
// the task is in flight, so the queue no longer counts it as starting.
func waitStartReleased(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		o.mu.Lock()
		_, admitted := o.admitted[id]
		_, starting := o.starting[id]
		o.mu.Unlock()
		if !admitted && !starting {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("start of %s still in flight (admitted %v, starting %v)", id, admitted, starting)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// settleReview ends a held turn: the agent goes idle and the task waits for
// review, which frees its queue slot.
func settleReview(t *testing.T, o *Orchestrator, st *store.Store, fake *resumeFakeHerdr, ids ...string) {
	t.Helper()
	fake.setStatus("idle")
	for _, id := range ids {
		if err := o.transition(id, model.TaskReview, model.RunRunning, ""); err != nil {
			t.Fatalf("transition %s to review: %v", id, err)
		}
		waitTaskStatus(t, st, id, model.TaskReview)
	}
}

// TestQueueReviewTaskFreesSlot is the slot rule end to end: a task waiting for
// review does not count against max_concurrent or max_per_repo, so queued work
// is admitted while it waits, and a follow-up that makes it active again takes
// the slot back so nothing new is admitted.
func TestQueueReviewTaskFreesSlot(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 1
	})
	ctx := context.Background()
	repo := t.TempDir()
	base := time.Now().UTC()
	createQueued(t, st, "tsk_rv_first", repo, base, true, "")
	createQueued(t, st, "tsk_rv_second", repo, base.Add(time.Minute), true, "")
	createQueued(t, st, "tsk_rv_third", repo, base.Add(2*time.Minute), true, "")

	o.kickQueue()
	waitTaskStatus(t, st, "tsk_rv_first", model.TaskReview)
	// The first task's run is still live, yet the same repo's next task starts.
	waitTaskStatus(t, st, "tsk_rv_second", model.TaskReview)
	first, err := o.GetTask(ctx, "tsk_rv_first")
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != model.TaskReview {
		t.Fatalf("first status = %s, want review", first.Status)
	}
	if run, err := st.LatestRun(ctx, "tsk_rv_first"); err != nil || run == nil || run.Status == model.RunEnded {
		t.Fatalf("first run = %+v (err %v), want a live run while in review", run, err)
	}
	waitTaskStatus(t, st, "tsk_rv_third", model.TaskReview)

	// A follow-up makes the first task active again: it takes the only slot,
	// so a newly queued task waits.
	holdRunning(t, o, st, fake, "tsk_rv_first")
	createQueued(t, st, "tsk_rv_fourth", repo, base.Add(3*time.Minute), true, "")
	wakeQueue(o)
	fourth, err := o.GetTask(ctx, "tsk_rv_fourth")
	if err != nil {
		t.Fatal(err)
	}
	if fourth.Status != model.TaskQueued {
		t.Fatalf("fourth status = %s, want queued while the first task is active", fourth.Status)
	}

	// Settling the turn frees the slot and kicks the scheduler.
	settleReview(t, o, st, fake, "tsk_rv_first")
	waitTaskStatus(t, st, "tsk_rv_fourth", model.TaskReview)
}

func TestCreateTaskFromTemplate(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	repo := t.TempDir()
	tpl, err := o.CreateTemplate(ctx, "", TemplateInput{
		Name:      ptr("Fix the tests"),
		Prompt:    ptr("Run the failing tests and fix them"),
		RepoPath:  ptr(repo),
		AgentKind: ptr("claude"),
		Worktree:  ptr(false),
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
	autostart := false
	view, err := o.CreateTask(ctx, CreateTaskInput{
		TemplateID: tpl.ID,
		Autostart:  &autostart,
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if view.Title != tpl.Name {
		t.Fatalf("title = %q, want template name %q", view.Title, tpl.Name)
	}
	if view.Prompt != tpl.Prompt {
		t.Fatalf("prompt = %q, want %q", view.Prompt, tpl.Prompt)
	}
	if view.RepoPath != repo || view.AgentKind != "claude" {
		t.Fatalf("filled task = %+v", view.Task)
	}
	if view.AutoStart || view.Worktree {
		t.Fatalf("autostart/worktree = %v/%v, want false/false", view.AutoStart, view.Worktree)
	}

	if _, err := o.CreateTask(ctx, CreateTaskInput{TemplateID: "tpl_missing", Prompt: "x", RepoPath: repo, AgentKind: "claude"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing template error = %v, want ErrInvalid", err)
	}
}

func ptr[T any](v T) *T { return &v }

func requireGitBinary(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func newGitRepo(t *testing.T) string {
	t.Helper()
	requireGitBinary(t)
	gitTemplateMu.Lock()
	defer gitTemplateMu.Unlock()
	if gitTemplate == "" {
		dir, err := os.MkdirTemp("", "orchestrator-git-template-*")
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if gitTemplate == "" { // a git command failed
				_ = os.RemoveAll(dir)
			}
		}()
		gitRun(t, dir, "init", "-b", "main")
		samples, err := filepath.Glob(filepath.Join(dir, ".git", "hooks", "*.sample"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range samples {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		gitRun(t, dir, "config", "user.email", "test@example.com")
		gitRun(t, dir, "config", "user.name", "Delta Agent Test")
		// A commit starts maintenance in the background, whose lock file can
		// vanish while the template, or a copy, is being copied or removed.
		gitRun(t, dir, "config", "maintenance.auto", "false")
		writeTestFile(t, filepath.Join(dir, "a.txt"), "one\n")
		gitRun(t, dir, "add", ".")
		gitRun(t, dir, "commit", "-m", "init")
		gitTemplate = dir
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(gitTemplate)); err != nil {
		t.Fatal(err)
	}
	// The copied index holds the times and inodes of the template's files.
	gitRun(t, dir, "update-index", "-q", "--refresh")
	return dir
}

// gitTemplate is a repository with one commit that newGitRepo copies: a copy
// is one git command where a new repository is five. TestMain removes it.
var (
	gitTemplateMu sync.Mutex
	gitTemplate   string
)

func removeGitTemplate() {
	gitTemplateMu.Lock()
	defer gitTemplateMu.Unlock()
	if gitTemplate != "" {
		_ = os.RemoveAll(gitTemplate)
	}
}

func TestWorktreeStartUsesWorktreeCwdAndResumeReusesIt(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_worktree", Title: "Fix the login bug", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	view, err := o.StartTask(ctx, "tsk_worktree")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run == nil || view.Run.WorktreePath == "" {
		t.Fatalf("run has no worktree: %+v", view.Run)
	}
	wtPath := view.Run.WorktreePath
	if wtPath != filepath.Join(root, "tsk_worktree") {
		t.Fatalf("worktree path = %q", wtPath)
	}
	if !strings.HasPrefix(view.Run.Branch, "fix-the-login-bug-") {
		t.Fatalf("branch = %q", view.Run.Branch)
	}
	if view.Run.BaseBranch != "main" || view.Run.BaseCommit == "" {
		t.Fatalf("base = %+v", view.Run)
	}
	cwds := fake.workspaceCwds()
	if len(cwds) != 1 || cwds[0] != wtPath {
		t.Fatalf("workspace cwd = %v, want %q", cwds, wtPath)
	}

	if _, err := o.StopTask(ctx, "tsk_worktree"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if _, err := o.RetryTask(ctx, "tsk_worktree"); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_worktree", model.TaskReview)
	runs, err := st.ListRuns(ctx, "tsk_worktree")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("runs = %d, want 2", len(runs))
	}
	if !runs[1].Resumed || runs[1].WorktreePath != wtPath {
		t.Fatalf("resumed run = %+v, want the same worktree %q", runs[1], wtPath)
	}
	cwds = fake.workspaceCwds()
	if len(cwds) != 2 || cwds[1] != wtPath {
		t.Fatalf("resumed workspace cwd = %v, want %q", cwds, wtPath)
	}
}

func TestWorktreeCancelledBetweenCreateAndPersistRemovesCheckout(t *testing.T) {
	repo := newGitRepo(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	createdPath := filepath.Join(binDir, "created")
	releasePath := filepath.Join(binDir, "release")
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

	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	const id = "tsk_cancel_wt"
	const title = "Stop before persist"
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: title, Prompt: "do the thing",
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
	release := func() { _ = os.WriteFile(releasePath, []byte("release"), 0o644) }
	t.Cleanup(func() {
		release()
		select {
		case <-started:
		case <-time.After(testWaitBound(t)):
			t.Error("StartTask did not return after releasing worktree creation")
		}
	})

	// The wrapper pauses after git has created the checkout and branch but
	// before Manager.Create returns, so persistence cannot have started yet.
	deadline := time.Now().Add(testWaitBound(t))
	for {
		if _, err := os.Stat(createdPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worktree creation did not reach the cancellation window")
		}
		time.Sleep(5 * time.Millisecond)
	}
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
	if worktreeExists(wtPath) {
		t.Fatalf("cancelled start left worktree %s behind", wtPath)
	}
	runs, err := st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 {
		t.Fatalf("runs = %d, want 1", len(runs))
	}
	if runs[0].Status != model.RunEnded || runs[0].WorktreePath != "" || runs[0].Branch != "" {
		t.Fatalf("cancelled run = %+v, want ended with no persisted worktree", runs[0])
	}
	branchOut, err := exec.Command(realGit, "-C", repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/").Output()
	if err != nil {
		t.Fatalf("list branches: %v", err)
	}
	if !strings.Contains(string(branchOut), "stop-before-persist-") {
		t.Fatalf("cancelled start did not keep its branch: %q", branchOut)
	}
	worktreesOut, err := exec.Command(realGit, "-C", repo, "worktree", "list", "--porcelain").Output()
	if err != nil {
		t.Fatalf("list worktrees: %v", err)
	}
	if strings.Contains(string(worktreesOut), "worktree "+wtPath+"\n") {
		t.Fatalf("cancelled worktree is still registered:\n%s", worktreesOut)
	}

	// The deterministic path is available to a retry, which reattaches to the
	// branch that cleanup deliberately preserved.
	again, err := o.wt.Create(ctx, repo, id, title)
	if err != nil {
		t.Fatalf("recreate worktree after cancelled start: %v", err)
	}
	if !strings.HasPrefix(again.Branch, "stop-before-persist-") {
		t.Fatalf("recreated branch = %q", again.Branch)
	}
	if err := o.wt.Remove(ctx, repo, again.Path); err != nil {
		t.Fatalf("remove recreated worktree: %v", err)
	}
}

func TestFreshRetryReusesSurvivingWorktree(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_fresh_wt", Title: "Fresh retry", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	first, err := o.StartTask(ctx, "tsk_fresh_wt")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	wtPath := first.Run.WorktreePath
	if wtPath == "" {
		t.Fatal("first run has no worktree")
	}
	runs, err := st.ListRuns(ctx, "tsk_fresh_wt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.StopTask(ctx, "tsk_fresh_wt"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	// Remove the session id after the stop (the live run's in-memory copy owns
	// it until the run ends) so Retry cannot resume and takes the fresh path.
	ended, err := st.GetRun(ctx, runs[0].ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	ended.AgentSessionID = ""
	if err := st.UpdateRun(ctx, *ended); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if _, err := o.RetryTask(ctx, "tsk_fresh_wt"); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_fresh_wt", model.TaskReview)
	runs, err = st.ListRuns(ctx, "tsk_fresh_wt")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[1].Resumed {
		t.Fatalf("runs = %+v, want a fresh second attempt", runs)
	}
	if runs[1].WorktreePath != wtPath {
		t.Fatalf("fresh retry worktree = %q, want %q", runs[1].WorktreePath, wtPath)
	}
	cwds := fake.workspaceCwds()
	if len(cwds) != 2 || cwds[1] != wtPath {
		t.Fatalf("fresh retry cwd = %v, want %q", cwds, wtPath)
	}
}

func TestResumeWithoutWorktreeCreatesANewOne(t *testing.T) {
	repo := newGitRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_recreate", Title: "Recreate worktree", Prompt: "do the thing",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	first, err := o.StartTask(ctx, "tsk_recreate")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	wtPath := first.Run.WorktreePath
	if err := os.RemoveAll(wtPath); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StopTask(ctx, "tsk_recreate"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	if _, err := o.RetryTask(ctx, "tsk_recreate"); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_recreate", model.TaskReview)
	runs, err := st.ListRuns(ctx, "tsk_recreate")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || !runs[1].Resumed || runs[1].WorktreePath != wtPath {
		t.Fatalf("runs = %+v", runs)
	}
	if !worktreeExists(wtPath) {
		t.Fatalf("worktree %s was not recreated", wtPath)
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 2 || cwds[1] != wtPath {
		t.Fatalf("cwds = %v, want %q", cwds, wtPath)
	}
}

func worktreeExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func TestWorktreeDirtyCheckoutIsWarnedNotFatal(t *testing.T) {
	repo := newGitRepo(t)
	// Leave an uncommitted change in the main checkout.
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = t.TempDir()
	})
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_dirty", Title: "Dirty repo", Prompt: "do it",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	view, err := o.StartTask(ctx, "tsk_dirty")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Status == model.TaskFailed {
		t.Fatalf("dirty checkout failed the start: %+v", view)
	}
	msgs, _, err := st.ListMessages(ctx, view.Run.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, m := range msgs {
		if strings.Contains(m.Content, "uncommitted changes") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no dirty-checkout warning in conversation: %+v", msgs)
	}
}

func TestWorktreeCreateFailureFailsStart(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = t.TempDir()
	})
	ctx := context.Background()
	repo := t.TempDir() // not a git repository
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_notgit", Title: "Not git", Prompt: "do it",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	_, err := o.StartTask(ctx, "tsk_notgit")
	if err == nil || !strings.Contains(err.Error(), "create worktree") {
		t.Fatalf("StartTask error = %v, want a worktree failure", err)
	}
	if len(fake.workspaceCwds()) != 0 {
		t.Fatalf("workspace was created before the worktree failed: %v", fake.workspaceCwds())
	}
	task, err := st.GetTask(ctx, "tsk_notgit")
	if err != nil {
		t.Fatal(err)
	}
	if task.Status != model.TaskFailed || !strings.Contains(task.Error, "create worktree") {
		t.Fatalf("task = %+v, want failed with a worktree reason", task)
	}
}

func TestNeedsInputNotification(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.UI.Notifications = true
	})
	fake.setStatus("blocked")
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_notify", Title: "Needs approval", Prompt: "do it",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskQueued,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(ctx, "tsk_notify"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	deadline := time.Now().Add(testWaitBound(t))
	for {
		calls := fake.notificationCalls()
		if len(calls) > 0 {
			if calls[0].Title != "Needs approval" || calls[0].Sound != "request" {
				t.Fatalf("notification = %+v", calls[0])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("needs_input did not raise a notification")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSearchAssemblesTaskViews(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_search", Title: "Investigate flaky tests", Prompt: "please investigate",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskQueued,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	res, err := o.Search(ctx, "", "flaky", 0)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(res.Tasks) != 1 || res.Tasks[0].ID != "tsk_search" {
		t.Fatalf("tasks = %+v", res.Tasks)
	}
	if res.Tasks[0].QueuePosition != 1 {
		t.Fatalf("search queue position = %d, want 1", res.Tasks[0].QueuePosition)
	}
	if res.Messages == nil {
		t.Fatal("messages must be an empty array, not null")
	}
	blank, err := o.Search(ctx, "", "", 0)
	if err != nil || len(blank.Tasks)+len(blank.Messages) != 0 {
		t.Fatalf("blank search = %+v, %v", blank, err)
	}
}
