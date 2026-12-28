package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
)

type proposalStatuses struct {
	Proposals []struct {
		Key      string `json:"key"`
		FiledAt  string `json:"filed_at"`
		Readable bool   `json:"readable"`
		Project  *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"project"`
		Issue        *model.IssueRef `json:"issue"`
		Dismissed    bool            `json:"dismissed"`
		IssueDeleted bool            `json:"issue_deleted"`
		// ReportDeleted is a pointer: absent unless true.
		ReportDeleted *bool `json:"report_deleted"`
	} `json:"proposals"`
	Truncated *bool `json:"truncated"`
}

// The owner follows what became of the proposals filed from their thread:
// accepted, dismissed, deleted. No one else reads it, and losing access to a
// project leaves its proposals with their key alone.
func TestListThreadProposalStatuses(t *testing.T) {
	w := newMembershipWorld(t)
	me := w.bob.status().User
	grant := func(projects ...map[string]any) {
		t.Helper()
		if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+me.ID, map[string]any{"all_projects": false, "projects": projects}, nil); code != http.StatusOK {
			t.Fatalf("grant = %d %s", code, raw)
		}
	}
	atlasOperator := map[string]any{"project_id": w.atlas.ID, "role": "operator"}
	grant(atlasOperator, map[string]any{"project_id": w.borealis.ID, "role": "operator"})

	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Private launch plans"}, http.StatusCreated, &th)
	path := "/api/threads/" + th.ID + "/proposals"
	var empty proposalStatuses
	if code, raw := w.bob.do(http.MethodGet, path, nil, &empty); code != http.StatusOK || empty.Proposals == nil || len(empty.Proposals) != 0 || empty.Truncated != nil {
		t.Fatalf("nothing filed = %d %s", code, raw)
	}
	file := func(project string, keys ...string) []*model.IssueRef {
		t.Helper()
		var res proposalsResponse
		if code, raw := w.bob.do(http.MethodPost, path, proposalBody(project, keys...), &res); code != http.StatusOK {
			t.Fatalf("file = %d %s", code, raw)
		}
		refs := make([]*model.IssueRef, len(res.Results))
		for i, r := range res.Results {
			refs[i] = r.Issue
		}
		return refs
	}
	atlas := file(w.atlas.ID, "accepted", "dismissed", "deleted")
	borealis := file(w.borealis.ID, "elsewhere")[0]

	// Triage happens in Work, by someone else.
	if code, raw := w.ada.do(http.MethodPost, "/api/issues/"+atlas[0].ID+"/accept?project_id="+w.atlas.ID, map[string]any{"status": "todo"}, nil); code != http.StatusOK {
		t.Fatalf("accept = %d %s", code, raw)
	}
	if code, raw := w.ada.do(http.MethodPost, "/api/issues/"+atlas[1].ID+"/dismiss?project_id="+w.atlas.ID, map[string]any{}, nil); code != http.StatusOK {
		t.Fatalf("dismiss = %d %s", code, raw)
	}
	if code, raw := w.ada.do(http.MethodDelete, "/api/issues/"+atlas[2].ID+"?project_id="+w.atlas.ID, nil, nil); code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, raw)
	}

	read := func() (proposalStatuses, string) {
		t.Helper()
		var got proposalStatuses
		code, raw := w.bob.do(http.MethodGet, path, nil, &got)
		if code != http.StatusOK || len(got.Proposals) != 4 {
			t.Fatalf("list = %d %s", code, raw)
		}
		return got, string(raw)
	}
	byKey := func(got proposalStatuses, key string) int {
		for i, p := range got.Proposals {
			if p.Key == key {
				return i
			}
		}
		t.Fatalf("no proposal %q in %+v", key, got)
		return -1
	}
	got, _ := read()
	for key, want := range map[string]struct {
		project, status    string
		dismissed, deleted bool
	}{
		"accepted":  {w.atlas.ID, "todo", false, false},
		"dismissed": {w.atlas.ID, "cancelled", true, false},
		"deleted":   {w.atlas.ID, "", false, true},
		"elsewhere": {w.borealis.ID, "triage", false, false},
	} {
		p := got.Proposals[byKey(got, key)]
		status := ""
		if p.Issue != nil {
			status = string(p.Issue.Status)
		}
		if !p.Readable || p.Project == nil || p.Project.ID != want.project || p.FiledAt == "" ||
			status != want.status || p.Dismissed != want.dismissed || p.IssueDeleted != want.deleted {
			t.Fatalf("%s = %+v (issue %+v), want %+v", key, p, p.Issue, want)
		}
	}

	// Owner only, and only a person.
	for _, other := range []*person{w.ada, w.cy} {
		other.wantRefused(http.MethodGet, path, nil, http.StatusNotFound, "not_found")
	}
	w.atlasAgent(t).wantRefused(http.MethodGet, path, nil, http.StatusForbidden, "human_gate")
	w.bob.wantRefused(http.MethodGet, "/api/threads/thr_000000000000000000000000/proposals", nil, http.StatusNotFound, "not_found")

	// Losing Borealis hides everything about what went there, keeps the key.
	grant(atlasOperator)
	got, raw := read()
	p := got.Proposals[byKey(got, "elsewhere")]
	if p.Readable || p.Project != nil || p.Issue != nil || p.FiledAt == "" {
		t.Fatalf("after lost access: %+v", p)
	}
	for _, secret := range []string{w.borealis.ID, w.borealis.Name, borealis.Identifier, borealis.ID} {
		if strings.Contains(raw, secret) {
			t.Fatalf("lost project leaks %q: %s", secret, raw)
		}
	}
	if a := got.Proposals[byKey(got, "accepted")]; !a.Readable || a.Issue == nil || a.Issue.Status != model.IssueTodo {
		t.Fatalf("still readable: %+v", a)
	}

	// A viewer there still follows it; access back, details back.
	grant(atlasOperator, map[string]any{"project_id": w.borealis.ID, "role": "viewer"})
	got, _ = read()
	if p := got.Proposals[byKey(got, "elsewhere")]; !p.Readable || p.Issue == nil || p.Issue.Identifier != borealis.Identifier {
		t.Fatalf("viewer in borealis: %+v", p)
	}
}

// However much a thread filed, the list is the newest
// MaxThreadProposalStatuses, oldest first, and says that older ones are left out.
func TestListThreadProposalStatusesCap(t *testing.T) {
	w := newMembershipWorld(t)
	me := w.bob.status().User
	if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+me.ID, map[string]any{"all_projects": false,
		"projects": []map[string]any{{"project_id": w.atlas.ID, "role": "operator"}}}, nil); code != http.StatusOK {
		t.Fatalf("grant = %d %s", code, raw)
	}
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "A long brainstorm"}, http.StatusCreated, &th)
	limit := orchestrator.MaxThreadProposalStatuses
	// Filed in key order: created_at and key both grow, so k0000 is the oldest.
	for i := range limit + 1 {
		key := fmt.Sprintf("k%04d", i)
		if _, _, err := w.st.FileThreadProposal(t.Context(), store.ThreadProposal{Owner: me.ID, ThreadID: th.ID, Key: key, Digest: key},
			model.Issue{ProjectID: w.atlas.ID, Title: "Do " + key, Status: model.IssueTriage, Source: model.IssueSourceAgentThread}, "ATL"); err != nil {
			t.Fatal(err)
		}
	}
	var got proposalStatuses
	if code, raw := w.bob.do(http.MethodGet, "/api/threads/"+th.ID+"/proposals", nil, &got); code != http.StatusOK {
		t.Fatalf("list = %d %s", code, raw)
	}
	n := len(got.Proposals)
	if n != limit || got.Truncated == nil || !*got.Truncated {
		t.Fatalf("got %d proposals, truncated %v; want %d and true", n, got.Truncated, limit)
	}
	if first, last := got.Proposals[0], got.Proposals[n-1]; first.Key != "k0001" || last.Key != fmt.Sprintf("k%04d", limit) ||
		first.Issue == nil || !first.Readable || last.Issue == nil {
		t.Fatalf("kept %s … %s (%+v)", first.Key, last.Key, first)
	}
}
