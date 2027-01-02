package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/userauth"
)

func TestProjectCRUDAndScopedLists(t *testing.T) {
	srv, orch := testServer(t)
	dir := t.TempDir()

	var created model.Project
	code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Atlas", "path": dir,
	}, &created)
	if code != http.StatusCreated {
		t.Fatalf("create project status = %d", code)
	}
	if created.ID == "" || created.Path != filepath.Clean(dir) {
		t.Fatalf("created project = %+v", created)
	}
	if !created.CleanupClaudeScratchpads {
		t.Fatal("scratchpad cleanup should default to enabled")
	}
	cleanup := false
	var updated model.Project
	if code := doJSON(t, "PATCH", srv.URL+"/api/projects/"+created.ID, map[string]any{
		"cleanup_claude_scratchpads": cleanup,
	}, &updated); code != http.StatusOK {
		t.Fatalf("update project status = %d", code)
	}
	if updated.CleanupClaudeScratchpads {
		t.Fatal("project opt-out was not persisted")
	}

	var list struct {
		Projects []model.Project `json:"projects"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/projects", nil, &list); code != 200 {
		t.Fatalf("list status = %d", code)
	}
	if len(list.Projects) != 1 || list.Projects[0].ID != created.ID {
		t.Fatalf("projects = %+v", list.Projects)
	}

	// A task created under the project header inherits its working directory.
	var task model.Task
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"project_id": created.ID, "prompt": "do the thing", "autostart": false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task status = %d", code)
	}
	if task.RepoPath != created.Path {
		t.Fatalf("task repo = %q, want %q", task.RepoPath, created.Path)
	}

	// The task list is scoped by the query parameter.
	var scoped struct {
		Tasks []model.Task `json:"tasks"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks?project_id="+created.ID, nil, &scoped); code != 200 {
		t.Fatalf("scoped list status = %d", code)
	}
	if len(scoped.Tasks) != 1 || scoped.Tasks[0].ID != task.ID {
		t.Fatalf("scoped tasks = %+v", scoped.Tasks)
	}
	var all struct {
		Tasks []model.Task `json:"tasks"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/tasks", nil, &all); code != 200 {
		t.Fatalf("unscoped list status = %d", code)
	}
	if len(all.Tasks) != 1 {
		t.Fatalf("unscoped tasks = %d, want 1", len(all.Tasks))
	}

	// A second project sees none of it.
	other, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Pulse"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	var otherTasks struct {
		Tasks []model.Task `json:"tasks"`
	}
	doJSON(t, "GET", srv.URL+"/api/tasks?project_id="+other.ID, nil, &otherTasks)
	if len(otherTasks.Tasks) != 0 {
		t.Fatalf("other project tasks = %d, want 0", len(otherTasks.Tasks))
	}
}

// A new folder over HTTP, by the same rule as POST /api/projects itself: an
// admin only, for a thread's actions too.
func TestCreateProjectInANewFolder(t *testing.T) {
	srv, _ := testServer(t)
	path := filepath.Join(t.TempDir(), "atlas")
	body := map[string]any{"runs_in": "host", "name": "Atlas", "path": path, "new_folder": true}
	var created model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", body, &created); code != http.StatusCreated || created.Path != path {
		t.Fatalf("create = %d %+v", code, created)
	}
	if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
		t.Fatal(err)
	}
	if code := doJSON(t, "POST", srv.URL+"/api/projects", body, nil); code != http.StatusConflict {
		t.Fatalf("the same folder again = %d", code)
	}
	if code := doJSON(t, "PATCH", srv.URL+"/api/projects/"+created.ID, map[string]any{"new_folder": true}, nil); code != http.StatusBadRequest {
		t.Fatalf("on an existing project = %d", code)
	}

	person := func(role string, limited bool) caller {
		return caller{accounts: true, user: &model.User{ID: "usr_1", Role: role, AllProjects: !limited}}
	}
	for name, c := range map[string]struct {
		c    caller
		want bool
	}{
		"operator token":     {caller{operator: true, accounts: true}, true},
		"no accounts":        {caller{}, true},
		"admin":              {person(userauth.RoleAdmin, false), true},
		"operator":           {person(userauth.RoleOperator, false), false},
		"limited operator":   {person(userauth.RoleOperator, true), false},
		"viewer":             {person(userauth.RoleViewer, false), false},
		"an agent's run":     {caller{task: true, project: "prj_1"}, false},
		"an unknown run":     {caller{task: true}, false},
		"a role to be added": {person("auditor", false), false},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/threads", nil)
		if got := sourceReader(r.WithContext(withCaller(r.Context(), c.c))).CreatesProjects; got != c.want {
			t.Errorf("%s may create projects: %v", name, got)
		}
	}
}

func TestFSBrowseListsDirectoriesOnly(t *testing.T) {
	srv, _ := testServer(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "beta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	var listing fsListing
	if code := doJSON(t, "GET", srv.URL+"/api/fs?path="+root, nil, &listing); code != 200 {
		t.Fatalf("fs status = %d", code)
	}
	if !listing.Git {
		t.Fatal("expected the folder to be reported as a git repository")
	}
	names := make([]string, 0, len(listing.Entries))
	for _, entry := range listing.Entries {
		names = append(names, entry.Name)
	}
	// Visible folders first, alphabetical; hidden folders last; files excluded.
	want := []string{"alpha", "beta", ".git"}
	if len(names) != len(want) {
		t.Fatalf("entries = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("entries = %v, want %v", names, want)
		}
	}

	if code := doJSON(t, "GET", srv.URL+"/api/fs?path="+filepath.Join(root, "note.txt"), nil, nil); code != http.StatusBadRequest {
		t.Fatalf("file path status = %d, want 400", code)
	}
}

func TestProjectImportEndpoint(t *testing.T) {
	srv, orch := testServer(t)
	source, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Atlas"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	target, err := orch.CreateProject(t.Context(), orchestrator.ProjectInput{RunsIn: "host",
		Name: strPtr("Pulse"), Path: strPtr(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	skill, err := orch.CreateSkill(t.Context(), source.ID, orchestrator.SkillInput{
		Name: strPtr("Auth audit"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var importable struct {
		Projects []orchestrator.ImportableProject `json:"projects"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+target.ID+"/importable", nil, &importable); code != 200 {
		t.Fatalf("importable status = %d", code)
	}
	if len(importable.Projects) != 1 || !slices.ContainsFunc(importable.Projects[0].Skills, func(s model.Skill) bool { return s.ID == skill.ID }) {
		t.Fatalf("importable = %+v", importable.Projects)
	}

	var result orchestrator.ImportResult
	if code := doJSON(t, "POST", srv.URL+"/api/projects/"+target.ID+"/import", map[string]any{
		"skill_ids": []string{skill.ID}, "profile_ids": []string{"prf_old"},
	}, &result); code != http.StatusCreated {
		t.Fatalf("import status = %d", code)
	}
	if len(result.Skills) != 1 || result.Skills[0].ProjectID != target.ID || len(result.Skipped) != 1 {
		t.Fatalf("import result = %+v", result)
	}
}

