package api

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestTemplatesCRUD(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()

	var created model.Template
	code := doJSON(t, "POST", srv.URL+"/api/templates", map[string]any{
		"name": "Fix tests", "prompt": "run the tests and fix them",
		"repo_path": repo, "agent_kind": "claude", "worktree": false,
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create status = %d (%+v)", code, created)
	}
	if created.ID == "" || created.Name != "Fix tests" || created.Prompt == "" {
		t.Fatalf("created template = %+v", created)
	}

	var list struct {
		Templates []model.Template `json:"templates"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/templates", nil, &list); code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	if len(list.Templates) != 1 || list.Templates[0].ID != created.ID {
		t.Fatalf("list = %+v", list.Templates)
	}

	var patched model.Template
	if code := doJSON(t, "PATCH", srv.URL+"/api/templates/"+created.ID,
		map[string]any{"name": "Renamed", "worktree": true}, &patched); code != http.StatusOK {
		t.Fatalf("patch status = %d (%+v)", code, patched)
	}
	if patched.Name != "Renamed" || !patched.Worktree || patched.Prompt != created.Prompt {
		t.Fatalf("patched = %+v", patched)
	}

	var got model.Template
	if code := doJSON(t, "GET", srv.URL+"/api/templates/"+created.ID, nil, &got); code != http.StatusOK {
		t.Fatalf("get status = %d", code)
	}
	if got.Name != "Renamed" {
		t.Fatalf("got = %+v", got)
	}

	var deleted map[string]any
	if code := doJSON(t, "DELETE", srv.URL+"/api/templates/"+created.ID, nil, &deleted); code != http.StatusOK {
		t.Fatalf("delete status = %d", code)
	}
	if deleted["deleted"] != true {
		t.Fatalf("delete body = %+v", deleted)
	}
	var body errBody
	if code := doJSON(t, "GET", srv.URL+"/api/templates/"+created.ID, nil, &body); code != http.StatusNotFound {
		t.Fatalf("get after delete status = %d", code)
	}

	if code := doJSON(t, "POST", srv.URL+"/api/templates", map[string]any{"prompt": "x"}, &body); code != http.StatusBadRequest {
		t.Fatalf("invalid create status = %d", code)
	}
}

func TestCreateTaskFillsFromTemplate(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()
	var tpl model.Template
	if code := doJSON(t, "POST", srv.URL+"/api/templates", map[string]any{
		"name": "Deploy checklist", "prompt": "walk the deploy checklist",
		"repo_path": repo, "agent_kind": "claude", "worktree": false,
	}, &tpl); code != http.StatusCreated {
		t.Fatalf("template status = %d", code)
	}

	var created model.TaskView
	code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"template_id": tpl.ID, "autostart": false,
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create status = %d (%+v)", code, created)
	}
	if created.Title != tpl.Name || created.Prompt != tpl.Prompt {
		t.Fatalf("template fields not applied: %+v", created.Task)
	}
	if created.RepoPath != repo || created.AgentKind != "claude" || created.Status != model.TaskQueued {
		t.Fatalf("created = %+v", created.Task)
	}

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"template_id": "tpl_missing", "prompt": "x", "repo_path": repo, "agent_kind": "claude",
	}, &body); code != http.StatusBadRequest {
		t.Fatalf("missing template status = %d", code)
	}
}

func TestQueueEndpoint(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()
	var ids []string
	for _, prompt := range []string{"first queued", "second queued"} {
		var created model.TaskView
		if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
			"prompt": prompt, "repo_path": repo, "agent_kind": "claude", "autostart": false,
		}, &created); code != http.StatusCreated {
			t.Fatalf("create status = %d", code)
		}
		ids = append(ids, created.ID)
	}
	var q struct {
		Tasks []model.TaskView `json:"tasks"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/queue", nil, &q); code != http.StatusOK {
		t.Fatalf("queue status = %d", code)
	}
	if len(q.Tasks) != 2 {
		t.Fatalf("queue = %+v", q.Tasks)
	}
	seen := map[string]int{}
	for _, task := range q.Tasks {
		seen[task.ID] = task.QueuePosition
	}
	for _, id := range ids {
		if seen[id] == 0 {
			t.Fatalf("task %s missing queue position: %+v", id, q.Tasks)
		}
	}
	if seen[ids[0]] == seen[ids[1]] {
		t.Fatalf("queue positions collide: %+v", seen)
	}
}

func TestSearchEndpoint(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	ctx := context.Background()
	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"title": "Investigate flaky tests", "prompt": "please look",
		"repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_search", TaskID: created.ID, Attempt: 1, HerdrSession: "test",
		AgentKind: "claude", Status: model.RunEnded,
		StartedAt: time.Now().UTC(), LastActivityAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: "run_search", Role: model.RoleAssistant, Kind: model.KindText,
		Content: "the needle appears in this message", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	var res orchestrator.SearchResult
	if code := doJSON(t, "GET", srv.URL+"/api/search?q=flaky", nil, &res); code != http.StatusOK {
		t.Fatalf("search status = %d", code)
	}
	if len(res.Tasks) != 1 || res.Tasks[0].ID != created.ID {
		t.Fatalf("task hits = %+v", res.Tasks)
	}

	var msgRes orchestrator.SearchResult
	if code := doJSON(t, "GET", srv.URL+"/api/search?q=needle&limit=5", nil, &msgRes); code != http.StatusOK {
		t.Fatalf("message search status = %d", code)
	}
	if len(msgRes.Messages) != 1 {
		t.Fatalf("message hits = %+v", msgRes.Messages)
	}
	m := msgRes.Messages[0]
	if m.TaskID != created.ID || m.RunID != "run_search" || m.MessageID == "" || m.Seq != 1 {
		t.Fatalf("message hit = %+v", m)
	}
	if !strings.Contains(m.Snippet, "needle") {
		t.Fatalf("snippet = %q", m.Snippet)
	}

	var raw map[string]any
	if code := doJSON(t, "GET", srv.URL+"/api/search?q=", nil, &raw); code != http.StatusOK {
		t.Fatalf("blank search status = %d", code)
	}
	for _, key := range []string{"tasks", "messages"} {
		if _, ok := raw[key].([]any); !ok {
			t.Fatalf("%s = %#v, want an array", key, raw[key])
		}
	}
}

func TestFollowupEndpoint(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	repo := t.TempDir()
	var parent model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "parent work", "repo_path": repo, "agent_kind": "claude", "autostart": false,
	}, &parent); code != http.StatusCreated {
		t.Fatalf("parent status = %d", code)
	}

	var child model.TaskView
	code := doJSON(t, "POST", srv.URL+"/api/tasks/"+parent.ID+"/followup",
		map[string]any{"prompt": "child work", "title": "Follow-up"}, &child)
	if code != http.StatusCreated {
		t.Fatalf("followup status = %d (%+v)", code, child)
	}
	if child.ParentID != parent.ID || child.DependsOn != parent.ID {
		t.Fatalf("child links = %+v", child.Task)
	}
	if child.RepoPath != repo || child.AgentKind != "claude" || child.Status != model.TaskQueued {
		t.Fatalf("child = %+v", child.Task)
	}
	if !child.AutoStart {
		t.Fatal("follow-up should autostart (queue until the parent is done)")
	}
	if child.QueuePosition == 0 {
		t.Fatalf("child queue position = 0: %+v", child)
	}

	var gotParent model.TaskView
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+parent.ID, nil, &gotParent); code != http.StatusOK {
		t.Fatalf("parent get status = %d", code)
	}
	if len(gotParent.Children) != 1 || gotParent.Children[0] != child.ID {
		t.Fatalf("children = %v", gotParent.Children)
	}

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+parent.ID+"/followup",
		map[string]any{}, &body); code != http.StatusBadRequest {
		t.Fatalf("empty followup status = %d", code)
	}
}

func requireAPIGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func newAPIRepo(t *testing.T) string {
	t.Helper()
	requireAPIGit(t)
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Delta Agent Test"},
	} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "init"}} {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func waitAPITask(t *testing.T, srvURL, id string, want model.TaskStatus) model.TaskView {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		var view model.TaskView
		if code := doJSON(t, "GET", srvURL+"/api/tasks/"+id, nil, &view); code != http.StatusOK {
			t.Fatalf("get task status = %d", code)
		}
		if view.Status == want {
			return view
		}
		if time.Now().After(deadline) {
			t.Fatalf("task status = %s, want %s", view.Status, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestWorktreeDiffMergeCleanupEndpoints(t *testing.T) {
	repo := newAPIRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	srv, _, _ := testServerWithHerdrConfig(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})

	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "change the file", "repo_path": repo, "agent_kind": "claude",
		"autostart": false, "worktree": true,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d (%+v)", code, created)
	}
	if !created.Worktree {
		t.Fatal("task did not record the worktree intent")
	}
	var started model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &started); code != http.StatusOK {
		t.Fatalf("start status = %d (%+v)", code, started)
	}
	if started.Run == nil || started.Run.WorktreePath == "" {
		t.Fatalf("started run = %+v", started.Run)
	}
	wt := started.Run.WorktreePath
	if !strings.HasPrefix(started.Run.Branch, "change-the-file-") || started.Run.BaseBranch != "main" {
		t.Fatalf("run worktree metadata = %+v", started.Run)
	}
	waitAPITask(t, srv.URL, created.ID, model.TaskReview)

	var diff model.DiffResult
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/diff", nil, &diff); code != http.StatusOK {
		t.Fatalf("diff status = %d", code)
	}
	if diff.WorktreePath != wt || diff.Branch != started.Run.Branch || diff.BaseCommit == "" {
		t.Fatalf("diff = %+v", diff)
	}
	if diff.Files == nil {
		t.Fatal("diff files must be an array")
	}

	var merge orchestrator.MergeResult
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/merge", nil, &merge); code != http.StatusOK {
		t.Fatalf("merge status = %d (%+v)", code, merge)
	}
	if !merge.Merged || merge.Branch != started.Run.Branch || merge.BaseBranch != "main" {
		t.Fatalf("merge = %+v", merge)
	}

	// Modify the worktree, then make sure cleanup refuses to lose the change.
	if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var diff2 model.DiffResult
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/diff", nil, &diff2); code != http.StatusOK {
		t.Fatalf("diff2 status = %d", code)
	}
	found := false
	for _, f := range diff2.Files {
		if f.Path == "a.txt" && f.Status == "modified" && f.Additions == 1 && f.Deletions == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("modified file missing from diff: %+v", diff2.Files)
	}
	if !strings.Contains(diff2.Patch, "-one") || !strings.Contains(diff2.Patch, "+two") {
		t.Fatalf("patch missing the change:\n%s", diff2.Patch)
	}

	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/cleanup", nil, &body); code != http.StatusConflict {
		t.Fatalf("cleanup with a live run = %d, want 409", code)
	}
	if body.Error.Code != "illegal_transition" {
		t.Fatalf("live cleanup code = %q, want illegal_transition", body.Error.Code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/stop", nil, &started); code != http.StatusOK {
		t.Fatalf("stop status = %d", code)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/cleanup", nil, &body); code != http.StatusConflict {
		t.Fatalf("dirty cleanup = %d, want 409", code)
	}
	if body.Error.Code != "worktree_dirty" {
		t.Fatalf("dirty cleanup code = %q, want worktree_dirty", body.Error.Code)
	}

	var cleaned orchestrator.CleanupResult
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/cleanup",
		map[string]any{"force": true}, &cleaned); code != http.StatusOK {
		t.Fatalf("forced cleanup status = %d (%+v)", code, cleaned)
	}
	if !cleaned.Removed {
		t.Fatalf("cleanup = %+v", cleaned)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/diff", nil, &body); code != http.StatusNotFound {
		t.Fatalf("diff after cleanup = %d, want 404", code)
	}
}

