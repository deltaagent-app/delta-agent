//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

// movableTask stores a stopped task of project on runnerID whose run worked
// in a worktree the runner made for it in repo, with one commit on its
// branch, and the conversation it had: the brief, a reply, a follow-up and
// another reply.
func movableTask(t *testing.T, o *Orchestrator, projectID, runnerID, id, repo string) model.Run {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	task := model.Task{
		ID: id, ProjectID: projectID, Title: "Move " + id, Prompt: "make the widget blue", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskStopped, Worktree: true, RunnerID: runnerID,
		RunnerPool: strings.HasPrefix(id, "tsk_pooled"), CreatedAt: now, UpdatedAt: now,
	}
	if err := o.st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	wt, err := o.prepareRunnerWorktree(ctx, task)
	if err != nil {
		t.Fatalf("prepare the runner's worktree: %v", err)
	}
	writeTestFile(t, filepath.Join(wt.Path, "widget.txt"), "blue\n")
	gitRun(t, wt.Path, "add", ".")
	gitRun(t, wt.Path, "commit", "-q", "-m", "paint the widget")
	run := model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "runner:" + runnerID, AgentKind: "claude",
		AgentSessionID: "sess-on-" + runnerID, PromptDeliveryID: "dlv_1",
		Status: model.RunEnded, RunnerID: runnerID, WorktreePath: wt.Path, Branch: wt.Branch,
		BaseBranch: wt.BaseBranch, BaseCommit: wt.BaseCommit, StartedAt: now, LastActivityAt: now,
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	for _, m := range []model.Message{
		{Role: model.RoleUser, Kind: model.KindText, Content: "Project context.\n\n---\n\nmake the widget blue"},
		{Role: model.RoleAssistant, Kind: model.KindThinking, Content: "thinking about blue"},
		{Role: model.RoleAssistant, Kind: model.KindText, Content: "I painted the widget blue and committed it."},
		{Role: model.RoleUser, Kind: model.KindText, Content: "Now make the border dashed."},
		{Role: model.RoleAssistant, Kind: model.KindText, Content: "Working on the dashed border; not committed yet."},
	} {
		m.RunID = run.ID
		m.CreatedAt = now
		if _, err := o.st.AppendMessage(ctx, m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}
	return run
}

// moveDataDir gives o a data directory of its own, where a move stages its
// bundles.
func moveDataDir(t *testing.T, o *Orchestrator) {
	t.Helper()
	cfg := *o.conf()
	cfg.Storage.DataDir = t.TempDir()
	o.cfg.Store(&cfg)
}

func cloneRepo(t *testing.T, src string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "clone")
	gitRun(t, filepath.Dir(dir), "clone", "-q", src, dir)
	gitRun(t, dir, "config", "user.email", "test@example.com")
	gitRun(t, dir, "config", "user.name", "Delta Agent Test")
	return dir
}

