package api

import (
	"net/http"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestClaudeAccountsAndTaskSelection(t *testing.T) {
	srv, _ := testServer(t)

	var initial struct {
		Accounts []model.ClaudeAccount `json:"accounts"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/claude/accounts", nil, &initial); code != http.StatusOK {
		t.Fatalf("list accounts status = %d", code)
	}
	if len(initial.Accounts) != 1 || !initial.Accounts[0].Default {
		t.Fatalf("initial accounts = %+v", initial.Accounts)
	}

	dir := t.TempDir()
	var created model.ClaudeAccount
	body := map[string]any{"label": "Work", "config_dir": dir}
	if code := doJSON(t, "POST", srv.URL+"/api/claude/accounts", body, &created); code != http.StatusCreated {
		t.Fatalf("create account status = %d", code)
	}
	if created.ID == "" || created.Label != "Work" || created.ConfigDir != dir || created.Default {
		t.Fatalf("created account = %+v", created)
	}

	// Several Claude accounts may share one config directory.
	var shared model.ClaudeAccount
	if code := doJSON(t, "POST", srv.URL+"/api/claude/accounts", body, &shared); code != http.StatusCreated {
		t.Fatalf("shared config dir account status = %d, want 201", code)
	}
	if shared.ID == "" || shared.ID == created.ID || shared.ConfigDir != dir {
		t.Fatalf("shared account = %+v, want a distinct account in %q", shared, dir)
	}

	var task model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt":        "use the work account",
		"repo_path":     t.TempDir(),
		"agent_kind":    "claude",
		"agent_account": created.ID,
		"autostart":     false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task status = %d", code)
	}
	if task.AgentAccount != created.ID || task.AgentConfigDir != dir {
		t.Fatalf("task account = %q dir = %q, want %q/%q",
			task.AgentAccount, task.AgentConfigDir, created.ID, dir)
	}

	if code := doJSON(t, "DELETE", srv.URL+"/api/claude/accounts/default", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("delete default status = %d, want 400", code)
	}
	if code := doJSON(t, "DELETE", srv.URL+"/api/claude/accounts/"+created.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete account status = %d", code)
	}

	var after struct {
		Accounts []model.ClaudeAccount `json:"accounts"`
	}
	if code := doJSON(t, "GET", srv.URL+"/api/claude/accounts", nil, &after); code != http.StatusOK {
		t.Fatalf("list after delete status = %d", code)
	}
	if len(after.Accounts) != 2 || !after.Accounts[0].Default || after.Accounts[1].ID != shared.ID {
		t.Fatalf("accounts after delete = %+v, want default and the shared-dir account", after.Accounts)
	}
	if code := doJSON(t, "DELETE", srv.URL+"/api/claude/accounts/"+shared.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete shared account status = %d", code)
	}
	if code := doJSON(t, "GET", srv.URL+"/api/claude/accounts", nil, &after); code != http.StatusOK {
		t.Fatalf("list after second delete status = %d", code)
	}
	if len(after.Accounts) != 1 || !after.Accounts[0].Default {
		t.Fatalf("accounts after second delete = %+v", after.Accounts)
	}
}

func TestAgentBillingEndpoints(t *testing.T) {
	srv, _ := testServer(t)
	var listed struct {
		Accounts []model.AgentBilling `json:"accounts"`
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/agent-billing", nil, &listed); code != http.StatusOK ||
		len(listed.Accounts) == 0 || listed.Accounts[0].Kind != "claude" ||
		listed.Accounts[0].Account != "default" || listed.Accounts[0].Billing != "" {
		t.Fatalf("initial billing = %d %+v", code, listed.Accounts)
	}
	var saved model.AgentBilling
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-billing", map[string]string{
		"kind": "claude", "account": "default", "billing": "subscription",
	}, &saved); code != http.StatusOK || saved.Billing != model.BillingSubscription || saved.UpdatedAt == nil {
		t.Fatalf("set billing = %d %+v", code, saved)
	}
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-billing", map[string]string{
		"kind": "claude", "account": "default", "billing": "free",
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("unknown billing mode = %d, want 400", code)
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/agent-billing", nil, &listed); code != http.StatusOK ||
		listed.Accounts[0].Billing != model.BillingSubscription {
		t.Fatalf("billing after save = %d %+v", code, listed.Accounts)
	}
}

func TestConfigLessClaudeAccountEndpoints(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := testServer(t)

	// A config-less account needs a label; the label stands in for the
	// missing directory name.
	var fail map[string]any
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/claude/accounts", map[string]any{
		"label": " ", "config_dir": "",
	}, &fail); code != http.StatusBadRequest {
		t.Fatalf("create without label = %d, want 400", code)
	}

	var created model.ClaudeAccount
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/claude/accounts", map[string]any{
		"label": "Shared", "config_dir": "",
	}, &created); code != http.StatusCreated {
		t.Fatalf("create config-less account = %d, want 201", code)
	}
	if created.ID == "" || created.Label != "Shared" || created.ConfigDir != "" || created.SignedIn {
		t.Fatalf("created = %+v, want empty config_dir and not signed in", created)
	}

	const key = "sk-ant-api03-ConfigLessApiKey0123456789abcdefgh"
	var login model.AgentLogin
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-logins", map[string]string{
		"kind": "claude", "account": created.ID, "method": "api_key", "value": key,
	}, &login); code != http.StatusOK || login.Method != model.LoginAPIKey {
		t.Fatalf("set held sign-in = %d %+v, want 200", code, login)
	}

	var list struct {
		Accounts []model.ClaudeAccount `json:"accounts"`
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/claude/accounts", nil, &list); code != http.StatusOK {
		t.Fatalf("list accounts = %d", code)
	}
	if len(list.Accounts) != 2 || !list.Accounts[0].Default || list.Accounts[1].ID != created.ID ||
		list.Accounts[1].ConfigDir != "" || !list.Accounts[1].SignedIn {
		t.Fatalf("accounts = %+v, want the config-less account signed in", list.Accounts)
	}

	var task model.TaskView
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/tasks", map[string]any{
		"prompt": "use the stored sign-in", "repo_path": t.TempDir(),
		"agent_kind": "claude", "agent_account": created.ID, "autostart": false,
	}, &task); code != http.StatusCreated {
		t.Fatalf("create task = %d, want 201", code)
	}
	if task.AgentAccount != created.ID || task.AgentConfigDir != "" {
		t.Fatalf("task account = %q, dir = %q; want %q and empty", task.AgentAccount, task.AgentConfigDir, created.ID)
	}

	var logins struct {
		Accounts []model.AgentLogin `json:"accounts"`
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/agent-logins", nil, &logins); code != http.StatusOK {
		t.Fatalf("list logins = %d", code)
	}
	found := false
	for _, entry := range logins.Accounts {
		if entry.Kind == "claude" && entry.Account == created.ID {
			found = true
			if entry.Method != model.LoginAPIKey || len(entry.Runtimes) == 0 ||
				entry.Runtimes[0].Source != model.LoginSourcePlatform || !entry.Runtimes[0].SignedIn {
				t.Fatalf("config-less login = %+v, want platform sign-in", entry)
			}
		}
	}
	if !found {
		t.Fatalf("logins = %+v, want the config-less account", logins.Accounts)
	}

	if code := doJSON(t, http.MethodDelete, srv.URL+"/api/claude/accounts/"+created.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete config-less account = %d", code)
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/agent-logins", nil, &logins); code != http.StatusOK {
		t.Fatalf("list logins after delete = %d", code)
	}
	for _, entry := range logins.Accounts {
		if entry.Kind == "claude" && entry.Account == created.ID {
			t.Fatalf("removed account still has a sign-in row: %+v", entry)
		}
	}
}

// An account without a config directory can be given one later, once.
func TestSetClaudeAccountFolderEndpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := testServer(t)
	var created model.ClaudeAccount
	if code := doJSON(t, http.MethodPost, srv.URL+"/api/claude/accounts", map[string]any{"label": "Work"}, &created); code != http.StatusCreated {
		t.Fatalf("create = %d", code)
	}
	dir := t.TempDir()
	put := func(id, dir string, out any) int {
		return doJSON(t, http.MethodPut, srv.URL+"/api/claude/accounts/"+id+"/folder", map[string]any{"config_dir": dir}, out)
	}
	for name, tc := range map[string]struct {
		id, dir string
		want    int
	}{
		"missing folder":  {created.ID, filepath.Join(dir, "missing"), http.StatusBadRequest},
		"no folder":       {created.ID, " ", http.StatusBadRequest},
		"default account": {"default", dir, http.StatusBadRequest},
		"unknown account": {"cacct_unknown", dir, http.StatusNotFound},
	} {
		if code := put(tc.id, tc.dir, nil); code != tc.want {
			t.Errorf("%s = %d, want %d", name, code, tc.want)
		}
	}
	var updated model.ClaudeAccount
	if code := put(created.ID, dir, &updated); code != http.StatusOK || updated.ConfigDir != dir || updated.Label != "Work" {
		t.Fatalf("set folder = %d %+v", code, updated)
	}
	if code := put(created.ID, t.TempDir(), nil); code != http.StatusConflict {
		t.Fatalf("a second folder = %d, want 409", code)
	}
}