func TestDiffBeforeAnyRunIs404(t *testing.T) {
	srv, _, _ := testServerWithHerdr(t)
	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "no run yet", "repo_path": t.TempDir(), "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	// A task without a run has nothing to compare, worktree or not.
	var body errBody
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/diff", nil, &body); code != http.StatusNotFound {
		t.Fatalf("diff without a run = %d, want 404", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/tsk_missing/diff", nil, &body); code != http.StatusNotFound {
		t.Fatalf("missing task diff status = %d, want 404", code)
	}
	// Without a worktree branch there is no pull request to open.
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/pr", map[string]any{"title": "x"}, &body); code != http.StatusConflict {
		t.Fatalf("pr without a branch = %d, want 409", code)
	}
	if body.Error.Code != "no_branch" {
		t.Fatalf("pr without a branch code = %q, want no_branch", body.Error.Code)
	}
	body = errBody{}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/pr", nil, &body); code != http.StatusConflict ||
		body.Error.Code != "no_branch" {
		t.Fatalf("pr target without a branch = %d %q, want 409 no_branch", code, body.Error.Code)
	}
	body = errBody{}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/tsk_missing/pr", nil, &body); code != http.StatusNotFound {
		t.Fatalf("pr target of a missing task = %d, want 404", code)
	}
	// The provider check comes before
	// anything else.
	body = errBody{}
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/pr",
		map[string]any{"title": "x", "provider": "unknown-forge"}, &body); code != http.StatusBadRequest ||
		body.Error.Code != "invalid_input" {
		t.Fatalf("pr with provider unknown-forge = %d %q, want 400 invalid_input", code, body.Error.Code)
	}
}

