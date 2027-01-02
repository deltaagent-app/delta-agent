//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runner"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
	"deltaagent.app/delta-agent/internal/worktree"
)

// connectTestRunner registers a runner and connects a real one to o: the
// runner's own handler served over a real tunnel on a loopback socket, as
// `delta-agent runner` would be. hello, when set, changes what it announces.
// The runner's git, checks and files are this machine's, under paths the
// test chooses. It returns the runner's id and a func that disconnects it.
func connectTestRunner(t *testing.T, o *Orchestrator, name string, hello func(*tunnel.Hello)) (string, func()) {
	t.Helper()
	return connectTestRunnerWith(t, o, name, testRunnerOptions{hello: hello})
}

// testRunnerOptions change what connectTestRunnerWith connects.
type testRunnerOptions struct {
	// hello, when set, changes what the runner announces.
	hello func(*tunnel.Hello)
	// wrap, when set, stands between the tunnel and the runner's handler:
	// a test fakes some of the runner's operations there.
	wrap func(http.Handler) http.Handler
	// facts asks the runner for its machine, as ConnectRunner does.
	facts bool
	// dataDir, when set, is the runner's data directory instead of the
	// test's own temporary folder.
	dataDir string
	// id, when set, connects that registered runner again instead of
	// registering a new one.
	id string
}

// connectTestRunnerAs connects the registered runner id again, as a
// runner that comes back does.
func connectTestRunnerAs(t *testing.T, o *Orchestrator, id, name string) (string, func()) {
	t.Helper()
	return connectTestRunnerWith(t, o, name, testRunnerOptions{id: id})
}

// withoutEngine is a runner's handler that looks for no container engine:
// asking Podman leaves files in the home folder that a test cannot remove.
func withoutEngine(own http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == runnerapi.PathSandboxReport {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.SandboxReport{Problem: "no container engine in this test"})
			return
		}
		own.ServeHTTP(w, req)
	})
}

