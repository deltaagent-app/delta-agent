//go:build unix

package runner

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/projectfs"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// repoWithBranch is a repository on main with a branch "feature" one commit
// ahead.
func repoWithBranch(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	git(t, dir, "config", "user.email", "test@example.com")
	git(t, dir, "config", "user.name", "Runner Test")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "init")
	git(t, dir, "checkout", "-q", "-b", "feature")
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "feature")
	git(t, dir, "checkout", "-q", "main")
	return dir
}

// A merge into a checkout that holds a live task's folder is refused, with
// nothing merged; one task with several folders there counts once.
func TestMergeRefusedForABusyCheckout(t *testing.T) {
	r := testRunner(t)
	repo := repoWithBranch(t)
	before := git(t, repo, "rev-parse", "main")
	status, code := call(t, r, runnerapi.PathGitMerge, runnerapi.MergeRequest{
		Repo: repo, Branch: "feature", Base: "main",
		Busy: []runnerapi.LiveDir{{Task: "tsk_a", Dir: repo}, {Task: "tsk_a", Dir: filepath.Join(repo, "sub")}},
	})
	if status != http.StatusConflict || code != runnerapi.CodeBusy {
		t.Fatalf("busy merge: status %d code %q", status, code)
	}
	if git(t, repo, "rev-parse", "main") != before {
		t.Fatal("main moved after a refused merge")
	}
	err := busyGuard([]runnerapi.LiveDir{{Task: "tsk_a", Dir: repo}, {Task: "tsk_a", Dir: filepath.Join(repo, "sub")}})(
		worktree.Checkout{Path: repo, Branch: "main", Main: true})
	if err == nil || err.Error() != "repository has 1 live task(s); stop them before merging into main" {
		t.Fatalf("guard = %v", err)
	}
	// A live task elsewhere does not hold it back.
	status, code = call(t, r, runnerapi.PathGitMerge, runnerapi.MergeRequest{
		Repo: repo, Branch: "feature", Base: "main",
		Busy: []runnerapi.LiveDir{{Task: "tsk_b", Dir: t.TempDir()}},
	})
	if status != http.StatusOK {
		t.Fatalf("merge: status %d code %q", status, code)
	}
}

// A branch the repository no longer has is told apart from a repository
// that could not be read.
func TestBranchStatusCodes(t *testing.T) {
	r := testRunner(t)
	repo := repoWithBranch(t)
	if status, code := call(t, r, runnerapi.PathGitBranchStatus, runnerapi.BranchStatusRequest{Repo: repo, Branch: "gone", Base: "main"}); status != http.StatusConflict || code != runnerapi.CodeBranchGone {
		t.Fatalf("gone branch: status %d code %q", status, code)
	}
	if status, code := call(t, r, runnerapi.PathGitBranchStatus, runnerapi.BranchStatusRequest{Repo: t.TempDir(), Branch: "feature"}); status != http.StatusConflict || code != runnerapi.CodeNotRepository {
		t.Fatalf("not a repository: status %d code %q", status, code)
	}
	if status, code := call(t, r, runnerapi.PathGitBranchStatus, runnerapi.BranchStatusRequest{Repo: "relative", Branch: "feature"}); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
		t.Fatalf("relative repo: status %d code %q", status, code)
	}
}

// The files pane's reads stay inside the project's checkout.
func TestFSStaysInItsRoot(t *testing.T) {
	r := testRunner(t)
	base := t.TempDir()
	root := filepath.Join(base, "work")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "secret"), []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "secret"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"../secret": "path_invalid", "link": "path_outside", "nope": "path_missing"} {
		status, code := call(t, r, runnerapi.PathFSRead, runnerapi.FSRequest{Root: root, Path: path})
		if status == http.StatusOK || code != want {
			t.Fatalf("read %q: status %d code %q, want %s", path, status, code, want)
		}
	}
	if status, code := call(t, r, runnerapi.PathFSList, runnerapi.FSRequest{Root: root, Path: "../"}); status == http.StatusOK || code != "path_invalid" {
		t.Fatalf("list ..: status %d code %q", status, code)
	}
}

// Each refusal code unwraps to the error it stands for, and reads as it.
func TestRefusalCodesRoundTrip(t *testing.T) {
	for _, sentinel := range []error{worktree.ErrConflict, worktree.ErrDirty, worktree.ErrGHAuth, worktree.ErrSignInNoAnswer, projectfs.ErrOutside} {
		local := errors.Join(sentinel, errors.New("detail"))
		code := runnerapi.CodeFor(local)
		if code == "" {
			t.Fatalf("no code for %v", sentinel)
		}
		remote := &runnerapi.Error{Code: code, Message: local.Error()}
		if !errors.Is(remote, sentinel) || remote.Error() != local.Error() || strings.HasPrefix(remote.Error(), "runner:") {
			t.Fatalf("%s: is=%v error=%q", code, errors.Is(remote, sentinel), remote.Error())
		}
	}
}

func TestCheckRunValidation(t *testing.T) {
	r := testRunner(t)
	for _, req := range []runnerapi.CheckRunRequest{
		{Dir: "relative", Command: "true", TimeoutMS: 1000},
		{Dir: t.TempDir(), Command: " ", TimeoutMS: 1000},
		{Dir: t.TempDir(), Command: "true", TimeoutMS: 0},
	} {
		if status, code := call(t, r, runnerapi.PathCheckRun, req); status != http.StatusBadRequest || code != runnerapi.CodeInvalid {
			t.Fatalf("%+v: status %d code %q", req, status, code)
		}
	}
	if status, code := call(t, r, runnerapi.PathCheckRun, runnerapi.CheckRunRequest{Dir: t.TempDir(), Command: "true", TimeoutMS: 5000}); status != http.StatusOK {
		t.Fatalf("check: status %d code %q", status, code)
	}
}
