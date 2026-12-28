package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Setting up agents is for people, each for themselves and only in a project
// they can open.
func TestThreadAgentSetupIsPersonal(t *testing.T) {
	// The job below runs for real: without a sign-in it fails at once and
	// never reaches a provider.
	t.Setenv("HOME", t.TempDir())
	w := newMembershipWorld(t)
	ctx := t.Context()
	agent := w.atlasAgent(t)
	path := "/api/thread-agent-setups/" + w.atlas.ID
	send := func(p *person, method, path string, body any, want int, out any) string {
		t.Helper()
		code, raw := p.do(method, path, body, out)
		if code != want {
			t.Fatalf("%s %s = %d %s, want %d", method, path, code, raw, want)
		}
		return string(raw)
	}

	if raw := send(w.bob, http.MethodGet, path, nil, http.StatusOK, nil); !strings.Contains(raw, `"agents":[]`) || !strings.Contains(raw, `"made":[]`) || !strings.Contains(raw, `"files":[]`) {
		t.Fatalf("an empty setup: %s", raw)
	}
	send(w.bob, http.MethodPatch, path, map[string]any{"answers": map[string]string{"goal": "privategoalneedle"}, "scan": true}, http.StatusOK, nil)
	if raw := send(w.ada, http.MethodGet, path, nil, http.StatusOK, nil); strings.Contains(raw, "needle") {
		t.Fatalf("an admin reads it: %s", raw)
	}
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "", nil}, {http.MethodPatch, "", map[string]any{"scan": true}}, {http.MethodDelete, "", nil},
		{http.MethodPost, "/job", map[string]any{"client_id": "c", "revision": 0}}, {http.MethodPut, "/job", map[string]any{"state": "cancelled"}},
		{http.MethodPost, "/approve", map[string]any{"agents": []string{"tag_x"}}},
	} {
		agent.wantRefused(r.method, path+r.path, r.body, http.StatusForbidden, "human_gate")
		w.bob.wantRefused(r.method, "/api/thread-agent-setups/"+w.borealis.ID+r.path, r.body, http.StatusForbidden, "project_forbidden")
		if r.method != http.MethodGet {
			w.cy.wantRefused(r.method, path+r.path, r.body, http.StatusForbidden, "role_forbidden")
		}
		w.ada.wantRefused(r.method, "/api/thread-agent-setups/prj_none"+r.path, r.body, http.StatusNotFound, "not_found")
	}
	w.bob.wantRefused(http.MethodPatch, path, map[string]any{"project_id": w.borealis.ID}, http.StatusBadRequest, "invalid_json")
	w.bob.wantRefused(http.MethodPut, path+"/job", map[string]any{"state": "pending"}, http.StatusBadRequest, "invalid_input")

	// A job that fails keeps the answers and is dismissed.
	job := map[string]any{"client_id": "c1", "revision": 0}
	send(w.bob, http.MethodPost, path+"/job", job, http.StatusCreated, nil)
	send(w.bob, http.MethodPost, path+"/job", job, http.StatusOK, nil)
	var v model.ThreadAgentSetup
	for until := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		v = model.ThreadAgentSetup{}
		send(w.bob, http.MethodGet, path, nil, http.StatusOK, &v)
		if v.Job == nil || v.Job.State != "pending" || time.Now().After(until) {
			break
		}
	}
	if v.Job == nil || v.Job.State != "failed" || v.Job.Failure == "" || v.Answers.Goal != "privategoalneedle" {
		t.Fatalf("without a sign-in: %+v, %+v", v, v.Job)
	}
	w.bob.wantRefused(http.MethodPost, path+"/job", map[string]any{"client_id": "c2", "revision": 4}, http.StatusConflict, "setup_stale")
	v = model.ThreadAgentSetup{}
	send(w.bob, http.MethodPut, path+"/job", map[string]any{"state": "cancelled"}, http.StatusOK, &v)
	if v.Job != nil {
		t.Fatalf("dismissed: %+v", v.Job)
	}

	// Approving, with a repeat and an agent of nobody's proposal.
	bobID := w.bob.status().User.ID
	if _, _, err := w.st.StartThreadAgentSetup(ctx, bobID, w.atlas.ID, store.ThreadAgentSetupStart{ClientID: "seed", JobID: "job_seed"}); err != nil {
		t.Fatal(err)
	}
	proposed := model.ProposedAgent{ID: "tag_planner", Name: "Planner", Purpose: "Plans.", Instructions: "You plan.", Autonomy: model.AutonomyManage}
	if _, err := w.st.SettleThreadAgentSetup(ctx, bobID, w.atlas.ID, store.ThreadAgentSetupResult{JobID: "job_seed", Agents: []model.ProposedAgent{proposed}}); err != nil {
		t.Fatal(err)
	}
	w.ada.wantRefused(http.MethodPost, path+"/approve", map[string]any{"agents": []string{proposed.ID}}, http.StatusConflict, "setup_stale")
	var res struct {
		Results []threadAgentSetupResult `json:"results"`
	}
	for _, want := range []string{"created", "existing"} {
		res.Results = nil
		send(w.bob, http.MethodPost, path+"/approve", map[string]any{"agents": []string{"tag_none", proposed.ID}}, http.StatusOK, &res)
		if r := res.Results; len(r) != 2 || r[0].Outcome != "failed" || r[0].Error.Code != "setup_stale" || r[0].Agent != nil ||
			r[1].Outcome != want || r[1].Agent == nil || r[1].Agent.ID != proposed.ID || r[1].Agent.Projects[0].Name != "Atlas" {
			t.Fatalf("approve: %+v", r)
		}
	}
	send(w.bob, http.MethodDelete, path, nil, http.StatusOK, nil)
	var list struct {
		Agents []model.ThreadAgent `json:"agents"`
	}
	send(w.bob, http.MethodGet, "/api/thread-agents", nil, http.StatusOK, &list)
	if len(list.Agents) != 1 || list.Agents[0].Shared {
		t.Fatalf("bob's agents after starting over: %+v", list.Agents)
	}
}
