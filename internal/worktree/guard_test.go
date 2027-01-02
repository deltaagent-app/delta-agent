//go:build unix

package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/confine"
	"deltaagent.app/delta-agent/internal/gitguard"
)

// guardedTask is a task's folder that an isolated agent works in, with a
// remote to push to and uncommitted work.
type guardedTask struct {
	m                        *Manager
	repo, dir, branch, base  string
	baseTree, remote, marker string
}

// newGuardedTask makes the folder: a linked worktree, or the plain checkout.
func newGuardedTask(t *testing.T, linked bool) *guardedTask {
	t.Helper()
	repo, bare, wt, branch := prRepo(t)
	onGitHub(t, repo, "origin", bare)
	stubGH(t)
	// The stub asks git for the state of its folder, as gh does.
	stub, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(stub)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(string(body), "#!/bin/sh\n", "#!/bin/sh\ngit status --porcelain >/dev/null 2>&1\n", 1)
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := gitguard.Open(filepath.Join(t.TempDir(), gitguard.Folder))
	if err != nil {
		t.Fatal(err)
	}
	g := &guardedTask{m: &Manager{Root: filepath.Dir(wt), Guard: store}, repo: repo, dir: wt, branch: branch,
		remote: bare, marker: filepath.Join(t.TempDir(), "ran")}
	// What git starts could not leave the mark otherwise.
	marks, err := filepath.EvalSymlinks(filepath.Dir(g.marker))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(confine.AllowForTest(marks))
	if !linked {
		runGit(t, repo, "worktree", "remove", "--force", wt)
		runGit(t, repo, "switch", branch)
		g.dir = repo
	}
	g.base = strings.TrimSpace(runGit(t, repo, "rev-parse", "main"))
	if g.baseTree, err = Snapshot(t.Context(), g.dir); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Isolate(t.Context(), g.dir, gitguard.Options{}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(g.dir, "a.txt"), "changed\n")
	return g
}

// plant fills a Git folder with configuration and hooks that all write the
// marker.
func (g *guardedTask) plant(t *testing.T, gitDir string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "planted")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"$0 $*\" >> '"+g.marker+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(gitDir, "planted-hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pre-push", "pre-commit", "post-checkout", "pre-merge-commit", "post-merge",
		"reference-transaction", "post-index-change", "commit-msg"} {
		if err := os.Symlink(script, filepath.Join(hooks, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(gitDir, "info", "attributes"), "* filter=planted diff=planted merge=planted\n")
	for _, kv := range [][2]string{
		{"core.fsmonitor", script}, {"core.hooksPath", hooks}, {"core.sshCommand", script}, {"diff.external", script},
		{"filter.planted.clean", script}, {"filter.planted.smudge", script}, {"diff.planted.textconv", script},
		{"merge.planted.driver", script}, {"credential.helper", script}, {"gpg.program", script},
	} {
		if out, err := exec.Command("git", "config", "-f", filepath.Join(gitDir, "config"), kv[0], kv[1]).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v: %s", err, out)
		}
	}
}

// plainGit is git as a person runs it, outside the guard.
func plainGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// copyGitDir copies a Git folder whole, so that every command would work in
// the copy.
func copyGitDir(t *testing.T, from, to string) {
	t.Helper()
	between := filepath.Join(t.TempDir(), "copy") // to can lie in from
	for _, c := range [][2]string{{from, between}, {between, to}} {
		if err := os.CopyFS(c[1], os.DirFS(c[0])); err != nil {
			t.Fatal(err)
		}
	}
}

