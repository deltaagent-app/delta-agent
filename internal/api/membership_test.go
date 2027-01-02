package api

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// membershipWorld is two projects, each with a task, an issue, an artifact
// and files, on a team server where Bob (an operator account) and Cy (a
// viewer account) are limited to Atlas.
type membershipWorld struct {
	st               *store.Store
	ada, bob, cy     *person
	atlas, borealis  model.Project
	atlasTask        string
	borealisTask     string
	atlasIssue       map[string]any
	borealisIssue    map[string]any
	atlasArtifact    string
	borealisArtifact string
}

func newMembershipWorld(t *testing.T) *membershipWorld {
	t.Helper()
	_, ada, bob, cy, st := teamServerStore(t)
	w := &membershipWorld{st: st, ada: ada, bob: bob, cy: cy}
	for _, p := range []struct {
		name string
		out  *model.Project
	}{{"Atlas", &w.atlas}, {"Borealis", &w.borealis}} {
		dir := t.TempDir()
		for name, content := range map[string]string{"README.md": "# " + p.name, ".env": "TOKEN=" + p.name + "-secret"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if code, raw := ada.do(http.MethodPost, "/api/projects", map[string]any{"runs_in": "host", "name": p.name, "path": dir}, p.out); code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", p.name, code, raw)
		}
	}
	for _, p := range []struct {
		project        model.Project
		task, artifact *string
		issue          *map[string]any
	}{
		{w.atlas, &w.atlasTask, &w.atlasArtifact, &w.atlasIssue},
		{w.borealis, &w.borealisTask, &w.borealisArtifact, &w.borealisIssue},
	} {
		var task model.TaskView
		if code, raw := ada.do(http.MethodPost, "/api/tasks", map[string]any{
			"prompt": "fix the bug in " + p.project.Name, "repo_path": p.project.Path, "agent_kind": "claude",
			"autostart": false, "project_id": p.project.ID,
		}, &task); code != http.StatusCreated {
			t.Fatalf("create task in %s = %d %s", p.project.Name, code, raw)
		}
		*p.task = task.ID
		if code, raw := ada.do(http.MethodPost, "/api/issues", map[string]any{
			"title": "an issue of " + p.project.Name, "project_id": p.project.ID,
		}, p.issue); code != http.StatusCreated {
			t.Fatalf("create issue in %s = %d %s", p.project.Name, code, raw)
		}
		var art model.Artifact
		if code, raw := ada.do(http.MethodPost, "/api/artifacts?project_id="+p.project.ID, map[string]any{
			"title": "Plan of " + p.project.Name, "type": "doc", "html": "<p>" + p.project.Name + "</p>",
		}, &art); code != http.StatusCreated {
			t.Fatalf("create artifact in %s = %d %s", p.project.Name, code, raw)
		}
		*p.artifact = art.ID
	}
	for _, u := range []struct {
		who  *person
		role string
	}{{bob, "operator"}, {cy, "viewer"}} {
		me := u.who.status().User
		var updated model.User
		if code, raw := ada.do(http.MethodPatch, "/api/users/"+me.ID, map[string]any{
			"all_projects": false, "projects": []map[string]any{{"project_id": w.atlas.ID, "role": u.role}},
		}, &updated); code != http.StatusOK {
			t.Fatalf("limit %s = %d %s", me.Username, code, raw)
		}
		if updated.AllProjects || len(updated.Projects) != 1 || updated.Projects[0].ProjectID != w.atlas.ID {
			t.Fatalf("limited %s = %+v", me.Username, updated)
		}
	}
	return w
}

func (w *membershipWorld) issueID(issue map[string]any) string { return issue["id"].(string) }
func (w *membershipWorld) issueIdentifier(issue map[string]any) string {
	return issue["identifier"].(string)
}

