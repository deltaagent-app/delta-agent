//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/confine"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/container/containertest"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// plantGitCommand names a program in the config of a Git folder and returns
// the file it writes when it runs.
func plantGitCommand(t *testing.T, gitDir string) (marker string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// What git starts could not leave the mark otherwise.
	t.Cleanup(confine.AllowForTest(dir))
	marker = filepath.Join(dir, "ran")
	script := filepath.Join(dir, "planted")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"core.fsmonitor", "diff.external"} {
		if out, err := exec.Command("git", "config", "-f", filepath.Join(gitDir, "config"), key, script).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v %s", err, out)
		}
	}
	return marker
}

func noneRan(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Lstat(marker); err == nil {
		t.Error("a planted command ran")
		_ = os.Remove(marker)
	}
}

// A project folder whose .git was replaced during a container's run is
// refused by everything the server does with it, the next run and check too.
func TestReplacedRepositoryIsRefused(t *testing.T) {
	eng := newCheckEngine(t)
	o, project, repo, _ := checkContainerSetup(t, eng)
	ctx := context.Background()
	tree, err := worktree.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.st.SetRunBaseTree(ctx, "run_cc", tree); err != nil {
		t.Fatal(err)
	}
	if _, err := o.containerMounts(ctx, repo, gitguard.TaskSpec{}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.TaskDiff(ctx, "tsk_cc"); err != nil {
		t.Fatalf("diff before: %v", err)
	}

	git := filepath.Join(repo, ".git")
	if err := os.Rename(git, filepath.Join(repo, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(git, os.DirFS(filepath.Join(repo, "moved"))); err != nil {
		t.Fatal(err)
	}
	marker := plantGitCommand(t, git)
	if _, err := o.TaskDiff(ctx, "tsk_cc"); !errors.Is(err, worktree.ErrRepositoryChanged) {
		t.Errorf("diff = %v, want ErrRepositoryChanged", err)
	}
	noneRan(t, marker)
	if _, err := worktree.Status(ctx, repo); !errors.Is(err, worktree.ErrRepositoryChanged) {
		t.Errorf("status = %v, want ErrRepositoryChanged", err)
	}
	noneRan(t, marker)
	if _, err := o.containerMounts(ctx, repo, gitguard.TaskSpec{}); !errors.Is(err, worktree.ErrRepositoryChanged) {
		t.Errorf("mounts = %v, want ErrRepositoryChanged", err)
	}
	createCheck(t, o, project, "verify", "true", testCheckTimeoutSeconds, true)
	if _, err := o.RunChecks(ctx, "tsk_cc", RunChecksInput{}); err == nil {
		runs := waitChecks(t, o.st, "tsk_cc", func(runs []model.CheckRun) bool {
			return len(runs) == 1 && runs[0].FinishedAt != nil
		})
		if runs[0].Status == model.CheckPassed {
			t.Error("a check ran in a folder whose repository was replaced")
		}
	}
	noneRan(t, marker)
}

// Nothing keeps the agent user from writing the repository's config: what it
// adds there is refused by the server's Git.
func TestAgentUserCannotConfigureTheServersGit(t *testing.T) {
	stubAgentUser(t, true)
	repo := newGitRepo(t)
	o, _, _ := newPhase3Test(t, agentUserConfig(t.TempDir()))
	id, err := o.agentUser()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := o.grantAgentWorkspace(ctx, thisMachine, id, repo); err != nil {
		t.Fatal(err)
	}
	if _, err := worktree.Status(ctx, repo); err != nil {
		t.Fatalf("status: %v", err)
	}
	marker := plantGitCommand(t, filepath.Join(repo, ".git"))
	if _, err := worktree.Status(ctx, repo); !errors.Is(err, worktree.ErrRepositoryChanged) {
		t.Errorf("status = %v, want ErrRepositoryChanged", err)
	}
	noneRan(t, marker)
}

// TestLiveConfigAfterHostChange changes the repository's config on the host
// while a task's container runs. The read-only mount then drops off and the
// container can write the file; the server's Git runs nothing it names, also
// after the next start and a restart of the server. The engine needs a small
// image with a shell, which is not pulled:
//
//	CONTAINER_LIVE=docker CONTAINER_LIVE_IMAGE=alpine:3.20 go test -run TestLiveConfigAfterHostChange ./internal/orchestrator
func TestLiveConfigAfterHostChange(t *testing.T) {
	rt, _ := containertest.Engine(t)
	stubContainerRuntime(t, rt, nil)
	o, _, repo, _ := checkContainerSetup(t, nil)
	ctx := context.Background()
	tree, err := worktree.Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.st.SetRunBaseTree(ctx, "run_cc", tree); err != nil {
		t.Fatal(err)
	}
	gitIn := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	branch := gitIn("branch", "--show-current")
	gitIn("branch", "other")
	o.wt = worktree.New(t.TempDir())
	o.openGuard(ctx)
	mounts, err := o.containerMounts(ctx, repo, gitguard.TaskSpec{})
	if err != nil {
		t.Fatal(err)
	}
	gitIn("config", "branch.gone.description", "x")
	o.noteGitMounts(ctx, o.localHost(), model.Run{ID: "run_cc"}, repo)
	marker := filepath.Join(repo, "ran")
	box := containertest.Start(t, repo, mounts)
	// Delta Agent's own change leaves the mount: TakeConfig fails otherwise.
	if err := gitguard.DropBranchConfig(ctx, repo, "gone"); err != nil || gitIn("config", "--default", "", "branch.gone.description") != "" {
		t.Fatalf("drop a branch's settings: %v", err)
	}
	if l, err := o.guard.Look(ctx, "run_cc", repo); err != nil || len(l.Replaced) != 0 {
		t.Errorf("look before the host's git replaced config = %+v, %v", l, err)
	}
	defer func() {
		l, err := o.guard.Look(ctx, "run_cc", repo)
		if err != nil || len(l.Replaced) != 1 || !slices.Contains(l.Programs, "core.fsmonitor") {
			t.Errorf("look afterwards = %+v, %v", l, err)
		}
		noneRan(t, marker)
	}()
	box.TakeConfig(filepath.Join(repo, ".git", "config"), marker, func() {
		gitIn("config", "user.name", "Someone")
	})
	for _, next := range []func(){
		func() { _, _ = o.containerMounts(ctx, repo, gitguard.TaskSpec{}) },
		func() { o.openGuard(ctx) },
		func() {},
	} {
		for name, run := range map[string]func() error{
			"diff":     func() error { _, err := o.TaskDiff(ctx, "tsk_cc"); return err },
			"status":   func() error { _, err := worktree.Status(ctx, repo); return err },
			"snapshot": func() error { _, err := worktree.Snapshot(ctx, repo); return err },
			"merge":    func() error { _, err := worktree.MergeInto(ctx, repo, "other", branch, nil); return err },
		} {
			if err := run(); !errors.Is(err, worktree.ErrRepositoryChanged) {
				t.Errorf("%s = %v, want ErrRepositoryChanged", name, err)
			}
			noneRan(t, marker)
		}
		next()
	}
}

// The worktrees and project folders of tasks from before there were records
// are taken over when the server starts, and work as they did.
func TestRecordsExistingWorkspacesAtStart(t *testing.T) {
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: "docker"}, nil)
	repo, shared := newGitRepo(t), newGitRepo(t)
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	ctx := context.Background()
	root := filepath.Join(dataDir, "worktrees")
	wt, err := worktree.New(root).Create(ctx, repo, "tsk_old", "Old")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for id, dir := range map[string]string{"tsk_old": repo, "tsk_shared": shared} {
		if err := st.CreateTask(ctx, model.Task{ID: id, Title: id, Prompt: "p", RepoPath: dir, AgentKind: "claude",
			Status: model.TaskReview, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		run := model.Run{ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
			Status: model.RunEnded, StartedAt: now, LastActivityAt: now, EndedAt: &now}
		if id == "tsk_old" {
			run.WorktreePath, run.Branch = wt.Path, wt.Branch
		}
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	o.wt = worktree.New(root)
	o.openGuard(ctx)
	for _, dir := range []string{wt.Path, shared} {
		if _, err := worktree.Status(ctx, dir); err != nil {
			t.Fatalf("status of %s: %v", dir, err)
		}
		git := filepath.Join(dir, ".git")
		if err := os.Rename(git, filepath.Join(dir, "moved")); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v %s", err, out)
		}
		marker := plantGitCommand(t, git)
		if _, err := worktree.Status(ctx, dir); !errors.Is(err, worktree.ErrRepositoryChanged) || !strings.Contains(err.Error(), dir) {
			t.Errorf("status of %s = %v, want ErrRepositoryChanged", dir, err)
		}
		noneRan(t, marker)
	}
}
