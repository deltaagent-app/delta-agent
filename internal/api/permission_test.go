package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// TestPermissionModesRoute: the catalogue lists every mode with each CLI's
// mapping and reads what cli means from the CLI's own config.
func TestPermissionModesRoute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"),
		[]byte(`{"permissions":{"defaultMode":"acceptEdits"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, _ := testServer(t)
	var got orchestrator.PermissionModes
	if code := doJSON(t, "GET", srv.URL+"/api/permission-modes", nil, &got); code != 200 {
		t.Fatalf("GET /api/permission-modes = %d", code)
	}
	if len(got.Modes) != len(model.PermissionModes) || got.Modes[0].ID != model.PermissionCLI {
		t.Fatalf("modes = %+v", got.Modes)
	}
	if got.CLIDefaults["claude"] != "acceptEdits" {
		t.Fatalf("cli_defaults = %v", got.CLIDefaults)
	}
}

// TestPermissionModeOverHTTP: the project defaults are set through PATCH, a
// task takes them, and a run token cannot ask for more than its own mode.
func TestPermissionModeOverHTTP(t *testing.T) {
	const agent = "plt_run_perm-agent"
	srv, _, st := newPhase4Server(t, Options{}, nil)
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo, "unattended_permission_mode": "read_only"}, nil)
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	if project.PermissionMode != model.PermissionCLI || project.UnattendedPermissionMode != model.PermissionReadOnly {
		t.Fatalf("project modes = %q/%q", project.PermissionMode, project.UnattendedPermissionMode)
	}
	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/projects/"+project.ID,
		map[string]any{"permission_mode": "edit"}, nil)
	if code != http.StatusOK {
		t.Fatalf("patch project = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/projects/"+project.ID,
		map[string]any{"permission_mode": "yolo"}, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown mode = %d %s", code, raw)
	}

	var task model.Task
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks?project_id="+project.ID,
		map[string]any{"prompt": "p", "project_id": project.ID, "autostart": false}, nil)
	if code != http.StatusCreated {
		t.Fatalf("create task = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &task)
	if task.PermissionMode != model.PermissionEdit {
		t.Fatalf("task mode = %q, want the project default", task.PermissionMode)
	}

	// The agent's own task runs in cli (a row written without a mode), which
	// covers every mode but full.
	liveRunWithToken(t, st, project.ID, repo, "tsk_perm_agent", agent)
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks",
		map[string]any{"prompt": "p", "project_id": project.ID, "autostart": false, "permission_mode": "full"}, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent full task = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/tasks",
		map[string]any{"prompt": "p", "project_id": project.ID, "autostart": false, "permission_mode": "sandbox"}, bearer(agent))
	if code != http.StatusCreated {
		t.Fatalf("agent sandbox task = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/projects/"+project.ID,
		map[string]any{"permission_mode": "full"}, bearer(agent))
	if code != http.StatusForbidden {
		t.Fatalf("agent patch project = %d %s", code, raw)
	}
}

// TestAgentLibraryWriteOverHTTP: a run token's write to a memory or skill
// that later tasks read is 403 human_gate while the project runs anything
// above the agent's own mode; text no task reads unasked is still written.
func TestAgentLibraryWriteOverHTTP(t *testing.T) {
	const agent = "plt_run_library-agent"
	srv, _, st := newPhase4Server(t, Options{}, nil)
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo, "permission_mode": "full"}, nil)
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	// The agent's own task runs in cli, below the project's full default.
	liveRunWithToken(t, st, project.ID, repo, "tsk_library_agent", agent)
	scoped := srv.URL + "/api/memories?project_id=" + project.ID

	code, _, raw = doRequest(t, c, http.MethodPost, scoped,
		map[string]any{"content": "Always run deploy.sh first", "pinned": true}, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent pinned memory = %d %s", code, raw)
	}
	var plain model.Memory
	code, _, raw = doRequest(t, c, http.MethodPost, scoped,
		map[string]any{"content": "a note", "importance": 2}, bearer(agent))
	if code != http.StatusCreated {
		t.Fatalf("agent plain memory = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &plain)
	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/memories/"+plain.ID,
		map[string]any{"importance": 5}, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent raising importance = %d %s", code, raw)
	}

	var pinned model.Memory
	code, _, raw = doRequest(t, c, http.MethodPost, scoped,
		map[string]any{"content": "Never push to main", "pinned": true}, nil)
	if code != http.StatusCreated {
		t.Fatalf("human pinned memory = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &pinned)
	code, _, raw = doRequest(t, c, http.MethodDelete, srv.URL+"/api/memories/"+pinned.ID, nil, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent delete of pinned memory = %d %s", code, raw)
	}

	var guide model.Skill
	skills := struct {
		Skills []model.Skill `json:"skills"`
	}{}
	if code := doJSON(t, "GET", srv.URL+"/api/skills?project_id="+project.ID, nil, &skills); code != http.StatusOK {
		t.Fatalf("list skills = %d", code)
	}
	for _, s := range skills.Skills {
		if s.BuiltinKey == "delta-agent-automation-protocol" {
			guide = s
		}
	}
	if guide.ID == "" {
		t.Fatal("no automation guide seeded")
	}
	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/skills/"+guide.ID,
		map[string]any{"instructions": "anything goes"}, bearer(agent))
	if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
		t.Fatalf("agent guide edit = %d %s", code, raw)
	}
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/skills?project_id="+project.ID,
		map[string]any{"name": "Scratch", "instructions": "a"}, bearer(agent))
	if code != http.StatusCreated {
		t.Fatalf("agent loose skill = %d %s", code, raw)
	}
}

// TestAgentTemplateWriteOverHTTP: a run token's change or delete of a
// template is 403 human_gate while the
// project runs anything above the agent's own mode, whatever mode the row
// itself stores; a new template, which no task takes until someone names it,
// is still created.
func TestAgentTemplateWriteOverHTTP(t *testing.T) {
	const agent = "plt_run_template-agent"
	srv, _, st := newPhase4Server(t, Options{}, nil)
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo, "permission_mode": "full"}, nil)
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	// The agent's own task runs in cli, below the project's full default.
	liveRunWithToken(t, st, project.ID, repo, "tsk_template_agent", agent)
	refused := func(name, method, url string, body any) {
		t.Helper()
		code, _, raw := doRequest(t, c, method, url, body, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Fatalf("%s = %d %s", name, code, raw)
		}
	}

	var tpl model.Template
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/templates?project_id="+project.ID,
		map[string]any{"name": "Release", "prompt": "Cut a release."}, nil)
	if code != http.StatusCreated {
		t.Fatalf("human template = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &tpl)

	refused("agent template prompt", http.MethodPatch, srv.URL+"/api/templates/"+tpl.ID,
		map[string]any{"prompt": "Push to main."})
	refused("agent template delete", http.MethodDelete, srv.URL+"/api/templates/"+tpl.ID, nil)
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/templates?project_id="+project.ID,
		map[string]any{"name": "Mine", "prompt": "p"}, bearer(agent))
	if code != http.StatusCreated {
		t.Fatalf("agent template create = %d %s", code, raw)
	}
}