// A task moves from one runner to another with its branch's commits and
// its checkout's uncommitted changes; the old checkout goes, its branch
// stays, and the next start is fresh with the conversation so far.
func TestMoveTaskBetweenRunnersCarriesBranchAndChanges(t *testing.T) {
	o, st := newTestOrchestrator(t)
	moveDataDir(t, o)
	ctx := context.Background()
	runnerA, _ := connectTestRunner(t, o, "box-a", nil)
	runnerB, _ := connectTestRunner(t, o, "box-b", nil)
	repoA := newGitRepo(t)
	repoB := cloneRepo(t, repoA)
	project, err := st.CreateProject(ctx, model.Project{Name: "moving", Path: t.TempDir(), RunnerID: runnerA, RunnerPath: repoA})
	if err != nil {
		t.Fatal(err)
	}
	src := movableTask(t, o, project.ID, runnerA, "tsk_mover1", repoA)
	writeTestFile(t, filepath.Join(src.WorktreePath, "border.txt"), "dashed\n")
	writeTestFile(t, filepath.Join(src.WorktreePath, "a.txt"), "one, edited\n")
	head := strings.TrimSpace(gitOutput(t, src.WorktreePath, "rev-parse", "HEAD"))

	if _, err := o.moveTask(ctx, "tsk_mover1", MoveTaskInput{RunnerID: runnerA}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a move to the machine it is on = %v, want ErrInvalid", err)
	}
	to, err := o.moveTask(ctx, "tsk_mover1", MoveTaskInput{RunnerID: runnerB, RepoPath: repoB})
	if err != nil {
		t.Fatalf("moveTask: %v", err)
	}
	if to != "box-b" {
		t.Fatalf("moved to %q", to)
	}
	task, err := st.GetTask(ctx, "tsk_mover1")
	if err != nil {
		t.Fatal(err)
	}
	if task.RunnerID != runnerB || task.RepoPath != repoB || task.Status != model.TaskStopped {
		t.Fatalf("task = runner %s repo %s status %s", task.RunnerID, task.RepoPath, task.Status)
	}
	runs, err := st.ListRuns(ctx, "tsk_mover1")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("runs = %d, want the old one and the move", len(runs))
	}
	moved := runs[1]
	if moved.ExitReason != model.RunExitMoved || moved.Status != model.RunEnded || moved.RunnerID != runnerB ||
		moved.Branch != src.Branch || moved.BaseCommit != src.BaseCommit || moved.AgentSessionID != "" {
		t.Fatalf("move run = %+v", moved)
	}
	dataB := o.runnerConn(runnerB).hello.DataDir
	if !worktree.Within(filepath.Join(dataB, "worktrees"), moved.WorktreePath) {
		t.Fatalf("new checkout %s is not B's (%s)", moved.WorktreePath, dataB)
	}
	// The commit and the uncommitted changes arrived; the changes are still
	// uncommitted.
	if got := strings.TrimSpace(gitOutput(t, moved.WorktreePath, "rev-parse", "HEAD")); got != head {
		t.Fatalf("B's HEAD = %s, want %s", got, head)
	}
	status := gitOutput(t, moved.WorktreePath, "status", "--porcelain")
	if !strings.Contains(status, " M a.txt") || !strings.Contains(status, "?? border.txt") {
		t.Fatalf("B's checkout status = %q", status)
	}
	// A's checkout is gone, its branch kept.
	if _, err := os.Stat(src.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("A's checkout is still there: %v", err)
	}
	if got := strings.TrimSpace(gitOutput(t, repoA, "rev-parse", "refs/heads/"+src.Branch)); got != head {
		t.Fatalf("A's branch = %s, want it kept at %s", got, head)
	}
	ev := runnerEvent(t, o, "tsk_mover1", "task.moved")
	if ev == nil || ev["to"] != "box-b" || ev["from"] != "box-a" || ev["changes"] != true ||
		ev["old_checkout"] != "removed" || ev["branch"] != src.Branch {
		t.Fatalf("task.moved = %v", ev)
	}
	if n, ok := ev["commits"].(float64); !ok || n != 1 {
		t.Fatalf("task.moved commits = %v, want 1", ev["commits"])
	}

	// The handoff: the conversation without the brief or thinking, and
	// where the work is.
	h := moved.Handoff
	for _, want := range []string{
		"moved from box-a to box-b", "branch " + src.Branch, "uncommitted changes",
		"I painted the widget blue", "Now make the border dashed.", "Working on the dashed border",
	} {
		if !strings.Contains(h, want) {
			t.Fatalf("handoff lacks %q:\n%s", want, h)
		}
	}
	if strings.Contains(h, "Project context.") || strings.Contains(h, "thinking about blue") {
		t.Fatalf("handoff repeats the brief or the thinking:\n%s", h)
	}
	// The next start is fresh and carries it; nothing resumes A's session.
	if got := moveHandoff(runs); got != h {
		t.Fatalf("moveHandoff = %q", got)
	}
	if resumeCandidate(*task, runs, startOptions{Resume: true}) != nil {
		t.Fatal("a moved task would resume a session from another machine")
	}
	next := o.newStartRun(*task, 3, &moved, nil, time.Now().UTC())
	if next.WorktreePath != moved.WorktreePath || next.Branch != src.Branch {
		t.Fatalf("next run works in %q on %q, want the moved checkout", next.WorktreePath, next.Branch)
	}
	// Its diff is B's checkout's, at once.
	diff, err := o.TaskDiff(ctx, "tsk_mover1")
	if err != nil {
		t.Fatalf("TaskDiff: %v", err)
	}
	if diff.WorktreePath != moved.WorktreePath {
		t.Fatalf("diff of %s, want %s", diff.WorktreePath, moved.WorktreePath)
	}
}

