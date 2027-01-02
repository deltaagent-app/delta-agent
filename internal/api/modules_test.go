package api

import (
	"net/http"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// TestModulesOverHTTP covers the module switches end to end: the
// catalogue and the global list on /api/settings, a project's own switches on
// PATCH /api/projects/{id}, and the effective set the rail reads.
func TestModulesOverHTTP(t *testing.T) {
	srv, _ := testServer(t)

	var settings orchestrator.Settings
	if code := doJSON(t, "GET", srv.URL+"/api/settings", nil, &settings); code != http.StatusOK {
		t.Fatalf("GET settings = %d", code)
	}
	if len(settings.Modules) != len(modules.Catalog()) {
		t.Fatalf("settings carry %d modules, want the catalogue's %d", len(settings.Modules), len(modules.Catalog()))
	}
	// A config without [modules] keeps every module on.
	if got := settings.Editable.ModulesEnabled; got.Source != "file" || !slices.Equal(got.Value, modules.Keys()) {
		t.Fatalf("modules.enabled = %+v, want every module from the file", got)
	}

	settings = orchestrator.Settings{}
	if code := doJSON(t, "PATCH", srv.URL+"/api/settings", map[string]any{
		"modules.enabled": []string{modules.GitReview, modules.Issues},
	}, &settings); code != http.StatusOK {
		t.Fatalf("PATCH modules.enabled = %d", code)
	}
	if got := settings.Editable.ModulesEnabled; got.Source != "override" ||
		!slices.Equal(got.Value, []string{modules.Issues, modules.GitReview}) {
		t.Fatalf("patched modules.enabled = %+v", got)
	}
	if code := doJSON(t, "PATCH", srv.URL+"/api/settings", map[string]any{
		"modules.enabled": []string{"chess"},
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown module = %d, want 400", code)
	}

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Atlas", "path": t.TempDir(),
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	if !slices.Equal(project.EnabledModules, []string{modules.Issues, modules.GitReview}) {
		t.Fatalf("new project's modules = %v, want the global set", project.EnabledModules)
	}

	project = model.Project{}
	if code := doJSON(t, "PATCH", srv.URL+"/api/projects/"+projectIDFromList(t, srv.URL), map[string]any{
		"modules": map[string]bool{modules.Artifacts: true, modules.Issues: false},
	}, &project); code != http.StatusOK {
		t.Fatalf("PATCH project modules = %d", code)
	}
	if !project.Modules[modules.Artifacts] || project.Modules[modules.Issues] ||
		!slices.Equal(project.EnabledModules, []string{modules.Artifacts, modules.GitReview}) {
		t.Fatalf("project after override = modules %v, enabled %v", project.Modules, project.EnabledModules)
	}

	project = model.Project{}
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+projectIDFromList(t, srv.URL), nil, &project); code != http.StatusOK {
		t.Fatalf("GET project = %d", code)
	}
	if !slices.Equal(project.EnabledModules, []string{modules.Artifacts, modules.GitReview}) {
		t.Fatalf("stored project modules = %v", project.EnabledModules)
	}

	if code := doJSON(t, "PATCH", srv.URL+"/api/projects/"+project.ID, map[string]any{
		"modules": map[string]bool{"chess": true},
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown project module = %d, want 400", code)
	}

	// An empty object clears the project's own switches.
	project = model.Project{}
	if code := doJSON(t, "PATCH", srv.URL+"/api/projects/"+projectIDFromList(t, srv.URL), map[string]any{
		"modules": map[string]bool{},
	}, &project); code != http.StatusOK {
		t.Fatalf("clear project modules = %d", code)
	}
	if len(project.Modules) != 0 || !slices.Equal(project.EnabledModules, []string{modules.Issues, modules.GitReview}) {
		t.Fatalf("cleared project = modules %v, enabled %v", project.Modules, project.EnabledModules)
	}
}

func projectIDFromList(t *testing.T, base string) string {
	t.Helper()
	var list struct {
		Projects []model.Project `json:"projects"`
	}
	if code := doJSON(t, "GET", base+"/api/projects", nil, &list); code != http.StatusOK || len(list.Projects) != 1 {
		t.Fatalf("list projects = %d, %d projects", code, len(list.Projects))
	}
	return list.Projects[0].ID
}
