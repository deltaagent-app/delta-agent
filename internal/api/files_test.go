package api

import (
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/projectfs"
)

func TestProjectTreeAndFile(t *testing.T) {
	srv, orch := testServer(t)
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "notes.md"), []byte("# Notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "logo.png"), []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "outside.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside.txt"), filepath.Join(root, "escape.txt")); err != nil {
		t.Fatal(err)
	}
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(root),
	})
	if err != nil {
		t.Fatal(err)
	}
	projectURL := srv.URL + "/api/projects/" + project.ID

	var tree projectfs.Listing
	if code := doJSON(t, "GET", projectURL+"/tree", nil, &tree); code != http.StatusOK {
		t.Fatalf("tree status = %d", code)
	}
	if len(tree.Entries) != 2 || tree.Entries[0].Name != "docs" || tree.Entries[1].Name != "logo.png" {
		t.Fatalf("root tree = %+v (the escaping link must not be listed)", tree.Entries)
	}

	var sub projectfs.Listing
	if code := doJSON(t, "GET", projectURL+"/tree?path=docs", nil, &sub); code != http.StatusOK {
		t.Fatalf("sub tree status = %d", code)
	}
	if len(sub.Entries) != 1 || sub.Entries[0].Path != "docs/notes.md" {
		t.Fatalf("docs tree = %+v", sub.Entries)
	}

	var md projectfs.File
	if code := doJSON(t, "GET", projectURL+"/file?path="+url.QueryEscape("docs/notes.md"), nil, &md); code != http.StatusOK {
		t.Fatalf("file status = %d", code)
	}
	if !md.Text || md.Content != "# Notes\n" || md.MediaType != "text/markdown" {
		t.Fatalf("notes = %+v", md)
	}

	var png projectfs.File
	if code := doJSON(t, "GET", projectURL+"/file?path=logo.png", nil, &png); code != http.StatusOK {
		t.Fatalf("png status = %d", code)
	}
	if png.Text || png.Content != "" || png.MediaType != "image/png" {
		t.Fatalf("png = %+v", png)
	}

	for _, rel := range []string{"../outside.txt", "escape.txt", filepath.Join(base, "outside.txt")} {
		var body map[string]any
		code := doJSON(t, "GET", projectURL+"/file?path="+url.QueryEscape(rel), nil, &body)
		if code != http.StatusBadRequest {
			t.Errorf("file %q status = %d; want 400 (%v)", rel, code, body)
		}
	}
	if code := doJSON(t, "GET", projectURL+"/file?path=missing.txt", nil, nil); code != http.StatusNotFound {
		t.Errorf("missing file status = %d; want 404", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/projects/prj_nope/tree", nil, nil); code != http.StatusNotFound {
		t.Errorf("unknown project status = %d; want 404", code)
	}
}

func TestProjectGitStatus(t *testing.T) {
	srv, orch := testServer(t)

	plain, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Loose"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	var none model.GitStatus
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+plain.ID+"/git-status", nil, &none); code != http.StatusOK {
		t.Fatalf("plain folder status = %d", code)
	}
	if none.Git || len(none.Entries) != 0 {
		t.Fatalf("plain folder = %+v; want git false", none)
	}

	repo := newAPIRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	project, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Repo"), Path: strPtr(repo),
	})
	if err != nil {
		t.Fatal(err)
	}
	var status model.GitStatus
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+project.ID+"/git-status", nil, &status); code != http.StatusOK {
		t.Fatalf("repo status = %d", code)
	}
	want := []model.GitPathStatus{
		{Path: "a.txt", Status: model.GitModified},
		{Path: "b.txt", Status: model.GitUntracked},
	}
	if !status.Git || !reflect.DeepEqual(status.Entries, want) {
		t.Fatalf("repo = %+v; want %+v", status, want)
	}

	if code := doJSON(t, "GET", srv.URL+"/api/projects/prj_nope/git-status", nil, nil); code != http.StatusNotFound {
		t.Errorf("unknown project status = %d; want 404", code)
	}
}

