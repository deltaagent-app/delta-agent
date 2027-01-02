package api

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/worktree"
)

func apiGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func apiCommit(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	apiGit(t, dir, "add", ".")
	apiGit(t, dir, "commit", "-q", "-m", name)
	return apiGit(t, dir, "rev-parse", "HEAD")
}

// A shared-checkout task on a feature branch reports its branch, shows on the
// branches page and merges into main without switching the checkout. The
// branch endpoints merge and clean up other branches of the project.
func TestBranchEndpoints(t *testing.T) {
	repo := newAPIRepo(t)
	apiGit(t, repo, "checkout", "-q", "-b", "spike")
	spike := apiCommit(t, repo, "spike.txt")
	apiGit(t, repo, "checkout", "-q", "main")
	apiGit(t, repo, "checkout", "-q", "-b", "feature")
	srv, _, _ := testServerWithHerdr(t)

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Shop", "path": repo,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	var created model.TaskView
	if code := doJSONProject(t, "POST", srv.URL+"/api/tasks", project.ID, map[string]any{
		"prompt": "change the file", "repo_path": repo, "agent_kind": "claude", "autostart": false,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create task = %d", code)
	}
	var body errBody
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/branch", nil, &body); code != http.StatusConflict || body.Error.Code != "no_branch" {
		t.Fatalf("branch before start = %d %q, want 409 no_branch", code, body.Error.Code)
	}
	var started model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &started); code != http.StatusOK {
		t.Fatalf("start = %d", code)
	}
	if started.Run == nil || started.Run.CheckoutBranch != "feature" {
		t.Fatalf("run = %+v, want checkout_branch feature", started.Run)
	}
	waitAPITask(t, srv.URL, created.ID, model.TaskReview)
	head := apiCommit(t, repo, "feature.txt")

	var tb model.TaskBranch
	if code := doJSON(t, "GET", srv.URL+"/api/tasks/"+created.ID+"/branch", nil, &tb); code != http.StatusOK {
		t.Fatalf("task branch = %d", code)
	}
	if tb.Isolated || tb.Base != "main" || tb.Branch.Name != "feature" || tb.Branch.Ahead != 1 || tb.Branch.Merged || tb.BaseCheckout != nil {
		t.Fatalf("task branch = %+v (main is checked out nowhere: no base_checkout)", tb)
	}

	var report model.BranchReport
	if code := doJSONProject(t, "GET", srv.URL+"/api/branches", project.ID, nil, &report); code != http.StatusOK {
		t.Fatalf("branches = %d", code)
	}
	if len(report.Repos) != 1 || report.Repos[0].Base != "main" || report.Repos[0].Path == "" || report.Repos[0].BaseCheckout != nil {
		t.Fatalf("report = %+v (main is checked out nowhere: no base_checkout)", report)
	}
	var onFeature model.BranchReport
	if code := doJSONProject(t, "GET", srv.URL+"/api/branches?base=feature", project.ID, nil, &onFeature); code != http.StatusOK {
		t.Fatalf("branches?base=feature = %d", code)
	}
	if len(onFeature.Repos) != 1 || onFeature.Repos[0].Base != "feature" {
		t.Fatalf("report (base feature) = %+v", onFeature)
	}
	if bc := onFeature.Repos[0].BaseCheckout; bc == nil || !bc.Main || bc.Path != onFeature.Repos[0].Path {
		t.Fatalf("base_checkout (base feature) = %+v, want the main checkout", bc)
	}
	names := map[string]model.GitBranch{}
	for _, b := range report.Repos[0].Branches {
		names[b.Name] = b
	}
	if b, ok := names["feature"]; !ok || len(b.Tasks) != 1 || b.Tasks[0].ID != created.ID {
		t.Fatalf("feature = %+v (branches %+v)", b, report.Repos[0].Branches)
	}
	if b, ok := names["spike"]; !ok || b.Merged || b.Ahead != 1 || len(b.Tasks) != 0 {
		t.Fatalf("spike = %+v", b)
	}
	if _, ok := names["main"]; ok {
		t.Fatal("the base branch is listed")
	}
	if code := doJSON(t, "GET", srv.URL+"/api/branches", nil, &body); code == http.StatusOK {
		t.Fatal("branches without a project succeeded")
	}

	var merge orchestrator.MergeResult
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/merge", map[string]any{"base": "main"}, &merge); code != http.StatusOK {
		t.Fatalf("merge = %d", code)
	}
	if merge.Method != "ref" || merge.Branch != "feature" || merge.BaseBranch != "main" || merge.Commit == "" {
		t.Fatalf("merge = %+v", merge)
	}
	apiGit(t, repo, "merge-base", "--is-ancestor", head, "main")
	if got := apiGit(t, repo, "symbolic-ref", "--short", "HEAD"); got != "feature" {
		t.Fatalf("checkout moved to %q", got)
	}

	// Deleting the unmerged spike needs force; the response names the head.
	repoPath := report.Repos[0].Path
	cleanup := map[string]any{"repo": repoPath, "branch": "spike", "delete_branch": true}
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/cleanup", project.ID, cleanup, &body); code != http.StatusConflict || body.Error.Code != "branch_unmerged" {
		t.Fatalf("unforced delete = %d %q, want 409 branch_unmerged", code, body.Error.Code)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/cleanup", project.ID, map[string]any{
		"repo": repoPath, "branch": "feature", "delete_branch": true, "force": true,
	}, &body); code != http.StatusConflict {
		t.Fatalf("deleting a live task's branch = %d, want 409", code)
	}

	// Merge spike from the branches page, then delete it without force.
	var spikeMerge orchestrator.MergeResult
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/merge", project.ID, map[string]any{
		"repo": repoPath, "branch": "spike",
	}, &spikeMerge); code != http.StatusOK {
		t.Fatalf("branch merge = %d", code)
	}
	if spikeMerge.Method != "ref" || spikeMerge.BaseBranch != "main" {
		t.Fatalf("branch merge = %+v", spikeMerge)
	}
	var cleaned orchestrator.BranchCleanupResult
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/cleanup", project.ID, cleanup, &cleaned); code != http.StatusOK {
		t.Fatalf("cleanup = %d", code)
	}
	if !cleaned.BranchDeleted || cleaned.DeletedHead != spike || cleaned.WorktreeRemoved {
		t.Fatalf("cleanup = %+v", cleaned)
	}

	// The checked-out feature branch cannot be deleted once its task stops.
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/stop", nil, &started); code != http.StatusOK {
		t.Fatalf("stop = %d", code)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/cleanup", project.ID, map[string]any{
		"repo": repoPath, "branch": "feature", "delete_branch": true,
	}, &body); code != http.StatusConflict || body.Error.Code != "branch_checked_out" {
		t.Fatalf("deleting the checked-out branch = %d %q, want 409 branch_checked_out", code, body.Error.Code)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/merge", project.ID, map[string]any{
		"repo": t.TempDir(), "branch": "feature",
	}, &body); code == http.StatusOK {
		t.Fatal("merge in a folder outside the project succeeded")
	}
	q := url.Values{"repo": {repoPath}, "branch": {"feature"}}
	var target struct {
		Remote      string `json:"remote"`
		RemoteError string `json:"remote_error"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/branches/pr?"+q.Encode(), project.ID, nil, &target); code != http.StatusOK {
		t.Fatalf("pr target = %d", code)
	}
	if target.Remote != "" || target.RemoteError == "" {
		t.Fatalf("pr target without a remote = %+v, want a remote error", target)
	}
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/pr", project.ID, map[string]any{
		"repo": repoPath, "branch": "feature",
	}, &body); code != http.StatusConflict || body.Error.Code != "no_remote" {
		t.Fatalf("pr without a remote = %d %q, want 409 no_remote", code, body.Error.Code)
	}
}

// The bulk cleanup deletes the merged branches it is given, reports the rest
// with a reason, and needs at least one item.
func TestCleanupMergedBranchesEndpoint(t *testing.T) {
	repo := newAPIRepo(t)
	apiGit(t, repo, "branch", "old")
	apiGit(t, repo, "checkout", "-q", "-b", "spike")
	apiCommit(t, repo, "spike.txt")
	apiGit(t, repo, "checkout", "-q", "main")
	srv, _, _ := testServerWithHerdr(t)

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Shop", "path": repo,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	var report model.BranchReport
	if code := doJSONProject(t, "GET", srv.URL+"/api/branches", project.ID, nil, &report); code != http.StatusOK || len(report.Repos) != 1 {
		t.Fatalf("branches = %d %+v", code, report)
	}
	repoPath := report.Repos[0].Path

	var res orchestrator.BranchCleanupMergedResult
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/cleanup-merged", project.ID, map[string]any{
		"items": []map[string]any{{"repo": repoPath, "branch": "old"}, {"repo": repoPath, "branch": "spike"}},
	}, &res); code != http.StatusOK {
		t.Fatalf("cleanup-merged = %d", code)
	}
	if res.Cleaned != 1 || res.Skipped != 1 || len(res.Items) != 2 {
		t.Fatalf("cleanup-merged = %+v", res)
	}
	if old := res.Items[0]; !old.Cleaned || !old.BranchDeleted || old.DeletedHead == "" || old.Reason != "" {
		t.Fatalf("old = %+v, want deleted", old)
	}
	if spike := res.Items[1]; spike.Cleaned || spike.BranchDeleted || !strings.Contains(spike.Reason, "not on main") {
		t.Fatalf("spike = %+v, want skipped as unmerged", spike)
	}
	if got := apiGit(t, repo, "branch", "--list", "old"); got != "" {
		t.Fatalf("old still listed: %q", got)
	}
	if got := apiGit(t, repo, "branch", "--list", "spike"); got == "" {
		t.Fatal("unmerged spike was deleted")
	}

	var body errBody
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/cleanup-merged", project.ID, map[string]any{
		"items": []any{},
	}, &body); code != http.StatusBadRequest || body.Error.Code != "invalid_input" {
		t.Fatalf("cleanup-merged without items = %d %q, want 400 invalid_input", code, body.Error.Code)
	}
}

func TestBranchForgeTargetAndMissingConnection(t *testing.T) {
	repo := newAPIRepo(t)
	apiGit(t, repo, "branch", "feature")
	apiGit(t, repo, "remote", "add", "origin", "https://ci:private@forgejo.example/team/shop.git")
	srv, _, _ := testServerWithHerdr(t)
	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]string{"runs_in": "host", "name": "Shop", "path": repo}, &project); code != 201 {
		t.Fatal(code)
	}
	var target worktree.PullRequestTarget
	q := url.Values{"repo": {repo}, "branch": {"feature"}}
	if code := doJSONProject(t, "GET", srv.URL+"/api/branches/pr?"+q.Encode(), project.ID, nil, &target); code != 200 || target.Detected != "gitea" || target.TargetURL != "https://forgejo.example/team/shop.git" || target.RemoteURL != target.TargetURL {
		t.Fatalf("target %d %+v", code, target)
	}
	if target.PushURL != target.RemoteURL || target.PushID == "" {
		t.Fatal("expected a redacted and pinned push address")
	}
	var body errBody
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/pr", project.ID, map[string]string{"repo": repo, "branch": "feature"}, &body); code != 409 || body.Error.Code != "forge_connection" {
		t.Fatalf("open %d %v", code, body)
	}
	// The forge identity still matches the preview, but Git now pushes to disk.
	apiGit(t, repo, "remote", "set-url", "--push", "origin", t.TempDir())
	in := map[string]any{"repo": repo, "branch": "feature", "expected": target.RequestDestination}
	if code := doJSONProject(t, "POST", srv.URL+"/api/branches/pr", project.ID, in, &body); code != 409 || body.Error.Code != "illegal_transition" {
		t.Fatalf("changed push URL: %d %v", code, body)
	}
}
