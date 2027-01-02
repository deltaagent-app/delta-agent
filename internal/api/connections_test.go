package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// secretsServer is testServer with the store at hand, so a test can put a
// task into a live state the API alone cannot reach without herdr.
func secretsServer(t *testing.T) (*httptest.Server, *store.Store) {
	t.Helper()
	installAPIFakeAgent(t, "claude")
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	orch := orchestrator.New(orchestrator.Deps{
		Config: cfg, Store: st, Bus: events.New(),
		Transcript: transcript.NewRegistry(transcript.Deps{}),
	})
	t.Cleanup(orch.Close)
	srv := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{UI: testUI}).Handler())
	t.Cleanup(srv.Close)
	return srv, st
}

func rawGet(t *testing.T, url string) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func TestConnectionsAPI(t *testing.T) {
	srv, _ := secretsServer(t)
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Atlas", "path": t.TempDir(),
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}

	const token = "ghp-api-test-token"
	var conn model.Connection
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections", map[string]any{
		"name": "github", "kind": "mcp", "command": "github-mcp",
		"env": map[string]any{"GITHUB_TOKEN": token},
	}, &conn); code != http.StatusCreated || conn.Transport != "stdio" || len(conn.EnvKeys) != 1 {
		t.Fatalf("create = %d %+v", code, conn)
	}
	var e errBody
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections", map[string]any{
		"name": "github", "kind": "api",
	}, &e); code != http.StatusConflict || e.Error.Code != "duplicate_name" {
		t.Fatalf("duplicate = %d %+v", code, e)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections", map[string]any{
		"name": "x", "kind": "mcp", "transport": "stdio",
	}, &e); code != http.StatusBadRequest || e.Error.Code != "invalid_input" {
		t.Fatalf("invalid = %d %+v", code, e)
	}

	for _, url := range []string{"/api/connections", "/api/connections/" + conn.ID} {
		code, _, body := rawGet(t, srv.URL+url)
		if code != http.StatusOK || strings.Contains(body, token) || !strings.Contains(body, "GITHUB_TOKEN") {
			t.Fatalf("GET %s = %d %s", url, code, body)
		}
	}

	var patched model.Connection
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/connections/"+conn.ID, map[string]any{
		"env": map[string]any{"GITHUB_TOKEN": nil},
	}, &patched); code != http.StatusOK || len(patched.EnvKeys) != 0 || patched.AutoApproveTools {
		t.Fatalf("patch = %d %+v", code, patched)
	}
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/connections/"+conn.ID, map[string]any{
		"auto_approve_tools": true,
	}, &patched); code != http.StatusOK || !patched.AutoApproveTools {
		t.Fatalf("auto-approve = %d %+v", code, patched)
	}

	var optedOut model.Connection
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/projects/"+project.ID+"/connections/"+conn.ID,
		map[string]any{"enabled": false}, &optedOut); code != http.StatusOK ||
		len(optedOut.DisabledProjects) != 1 || optedOut.DisabledProjects[0] != project.ID {
		t.Fatalf("opt out = %d %+v", code, optedOut)
	}
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/projects/"+project.ID+"/connections/"+conn.ID,
		map[string]any{}, &e); code != http.StatusBadRequest {
		t.Fatalf("opt out without enabled = %d", code)
	}

	var deleted map[string]any
	if code := doJSON(t, http.MethodDelete, srv.URL+"/api/connections/"+conn.ID, nil, &deleted); code != http.StatusOK || deleted["deleted"] != true {
		t.Fatalf("delete = %d %v", code, deleted)
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/connections/"+conn.ID, nil, &e); code != http.StatusNotFound {
		t.Fatalf("get deleted = %d", code)
	}
}