// A runner that is away cannot hand over the branch: the move is refused
// unless asked to go without it, and then the branch stays behind.
func TestMoveTaskFromRunnerThatIsAway(t *testing.T) {
	o, st := newTestOrchestrator(t)
	moveDataDir(t, o)
	o.wt = worktree.New(t.TempDir())
	ctx := context.Background()
	runnerA, disconnect := connectTestRunner(t, o, "gone", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "home", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	src := movableTask(t, o, project.ID, runnerA, "tsk_mover2", repo)
	disconnect()

	_, err = o.moveTask(ctx, "tsk_mover2", MoveTaskInput{})
	var away *MoveSourceAwayError
	if !errors.As(err, &away) || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("moveTask from an offline runner = %v, want MoveSourceAwayError", err)
	}
	if task, _ := st.GetTask(ctx, "tsk_mover2"); task.RunnerID != runnerA {
		t.Fatalf("a refused move changed the task's runner to %q", task.RunnerID)
	}
	if _, err := o.moveTask(ctx, "tsk_mover2", MoveTaskInput{WithoutBranch: true}); err != nil {
		t.Fatalf("moveTask without the branch: %v", err)
	}
	task, err := st.GetTask(ctx, "tsk_mover2")
	if err != nil {
		t.Fatal(err)
	}
	if task.RunnerID != "" || task.RepoPath != repo {
		t.Fatalf("task = runner %q repo %q, want this server in %s", task.RunnerID, task.RepoPath, repo)
	}
	run, err := st.LatestRun(ctx, "tsk_mover2")
	if err != nil {
		t.Fatal(err)
	}
	if run.ExitReason != model.RunExitMoved || run.WorktreePath != "" {
		t.Fatalf("move run = %+v, want no checkout", run)
	}
	if !strings.Contains(run.Handoff, "stayed on gone") {
		t.Fatalf("handoff does not say the work stayed behind:\n%s", run.Handoff)
	}
	ev := runnerEvent(t, o, "tsk_mover2", "task.moved")
	if ev == nil || ev["branch_left"] != "runner_offline" || ev["branch"] != src.Branch {
		t.Fatalf("task.moved = %v", ev)
	}
}

