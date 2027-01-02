//go:build unix

package runner

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The runner lists, compares and settles a kept commit of a task whose Git
// folder is gone, and its refusals keep their meaning for the server.
func TestGitKept(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(text string) {
		if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte(text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q", "-b", "feature")
	write("one")
	git("add", ".")
	git("commit", "-qm", "one")
	one := git("rev-parse", "HEAD")
	write("two")
	git("commit", "-qa", "--amend", "-m", "two")
	two := git("rev-parse", "HEAD")
	git("update-ref", "refs/delta-agent/kept/tsk_1/"+two[:12], two)
	git("reset", "-q", "--hard", one)

	r := testRunner(t)
	if err := r.guard.Created(repo); err != nil { // as the task's start did
		t.Fatal(err)
	}
	ask := func(do string, c gitguard.KeptChoice) (out runnerapi.GitKeptResponse) {
		t.Helper()
		body, _ := json.Marshal(runnerapi.GitKeptRequest{Do: do, KeptChoice: c})
		rec := httptest.NewRecorder()
		r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, runnerapi.PathGitKept, bytes.NewReader(body)))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", do, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	c := gitguard.KeptChoice{
		KeptQuery: gitguard.KeptQuery{Key: "tsk_1", Dir: repo, Repo: repo, Branch: "feature"},
		Commit:    two, OnBranch: "feature", Tip: one, Use: true,
	}
	if got := ask(runnerapi.GitKeptList, c); got.Kept == nil || len(got.Kept.Commits) != 1 || got.Kept.Commits[0].Commit != two || got.Kept.Tip != one {
		t.Fatalf("list = %+v", got.Kept)
	}
	if got := ask(runnerapi.GitKeptDiff, c); got.Diff == nil || !strings.Contains(got.Diff.Patch, "+two") || got.Diff.BaseCommit != one || got.Diff.WorktreePath != "" {
		t.Fatalf("diff = %+v", got.Diff)
	}
	stale := c
	stale.Tip = two
	for _, do := range []string{runnerapi.GitKeptDiff, runnerapi.GitKeptSettle} {
		if status, code := call(t, r, runnerapi.PathGitKept, runnerapi.GitKeptRequest{Do: do, KeptChoice: stale}); status != http.StatusConflict || code != "kept_moved" {
			t.Errorf("%s of a branch that moved = %d %s", do, status, code)
		}
	}
	if status, _ := call(t, r, runnerapi.PathGitKept, runnerapi.GitKeptRequest{Do: "merge", KeptChoice: c}); status != http.StatusBadRequest {
		t.Errorf("an unknown operation = %d", status)
	}
	ask(runnerapi.GitKeptSettle, c)
	if got := git("rev-parse", "feature"); got != two {
		t.Errorf("feature = %s, want %s", got, two)
	}
	if got := git("status", "--short"); got != "M a.txt" {
		t.Errorf("the files changed: %q", got)
	}
}
