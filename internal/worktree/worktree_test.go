package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := git(context.Background(), dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

// newTestRepo creates a temp git repo with one commit.
func newTestRepo(t *testing.T) string {
	t.Helper()
	requireGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Delta Agent Test")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")
	return dir
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestExistsChecked(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		path string
		want bool
	}{
		{name: "empty", path: ""},
		{name: "missing", path: filepath.Join(dir, "missing")},
		{name: "file", path: file},
		{name: "not a directory ancestor", path: filepath.Join(file, "child")},
		{name: "directory", path: dir, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExistsChecked(tc.path)
			if err != nil || got != tc.want {
				t.Fatalf("ExistsChecked(%q) = %v, %v; want %v, nil", tc.path, got, err, tc.want)
			}
		})
	}
}

func TestExistsCheckedReturnsInspectionError(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	parent := t.TempDir()
	path := filepath.Join(parent, "worktree")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if _, err := os.Stat(path); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 parent = %v, want permission denied", err)
	}
	got, err := ExistsChecked(path)
	if got || !errors.Is(err, ErrInspection) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("ExistsChecked(%q) = %v, %v; want false, ErrInspection wrapping permission denied", path, got, err)
	}
	// The convenience wrapper keeps its historical fail-open contract.
	if Exists(path) {
		t.Fatalf("Exists(%q) = true for an uninspectable path", path)
	}
}

func TestCreateDoesNotPruneUninspectableWorktree(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	existing, err := m.Create(ctx, repo, "tsk_unreadable", "Unreadable")
	if err != nil {
		t.Fatalf("Create existing: %v", err)
	}
	// Delta Agent can stat the final directory, but git cannot read its .git
	// file. A repo-wide prune would unregister it and lose its index/HEAD.
	if err := os.Chmod(existing.Path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(existing.Path, 0o755) })
	if exists, err := ExistsChecked(existing.Path); err != nil || !exists {
		t.Fatalf("Delta Agent stat of mode-000 worktree = %v, %v; want true, nil", exists, err)
	}
	before := runGit(t, repo, "worktree", "list", "--porcelain")
	if !strings.Contains(before, "worktree "+existing.Path+"\nHEAD ") {
		t.Fatalf("registration before Create = %q", before)
	}

	if _, err := m.Create(ctx, repo, "tsk_other", "Other"); err != nil {
		t.Fatalf("Create other: %v", err)
	}
	after := runGit(t, repo, "worktree", "list", "--porcelain")
	if !strings.Contains(after, "worktree "+existing.Path+"\nHEAD ") {
		t.Fatalf("Create pruned an uninspectable worktree registration: %q", after)
	}
}

func TestCreateFailsClosedOnUninspectableTarget(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	ctx := context.Background()
	repo := newTestRepo(t)
	root := t.TempDir()
	m := New(root)
	existing, err := m.Create(ctx, repo, "tsk_existing", "Existing")
	if err != nil {
		t.Fatalf("Create existing: %v", err)
	}
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if _, err := m.Create(ctx, repo, "tsk_blocked", "Blocked"); !errors.Is(err, ErrInspection) || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Create under mode-000 root = %v, want ErrInspection wrapping permission denied", err)
	}
	if out := runGit(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(out, existing.Path) {
		t.Fatalf("failed Create pruned the existing worktree: %q", out)
	}
}

func TestCleanDiffAndRemoveFailClosedOnUninspectableWorktree(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	ctx := context.Background()
	repo := newTestRepo(t)
	root := t.TempDir()
	m := New(root)
	wt, err := m.Create(ctx, repo, "tsk_clean_blocked", "Blocked")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })

	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{name: "clean", run: func() error { _, err := m.Clean(ctx, wt.Path); return err }},
		{name: "diff", run: func() error { _, err := m.Diff(ctx, repo, wt.Path, wt.BaseCommit); return err }},
		{name: "remove", run: func() error { return m.Remove(ctx, repo, wt.Path) }},
		{name: "remove force", run: func() error { return m.RemoveForce(ctx, repo, wt.Path) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); !errors.Is(err, ErrInspection) || !errors.Is(err, os.ErrPermission) {
				t.Fatalf("error = %v, want ErrInspection wrapping permission denied", err)
			}
		})
	}
	if out := runGit(t, repo, "worktree", "list", "--porcelain"); !strings.Contains(out, wt.Path) {
		t.Fatalf("failed cleanup pruned the worktree registration: %q", out)
	}
}

