//go:build unix

package api

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// GET /api/setup reports every built-in agent and the guard's own auth state;
// the clone routes are the human's, and POST /api/projects/clone checks its
// input before anything runs.
func TestSetupAndClone(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient

	// Only a fake claude is on PATH, so no real CLI is asked anything.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\necho '2.1.340 (Claude Code)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/setup", nil, bearer(human))
	if code != http.StatusOK {
		t.Fatalf("GET /api/setup = %d %s", code, raw)
	}
	var status orchestrator.SetupStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Agents) != 4 || status.Access.Auth != "token" || status.Runtime.Backend == "" {
		t.Fatalf("setup = %s", raw)
	}
	for _, a := range status.Agents {
		if a.Kind == "claude" && (!a.Installed || a.Version != "2.1.340") {
			t.Errorf("claude = %+v", a)
		}
		if a.Kind == "codex" && (a.Installed || a.Install == nil) {
			t.Errorf("codex = %+v", a)
		}
		if a.SignIn.Detail != "" && a.SignIn.DetailMsg == nil {
			t.Errorf("%s sign-in detail %q has no message", a.Kind, a.SignIn.Detail)
		}
		if a.VersionNote != "" && a.VersionNoteMsg == nil {
			t.Errorf("%s version note %q has no message", a.Kind, a.VersionNote)
		}
	}
	if status.Runtime.Reason == "" || status.Runtime.ReasonMsg == nil {
		t.Errorf("runtime reason %q has message %v", status.Runtime.Reason, status.Runtime.ReasonMsg)
	}

	repo := t.TempDir()
	var project model.Project
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)

	body := map[string]any{"runs_in": "host", "url": "https://github.com/owner/repo.git", "parent": t.TempDir()}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/clone", body, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent clone = %d %s, want 403 human_gate", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/setup", nil, bearer(agent))
	if code != http.StatusOK {
		t.Fatalf("agent GET /api/setup = %d %s", code, raw)
	}

	for _, path := range []string{"/api/projects/clone/options", "/api/projects/clone/jobs/cln_x"} {
		code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+path, nil, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Fatalf("agent GET %s = %d %s, want 403 human_gate", path, code, raw)
		}
	}

	parent := t.TempDir()
	bad := map[string]any{"runs_in": "host", "url": "ext::sh -c id", "parent": parent}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/clone", bad, bearer(human))
	if code != http.StatusBadRequest {
		t.Fatalf("clone of a transport helper = %d %s, want 400", code, raw)
	}
	badBranch := map[string]any{"runs_in": "host", "url": "https://github.com/owner/repo.git", "parent": parent, "branch": "-x"}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/clone", badBranch, bearer(human))
	if code != http.StatusBadRequest {
		t.Fatalf("clone of an option as branch = %d %s, want 400", code, raw)
	}
	if entries, _ := os.ReadDir(parent); len(entries) != 0 {
		t.Fatalf("refused clones left folders: %v", entries)
	}

	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/projects/clone/options?url="+
		"https%3A%2F%2Fgithub.com%2Fowner%2Frepo.git", nil, bearer(human))
	if code != http.StatusOK {
		t.Fatalf("GET clone options = %d %s", code, raw)
	}
	var options orchestrator.CloneOptions
	if err := json.Unmarshal(raw, &options); err != nil || options.Root == "" || options.Credentials == nil {
		t.Fatalf("clone options = %s (%v)", raw, err)
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		code, _, raw = doRequest(t, c, method, srv.URL+"/api/projects/clone/jobs/cln_nope", nil, bearer(human))
		if code != http.StatusNotFound {
			t.Fatalf("%s of an unknown clone = %d %s, want 404", method, code, raw)
		}
	}
}