// A viewer or operator limited to one project can neither list, read nor
// act in another: tasks, issues, files and artifacts.
func TestMembershipLimitsPeopleToTheirProjects(t *testing.T) {
	w := newMembershipWorld(t)
	atlas, borealis := "?project_id="+w.atlas.ID, "?project_id="+w.borealis.ID

	for _, p := range []*person{w.bob, w.cy} {
		// Projects: only Atlas is listed.
		var list struct {
			Projects []model.Project `json:"projects"`
		}
		if code, raw := p.do(http.MethodGet, "/api/projects?include_archived=true", nil, &list); code != http.StatusOK || len(list.Projects) != 1 || list.Projects[0].ID != w.atlas.ID {
			t.Fatalf("projects = %d %s", code, raw)
		}
		p.wantRefused(http.MethodGet, "/api/projects/"+w.borealis.ID, nil, http.StatusForbidden, "project_forbidden")

		// Tasks.
		var tasks struct {
			Tasks []model.TaskView `json:"tasks"`
		}
		if code, raw := p.do(http.MethodGet, "/api/tasks"+atlas, nil, &tasks); code != http.StatusOK || len(tasks.Tasks) != 1 || tasks.Tasks[0].ID != w.atlasTask {
			t.Fatalf("Atlas tasks = %d %s", code, raw)
		}
		p.wantRefused(http.MethodGet, "/api/tasks"+borealis, nil, http.StatusForbidden, "project_forbidden")
		p.wantRefused(http.MethodGet, "/api/tasks", nil, http.StatusForbidden, "project_forbidden")
		if code, raw := p.do(http.MethodGet, "/api/tasks/"+w.atlasTask, nil, nil); code != http.StatusOK {
			t.Fatalf("read the Atlas task = %d %s", code, raw)
		}
		for _, path := range []string{"", "/conversation", "/diff", "/branch", "/artifacts", "/watchers"} {
			p.wantRefused(http.MethodGet, "/api/tasks/"+w.borealisTask+path, nil, http.StatusNotFound, "not_found")
		}
		// Watching is open to a viewer, but not of another project's task.
		p.wantRefused(http.MethodPut, "/api/tasks/"+w.borealisTask+"/watch", nil, http.StatusNotFound, "not_found")
		p.wantRefused(http.MethodGet, "/api/dashboard"+borealis, nil, http.StatusForbidden, "project_forbidden")
		p.wantRefused(http.MethodGet, "/api/search"+borealis+"&q=bug", nil, http.StatusForbidden, "project_forbidden")

		// Issues: by id, by identifier read in either project, and listed.
		p.wantRefused(http.MethodGet, "/api/issues"+borealis, nil, http.StatusForbidden, "project_forbidden")
		p.wantRefused(http.MethodGet, "/api/issues/"+w.issueID(w.borealisIssue), nil, http.StatusNotFound, "not_found")
		p.wantRefused(http.MethodGet, "/api/issues/"+w.issueIdentifier(w.borealisIssue)+borealis, nil, http.StatusForbidden, "project_forbidden")
		p.wantRefused(http.MethodGet, "/api/issues/"+w.issueIdentifier(w.borealisIssue)+atlas, nil, http.StatusNotFound, "not_found")
		var issues struct {
			Issues []map[string]any `json:"issues"`
		}
		if code, raw := p.do(http.MethodGet, "/api/issues"+atlas, nil, &issues); code != http.StatusOK || len(issues.Issues) != 1 || issues.Issues[0]["id"] != w.issueID(w.atlasIssue) {
			t.Fatalf("Atlas issues = %d %s", code, raw)
		}
		if code, raw := p.do(http.MethodGet, "/api/issues/"+w.issueIdentifier(w.atlasIssue)+atlas, nil, nil); code != http.StatusOK {
			t.Fatalf("read the Atlas issue = %d %s", code, raw)
		}

		// Files.
		for _, path := range []string{"/tree", "/file?path=README.md", "/git-status", "/checkout"} {
			p.wantRefused(http.MethodGet, "/api/projects/"+w.borealis.ID+path, nil, http.StatusForbidden, "project_forbidden")
		}
		var readme struct {
			Content string `json:"content"`
		}
		if code, raw := p.do(http.MethodGet, "/api/projects/"+w.atlas.ID+"/file?path=README.md", nil, &readme); code != http.StatusOK || readme.Content != "# Atlas" {
			t.Fatalf("read the Atlas README = %d %s", code, raw)
		}

		// Artifacts.
		p.wantRefused(http.MethodGet, "/api/artifacts"+borealis, nil, http.StatusForbidden, "project_forbidden")
		for _, path := range []string{"", "/raw", "/revisions", "/diff"} {
			p.wantRefused(http.MethodGet, "/api/artifacts/"+w.borealisArtifact+path, nil, http.StatusNotFound, "not_found")
		}
		var arts struct {
			Artifacts []model.Artifact `json:"artifacts"`
		}
		if code, raw := p.do(http.MethodGet, "/api/artifacts"+atlas, nil, &arts); code != http.StatusOK || len(arts.Artifacts) != 1 || arts.Artifacts[0].ID != w.atlasArtifact {
			t.Fatalf("Atlas artifacts = %d %s", code, raw)
		}
		if code, raw := p.do(http.MethodGet, "/api/artifacts/"+w.atlasArtifact+"/raw", nil, nil); code != http.StatusOK {
			t.Fatalf("read the Atlas artifact = %d %s", code, raw)
		}

		// What reads or acts across every project.
		p.wantRefused(http.MethodGet, "/api/projects/insights", nil, http.StatusForbidden, "project_forbidden")
		p.wantRefused(http.MethodGet, "/api/projects/"+w.atlas.ID+"/importable", nil, http.StatusForbidden, "project_forbidden")
		p.wantRefused(http.MethodGet, "/api/stop-all", nil, http.StatusForbidden, "project_forbidden")
		p.wantRefused(http.MethodGet, "/api/stop-all"+borealis, nil, http.StatusForbidden, "project_forbidden")
	}

	// Bob acts in Atlas, and nowhere else: another project's rows are
	// missing to him, and a body naming Borealis is refused like a header
	// would be. (Cy's account is a viewer's: her role refuses every change
	// before her projects are looked at.)
	bob := w.bob
	bob.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/stop", map[string]any{}, http.StatusNotFound, "not_found")
	bob.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/messages", map[string]any{"text": "hi"}, http.StatusNotFound, "not_found")
	bob.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/answer", map[string]any{"dialog_id": "x", "option": 0}, http.StatusNotFound, "not_found")
	bob.wantRefused(http.MethodPatch, "/api/issues/"+w.issueID(w.borealisIssue), map[string]any{"title": "x"}, http.StatusNotFound, "not_found")
	bob.wantRefused(http.MethodPost, "/api/issues/"+w.issueID(w.borealisIssue)+"/move", map[string]any{"status": "todo"}, http.StatusNotFound, "not_found")
	bob.wantRefused(http.MethodPatch, "/api/artifacts/"+w.borealisArtifact, map[string]any{"title": "x"}, http.StatusNotFound, "not_found")
	bob.wantRefused(http.MethodDelete, "/api/artifacts/"+w.borealisArtifact, nil, http.StatusNotFound, "not_found")
	var created model.TaskView
	if code, raw := bob.do(http.MethodPost, "/api/tasks", map[string]any{
		"prompt": "another fix", "repo_path": w.atlas.Path, "agent_kind": "claude", "autostart": false, "project_id": w.atlas.ID,
	}, &created); code != http.StatusCreated {
		t.Fatalf("bob creates a task in Atlas = %d %s", code, raw)
	}
	bob.wantRefused(http.MethodPost, "/api/tasks", map[string]any{
		"prompt": "sneak in", "repo_path": w.borealis.Path, "agent_kind": "claude", "autostart": false, "project_id": w.borealis.ID,
	}, http.StatusForbidden, "project_forbidden")
	bob.wantRefused(http.MethodPost, "/api/tasks"+atlas, map[string]any{
		"prompt": "sneak in", "repo_path": w.borealis.Path, "agent_kind": "claude", "autostart": false, "project_id": w.borealis.ID,
	}, http.StatusForbidden, "project_forbidden")
	bob.wantRefused(http.MethodPost, "/api/issues", map[string]any{"title": "x", "project_id": w.borealis.ID}, http.StatusForbidden, "project_forbidden")
	// A bare number resolves in whichever project reads it: the guard reads
	// it in Atlas, and a body that would read it in Borealis is refused.
	bob.wantRefused(http.MethodPatch, "/api/issues/1"+atlas,
		map[string]any{"title": "x", "project_id": w.borealis.ID}, http.StatusForbidden, "project_forbidden")
	bob.wantRefused(http.MethodPost, "/api/artifacts"+borealis, map[string]any{"title": "x", "type": "doc", "html": "<p>x</p>"}, http.StatusForbidden, "project_forbidden")
	bob.wantRefused(http.MethodPost, "/api/pause", map[string]any{}, http.StatusForbidden, "project_forbidden")
	bob.wantRefused(http.MethodPost, "/api/stop-all", map[string]any{"project_id": w.borealis.ID}, http.StatusForbidden, "project_forbidden")
	if code, raw := bob.do(http.MethodPost, "/api/issues", map[string]any{"title": "Bob's issue", "project_id": w.atlas.ID}, nil); code != http.StatusCreated {
		t.Fatalf("bob files an Atlas issue = %d %s", code, raw)
	}
	if code, raw := bob.do(http.MethodPost, "/api/artifacts"+atlas, map[string]any{"title": "Bob's plan", "type": "doc", "html": "<p>x</p>"}, nil); code != http.StatusCreated {
		t.Fatalf("bob publishes an Atlas artifact = %d %s", code, raw)
	}

	// Cy stays a viewer in Atlas.
	w.cy.wantRefused(http.MethodPost, "/api/tasks", map[string]any{
		"prompt": "x", "repo_path": w.atlas.Path, "agent_kind": "claude", "autostart": false, "project_id": w.atlas.ID,
	}, http.StatusForbidden, "role_forbidden")
	w.cy.wantRefused(http.MethodPatch, "/api/artifacts/"+w.atlasArtifact, map[string]any{"title": "x"}, http.StatusForbidden, "role_forbidden")

	// Ada, an admin, reaches both projects as before.
	var all struct {
		Projects []model.Project `json:"projects"`
	}
	if code, _ := w.ada.do(http.MethodGet, "/api/projects", nil, &all); code != http.StatusOK || len(all.Projects) != 2 {
		t.Fatalf("ada lists %d projects", len(all.Projects))
	}
	if code, _ := w.ada.do(http.MethodGet, "/api/tasks/"+w.borealisTask, nil, nil); code != http.StatusOK {
		t.Fatalf("ada reads the Borealis task = %d", code)
	}
}

