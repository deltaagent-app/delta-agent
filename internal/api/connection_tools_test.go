package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/mcp/mcptest"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The tools of a connection over HTTP: an admin sets them, an agent never; a
// sandboxed task's token reaches those of its own task, in Read only too, and
// no answer holds the connection's token.
func TestConnectionToolRoutes(t *testing.T) {
	const human, agent, other, secret = "operator-token", "plt_run_agent", "plt_run_other", "tok-of-notes-123"
	tools := mcptest.New(t, secret, mcptest.Tool{Name: "list", ReadOnly: true, Result: "listed"}, mcptest.Tool{Name: "drop", Result: "dropped"})
	srv, orch, st := newPhase4Server(t, Options{Token: human}, nil)
	ctx, repo := t.Context(), t.TempDir()
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	text := func(s string) *string { return &s }
	conn, err := orch.CreateConnection(ctx, orchestrator.ConnectionInput{Name: text("notes"), Kind: text("mcp"), Transport: text("http"),
		URL: text(tools.URL), Headers: map[string]*string{"Authorization": text("Bearer " + secret)}})
	if err != nil {
		t.Fatal(err)
	}
	stats, err := orch.CreateConnection(ctx, orchestrator.ConnectionInput{Name: text("stats"), Kind: text("api"), Env: map[string]*string{"STATS_KEY": text("k-987654")}})
	if err != nil {
		t.Fatal(err)
	}
	liveRunWithToken(t, st, project.ID, repo, "tsk_box", agent)
	liveRunWithToken(t, st, project.ID, repo, "tsk_other", other)
	sandbox := func(task, rule, mode string) {
		t.Helper()
		if err := st.SetRunSandbox(ctx, "run_"+task, &model.SandboxRecipe{Version: model.SandboxRecipeVersion, Mode: mode,
			Tools: model.SandboxRule{Want: rule, Now: rule}, API: model.SandboxRule{Want: model.SandboxTask, Now: model.SandboxTask}}); err != nil {
			t.Fatal(err)
		}
	}
	do := func(token, method, path string, body any) (int, http.Header, string) {
		t.Helper()
		code, h, raw := doRequest(t, http.DefaultClient, method, srv.URL+path, body, bearer(token))
		if strings.Contains(string(raw), secret) {
			t.Errorf("%s %s answers the token: %s", method, path, raw)
		}
		return code, h, string(raw)
	}
	settings := "/api/projects/" + project.ID + "/connections/" + conn.ID + "/tools"
	route := "/api/tasks/tsk_box/mcp/" + conn.ID
	call := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "list"}}

	// Before a person read the list there is nothing to set.
	var list orchestrator.ConnectionToolList
	if code := doJSONAs(t, human, http.MethodGet, srv.URL+settings, nil, &list); code != http.StatusOK || len(list.Tools) != 0 {
		t.Errorf("before = %d %+v", code, list)
	}
	if code := doJSONAs(t, human, http.MethodPost, srv.URL+settings+"/refresh", map[string]any{}, &list); code != http.StatusOK || len(list.Tools) != 2 {
		t.Fatalf("refresh = %d %+v", code, list)
	}
	seen := map[string]string{}
	for _, tool := range list.Tools {
		seen[tool.Tool] = tool.Seen
	}
	allow := map[string]any{"tools": []map[string]any{{"tool": "list", "reads": true, "setting": "allow", "fingerprint": seen["list"]}}}
	for _, r := range []struct{ method, path string }{{http.MethodPut, settings}, {http.MethodPost, settings + "/refresh"}} {
		if code, _, raw := do(agent, r.method, r.path, allow); code != http.StatusForbidden || !strings.Contains(raw, "human_gate") {
			t.Errorf("an agent's %s %s = %d %s", r.method, r.path, code, raw)
		}
	}
	if code, _, raw := do(human, http.MethodPut, settings, map[string]any{"tools": []map[string]any{{"tool": "list", "setting": "allow", "fingerprint": "old"}}}); code != http.StatusConflict {
		t.Errorf("an old form = %d %s", code, raw)
	}
	if code, _, raw := do(human, http.MethodPut, settings, allow); code != http.StatusOK {
		t.Fatalf("set = %d %s", code, raw)
	}

	// A run outside the sandbox does not go this way.
	if code, _, raw := do(agent, http.MethodPost, route, call); code != http.StatusConflict {
		t.Errorf("without a sandbox = %d %s", code, raw)
	}
	sandbox("tsk_box", model.SandboxReading, model.PermissionReadOnly)
	sandbox("tsk_other", model.SandboxAllButAsk, model.PermissionFull)
	if code, _, raw := do(agent, http.MethodPost, route, call); code != http.StatusOK || !strings.Contains(raw, "listed") {
		t.Errorf("Read only, a tool that reads = %d %s", code, raw)
	}
	call["params"] = map[string]any{"name": "drop"}
	if code, _, raw := do(agent, http.MethodPost, route, call); code != http.StatusOK || !strings.Contains(raw, `"isError":true`) {
		t.Errorf("Read only, another tool = %d %s", code, raw)
	}
	if code, _, raw := do(agent, http.MethodPost, route, []any{call, call}); !strings.Contains(raw, "-32600") {
		t.Errorf("a batch = %d %s", code, raw)
	}
	if code, _, _ := do(agent, http.MethodGet, route, nil); code != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d", code)
	}
	for name, token := range map[string]string{"another task": other, "a person": human} {
		if code, _, raw := do(token, http.MethodPost, route, call); code != http.StatusForbidden && code != http.StatusConflict {
			t.Errorf("%s = %d %s", name, code, raw)
		}
	}
	// The gateway of another task refuses the token outright.
	gateway := httptest.NewServer(NewWithOptions(orch, nil, "test", Options{Token: human, UI: testUI}).ContainerHandler("tsk_other"))
	defer gateway.Close()
	if code, _, raw := doRequest(t, http.DefaultClient, http.MethodPost, gateway.URL+route, call, bearer(agent)); code != http.StatusForbidden || errCode(raw) != "task_scope" {
		t.Errorf("another task's gateway = %d %s", code, raw)
	}
	if got := tools.Calls(); len(got) != 1 {
		t.Errorf("the server got %+v", got)
	}

	// An API connection: its value is the task's own, and is not kept.
	value := func(task string) string {
		return "/api/tasks/" + task + "/connections/" + stats.Name + "/values/STATS_KEY"
	}
	if code, _, raw := do(agent, http.MethodGet, value("tsk_box"), nil); code != http.StatusForbidden {
		t.Errorf("Read only reads a value: %d %s", code, raw)
	}
	if code, _, raw := do(agent, http.MethodPost, "/api/tasks/tsk_box/connections/stats/request", map[string]any{"reason": "r"}); code != http.StatusForbidden {
		t.Errorf("Read only asks for a connection: %d %s", code, raw)
	}
	if code, _, raw := do(agent, http.MethodGet, value("tsk_other"), nil); code != http.StatusForbidden || !strings.Contains(raw, "task_scope") {
		t.Errorf("another task's value: %d %s", code, raw)
	}
	code, h, raw := do(other, http.MethodGet, value("tsk_other"), nil)
	if code != http.StatusOK || raw != "k-987654" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("Full auto reads a value: %d %q %v", code, raw, h)
	}
	if code, _, raw := do(human, http.MethodGet, value("tsk_other"), nil); code == http.StatusOK {
		t.Errorf("a person reads a value: %s", raw)
	}
}

// Members see what the tools may do; only admins change it.
func TestConnectionToolRoles(t *testing.T) {
	w := newMembershipWorld(t)
	path := "/api/projects/" + w.atlas.ID + "/connections/con_x/tools"
	if code, raw := w.bob.do(http.MethodPut, path, map[string]any{"tools": []any{}}, nil); code != http.StatusForbidden {
		t.Errorf("a member sets the tools: %d %s", code, raw)
	}
	if code, raw := w.bob.do(http.MethodPost, path+"/refresh", map[string]any{}, nil); code != http.StatusForbidden {
		t.Errorf("a member reads the list anew: %d %s", code, raw)
	}
}