// A task in the shared checkout gets a snapshot diff; a folder outside git
// gets a clear not_a_repository refusal.
func TestSharedCheckoutDiffEndpoint(t *testing.T) {
	repo := newAPIRepo(t)
	srv, _, _ := testServerWithHerdr(t)
	start := func(dir string) model.TaskView {
		t.Helper()
		var created model.TaskView
		if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
			"prompt": "edit the shared checkout", "repo_path": dir, "agent_kind": "claude", "autostart": false,
		}, &created); code != http.StatusCreated {
			t.Fatalf("create status = %d", code)
		}
		var started model.TaskView
		if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &started); code != http.StatusOK {
			t.Fatalf("start status = %d (%+v)", code, started)
		}
		return started
	}

	shared := start(repo)
	if shared.Run == nil || shared.Run.BaseTree == "" || shared.Run.WorktreePath != "" {
		t.Fatalf("shared run = %+v", shared.Run)
	}
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var diff model.DiffResult
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+shared.ID+"/diff", nil, &diff); code != http.StatusOK {
		t.Fatalf("diff status = %d", code)
	}
	if diff.Mode != model.DiffModeSnapshot || diff.BaseTree != shared.Run.BaseTree || diff.BaseAt == nil ||
		!diff.Attributed || len(diff.Files) != 1 || diff.Files[0].Path != "new.txt" || diff.Files[0].Status != "added" {
		t.Fatalf("diff = %+v", diff)
	}

	plain := start(t.TempDir())
	if plain.Status == model.TaskFailed {
		t.Fatalf("a folder outside git failed the start: %+v", plain)
	}
	var body errBody
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+plain.ID+"/diff", nil, &body); code != http.StatusConflict {
		t.Fatalf("diff outside git = %d, want 409", code)
	}
	if body.Error.Code != "not_a_repository" {
		t.Fatalf("diff outside git code = %q, want not_a_repository", body.Error.Code)
	}
}

func TestQueueFullReturns409(t *testing.T) {
	srv, fake, _ := testServerWithHerdrConfig(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 1
	})
	// An agent blocked on a dialog is needs_input: active, so it holds the
	// only slot.
	first := startBlockedOn(t, srv, fake, newFakeDialog("Do you want to proceed?", "Yes", "No"))
	repo := first.RepoPath
	var second model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "wait for a slot", "repo_path": repo, "agent_kind": "claude", "autostart": false,
	}, &second); code != http.StatusCreated {
		t.Fatalf("second create status = %d", code)
	}
	var body errBody
	code := doJSON(t, "POST", srv.URL+"/api/tasks/"+second.ID+"/start", nil, &body)
	if code != http.StatusConflict {
		t.Fatalf("second start status = %d, want 409", code)
	}
	if body.Error.Code != "queue_full" {
		t.Fatalf("error code = %q, want queue_full", body.Error.Code)
	}

	// Answering the dialog settles the turn. A task waiting for review keeps
	// its live run but frees its slot, so the second start now succeeds.
	if code, _, eb := postAnswer(t, srv, first.ID, map[string]any{
		"dialog_id": fakeDialogID(t, fake), "option": 0,
	}); code != http.StatusOK {
		t.Fatalf("answer status = %d (%+v)", code, eb)
	}
	waitAPITask(t, srv.URL, first.ID, model.TaskReview)
	var started model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+second.ID+"/start", nil, &started); code != http.StatusOK {
		t.Fatalf("second start with the first in review = %d, want 200", code)
	}
}
