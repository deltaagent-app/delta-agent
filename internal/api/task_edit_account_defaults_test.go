package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestTaskEditKindSwitchInheritsTemplateDefaults(t *testing.T) {
	installAPIFakeAgent(t, "codex")
	srv, _ := testServer(t)
	repo := t.TempDir()

	var account model.ClaudeAccount
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/claude/accounts", map[string]any{
		"label": "Work", "config_dir": t.TempDir(),
	}, &account); code != http.StatusCreated {
		t.Fatalf("create account status = %d", code)
	}
	var template model.Template
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/templates", map[string]any{
		"name": "Claude preset", "prompt": "preset", "agent_kind": "claude",
		"agent_model": "opus", "agent_effort": "high", "agent_account": account.ID,
	}, &template); code != http.StatusCreated {
		t.Fatalf("create template status = %d", code)
	}
	var task model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "switch me", "repo_path": repo, "template_id": template.ID,
		"agent_kind": "codex", "autostart": false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task status = %d", code)
	}
	if task.TemplateID != template.ID {
		t.Fatalf("created template_id = %q, want %q", task.TemplateID, template.ID)
	}
	if code := doJSON(t, http.MethodPatch, srv.URL+"/api/tasks/"+task.ID, map[string]any{
		"agent_kind": "claude",
	}, &task); code != http.StatusOK {
		t.Fatalf("switch to claude status = %d", code)
	}
	if task.AgentAccount != account.ID || task.AgentConfigDir != account.ConfigDir ||
		task.AgentModel != "opus" || task.AgentEffort != "high" {
		t.Fatalf("template defaults = %q/%q model %q effort %q",
			task.AgentAccount, task.AgentConfigDir, task.AgentModel, task.AgentEffort)
	}
}