func TestCreateDiffCleanRemove(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	m := New(root)

	wt, err := m.Create(ctx, repo, "tsk_abc123def456", "Fix the login bug")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !strings.HasPrefix(wt.Branch, "fix-the-login-bug-") {
		t.Fatalf("branch = %q", wt.Branch)
	}
	if wt.Path != filepath.Join(root, "tsk_abc123def456") {
		t.Fatalf("path = %q", wt.Path)
	}
	if len(wt.BaseCommit) != 40 || wt.BaseBranch != "main" {
		t.Fatalf("base = %q/%q", wt.BaseCommit, wt.BaseBranch)
	}

	writeFile(t, filepath.Join(wt.Path, "a.txt"), "two\n")
	writeFile(t, filepath.Join(wt.Path, "b.txt"), "new\nline\n")

	diff, err := m.Diff(ctx, repo, wt.Path, wt.BaseCommit)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	byPath := map[string]int{}
	for i, f := range diff.Files {
		byPath[f.Path] = i
	}
	a, ok := byPath["a.txt"]
	if !ok || diff.Files[a].Status != "modified" || diff.Files[a].Additions != 1 || diff.Files[a].Deletions != 1 {
		t.Fatalf("a.txt entry = %+v", diff.Files)
	}
	bi, ok := byPath["b.txt"]
	if !ok || diff.Files[bi].Status != "untracked" || diff.Files[bi].Additions != 2 {
		t.Fatalf("b.txt entry = %+v", diff.Files)
	}
	if !strings.Contains(diff.Patch, "+++ b/b.txt") || !strings.Contains(diff.Patch, "+new") {
		t.Fatalf("patch does not include the untracked file:\n%s", diff.Patch)
	}
	if diff.Branch != wt.Branch || diff.WorktreePath != wt.Path {
		t.Fatalf("diff metadata = %+v", diff)
	}

	clean, err := m.Clean(ctx, wt.Path)
	if err != nil || clean {
		t.Fatalf("Clean = %v, %v; want false", clean, err)
	}
	if err := m.Remove(ctx, repo, wt.Path); !errors.Is(err, ErrDirty) {
		t.Fatalf("Remove dirty error = %v, want ErrDirty", err)
	}

	// Restore the worktree and remove it cleanly.
	runGit(t, wt.Path, "checkout", "--", "a.txt")
	if err := os.Remove(filepath.Join(wt.Path, "b.txt")); err != nil {
		t.Fatal(err)
	}
	if clean, err := m.Clean(ctx, wt.Path); err != nil || !clean {
		t.Fatalf("Clean after restore = %v, %v", clean, err)
	}
	if err := m.Remove(ctx, repo, wt.Path); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if Exists(wt.Path) {
		t.Fatalf("worktree %s still exists", wt.Path)
	}
	// The branch is deliberately kept.
	if out := runGit(t, repo, "branch", "--list", wt.Branch); !strings.Contains(out, wt.Branch) {
		t.Fatalf("branch %s was deleted: %q", wt.Branch, out)
	}

	// A second create for the same task reattaches to the kept branch.
	again, err := m.Create(ctx, repo, "tsk_abc123def456", "Fix the login bug")
	if err != nil {
		t.Fatalf("Create after cleanup: %v", err)
	}
	if again.Branch != wt.Branch {
		t.Fatalf("branch after re-create = %q, want %q", again.Branch, wt.Branch)
	}
}

func TestCreateRecreatesMissingWorktree(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	wt, err := m.Create(ctx, repo, "tsk_missing_wt", "Gone")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Simulate a worktree directory deleted outside git.
	if err := os.RemoveAll(wt.Path); err != nil {
		t.Fatal(err)
	}
	again, err := m.Create(ctx, repo, "tsk_missing_wt", "Gone")
	if err != nil {
		t.Fatalf("Create after directory removal: %v", err)
	}
	if !Exists(again.Path) || again.Branch != wt.Branch {
		t.Fatalf("recreated worktree = %+v", again)
	}
}

func TestCreateReattachRecoversOriginalBaseAfterMainAdvances(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_reattach_base"
	const title = "Keep the original base"
	created, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	originalBase := created.BaseCommit
	if err := m.Remove(ctx, repo, created.Path); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	writeFile(t, filepath.Join(repo, "main.txt"), "main advanced\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "advance main")
	currentHead := trimNL(runGit(t, repo, "rev-parse", "HEAD"))
	if currentHead == originalBase {
		t.Fatal("main did not advance")
	}

	again, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create after cleanup: %v", err)
	}
	if again.Branch != created.Branch {
		t.Fatalf("recreated branch = %q, want %q", again.Branch, created.Branch)
	}
	if again.BaseCommit != originalBase || again.BaseCommit == currentHead {
		t.Fatalf("recreated base = %q, want original %q rather than current HEAD %q", again.BaseCommit, originalBase, currentHead)
	}
	if again.BaseBranch != "main" {
		t.Fatalf("recreated base branch = %q, want main", again.BaseBranch)
	}
}

func TestCreateRecreatesMissingWorktreeUnderSymlinkedRoot(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	actualRoot := t.TempDir()
	root := filepath.Join(t.TempDir(), "worktrees")
	if err := os.Symlink(actualRoot, root); err != nil {
		t.Skipf("symlinks are not supported: %v", err)
	}
	m := New(root)
	const taskID = "tsk_missing_link_root"
	const title = "Missing under symlinked root"
	wt, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := os.RemoveAll(wt.Path); err != nil {
		t.Fatal(err)
	}
	again, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create after directory removal: %v", err)
	}
	if again.Path != wt.Path || again.Branch != wt.Branch || !Exists(again.Path) {
		t.Fatalf("recreated worktree = %+v, want path %q and branch %q", again, wt.Path, wt.Branch)
	}
}

func TestCreateRecreatesLockedMissingWorktree(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	wt, err := m.Create(ctx, repo, "tsk_locked_missing", "Locked")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	runGit(t, repo, "worktree", "lock", "--reason", "test", wt.Path)
	if err := os.RemoveAll(wt.Path); err != nil {
		t.Fatal(err)
	}
	again, err := m.Create(ctx, repo, "tsk_locked_missing", "Locked")
	if err != nil {
		t.Fatalf("Create after locked directory removal: %v", err)
	}
	if again.Branch != wt.Branch || !Exists(again.Path) {
		t.Fatalf("recreated worktree = %+v, want branch %q", again, wt.Branch)
	}
}

func TestCreateRequiresCommit(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	m := New(t.TempDir())
	if _, err := m.Create(context.Background(), dir, "tsk_empty", "No commits"); !errors.Is(err, ErrNoCommit) {
		t.Fatalf("Create error = %v, want ErrNoCommit", err)
	}
}

func TestCreateRejectsExistingPath(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	root := t.TempDir()
	m := New(root)
	if _, err := m.Create(ctx, repo, "tsk_same", "Title"); err != nil {
		t.Fatalf("first Create: %v", err)
	}
	if _, err := m.Create(ctx, repo, "tsk_same", "Title"); !errors.Is(err, ErrExists) {
		t.Fatalf("second Create error = %v, want ErrExists", err)
	}
}

