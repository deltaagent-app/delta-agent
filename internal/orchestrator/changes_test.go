package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func findDiffFile(files []model.DiffFile, path string) (model.DiffFile, bool) {
	for _, f := range files {
		if f.Path == path {
			return f, true
		}
	}
	return model.DiffFile{}, false
}

func createSharedTask(t *testing.T, st *store.Store, id, repo string) {
	t.Helper()
	now := time.Now().UTC()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: "do " + id, RepoPath: repo, AgentKind: "claude",
		Status: model.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
}

// A task in the shared checkout is snapshotted before its agent starts. The
// diff leaves out what was dirty before, shows new, edited and deleted files,
// and a resumed run keeps diffing against the first snapshot.
func TestSharedCheckoutSnapshotDiffAcrossResume(t *testing.T) {
	repo := newGitRepo(t)
	writeTestFile(t, filepath.Join(repo, "gone.txt"), "bye\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-m", "more")
	// Dirty before the run: an edit and an untracked file.
	writeTestFile(t, filepath.Join(repo, "a.txt"), "dirty before\n")
	writeTestFile(t, filepath.Join(repo, "pre.txt"), "untracked before\n")
	statusBefore := gitOutput(t, repo, "status", "--porcelain")

	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	createSharedTask(t, st, "tsk_shared", repo)

	view, err := o.StartTask(ctx, "tsk_shared")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run == nil || view.Run.WorktreePath != "" {
		t.Fatalf("run = %+v, want the shared checkout", view.Run)
	}
	first := view.Run.BaseTree
	if len(first) < 40 {
		t.Fatalf("run base tree = %q, want a snapshot", first)
	}
	if cwds := fake.workspaceCwds(); len(cwds) != 1 || cwds[0] != repo {
		t.Fatalf("workspace cwd = %v, want %q", cwds, repo)
	}
	if got := gitOutput(t, repo, "status", "--porcelain"); got != statusBefore {
		t.Fatalf("starting changed the checkout:\nbefore %q\nafter  %q", statusBefore, got)
	}

	// The agent's work in the first run.
	writeTestFile(t, filepath.Join(repo, "new.txt"), "fresh\n")
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	diff, err := o.TaskDiff(ctx, "tsk_shared")
	if err != nil {
		t.Fatalf("TaskDiff: %v", err)
	}
	if diff.Mode != model.DiffModeSnapshot || diff.BaseTree != first || diff.BaseAt == nil {
		t.Fatalf("diff header = %+v", diff)
	}
	if f, ok := findDiffFile(diff.Files, "new.txt"); !ok || f.Status != "added" {
		t.Fatalf("new file missing: %+v", diff.Files)
	}
	if f, ok := findDiffFile(diff.Files, "gone.txt"); !ok || f.Status != "deleted" {
		t.Fatalf("deleted file missing: %+v", diff.Files)
	}
	for _, path := range []string{"a.txt", "pre.txt"} {
		if _, ok := findDiffFile(diff.Files, path); ok {
			t.Fatalf("%s was dirty before the run but is in the diff: %+v", path, diff.Files)
		}
	}

	// Stop, change more, then resume: the second run carries the first
	// snapshot, so the diff spans both attempts.
	if _, err := o.StopTask(ctx, "tsk_shared"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	writeTestFile(t, filepath.Join(repo, "between.txt"), "between runs\n")
	if _, err := o.RetryTask(ctx, "tsk_shared"); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_shared", model.TaskReview)
	runs, err := st.ListRuns(ctx, "tsk_shared")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || !runs[1].Resumed {
		t.Fatalf("runs = %+v, want a resumed second attempt", runs)
	}
	if runs[0].BaseTree != first || runs[1].BaseTree != first {
		t.Fatalf("base trees = %q, %q; want both %q", runs[0].BaseTree, runs[1].BaseTree, first)
	}
	diff, err = o.TaskDiff(ctx, "tsk_shared")
	if err != nil {
		t.Fatalf("TaskDiff after resume: %v", err)
	}
	for _, path := range []string{"new.txt", "gone.txt", "between.txt"} {
		if _, ok := findDiffFile(diff.Files, path); !ok {
			t.Fatalf("%s missing after resume: %+v", path, diff.Files)
		}
	}
	if !diff.BaseAt.Equal(runs[0].StartedAt) {
		t.Fatalf("base_at = %v, want the first run's start %v", diff.BaseAt, runs[0].StartedAt)
	}
}

// A resume that falls back to a fresh run still carries the snapshot.
func TestSnapshotSurvivesResumeFallback(t *testing.T) {
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	ctx := context.Background()
	createSharedTask(t, st, "tsk_fallback_snap", repo)
	view, err := o.StartTask(ctx, "tsk_fallback_snap")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	first := view.Run.BaseTree
	if first == "" {
		t.Fatal("no snapshot on the first run")
	}
	if _, err := o.StopTask(ctx, "tsk_fallback_snap"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	fake.mu.Lock()
	fake.failResume = true
	fake.mu.Unlock()
	if _, err := o.RetryTask(ctx, "tsk_fallback_snap"); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_fallback_snap", model.TaskReview)
	runs, err := st.ListRuns(ctx, "tsk_fallback_snap")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 || runs[1].ExitReason != "resume_failed" || runs[2].Resumed {
		t.Fatalf("runs = %+v, want first, resume_failed, fresh fallback", runs)
	}
	for i, run := range runs {
		if run.BaseTree != first {
			t.Fatalf("run %d base tree = %q, want %q", i, run.BaseTree, first)
		}
	}
}

// A directory that is not a git checkout starts normally, records no
// snapshot, and its diff says why there is none.
func TestNonGitDirectoryStartsWithoutSnapshot(t *testing.T) {
	requireGitBinary(t)
	dir := t.TempDir()
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	createSharedTask(t, st, "tsk_plain_dir", dir)
	view, err := o.StartTask(ctx, "tsk_plain_dir")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Status == model.TaskFailed || view.Run == nil || view.Run.BaseTree != "" {
		t.Fatalf("view = %+v (run %+v)", view, view.Run)
	}
	_, err = o.TaskDiff(ctx, "tsk_plain_dir")
	if !errors.Is(err, worktree.ErrNotRepository) || !strings.Contains(err.Error(), "not a git checkout") {
		t.Fatalf("TaskDiff = %v, want a not-a-git-checkout reason", err)
	}
}

func TestTaskDiffBeforeFirstRunAndWithoutSnapshot(t *testing.T) {
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	createSharedTask(t, st, "tsk_unstarted", repo)
	if _, err := o.TaskDiff(ctx, "tsk_unstarted"); !errors.Is(err, ErrNotFound) ||
		!strings.Contains(err.Error(), "not started") {
		t.Fatalf("TaskDiff(unstarted) = %v, want not found", err)
	}
	// A run from before snapshots existed has no base tree.
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_legacy", TaskID: "tsk_unstarted", Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunEnded,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.TaskDiff(ctx, "tsk_unstarted"); !errors.Is(err, ErrNotFound) ||
		!strings.Contains(err.Error(), "without a snapshot") {
		t.Fatalf("TaskDiff(legacy run) = %v, want a missing-snapshot reason", err)
	}
	if _, err := o.TaskDiff(ctx, "tsk_missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("TaskDiff(missing task) = %v", err)
	}
}

// Files named by the task's own file tool calls are marked; shell work and
// other writers in the checkout are not.
func TestSnapshotDiffMarksFilesTheTaskTouched(t *testing.T) {
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	createSharedTask(t, st, "tsk_touch", repo)
	view, err := o.StartTask(ctx, "tsk_touch")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	writeTestFile(t, filepath.Join(repo, "mine.go"), "package x\n")
	writeTestFile(t, filepath.Join(repo, "sub", "patched.txt"), "patched\n")
	writeTestFile(t, filepath.Join(repo, "rel.txt"), "relative\n")
	writeTestFile(t, filepath.Join(repo, "theirs.txt"), "another task\n")
	calls := []model.Message{
		{ToolName: "Edit", Content: `{"file_path":"` + filepath.Join(repo, "mine.go") + `","old_string":"a","new_string":"b"}`},
		{ToolName: "apply_patch", Content: `{"call_id":"c1","input":"*** Begin Patch\n*** Add File: sub/patched.txt\n+patched\n*** End Patch","name":"apply_patch"}`},
		{ToolName: "write", Content: `{"filePath":"rel.txt","content":"relative"}`},
		{ToolName: "Read", Content: `{"file_path":"` + filepath.Join(repo, "theirs.txt") + `"}`},
		{ToolName: "Bash", Content: `{"command":"echo > theirs.txt"}`},
		{ToolName: "Write", Content: `{"file_path":"/etc/outside.txt","content":"x"}`},
	}
	for i, m := range calls {
		m.RunID = view.Run.ID
		m.Role = model.RoleAssistant
		m.Kind = model.KindToolUse
		m.CreatedAt = time.Now().UTC()
		m.SourceKey = "test:" + string(rune('a'+i))
		if _, err := st.AppendMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	diff, err := o.TaskDiff(ctx, "tsk_touch")
	if err != nil {
		t.Fatalf("TaskDiff: %v", err)
	}
	if !diff.Attributed {
		t.Fatal("diff is not attributed")
	}
	want := map[string]bool{"mine.go": true, "sub/patched.txt": true, "rel.txt": true, "theirs.txt": false}
	for path, touched := range want {
		f, ok := findDiffFile(diff.Files, path)
		if !ok {
			t.Fatalf("%s missing from %+v", path, diff.Files)
		}
		if f.Touched != touched {
			t.Fatalf("%s touched = %v, want %v", path, f.Touched, touched)
		}
	}
}

func TestTouchedPathsResolvesSymlinkedCheckout(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	calls := []model.Message{{ToolName: "Edit", Content: `{"file_path":"` + filepath.Join(link, "x.go") + `"}`}}
	got := touchedPaths(calls, real, link)
	if !got["x.go"] {
		t.Fatalf("touched = %v, want x.go through the symlinked cwd", got)
	}
}

// startWorktreeTask starts a worktree task, commits one change on its branch
// and stops it, so it is ready for a pull request.
func startWorktreeTask(t *testing.T, o *Orchestrator, st *store.Store, id, repo string) model.Run {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Ship the feature", Prompt: "Ship the feature\n\nwith tests",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued, Worktree: true,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	view, err := o.StartTask(ctx, id)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Run.BaseTree != "" {
		t.Fatalf("worktree run took a snapshot: %q", view.Run.BaseTree)
	}
	wt := view.Run.WorktreePath
	writeTestFile(t, filepath.Join(wt, "feature.txt"), "feature\n")
	gitRun(t, wt, "add", ".")
	gitRun(t, wt, "commit", "-m", "feature")
	return *view.Run
}

func stubGHOnPath(t *testing.T) string {
	return stubForgeCLIOnPath(t, "gh", "pr", "https://github.example/acme/repo/pull/9")
}

// stubForgeCLIOnPath puts a fake gh or glab first on PATH: auth status
// passes, "<name> <verb> create" prints url, anything else fails. It logs
// every argument, one per line.
func stubForgeCLIOnPath(t *testing.T, name, verb, url string) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
for arg in "$@"; do printf '%s\n' "$arg" >> "` + logPath + `"; done
if [ "$1" = "auth" ]; then exit 0; fi
if [ "$1" = "` + verb + `" ] && [ "$2" = "create" ]; then echo "` + url + `"; exit 0; fi
exit 2
`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

func TestOpenPullRequestStoresURLAndTimeline(t *testing.T) {
	repo := newGitRepo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, repo, "init", "--bare", bare)
	gitRun(t, repo, "remote", "add", "origin", bare)
	logPath := stubGHOnPath(t)
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	ctx := context.Background()
	run := startWorktreeTask(t, o, st, "tsk_pr", repo)

	// Still active: refused before anything is pushed.
	waitTaskStatus(t, st, "tsk_pr", model.TaskReview)
	if err := st.SetTaskStatus(ctx, "tsk_pr", model.TaskRunning, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := o.OpenPullRequest(ctx, "tsk_pr", PullRequestInput{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("OpenPullRequest(active) = %v, want conflict", err)
	}
	if _, err := os.Stat(logPath); err == nil {
		t.Fatal("gh ran for an active task")
	}
	if _, err := o.StopTask(ctx, "tsk_pr"); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	gitRun(t, repo, "remote", "set-url", "origin", "git@github.example:acme/repo.git")
	gitRun(t, repo, "remote", "set-url", "--push", "origin", bare)
	pr, err := o.OpenPullRequest(ctx, "tsk_pr", PullRequestInput{Provider: "github"})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.URL != "https://github.example/acme/repo/pull/9" || pr.Provider != worktree.ProviderGitHub ||
		pr.Branch != run.Branch || pr.Base != "main" {
		t.Fatalf("pr = %+v", pr)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	// Defaults: the task title, and the brief as the body.
	if !strings.Contains(string(calls), "--title=Ship the feature\n--body=Ship the feature\n\nwith tests\n") {
		t.Fatalf("gh calls:\n%s", calls)
	}
	stored, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.PRURL != pr.URL {
		t.Fatalf("stored pr_url = %q", stored.PRURL)
	}
	events, err := st.ListEvents(ctx, "tsk_pr", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == "pr.opened" && ev.Payload["url"] == pr.URL && ev.Payload["provider"] == "github" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no pr.opened timeline event in %+v", events)
	}

	// A retry that reuses the worktree keeps the link.
	if _, err := o.RetryTask(ctx, "tsk_pr"); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_pr", model.TaskReview)
	latest, err := st.LatestRun(ctx, "tsk_pr")
	if err != nil {
		t.Fatal(err)
	}
	if latest.ID == run.ID || latest.PRURL != pr.URL {
		t.Fatalf("latest run = %+v, want a new run carrying %s", latest, pr.URL)
	}
}

func TestOpenPullRequestNeedsAWorktreeBranch(t *testing.T) {
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	createSharedTask(t, st, "tsk_nobranch", repo)
	if _, err := o.OpenPullRequest(ctx, "tsk_nobranch", PullRequestInput{}); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("OpenPullRequest(never ran) = %v, want ErrNoBranch", err)
	}
	if _, err := o.StartTask(ctx, "tsk_nobranch"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StopTask(ctx, "tsk_nobranch"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.OpenPullRequest(ctx, "tsk_nobranch", PullRequestInput{}); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("OpenPullRequest(shared checkout) = %v, want ErrNoBranch", err)
	}
	if _, err := o.OpenPullRequest(ctx, "tsk_missing", PullRequestInput{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("OpenPullRequest(missing) = %v", err)
	}
	if _, err := o.PullRequestTarget(ctx, "tsk_nobranch"); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("PullRequestTarget(shared checkout) = %v, want ErrNoBranch", err)
	}
	if _, err := o.OpenPullRequest(ctx, "tsk_nobranch", PullRequestInput{Provider: "unknown-forge"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("OpenPullRequest(unknown-forge) = %v, want ErrInvalid", err)
	}
}

func TestOpenMergeRequestDetectedFromTheRemote(t *testing.T) {
	repo := newGitRepo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, repo, "init", "--bare", bare)
	gitRun(t, repo, "remote", "add", "origin", bare)
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	// The settled turn starts a background request lookup, which runs glab
	// mr list once the remote names GitLab and glab is on PATH. Under load it
	// can start after the stub below is installed and write the stub's log,
	// so it gets a fake finder: the log then holds only the calls under test.
	o.prLookup.find = (&fakeFinder{}).find
	ctx := context.Background()
	run := startWorktreeTask(t, o, st, "tsk_mr", repo)
	waitTaskStatus(t, st, "tsk_mr", model.TaskReview)
	// GitLab by its address; pushes still land in the local bare repository.
	gitRun(t, repo, "remote", "set-url", "origin", "git@gitlab.example.com:acme/repo.git")
	gitRun(t, repo, "remote", "set-url", "--push", "origin", bare)
	logPath := stubForgeCLIOnPath(t, "glab", "mr", "https://gitlab.example.com/acme/repo/-/merge_requests/5")

	target, err := o.PullRequestTarget(ctx, "tsk_mr")
	if err != nil || target.Detected != worktree.ProviderGitLab || target.Remote != "origin" {
		t.Fatalf("PullRequestTarget = %+v, %v", target, err)
	}
	if calls, err := os.ReadFile(logPath); err == nil {
		t.Fatalf("reading the target ran glab:\n%s", calls)
	}

	pr, err := o.OpenPullRequest(ctx, "tsk_mr", PullRequestInput{Title: "Ship it"})
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	if pr.Provider != worktree.ProviderGitLab || pr.URL != "https://gitlab.example.com/acme/repo/-/merge_requests/5" {
		t.Fatalf("pr = %+v", pr)
	}
	calls, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(calls), "mr\ncreate\n--source-branch="+run.Branch+"\n--title=Ship it\n") {
		t.Fatalf("glab calls:\n%s", calls)
	}
	stored, err := st.GetRun(ctx, run.ID)
	if err != nil || stored.PRURL != pr.URL {
		t.Fatalf("stored run = %+v, %v", stored, err)
	}
	events, err := st.ListEvents(ctx, "tsk_mr", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Type == "pr.opened" && ev.Payload["provider"] == "gitlab" && ev.Payload["url"] == pr.URL {
			return
		}
	}
	t.Fatalf("no gitlab pr.opened timeline event in %+v", events)
}