func TestSecretsAPIConsentFlow(t *testing.T) {
	srv, st := secretsServer(t)
	ctx := context.Background()
	repo := t.TempDir()
	var project model.Project
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host",
		"name": "Atlas", "path": repo,
	}, &project); code != http.StatusCreated {
		t.Fatalf("create project = %d", code)
	}
	scoped := "?project_id=" + project.ID

	var e errBody
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/secrets", map[string]any{
		"name": "KEY", "value": "v",
	}, &e); code != http.StatusBadRequest {
		t.Fatalf("create without project = %d %+v", code, e)
	}
	var open, asks model.Secret
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/secrets"+scoped, map[string]any{
		"name": "NPM_TOKEN", "description": "Publish packages", "value": "npm-secret-value",
	}, &open); code != http.StatusCreated || open.ProjectID != project.ID {
		t.Fatalf("create open = %d %+v", code, open)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/secrets"+scoped, map[string]any{
		"name": "PROD_DB", "description": "Production database", "value": "db-secret-value", "always_ask": true,
	}, &asks); code != http.StatusCreated || !asks.AlwaysAsk {
		t.Fatalf("create ask = %d %+v", code, asks)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/secrets"+scoped, map[string]any{
		"name": "npm_token", "value": "x",
	}, &e); code != http.StatusConflict || e.Error.Code != "duplicate_name" {
		t.Fatalf("duplicate = %d %+v", code, e)
	}
	code, _, body := rawGet(t, srv.URL+"/api/secrets"+scoped)
	if code != http.StatusOK || strings.Contains(body, "secret-value") || !strings.Contains(body, "PROD_DB") {
		t.Fatalf("list = %d %s", code, body)
	}

	// A new task's context names the secrets, never their values.
	var task model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "ship it", "repo_path": repo, "project_id": project.ID, "autostart": false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task = %d", code)
	}
	if !strings.Contains(task.Context, "## Secrets") || !strings.Contains(task.Context, "PROD_DB (ask first)") ||
		strings.Contains(task.Context, "secret-value") {
		t.Fatalf("task context:\n%s", task.Context)
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/tasks/"+task.ID+"/secrets/NPM_TOKEN", nil, &e); code != http.StatusConflict || e.Error.Code != "task_not_live" {
		t.Fatalf("read before start = %d %+v", code, e)
	}

	// Put the task to work; the API alone needs herdr for that.
	const live = "tsk_live_secrets"
	if err := st.CreateTask(ctx, model.Task{
		ID: live, ProjectID: project.ID, Title: "live", Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskRunning,
	}); err != nil {
		t.Fatal(err)
	}
	base := srv.URL + "/api/tasks/" + live + "/secrets"

	code, header, body := rawGet(t, base+"/npm_token")
	if code != http.StatusOK || body != "npm-secret-value" ||
		!strings.HasPrefix(header.Get("Content-Type"), "text/plain") || header.Get("Cache-Control") != "no-store" {
		t.Fatalf("open read = %d %v %q", code, header, body)
	}
	if code := doJSON(t, http.MethodGet, base+"/PROD_DB", nil, &e); code != http.StatusForbidden || e.Error.Code != "consent_required" {
		t.Fatalf("ask read = %d %+v", code, e)
	}

	var access model.SecretAccess
	if code := doJSON(t, http.MethodPost, base+"/PROD_DB/request", map[string]any{"reason": "check the migration"}, &access); code != http.StatusCreated ||
		access.Access != model.SecretPending || access.Request == nil {
		t.Fatalf("request = %d %+v", code, access)
	}
	if code := doJSON(t, http.MethodPost, base+"/PROD_DB/request", map[string]any{"reason": "again"}, &access); code != http.StatusOK {
		t.Fatalf("repeat request = %d", code)
	}
	if code := doJSON(t, http.MethodGet, base+"/PROD_DB", nil, &e); code != http.StatusForbidden || e.Error.Code != "consent_pending" {
		t.Fatalf("pending read = %d %+v", code, e)
	}
	var view model.TaskView
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/tasks/"+live, nil, &view); code != http.StatusOK ||
		view.PendingSecretRequests != 1 || len(view.SecretRequests) != 1 {
		t.Fatalf("task view = %d pending=%d", code, view.PendingSecretRequests)
	}

	var decision orchestrator.SecretDecision
	reqURL := srv.URL + "/api/secret-requests/" + access.Request.ID
	if code := doJSON(t, http.MethodPost, reqURL+"/revoke", map[string]any{}, &e); code != http.StatusConflict {
		t.Fatalf("revoke pending = %d", code)
	}
	if code := doJSON(t, http.MethodPost, reqURL+"/approve", map[string]any{}, &decision); code != http.StatusOK ||
		decision.Request.Status != model.SecretRequestApproved {
		t.Fatalf("approve = %d %+v", code, decision)
	}
	if code, _, body := rawGet(t, base+"/PROD_DB"); code != http.StatusOK || body != "db-secret-value" {
		t.Fatalf("approved read = %d %q", code, body)
	}
	var list struct {
		Secrets []model.SecretAccess `json:"secrets"`
	}
	if code := doJSON(t, http.MethodGet, base, nil, &list); code != http.StatusOK || len(list.Secrets) != 2 ||
		list.Secrets[1].Access != model.SecretApproved {
		t.Fatalf("task secrets = %d %+v", code, list)
	}
	if code := doJSON(t, http.MethodPost, reqURL+"/revoke", map[string]any{}, &decision); code != http.StatusOK {
		t.Fatalf("revoke = %d", code)
	}
	if code := doJSON(t, http.MethodGet, base+"/PROD_DB", nil, &e); code != http.StatusForbidden || e.Error.Code != "consent_required" {
		t.Fatalf("revoked read = %d %+v", code, e)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/secret-requests/srq_missing/approve", map[string]any{}, &e); code != http.StatusNotFound {
		t.Fatalf("unknown request = %d", code)
	}

	var deleted map[string]any
	if code := doJSON(t, http.MethodDelete, srv.URL+"/api/secrets/"+asks.ID, nil, &deleted); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	if code := doJSON(t, http.MethodGet, base+"/PROD_DB", nil, &e); code != http.StatusNotFound {
		t.Fatalf("read deleted = %d", code)
	}
}

