package api

import (
	"net/http"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestFieldOnlyPatchRefreshesUpdatedAt pins the metadata contract for the
// editable rows: a PATCH that names one field must still move updated_at,
// even though the orchestrator loaded the row with its previous timestamp and
// the stores trust a caller-supplied value.
func TestFieldOnlyPatchRefreshesUpdatedAt(t *testing.T) {
	srv, _ := testServer(t)
	dir := t.TempDir()

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Atlas", "path": dir,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d (%+v)", code, project)
	}

	var template model.Template
	if code := doJSON(t, "POST", srv.URL+"/api/templates", map[string]any{
		"name": "Fix tests", "prompt": "run the tests and fix them",
		"repo_path": dir, "agent_kind": "claude", "worktree": false,
	}, &template); code != http.StatusCreated {
		t.Fatalf("create template = %d (%+v)", code, template)
	}

	var memory model.Memory
	if code := doJSON(t, "POST", srv.URL+"/api/memories", map[string]any{
		"content": "Always run the race detector", "importance": 4,
	}, &memory); code != http.StatusCreated {
		t.Fatalf("create memory = %d (%+v)", code, memory)
	}

	var skill model.Skill
	if code := doJSONProject(t, "POST", srv.URL+"/api/skills", project.ID, map[string]any{
		"name": "Deploy checklist", "instructions": "run the checks",
	}, &skill); code != http.StatusCreated {
		t.Fatalf("create skill = %d (%+v)", code, skill)
	}

	var rubric model.Rubric
	if code := doJSON(t, "POST", srv.URL+"/api/rubrics", map[string]any{
		"name": "Release ready", "criteria": []string{"Tests pass"},
	}, &rubric); code != http.StatusCreated {
		t.Fatalf("create rubric = %d (%+v)", code, rubric)
	}

	var check model.Check
	if code := doJSONProject(t, "POST", srv.URL+"/api/checks", project.ID, map[string]any{
		"name": "verify", "command": "true", "timeout_seconds": 30,
	}, &check); code != http.StatusCreated {
		t.Fatalf("create check = %d (%+v)", code, check)
	}

	rows := []struct {
		name   string
		url    string
		body   map[string]any
		before time.Time
	}{
		{"template", srv.URL + "/api/templates/" + template.ID,
			map[string]any{"name": "Renamed"}, template.UpdatedAt},
		{"memory", srv.URL + "/api/memories/" + memory.ID,
			map[string]any{"content": "Edited memory"}, memory.UpdatedAt},
		{"skill", srv.URL + "/api/skills/" + skill.ID,
			map[string]any{"instructions": "run the checks twice"}, skill.UpdatedAt},
		{"rubric", srv.URL + "/api/rubrics/" + rubric.ID,
			map[string]any{"description": "Edited description"}, rubric.UpdatedAt},
		{"check", srv.URL + "/api/checks/" + check.ID,
			map[string]any{"timeout_seconds": 45}, check.UpdatedAt},
		{"project", srv.URL + "/api/projects/" + project.ID,
			map[string]any{"description": "Edited project"}, project.UpdatedAt},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			time.Sleep(5 * time.Millisecond)
			var patched struct {
				UpdatedAt time.Time `json:"updated_at"`
			}
			if code := doJSON(t, "PATCH", row.url, row.body, &patched); code != http.StatusOK {
				t.Fatalf("patch = %d", code)
			}
			if !patched.UpdatedAt.After(row.before) {
				t.Fatalf("updated_at = %v, want after %v", patched.UpdatedAt, row.before)
			}
		})
	}
}
