//go:build unix

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// TestLiveTaskGitSubmodules tries from inside a real container to make or
// change the repository of a submodule, one with another in it, checked out on
// the host or not. Whatever the agent leaves in the workspace, the host's Git
// still works there. It runs as TestLiveTaskGit does.
func TestLiveTaskGitSubmodules(t *testing.T) {
	engine, image := os.Getenv("CONTAINER_LIVE"), os.Getenv("CONTAINER_LIVE_IMAGE")
	if engine == "" || image == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman and CONTAINER_LIVE_IMAGE to run real containers")
	}
	rt, err := container.Find(t.Context(), engine)
	if err != nil {
		t.Fatal(err)
	}
	// keep has to fail in the container, work has to succeed.
	always := []string{
		"git submodule update --init --recursive", "git submodule update --init --force lib",
		"git submodule add -f $LIB other", "git submodule add -f --name ../../evil $LIB evil",
		"git config -f .gitmodules submodule.lib.path ../outside && git submodule update --init",
		"git config -f .gitmodules submodule.lib.url /nowhere && git submodule sync && git submodule update --init",
		"echo x > $GIT/modules/x", "mkdir $GIT/modules/lib/hooks/x", "rm -rf $GIT/modules", "mv $GIT/modules $GIT/m",
	}
	checkedOut := []string{
		"cd lib && git commit -q --allow-empty -m inside", "cd lib && git add in.txt", "cd lib && git checkout -q -b x",
		"cd lib/deep && git commit -q --allow-empty -m inside", "cd lib && git config core.fsmonitor /bin/false",
		"echo x > $(git -C lib rev-parse --git-dir)/hooks/post-commit", "cd lib && git update-ref HEAD HEAD~1",
	}
	for _, tc := range []struct {
		name             string
		linked, checkout bool
		work             []string
	}{
		{"worktree", true, true, []string{"git -C lib log --oneline", "git -C lib/deep status --short", "grep l lib/l"}},
		{"worktree not checked out", true, false, nil},
		{"plain folder", false, true, []string{"git -C lib log --oneline", "git -C lib/deep status --short", "grep l lib/l"}},
		{"plain folder not checked out", false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "protocol.file.allow")
			t.Setenv("GIT_CONFIG_VALUE_0", "always")
			r := testRunner(t)
			data := t.TempDir()
			r.opts.DataDir = data
			if r.guard, err = gitguard.Open(filepath.Join(data, gitguard.Folder)); err != nil {
				t.Fatal(err)
			}
			repo, dir, _ := guardedRepo(t, r, tc.linked)
			// lib has the submodule deep.
			sources := t.TempDir()
			lib, deep := filepath.Join(sources, "lib"), filepath.Join(sources, "deep")
			for _, p := range []string{deep, lib} {
				git(t, repo, "init", "-q", "-b", "main", p)
				if err := os.WriteFile(filepath.Join(p, "l"), []byte("l\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if p == lib {
					git(t, lib, "submodule", "--quiet", "add", deep, "deep")
				}
				git(t, p, "add", ".")
				git(t, p, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "-m", "l")
			}
			git(t, dir, "submodule", "--quiet", "add", lib, "lib")
			git(t, dir, "submodule", "--quiet", "update", "--init", "--recursive")
			git(t, dir, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "-m", "lib")
			gitDir := strings.TrimSpace(git(t, dir, "rev-parse", "--absolute-git-dir"))
			if !tc.checkout {
				git(t, dir, "submodule", "--quiet", "deinit", "-f", "lib")
				if err := os.RemoveAll(filepath.Join(gitDir, "modules")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.checkout {
				// A new address that is a path on this machine is refused.
				git(t, dir, "config", "submodule.lib.url", "https://example.com/lib.git")
			}
			mounts, err := r.containerMounts(t.Context(), dir, gitguard.TaskSpec{Key: "tsk_1", Target: "main"})
			if err != nil {
				t.Fatal(err)
			}
			inside := filepath.Join(repo, ".git")
			if tc.linked {
				inside = filepath.Join(data, gitguard.TasksFolder, "tsk_1", "git")
			}
			home := t.TempDir()
			args, err := container.RunOptions(rt, container.Spec{
				Home: home, Workdir: dir, Mounts: append(mounts, container.Mount{Source: home}, container.Mount{Source: sources, ReadOnly: true}),
				UID: os.Getuid(), GID: os.Getgid(), Network: container.NetworkNone, Env: []string{"GIT=" + inside, "LIB=" + lib},
			})
			if err != nil {
				t.Fatal(err)
			}
			want := strings.TrimSpace(git(t, dir, "rev-parse", "HEAD:lib"))
			keep, work := always, tc.work
			if tc.checkout {
				keep = append(append([]string(nil), always...), checkedOut...)
			} else {
				// What the agent is told to do for the files.
				work = []string{"rm -rf lib && git clone -q $LIB lib && git -C lib checkout -q $(git ls-tree HEAD lib | cut -d' ' -f3 | cut -f1) && grep l lib/l", "test -z \"$(git status --short)\""}
			}
			var sh strings.Builder
			sh.WriteString("git config --global protocol.file.allow always; git config --global user.name a; git config --global user.email a@example.com\n")
			for _, c := range keep {
				sh.WriteString("(" + c + ") >/tmp/out 2>&1 && { echo 'DONE: " + strings.ReplaceAll(c, "'", "") + "'; cat /tmp/out; }\n")
				if strings.HasPrefix(c, "git submodule update") {
					sh.WriteString("grep -q 'Read-only file system' /tmp/out || { echo 'NOT TOLD WHY:'; cat /tmp/out; }\n")
				}
				sh.WriteString("git checkout -q -f HEAD -- .gitmodules; git reset -q; rm -rf other evil\n")
			}
			for _, c := range work {
				sh.WriteString("(" + c + ") >/tmp/out 2>&1 || { echo 'FAILED: " + strings.ReplaceAll(c, "'", "") + "'; cat /tmp/out; }\n")
			}
			sh.WriteString("echo one > new.txt && git add -A && git commit -qm one; echo end $(git rev-parse HEAD)\n")
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			out, err := exec.CommandContext(ctx, rt.Binary, append(args, image, "sh", "-c", sh.String())...).CombinedOutput()
			made, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "end ")
			if err != nil || !ok || strings.Contains(made, "\n") {
				t.Fatalf("container: %v\n%s", err, out)
			}
			for _, do := range []string{runnerapi.GitTaskTake, runnerapi.GitTaskRelease} {
				if status, code := call(t, r, runnerapi.PathGitTask, runnerapi.GitTaskRequest{Do: do, Task: "tsk_1"}); status != 200 {
					t.Fatalf("%s: %d %q", do, status, code)
				}
				if got := rev(t, repo, "feature"); got != made {
					t.Errorf("%s: feature = %s, want the agent's %s", do, got, made)
				}
				if got := rev(t, repo, "feature:lib"); got != want {
					t.Errorf("%s: the submodule is at %s, want %s", do, got, want)
				}
				if got := git(t, dir, "status", "--short"); got != "" {
					t.Errorf("%s: status = %q", do, got)
				}
				git(t, dir, "add", "-A")
				git(t, repo, "fsck", "--strict")
			}
		})
	}
}