func TestNewProjectShipsBuiltinSkills(t *testing.T) {
	srv, _ := testServer(t)

	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Atlas", "path": t.TempDir(),
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project status = %d", code)
	}
	if project.Stats == nil || project.Stats.Skills < 5 {
		t.Fatalf("created project stats = %+v, want at least 5 skills", project.Stats)
	}

	req, err := http.NewRequest("GET", srv.URL+"/api/skills", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(projectHeader, project.ID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("skills status = %d", resp.StatusCode)
	}
	var body struct {
		Skills []model.Skill `json:"skills"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Skills) < 10 {
		t.Fatalf("seeded skills = %d, want at least 10: %+v", len(body.Skills), body.Skills)
	}
	keys := make(map[string]bool)
	for _, skill := range body.Skills {
		if skill.BuiltinKey != "" {
			keys[skill.BuiltinKey] = true
			if skill.BuiltinVersion == 0 {
				t.Errorf("%s has no builtin_version", skill.BuiltinKey)
			}
		}
	}
	for _, key := range []string{
		"delta-agent-task-protocol", "delta-agent-workspace-protocol",
		"delta-agent-knowledge-protocol", "delta-agent-learnings-protocol",
		"delta-agent-automation-protocol", "artifact-html", "artifact-doc",
		"artifact-slides", "artifact-design", "artifact-whiteboard",
		"artifact-image",
	} {
		if !keys[key] {
			t.Errorf("missing builtin skill %s", key)
		}
	}
}

func strPtr(v string) *string { return &v }

func TestProjectCostPolicyEndpoints(t *testing.T) {
	srv, _ := testServer(t)
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]string{"runs_in": "host",
		"name": "Budgeted", "path": t.TempDir(),
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	endpoint := srv.URL + "/api/projects/" + project.ID + "/cost-policy"
	var initial model.ProjectCostStatus
	if code := doJSON(t, http.MethodGet, endpoint, nil, &initial); code != http.StatusOK ||
		initial.ProjectID != project.ID || initial.Revision != 1 || initial.MonthlyLimitCents != nil ||
		initial.AllowedAgentKinds != nil || initial.AllowedClaudeAccounts != nil {
		t.Fatalf("default policy = %d %+v", code, initial)
	}
	limit := int64(1825)
	policy := struct {
		model.ProjectCostPolicy
		Revision int64 `json:"revision"`
	}{
		ProjectCostPolicy: model.ProjectCostPolicy{
			MonthlyLimitCents: &limit, AllowedAgentKinds: []string{"claude"}, AllowedClaudeAccounts: []string{},
			ExtraUsage: []model.UsagePlan{{Kind: "opencode"}},
		},
		Revision: initial.Revision,
	}
	if code := doJSON(t, http.MethodPut, endpoint, policy.ProjectCostPolicy, nil); code != http.StatusBadRequest {
		t.Fatalf("set policy without revision = %d", code)
	}
	if code := doJSON(t, http.MethodPut, endpoint, policy, nil); code != http.StatusNoContent {
		t.Fatalf("set policy = %d", code)
	}
	var saved model.ProjectCostStatus
	if code := doJSON(t, http.MethodGet, endpoint, nil, &saved); code != http.StatusOK ||
		saved.Revision != initial.Revision+1 || saved.MonthlyLimitCents == nil || *saved.MonthlyLimitCents != limit ||
		len(saved.AllowedAgentKinds) != 1 || saved.AllowedAgentKinds[0] != "claude" ||
		saved.AllowedClaudeAccounts == nil || len(saved.AllowedClaudeAccounts) != 0 ||
		len(saved.ExtraUsage) != 1 || saved.ExtraUsage[0].Kind != "opencode" {
		t.Fatalf("saved policy = %d %+v", code, saved)
	}

	// One editor pauses new work while another still holds the old form.
	paused := policy
	paused.Revision = saved.Revision
	zero := int64(0)
	paused.MonthlyLimitCents = &zero
	if code := doJSON(t, http.MethodPut, endpoint, paused, nil); code != http.StatusNoContent {
		t.Fatalf("pause project = %d", code)
	}
	stale := policy
	stale.Revision = saved.Revision
	stale.AllowedAgentKinds = []string{}
	var refusal errBody
	if code := doJSON(t, http.MethodPut, endpoint, stale, &refusal); code != http.StatusConflict ||
		refusal.Error.Code != "project_cost_policy_changed" {
		t.Fatalf("stale policy write = %d %+v", code, refusal)
	}
	var current model.ProjectCostStatus
	if code := doJSON(t, http.MethodGet, endpoint, nil, &current); code != http.StatusOK ||
		current.Revision != paused.Revision+1 || current.MonthlyLimitCents == nil ||
		*current.MonthlyLimitCents != 0 || len(current.AllowedAgentKinds) != 1 {
		t.Fatalf("policy after stale write = %d %+v", code, current)
	}
}

// A project's container image settings round-trip through PATCH, are
// validated, and GET /container-image reports the image the repository's
// devcontainer makes.
func TestProjectContainerImageEndpoints(t *testing.T) {
	srv, _ := testServer(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".devcontainer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".devcontainer", "devcontainer.json"),
		[]byte(`{"image": "golang:1.23", "features": {"ghcr.io/devcontainers/features/node:1": {}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var created model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "path": dir}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d", code)
	}
	if created.ContainerImageSource != "auto" {
		t.Fatalf("created = %+v", created)
	}

	var image model.ProjectContainerImage
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+created.ID+"/container-image", nil, &image); code != http.StatusOK {
		t.Fatalf("container-image status = %d", code)
	}
	// The feature is listed (installed when the image is built), not noted.
	if image.Enabled || image.Kind != "devcontainer" || image.Base != "golang:1.23" ||
		image.Definition != ".devcontainer/devcontainer.json" || len(image.Notes) != 0 || image.Status != "" ||
		len(image.Features) != 1 || image.Features[0].Ref != "ghcr.io/devcontainers/features/node:1" {
		t.Errorf("image = %+v", image)
	}

	// A note on the devcontainer travels with its panel message.
	noted := t.TempDir()
	if err := os.MkdirAll(filepath.Join(noted, ".devcontainer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(noted, ".devcontainer", "devcontainer.json"),
		[]byte(`{"image": "golang:1.23", "postCreateCommand": "go test"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var notedProject model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "path": noted}, &notedProject); code != http.StatusCreated {
		t.Fatalf("noted project status = %d", code)
	}
	var notedImage model.ProjectContainerImage
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+notedProject.ID+"/container-image", nil, &notedImage); code != http.StatusOK {
		t.Fatalf("noted container-image status = %d", code)
	}
	if len(notedImage.Notes) != 1 || len(notedImage.NotesMsg) != 1 || notedImage.NotesMsg[0] == nil ||
		notedImage.NotesMsg[0].Code != "server.devcontainer.note.lifecycle" ||
		!strings.Contains(notedImage.Notes[0], "postCreateCommand") {
		t.Errorf("noted image = %+v", notedImage)
	}

	var errBody map[string]any
	if code := doJSON(t, "PATCH", srv.URL+"/api/projects/"+created.ID,
		map[string]any{"container_image_source": "image"}, &errBody); code != http.StatusBadRequest {
		t.Errorf("image source without an image: status = %d, body %v", code, errBody)
	}
	var updated model.Project
	if code := doJSON(t, "PATCH", srv.URL+"/api/projects/"+created.ID,
		map[string]any{"container_image_source": "image", "container_image": "rust:1.83"}, &updated); code != http.StatusOK {
		t.Fatalf("update status = %d", code)
	}
	if updated.ContainerImageSource != "image" || updated.ContainerImage != "rust:1.83" {
		t.Errorf("updated = %+v", updated)
	}
	var named model.ProjectContainerImage
	if code := doJSON(t, "GET", srv.URL+"/api/projects/"+created.ID+"/container-image", nil, &named); code != http.StatusOK ||
		named.Kind != "image" || named.Base != "rust:1.83" || named.Definition != "" {
		t.Errorf("after update: status %d, image %+v", code, named)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/projects/prj_missing/container-image", nil, &errBody); code != http.StatusNotFound {
		t.Errorf("missing project status = %d", code)
	}
}