// A grant caps the account's role in that project: an operator account
// that is a viewer in Borealis reads it but acts only in Atlas.
func TestMembershipRolePerProject(t *testing.T) {
	w := newMembershipWorld(t)
	me := w.bob.status()
	if me.User == nil || me.User.AllProjects || len(me.User.Projects) != 1 {
		t.Fatalf("bob's status = %+v", me.User)
	}
	if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+me.User.ID, map[string]any{
		"projects": []map[string]any{{"project_id": w.atlas.ID, "role": "operator"}, {"project_id": w.borealis.ID, "role": "viewer"}},
	}, nil); code != http.StatusOK {
		t.Fatalf("grant Borealis = %d %s", code, raw)
	}
	if code, raw := w.bob.do(http.MethodGet, "/api/tasks/"+w.borealisTask, nil, nil); code != http.StatusOK {
		t.Fatalf("bob reads Borealis = %d %s", code, raw)
	}
	w.bob.wantRefused(http.MethodPost, "/api/tasks/"+w.borealisTask+"/stop", map[string]any{}, http.StatusForbidden, "role_forbidden")
	w.bob.wantRefused(http.MethodPost, "/api/tasks", map[string]any{
		"prompt": "x", "repo_path": w.borealis.Path, "agent_kind": "claude", "autostart": false, "project_id": w.borealis.ID,
	}, http.StatusForbidden, "role_forbidden")
	w.bob.wantRefused(http.MethodPatch, "/api/artifacts/"+w.borealisArtifact, map[string]any{"title": "x"}, http.StatusForbidden, "role_forbidden")
	if code, raw := w.bob.do(http.MethodPatch, "/api/artifacts/"+w.atlasArtifact, map[string]any{"title": "Renamed"}, nil); code != http.StatusOK {
		t.Fatalf("bob renames the Atlas artifact = %d %s", code, raw)
	}

	// Every project again: Bob is an operator everywhere.
	if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+me.User.ID, map[string]any{"all_projects": true}, nil); code != http.StatusOK {
		t.Fatalf("every project = %d %s", code, raw)
	}
	if code, raw := w.bob.do(http.MethodPatch, "/api/artifacts/"+w.borealisArtifact, map[string]any{"title": "Renamed"}, nil); code != http.StatusOK {
		t.Fatalf("bob renames the Borealis artifact = %d %s", code, raw)
	}
}

