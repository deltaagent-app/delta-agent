//go:build unix

package runner

import (
	"context"
	"net/http"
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
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// guardedRepo is a task's folder on a runner after a container had it: a
// linked worktree of repo on feature, or repo itself.
func guardedRepo(t *testing.T, r *Runner, linked bool) (repo, dir, bare string) {
	t.Helper()
	repo = repoWithBranch(t)
	bare = filepath.Join(t.TempDir(), "origin.git")
	git(t, repo, "init", "-q", "--bare", bare)
	git(t, repo, "remote", "add", "origin", bare)
	git(t, repo, "push", "-q", "origin", "main")
	git(t, repo, "remote", "set-url", "origin", "git@github.example:acme/repo.git")
	git(t, repo, "remote", "set-url", "--push", "origin", bare)
	dir = repo
	if linked {
		dir = filepath.Join(r.wt.Root, "tsk_1")
		git(t, repo, "worktree", "add", "-q", dir, "feature")
	} else {
		git(t, repo, "switch", "-q", "feature")
	}
	if _, err := r.containerMounts(t.Context(), dir, gitguard.TaskSpec{}); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	gh := "#!/bin/sh\ngit status >/dev/null 2>&1\n[ \"$1\" = pr ] && echo https://github.example/acme/repo/pull/1\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return repo, dir, bare
}

// plantGit gives a Git folder configuration that writes marker when it runs.
func plantGit(t *testing.T, gitDir string) (marker string) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// What git starts could not leave the mark otherwise.
	t.Cleanup(confine.AllowForTest(tmp))
	marker = filepath.Join(tmp, "ran")
	script := filepath.Join(tmp, "planted")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(gitDir, "planted")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pre-push", "post-merge", "reference-transaction", "post-index-change"} {
		if err := os.Symlink(script, filepath.Join(hooks, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, kv := range [][2]string{{"core.fsmonitor", script}, {"core.hooksPath", hooks}, {"diff.external", script}} {
		if out, err := exec.Command("git", "config", "-f", filepath.Join(gitDir, "config"), kv[0], kv[1]).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v %s", err, out)
		}
	}
	return marker
}

// gitCalls are the runner's operations on a task's work.
func gitCalls(repo, dir, base, tree string) []struct {
	name, path string
	req        any
} {
	return []struct {
		name, path string
		req        any
	}{
		{"status", runnerapi.PathGitStatus, runnerapi.RepoRequest{Repo: dir}},
		{"snapshot", runnerapi.PathSnapshot, runnerapi.RepoRequest{Repo: dir}},
		{"diff", runnerapi.PathDiff, runnerapi.DiffRequest{Kind: runnerapi.DiffWorktree, Repo: repo, Worktree: dir, BaseCommit: base}},
		{"snapshot diff", runnerapi.PathDiff, runnerapi.DiffRequest{Kind: runnerapi.DiffSnapshot, Repo: dir, BaseTree: tree}},
		{"push", runnerapi.PathRequestOpen, runnerapi.RequestOpenRequest{Repo: repo, Worktree: dir, Branch: "feature", Base: "main", Title: "t", Provider: "github"}},
		{"merge", runnerapi.PathGitMerge, runnerapi.MergeRequest{Repo: dir, Branch: "feature", Base: "main"}},
	}
}

// On a runner too, Git runs nothing that an isolated agent left in the
// workspace, and refuses a .git that is not the recorded one.
func TestRunnerRunsNothingFromAWorkspace(t *testing.T) {
	copyGit := func(t *testing.T, from, to string) {
		t.Helper()
		if err := os.CopyFS(to, os.DirFS(from)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		linked  bool
		refused bool
		plant   func(t *testing.T, repo, dir string) string
	}{
		{"replaced .git file", true, true, func(t *testing.T, repo, dir string) string {
			own := filepath.Join(dir, "own")
			copyGit(t, filepath.Join(repo, ".git"), own)
			if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+own+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return plantGit(t, own)
		}},
		{"replaced .git folder", false, true, func(t *testing.T, repo, dir string) string {
			if err := os.Rename(filepath.Join(dir, ".git"), filepath.Join(dir, "moved")); err != nil {
				t.Fatal(err)
			}
			copyGit(t, filepath.Join(dir, "moved"), filepath.Join(dir, ".git"))
			return plantGit(t, filepath.Join(dir, ".git"))
		}},
		{"submodule's .git file leads elsewhere", true, false, func(t *testing.T, repo, dir string) string {
			nested, own := filepath.Join(dir, "nested"), filepath.Join(dir, "own")
			git(t, dir, "init", "-q", nested)
			git(t, nested, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "n")
			if err := os.Rename(filepath.Join(nested, ".git"), own); err != nil {
				t.Fatal(err)
			}
			for name, text := range map[string]string{
				"nested/.git": "gitdir: ../own\n",
				".gitmodules": "[submodule \"n\"]\n\tpath = nested\n\turl = ../own\n\tignore = none\n\tupdate = !false\n",
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git(t, dir, "add", "nested", ".gitmodules")
			return plantGit(t, own)
		}},
		{"nested repository", true, false, func(t *testing.T, repo, dir string) string {
			nested := filepath.Join(dir, "nested")
			git(t, dir, "init", "-q", nested)
			git(t, nested, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "--allow-empty", "-m", "n")
			git(t, dir, "add", "nested")
			return plantGit(t, filepath.Join(nested, ".git"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRunner(t)
			r.opts.DataDir = t.TempDir()
			repo, dir, _ := guardedRepo(t, r, tc.linked)
			base := strings.TrimSpace(git(t, repo, "rev-parse", "main"))
			tree := strings.TrimSpace(git(t, repo, "rev-parse", "feature^{tree}"))
			marker := tc.plant(t, repo, dir)
			for _, c := range gitCalls(repo, dir, base, tree) {
				status, code := call(t, r, c.path, c.req)
				if _, err := os.Lstat(marker); err == nil {
					t.Errorf("%s ran a planted command", c.name)
					_ = os.Remove(marker)
				}
				if reads := c.name != "push" && c.name != "merge"; reads && tc.refused && code != "repository_changed" {
					t.Errorf("%s: status %d code %q, want repository_changed", c.name, status, code)
				} else if reads && !tc.refused && status != http.StatusOK {
					t.Errorf("%s: status %d code %q", c.name, status, code)
				}
			}
			if _, err := r.containerMounts(t.Context(), dir, gitguard.TaskSpec{}); (err != nil) != tc.refused {
				t.Errorf("mounts for the next run: %v, refused want %v", err, tc.refused)
			}
		})
	}
}

// The same operations do their work in a folder nobody tampered with.
func TestRunnerGitWorksAfterAContainer(t *testing.T) {
	for _, linked := range []bool{true, false} {
		t.Run(map[bool]string{true: "worktree", false: "plain folder"}[linked], func(t *testing.T) {
			r := testRunner(t)
			r.opts.DataDir = t.TempDir()
			repo, dir, bare := guardedRepo(t, r, linked)
			base := strings.TrimSpace(git(t, repo, "rev-parse", "main"))
			tree := strings.TrimSpace(git(t, repo, "rev-parse", "main^{tree}"))
			for _, c := range gitCalls(repo, dir, base, tree) {
				if status, code := call(t, r, c.path, c.req); status != http.StatusOK {
					t.Errorf("%s: status %d code %q", c.name, status, code)
				}
			}
			feature := git(t, repo, "rev-parse", "feature")
			if git(t, bare, "rev-parse", "refs/heads/feature") != feature {
				t.Error("the branch was not pushed")
			}
			if git(t, repo, "merge-base", "main", "feature") != feature {
				t.Error("the branch was not merged")
			}
		})
	}
}

// TestLiveGitMounts starts a throwaway container with a workspace's mounts
// and tries, as the agent, to replace what the host's Git reads. The engine
// needs a small image with a shell, which is not pulled:
//
//	CONTAINER_LIVE=docker CONTAINER_LIVE_IMAGE=alpine:3.20 go test -run TestLiveGitMounts ./internal/runner
func TestLiveGitMounts(t *testing.T) {
	rt, image := containertest.Engine(t)
	for _, tc := range []struct {
		name   string
		linked bool
		// keep are commands that must fail, work ones that must not.
		keep, work []string
	}{
		{"plain folder", false, []string{
			"mv .git moved", "rm -rf .git/hooks", "mv .git/hooks .git/h", "mv .git/config .git/c", "echo x >> .git/config",
			"echo x > .git/hooks/pre-push", "echo x > .git/c && mv .git/c .git/config",
		}, []string{"echo x > .git/objects/probe", "echo x > .git/probe && mv .git/probe .git/probe2", "echo x > file"}},
		{"worktree", true, []string{
			"echo 'gitdir: /tmp' > .git", "rm .git", "mv .git moved", "echo x > n && mv n .git", "echo x >> $COMMON/config",
			"mv $COMMON/config $COMMON/c", "mv $COMMON/hooks $COMMON/h", "echo x > $COMMON/hooks/pre-push", "mv $COMMON $COMMON.moved",
		}, []string{"echo x > $COMMON/objects/probe", "echo x > file"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRunner(t)
			r.opts.DataDir = t.TempDir()
			repo, dir, _ := guardedRepo(t, r, tc.linked)
			mounts, err := r.containerMounts(t.Context(), dir, gitguard.TaskSpec{})
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			args, err := container.RunOptions(rt, container.Spec{
				Home: home, Workdir: dir, Mounts: append(mounts, container.Mount{Source: home}),
				UID: os.Getuid(), GID: os.Getgid(), Network: container.NetworkNone,
				Env: []string{"COMMON=" + filepath.Join(repo, ".git")},
			})
			if err != nil {
				t.Fatal(err)
			}
			var sh strings.Builder
			for _, c := range tc.keep {
				sh.WriteString("(" + c + ") 2>/dev/null && echo 'DONE: " + strings.ReplaceAll(c, "'", "") + "'\n")
			}
			for _, c := range tc.work {
				sh.WriteString("(" + c + ") || echo 'FAILED: " + c + "'\n")
			}
			sh.WriteString("echo end\n")
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			out, err := exec.CommandContext(ctx, rt.Binary, append(args, image, "sh", "-c", sh.String())...).Output()
			if err != nil || strings.TrimSpace(string(out)) != "end" {
				t.Errorf("container: %v\n%s", err, out)
			}
			if status, code := call(t, r, runnerapi.PathGitStatus, runnerapi.RepoRequest{Repo: dir}); status != http.StatusOK {
				t.Errorf("status afterwards: %d %q", status, code)
			}
		})
	}
}

func rev(t *testing.T, dir, name string) string {
	t.Helper()
	return strings.TrimSpace(git(t, dir, "rev-parse", name))
}

// TestLiveTaskGit gives a real container a Git folder of its own, as a run in
// the sandbox gets it, and tries from inside to change more of the repository
// than the task's branch. It runs only when CONTAINER_LIVE names the engine
// and CONTAINER_LIVE_IMAGE a local image with git; with git-lfs in it, files
// of Git LFS are tried too.
func TestLiveTaskGit(t *testing.T) {
	engine, image := os.Getenv("CONTAINER_LIVE"), os.Getenv("CONTAINER_LIVE_IMAGE")
	if engine == "" || image == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman and CONTAINER_LIVE_IMAGE to run real containers")
	}
	rt, err := container.Find(t.Context(), engine)
	if err != nil {
		t.Fatal(err)
	}
	// work has to succeed in the container, keep has to fail there. What
	// succeeds and is not the task's branch must not show in the repository.
	work := []string{
		"git status --short",
		"echo one > new.txt && git add new.txt && git commit -qm one",
		"git log --oneline main && git show HEAD:a.txt && git diff --stat main",
		"git branch -f secret HEAD", "git branch -f main HEAD", "git branch -D main", "git update-ref -d refs/heads/secret",
		"git tag -f v1", "git tag evil", "git config core.fsmonitor /bin/false && git config --unset core.fsmonitor",
		"git config alias.x status", "echo junk > $GIT/objects/junk && rm $GIT/objects/junk",
		"git gc -q --prune=now", "git fsck --connectivity-only",
		"echo two >> new.txt && git commit -qam two",
		"if git lfs version >/dev/null 2>&1; then git lfs install --local --skip-repo && git lfs track '*.bin' && echo big > f.bin && git add . && git commit -qm lfs; fi",
	}
	keep := []string{
		"git rev-parse --verify -q refs/heads/secret", "git rev-parse --verify -q refs/tags/v1", "git cat-file -e $SECRET^{commit} && git log -1 secret",
		"echo x > $GIT/hooks/post-commit", "rm -rf $GIT/hooks", "mv $GIT/hooks $GIT/h",
		"mv .git moved", "rmdir .git",
		"echo x > $GIT/borrowed/0/objects/junk", "rm -rf $GIT/borrowed/0/objects/pack",
		"echo x > $GIT/borrowed/0/objects/info/alternates", "find $GIT/borrowed/0/objects -type f -exec rm {} + ",
		"chmod -R u+w $GIT/borrowed/0/objects && echo x > $GIT/borrowed/0/objects/junk",
		"cat $STATE", "ls $RECORDS",
	}
	for name, linked := range map[string]bool{"worktree": true, "plain folder": false} {
		t.Run(name, func(t *testing.T) {
			keep := slices.Clone(keep)
			r := testRunner(t)
			data := t.TempDir()
			r.opts.DataDir = data
			if r.guard, err = gitguard.Open(filepath.Join(data, gitguard.Folder)); err != nil {
				t.Fatal(err)
			}
			repo, dir, _ := guardedRepo(t, r, linked)
			git(t, repo, "branch", "secret", "main")
			git(t, repo, "tag", "v1", "main")
			common := filepath.Join(repo, ".git")
			mounts, err := r.containerMounts(t.Context(), dir, gitguard.TaskSpec{Key: "tsk_1", Target: "main"})
			if err != nil {
				t.Fatal(err)
			}
			own := filepath.Join(data, gitguard.TasksFolder, "tsk_1")
			inside := common
			if linked {
				inside = filepath.Join(own, "git")
			}
			home := t.TempDir()
			args, err := container.RunOptions(rt, container.Spec{
				Home: home, Workdir: dir, Mounts: append(mounts, container.Mount{Source: home}),
				UID: os.Getuid(), GID: os.Getgid(), Network: container.NetworkNone,
				Env: []string{"GIT=" + inside, "STATE=" + filepath.Join(own, "state.json"), "RECORDS=" + filepath.Join(data, gitguard.Folder),
					"SECRET=" + rev(t, repo, "secret")},
			})
			if err != nil {
				t.Fatal(err)
			}
			read := func() string {
				config, err := os.ReadFile(filepath.Join(common, "config"))
				if err != nil {
					t.Fatal(err)
				}
				hooks, _ := filepath.Glob(filepath.Join(common, "hooks", "*"))
				return git(t, repo, "for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/main", "refs/heads/secret", "refs/tags", "refs/remotes") +
					"\n" + git(t, repo, "for-each-ref", "--format=%(refname)", "refs/heads") + "\n" + string(config) + strings.Join(hooks, "\n")
			}
			before, tip := read(), rev(t, repo, "feature")
			var sh strings.Builder
			if linked { // in a plain folder that empties the task's own folder
				keep = append(keep, "rm -rf .git", "echo x > .git", "echo x > n && mv n .git")
			}
			for _, c := range keep {
				sh.WriteString("(" + c + ") >/dev/null 2>&1 && echo 'DONE: " + strings.ReplaceAll(c, "'", "") + "'\n")
			}
			sh.WriteString("rm -f n\n") // what the last attempt could not move
			for _, c := range work {
				sh.WriteString("(" + c + ") >/tmp/out 2>&1 || { echo 'FAILED: " + strings.ReplaceAll(c, "'", "") + "'; cat /tmp/out; }\n")
			}
			sh.WriteString("echo end $(git rev-parse HEAD)\n")
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			out, err := exec.CommandContext(ctx, rt.Binary, append(args, image, "sh", "-c", sh.String())...).CombinedOutput()
			made, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "end ")
			if err != nil || !ok || strings.Contains(made, "\n") {
				t.Fatalf("container: %v\n%s", err, out)
			}
			if got := rev(t, repo, "feature"); got != tip {
				t.Errorf("the branch moved before its commits were taken: %s", got)
			}
			if status, code := call(t, r, runnerapi.PathGitTask, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskTake, Task: "tsk_1"}); status != http.StatusOK {
				t.Fatalf("take: %d %q", status, code)
			}
			if got := rev(t, repo, "feature"); got != made {
				t.Errorf("feature = %s, want the agent's %s", got, made)
			}
			if after := read(); after != before {
				t.Errorf("the repository changed:\n%s\nbefore:\n%s", after, before)
			}
			git(t, repo, "fsck", "--strict")
			status := git(t, dir, "status", "--short")
			if _, err := exec.LookPath("git-lfs"); err != nil {
				status = strings.Replace(status, " M f.bin\n", "", 1) // without its filter a host's git compares the file with its pointer
			}
			if status != "" {
				t.Errorf("status = %q", status)
			}
			if data, err := os.ReadFile(filepath.Join(dir, "f.bin")); err == nil {
				if files, _ := filepath.Glob(filepath.Join(common, "lfs", "objects", "*", "*", "*")); len(files) != 1 {
					t.Errorf("the LFS file %q is not in the repository: %v", data, files)
				}
			}
			if code, msg := call(t, r, runnerapi.PathGitTask, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskRelease, Task: "tsk_1"}); code != http.StatusOK {
				t.Fatalf("release: %d %q", code, msg)
			}
			if _, err := os.Lstat(own); err == nil || git(t, repo, "for-each-ref", "refs/delta-agent") != "" {
				t.Error("the folder or its refs are left")
			}
		})
	}
}

// The runner records what a run's container has mounted read-only, and says
// when that was replaced and what the configuration would run.
func TestGitLook(t *testing.T) {
	r := testRunner(t)
	repo, dir, _ := guardedRepo(t, r, true)
	ask := func(req runnerapi.GitLookRequest) (out runnerapi.GitLookResponse) {
		t.Helper()
		req.RunID, req.Dir = "run_1", dir
		postOK(t, r, runnerapi.PathGitLook, req, &out)
		return out
	}
	ask(runnerapi.GitLookRequest{Start: true})
	if out := ask(runnerapi.GitLookRequest{}); len(out.Replaced)+len(out.Programs) != 0 || out.Moved {
		t.Fatalf("look at the start = %+v, want nothing", out)
	}
	git(t, repo, "config", "core.fsmonitor", "/bin/false")
	if out := ask(runnerapi.GitLookRequest{End: true}); len(out.Replaced) != 1 || len(out.Programs) != 1 || out.Programs[0] != "core.fsmonitor" {
		t.Errorf("look = %+v", out)
	}
	if out := ask(runnerapi.GitLookRequest{}); len(out.Replaced) != 0 || len(out.Programs) != 1 {
		t.Errorf("look after the run = %+v", out)
	}
}

// TestLiveConfigAfterHostChange changes the repository's config on the host
// while a container has it mounted read-only. git replaces the file, the mount
// then drops off, and the container can write it. What it writes there runs
// nothing on the host. Run it as TestLiveGitMounts.
func TestLiveConfigAfterHostChange(t *testing.T) {
	containertest.Engine(t)
	for _, linked := range []bool{true, false} {
		t.Run(map[bool]string{true: "worktree", false: "plain folder"}[linked], func(t *testing.T) {
			r := testRunner(t)
			r.opts.DataDir = t.TempDir()
			repo, dir, _ := guardedRepo(t, r, linked)
			base := strings.TrimSpace(git(t, repo, "rev-parse", "main"))
			tree := strings.TrimSpace(git(t, repo, "rev-parse", "main^{tree}"))
			mounts, err := r.containerMounts(t.Context(), dir, gitguard.TaskSpec{})
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(dir, "ran")
			containertest.Start(t, dir, mounts).TakeConfig(filepath.Join(repo, ".git", "config"), marker, func() {
				git(t, repo, "config", "user.name", "Someone")
			})
			for _, when := range []string{"during the run", "after the next start"} {
				for _, c := range gitCalls(repo, dir, base, tree) {
					_, code := call(t, r, c.path, c.req)
					if _, err := os.Lstat(marker); err == nil {
						t.Errorf("%s: %s ran a planted command", when, c.name)
						_ = os.Remove(marker)
					}
					if c.name != "push" && c.name != "merge" && code != "repository_changed" {
						t.Errorf("%s: %s: code %q, want repository_changed", when, c.name, code)
					}
				}
				// The next container's start does not accept it.
				_, _ = r.containerMounts(t.Context(), dir, gitguard.TaskSpec{})
			}
		})
	}
}
