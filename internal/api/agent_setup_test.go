package api

import (
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// TestOldAgentSetupEndpoints: Project setup proposed named agents. Its old
// sessions can be read and discarded; starting or approving one is refused.
func TestOldAgentSetupEndpoints(t *testing.T) {
	srv, _, st := testServerWithHerdr(t)
	var project model.Project
	if code := doJSON(t, "POST", srv.URL+"/api/projects", map[string]any{"runs_in": "host", "name": "Atlas", "path": t.TempDir()}, &project); code != http.StatusCreated {
		t.Fatalf("create project status = %d", code)
	}

	var current struct {
		Setup *model.AgentSetup `json:"setup"`
	}
	if code := doJSONProject(t, "GET", srv.URL+"/api/agent-setups/current", project.ID, nil, &current); code != http.StatusOK || current.Setup != nil {
		t.Fatalf("fresh project setup = %d %+v", code, current.Setup)
	}

	old, err := st.CreateAgentSetup(t.Context(), model.AgentSetup{
		ID: "set_old", ProjectID: project.ID, TaskID: "tsk_scan", Status: model.AgentSetupProposed,
		Proposals: []model.AgentProposal{{Key: "backend", Name: "Backend engineer", Instructions: "Keep it simple."}},
	})
	if err != nil {
		t.Fatalf("store old setup: %v", err)
	}
	for _, path := range []string{"/api/agent-setups", "/api/agent-setups/" + old.ID + "/apply"} {
		var body errBody
		if code := doJSONProject(t, "POST", srv.URL+path, project.ID, map[string]any{}, &body); code != http.StatusBadRequest ||
			!strings.Contains(body.Error.Message, "Agent mode") {
			t.Fatalf("%s = %d %+v, want 400 that names Agent mode", path, code, body)
		}
	}
	var got model.AgentSetup
	if code := doJSON(t, "GET", srv.URL+"/api/agent-setups/"+old.ID, nil, &got); code != http.StatusOK ||
		len(got.Proposals) != 1 || got.Proposals[0].Instructions != "Keep it simple." {
		t.Fatalf("get = %d %+v", code, got)
	}
	var discarded model.AgentSetup
	if code := doJSON(t, "POST", srv.URL+"/api/agent-setups/"+old.ID+"/discard", nil, &discarded); code != http.StatusOK ||
		discarded.Status != model.AgentSetupDiscarded {
		t.Fatalf("discard = %d %+v", code, discarded)
	}
}
