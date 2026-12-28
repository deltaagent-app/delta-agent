package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestTemplateAgentAccountAPI(t *testing.T) {
	srv, _ := testServer(t)
	repo := t.TempDir()

	var account model.ClaudeAccount
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/claude/accounts", map[string]any{
		"label": "Work", "config_dir": t.TempDir(),
	}, &account); code != http.StatusCreated {
		t.Fatalf("create account status = %d", code)
	}

	var defaultTemplate model.Template
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/templates", map[string]any{
		"name": "Default", "prompt": "p", "repo_path": repo, "agent_kind": "claude",
		"agent_account": "default",
	}, &defaultTemplate); code != http.StatusCreated || defaultTemplate.AgentAccount != "default" {
		t.Fatalf("create default template = %d %+v", code, defaultTemplate)
	}
	var invalid errBody
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/templates", map[string]any{
		"name": "Missing", "prompt": "p", "agent_kind": "claude", "agent_account": "cacct_missing",
	}, &invalid); code != http.StatusBadRequest || invalid.Error.Code != "invalid_input" {
		t.Fatalf("unknown template account = %d %+v", code, invalid)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/templates", map[string]any{
		"name": "Codex default", "prompt": "p", "agent_kind": "codex", "agent_account": "default",
	}, &invalid); code != http.StatusBadRequest || invalid.Error.Code != "invalid_input" {
		t.Fatalf("codex default template = %d %+v", code, invalid)
	}

	var template model.Template
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/templates", map[string]any{
		"name": "Work", "prompt": "p", "repo_path": repo, "agent_kind": "claude",
		"agent_account": account.ID,
	}, &template); code != http.StatusCreated || template.AgentAccount != account.ID {
		t.Fatalf("create template = %d %+v", code, template)
	}

	var inherited model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "inherit", "repo_path": repo, "template_id": template.ID, "autostart": false,
	}, &inherited); code != http.StatusCreated || inherited.AgentAccount != account.ID ||
		inherited.AgentConfigDir != account.ConfigDir {
		t.Fatalf("inherited task = %d %+v", code, inherited)
	}

	var templateDefault model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "template default", "repo_path": repo, "template_id": defaultTemplate.ID,
		"parent_id": inherited.ID, "autostart": false,
	}, &templateDefault); code != http.StatusCreated || templateDefault.AgentAccount != "" ||
		templateDefault.AgentConfigDir == account.ConfigDir {
		t.Fatalf("template default task = %d %+v", code, templateDefault)
	}

	// An explicit empty string selects the default account instead of inheriting.
	var explicitDefault model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "default", "repo_path": repo, "agent_kind": "claude",
		"template_id": template.ID, "parent_id": inherited.ID,
		"agent_account": "", "autostart": false,
	}, &explicitDefault); code != http.StatusCreated || explicitDefault.AgentAccount != "" ||
		explicitDefault.AgentConfigDir == account.ConfigDir {
		t.Fatalf("explicit default task = %d %+v", code, explicitDefault)
	}

	var preservedTemplate model.Template
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/templates/"+defaultTemplate.ID,
		map[string]any{"name": "Default renamed"}, &preservedTemplate); code != http.StatusOK ||
		preservedTemplate.AgentAccount != "default" {
		t.Fatalf("preserve default template = %d %+v", code, preservedTemplate)
	}
	var clearedDefaultTemplate model.Template
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/templates/"+defaultTemplate.ID,
		map[string]any{"agent_account": ""}, &clearedDefaultTemplate); code != http.StatusOK ||
		clearedDefaultTemplate.AgentAccount != "" {
		t.Fatalf("clear default template = %d %+v", code, clearedDefaultTemplate)
	}
	// A template that pins none leaves the choice to the parent task.
	var deferredTemplate model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "defer", "repo_path": repo, "template_id": clearedDefaultTemplate.ID,
		"parent_id": inherited.ID, "autostart": false,
	}, &deferredTemplate); code != http.StatusCreated || deferredTemplate.AgentAccount != account.ID {
		t.Fatalf("cleared template task = %d %+v", code, deferredTemplate)
	}

	if code := doJSON(t, http.MethodDelete, srv.URL+"/api/claude/accounts/"+account.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete account status = %d", code)
	}
	// Unrelated maintenance survives a removed pin; naming the account still
	// revalidates it, and task creation remains refused below.
	var renamed model.Template
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/templates/"+template.ID,
		map[string]any{"name": "Renamed"}, &renamed); code != http.StatusOK ||
		renamed.AgentAccount != account.ID {
		t.Fatalf("rename stale template = %d %+v", code, renamed)
	}
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "stale", "repo_path": repo, "template_id": template.ID, "autostart": false,
	}, &invalid); code != http.StatusBadRequest || invalid.Error.Code != "invalid_input" {
		t.Fatalf("stale default task = %d %+v", code, invalid)
	}

	var clearedTemplate model.Template
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/templates/"+template.ID,
		map[string]any{"agent_account": ""}, &clearedTemplate); code != http.StatusOK || clearedTemplate.AgentAccount != "" {
		t.Fatalf("clear template account = %d %+v", code, clearedTemplate)
	}
	var cleared model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "cleared", "repo_path": repo, "template_id": template.ID, "autostart": false,
	}, &cleared); code != http.StatusCreated || cleared.AgentAccount != "" {
		t.Fatalf("cleared task = %d %+v", code, cleared)
	}
}
