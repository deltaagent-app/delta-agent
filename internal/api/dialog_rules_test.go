package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// The human writes a project's auto-answer rules; an agent's run token may
// read them but never create, change or delete one.
func TestDialogRuleEndpoints(t *testing.T) {
	const human = "operator-token"
	const agent = "plt_run_agent-token"
	srv, _, st := newPhase4Server(t, Options{Token: human}, nil)
	c := http.DefaultClient
	repo := t.TempDir()
	var project model.Project
	code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/projects",
		map[string]any{"runs_in": "host", "name": "Atlas", "path": repo}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create project = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &project)
	liveRunWithToken(t, st, project.ID, repo, "tsk_agent", agent)
	scoped := "?project_id=" + project.ID

	// A rule belongs to a project.
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/dialog-rules",
		map[string]any{"kind": "command", "pattern": "go test ./..."}, bearer(human)); code != http.StatusBadRequest {
		t.Fatalf("unfiled rule = %d %s", code, raw)
	}
	var rule model.DialogRule
	code, _, raw = doRequest(t, c, http.MethodPost, srv.URL+"/api/dialog-rules"+scoped,
		map[string]any{"kind": "command", "match": "prefix", "pattern": "go test", "note": "unit tests"}, bearer(human))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	_ = json.Unmarshal(raw, &rule)
	if rule.ID == "" || rule.ProjectID != project.ID || rule.Match != "prefix" || !rule.Enabled || rule.Uses != 0 {
		t.Fatalf("rule = %+v", rule)
	}
	if code, _, raw := doRequest(t, c, http.MethodPost, srv.URL+"/api/dialog-rules"+scoped,
		map[string]any{"kind": "command", "match": "prefix", "pattern": "cd web &&"}, bearer(human)); code != http.StatusBadRequest {
		t.Fatalf("prefix with an operator = %d %s", code, raw)
	}

	// The agent reads them, as the human does.
	for _, token := range []string{human, agent} {
		code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/dialog-rules"+scoped, nil, bearer(token))
		var list struct {
			Rules []model.DialogRule `json:"rules"`
		}
		_ = json.Unmarshal(raw, &list)
		if code != http.StatusOK || len(list.Rules) != 1 || list.Rules[0].ID != rule.ID {
			t.Fatalf("list as %s = %d %s", token, code, raw)
		}
	}

	// It writes none.
	for _, w := range []struct{ method, path string }{
		{http.MethodPost, "/api/dialog-rules" + scoped},
		{http.MethodPatch, "/api/dialog-rules/" + rule.ID},
		{http.MethodDelete, "/api/dialog-rules/" + rule.ID},
	} {
		body := map[string]any{"kind": "command", "match": "prefix", "pattern": "rm", "enabled": true}
		code, _, raw := doRequest(t, c, w.method, srv.URL+w.path, body, bearer(agent))
		if code != http.StatusForbidden || decodeErr(t, raw).Error.Code != "human_gate" {
			t.Fatalf("%s %s with a run token = %d %s", w.method, w.path, code, raw)
		}
	}

	code, _, raw = doRequest(t, c, http.MethodPatch, srv.URL+"/api/dialog-rules/"+rule.ID,
		map[string]any{"enabled": false}, bearer(human))
	var patched model.DialogRule
	_ = json.Unmarshal(raw, &patched)
	if code != http.StatusOK || patched.Enabled || patched.Pattern != "go test" {
		t.Fatalf("patch = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodDelete, srv.URL+"/api/dialog-rules/"+rule.ID, nil, bearer(human)); code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, raw)
	}
	if code, _, raw := doRequest(t, c, http.MethodGet, srv.URL+"/api/dialog-rules/"+rule.ID, nil, bearer(human)); code != http.StatusNotFound {
		t.Fatalf("get deleted = %d %s", code, raw)
	}
}
