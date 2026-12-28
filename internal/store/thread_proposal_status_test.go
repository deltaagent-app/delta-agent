package store

import (
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// The owner lists what a thread filed, oldest first and capped to the
// newest, and no one else does.
func TestListThreadProposals(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	const owner = model.ActorOperator
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateThread(ctx, owner, "Plans")
	if err != nil {
		t.Fatal(err)
	}
	if links, truncated, err := s.ListThreadProposals(ctx, owner, th.ID, 10); err != nil || len(links) != 0 || truncated {
		t.Fatalf("empty thread: %+v %v %v", links, truncated, err)
	}
	issues := map[string]string{}
	for i, key := range []string{"k5", "k4", "k3", "k2", "k1"} {
		iss, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: owner, ThreadID: th.ID, Key: key, Digest: key},
			model.Issue{ProjectID: project.ID, Title: "Do " + key, Status: model.IssueTriage, Source: model.IssueSourceAgentThread}, "ATL")
		if err != nil {
			t.Fatal(err)
		}
		issues[key] = iss.ID
		// k5 is the oldest; k2 and k1 share a millisecond, so the key breaks the tie.
		at := int64(1_000_000 + 10*i)
		if key == "k1" {
			at -= 10
		}
		if _, err := s.db.ExecContext(ctx, `UPDATE agent_proposal SET created_at = ? WHERE proposal_key = ?`, at, key); err != nil {
			t.Fatal(err)
		}
	}
	keys := func(links []ThreadProposalLink) string {
		out := ""
		for _, l := range links {
			out += l.Key + " "
		}
		return out
	}
	links, truncated, err := s.ListThreadProposals(ctx, owner, th.ID, 10)
	if err != nil || truncated || keys(links) != "k5 k4 k3 k1 k2 " {
		t.Fatalf("all: %s %v %v", keys(links), truncated, err)
	}
	for _, l := range links {
		if l.ProjectID != project.ID || l.IssueID != issues[l.Key] || l.FiledAt.IsZero() {
			t.Fatalf("link: %+v", l)
		}
	}
	// Over the cap: the newest, still oldest first, and the list says so.
	links, truncated, err = s.ListThreadProposals(ctx, owner, th.ID, 3)
	if err != nil || !truncated || keys(links) != "k3 k1 k2 " {
		t.Fatalf("capped: %s %v %v", keys(links), truncated, err)
	}
	if links, truncated, err = s.ListThreadProposals(ctx, owner, th.ID, 5); err != nil || truncated || len(links) != 5 {
		t.Fatalf("exactly the cap: %d %v %v", len(links), truncated, err)
	}
	if _, _, err := s.ListThreadProposals(ctx, "usr_other", th.ID, 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another owner: %v", err)
	}
}

