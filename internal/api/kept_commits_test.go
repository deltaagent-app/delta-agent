package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// keptCommitTask files a done task whose agent amended the last commit of its
// branch and committed on another: both commits are kept. It returns the
// branch's commit and the two.
func keptCommitTask(t *testing.T, st *store.Store, projectID, repo, taskID string) (tip, amended, other string) {
	t.Helper()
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
	commit := func(name, text string, args ...string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", name)
		git(append([]string{"commit", "-qm", text}, args...)...)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	commit("a.txt", "first")
	git("checkout", "-q", "-b", "feature")
	tip = commit("b.txt", "one")
	amended = commit("b.txt", "two", "--amend")
	git("checkout", "-q", "-b", "elsewhere", tip)
	other = commit("c.txt", "three")
	git("branch", "-q", "-f", "feature", tip)
	git("checkout", "-q", "main")
	git("branch", "-q", "-D", "elsewhere")
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, ProjectID: projectID, Title: "Amend a commit", Prompt: "p", RepoPath: repo, AgentKind: "claude", Status: model.TaskDone, Worktree: true,
	}); err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: "run_" + taskID, TaskID: taskID, Attempt: 1, HerdrSession: "test", AgentKind: "claude", Status: model.RunEnded,
		WorktreePath: filepath.Join(repo, "gone"), Branch: "feature", BaseBranch: "main",
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{amended, other} {
		git("update-ref", "refs/delta-agent/kept/"+taskID+"/"+c[:12], c)
		if err := st.AppendEvent(ctx, model.TimelineEvent{
			TaskID: taskID, RunID: run.ID, Type: "commits.aside", Payload: map[string]any{"commit": c, "branch": "feature", "reason": "rewritten"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return tip, amended, other
}

// The routes list, compare and settle; a choice on a branch that moved says so
// with a code of its own.
func TestKeptCommitRoutes(t *testing.T) {
	srv, _, st := newPhase4Server(t, Options{}, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	repo := t.TempDir()
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	tip, amended, other := keptCommitTask(t, st, project.ID, repo, "tsk_kept")
	base := srv.URL + "/api/tasks/tsk_kept"
	var list struct {
		Branch, Tip string
		Commits     []struct {
			Commit    string
			Waiting   bool
			LoseCount int `json:"lose_count"`
		}
	}
	var task model.TaskView
	read := func(want int, kept bool) {
		t.Helper()
		if code := doJSON(t, http.MethodGet, base+"/kept-commits", nil, &list); code != http.StatusOK || list.Branch != "feature" || len(list.Commits) != want {
			t.Fatalf("list = %d %+v", code, list)
		}
		if code := doJSON(t, http.MethodGet, base, nil, &task); code != http.StatusOK || task.KeptCommits != kept {
			t.Fatalf("task = %d, kept_commits %v", code, task.KeptCommits)
		}
	}
	read(2, true)
	if list.Tip != tip || list.Commits[0].Waiting {
		t.Errorf("list = %+v", list)
	}
	var diff model.DiffResult
	if code := doJSON(t, http.MethodGet, base+"/kept-commits/"+amended+"/diff?tip="+tip, nil, &diff); code != http.StatusOK || diff.Mode != "commits" || !strings.Contains(diff.Patch, "+two") {
		t.Errorf("diff = %d %+v", code, diff)
	}
	refused := func(commit string, body map[string]any, status int, want string) {
		t.Helper()
		code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, base+"/kept-commits/"+commit, body, nil)
		if code != status || decodeErr(t, raw).Error.Code != want {
			t.Errorf("%v = %d %s, want %d %s", body, code, raw, status, want)
		}
	}
	use := map[string]any{"action": "use", "branch": "feature", "tip": tip}
	refused(amended, map[string]any{"action": "use", "branch": "feature", "tip": other}, http.StatusConflict, "kept_commit_changed")
	refused(amended, map[string]any{"action": "merge", "branch": "feature", "tip": tip}, http.StatusBadRequest, "invalid_input")
	if code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, base+"/kept-commits/"+amended, use, nil); code != http.StatusOK || json.Unmarshal(raw, &task) != nil || !task.KeptCommits {
		t.Fatalf("use = %d %s", code, raw)
	}
	read(1, true)
	if list.Tip != amended {
		t.Errorf("the branch is on %s, want %s", list.Tip, amended)
	}
	refused(other, use, http.StatusConflict, "kept_commit_changed")
	if code := doJSON(t, http.MethodPost, base+"/kept-commits/"+other, map[string]any{"action": "drop", "branch": "feature", "tip": amended}, nil); code != http.StatusOK {
		t.Errorf("drop = %d", code)
	}
	read(0, false)
}