// operations are what Delta Agent does with a task's work.
func (g *guardedTask) operations() []struct {
	name string
	run  func(context.Context) error
} {
	type op = struct {
		name string
		run  func(context.Context) error
	}
	return []op{
		{"status", func(ctx context.Context) error { _, err := Status(ctx, g.dir); return err }},
		{"clean", func(ctx context.Context) error { _, err := g.m.Clean(ctx, g.dir); return err }},
		{"tree state", func(ctx context.Context) error { _, _, err := TreeState(ctx, g.dir); return err }},
		{"diff", func(ctx context.Context) error { _, err := g.m.Diff(ctx, g.repo, g.dir, g.base); return err }},
		{"diff summary", func(ctx context.Context) error { _, err := g.m.DiffSummary(ctx, g.dir, g.base); return err }},
		{"snapshot", func(ctx context.Context) error { _, err := Snapshot(ctx, g.dir); return err }},
		{"snapshot diff", func(ctx context.Context) error { _, err := SnapshotDiff(ctx, g.dir, g.baseTree); return err }},
		{"branches", func(ctx context.Context) error {
			_, _, err := BranchStatus(ctx, g.dir, g.branch, "main", g.m.Root)
			return err
		}},
		{"commit", func(ctx context.Context) error {
			if err := addAll(ctx, g.dir, nil, nil); err != nil {
				return err
			}
			_, err := git(ctx, g.dir, "-c", "user.name=A", "-c", "user.email=a@example.com",
				"commit", "--quiet", "--no-verify", "--allow-empty", "-m", "more")
			return err
		}},
		{"push", func(ctx context.Context) error {
			_, err := g.m.OpenPullRequest(ctx, PullRequestInput{Repo: g.repo, Worktree: g.dir, Branch: g.branch,
				BaseBranch: "main", Title: "t", Provider: ProviderGitHub})
			return err
		}},
		{"merge", func(ctx context.Context) error {
			_, err := MergeInto(ctx, g.dir, g.branch, "main", nil)
			return err
		}},
		{"remove", func(ctx context.Context) error {
			if g.dir == g.repo {
				return nil
			}
			return g.m.Remove(ctx, g.repo, g.dir)
		}},
	}
}

// ran is what the planted commands wrote.
func (g *guardedTask) ran(t *testing.T) string {
	t.Helper()
	return readLog(t, g.marker)
}

// allRefused runs every operation and asserts that none ran what was planted
// and that those which read the folder say why they refuse.
func (g *guardedTask) allRefused(t *testing.T) {
	t.Helper()
	for _, op := range g.operations() {
		err := op.run(t.Context())
		if out := g.ran(t); out != "" {
			t.Errorf("%s ran a planted command: %s", op.name, out)
			_ = os.Remove(g.marker)
		}
		switch op.name {
		case "status", "clean", "tree state", "diff", "snapshot", "snapshot diff":
			if !errors.Is(err, ErrRepositoryChanged) {
				t.Errorf("%s = %v, want ErrRepositoryChanged", op.name, err)
			}
		}
	}
}

func TestReplacedGitFileOfAWorktreeRunsNothing(t *testing.T) {
	g := newGuardedTask(t, true)
	own := filepath.Join(g.dir, ".own-git")
	copyGitDir(t, filepath.Join(g.repo, ".git"), own)
	g.plant(t, own)
	writeFile(t, filepath.Join(own, "HEAD"), "ref: refs/heads/"+g.branch+"\n")
	writeFile(t, filepath.Join(g.dir, ".git"), "gitdir: "+own+"\n")
	g.allRefused(t)
}

func TestReplacedGitFolderOfAPlainCheckoutRunsNothing(t *testing.T) {
	g := newGuardedTask(t, false)
	git := filepath.Join(g.dir, ".git")
	if err := os.Rename(git, filepath.Join(g.dir, ".moved")); err != nil {
		t.Fatal(err)
	}
	copyGitDir(t, filepath.Join(g.dir, ".moved"), git)
	g.plant(t, git)
	g.allRefused(t)
}