// A live task is not moved, nor is one on a runner that cannot take it.
func TestMoveTaskRefusals(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "refusals", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	liveTask(t, o, project.ID, "", "tsk_live", repo)
	runner, disconnect := connectTestRunner(t, o, "spare", nil)
	if _, err := o.moveTask(ctx, "tsk_live", MoveTaskInput{RunnerID: runner}); !errors.Is(err, ErrConflict) {
		t.Fatalf("moving a running task = %v, want ErrConflict", err)
	}
	createTestTask(t, st, "tsk_idle", model.TaskFailed)
	if _, err := o.moveTask(ctx, "tsk_idle", MoveTaskInput{RunnerID: "rnr_missing"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("moving to an unknown runner = %v, want ErrInvalid", err)
	}
	disconnect()
	var offline *RunnerOfflineError
	if _, err := o.moveTask(ctx, "tsk_idle", MoveTaskInput{RunnerID: runner}); !errors.As(err, &offline) {
		t.Fatalf("moving to an offline runner = %v, want RunnerOfflineError", err)
	}
	old, _ := connectTestRunner(t, o, "old", func(h *tunnel.Hello) { h.Features = nil })
	var unsupported *RunnerUnsupportedError
	if _, err := o.moveTask(ctx, "tsk_idle", MoveTaskInput{RunnerID: old}); !errors.As(err, &unsupported) {
		t.Fatalf("moving to a runner without the move feature = %v, want RunnerUnsupportedError", err)
	}
}

// Back on this server the moved task starts a fresh agent in the moved
// checkout, and its brief carries the conversation so far.
func TestMoveTaskToServerStartsFreshWithConversation(t *testing.T) {
	root := filepath.Join(t.TempDir(), "worktrees")
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
		c.Storage.DataDir = t.TempDir()
	})
	ctx := context.Background()
	runnerA, _ := connectTestRunner(t, o, "box-a", nil)
	repoA := newGitRepo(t)
	repoHere := cloneRepo(t, repoA)
	project, err := st.CreateProject(ctx, model.Project{Name: "home", Path: repoHere, RunnerID: runnerA, RunnerPath: repoA})
	if err != nil {
		t.Fatal(err)
	}
	src := movableTask(t, o, project.ID, runnerA, "tsk_mover3", repoA)

	view, err := o.MoveTask(ctx, "tsk_mover3", MoveTaskInput{})
	if err != nil {
		t.Fatalf("MoveTask: %v", err)
	}
	if view.RunnerID != "" || view.RepoPath != repoHere {
		t.Fatalf("task = runner %q repo %q", view.RunnerID, view.RepoPath)
	}
	waitTaskStatus(t, st, "tsk_mover3", model.TaskReview)
	runs, err := st.ListRuns(ctx, "tsk_mover3")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 {
		t.Fatalf("runs = %d, want the old one, the move and the new start", len(runs))
	}
	moved, run := runs[1], runs[2]
	if run.Resumed || run.RunnerID != "" || run.WorktreePath != moved.WorktreePath || run.Branch != src.Branch {
		t.Fatalf("new run = %+v, want a fresh start in the moved checkout %s", run, moved.WorktreePath)
	}
	if !strings.HasPrefix(run.WorktreePath, root) {
		t.Fatalf("checkout %s is not under this server's worktree root %s", run.WorktreePath, root)
	}
	if run.Handoff == "" || run.Handoff != moved.Handoff {
		t.Fatal("the new run does not carry the move's handoff")
	}
	msgs, _, err := st.ListMessages(ctx, run.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	brief, said := "", false
	for _, m := range msgs {
		if m.Role == model.RoleUser && m.Kind == model.KindText && brief == "" {
			brief = m.Content
		}
		if m.Kind == model.KindStatus && strings.Contains(m.Content, "A new agent session starts on this server") {
			said = true
		}
	}
	if !said {
		t.Fatal("the new run's conversation does not say it started fresh after the move")
	}
	if !strings.Contains(brief, "make the widget blue") || !strings.Contains(brief, "Now make the border dashed.") ||
		!strings.Contains(brief, "moved from box-a to this server") {
		t.Fatalf("brief = %q, want the task and the conversation so far", brief)
	}
	if ev := runnerEvent(t, o, "tsk_mover3", "run.starting"); ev == nil {
		t.Fatal("no run.starting event")
	}
	// A later fresh start on this machine no longer repeats it.
	if got := moveHandoff(append(runs, model.Run{PromptDeliveryID: "dlv_2"})); got != "" {
		t.Fatalf("moveHandoff after a delivered brief = %q", got)
	}
}