// A viewer sees neither the names nor the content of files that look like
// they hold secrets; an operator still does.
func TestFilePaneHidesSecretsFromViewers(t *testing.T) {
	w := newMembershipWorld(t)
	names := func(p *person) ([]string, int) {
		var listing struct {
			Entries []struct {
				Name string `json:"name"`
			} `json:"entries"`
			HiddenSecrets int `json:"hidden_secrets"`
		}
		if code, raw := p.do(http.MethodGet, "/api/projects/"+w.atlas.ID+"/tree", nil, &listing); code != http.StatusOK {
			t.Fatalf("tree = %d %s", code, raw)
		}
		var out []string
		for _, e := range listing.Entries {
			out = append(out, e.Name)
		}
		return out, listing.HiddenSecrets
	}
	if got, hidden := names(w.cy); slices.Contains(got, ".env") || !slices.Contains(got, "README.md") || hidden != 1 {
		t.Fatalf("cy's tree = %v (hidden %d)", got, hidden)
	}
	w.cy.wantRefused(http.MethodGet, "/api/projects/"+w.atlas.ID+"/file?path=.env", nil, http.StatusForbidden, "secret_file")
	w.cy.wantRefused(http.MethodGet, "/api/projects/"+w.atlas.ID+"/file?path=./.env", nil, http.StatusForbidden, "secret_file")
	if got, hidden := names(w.bob); !slices.Contains(got, ".env") || hidden != 0 {
		t.Fatalf("bob's tree = %v (hidden %d)", got, hidden)
	}
	if code, raw := w.bob.do(http.MethodGet, "/api/projects/"+w.atlas.ID+"/file?path=.env", nil, nil); code != http.StatusOK {
		t.Fatalf("bob reads .env = %d %s", code, raw)
	}
}

