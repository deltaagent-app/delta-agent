package api

import (
	"net/http"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// Model preferences over HTTP: one person's own, in projects they open, and
// closed to an agent's run token.
func TestModelPreferencesArePersonal(t *testing.T) {
	w := newMembershipWorld(t)
	const path = "/api/me/model-preferences"
	list := func(p *person) orchestrator.ModelPreferencesView {
		t.Helper()
		var v orchestrator.ModelPreferencesView
		if code, raw := p.do(http.MethodGet, path, nil, &v); code != http.StatusOK || len(v.Subscriptions) == 0 {
			t.Fatalf("list = %d %s", code, raw)
		}
		return v
	}
	save := func(p *person, body map[string]any) model.ModelPreferences {
		t.Helper()
		var out model.ModelPreferences
		if code, raw := p.do(http.MethodPut, path, body, &out); code != http.StatusOK {
			t.Fatalf("save = %d %s", code, raw)
		}
		return out
	}
	set := func(scope, id string, more map[string]any) map[string]any {
		body := map[string]any{"scope": scope, "scope_id": id}
		for k, v := range more {
			body[k] = v
		}
		return body
	}
	blockOpus := map[string]any{"blocked_families": []string{"claude-opus"}, "blocked_models": []string{"claude-agent/claude-haiku-5-5[1m]"}}
	first := save(w.bob, set("everywhere", "", blockOpus))
	if first.Revision != 1 || first.Plans != nil || len(first.BlockedModels) != 1 || first.BlockedModels[0] != "claude-haiku-5-5" {
		t.Fatalf("saved %+v", first)
	}
	save(w.bob, set("project", w.atlas.ID, map[string]any{"families": []string{"claude-sonnet"}}))
	save(w.ada, set("project", w.borealis.ID, map[string]any{"plans": []map[string]any{{"kind": "claude", "account": "default"}}}))
	if b, a, c := list(w.bob), list(w.ada), list(w.cy); len(b.Settings) != 2 || len(a.Settings) != 1 || len(c.Settings) != 0 {
		t.Fatalf("bob %+v, ada %+v, cy %+v", b.Settings, a.Settings, c.Settings)
	}

	w.bob.wantRefused(http.MethodPut, path, set("everywhere", "", blockOpus), http.StatusConflict, "model_preferences_changed")
	w.bob.wantRefused(http.MethodPut, path, set("everywhere", "", map[string]any{"revision": 1, "blocked_models": []string{"opus"}}), http.StatusBadRequest, "invalid_input")
	w.bob.wantRefused(http.MethodPut, path, set("everywhere", "", map[string]any{"owner": "x"}), http.StatusBadRequest, "invalid_json")
	w.bob.wantRefused(http.MethodPut, path, set("project", w.borealis.ID, nil), http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodGet, path+"/effective?project="+w.borealis.ID, nil, http.StatusForbidden, "project_forbidden")
	w.ada.wantRefused(http.MethodPut, path, set("project", "prj_none", nil), http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodPut, path, set("agent", "tag_none", nil), http.StatusNotFound, "not_found")

	var e orchestrator.EffectivePreferences
	if code, raw := w.bob.do(http.MethodGet, path+"/effective?project="+w.atlas.ID, nil, &e); code != http.StatusOK ||
		e.FamiliesScope == nil || e.FamiliesScope.Scope != model.PreferenceProject || len(e.Families) != 1 || e.PlansScope != nil ||
		len(e.Blocks) != 2 || e.Blocks[0].Family != "claude-opus" || e.Blocks[0].Scope != model.PreferenceEverywhere {
		t.Fatalf("effective = %d %s", code, raw)
	}

	// The model menu marks Bob's blocks for Bob alone.
	marked := func(p bodyRequester) int {
		t.Helper()
		var menu orchestrator.AgentModels
		if code, raw := p.do(http.MethodGet, "/api/agents/claude/models", nil, &menu); code != http.StatusOK || len(menu.Models) == 0 {
			t.Fatalf("menu = %d %s", code, raw)
		}
		n := 0
		for _, m := range menu.Models {
			if m.Blocked != nil {
				n++
			}
		}
		return n
	}
	if marked(w.bob) == 0 || marked(w.ada) != 0 {
		t.Errorf("marked %d for Bob and %d for Ada", marked(w.bob), marked(w.ada))
	}

	// Bob's agent: it reads and writes nobody's settings, sees no marks, and
	// cannot name the model he blocked.
	body := map[string]any{"prompt": "lead", "repo_path": w.atlas.Path, "project_id": w.atlas.ID, "agent_kind": "claude",
		"agent_model": "opus", "autostart": false}
	if code, raw := w.bob.do(http.MethodPost, "/api/tasks", body, nil); code != http.StatusCreated {
		t.Fatalf("a person's own pick = %d %s", code, raw)
	}
	agent := w.atlasAgent(t)
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, path}, {http.MethodPut, path}, {http.MethodGet, path + "/effective"},
	} {
		agent.wantRefused(r.method, r.path, set("everywhere", "", nil), http.StatusForbidden, "human_gate")
	}
	if n := marked(agent); n != 0 {
		t.Errorf("%d models marked for an agent", n)
	}
	agent.wantRefused(http.MethodPost, "/api/tasks", body, http.StatusConflict, "blocked_by_preferences")
	body["agent_model"] = "claude-sonnet-5-5"
	if code, raw := agent.do(http.MethodPost, "/api/tasks", body, nil); code != http.StatusCreated {
		t.Errorf("an agent naming another = %d %s", code, raw)
	}
}
