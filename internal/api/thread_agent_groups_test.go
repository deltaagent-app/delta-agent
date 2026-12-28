package api

import (
	"net/http"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// Groups of agents over HTTP: each person sees and changes only their own,
// whatever their role, and only their own agents go in.
func TestThreadAgentGroupsArePrivate(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/thread-agent-groups"
	call := func(p *person, method, path string, body map[string]any, want int, out any) {
		t.Helper()
		if code, raw := p.do(method, path, body, out); code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, code, raw, want)
		}
	}
	names := func(p *person) []string {
		t.Helper()
		var list struct{ Groups []model.ThreadAgentGroup }
		call(p, http.MethodGet, path, nil, http.StatusOK, &list)
		out := []string{}
		for _, g := range list.Groups {
			out = append(out, g.Name)
		}
		return out
	}
	var his, hers model.ThreadAgent
	call(w.bob, http.MethodPost, "/api/thread-agents", map[string]any{"name": "His"}, http.StatusCreated, &his)
	call(w.ada, http.MethodPost, "/api/thread-agents", map[string]any{"name": "Hers"}, http.StatusCreated, &hers)

	var launch, ops model.ThreadAgentGroup
	call(w.bob, http.MethodPost, path, map[string]any{"name": "Launch", "agent_ids": []string{his.ID}}, http.StatusCreated, &launch)
	call(w.bob, http.MethodPost, path, map[string]any{"name": "Ops"}, http.StatusCreated, &ops)
	if !slices.Equal(launch.AgentIDs, []string{his.ID}) || ops.AgentIDs == nil {
		t.Fatalf("created %+v, %+v", launch, ops)
	}
	call(w.bob, http.MethodPatch, path+"/"+ops.ID, map[string]any{"position": 0}, http.StatusOK, nil)
	if got := names(w.bob); !slices.Equal(got, []string{"Ops", "Launch"}) {
		t.Fatalf("bob's groups %v", got)
	}

	// An admin gets no further than anyone else; a viewer reads only.
	if got := names(w.ada); len(got) != 0 {
		t.Fatalf("ada sees %v", got)
	}
	own := path + "/" + launch.ID
	w.ada.wantRefused(http.MethodPatch, own, map[string]any{"name": "Mine"}, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodDelete, own, nil, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodPost, path, map[string]any{"name": "Theirs", "agent_ids": []string{his.ID}}, http.StatusNotFound, "not_found")
	w.bob.wantRefused(http.MethodPatch, own, map[string]any{"agent_ids": []string{his.ID, hers.ID}}, http.StatusNotFound, "not_found")
	if got := names(w.cy); len(got) != 0 {
		t.Fatalf("cy sees %v", got)
	}
	w.cy.wantRefused(http.MethodPost, path, map[string]any{"name": "C"}, http.StatusForbidden, "role_forbidden")

	w.bob.wantRefused(http.MethodPost, path, map[string]any{"name": "ops"}, http.StatusConflict, "duplicate_name")
	w.bob.wantRefused(http.MethodPatch, own, map[string]any{}, http.StatusBadRequest, "invalid_input")
	w.bob.wantRefused(http.MethodPost, path, map[string]any{"name": "X", "owner": "usr"}, http.StatusBadRequest, "invalid_json")

	call(w.bob, http.MethodDelete, own, nil, http.StatusOK, nil)
	var agents struct{ Agents []model.ThreadAgent }
	call(w.bob, http.MethodGet, "/api/thread-agents", nil, http.StatusOK, &agents)
	if got := names(w.bob); !slices.Equal(got, []string{"Ops"}) || len(agents.Agents) != 1 {
		t.Fatalf("after deleting a group: groups %v, agents %+v", got, agents.Agents)
	}
}
