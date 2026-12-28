package store

import (
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// The mapping and the issue are written together, read back by key, and
// erased with the thread or the project; a deleted issue is reported gone.
func TestFileThreadProposalMapping(t *testing.T) {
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
	mappings := func() int {
		t.Helper()
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM agent_proposal").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	issue := func(title string) model.Issue {
		return model.Issue{ProjectID: project.ID, Title: title, Status: model.IssueTriage, Source: model.IssueSourceAgentThread}
	}
	p := ThreadProposal{Owner: owner, ThreadID: th.ID, Key: "k1", Digest: "d1"}

	first, created, err := s.FileThreadProposal(ctx, p, issue("One"), "ATL")
	if err != nil || !created || first.Identifier != "ATL-1" || first.Source != model.IssueSourceAgentThread {
		t.Fatalf("file: %+v %v %v", first, created, err)
	}
	again, created, err := s.FileThreadProposal(ctx, p, issue("One"), "ATL")
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("replay: %+v %v %v", again, created, err)
	}
	if _, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: owner, ThreadID: th.ID, Key: "k1", Digest: "d2"}, issue("One"), "ATL"); !errors.Is(err, ErrProposalChanged) {
		t.Fatalf("changed digest: %v", err)
	}
	if _, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: "usr_other", ThreadID: th.ID, Key: "k9", Digest: "d"}, issue("Nine"), "ATL"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong owner: %v", err)
	}
	if n := mappings(); n != 1 {
		t.Fatalf("mappings = %d, want 1", n)
	}
	second, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: owner, ThreadID: th.ID, Key: "k2", Digest: "d"}, issue("Two"), "ATL")
	if err != nil || second.Number != 2 {
		t.Fatalf("second: %+v %v", second, err)
	}
	if err := s.DeleteIssue(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: owner, ThreadID: th.ID, Key: "k2", Digest: "d"}, issue("Two"), "ATL"); !errors.Is(err, ErrProposalIssueGone) {
		t.Fatalf("deleted issue: %v", err)
	}
	var events int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM agent_thread_event WHERE thread_id = ? AND kind = 'proposal.filed'", th.ID).Scan(&events); err != nil || events != 2 {
		t.Fatalf("thread events = %d %v, want 2", events, err)
	}

	// Deleting the thread erases its mappings and keeps the issue.
	if err := s.DeleteThread(ctx, owner, th.ID); err != nil {
		t.Fatal(err)
	}
	if n := mappings(); n != 0 {
		t.Fatalf("mappings after thread deletion = %d", n)
	}
	if _, err := s.GetIssue(ctx, first.ID); err != nil {
		t.Fatalf("issue after thread deletion: %v", err)
	}

	// Deleting the project erases mappings into it.
	th2, err := s.CreateThread(ctx, owner, "More")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.FileThreadProposal(ctx, ThreadProposal{Owner: owner, ThreadID: th2.ID, Key: "k", Digest: "d"}, issue("Three"), "ATL"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	if n := mappings(); n != 0 {
		t.Fatalf("mappings after project deletion = %d", n)
	}
}
