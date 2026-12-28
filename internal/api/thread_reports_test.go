package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// A report is its owner's alone: another person, an admin, a run token and
// whoever reads the Work issue filed from one of its recommendations reach
// nothing of it. Filing a recommendation sends only its brief.
func TestThreadReportsOwnerOnly(t *testing.T) {
	// The generation below runs for real: without a sign-in it fails at
	// once and never reaches a provider.
	t.Setenv("HOME", t.TempDir())
	w := newMembershipWorld(t)
	ctx := t.Context()
	agent := w.atlasAgent(t)
	bobID := w.bob.status().User.ID
	var th model.AgentThread
	threadRequest(t, w.bob, "POST", "", map[string]string{"title": "Orders"}, http.StatusCreated, &th)
	reports := "/api/threads/" + th.ID + "/reports"

	// No answered question yet: nothing to report on.
	w.bob.wantRefused(http.MethodPost, reports, map[string]string{"client_id": "r0"}, http.StatusConflict, "illegal_transition")
	m, _, err := w.st.StartThreadTurn(ctx, bobID, th.ID, "c1", "Which region sold the most?", 0)
	if err != nil {
		t.Fatal(err)
	}
	atlasCite := w.issueIdentifier(w.atlasIssue)
	if _, _, err := w.st.SettleThreadTurn(ctx, bobID, th.ID, m.Seq, model.TurnCompleted, "North, see ["+atlasCite+"].", "", store.TurnRecord{}); err != nil {
		t.Fatal(err)
	}
	w.bob.wantRefused(http.MethodPost, reports, map[string]any{"client_id": "r1", "owner": "ada"}, http.StatusBadRequest, "invalid_json")

	var created model.AgentReportView
	if code, raw := w.bob.do(http.MethodPost, reports, map[string]string{"client_id": "r1"}, &created); code != http.StatusCreated ||
		!strings.HasPrefix(created.ID, "rpt_") || created.Job == nil || created.Job.Kind != model.ReportJobGenerate {
		t.Fatalf("create = %d %s", code, raw)
	}
	path := reports + "/" + created.ID
	var replay model.AgentReportView
	if code, raw := w.bob.do(http.MethodPost, reports, map[string]string{"client_id": "r1"}, &replay); code != http.StatusOK || replay.ID != created.ID {
		t.Fatalf("retry = %d %s", code, raw)
	}
	var failed model.AgentReportView
	for until := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		if code, raw := w.bob.do(http.MethodGet, path, nil, &failed); code != http.StatusOK {
			t.Fatalf("read = %d %s", code, raw)
		}
		if failed.Job == nil || failed.Job.State != "pending" || time.Now().After(until) {
			break
		}
	}
	if failed.Job == nil || failed.Job.State != "failed" || failed.Revisions != 0 {
		t.Fatalf("a generation without a sign-in: %+v", failed.Job)
	}

	// A revision as a generation would settle it, resting on Atlas.
	const needle = "privatereportneedle"
	issueID := w.issueID(w.atlasIssue)
	sections := []model.ReportSection{
		{Key: model.ReportSummary, Body: "North sold the most. " + needle},
		{Key: model.ReportEvidence, Body: "- North [" + atlasCite + "]"},
		{Key: model.ReportTables, Body: "| Region | Units |\n| --- | --- |\n| North | 27 |"},
		{Key: model.ReportUncertainties, Body: "March is missing."},
		{Key: model.ReportActions, Body: "1. **Fill the gaps**\n   East lacks units.\n   - Done when: every region has units.\n2. **Chart the trend**\n   - Done when: a chart exists."},
	}
	if _, err := w.st.StartReportJob(ctx, bobID, th.ID, created.ID, store.ReportJobStart{Kind: model.ReportJobGenerate, JobID: "job-seed", Limit: 200}); err != nil {
		t.Fatal(err)
	}
	basis := model.ReportBasis{Turns: 1, Work: []*model.TurnSources{{GeneratedAt: time.Now(), Projects: []model.TurnSourceProject{
		{ID: w.atlas.ID, Name: "Atlas", Access: model.SourceAccessOK, Counts: &model.SourceCounts{IssuesOpened: 1}, Cites: map[string]string{atlasCite: issueID}},
	}}}}
	if _, _, err := w.st.SettleReportJob(ctx, bobID, th.ID, created.ID, store.ReportJobResult{JobID: "job-seed", Title: "Orders report",
		Sections: sections, Basis: basis, Limit: 200, MaxBytes: 64 << 10}); err != nil {
		t.Fatal(err)
	}
	var v model.AgentReportView
	if code, raw := w.bob.do(http.MethodGet, path, nil, &v); code != http.StatusOK || v.Revision == nil || v.Revision.Number != 1 ||
		v.Revision.Basis.Work[0].Projects[0].Name != "Atlas" || v.Revision.Basis.Work[0].Projects[0].Cites[atlasCite] != issueID {
		t.Fatalf("Bob's report = %d %s", code, raw)
	}

	// Nobody else reaches it: not an admin, not a reader of Atlas, not a run token.
	for _, p := range []*person{w.ada, w.cy} {
		p.wantRefused(http.MethodGet, reports, nil, http.StatusNotFound, "not_found")
		p.wantRefused(http.MethodGet, path, nil, http.StatusNotFound, "not_found")
		p.wantRefused(http.MethodGet, path+"?revision=1", nil, http.StatusNotFound, "not_found")
	}
	w.ada.wantRefused(http.MethodPost, path+"/job", map[string]any{"kind": "generate", "base": 1}, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodPut, path+"/job", map[string]any{"state": "cancelled"}, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodPost, path+"/revisions", map[string]any{"base": 1, "restore": 1}, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodDelete, path, nil, http.StatusNotFound, "not_found")
	w.ada.wantRefused(http.MethodPost, reports, map[string]string{"client_id": "ada"}, http.StatusNotFound, "not_found")
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, reports, nil}, {http.MethodGet, path, nil}, {http.MethodDelete, path, nil},
		{http.MethodPost, path + "/revisions", map[string]any{"base": 1, "restore": 1}},
	} {
		agent.wantRefused(route.method, route.path, route.body, http.StatusForbidden, "human_gate")
	}

	// File one recommendation: the issue carries its brief and nothing else.
	brief := "East lacks units.\n\n**Done when:** every region has units."
	var filed proposalsResponse
	if code, raw := w.bob.do(http.MethodPost, "/api/threads/"+th.ID+"/proposals", map[string]any{
		"project_id": w.atlas.ID,
		"proposals":  []map[string]any{{"key": created.ID + "-k1", "title": "Fill the gaps", "description": brief, "priority": 0, "labels": []string{}}},
	}, &filed); code != http.StatusOK || len(filed.Results) != 1 || filed.Results[0].Outcome != "created" {
		t.Fatalf("file = %d %s", code, raw)
	}
	var issue map[string]any
	code, raw := w.cy.do(http.MethodGet, "/api/issues/"+filed.Results[0].Issue.ID, nil, &issue)
	if code != http.StatusOK || issue["description"] != brief {
		t.Fatalf("the filed issue = %d %s", code, raw)
	}
	for _, leak := range []string{needle, created.ID, th.ID, "Chart the trend", "March is missing"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("the filed issue holds %q: %s", leak, raw)
		}
	}
	// Reading the issue opens nothing of the report.
	w.cy.wantRefused(http.MethodGet, path, nil, http.StatusNotFound, "not_found")
	// A brief that links the report is refused: its readers could not open it.
	var linked proposalsResponse
	if code, raw := w.bob.do(http.MethodPost, "/api/threads/"+th.ID+"/proposals", map[string]any{
		"project_id": w.atlas.ID,
		"proposals":  []map[string]any{{"key": created.ID + "-k2", "title": "Chart the trend", "description": "See /agent/" + th.ID + "/reports/" + created.ID, "priority": 0, "labels": []string{}}},
	}, &linked); code != http.StatusOK || linked.Results[0].Error == nil || linked.Results[0].Error.Code != "invalid_input" {
		t.Fatalf("a linked brief = %d %s", code, raw)
	}

	// Correct a figure and restore: each a new revision; an old base is stale.
	figure := "| Region | Units |\n| --- | --- |\n| North | 28 |"
	if code, raw := w.bob.do(http.MethodPost, path+"/revisions", map[string]any{"base": 1, "section": "tables", "body": figure}, &v); code != http.StatusCreated ||
		v.Revisions != 2 || v.Revision.Sections[2].Body != figure || v.Revision.Kind != model.ReportEdited {
		t.Fatalf("edit = %d %s", code, raw)
	}
	w.bob.wantRefused(http.MethodPost, path+"/revisions", map[string]any{"base": 1, "section": "tables", "body": "x"}, http.StatusConflict, "report_stale")
	w.bob.wantRefused(http.MethodPost, path+"/revisions", map[string]any{"base": 2, "section": "appendix", "body": "x"}, http.StatusBadRequest, "invalid_input")
	w.bob.wantRefused(http.MethodPost, path+"/revisions", map[string]any{"base": 2, "restore": 1, "html": "<b>"}, http.StatusBadRequest, "invalid_json")
	if code, raw := w.bob.do(http.MethodPost, path+"/revisions", map[string]any{"base": 2, "restore": 1}, &v); code != http.StatusCreated ||
		v.Revisions != 3 || v.Revision.RestoredFrom != 1 || v.Revision.Sections[2].Body != sections[2].Body {
		t.Fatalf("restore = %d %s", code, raw)
	}
	if code, raw := w.bob.do(http.MethodGet, path+"?revision=2", nil, &v); code != http.StatusOK || v.Revision.Number != 2 || len(v.History) != 3 {
		t.Fatalf("revision 2 = %d %s", code, raw)
	}
	w.bob.wantRefused(http.MethodGet, path+"?revision=0", nil, http.StatusBadRequest, "invalid_input")
	w.bob.wantRefused(http.MethodGet, path+"?revision=9", nil, http.StatusNotFound, "not_found")
	w.bob.wantRefused(http.MethodPost, path+"/job", map[string]any{"kind": "refine", "section": "summary", "instruction": "Shorter", "base": 1}, http.StatusConflict, "report_stale")
	w.bob.wantRefused(http.MethodPut, path+"/job", map[string]any{"state": "done"}, http.StatusBadRequest, "invalid_input")
	if code, raw := w.bob.do(http.MethodPut, path+"/job", map[string]any{"state": "cancelled"}, &v); code != http.StatusOK || v.Job != nil {
		t.Fatalf("stop = %d %s", code, raw)
	}

	// Bob moves to Borealis: the Atlas record behind the report goes dark.
	if code, raw := w.ada.do(http.MethodPatch, "/api/users/"+bobID, map[string]any{
		"all_projects": false, "projects": []map[string]any{{"project_id": w.borealis.ID, "role": "operator"}},
	}, nil); code != http.StatusOK {
		t.Fatalf("move Bob = %d %s", code, raw)
	}
	var moved model.AgentReportView
	code, raw = w.bob.do(http.MethodGet, path, nil, &moved)
	// The report's text keeps its words, as a reply does; the record's name,
	// figures and links to Atlas go.
	if code != http.StatusOK || strings.Contains(string(raw), "Atlas") || strings.Contains(string(raw), issueID) {
		t.Fatalf("reopened after the move = %d %s", code, raw)
	}
	if p := moved.Revision.Basis.Work[0].Projects[0]; p.Access != model.SourceAccessNone || p.Cites != nil || p.Counts != nil {
		t.Fatalf("the Atlas record after the move: %+v", p)
	}

	// An archived thread's reports are read-only; deleting one still works.
	archived := true
	threadRequest(t, w.bob, "PATCH", "/"+th.ID, map[string]any{"archived": archived}, http.StatusOK, nil)
	w.bob.wantRefused(http.MethodPost, path+"/revisions", map[string]any{"base": 3, "restore": 2}, http.StatusConflict, "illegal_transition")
	w.bob.wantRefused(http.MethodPost, reports, map[string]string{"client_id": "r2"}, http.StatusConflict, "illegal_transition")
	followed := func() proposalStatuses {
		t.Helper()
		var got proposalStatuses
		if code, raw := w.bob.do(http.MethodGet, "/api/threads/"+th.ID+"/proposals", nil, &got); code != http.StatusOK || len(got.Proposals) != 1 {
			t.Fatalf("follow = %d %s", code, raw)
		}
		return got
	}
	if p := followed().Proposals[0]; p.ReportDeleted != nil {
		t.Fatalf("the report still exists: %+v", p)
	}
	if code, raw := w.bob.do(http.MethodDelete, path, nil, nil); code != http.StatusOK {
		t.Fatalf("delete = %d %s", code, raw)
	}
	// What it filed says the report is gone, so the chat can list it, even
	// from Atlas, which Bob no longer reads.
	if p := followed().Proposals[0]; p.Key != created.ID+"-k1" || p.Readable || p.ReportDeleted == nil || !*p.ReportDeleted {
		t.Fatalf("after the report was deleted: %+v", p)
	}
	w.bob.wantRefused(http.MethodGet, path, nil, http.StatusNotFound, "not_found")
	if _, err := w.st.GetReport(ctx, bobID, th.ID, created.ID, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}
