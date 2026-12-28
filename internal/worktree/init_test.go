package worktree

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// InitRepository commits without the person's git identity and despite a
// global config that signs every commit and a pre-commit hook that fails.
func TestInitRepositoryIgnoresThePersonsGitConfig(t *testing.T) {
	requireGit(t)
	home := t.TempDir()
	hooks := filepath.Join(home, "hooks")
	if runtime.GOOS != "windows" {
		writeFile(t, filepath.Join(hooks, "pre-commit"), "#!/bin/sh\nexit 1\n")
		if err := os.Chmod(filepath.Join(hooks, "pre-commit"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	global := filepath.Join(home, "gitconfig")
	writeFile(t, global, "[commit]\n\tgpgsign = true\n[user]\n\tuseConfigOnly = true\n[core]\n\thooksPath = "+filepath.ToSlash(hooks)+"\n")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "README.md"), "# Sample\n")
	writeFile(t, filepath.Join(dir, "src", "app.py"), "print('hi')\n")
	author := Author{Name: "Delta Agent", Email: "platform@localhost"}
	if err := InitRepository(context.Background(), dir, "Start the sample project", author); err != nil {
		t.Fatal(err)
	}
	if branch := strings.TrimSpace(runGit(t, dir, "rev-parse", "--abbrev-ref", "HEAD")); branch != "main" {
		t.Errorf("branch = %q, want main", branch)
	}
	if who := strings.TrimSpace(runGit(t, dir, "log", "-1", "--format=%an <%ae>|%s")); who != "Delta Agent <platform@localhost>|Start the sample project" {
		t.Errorf("commit = %q", who)
	}
	if files := strings.Fields(runGit(t, dir, "ls-files")); strings.Join(files, " ") != "README.md src/app.py" {
		t.Errorf("committed files = %v", files)
	}
	if status := strings.TrimSpace(runGit(t, dir, "status", "--porcelain")); status != "" {
		t.Errorf("work tree is not clean after the commit:\n%s", status)
	}
}

// An empty folder gets a commit too, so tasks can branch from it.
func TestInitRepositoryInAnEmptyFolder(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	if err := InitRepository(t.Context(), dir, "Start the project", Author{Name: "Delta Agent", Email: "platform@localhost"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runGit(t, dir, "log", "--format=%s")); got != "Start the project" {
		t.Errorf("commits = %q", got)
	}
}
