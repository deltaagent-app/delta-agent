package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestAgentAccountsEndpoints(t *testing.T) {
	srv, _ := testServer(t)
	var listed struct {
		Accounts []model.AgentAccount `json:"accounts"`
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/agent-accounts", nil, &listed); code != http.StatusOK ||
		len(listed.Accounts) == 0 || listed.Accounts[0].Kind != "claude" ||
		listed.Accounts[0].Account != "default" ||
		listed.Accounts[0].DefaultAgentKind != "claude" {
		t.Fatalf("initial accounts = %d %+v", code, listed.Accounts)
	}
	var saved model.AgentAccount
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-accounts", map[string]string{
		"kind": "codex", "account": "", "default_agent_kind": "opencode",
	}, &saved); code != http.StatusOK || saved.DefaultAgentKind != "opencode" || saved.UpdatedAt == nil {
		t.Fatalf("set codex default = %d %+v", code, saved)
	}
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-accounts", map[string]string{
		"kind": "codex", "account": "", "default_agent_kind": "claude",
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("invalid platform = %d, want 400", code)
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/agent-accounts", nil, &listed); code != http.StatusOK {
		t.Fatalf("list after save = %d", code)
	}
	found := false
	for _, a := range listed.Accounts {
		if a.Kind == "codex" && a.Account == "" {
			found = a.DefaultAgentKind == "opencode"
		}
	}
	if !found {
		t.Fatalf("codex default not updated: %+v", listed.Accounts)
	}
}

func TestAgentAccountDefaultsAreAdminOnly(t *testing.T) {
	_, ada, bob, cy := teamServer(t)
	var listed struct {
		Accounts []model.AgentAccount `json:"accounts"`
	}
	if code, raw := cy.do(http.MethodGet, "/api/agent-accounts", nil, &listed); code != http.StatusOK || len(listed.Accounts) == 0 {
		t.Fatalf("viewer lists agent accounts = %d %s", code, raw)
	}
	body := map[string]any{"kind": "codex", "account": "", "default_agent_kind": "opencode"}
	bob.wantRefused(http.MethodPut, "/api/agent-accounts", body, http.StatusForbidden, "role_forbidden")
	cy.wantRefused(http.MethodPut, "/api/agent-accounts", body, http.StatusForbidden, "role_forbidden")
	var saved model.AgentAccount
	if code, raw := ada.do(http.MethodPut, "/api/agent-accounts", body, &saved); code != http.StatusOK || saved.DefaultAgentKind != "opencode" {
		t.Fatalf("admin sets agent default = %d %s", code, raw)
	}
}