func TestNestedRepositoryInTheIndexRunsNothing(t *testing.T) {
	for _, tc := range []struct {
		name             string
		linked, isolated bool
	}{
		{"worktree", true, true}, {"plain folder", false, true}, {"worktree without isolation", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGuardedTask(t, tc.linked)
			if !tc.isolated {
				// No record: only the rule about nested repositories is left.
				g.m.Guard.Forget(g.dir)
			}
			nested := filepath.Join(g.dir, "nested")
			plainGit(t, g.dir, "init", nested)
			writeFile(t, filepath.Join(nested, "f"), "1\n")
			for _, args := range [][]string{{"add", "f"}, {"-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-m", "n"}} {
				cmd := exec.Command("git", append([]string{"-C", nested}, args...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			writeFile(t, filepath.Join(g.dir, ".gitmodules"),
				"[submodule \"nested\"]\n\tpath = nested\n\turl = ./nested\n\tignore = none\n\tfetchRecurseSubmodules = true\n")
			runGit(t, g.dir, "add", ".gitmodules", "nested")
			g.plant(t, filepath.Join(nested, ".git"))
			writeFile(t, filepath.Join(nested, "f"), "2\n")

			for _, op := range g.operations() {
				err := op.run(t.Context())
				if out := g.ran(t); out != "" {
					t.Errorf("%s ran a planted command: %s", op.name, out)
					_ = os.Remove(g.marker)
				}
				// The staged files stop a merge and the changes a removal.
				if err != nil && op.name != "merge" && op.name != "remove" {
					t.Errorf("%s: %v", op.name, err)
				}
			}
		})
	}
}

// A Git folder the agent shares can name another one in files that no mount
// protects.
func TestRedirectedSharedGitFolderRunsNothing(t *testing.T) {
	for _, where := range []string{"the worktree's own", "the shared one"} {
		t.Run(where, func(t *testing.T) {
			g := newGuardedTask(t, true)
			common := filepath.Join(g.repo, ".git")
			own := filepath.Join(common, "other")
			copyGitDir(t, common, own)
			g.plant(t, own)
			at := common
			if where == "the worktree's own" {
				at = strings.TrimSpace(runGit(t, g.dir, "rev-parse", "--absolute-git-dir"))
			}
			writeFile(t, filepath.Join(at, "commondir"), own+"\n")
			g.allRefused(t)
			g.dir = g.repo
			if where == "the shared one" {
				g.allRefused(t)
			}
		})
	}
}

// A checkout listed in the shared Git folder can be any folder.
func TestListedCheckoutOfAnotherRepositoryIsNotEntered(t *testing.T) {
	g := newGuardedTask(t, true)
	common := filepath.Join(g.repo, ".git")
	runGit(t, g.repo, "switch", "--detach")
	evil := filepath.Join(g.dir, "checkout")
	copyGitDir(t, common, filepath.Join(evil, ".git"))
	g.plant(t, filepath.Join(evil, ".git"))
	writeFile(t, filepath.Join(evil, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(common, "worktrees", "x", "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(common, "worktrees", "x", "commondir"), "../..\n")
	writeFile(t, filepath.Join(common, "worktrees", "x", "gitdir"), filepath.Join(evil, ".git")+"\n")
	for _, op := range g.operations() {
		_ = op.run(t.Context())
		if out := g.ran(t); out != "" {
			t.Errorf("%s ran a planted command: %s", op.name, out)
			_ = os.Remove(g.marker)
		}
	}
}

// The repository's own configuration keeps working in a folder that is pinned:
// filters, and the hooks of a push and a merge.
func TestGuardedTaskWorksAsBefore(t *testing.T) {
	for _, linked := range []bool{true, false} {
		name := map[bool]string{true: "worktree", false: "plain folder"}[linked]
		t.Run(name, func(t *testing.T) {
			g := newGuardedTask(t, linked)
			hookLog := filepath.Join(filepath.Dir(g.marker), "hooks.log")
			for _, h := range []string{"pre-push", "post-merge"} {
				// The environment must not pin the hook's own git commands.
				body := "#!/bin/sh\nother=$(mktemp -d)\ngit init -q \"$other\" && git -C \"$other\" rev-parse --absolute-git-dir >/dev/null || exit 1\n" +
					"[ \"$(git -C \"$other\" rev-parse --show-toplevel)\" = \"$(cd \"$other\" && pwd -P)\" ] || exit 1\n" +
					"[ -z \"$(git config core.hooksPath)\" ] || exit 1\n" +
					"[ " + h + " = post-merge ] || git config --get-regexp '^remote[.]platform-' >/dev/null || exit 1\n" +
					"rm -rf \"$other\"\necho " + h + " $(git rev-parse --show-toplevel) >> '" + hookLog + "'\n"
				if err := os.WriteFile(filepath.Join(g.repo, ".git", "hooks", h), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			plainGit(t, g.repo, "config", "filter.up.clean", "tr a-z A-Z")
			plainGit(t, g.repo, "config", "filter.up.smudge", "cat")
			writeFile(t, filepath.Join(g.dir, ".gitattributes"), "*.up filter=up\n")
			writeFile(t, filepath.Join(g.dir, "x.up"), "shout\n")

			st, err := Status(t.Context(), g.dir)
			if err != nil || st.Branch != g.branch || len(st.Entries) != 3 {
				t.Fatalf("status = %+v, %v", st, err)
			}
			diff, err := g.m.Diff(t.Context(), g.repo, g.dir, g.base)
			if err != nil || len(diff.Files) != 4 {
				t.Fatalf("diff = %+v, %v", diff, err)
			}
			if diff, err = SnapshotDiff(t.Context(), g.dir, g.baseTree); err != nil || !strings.Contains(diff.Patch, "+SHOUT") {
				t.Fatalf("snapshot diff = %+v, %v; want the clean filter's output", diff, err)
			}
			runGit(t, g.dir, "add", "-A")
			runGit(t, g.dir, "commit", "-m", "work")
			if _, clean, err := TreeState(t.Context(), g.dir); err != nil || !clean {
				t.Fatalf("tree state = %v, %v; want clean", clean, err)
			}
			pr, err := g.m.OpenPullRequest(t.Context(), PullRequestInput{Repo: g.repo, Worktree: g.dir, Branch: g.branch,
				BaseBranch: "main", Title: "t", Provider: ProviderGitHub})
			if err != nil || pr.URL == "" || !remoteHas(t, g.remote, g.branch) {
				t.Fatalf("push = %+v, %v", pr, err)
			}
			if !linked {
				runGit(t, g.repo, "switch", "main")
			}
			out, err := MergeInto(t.Context(), g.repo, g.branch, "main", nil)
			if err != nil || out.Method != MergeInCheckout {
				t.Fatalf("merge = %+v, %v", out, err)
			}
			if got := readLog(t, hookLog); !strings.Contains(got, "pre-push") || !strings.Contains(got, "post-merge") {
				t.Errorf("hooks ran: %q, want pre-push and post-merge", got)
			}
			if linked {
				if err := g.m.Remove(t.Context(), g.repo, g.dir); err != nil || Exists(g.dir) {
					t.Fatalf("remove: %v", err)
				}
			}
		})
	}
}

// A submodule that moved to another commit is part of a snapshot, and one
// that is not checked out stays.
func TestSnapshotKeepsSubmodules(t *testing.T) {
	repo, sub := newTestRepo(t), newTestRepo(t)
	for _, name := range []string{"one", "two"} {
		runGit(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", sub, name)
	}
	runGit(t, repo, "commit", "-m", "submodules")
	if err := os.RemoveAll(filepath.Join(repo, "two")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "two"), 0o755); err != nil {
		t.Fatal(err)
	}
	head := strings.TrimSpace(runGit(t, repo, "rev-parse", "HEAD^{tree}"))
	if tree, err := Snapshot(t.Context(), repo); err != nil || tree != head {
		t.Fatalf("snapshot = %s, %v; want HEAD's tree %s", tree, err, head)
	}
	one := filepath.Join(repo, "one")
	writeFile(t, filepath.Join(one, "b.txt"), "b\n")
	runGit(t, one, "add", ".")
	runGit(t, one, "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-m", "b")
	diff, err := SnapshotDiff(t.Context(), repo, head)
	if err != nil || len(diff.Files) != 1 || diff.Files[0].Path != "one" {
		t.Fatalf("diff = %+v, %v; want the moved submodule", diff, err)
	}
}