func TestCreateRejectsExistingNonDirectoryPath(t *testing.T) {
	const taskID = "tsk_existing_entry"
	const title = "Existing entry"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, path string)
		check func(t *testing.T, path string)
	}{
		{
			name: "file",
			setup: func(t *testing.T, path string) {
				writeFile(t, path, "keep\n")
			},
			check: func(t *testing.T, path string) {
				if data, err := os.ReadFile(path); err != nil || string(data) != "keep\n" {
					t.Fatalf("file changed: %q, %v", data, err)
				}
			},
		},
		{
			name: "symlink",
			setup: func(t *testing.T, path string) {
				target := path + "-target"
				writeFile(t, target, "target\n")
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("symlinks are not supported: %v", err)
				}
			},
			check: func(t *testing.T, path string) {
				if target, err := os.Readlink(path); err != nil || target != path+"-target" {
					t.Fatalf("symlink changed: %q, %v", target, err)
				}
				if data, err := os.ReadFile(path + "-target"); err != nil || string(data) != "target\n" {
					t.Fatalf("symlink target changed: %q, %v", data, err)
				}
			},
		},
		{
			name: "dangling symlink",
			setup: func(t *testing.T, path string) {
				if err := os.Symlink(path+"-missing", path); err != nil {
					t.Skipf("symlinks are not supported: %v", err)
				}
			},
			check: func(t *testing.T, path string) {
				if target, err := os.Readlink(path); err != nil || target != path+"-missing" {
					t.Fatalf("symlink changed: %q, %v", target, err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("dangling symlink target stat = %v, want not exist", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := newTestRepo(t)
			root := t.TempDir()
			path := filepath.Join(root, taskID)
			tc.setup(t, path)
			wt, err := New(root).Create(context.Background(), repo, taskID, title)
			if wt != nil || !errors.Is(err, ErrExists) {
				t.Fatalf("Create = %+v, %v; want ErrExists", wt, err)
			}
			if _, err := os.Lstat(path); err != nil {
				t.Fatalf("Create removed the existing entry: %v", err)
			}
			tc.check(t, path)
			if branchExists(context.Background(), repo, branchName(title, taskID)) {
				t.Fatal("Create made a branch for an existing path")
			}
		})
	}
}

func TestAdoptMissingPath(t *testing.T) {
	repo := newTestRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	m := New(root)
	wt, err := m.Adopt(context.Background(), repo, "tsk_missing")
	if err != nil || wt != nil {
		t.Fatalf("Adopt missing = %+v, %v; want nil, nil", wt, err)
	}
	if Exists(root) {
		t.Fatalf("Adopt created the worktree root %s", root)
	}
}

func TestAdoptReclaimsCreatedWorktreeWithOldestBase(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_adopt_created"
	const title = "Recover this task"
	created, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	base := created.BaseCommit

	// Simulate work done after creation. A newer creation-looking reflog entry
	// must not replace the original base when Adopt chooses the oldest match.
	writeFile(t, filepath.Join(created.Path, "feature.txt"), "feature\n")
	runGit(t, created.Path, "add", ".")
	runGit(t, created.Path, "commit", "-m", "feature")
	tip := trimNL(runGit(t, created.Path, "rev-parse", "HEAD"))
	runGit(t, repo, "update-ref", "-m", "branch: Created from HEAD", "refs/heads/"+created.Branch, tip)
	runGit(t, repo, "config", "color.ui", "always")

	wt, err := m.Adopt(ctx, repo, taskID)
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if wt.Path != created.Path || wt.Branch != created.Branch || wt.RepoRoot != repo {
		t.Fatalf("Adopt identity = %+v, want path/branch/repo from %+v", wt, created)
	}
	if wt.BaseCommit != base || wt.BaseBranch != "main" {
		t.Fatalf("Adopt base = %q/%q, want %q/main", wt.BaseCommit, wt.BaseBranch, base)
	}
	if !Exists(wt.Path) {
		t.Fatalf("Adopt removed the worktree %s", wt.Path)
	}
	if data, err := os.ReadFile(filepath.Join(wt.Path, "feature.txt")); err != nil || string(data) != "feature\n" {
		t.Fatalf("Adopt changed worktree content: %q, %v", data, err)
	}
}

func TestAdoptReclaimsCrashedWorktreeAfterTaskRename(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_adopt_renamed"
	const oldTitle = "Original task title"
	created, err := m.Create(ctx, repo, taskID, oldTitle)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	renamedTitle := "A completely different title"
	if branchName(renamedTitle, taskID) == created.Branch {
		t.Fatal("test rename did not change the title-derived branch")
	}

	// The task title can change while the process is down. Adoption keys off
	// the immutable task-id suffix and returns the branch that actually exists.
	wt, err := m.Adopt(ctx, repo, taskID)
	if err != nil {
		t.Fatalf("Adopt after rename: %v", err)
	}
	if wt.Path != created.Path || wt.Branch != created.Branch || wt.BaseCommit != created.BaseCommit {
		t.Fatalf("Adopt after rename = %+v, want identity from %+v", wt, created)
	}
}

func TestAdoptAcceptsUntitledTaskBranch(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_adopt_bare"
	created, err := m.Create(ctx, repo, taskID, "!!!")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Branch != "task-"+shortID(taskID) {
		t.Fatalf("created branch = %q, want the untitled task branch", created.Branch)
	}
	wt, err := m.Adopt(ctx, repo, taskID)
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if wt.Branch != created.Branch || wt.Path != created.Path {
		t.Fatalf("Adopt = %+v, want %+v", wt, created)
	}
}

func TestAdoptReclaimsWorktreeUnderSymlinkedRoot(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	actualRoot := t.TempDir()
	root := filepath.Join(t.TempDir(), "worktrees")
	if err := os.Symlink(actualRoot, root); err != nil {
		t.Skipf("symlinks are not supported: %v", err)
	}
	m := New(root)
	const taskID = "tsk_adopt_link_root"
	const title = "Symlinked root"
	created, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	wt, err := m.Adopt(ctx, repo, taskID)
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if wt.Path != created.Path || wt.Branch != created.Branch || wt.BaseCommit != created.BaseCommit || wt.RepoRoot != repo {
		t.Fatalf("Adopt = %+v, want metadata from %+v", wt, created)
	}
}

func TestAdoptRefusesWorktreeFromDifferentRepository(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	otherRepo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_adopt_wrong_repo"
	const title = "Wrong repository"
	created, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Keep repo's registration intact, but point the checkout's .git file at a
	// real worktree in another repository that happens to use the same branch.
	otherPath := filepath.Join(t.TempDir(), "other-worktree")
	runGit(t, otherRepo, "worktree", "add", "-b", created.Branch, otherPath, "HEAD")
	otherGitFile, err := os.ReadFile(filepath.Join(otherPath, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	gitFile := filepath.Join(created.Path, ".git")
	if err := os.WriteFile(gitFile, otherGitFile, 0o644); err != nil {
		t.Fatal(err)
	}
	regs, err := listWorktreeRegistrations(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	foundExpected := false
	for _, reg := range regs {
		if sameExistingPath(reg.Path, created.Path) && reg.Branch == "refs/heads/"+created.Branch && !reg.Prunable {
			foundExpected = true
		}
	}
	if !foundExpected {
		t.Fatal("repo no longer has the expected non-prunable registration")
	}

	wt, err := m.Adopt(ctx, repo, taskID)
	if wt != nil || !errors.Is(err, ErrExists) || !strings.Contains(err.Error(), "different git repository") {
		t.Fatalf("Adopt = %+v, %v; want ErrExists for a different git repository", wt, err)
	}
	if after, err := os.ReadFile(gitFile); err != nil || string(after) != string(otherGitFile) {
		t.Fatalf("Adopt changed the checkout's git metadata: %q, %v", after, err)
	}
	if data, err := os.ReadFile(filepath.Join(created.Path, "a.txt")); err != nil || string(data) != "one\n" {
		t.Fatalf("Adopt changed the checkout content: %q, %v", data, err)
	}
}

func TestAdoptFallsBackToMergeBaseWithoutReflog(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_adopt_no_reflog"
	const title = "No reflog"
	created, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	writeFile(t, filepath.Join(created.Path, "feature.txt"), "feature\n")
	runGit(t, created.Path, "add", ".")
	runGit(t, created.Path, "commit", "-m", "feature")

	reflog := trimNL(runGit(t, repo, "rev-parse", "--git-path", "logs/refs/heads/"+created.Branch))
	if !filepath.IsAbs(reflog) {
		reflog = filepath.Join(repo, reflog)
	}
	if err := os.Remove(reflog); err != nil {
		t.Fatalf("remove branch reflog: %v", err)
	}
	wantBase := trimNL(runGit(t, repo, "merge-base", "HEAD", created.Branch))

	wt, err := m.Adopt(ctx, repo, taskID)
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if wt.BaseCommit != wantBase || wt.BaseCommit == trimNL(runGit(t, repo, "rev-parse", created.Branch)) {
		t.Fatalf("Adopt fallback base = %q, want merge base %q rather than branch tip", wt.BaseCommit, wantBase)
	}
	if wt.BaseBranch != "main" || wt.RepoRoot != repo || wt.Branch != created.Branch {
		t.Fatalf("Adopt metadata = %+v", wt)
	}
}

func TestAdoptRefusesUnsafeRegisteredWorktrees(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, repo string, wt *Worktree)
		want   string
	}{
		{
			name: "dirty",
			mutate: func(t *testing.T, _ string, wt *Worktree) {
				writeFile(t, filepath.Join(wt.Path, "keep.txt"), "uncommitted\n")
			},
			want: "dirty",
		},
		{
			name: "wrong branch",
			mutate: func(t *testing.T, _ string, wt *Worktree) {
				runGit(t, wt.Path, "checkout", "-b", "wrong-branch")
			},
			want: "want",
		},
		{
			name: "another task branch",
			mutate: func(t *testing.T, _ string, wt *Worktree) {
				runGit(t, wt.Path, "checkout", "-b", "platform/another-zzzzzz")
			},
			want: "want",
		},
		{
			name: "locked",
			mutate: func(t *testing.T, repo string, wt *Worktree) {
				runGit(t, repo, "worktree", "lock", wt.Path)
			},
			want: "locked",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo := newTestRepo(t)
			m := New(t.TempDir())
			const taskID = "tsk_adopt_unsafe"
			const title = "Unsafe adoption"
			created, err := m.Create(ctx, repo, taskID, title)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			tc.mutate(t, repo, created)
			statusBefore := runGit(t, created.Path, "status", "--porcelain")
			branchBefore := runGit(t, created.Path, "symbolic-ref", "--quiet", "HEAD")

			wt, err := m.Adopt(ctx, repo, taskID)
			if wt != nil || !errors.Is(err, ErrExists) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Adopt = %+v, %v; want ErrExists containing %q", wt, err, tc.want)
			}
			if _, err := os.Lstat(created.Path); err != nil {
				t.Fatalf("Adopt removed the existing path: %v", err)
			}
			if after := runGit(t, created.Path, "status", "--porcelain"); after != statusBefore {
				t.Fatalf("Adopt changed status from %q to %q", statusBefore, after)
			}
			if after := runGit(t, created.Path, "symbolic-ref", "--quiet", "HEAD"); after != branchBefore {
				t.Fatalf("Adopt changed branch from %q to %q", branchBefore, after)
			}
			if tc.name == "dirty" {
				if data, err := os.ReadFile(filepath.Join(created.Path, "keep.txt")); err != nil || string(data) != "uncommitted\n" {
					t.Fatalf("Adopt changed dirty content: %q, %v", data, err)
				}
			}
		})
	}
}