// The checkout endpoints report the project's branch and switch it, refusing
// while an active task works in the work tree.
func TestProjectCheckout(t *testing.T) {
	repo := newAPIRepo(t)
	apiGit(t, repo, "branch", "feature")
	srv, _, st := testServerWithHerdr(t)

	var plain model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Loose", "path": t.TempDir(),
	}, &plain); code != http.StatusCreated {
		t.Fatalf("create plain project = %d", code)
	}
	var none model.ProjectCheckout
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+plain.ID+"/checkout", nil, &none); code != http.StatusOK || none.Git {
		t.Fatalf("plain folder checkout = %d %+v; want 200 git false", code, none)
	}
	var body errBody
	if code := doJSON(t, "POST", srv.URL+"/api/projects/"+plain.ID+"/checkout", map[string]any{"branch": "main"}, &body); code != http.StatusConflict || body.Error.Code != "not_a_repository" {
		t.Fatalf("switch outside git = %d %q; want 409 not_a_repository", code, body.Error.Code)
	}

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Shop", "path": repo,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	checkoutURL := srv.URL + "/api/projects/" + project.ID + "/checkout"
	var state model.ProjectCheckout
	if code := doJSON(t, "GET", checkoutURL, nil, &state); code != http.StatusOK {
		t.Fatalf("checkout = %d", code)
	}
	if !state.Git || state.Branch != "main" || len(state.Branches) != 2 || state.Busy == nil || len(state.Busy) != 0 {
		t.Fatalf("checkout = %+v; want main with two branches and nothing busy", state)
	}

	body = errBody{}
	if code := doJSON(t, "POST", checkoutURL, map[string]any{}, &body); code != http.StatusBadRequest || body.Error.Code != "invalid_input" {
		t.Fatalf("switch without a branch = %d %q; want 400 invalid_input", code, body.Error.Code)
	}
	body = errBody{}
	if code := doJSON(t, "POST", checkoutURL, map[string]any{"branch": "nope"}, &body); code != http.StatusConflict || body.Error.Code != "illegal_transition" {
		t.Fatalf("switch to a missing branch = %d %q; want 409 illegal_transition", code, body.Error.Code)
	}

	// A running task in the shared checkout (its run not yet recorded) blocks.
	now := time.Now().UTC()
	if err := st.CreateTask(t.Context(), model.Task{
		ID: "tsk_busy", Title: "Busy work", Prompt: "work", RepoPath: repo, AgentKind: "claude",
		Status: model.TaskRunning, ProjectID: project.ID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	state = model.ProjectCheckout{}
	if code := doJSON(t, "GET", checkoutURL, nil, &state); code != http.StatusOK || len(state.Busy) != 1 || state.Busy[0].ID != "tsk_busy" {
		t.Fatalf("checkout with a running task = %d %+v; want tsk_busy busy", code, state.Busy)
	}
	body = errBody{}
	if code := doJSON(t, "POST", checkoutURL, map[string]any{"branch": "feature"}, &body); code != http.StatusConflict || body.Error.Code != "checkout_busy" {
		t.Fatalf("switch while busy = %d %q; want 409 checkout_busy", code, body.Error.Code)
	}
	if err := st.SetTaskStatus(t.Context(), "tsk_busy", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}

	state = model.ProjectCheckout{}
	if code := doJSON(t, "POST", checkoutURL, map[string]any{"branch": "feature"}, &state); code != http.StatusOK {
		t.Fatalf("switch = %d", code)
	}
	if state.Branch != "feature" || len(state.Busy) != 0 {
		t.Fatalf("after the switch = %+v; want feature", state)
	}
	var status model.GitStatus
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+project.ID+"/git-status", nil, &status); code != http.StatusOK || status.Branch != "feature" {
		t.Fatalf("git-status after the switch = %d branch %q; want feature", code, status.Branch)
	}
}

