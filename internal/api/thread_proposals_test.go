package api

import (
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

type proposalsResponse struct {
	ProjectID string `json:"project_id"`
	Results   []struct {
		Key     string          `json:"key"`
		Outcome string          `json:"outcome"`
		Issue   *model.IssueRef `json:"issue"`
		Error   *struct {
			Code string `json:"code"`
		} `json:"error"`
	} `json:"results"`
}

func proposalBody(project string, keys ...string) map[string]any {
	var ps []map[string]any
	for _, k := range keys {
		ps = append(ps, map[string]any{"key": k, "title": "Proposal " + k, "description": "Done when " + k + " works.", "priority": 2, "labels": []string{"agent"}})
	}
	return map[string]any{"project_id": project, "proposals": ps}
}

// Filing from a private thread goes through the caller's membership and
// role in the target on every request, accepts only the brief's fields, and
// leaves project readers an issue that leads nowhere private.
func TestFileThreadProposalsGuards(t *testing.T) {
	w := newMembershipWorld(t)
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Release plans"}, http.StatusCreated, &th)
	path := "/api/threads/" + th.ID + "/proposals"
	atlasIssues := func() int {
		t.Helper()
		var list struct{ Issues []model.Issue }
		if code, raw := w.ada.do(http.MethodGet, "/api/issues?project_id="+w.atlas.ID, nil, &list); code != http.StatusOK {
			t.Fatalf("list = %d %s", code, raw)
		}
		return len(list.Issues)
	}
	before := atlasIssues()

	// Forged fields refuse the whole request.
	for _, forged := range []map[string]any{
		{"status": "todo"}, {"source": "human"}, {"source_task_id": w.atlasTask},
		{"assignee": "ada"}, {"transcript": "Private needle"}, {"attachments": []string{"a.png"}},
	} {
		body := proposalBody(w.atlas.ID, "k1")
		for k, v := range forged {
			body["proposals"].([]map[string]any)[0][k] = v
		}
		w.bob.wantRefused(http.MethodPost, path, body, http.StatusBadRequest, "invalid_json")
	}
	body := proposalBody(w.atlas.ID, "k1")
	body["status"] = "todo"
	w.bob.wantRefused(http.MethodPost, path, body, http.StatusBadRequest, "invalid_json")
	if n := atlasIssues(); n != before {
		t.Fatalf("a forged request filed: %d issues, want %d", n, before)
	}

	// Filed once, replayed with the same identifier.
	var first, replay proposalsResponse
	if code, raw := w.bob.do(http.MethodPost, path, proposalBody(w.atlas.ID, "k1", "k2"), &first); code != http.StatusOK {
		t.Fatalf("file = %d %s", code, raw)
	}
	if first.ProjectID != w.atlas.ID || len(first.Results) != 2 {
		t.Fatalf("response: %+v", first)
	}
	for _, res := range first.Results {
		if res.Outcome != "created" || res.Issue == nil || res.Issue.Status != model.IssueTriage {
			t.Fatalf("result: %+v", res)
		}
	}
	if code, raw := w.bob.do(http.MethodPost, path, proposalBody(w.atlas.ID, "k1", "k2"), &replay); code != http.StatusOK ||
		replay.Results[0].Outcome != "replayed" || replay.Results[0].Issue.Identifier != first.Results[0].Issue.Identifier ||
		replay.Results[1].Issue.ID != first.Results[1].Issue.ID {
		t.Fatalf("replay = %d %s", code, raw)
	}
	if n := atlasIssues(); n != before+2 {
		t.Fatalf("issues = %d, want %d", n, before+2)
	}
	changed := proposalBody(w.atlas.ID, "k1", "k3")
	changed["proposals"].([]map[string]any)[0]["title"] = "Another title"
	var mixed proposalsResponse
	if code, raw := w.bob.do(http.MethodPost, path, changed, &mixed); code != http.StatusOK ||
		mixed.Results[0].Outcome != "failed" || mixed.Results[0].Error.Code != "proposal_changed" || mixed.Results[0].Issue != nil ||
		mixed.Results[1].Outcome != "created" {
		t.Fatalf("independent outcomes = %d %s", code, raw)
	}

	// A project reader sees an Agent issue and nothing of the thread.
	var detail model.IssueDetail
	if code, raw := w.cy.do(http.MethodGet, "/api/issues/"+first.Results[0].Issue.ID, nil, &detail); code != http.StatusOK {
		t.Fatalf("viewer read = %d %s", code, raw)
	} else if detail.Source != model.IssueSourceAgentThread || detail.SourceTaskID != "" ||
		strings.Contains(string(raw), th.ID) || strings.Contains(string(raw), "Release plans") {
		t.Fatalf("viewer sees: %s", raw)
	}

	// Who may file, checked on every request, replays included.
	w.ada.wantRefused(http.MethodPost, path, proposalBody(w.atlas.ID, "k1"), http.StatusNotFound, "not_found")
	w.cy.wantRefused(http.MethodPost, path, proposalBody(w.atlas.ID, "k1"), http.StatusForbidden, "role_forbidden")
	w.atlasAgent(t).wantRefused(http.MethodPost, path, proposalBody(w.atlas.ID, "k1"), http.StatusForbidden, "human_gate")
	w.bob.wantRefused(http.MethodPost, path, proposalBody(w.borealis.ID, "k9"), http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPost, path, map[string]any{"proposals": proposalBody("", "k9")["proposals"]}, http.StatusForbidden, "project_forbidden")
	w.bob.wantRefused(http.MethodPost, "/api/threads/thr_000000000000000000000000/proposals", proposalBody(w.atlas.ID, "k1"), http.StatusNotFound, "not_found")
	me := w.bob.status().User
	grant := func(projects ...map[string]any) {
		t.Helper()
		if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+me.ID, map[string]any{"all_projects": false, "projects": projects}, nil); code != http.StatusOK {
			t.Fatalf("grant = %d %s", code, raw)
		}
	}
	grant(map[string]any{"project_id": w.atlas.ID, "role": "operator"}, map[string]any{"project_id": w.borealis.ID, "role": "viewer"})
	w.bob.wantRefused(http.MethodPost, path, proposalBody(w.borealis.ID, "k9"), http.StatusForbidden, "role_forbidden")
	grant(map[string]any{"project_id": w.borealis.ID, "role": "viewer"})
	w.bob.wantRefused(http.MethodPost, path, proposalBody(w.atlas.ID, "k1"), http.StatusForbidden, "project_forbidden")
	grant(map[string]any{"project_id": w.atlas.ID, "role": "operator"})

	// The project itself: archived, then Issues off.
	patch := func(fields map[string]any) {
		t.Helper()
		if code, raw := w.ada.do(http.MethodPatch, "/api/projects/"+w.atlas.ID, fields, nil); code != http.StatusOK {
			t.Fatalf("patch project = %d %s", code, raw)
		}
	}
	patch(map[string]any{"archived": true})
	w.bob.wantRefused(http.MethodPost, path, proposalBody(w.atlas.ID, "k1"), http.StatusConflict, "project_archived")
	patch(map[string]any{"archived": false, "modules": map[string]bool{"issues": false}})
	w.bob.wantRefused(http.MethodPost, path, proposalBody(w.atlas.ID, "k1"), http.StatusConflict, "module_off")
	patch(map[string]any{"modules": map[string]bool{}})
	if n := atlasIssues(); n != before+3 {
		t.Fatalf("issues after refusals = %d, want %d", n, before+3)
	}

	// No task started from any of it.
	var tasks struct{ Tasks []model.TaskView }
	if code, raw := w.ada.do(http.MethodGet, "/api/tasks?project_id="+w.atlas.ID, nil, &tasks); code != http.StatusOK {
		t.Fatalf("tasks = %d %s", code, raw)
	}
	for _, task := range tasks.Tasks {
		if task.ID != w.atlasTask && task.ID != "tsk_atlas_agent" {
			t.Fatalf("a task was started: %+v", task)
		}
	}
}