func TestAdoptRefusesPrunableWorktree(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_adopt_prunable"
	const title = "Prunable"
	created, err := m.Create(ctx, repo, taskID, title)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	gitFile := filepath.Join(created.Path, ".git")
	before, err := os.ReadFile(gitFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(gitFile, gitFile+".saved"); err != nil {
		t.Fatal(err)
	}
	regs, err := listWorktreeRegistrations(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	foundPrunable := false
	for _, reg := range regs {
		if samePath(reg.Path, created.Path) && reg.Prunable {
			foundPrunable = true
		}
	}
	if !foundPrunable {
		t.Fatal("git did not report the worktree as prunable")
	}

	wt, err := m.Adopt(ctx, repo, taskID)
	if wt != nil || !errors.Is(err, ErrExists) || !strings.Contains(err.Error(), "prunable") {
		t.Fatalf("Adopt = %+v, %v; want ErrExists for prunable worktree", wt, err)
	}
	if after, err := os.ReadFile(gitFile + ".saved"); err != nil || string(after) != string(before) {
		t.Fatalf("Adopt changed the worktree metadata: %q, %v", after, err)
	}
	if data, err := os.ReadFile(filepath.Join(created.Path, "a.txt")); err != nil || string(data) != "one\n" {
		t.Fatalf("Adopt changed the worktree content: %q, %v", data, err)
	}
}

func TestAdoptRefusesUnregisteredAndNonDirectoryPaths(t *testing.T) {
	repo := newTestRepo(t)
	const taskID = "tsk_adopt_unregistered"
	const title = "Unregistered"
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, path string)
		check func(t *testing.T, path string)
	}{
		{
			name: "directory",
			setup: func(t *testing.T, path string) {
				writeFile(t, filepath.Join(path, "keep.txt"), "directory\n")
			},
			check: func(t *testing.T, path string) {
				if data, err := os.ReadFile(filepath.Join(path, "keep.txt")); err != nil || string(data) != "directory\n" {
					t.Fatalf("directory changed: %q, %v", data, err)
				}
			},
		},
		{
			name: "file",
			setup: func(t *testing.T, path string) {
				writeFile(t, path, "file\n")
			},
			check: func(t *testing.T, path string) {
				if data, err := os.ReadFile(path); err != nil || string(data) != "file\n" {
					t.Fatalf("file changed: %q, %v", data, err)
				}
			},
		},
		{
			name: "symlink",
			setup: func(t *testing.T, path string) {
				target := path + "-target"
				writeFile(t, filepath.Join(target, "keep.txt"), "target\n")
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("symlinks are not supported: %v", err)
				}
			},
			check: func(t *testing.T, path string) {
				target, err := os.Readlink(path)
				if err != nil || target != path+"-target" {
					t.Fatalf("symlink changed: %q, %v", target, err)
				}
				if data, err := os.ReadFile(filepath.Join(target, "keep.txt")); err != nil || string(data) != "target\n" {
					t.Fatalf("symlink target changed: %q, %v", data, err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, taskID)
			tc.setup(t, path)
			wt, err := New(root).Adopt(context.Background(), repo, taskID)
			if wt != nil || !errors.Is(err, ErrExists) {
				t.Fatalf("Adopt = %+v, %v; want ErrExists", wt, err)
			}
			tc.check(t, path)
		})
	}
}

