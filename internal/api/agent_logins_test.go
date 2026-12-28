package api

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestAgentLoginEndpoints(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	srv, _ := testServer(t)
	const token = "sk-ant-oat01-ApiTestToken0123456789abcdefghijklmnopq"
	var listed struct {
		Accounts []model.AgentLogin `json:"accounts"`
	}
	if code := doJSON(t, http.MethodGet, srv.URL+"/api/agent-logins", nil, &listed); code != http.StatusOK ||
		len(listed.Accounts) == 0 || listed.Accounts[0].Kind != "claude" || listed.Accounts[0].Method != "" ||
		len(listed.Accounts[0].Runtimes) == 0 {
		t.Fatalf("initial = %d %+v", code, listed.Accounts)
	}
	var saved model.AgentLogin
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-logins", map[string]string{
		"kind": "claude", "account": "default", "method": "oauth_token", "value": token,
	}, &saved); code != http.StatusOK || saved.Method != model.LoginOAuthToken || saved.UpdatedAt == nil {
		t.Fatalf("set = %d %+v", code, saved)
	}
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-logins", map[string]string{
		"kind": "claude", "account": "default", "method": "api_key", "value": token,
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("a token stored as a key = %d, want 400", code)
	}
	resp, err := http.Get(srv.URL + "/api/agent-logins")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), token) || !strings.Contains(string(body), `"method":"oauth_token"`) {
		t.Fatalf("list body = %s", body)
	}
	if code := doJSON(t, http.MethodDelete, srv.URL+"/api/agent-logins?kind=claude&account=default", nil, nil); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	if code := doJSON(t, http.MethodDelete, srv.URL+"/api/agent-logins?kind=claude&account=default", nil, nil); code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", code)
	}

	// OpenCode's Mistral key is the account "mistral" of opencode.
	const mistralKey = "ApiTestMistralKey0123456789abcde"
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-logins", map[string]string{
		"kind": "opencode", "account": "mistral", "method": "api_key", "value": mistralKey,
	}, &saved); code != http.StatusOK || saved.Account != "mistral" || saved.Method != model.LoginAPIKey {
		t.Fatalf("set mistral = %d %+v", code, saved)
	}
	if code := doJSON(t, http.MethodPut, srv.URL+"/api/agent-logins", map[string]string{
		"kind": "opencode", "account": "", "method": "api_key", "value": mistralKey,
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("a key for OpenCode itself = %d, want 400", code)
	}
	if code := doJSON(t, http.MethodDelete, srv.URL+"/api/agent-logins?kind=opencode&account=mistral", nil, nil); code != http.StatusOK {
		t.Fatalf("delete mistral = %d", code)
	}
}