// Granting is checked: an admin has every project, a grant never outranks
// the account, and the project must exist.
func TestMembershipGrantsAreChecked(t *testing.T) {
	w := newMembershipWorld(t)
	ada := w.ada.status().User
	cy := w.cy.status().User
	for _, c := range []struct {
		id   string
		body map[string]any
	}{
		{ada.ID, map[string]any{"all_projects": false}},
		{cy.ID, map[string]any{"projects": []map[string]any{{"project_id": w.atlas.ID, "role": "operator"}}}},
		{cy.ID, map[string]any{"projects": []map[string]any{{"project_id": "prj_missing", "role": "viewer"}}}},
		{cy.ID, map[string]any{"projects": []map[string]any{{"project_id": w.atlas.ID, "role": "admin"}}}},
		{cy.ID, map[string]any{"projects": []map[string]any{{"project_id": w.atlas.ID, "role": "viewer"}, {"project_id": w.atlas.ID, "role": "viewer"}}}},
		{cy.ID, map[string]any{"all_projects": true, "projects": []map[string]any{{"project_id": w.atlas.ID, "role": "viewer"}}}},
	} {
		w.ada.wantRefused(http.MethodPatch, "/api/users/"+c.id, c.body, http.StatusBadRequest, "invalid_input")
	}
	// A new account can start limited.
	var dee model.User
	if code, raw := w.ada.do(http.MethodPost, "/api/users", map[string]any{
		"username": "dee", "role": "viewer", "password": "dee-password-1",
		"all_projects": false, "projects": []map[string]any{{"project_id": w.borealis.ID, "role": "viewer"}},
	}, &dee); code != http.StatusCreated || dee.AllProjects || len(dee.Projects) != 1 || dee.Projects[0].ProjectID != w.borealis.ID {
		t.Fatalf("create dee = %d %s", code, raw)
	}
	// Making Cy an admin gives every project.
	var promoted model.User
	if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+cy.ID, map[string]any{"role": userauth.RoleAdmin}, &promoted); code != http.StatusOK || !promoted.AllProjects || len(promoted.Projects) != 0 {
		t.Fatalf("promote cy = %d %s", code, raw)
	}
	if code, _ := w.cy.do(http.MethodGet, "/api/tasks/"+w.borealisTask, nil, nil); code != http.StatusOK {
		t.Fatalf("cy as an admin reads Borealis = %d", code)
	}
}

// Every route a limited person or an agent can reach is classified, so a new
// route is a decision rather than an accident; and every entry names a real
// route.
func TestProjectScopesCoverEveryRoute(t *testing.T) {
	routes := registeredRoutes(t)
	for _, route := range routes {
		method, path := route[0], route[1]
		if publicAPIPath(path) || triggerFireRequest(method, path) || runnerConnectRequest(method, path) || turnToolsRequest(path) {
			continue
		}
		if requiredRole(method, path) == userauth.RoleAdmin && humanGate(method, path) {
			continue
		}
		if _, ok := projectScopeOf(method, path); !ok {
			t.Errorf("%s %s is open to an operator, a viewer or an agent but has no project scope (membership.go)", method, path)
		}
	}
	for _, entry := range projectScopes {
		found := false
		for _, route := range routes {
			if (entry.method == "" || entry.method == route[0]) &&
				segmentsMatch(pathSegments(entry.pattern), pathSegments(route[1])) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("project scope %s %s matches no route in server.go", entry.method, entry.pattern)
		}
		if entry.kind == scopeRow && entry.row == "" {
			t.Errorf("project scope %s %s reads a row of no kind", entry.method, entry.pattern)
		}
	}
}