type failingWorktreeAddOptions struct {
	target        string
	waitForCancel bool
	failRemove    bool
	partial       bool
	swapFrom      string
}

func installFailingWorktreeAddGit(t *testing.T, opts failingWorktreeAddOptions) (ready, proceed string) {
	t.Helper()
	requireGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("PATH wrapper requires a POSIX shell")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	ready = filepath.Join(bin, "ready")
	proceed = filepath.Join(bin, "proceed")
	script := `#!/bin/sh
set -eu
if [ "$1" = "-C" ] && [ "$3" = "worktree" ] && [ "$4" = "add" ]; then
    if [ "$PLATFORM_TEST_ADD_PARTIAL" = "1" ]; then
        printf 'partial\n' > "$PLATFORM_TEST_ADD_TARGET/partial.txt"
        echo "worktree add left an unregistered partial" >&2
        exit 1
    fi
    "$PLATFORM_TEST_REAL_GIT" "$@" || exit $?
    if [ -n "$PLATFORM_TEST_SWAP_FROM" ]; then
        mv "$PLATFORM_TEST_ADD_TARGET" "$PLATFORM_TEST_ADD_TARGET.reserved"
        mv "$PLATFORM_TEST_SWAP_FROM" "$PLATFORM_TEST_ADD_TARGET"
    fi
    if [ "$PLATFORM_TEST_WAIT_FOR_CANCEL" = "1" ]; then
        : > "$PLATFORM_TEST_READY"
        while [ ! -f "$PLATFORM_TEST_PROCEED" ]; do
            sleep 0.01
        done
    fi
    echo "worktree add failed on purpose" >&2
    exit 1
fi
if [ "$1" = "-C" ] && [ "$3" = "worktree" ] && [ "$4" = "remove" ] && [ "$PLATFORM_TEST_FAIL_REMOVE" = "1" ]; then
    echo "worktree remove failed on purpose" >&2
    exit 1
fi
exec "$PLATFORM_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PLATFORM_TEST_REAL_GIT", realGit)
	t.Setenv("PLATFORM_TEST_READY", ready)
	t.Setenv("PLATFORM_TEST_PROCEED", proceed)
	t.Setenv("PLATFORM_TEST_ADD_TARGET", opts.target)
	t.Setenv("PLATFORM_TEST_SWAP_FROM", opts.swapFrom)
	t.Setenv("PLATFORM_TEST_WAIT_FOR_CANCEL", "")
	if opts.waitForCancel {
		t.Setenv("PLATFORM_TEST_WAIT_FOR_CANCEL", "1")
	}
	t.Setenv("PLATFORM_TEST_FAIL_REMOVE", "")
	if opts.failRemove {
		t.Setenv("PLATFORM_TEST_FAIL_REMOVE", "1")
	}
	t.Setenv("PLATFORM_TEST_ADD_PARTIAL", "")
	if opts.partial {
		t.Setenv("PLATFORM_TEST_ADD_PARTIAL", "1")
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return ready, proceed
}

func TestCreateFailureCleansCheckoutAfterContextCancellation(t *testing.T) {
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_create_cancel_cleanup"
	const title = "Cancelled creation"
	path := filepath.Join(m.Root, taskID)
	ready, proceed := installFailingWorktreeAddGit(t, failingWorktreeAddOptions{
		target:        path,
		waitForCancel: true,
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	watchDone := make(chan error, 1)
	bound := testWaitBound(t) // t's methods belong to the test goroutine
	go func() {
		deadline := time.Now().Add(bound)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(ready); err == nil {
				cancel()
				watchDone <- os.WriteFile(proceed, nil, 0o644)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		watchDone <- errors.New("git wrapper did not finish worktree add")
	}()

	wt, err := m.Create(ctx, repo, taskID, title)
	watchErr := <-watchDone
	if watchErr != nil {
		t.Fatal(watchErr)
	}
	if ctx.Err() != context.Canceled {
		t.Fatalf("create context error = %v, want context.Canceled", ctx.Err())
	}
	if wt != nil || err == nil || !strings.Contains(err.Error(), "worktree: add") {
		t.Fatalf("Create = %+v, %v; want worktree add failure", wt, err)
	}
	if Exists(path) {
		t.Fatalf("failed Create left checkout behind at %s", path)
	}
	branch := branchName(title, taskID)
	if !branchExists(context.Background(), repo, branch) {
		t.Fatalf("failed Create deleted branch %s", branch)
	}
	regs, err := listWorktreeRegistrations(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, reg := range regs {
		if samePath(reg.Path, path) {
			t.Fatalf("failed Create left a registration for %s", path)
		}
	}
}

func TestCreateFailureRefusesCleanupAfterWorktreeSwap(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	userWorktree, err := m.Create(ctx, repo, "tsk_user_worktree", "User work")
	if err != nil {
		t.Fatalf("Create user worktree: %v", err)
	}
	writeFile(t, filepath.Join(userWorktree.Path, "user.txt"), "do not delete\n")
	regs, err := listWorktreeRegistrations(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	registered := false
	for _, reg := range regs {
		if sameExistingPath(reg.Path, userWorktree.Path) && reg.Branch == "refs/heads/"+userWorktree.Branch && !reg.Prunable {
			registered = true
		}
	}
	if !registered {
		t.Fatal("dirty user worktree is not registered")
	}

	const taskID = "tsk_create_swapped"
	const title = "Swapped target"
	path := filepath.Join(m.Root, taskID)
	t.Cleanup(func() {
		// Put the registered checkout back before temporary-directory cleanup.
		if _, err := os.Lstat(path); err == nil {
			if _, err := os.Lstat(userWorktree.Path); errors.Is(err, os.ErrNotExist) {
				_ = os.Rename(path, userWorktree.Path)
			}
		}
		if _, err := os.Lstat(path + ".reserved"); err == nil {
			_ = os.Rename(path+".reserved", path)
		}
	})
	installFailingWorktreeAddGit(t, failingWorktreeAddOptions{
		target:   path,
		swapFrom: userWorktree.Path,
	})

	wt, err := m.Create(ctx, repo, taskID, title)
	if wt != nil || err == nil {
		t.Fatalf("Create = %+v, %v; want failure", wt, err)
	}
	for _, want := range []string{"worktree: add", "ownership", "refusing cleanup"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Create error %q does not contain %q", err, want)
		}
	}
	if data, err := os.ReadFile(filepath.Join(path, "user.txt")); err != nil || string(data) != "do not delete\n" {
		t.Fatalf("failed Create changed the swapped-in user worktree: %q, %v", data, err)
	}
	if !branchExists(ctx, repo, branchName(title, taskID)) {
		t.Fatal("failed Create deleted the branch")
	}
}

func TestCreateFailureCleansUnregisteredPartial(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_create_partial"
	const title = "Unregistered partial"
	path := filepath.Join(m.Root, taskID)
	branch := branchName(title, taskID)
	// Keep a branch behind so the fallback also proves cleanup never deletes it.
	runGit(t, repo, "branch", branch, "HEAD")
	installFailingWorktreeAddGit(t, failingWorktreeAddOptions{
		target:     path,
		failRemove: true,
		partial:    true,
	})

	wt, err := m.Create(ctx, repo, taskID, title)
	if wt != nil || err == nil {
		t.Fatalf("Create = %+v, %v; want failure", wt, err)
	}
	for _, want := range []string{"worktree: add", "clean up failed add", "worktree remove failed on purpose"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Create error %q does not contain %q", err, want)
		}
	}
	if Exists(path) {
		t.Fatalf("failed Create left an unregistered partial at %s", path)
	}
	if !branchExists(ctx, repo, branch) {
		t.Fatalf("partial cleanup deleted branch %s", branch)
	}
	regs, err := listWorktreeRegistrations(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, reg := range regs {
		if samePath(reg.Path, path) {
			t.Fatalf("partial cleanup left a registration for %s", path)
		}
	}
}

func TestCreateReportsCleanupFailure(t *testing.T) {
	repo := newTestRepo(t)
	m := New(t.TempDir())
	const taskID = "tsk_create_cleanup_error"
	const title = "Cleanup failure"
	path := filepath.Join(m.Root, taskID)
	installFailingWorktreeAddGit(t, failingWorktreeAddOptions{
		target:     path,
		failRemove: true,
	})

	wt, err := m.Create(context.Background(), repo, taskID, title)
	if wt != nil || err == nil {
		t.Fatalf("Create = %+v, %v; want failure", wt, err)
	}
	for _, want := range []string{"worktree: add", "clean up failed add", "worktree remove failed on purpose"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Create error %q does not contain %q", err, want)
		}
	}
	if !Exists(path) {
		t.Fatalf("cleanup failure removed the checkout %s", path)
	}
	if !branchExists(context.Background(), repo, branchName(title, taskID)) {
		t.Fatal("cleanup failure deleted the branch")
	}
	// Let the test clean up its own fixture after proving the joined error.
	t.Setenv("PLATFORM_TEST_FAIL_REMOVE", "")
	if err := m.RemoveForce(context.Background(), repo, path); err != nil {
		t.Fatalf("fixture cleanup: %v", err)
	}
}

func TestMergeRefusesDirtyCheckout(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	wt, err := m.Create(ctx, repo, "tsk_merge_dirty", "Dirty merge")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "a.txt"), "branch\n")
	runGit(t, wt.Path, "commit", "-qam", "branch edit")
	writeFile(t, filepath.Join(repo, "a.txt"), "dirty\n")
	if err := m.Merge(ctx, repo, wt.Branch); !errors.Is(err, ErrDirty) {
		t.Fatalf("Merge dirty error = %v, want ErrDirty", err)
	}
}

func TestMergeSuccessAndValidation(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	wt, err := m.Create(ctx, repo, "tsk_merge_ok", "Merge feature")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "feature.txt"), "feature\n")
	runGit(t, wt.Path, "add", ".")
	runGit(t, wt.Path, "commit", "-m", "feature")

	if err := m.Merge(ctx, repo, "platform/does-not-exist"); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("missing branch error = %v, want ErrBranchMissing", err)
	}
	if err := m.Merge(ctx, repo, "--abort"); !errors.Is(err, ErrBranchMissing) {
		t.Fatalf("an option as branch: %v, want ErrBranchMissing", err)
	}
	if err := m.Merge(ctx, repo, "main"); !errors.Is(err, ErrSameBranch) {
		t.Fatalf("same branch error = %v, want ErrSameBranch", err)
	}
	if err := m.Merge(ctx, repo, wt.Branch); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "feature.txt"))
	if err != nil || string(data) != "feature\n" {
		t.Fatalf("merged file = %q, %v", string(data), err)
	}
}

func TestMergeConflictAbortsCleanly(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	wt, err := m.Create(ctx, repo, "tsk_conflict", "Conflict")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "a.txt"), "branch\n")
	runGit(t, wt.Path, "commit", "-am", "branch change")

	writeFile(t, filepath.Join(repo, "a.txt"), "main\n")
	runGit(t, repo, "commit", "-am", "main change")

	if err := m.Merge(ctx, repo, wt.Branch); !errors.Is(err, ErrConflict) {
		t.Fatalf("Merge conflict error = %v, want ErrConflict", err)
	}
	// The failed merge must be aborted: no merge state and a clean checkout.
	status := runGit(t, repo, "status", "--porcelain")
	if strings.TrimSpace(status) != "" {
		t.Fatalf("checkout is not clean after conflict: %q", status)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "MERGE_HEAD")); err == nil {
		t.Fatal("merge was not aborted")
	}
}

func TestDiffFlagsBinaryUntracked(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	wt, err := m.Create(ctx, repo, "tsk_binary", "Binary")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wt.Path, "blob.bin"), []byte{0x00, 0x01, 0x02}, 0o644); err != nil {
		t.Fatal(err)
	}
	diff, err := m.Diff(ctx, repo, wt.Path, wt.BaseCommit)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if len(diff.Files) != 1 || !diff.Files[0].Binary || diff.Files[0].Status != "untracked" {
		t.Fatalf("files = %+v", diff.Files)
	}
	if strings.Contains(diff.Patch, "blob.bin") {
		t.Fatalf("binary file leaked into patch:\n%s", diff.Patch)
	}
}

func TestRemoveMissingWorktreeClearsRegistration(t *testing.T) {
	for _, locked := range []bool{false, true} {
		name := "unlocked"
		if locked {
			name = "locked"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			repo := newTestRepo(t)
			m := New(t.TempDir())
			wt, err := m.Create(ctx, repo, "tsk_prune_missing", "Prune me")
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if locked {
				runGit(t, repo, "worktree", "lock", "--reason", "test", wt.Path)
			}
			// Remove the directory outside git, then clean up through the manager.
			if err := os.RemoveAll(wt.Path); err != nil {
				t.Fatalf("RemoveAll: %v", err)
			}
			removed, err := m.RemoveWithResult(ctx, repo, wt.Path, false)
			if err != nil || !removed {
				t.Fatalf("Remove on a missing path = %v, %v; want true, nil", removed, err)
			}
			registrations, err := listWorktreeRegistrations(ctx, repo)
			if err != nil {
				t.Fatal(err)
			}
			for _, reg := range registrations {
				if samePath(reg.Path, wt.Path) {
					t.Fatalf("stale registration survived Remove: %+v", registrations)
				}
			}
			// The branch is kept and can be checked out in the base repository.
			runGit(t, repo, "checkout", wt.Branch)
			runGit(t, repo, "checkout", "main")
		})
	}
}

func TestRemoveMissingWorktreeUnderSymlinkedRootClearsRegistration(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	actualRoot := t.TempDir()
	root := filepath.Join(t.TempDir(), "worktrees")
	if err := os.Symlink(actualRoot, root); err != nil {
		t.Skipf("symlinks are not supported: %v", err)
	}
	m := New(root)
	wt, err := m.Create(ctx, repo, "tsk_missing_link_root", "Missing under symlinked root")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := os.RemoveAll(wt.Path); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	removed, err := m.RemoveWithResult(ctx, repo, wt.Path, false)
	if err != nil || !removed {
		t.Fatalf("Remove under symlinked root = %v, %v; want true, nil", removed, err)
	}
	registrations, err := listWorktreeRegistrations(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, reg := range registrations {
		if samePathViaParents(reg.Path, wt.Path) {
			t.Fatalf("stale symlinked-root registration survived Remove: %+v", registrations)
		}
	}
	runGit(t, repo, "checkout", wt.Branch)
	runGit(t, repo, "checkout", "main")
}

func TestRemoveMissingWorktreePreservesMode000Registration(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	other, err := m.Create(ctx, repo, "tsk_other_unreadable", "Other")
	if err != nil {
		t.Fatalf("Create other: %v", err)
	}
	target, err := m.Create(ctx, repo, "tsk_prune_missing", "Prune me")
	if err != nil {
		t.Fatalf("Create target: %v", err)
	}
	if err := os.Chmod(other.Path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(other.Path, 0o755) })
	if err := os.RemoveAll(target.Path); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	removed, err := m.RemoveWithResult(ctx, repo, target.Path, true)
	if err != nil || !removed {
		t.Fatalf("Remove missing target = %v, %v; want true, nil", removed, err)
	}
	// A repo-wide prune would unregister this checkout because git cannot read
	// its .git file. Targeted removal must leave its registration and HEAD alone.
	registrations, err := listWorktreeRegistrations(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	foundOther := false
	for _, reg := range registrations {
		if samePath(reg.Path, target.Path) {
			t.Fatalf("stale target registration survived Remove: %+v", registrations)
		}
		if samePath(reg.Path, other.Path) {
			foundOther = true
		}
	}
	if !foundOther {
		t.Fatalf("mode-000 registration was pruned: %+v", registrations)
	}
	if err := os.Chmod(other.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	if branch := trimNL(runGit(t, other.Path, "rev-parse", "--abbrev-ref", "HEAD")); branch != other.Branch {
		t.Fatalf("other worktree branch = %q, want %q", branch, other.Branch)
	}
	runGit(t, repo, "checkout", target.Branch)
	runGit(t, repo, "checkout", "main")
}

func TestDiffDoesNotFollowUntrackedSymlink(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	m := New(t.TempDir())
	wt, err := m.Create(ctx, repo, "tsk_symlink", "Symlink")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	secret := filepath.Join(t.TempDir(), "outside-secret.txt")
	writeFile(t, secret, "TOP SECRET OUTSIDE THE WORKTREE\n")
	if err := os.Symlink(secret, filepath.Join(wt.Path, "leak.txt")); err != nil {
		t.Skipf("symlinks are not supported: %v", err)
	}

	diff, err := m.Diff(ctx, repo, wt.Path, wt.BaseCommit)
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	var found *model.DiffFile
	for i := range diff.Files {
		if diff.Files[i].Path == "leak.txt" {
			found = &diff.Files[i]
		}
	}
	if found == nil {
		t.Fatalf("symlink was not listed: %+v", diff.Files)
	}
	if !found.Binary || found.Status != "untracked" {
		t.Fatalf("symlink entry = %+v, want untracked/binary", *found)
	}
	if strings.Contains(diff.Patch, "TOP SECRET") || strings.Contains(diff.Patch, "leak.txt") {
		t.Fatalf("symlink target was inlined into the patch:\n%s", diff.Patch)
	}
}

func TestCreateFromStartsAtTheGivenBranch(t *testing.T) {
	repo := newTestRepo(t)
	m := New(t.TempDir())
	ctx := context.Background()
	parent, err := m.Create(ctx, repo, "tsk_parent01", "Parent")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(parent.Path, "b.txt"), "two\n")
	runGit(t, parent.Path, "add", ".")
	runGit(t, parent.Path, "commit", "-m", "parent work")

	child, err := m.CreateFrom(ctx, repo, "tsk_child001", "Child", parent.Branch)
	if err != nil {
		t.Fatal(err)
	}
	if child.BaseBranch != parent.Branch || child.BaseCommit == parent.BaseCommit {
		t.Fatalf("child = %+v, parent = %+v", child, parent)
	}
	if _, err := os.Stat(filepath.Join(child.Path, "b.txt")); err != nil {
		t.Fatalf("the child lacks its parent's commit: %v", err)
	}
	// A checkout an earlier attempt left keeps the given base too.
	adopted, err := m.AdoptOrCreateFrom(ctx, repo, "tsk_child001", "Child", parent.Branch)
	if err != nil || adopted.Path != child.Path || adopted.BaseBranch != parent.Branch || adopted.BaseCommit != child.BaseCommit {
		t.Fatalf("adopted = %+v, %v; want %+v", adopted, err, child)
	}
	// A branch that is gone falls back to the repository's HEAD.
	other, err := m.CreateFrom(ctx, repo, "tsk_other001", "Other", "delta-agent/gone")
	if err != nil {
		t.Fatal(err)
	}
	if other.BaseBranch != "main" {
		t.Fatalf("base = %q, want main", other.BaseBranch)
	}
}

// An agent can swap an untracked file for a link between the check and the
// read: the review then shows nothing of the file it leads to.
func TestReadSameRefusesASwappedFile(t *testing.T) {
	root, outside := t.TempDir(), filepath.Join(t.TempDir(), "secret.txt")
	writeFile(t, outside, "secret\n")
	writeFile(t, filepath.Join(root, "other.txt"), "other\n")
	name := filepath.Join(root, "new.txt")
	writeFile(t, name, "new\n")
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	info, err := dir.Lstat("new.txt")
	if err != nil {
		t.Fatal(err)
	}
	if data, ok := readSame(dir, "new.txt", info); !ok || string(data) != "new\n" {
		t.Fatalf("unchanged = %q, %v", data, ok)
	}
	for _, target := range []string{outside, "other.txt"} {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
		if data, ok := readSame(dir, "new.txt", info); ok {
			t.Errorf("a link to %s was read: %q", target, data)
		}
	}
}