func TestSharedSecretsAndScopedConnectionsAPI(t *testing.T) {
	srv, _ := secretsServer(t)
	var atlas, borg model.Project
	for _, p := range []*model.Project{&atlas, &borg} {
		name := "Atlas"
		if p == &borg {
			name = "Borg"
		}
		if code := doJSON(t, http.MethodPost, srv.URL+"/api/projects", map[string]any{"runs_in": "host",
			"name": name, "path": t.TempDir(),
		}, p); code != http.StatusCreated {
			t.Fatalf("create project = %d", code)
		}
	}

	var conn model.Connection
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections", map[string]any{
		"name": "linear", "kind": "api", "scope": "projects", "projects": []string{atlas.ID},
	}, &conn); code != http.StatusCreated || conn.Scope != model.ShareProjects || len(conn.Projects) != 1 {
		t.Fatalf("create scoped connection = %d %+v", code, conn)
	}
	var e errBody
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/projects/"+borg.ID+"/connections/"+conn.ID,
		map[string]any{"enabled": true}, &e); code != http.StatusConflict {
		t.Fatalf("opt in outside the scope = %d %+v", code, e)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections", map[string]any{
		"name": "sentry", "kind": "api", "scope": "projects",
	}, &e); code != http.StatusBadRequest || e.Error.Code != "invalid_input" {
		t.Fatalf("scope without projects = %d %+v", code, e)
	}

	// A shared secret is created without a project, from the settings.
	const value = "shared-api-value"
	var secret model.Secret
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/secrets", map[string]any{
		"shared": true, "name": "DEPLOY_TOKEN", "value": value,
		"scope": "projects", "projects": []string{borg.ID},
	}, &secret); code != http.StatusCreated || !secret.Shared || secret.ProjectID != "" {
		t.Fatalf("create shared secret = %d %+v", code, secret)
	}
	code, _, body := rawGet(t, srv.URL+"/api/secrets?shared=true")
	if code != http.StatusOK || strings.Contains(body, value) || !strings.Contains(body, "DEPLOY_TOKEN") || !strings.Contains(body, borg.ID) {
		t.Fatalf("GET shared = %d %s", code, body)
	}
	var list struct {
		Secrets []model.Secret `json:"secrets"`
		Shared  []model.Secret `json:"shared"`
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/secrets?project_id="+borg.ID, nil, &list); code != http.StatusOK ||
		len(list.Secrets) != 0 || len(list.Shared) != 1 || list.Shared[0].ID != secret.ID {
		t.Fatalf("borg secrets = %d %+v", code, list)
	}
	list.Shared = nil
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/secrets?project_id="+atlas.ID, nil, &list); code != http.StatusOK || len(list.Shared) != 0 {
		t.Fatalf("atlas secrets = %d %+v", code, list)
	}
	var patched model.Secret
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/secrets/"+secret.ID, map[string]any{
		"scope": "all",
	}, &patched); code != http.StatusOK || patched.Scope != model.ShareAll || len(patched.Projects) != 0 {
		t.Fatalf("widen = %d %+v", code, patched)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/secrets?project_id="+atlas.ID, map[string]any{
		"name": "OWN", "value": "v", "scope": "all",
	}, &e); code != http.StatusBadRequest || e.Error.Code != "invalid_input" {
		t.Fatalf("scope on a project secret = %d %+v", code, e)
	}
}