func TestRenderHandoffKeepsTheNewestWithinBudget(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	createTestTask(t, st, "tsk_long", model.TaskStopped)
	now := time.Now().UTC()
	run := model.Run{ID: "run_long", TaskID: "tsk_long", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		text := strings.Repeat("x", 1500)
		if i == 39 {
			text = "the very last reply"
		}
		if _, err := st.AppendMessage(ctx, model.Message{RunID: run.ID, Role: model.RoleAssistant, Kind: model.KindText,
			Content: text, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	task, _ := st.GetTask(ctx, "tsk_long")
	h := o.renderHandoff(ctx, *task, []model.Run{run}, "a", "b", &run, nil)
	if len(h) > maxHandoffBytes {
		t.Fatalf("handoff is %d bytes, over %d", len(h), maxHandoffBytes)
	}
	if !strings.HasSuffix(h, "the very last reply") || !strings.Contains(h, "earlier messages left out") {
		t.Fatalf("handoff does not keep the newest and say what it left out:\n%s", h[len(h)-200:])
	}
	if got := o.renderHandoff(ctx, *task, nil, "a", "b", nil, nil); got != "" {
		t.Fatalf("a task that never ran has a handoff: %q", got)
	}
}

// A worktree the task continued in but did not make stays where it is: the
// move copies its branch and leaves the checkout alone.
func TestMoveTaskKeepsACheckoutItDidNotMake(t *testing.T) {
	o, st := newTestOrchestrator(t)
	moveDataDir(t, o)
	root := t.TempDir()
	o.wt = worktree.New(root)
	ctx := context.Background()
	runnerB, _ := connectTestRunner(t, o, "box-b", nil)
	repo := newGitRepo(t)
	repoB := cloneRepo(t, repo)
	project, err := st.CreateProject(ctx, model.Project{Name: "continued", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(root, "someone-elses")
	gitRun(t, repo, "worktree", "add", "-q", "-b", "feature/shared", shared)
	writeTestFile(t, filepath.Join(shared, "shared.txt"), "work\n")
	gitRun(t, shared, "add", ".")
	gitRun(t, shared, "commit", "-q", "-m", "shared work")
	base := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main"))
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_continued", ProjectID: project.ID, Title: "Continue", Prompt: "go on", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskStopped, Worktree: true, StartBranch: "feature/shared",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_continued", TaskID: "tsk_continued", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, WorktreePath: shared, Branch: "feature/shared", BaseBranch: "main",
		BaseCommit: base, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.moveTask(ctx, "tsk_continued", MoveTaskInput{RunnerID: runnerB, RepoPath: repoB}); err != nil {
		t.Fatalf("moveTask: %v", err)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("the continued worktree was removed: %v", err)
	}
	ev := runnerEvent(t, o, "tsk_continued", "task.moved")
	if ev == nil || ev["old_checkout"] != "kept" || ev["old_checkout_reason"] != "not_the_tasks" {
		t.Fatalf("task.moved = %v", ev)
	}
	run, err := st.LatestRun(ctx, "tsk_continued")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(gitOutput(t, run.WorktreePath, "log", "-1", "--format=%s")); got != "shared work" {
		t.Fatalf("B's checkout is at %q, want the branch's commit", got)
	}
}

// A task a pool placed on a runner is pinned to the machine it moves to:
// moved to this server, the queue does not place it on a runner again.
func TestMoveTaskPinsAPooledTask(t *testing.T) {
	o, st := newTestOrchestrator(t)
	moveDataDir(t, o)
	o.wt = worktree.New(t.TempDir())
	ctx := context.Background()
	runnerA, _ := connectTestRunner(t, o, "pool-a", nil)
	repo := newGitRepo(t)
	here := cloneRepo(t, repo)
	project, err := st.CreateProject(ctx, model.Project{Name: "pooled", Path: here})
	if err != nil {
		t.Fatal(err)
	}
	src := movableTask(t, o, project.ID, runnerA, "tsk_pooled", repo)
	task, err := st.GetTask(ctx, "tsk_pooled")
	if err != nil {
		t.Fatal(err)
	}
	if !task.RunnerPool {
		t.Fatal("the task is not pooled")
	}
	if _, err := o.moveTask(ctx, "tsk_pooled", MoveTaskInput{}); err != nil {
		t.Fatalf("moveTask: %v", err)
	}
	task, err = st.GetTask(ctx, "tsk_pooled")
	if err != nil {
		t.Fatal(err)
	}
	if task.RunnerPool || task.RunnerID != "" || onRunner(*task) {
		t.Fatalf("moved task = pool %v runner %q; want it pinned to this server", task.RunnerPool, task.RunnerID)
	}
	run, err := st.LatestRun(ctx, "tsk_pooled")
	if err != nil {
		t.Fatal(err)
	}
	if run.ExitReason != model.RunExitMoved || run.Branch != src.Branch || run.WorktreePath == "" {
		t.Fatalf("move run = %+v", run)
	}
}