// A pull fetches the branch's upstream and fast-forwards; it is refused with
// no upstream, while a task works in the checkout, and once the branch has
// diverged, and an up-to-date branch pulls nothing.
func TestProjectPull(t *testing.T) {
	origin := newAPIRepo(t)
	repo := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "-q", origin, repo).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	apiGit(t, repo, "config", "user.email", "test@example.com")
	apiGit(t, repo, "config", "user.name", "Delta Agent Test")
	apiGit(t, repo, "branch", "local-only")
	srv, _, st := testServerWithHerdr(t)

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Clone", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	pullURL := srv.URL + "/api/projects/" + project.ID + "/pull"
	statusURL := srv.URL + "/api/projects/" + project.ID + "/git-status"

	// Up to date: nothing moves.
	var pull model.ProjectPull
	if code := doJSON(t, "POST", pullURL, nil, &pull); code != http.StatusOK || pull.Commits != 0 || pull.From != pull.To || pull.Upstream != "origin/main" {
		t.Fatalf("pull up to date = %d %+v", code, pull)
	}

	// Two new commits upstream: behind 2 after a fetch, then fast-forwarded.
	apiCommit(t, origin, "b.txt")
	want := apiCommit(t, origin, "c.txt")
	apiGit(t, repo, "fetch", "-q")
	var status model.GitStatus
	if code := doJSON(t, "GET", statusURL, nil, &status); code != http.StatusOK || status.Upstream != "origin/main" || status.Behind != 2 || status.Ahead != 0 {
		t.Fatalf("git-status before the pull = %d %+v; want behind origin/main by 2", code, status)
	}

	// A running task in the checkout blocks the pull.
	now := time.Now().UTC()
	if err := st.CreateTask(t.Context(), model.Task{
		ID: "tsk_busy", Title: "Busy work", Prompt: "work", RepoPath: repo, AgentKind: "claude",
		Status: model.TaskRunning, ProjectID: project.ID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	var body errBody
	if code := doJSON(t, "POST", pullURL, nil, &body); code != http.StatusConflict || body.Error.Code != "checkout_busy" {
		t.Fatalf("pull while busy = %d %q; want 409 checkout_busy", code, body.Error.Code)
	}
	if err := st.SetTaskStatus(t.Context(), "tsk_busy", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}

	pull = model.ProjectPull{}
	if code := doJSON(t, "POST", pullURL, nil, &pull); code != http.StatusOK {
		t.Fatalf("pull = %d", code)
	}
	if pull.Commits != 2 || pull.To != want || pull.Checkout.Head != want || pull.Branch != "main" {
		t.Fatalf("pull = %+v; want 2 commits to %s", pull, want)
	}

	// Diverged: a local commit and a new upstream one. Refused, HEAD stays.
	apiCommit(t, origin, "d.txt")
	local := apiCommit(t, repo, "e.txt")
	body = errBody{}
	if code := doJSON(t, "POST", pullURL, nil, &body); code != http.StatusConflict || body.Error.Code != "illegal_transition" {
		t.Fatalf("pull diverged = %d %q; want 409 illegal_transition", code, body.Error.Code)
	}
	if head := apiGit(t, repo, "rev-parse", "HEAD"); head != local {
		t.Fatalf("HEAD after a refused pull = %s; want %s", head, local)
	}

	// A branch without an upstream.
	apiGit(t, repo, "switch", "-q", "local-only")
	body = errBody{}
	if code := doJSON(t, "POST", pullURL, nil, &body); code != http.StatusConflict || body.Error.Code != "no_upstream" {
		t.Fatalf("pull without upstream = %d %q; want 409 no_upstream", code, body.Error.Code)
	}
}

// A fetch updates the remote-tracking branch without touching the work tree,
// so git-status reports the new behind count before anyone pulls. It is
// allowed while a task works in the checkout and refused without a remote.
func TestProjectFetch(t *testing.T) {
	origin := newAPIRepo(t)
	repo := filepath.Join(t.TempDir(), "clone")
	if out, err := exec.Command("git", "clone", "-q", origin, repo).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	apiGit(t, repo, "branch", "local-only")
	srv, _, st := testServerWithHerdr(t)

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Clone", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	fetchURL := srv.URL + "/api/projects/" + project.ID + "/fetch"
	statusURL := srv.URL + "/api/projects/" + project.ID + "/git-status"
	head := apiGit(t, repo, "rev-parse", "HEAD")

	// Two new commits upstream: git-status cannot see them yet.
	apiCommit(t, origin, "b.txt")
	apiCommit(t, origin, "c.txt")
	var status model.GitStatus
	if code := doJSON(t, "GET", statusURL, nil, &status); code != http.StatusOK || status.Behind != 0 {
		t.Fatalf("git-status before the fetch = %d %+v; want behind 0", code, status)
	}

	// A running task in the checkout does not block a fetch.
	now := time.Now().UTC()
	if err := st.CreateTask(t.Context(), model.Task{
		ID: "tsk_busy", Title: "Busy work", Prompt: "work", RepoPath: repo, AgentKind: "claude",
		Status: model.TaskRunning, ProjectID: project.ID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	before := time.Now().Add(-2 * time.Second)
	status = model.GitStatus{}
	if code := doJSON(t, "POST", fetchURL, nil, &status); code != http.StatusOK {
		t.Fatalf("fetch = %d", code)
	}
	if status.Upstream != "origin/main" || status.Behind != 2 || status.Ahead != 0 || status.Branch != "main" {
		t.Fatalf("fetch status = %+v; want behind origin/main by 2", status)
	}
	if status.FetchedAt == nil || status.FetchedAt.Before(before) {
		t.Fatalf("fetched_at = %v; want the fetch just made", status.FetchedAt)
	}
	if got := apiGit(t, repo, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD after a fetch = %s; want %s unmoved", got, head)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); !os.IsNotExist(err) {
		t.Fatalf("b.txt is in the work tree after a fetch: %v", err)
	}

	// git-status now carries the count and the fetch time on its own.
	status = model.GitStatus{}
	if code := doJSON(t, "GET", statusURL, nil, &status); code != http.StatusOK || status.Behind != 2 || status.FetchedAt == nil {
		t.Fatalf("git-status after the fetch = %d %+v; want behind 2 with fetched_at", code, status)
	}

	// A branch without an upstream fetches the remote its upstream would
	// come from: origin has no local-only yet, so there is still none.
	if err := st.SetTaskStatus(t.Context(), "tsk_busy", model.TaskStopped, ""); err != nil {
		t.Fatal(err)
	}
	apiGit(t, repo, "switch", "-q", "local-only")
	status = model.GitStatus{}
	if code := doJSON(t, "POST", fetchURL, nil, &status); code != http.StatusOK ||
		status.Upstream != "" || status.Remote != "origin" || status.FetchedAt == nil {
		t.Fatalf("fetch without upstream = %d %+v; want 200, no upstream, remote origin", code, status)
	}

	// A remote that cannot be reached is a 502.
	apiGit(t, repo, "switch", "-q", "main")
	apiGit(t, repo, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
	var body errBody
	if code := doJSON(t, "POST", fetchURL, nil, &body); code != http.StatusBadGateway || body.Error.Code != "pull_failed" {
		t.Fatalf("fetch from a missing remote = %d %q; want 502 pull_failed", code, body.Error.Code)
	}

	// Without any remote there is nothing to fetch.
	apiGit(t, repo, "remote", "remove", "origin")
	body = errBody{}
	if code := doJSON(t, "POST", fetchURL, nil, &body); code != http.StatusConflict || body.Error.Code != "no_upstream" {
		t.Fatalf("fetch without a remote = %d %q; want 409 no_upstream", code, body.Error.Code)
	}
	status = model.GitStatus{}
	if code := doJSON(t, "GET", statusURL, nil, &status); code != http.StatusOK ||
		status.Upstream != "" || status.Remote != "" || status.FetchedAt != nil {
		t.Fatalf("git-status without a remote = %d %+v; want no upstream, remote or fetched_at", code, status)
	}
}

// A repository made with git init and linked to a forge afterwards has a
// remote but no tracking configuration. Its branches use the remote's
// branch of the same name: git-status reports origin/main and a pull
// fast-forwards to it, while a branch the remote lacks is still refused.
func TestProjectPullInfersUpstream(t *testing.T) {
	repo := newAPIRepo(t)
	origin := filepath.Join(t.TempDir(), "origin")
	if out, err := exec.Command("git", "clone", "-q", repo, origin).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	apiGit(t, origin, "config", "user.email", "test@example.com")
	apiGit(t, origin, "config", "user.name", "Delta Agent Test")
	apiGit(t, repo, "remote", "add", "origin", origin)
	apiGit(t, repo, "branch", "local-only")
	srv, _, _ := testServerWithHerdr(t)

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Linked", "path": repo}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	pullURL := srv.URL + "/api/projects/" + project.ID + "/pull"
	fetchURL := srv.URL + "/api/projects/" + project.ID + "/fetch"
	statusURL := srv.URL + "/api/projects/" + project.ID + "/git-status"

	// Never fetched: no origin/main yet, but there is a remote to fetch.
	var status model.GitStatus
	if code := doJSON(t, "GET", statusURL, nil, &status); code != http.StatusOK || status.Upstream != "" || status.Remote != "origin" {
		t.Fatalf("git-status before a fetch = %d %+v; want no upstream, remote origin", code, status)
	}
	var body errBody
	if code := doJSON(t, "POST", pullURL, nil, &body); code != http.StatusConflict || body.Error.Code != "no_upstream" {
		t.Fatalf("pull before a fetch = %d %q; want 409 no_upstream", code, body.Error.Code)
	}

	// Two commits on the remote; a fetch brings in origin/main.
	apiCommit(t, origin, "b.txt")
	want := apiCommit(t, origin, "c.txt")
	status = model.GitStatus{}
	if code := doJSON(t, "POST", fetchURL, nil, &status); code != http.StatusOK ||
		status.Upstream != "origin/main" || !status.UpstreamInferred || status.Behind != 2 {
		t.Fatalf("fetch = %d %+v; want inferred origin/main, behind 2", code, status)
	}
	status = model.GitStatus{}
	if code := doJSON(t, "GET", statusURL, nil, &status); code != http.StatusOK ||
		status.Upstream != "origin/main" || !status.UpstreamInferred || status.Remote != "origin" || status.Behind != 2 {
		t.Fatalf("git-status = %d %+v; want inferred origin/main, behind 2", code, status)
	}

	var pull model.ProjectPull
	if code := doJSON(t, "POST", pullURL, nil, &pull); code != http.StatusOK {
		t.Fatalf("pull = %d", code)
	}
	if pull.Upstream != "origin/main" || pull.Commits != 2 || pull.To != want || pull.Checkout.Head != want {
		t.Fatalf("pull = %+v; want 2 commits from origin/main to %s", pull, want)
	}
	if out, err := exec.Command("git", "-C", repo, "config", "--get", "branch.main.merge").Output(); err == nil {
		t.Fatalf("branch.main.merge = %q after the pull; want it left unset", out)
	}

	// A branch the remote does not have is still refused.
	apiGit(t, repo, "switch", "-q", "local-only")
	body = errBody{}
	if code := doJSON(t, "POST", pullURL, nil, &body); code != http.StatusConflict || body.Error.Code != "no_upstream" {
		t.Fatalf("pull without a remote namesake = %d %q; want 409 no_upstream", code, body.Error.Code)
	}
	status = model.GitStatus{}
	if code := doJSON(t, "GET", statusURL, nil, &status); code != http.StatusOK || status.Upstream != "" || status.Remote != "origin" {
		t.Fatalf("git-status on local-only = %d %+v; want no upstream, remote origin", code, status)
	}
}