func TestConnectionCatalogAPI(t *testing.T) {
	srv, _ := secretsServer(t)

	var catalog struct {
		Categories []string `json:"categories"`
		Templates  []struct {
			ID      string `json:"id"`
			Methods []struct {
				ID     string   `json:"id"`
				Agents []string `json:"agents"`
				Fields []any    `json:"fields"`
			} `json:"methods"`
		} `json:"templates"`
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/connections/catalog", nil, &catalog); code != http.StatusOK ||
		len(catalog.Categories) == 0 || len(catalog.Templates) == 0 {
		t.Fatalf("catalog = %d %+v", code, catalog)
	}
	found := false
	for _, tpl := range catalog.Templates {
		if tpl.ID == "github" {
			found = len(tpl.Methods) > 0 && len(tpl.Methods[0].Agents) == 3 && tpl.Methods[0].Fields != nil
		}
	}
	if !found {
		t.Fatalf("github is missing or incomplete: %+v", catalog.Templates)
	}

	const token = "github_pat_api_catalog"
	var conn model.Connection
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections/catalog/github", map[string]any{
		"values": map[string]any{"token": token},
		"scope":  "all",
	}, &conn); code != http.StatusCreated || conn.Name != "github" || conn.Template != "github" ||
		len(conn.HeaderKeys) != 1 {
		t.Fatalf("create from template = %d %+v", code, conn)
	}
	code, _, body := rawGet(t, srv.URL+"/api/connections")
	if code != http.StatusOK || strings.Contains(body, token) || !strings.Contains(body, `"template":"github"`) {
		t.Fatalf("list = %d %s", code, body)
	}

	var e errBody
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections/catalog/nope", map[string]any{}, &e); code != http.StatusNotFound {
		t.Fatalf("unknown template = %d %+v", code, e)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections/catalog/github", map[string]any{
		"values": map[string]any{},
	}, &e); code != http.StatusBadRequest || e.Error.Code != "invalid_input" ||
		!strings.Contains(e.Error.Message, "Personal access token is required") {
		t.Fatalf("missing token = %d %+v", code, e)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/connections/catalog/github", map[string]any{
		"name": "github", "values": map[string]any{"token": "x"},
	}, &e); code != http.StatusConflict || e.Error.Code != "duplicate_name" {
		t.Fatalf("taken name = %d %+v", code, e)
	}
}