// POST /api/projects/sample writes a fresh practice repository into the data
// directory for each call, commits it and creates its project; it is the
// human's, and a refused project leaves no folder behind.
func TestCreateSampleProject(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	data := t.TempDir()
	srv, _, st := newPhase4Server(t, Options{Token: human}, func(cfg *config.Config) {
		cfg.Storage.DataDir = data
	})
	c := http.DefaultClient
	samples := filepath.Join(data, "samples")

	var first model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/sample", map[string]any{"runs_in": "host"}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("POST /api/projects/sample = %d %s", code, raw)
	}
	if err := json.Unmarshal(raw, &first); err != nil {
		t.Fatal(err)
	}
	if first.Path != filepath.Join(samples, "sample-shop") || first.Name != "sample-shop" ||
		!first.Sample || !first.Git || first.PermissionMode != model.PermissionCLI {
		t.Fatalf("sample project = %+v", first)
	}
	if _, err := os.Stat(filepath.Join(first.Path, "shop", "cart.py")); err != nil {
		t.Fatalf("the sample's files were not written: %v", err)
	}
	out, err := exec.Command("git", "-C", first.Path, "status", "--porcelain").CombinedOutput()
	if err != nil || len(out) != 0 {
		t.Fatalf("the sample is not a clean checkout: %v %s", err, out)
	}

	var second model.Project
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/sample",
		map[string]any{"runs_in": "host", "permission_mode": "edit"}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("second sample = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &second)
	if second.Path != filepath.Join(samples, "sample-shop-2") || second.PermissionMode != model.PermissionEdit {
		t.Fatalf("second sample = %+v", second)
	}

	// The list marks samples; a project of one's own is not one.
	own := t.TempDir()
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Own", "path": own}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	var listed []model.Project
	code, _, raw = doRequest(t, c, http.MethodGet, srv.URL+"/api/projects", nil, bearer(human))
	if code != http.StatusOK {
		t.Fatalf("GET /api/projects = %d %s", code, raw)
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		var wrapped struct {
			Projects []model.Project `json:"projects"`
		}
		if err := json.Unmarshal(raw, &wrapped); err != nil {
			t.Fatal(err)
		}
		listed = wrapped.Projects
	}
	marked := map[string]bool{}
	for _, p := range listed {
		marked[p.Name] = p.Sample
	}
	if !marked["sample-shop"] || !marked["sample-shop-2"] || marked["Own"] {
		t.Fatalf("sample flags = %v", marked)
	}

	liveRunWithToken(t, st, first.ID, first.Path, "tsk_agent", agent)
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/sample", nil, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent sample = %d %s, want 403 human_gate", code, raw)
	}

	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/sample",
		map[string]any{"runs_in": "host", "permission_mode": "everything"}, bearer(human))
	if code != http.StatusBadRequest {
		t.Fatalf("sample with a bad mode = %d %s, want 400", code, raw)
	}
	if _, err := os.Stat(filepath.Join(samples, "sample-shop-3")); !os.IsNotExist(err) {
		t.Fatalf("a refused sample left its folder: %v", err)
	}
}

// DELETE /api/projects/{id}/sample takes an archived sample with its folder;
// it is the human's, and it never deletes a project of one's own.
func TestDeleteSampleProject(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	data := t.TempDir()
	srv, _, st := newPhase4Server(t, Options{Token: human}, func(cfg *config.Config) {
		cfg.Storage.DataDir = data
	})
	c := http.DefaultClient

	var sample model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects/sample", map[string]any{"runs_in": "host"}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("POST /api/projects/sample = %d %s", code, raw)
	}
	if err := json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	own := t.TempDir()
	var mine model.Project
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Own", "path": own, "archived": true}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &mine)
	del := func(id, token string) (int, []byte) {
		t.Helper()
		code, _, raw := doRequest(t, c, http.MethodDelete, srv.URL+"/api/projects/"+id+"/sample", nil, bearer(token))
		return code, raw
	}

	liveRunWithToken(t, st, mine.ID, own, "tsk_agent", agent)
	if code, raw := del(sample.ID, agent); code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent delete = %d %s, want 403 human_gate", code, raw)
	}
	if code, raw := del(sample.ID, human); code != http.StatusConflict {
		t.Fatalf("delete before archiving = %d %s, want 409", code, raw)
	}
	if code, raw := del(mine.ID, human); code != http.StatusConflict {
		t.Fatalf("delete of an own project = %d %s, want 409", code, raw)
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatalf("an own project's folder was touched: %v", err)
	}

	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/projects/"+sample.ID,
		map[string]any{"archived": true}, bearer(human))
	if code != http.StatusOK {
		t.Fatalf("archive = %d %s", code, raw)
	}
	code, raw = del(sample.ID, human)
	if code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, raw)
	}
	var result orchestrator.DeleteSampleResult
	if err := json.Unmarshal(raw, &result); err != nil || !result.Deleted || result.ID != sample.ID {
		t.Fatalf("delete result = %s, %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(data, "samples")); !os.IsNotExist(err) {
		t.Fatalf("the samples folder is still there: %v", err)
	}
	if code, raw := del(sample.ID, human); code != http.StatusNotFound {
		t.Fatalf("second delete = %d %s, want 404", code, raw)
	}
}