// A proposal filed from a report says so once the report is deleted, judged
// by its key alone; a key that names no report never does.
func TestListThreadProposalsReportDeleted(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	const owner = model.ActorOperator
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	report := func(thread, clientID string) string {
		t.Helper()
		r, _, err := s.CreateReport(ctx, owner, thread, NewReport{ClientID: clientID, Title: "t", JobID: "job-" + clientID, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	th, err := s.CreateThread(ctx, owner, "Plans")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateThread(ctx, owner, "Other")
	if err != nil {
		t.Fatal(err)
	}
	kept, erased, elsewhere := report(th.ID, "kept"), report(th.ID, "erased"), report(other.ID, "elsewhere")
	// Key → whether it is a deleted report's once erased is gone.
	want := map[string]bool{
		kept + "-k1":      false,
		erased + "-k1":    true,
		erased + "-k2":    true,
		elsewhere + "-k1": true, // not this thread's report: no page of it lists the key
		erased:            false,
		"rpt_short-k1":    false,
		"r2-k1":           false,
		"foreign":         false,
	}
	for key := range want {
		if _, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: owner, ThreadID: th.ID, Key: key, Digest: key},
			model.Issue{ProjectID: project.ID, Title: "Do it", Status: model.IssueTriage, Source: model.IssueSourceAgentThread}, "ATL"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(deleted bool) {
		t.Helper()
		links, _, err := s.ListThreadProposals(ctx, owner, th.ID, 20)
		if err != nil || len(links) != len(want) {
			t.Fatalf("list: %+v %v", links, err)
		}
		for _, l := range links {
			expect := want[l.Key] && (deleted || l.Key == elsewhere+"-k1")
			if l.ReportDeleted != expect {
				t.Errorf("erased deleted %v: %s ReportDeleted = %v, want %v", deleted, l.Key, l.ReportDeleted, expect)
			}
		}
	}
	check(false)
	if err := s.DeleteReport(ctx, owner, th.ID, erased); err != nil {
		t.Fatal(err)
	}
	check(true)
}

// The projects and issues proposals went to come in one query each, only
// from the projects asked for; a dismissal is the issue's last triage
// decision while it is cancelled.
func TestProposalTargets(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	const owner = model.ActorOperator
	atlas, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	pulse, err := s.CreateProject(ctx, model.Project{Name: "Pulse", Path: t.TempDir(), Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	th, err := s.CreateThread(ctx, owner, "Plans")
	if err != nil {
		t.Fatal(err)
	}
	file := func(project *model.Project, prefix, key string) *model.Issue {
		t.Helper()
		iss, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: owner, ThreadID: th.ID, Key: key, Digest: key},
			model.Issue{ProjectID: project.ID, Title: "Do " + key, Status: model.IssueTriage, Source: model.IssueSourceAgentThread}, prefix)
		if err != nil {
			t.Fatal(err)
		}
		return iss
	}
	a1, a2, p1 := file(atlas, "ATL", "a1"), file(atlas, "ATL", "a2"), file(pulse, "PUL", "p1")

	if projects, issues, err := s.ProposalTargets(ctx, nil, []string{a1.ID}); err != nil || len(projects) != 0 || len(issues) != 0 {
		t.Fatalf("no readable project: %v %v %v", projects, issues, err)
	}
	projects, issues, err := s.ProposalTargets(ctx, []string{atlas.ID, pulse.ID, "prj_gone"}, []string{a1.ID, a2.ID, p1.ID, "iss_gone"})
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 2 || projects[atlas.ID].Name != "Atlas" || projects[atlas.ID].Archived || !projects[pulse.ID].Archived {
		t.Fatalf("projects: %+v", projects)
	}
	got := issues[a1.ID]
	if len(issues) != 3 || got.Identifier != a1.Identifier || got.Title != "Do a1" || got.Status != model.IssueTriage ||
		got.ProjectID != atlas.ID || got.Dismissed || issues[p1.ID].Identifier != p1.Identifier {
		t.Fatalf("issues: %+v", issues)
	}
	// Only the projects asked for: pulse's issue is left out.
	if _, issues, err = s.ProposalTargets(ctx, []string{atlas.ID}, []string{a1.ID, p1.ID}); err != nil || len(issues) != 1 {
		t.Fatalf("one project: %+v %v", issues, err)
	}

	decide := func(typ string) {
		t.Helper()
		if err := s.AppendEvent(ctx, model.TimelineEvent{IssueID: a2.ID, Type: typ, Payload: map[string]any{}}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool) {
		t.Helper()
		_, issues, err := s.ProposalTargets(ctx, []string{atlas.ID}, []string{a2.ID})
		if err != nil || issues[a2.ID].Dismissed != want {
			t.Fatalf("dismissed = %+v %v, want %v", issues[a2.ID], err, want)
		}
	}
	decide("issue.dismissed")
	check(false) // still in triage: only a cancelled issue was dismissed
	if _, err := s.db.ExecContext(ctx, `UPDATE issue SET status = ? WHERE id = ?`, string(model.IssueCancelled), a2.ID); err != nil {
		t.Fatal(err)
	}
	check(true)
	decide("issue.status")
	check(true)
	// Reopened, accepted and cancelled later: the later decision wins.
	decide("issue.accepted")
	check(false)
}
