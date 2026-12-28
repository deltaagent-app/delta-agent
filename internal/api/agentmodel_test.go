package api

import (
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestAgentModelsRoute(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "settings.json"), []byte(`{"model":"sonnet","effortLevel":"low"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "settings.json"),
		[]byte(`{"model":"opus[1m]","modelSettings":{"claude-opus-5-5":{"effortLevel":"xhigh"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, _ := testServer(t)

	var models orchestrator.AgentModels
	if code := doJSON(t, "GET", srv.URL+"/api/agents/claude/models", nil, &models); code != 200 {
		t.Fatalf("claude models status = %d", code)
	}
	if models.Kind != "claude" || len(models.Models) == 0 || len(models.Efforts) != 5 {
		t.Fatalf("claude models = %+v", models)
	}
	// The top-level effortLevel is ignored by Claude Code, so it is not a default.
	if models.DefaultModel != "sonnet" || models.DefaultEffort != "" {
		t.Fatalf("claude defaults = %q/%q", models.DefaultModel, models.DefaultEffort)
	}

	var account model.ClaudeAccount
	if code := doJSON(t, "POST", srv.URL+"/api/claude/accounts",
		map[string]any{"label": "Work", "config_dir": workDir}, &account); code != 201 && code != 200 {
		t.Fatalf("create account status = %d", code)
	}
	var work orchestrator.AgentModels
	if code := doJSON(t, "GET", srv.URL+"/api/agents/claude/models?account="+account.ID, nil, &work); code != 200 {
		t.Fatalf("work models status = %d", code)
	}
	if work.DefaultModel != "opus[1m]" || work.ModelEfforts["claude-opus-5-5"] != "xhigh" {
		t.Fatalf("work defaults = %+v", work)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/agents/claude/models?account=cacct_missing", nil, nil); code != 400 {
		t.Fatalf("unknown account status = %d, want 400", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/agents/nope/models", nil, nil); code != 404 {
		t.Fatalf("unknown kind status = %d, want 404", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/agents/opencode/models?project=prj_missing", nil, nil); code != 404 {
		t.Fatalf("unknown OpenCode project status = %d, want 404", code)
	}
}

func TestTemplateAgentModelValidation(t *testing.T) {
	srv, _ := testServer(t)
	body := map[string]any{"name": "T", "prompt": "p", "agent_model": "opus"}
	if code := doJSON(t, "POST", srv.URL+"/api/templates", body, nil); code != 400 {
		t.Fatalf("model without kind status = %d, want 400", code)
	}
	body["agent_kind"] = "claude"
	body["agent_effort"] = "max"
	var tpl model.Template
	if code := doJSON(t, "POST", srv.URL+"/api/templates", body, &tpl); code != 201 && code != 200 {
		t.Fatalf("create template status = %d", code)
	}
	if tpl.AgentModel != "opus" || tpl.AgentEffort != "max" {
		t.Fatalf("template = %+v", tpl)
	}
	var got model.Template
	if code := doJSON(t, "GET", srv.URL+"/api/templates/"+tpl.ID, nil, &got); code != 200 || got.AgentModel != "opus" {
		t.Fatalf("read back = %d %+v", code, got)
	}
}