// connectTestRunnerWith is connectTestRunner with opts.
func connectTestRunnerWith(t *testing.T, o *Orchestrator, name string, opts testRunnerOptions) (string, func()) {
	t.Helper()
	hello := opts.hello
	ctx := context.Background()
	id := opts.id
	if id == "" {
		created, err := o.CreateRunner(ctx, RunnerInput{Name: strp(name)})
		if err != nil {
			t.Fatalf("CreateRunner: %v", err)
		}
		id = created.Runner.ID
	}
	dataDir := opts.dataDir
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	r, err := runner.New(runner.Options{
		ServerURL: "http://127.0.0.1:1", Token: "plr_test", Name: name, DataDir: dataDir,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	t.Cleanup(r.Close)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	serverSide, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	runnerSide, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	sctx, stopServe := context.WithCancel(context.Background())
	served := make(chan struct{})
	handler := withoutEngine(r.Handler())
	if opts.wrap != nil {
		handler = opts.wrap(handler)
	}
	go func() {
		_ = tunnel.Serve(sctx, runnerSide, handler)
		close(served)
	}()
	peer := tunnel.NewPeer(serverSide)
	h := r.Hello()
	if hello != nil {
		hello(&h)
	}
	rctx, rcancel := context.WithCancel(context.Background())
	rc := &runnerConn{
		id: id, hello: h, peer: peer, api: runnerapi.Client{HTTP: peer.Client()},
		connectedAt: time.Now(), ctx: rctx, cancel: rcancel,
	}
	if opts.facts {
		var f runnerapi.Facts
		if err := rc.api.Call(ctx, runnerapi.PathSysFacts, nil, &f); err != nil {
			t.Fatalf("runner facts: %v", err)
		}
		rc.facts = &f
	}
	o.runnersMu.Lock()
	o.runnerConns[id] = rc
	o.runnersMu.Unlock()
	disconnected := false
	disconnect := func() {
		if disconnected {
			return
		}
		disconnected = true
		o.runnersMu.Lock()
		delete(o.runnerConns, id)
		o.runnersMu.Unlock()
		rcancel()
		_ = peer.Close()
		stopServe()
		<-served
	}
	t.Cleanup(disconnect)
	return id, disconnect
}

// runnerWorktreeTask stores a reviewed task of project on runnerID whose run
// worked in a worktree the runner made for it in repo, with one commit on
// its branch.
func runnerWorktreeTask(t *testing.T, o *Orchestrator, projectID, runnerID, id, repo string) model.Run {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	task := model.Task{
		ID: id, ProjectID: projectID, Title: "Ship " + id, Prompt: "ship it", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskReview, Worktree: true, RunnerID: runnerID,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := o.st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	wt, err := o.prepareRunnerWorktree(ctx, task)
	if err != nil {
		t.Fatalf("prepare the runner's worktree: %v", err)
	}
	if !worktree.Within(filepath.Join(o.runnerConn(runnerID).hello.DataDir, "worktrees"), wt.Path) {
		t.Fatalf("worktree %s is not under the runner's data dir %s", wt.Path, o.runnerConn(runnerID).hello.DataDir)
	}
	writeTestFile(t, filepath.Join(wt.Path, id+".txt"), "work of "+id+"\n")
	gitRun(t, wt.Path, "add", ".")
	gitRun(t, wt.Path, "commit", "-q", "-m", "work of "+id)
	run := model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "runner:" + runnerID, AgentKind: "claude",
		Status: model.RunEnded, RunnerID: runnerID, WorktreePath: wt.Path, Branch: wt.Branch,
		BaseBranch: wt.BaseBranch, BaseCommit: wt.BaseCommit, StartedAt: now, LastActivityAt: now,
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return run
}

// liveTask stores an active task with a live run in repo on runnerID ("" is
// this machine).
func liveTask(t *testing.T, o *Orchestrator, projectID, runnerID, id, repo string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := o.st.CreateTask(ctx, model.Task{
		ID: id, ProjectID: projectID, Title: id, Prompt: "p", RepoPath: repo, AgentKind: "claude",
		Status: model.TaskRunning, RunnerID: runnerID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := o.st.CreateRun(ctx, model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, RunnerID: runnerID, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
}

func runnerEvent(t *testing.T, o *Orchestrator, taskID, typ string) map[string]any {
	t.Helper()
	events, err := o.st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Type == typ {
			return ev.Payload
		}
	}
	return nil
}

// A runner task's branch is read, merged and cleaned up on the runner: the
// guard counts only live tasks on the runner, never one on this machine
// whose folder is spelled the same.
func TestRunnerTaskBranchMergeAndCleanup(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rmerge", repo)

	tb, err := o.TaskBranch(ctx, "tsk_rmerge")
	if err != nil {
		t.Fatalf("TaskBranch: %v", err)
	}
	if !tb.Isolated || tb.Branch.Name != run.Branch || tb.Base != "main" || tb.Branch.Ahead != 1 || tb.Branch.Merged {
		t.Fatalf("branch = %+v", tb)
	}
	if len(tb.Branch.Tasks) != 1 || tb.Branch.Tasks[0].ID != "tsk_rmerge" {
		t.Fatalf("branch tasks = %+v", tb.Branch.Tasks)
	}

	// A live task on this machine in a folder spelled like the runner's
	// checkout is another machine's: it does not hold the merge back. One
	// on the runner in the checkout the merge runs in does.
	liveTask(t, o, project.ID, "", "tsk_rlocal", repo)
	liveTask(t, o, project.ID, runnerID, "tsk_rbusy", repo)
	before := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main"))
	if _, err := o.MergeTask(ctx, "tsk_rmerge"); !errors.Is(err, ErrConflict) ||
		!strings.Contains(err.Error(), "repository has 1 live task(s)") {
		t.Fatalf("MergeTask with a live task on the runner = %v, want its refusal", err)
	}
	if after := strings.TrimSpace(gitOutput(t, repo, "rev-parse", "main")); after != before {
		t.Fatal("main moved after a refused merge")
	}
	busy, err := st.GetRun(ctx, "run_tsk_rbusy")
	if err != nil {
		t.Fatal(err)
	}
	busy.Status = model.RunEnded
	if err := st.UpdateRun(ctx, *busy); err != nil {
		t.Fatal(err)
	}

	res, err := o.MergeTask(ctx, "tsk_rmerge")
	if err != nil {
		t.Fatalf("MergeTask: %v", err)
	}
	if !res.Merged || res.AlreadyMerged || res.BaseBranch != "main" || res.Method != worktree.MergeInCheckout || res.Checkout != repo {
		t.Fatalf("merge = %+v", res)
	}
	if got := gitOutput(t, repo, "show", "main:tsk_rmerge.txt"); !strings.Contains(got, "work of tsk_rmerge") {
		t.Fatalf("main lacks the task's file: %q", got)
	}
	if p := runnerEvent(t, o, "tsk_rmerge", "worktree.merged"); p == nil || p["branch"] != run.Branch {
		t.Fatalf("worktree.merged = %v", p)
	}
	again, err := o.MergeTask(ctx, "tsk_rmerge")
	if err != nil || !again.AlreadyMerged {
		t.Fatalf("second merge = %+v, %v; want already merged", again, err)
	}

	// Cleanup refuses a dirty worktree unless forced, then removes it there.
	writeTestFile(t, filepath.Join(run.WorktreePath, "scratch.txt"), "left over\n")
	if _, err := o.CleanupTask(ctx, "tsk_rmerge", false); !errors.Is(err, worktree.ErrDirty) {
		t.Fatalf("CleanupTask(dirty) = %v, want worktree.ErrDirty", err)
	}
	cleaned, err := o.CleanupTask(ctx, "tsk_rmerge", true)
	if err != nil || !cleaned.Removed {
		t.Fatalf("CleanupTask(force) = %+v, %v", cleaned, err)
	}
	if _, err := os.Stat(run.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("worktree still there: %v", err)
	}
	if runnerEvent(t, o, "tsk_rmerge", "worktree.removed") == nil {
		t.Fatal("no worktree.removed event")
	}
	// The branch is kept.
	if out := gitOutput(t, repo, "branch", "--list", run.Branch); !strings.Contains(out, run.Branch) {
		t.Fatalf("branch %s was deleted", run.Branch)
	}
}

// A merge conflict on the runner is the same refusal as one here.
func TestRunnerMergeConflictMapsToTheLocalError(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rconflict", repo)
	writeTestFile(t, filepath.Join(run.WorktreePath, "a.txt"), "theirs\n")
	gitRun(t, run.WorktreePath, "commit", "-q", "-am", "theirs")
	writeTestFile(t, filepath.Join(repo, "a.txt"), "ours\n")
	gitRun(t, repo, "commit", "-q", "-am", "ours")
	if _, err := o.MergeTask(ctx, "tsk_rconflict"); !errors.Is(err, worktree.ErrConflict) ||
		strings.Contains(err.Error(), "runner:") {
		t.Fatalf("MergeTask = %v, want worktree.ErrConflict worded as here", err)
	}
}

// A request for a runner task's branch is pushed and opened with the
// runner's git and gh; the URL and timeline row are kept here.
func TestRunnerTaskPullRequest(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, repo, "init", "--bare", bare)
	gitRun(t, repo, "remote", "add", "origin", bare)
	gitRun(t, repo, "push", "-q", "origin", "main")
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rpr", repo)

	target, err := o.PullRequestTarget(ctx, "tsk_rpr")
	if err != nil {
		t.Fatalf("PullRequestTarget: %v", err)
	}
	if target.Remote != "origin" || len(target.Providers) == 0 {
		t.Fatalf("target = %+v", target)
	}
	gitRun(t, repo, "remote", "set-url", "origin", "git@github.example:acme/repo.git")
	gitRun(t, repo, "remote", "set-url", "--push", "origin", bare)
	pathWithoutForgeCLIs(t)
	if _, err := o.OpenPullRequest(ctx, "tsk_rpr", PullRequestInput{Provider: "github"}); !errors.Is(err, worktree.ErrGHMissing) {
		t.Fatalf("OpenPullRequest without gh = %v, want worktree.ErrGHMissing", err)
	}
	logPath := stubGHOnPath(t)
	pr, err := o.OpenPullRequest(ctx, "tsk_rpr", PullRequestInput{Provider: "github"})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.URL != "https://github.example/acme/repo/pull/9" || pr.Branch != run.Branch || pr.Base != "main" {
		t.Fatalf("pr = %+v", pr)
	}
	if out := gitOutput(t, bare, "branch", "--list", run.Branch); !strings.Contains(out, run.Branch) {
		t.Fatalf("the branch was not pushed: %q", out)
	}
	if calls, err := os.ReadFile(logPath); err != nil || !strings.Contains(string(calls), "--title=Ship tsk_rpr") {
		t.Fatalf("gh calls = %q, %v", calls, err)
	}
	stored, err := st.GetRun(ctx, run.ID)
	if err != nil || stored.PRURL != pr.URL {
		t.Fatalf("stored run = %+v, %v", stored, err)
	}
	if p := runnerEvent(t, o, "tsk_rpr", "pr.opened"); p == nil || p["url"] != pr.URL {
		t.Fatalf("pr.opened = %v", p)
	}
}

// pathWithoutForgeCLIs leaves only git and sh on PATH.
func pathWithoutForgeCLIs(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"git", "sh"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s not installed", name)
		}
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// A runner task's checks run in its checkout on the runner, with this
// server's records; a runner that is away refuses a manual run and skips a
// review's on record.
func TestRunnerTaskChecks(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, disconnect := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_rchecks", repo)
	createCheck(t, o, project.ID, "where", `pwd; test -z "${DELTA_AGENT_TOKEN:-}"`, testCheckTimeoutSeconds, true)
	createCheck(t, o, project.ID, "fails", "echo broken >&2; exit 4", testCheckTimeoutSeconds, true)
	t.Setenv(envPlatformToken, "secret")

	if _, err := o.RunChecks(ctx, "tsk_rchecks", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, st, "tsk_rchecks", func(rs []model.CheckRun) bool {
		return len(rs) == 2 && !rs[0].Status.Pending() && !rs[1].Status.Pending()
	})
	for _, r := range runs {
		switch r.Name {
		case "where":
			if r.Status != model.CheckPassed || r.Dir != run.WorktreePath || !strings.Contains(r.Output, run.WorktreePath) {
				t.Fatalf("where = %+v, want a pass in the runner's worktree", r)
			}
		case "fails":
			if r.Status != model.CheckFailed || r.ExitCode == nil || *r.ExitCode != 4 || !strings.Contains(r.Output, "broken") {
				t.Fatalf("fails = %+v", r)
			}
		}
	}
	waitEvents(t, st, "tsk_rchecks", "check.failed", 1)
	waitEvents(t, st, "tsk_rchecks", "check.passed", 1)

	// A check cancelled mid-run is stopped on the runner.
	pidFile := filepath.Join(t.TempDir(), "check.pid")
	slow := createCheck(t, o, project.ID, "slow", "echo $$ > "+shellQuote(pidFile)+"; sleep 30", testCheckTimeoutSeconds, false)
	if _, err := o.RunChecks(ctx, "tsk_rchecks", RunChecksInput{CheckID: slow.ID}); err != nil {
		t.Fatalf("RunChecks(slow): %v", err)
	}
	waitChecks(t, st, "tsk_rchecks", func(rs []model.CheckRun) bool {
		for _, r := range rs {
			if r.CheckID == slow.ID && r.Status == model.CheckRunning {
				_, err := os.Stat(pidFile)
				return err == nil
			}
		}
		return false
	})
	o.cancelChecks("tsk_rchecks", errChecksStopped)
	waitChecks(t, st, "tsk_rchecks", func(rs []model.CheckRun) bool {
		for _, r := range rs {
			if r.CheckID == slow.ID {
				return r.Status == model.CheckCancelled
			}
		}
		return false
	})
	assertProcessGone(t, pidFile)

	// Away: a manual run is refused, a review's is skipped on record.
	disconnect()
	var offline *RunnerOfflineError
	if _, err := o.RunChecks(ctx, "tsk_rchecks", RunChecksInput{}); !errors.As(err, &offline) {
		t.Fatalf("RunChecks while away = %v, want RunnerOfflineError", err)
	}
	queued, err := o.queueChecks(ctx, "tsk_rchecks", o.checks.bump("tsk_rchecks", errChecksSuperseded),
		checkSelection{source: model.CheckSourceReview})
	if err != nil || len(queued) != 0 {
		t.Fatalf("review checks while away = %+v, %v", queued, err)
	}
	if p := runnerEvent(t, o, "tsk_rchecks", "checks.skipped"); p == nil || p["reason"] != "runner_offline" {
		t.Fatalf("checks.skipped = %v", p)
	}
}

// The files pane of a project on a runner reads the runner's checkout,
// confined to it (its switch, fetch and pull: runner_branches_test.go).
func TestRunnerProjectFilesPane(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", nil)
	repo := newGitRepo(t)
	writeTestFile(t, filepath.Join(repo, "docs", "guide.md"), "# Guide\n")
	writeTestFile(t, filepath.Join(repo, "new.txt"), "untracked\n")
	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeTestFile(t, outside, "secret\n")
	if err := os.Symlink(outside, filepath.Join(repo, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}

	root, err := o.ProjectTree(ctx, project.ID, "")
	if err != nil {
		t.Fatalf("ProjectTree: %v", err)
	}
	names := map[string]bool{}
	for _, e := range root.Entries {
		names[e.Name] = true
	}
	if !names["docs"] || !names["a.txt"] || !names["new.txt"] || names[".git"] {
		t.Fatalf("root = %+v", root.Entries)
	}
	file, err := o.ProjectFile(ctx, project.ID, "docs/guide.md")
	if err != nil || !file.Text || file.Content != "# Guide\n" {
		t.Fatalf("ProjectFile = %+v, %v", file, err)
	}
	if _, err := o.ProjectFile(ctx, project.ID, "escape.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ProjectFile(escape) = %v, want ErrInvalid", err)
	}
	if _, err := o.ProjectFile(ctx, project.ID, "../secret.txt"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ProjectFile(..) = %v, want ErrInvalid", err)
	}
	if _, err := o.ProjectTree(ctx, project.ID, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ProjectTree(missing) = %v, want ErrNotFound", err)
	}
	status, err := o.ProjectGitStatus(ctx, project.ID)
	if err != nil || !status.Git || status.Branch != "main" {
		t.Fatalf("ProjectGitStatus = %+v, %v", status, err)
	}
	untracked := false
	for _, p := range status.Entries {
		untracked = untracked || p.Path == "new.txt"
	}
	if !untracked {
		t.Fatalf("status entries = %+v, want new.txt", status.Entries)
	}
}

// A runner too old to serve the review operations refuses them with a
// message that says to update it.
func TestRunnerWithoutReviewOperations(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "old-box", func(h *tunnel.Hello) {
		h.Features = nil
		h.Version = "0.9.0"
	})
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_rold", ProjectID: project.ID, Title: "old", Prompt: "p", RepoPath: repo, AgentKind: "claude",
		Status: model.TaskReview, RunnerID: runnerID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_rold", TaskID: "tsk_rold", Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunEnded, RunnerID: runnerID, CheckoutBranch: "feature", StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	var unsupported *RunnerUnsupportedError
	if _, err := o.TaskBranch(ctx, "tsk_rold"); !errors.As(err, &unsupported) ||
		!strings.Contains(err.Error(), "old-box runs Delta Agent 0.9.0") || !strings.Contains(err.Error(), "update Delta Agent") {
		t.Fatalf("TaskBranch = %v, want an update refusal", err)
	}
	if _, err := o.ProjectTree(ctx, project.ID, ""); !errors.As(err, &unsupported) {
		t.Fatalf("ProjectTree = %v, want RunnerUnsupportedError", err)
	}
}
