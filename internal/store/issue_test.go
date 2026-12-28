package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func newIssueProject(t *testing.T, s *Store, name string) *model.Project {
	t.Helper()
	p, err := s.CreateProject(context.Background(), model.Project{Name: name, Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p
}

func mustCreateIssue(t *testing.T, s *Store, iss model.Issue) *model.Issue {
	t.Helper()
	if iss.Status == "" {
		iss.Status = model.IssueBacklog
	}
	created, ok, err := s.CreateIssue(context.Background(), iss, "ACM")
	if err != nil || !ok {
		t.Fatalf("CreateIssue(%q) = %v, %v", iss.Title, ok, err)
	}
	return created
}

func TestIssueNumberingRankAndIdentifier(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newIssueProject(t, s, "Delta Agent")
	other := newIssueProject(t, s, "Other")

	a := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "First", Labels: []string{"api"}})
	b := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Second", BlockedBy: []string{a.ID}})
	c := mustCreateIssue(t, s, model.Issue{ProjectID: other.ID, Title: "Elsewhere"})
	if a.Number != 1 || b.Number != 2 || c.Number != 1 {
		t.Fatalf("numbers = %d %d %d", a.Number, b.Number, c.Number)
	}
	if a.Identifier != "ACM-1" || b.Identifier != "ACM-2" {
		t.Fatalf("identifiers = %s %s", a.Identifier, b.Identifier)
	}
	// A new issue ranks first.
	if !(b.SortOrder < a.SortOrder) {
		t.Fatalf("sort orders = %v %v", a.SortOrder, b.SortOrder)
	}
	if len(b.BlockedBy) != 1 || b.BlockedBy[0] != a.ID {
		t.Fatalf("blocked_by = %v", b.BlockedBy)
	}
	list, err := s.ListIssues(ctx, IssueFilter{ProjectID: p.ID})
	if err != nil || len(list) != 2 || list[0].ID != b.ID {
		t.Fatalf("ListIssues = %+v, %v", list, err)
	}
	if got, err := s.GetIssueByNumber(ctx, p.ID, 2); err != nil || got.ID != b.ID {
		t.Fatalf("GetIssueByNumber = %+v, %v", got, err)
	}

	// Filters: label (case-insensitive), query by identifier, top-level.
	if got, _ := s.ListIssues(ctx, IssueFilter{ProjectID: p.ID, Labels: []string{"API"}}); len(got) != 1 || got[0].ID != a.ID {
		t.Fatalf("label filter = %+v", got)
	}
	if got, _ := s.ListIssues(ctx, IssueFilter{ProjectID: p.ID, Query: "acm-2"}); len(got) != 1 || got[0].ID != b.ID {
		t.Fatalf("identifier query = %+v", got)
	}
	if got, _ := s.ListIssues(ctx, IssueFilter{ProjectID: p.ID, Query: "50%_"}); len(got) != 0 {
		t.Fatalf("LIKE wildcards must be literal: %+v", got)
	}

	// Renaming the prefix renames every identifier; numbers stay.
	if err := s.SetIssuePrefix(ctx, p.ID, "PF"); err != nil {
		t.Fatalf("SetIssuePrefix: %v", err)
	}
	if got, _ := s.GetIssue(ctx, a.ID); got.Identifier != "PF-1" {
		t.Fatalf("identifier after rename = %s", got.Identifier)
	}

	// Numbers are never reused after a delete.
	if err := s.DeleteIssue(ctx, b.ID); err != nil {
		t.Fatalf("DeleteIssue: %v", err)
	}
	d := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Third"})
	if d.Number != 3 {
		t.Fatalf("number after delete = %d, want 3", d.Number)
	}
	if row, ok, _ := s.GetIssueProject(ctx, p.ID); !ok || row.LastNumber != 3 || row.Prefix != "PF" {
		t.Fatalf("issue project = %+v %v", row, ok)
	}
}

func TestIssueFingerprintDedupesPerTask(t *testing.T) {
	s := newTestStore(t)
	p := newIssueProject(t, s, "Delta Agent")
	iss := model.Issue{ProjectID: p.ID, Title: "Flaky", Status: model.IssueTriage,
		Source: model.IssueSourceAgent, SourceTaskID: "tsk_a", Fingerprint: "fp1"}
	first, created, err := s.CreateIssue(context.Background(), iss, "ACM")
	if err != nil || !created {
		t.Fatalf("first = %v, %v", created, err)
	}
	again, created, err := s.CreateIssue(context.Background(), iss, "ACM")
	if err != nil || created || again.ID != first.ID {
		t.Fatalf("again = %+v, %v, %v", again, created, err)
	}
	iss.SourceTaskID = "tsk_b"
	other, created, err := s.CreateIssue(context.Background(), iss, "ACM")
	if err != nil || !created || other.ID == first.ID || other.Number != 2 {
		t.Fatalf("other task = %+v, %v, %v", other, created, err)
	}
}

func TestDeleteIssueKeepsTasksAndOrphansChildren(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newIssueProject(t, s, "Delta Agent")
	parent := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Parent"})
	child := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Child", ParentID: parent.ID})
	blocked := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Blocked", BlockedBy: []string{parent.ID}})
	mustCreateTask(t, s, "tsk_1", t.TempDir(), model.TaskReview, time.Now())
	if err := s.SetTaskIssue(ctx, "tsk_1", parent.ID); err != nil {
		t.Fatalf("SetTaskIssue: %v", err)
	}
	rows, err := s.IssueTaskRows(ctx, p.ID, "")
	if err != nil || len(rows) != 1 || rows[0].IssueID != parent.ID || rows[0].Summary.Status != model.TaskReview {
		t.Fatalf("IssueTaskRows = %+v, %v", rows, err)
	}
	if err := s.DeleteIssue(ctx, parent.ID); err != nil {
		t.Fatalf("DeleteIssue: %v", err)
	}
	if _, err := s.GetIssue(ctx, parent.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted issue: %v", err)
	}
	task, err := s.GetTask(ctx, "tsk_1")
	if err != nil || task.IssueID != "" {
		t.Fatalf("task after delete = %+v, %v", task, err)
	}
	if got, _ := s.GetIssue(ctx, child.ID); got.ParentID != "" {
		t.Fatalf("child keeps a deleted parent: %+v", got)
	}
	if got, _ := s.GetIssue(ctx, blocked.ID); len(got.BlockedBy) != 0 {
		t.Fatalf("blocker link kept: %+v", got.BlockedBy)
	}
	if err := s.DeleteIssue(ctx, parent.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestQueueOrdersByIssuePriority(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newIssueProject(t, s, "Delta Agent")
	repo := t.TempDir()
	base := time.Now().Add(-time.Hour)
	// Oldest first: plain, low, urgent, high, medium.
	for i, id := range []string{"tsk_plain", "tsk_low", "tsk_urgent", "tsk_high", "tsk_medium"} {
		if err := s.CreateTask(ctx, model.Task{
			ID: id, ProjectID: p.ID, Title: id, Prompt: "p", RepoPath: repo, AgentKind: "claude",
			Status: model.TaskQueued, CreatedAt: base.Add(time.Duration(i) * time.Minute),
			UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("CreateTask %s: %v", id, err)
		}
	}
	for id, prio := range map[string]int{"tsk_low": 4, "tsk_urgent": 1, "tsk_high": 2, "tsk_medium": 3} {
		iss := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: id, Priority: prio})
		if err := s.SetTaskIssue(ctx, id, iss.ID); err != nil {
			t.Fatalf("SetTaskIssue: %v", err)
		}
	}
	queued, err := s.QueuedTasksFor(ctx, p.ID)
	if err != nil {
		t.Fatalf("QueuedTasksFor: %v", err)
	}
	var got []string
	for _, task := range queued {
		got = append(got, task.ID)
	}
	want := []string{"tsk_urgent", "tsk_high", "tsk_plain", "tsk_medium", "tsk_low"}
	if len(got) != len(want) {
		t.Fatalf("queue = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("queue = %v, want %v", got, want)
		}
	}
	positions, err := s.QueuePositions(ctx)
	if err != nil || positions["tsk_urgent"] != 1 || positions["tsk_low"] != 5 {
		t.Fatalf("positions = %v, %v", positions, err)
	}
	if pos, err := s.QueuePosition(ctx, "tsk_plain"); err != nil || pos != 3 {
		t.Fatalf("QueuePosition = %d, %v", pos, err)
	}
}

func TestIssueViewsAndLabels(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newIssueProject(t, s, "Delta Agent")
	mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "A", Labels: []string{"UI", "bug"}})
	mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "B", Labels: []string{"bug"}})
	labels, err := s.ProjectIssueLabels(ctx, p.ID)
	if err != nil || len(labels) != 2 || labels[0].Name != "bug" || labels[0].Count != 2 || labels[1].Name != "UI" {
		t.Fatalf("labels = %+v, %v", labels, err)
	}
	v, err := s.CreateIssueView(ctx, model.IssueView{ProjectID: p.ID, Name: "Bugs", Layout: "board", GroupBy: "priority",
		Filters: model.IssueViewFilters{Labels: []string{"bug"}, ShowClosed: true}})
	if err != nil || v.Filters.Labels[0] != "bug" || !v.Filters.ShowClosed {
		t.Fatalf("CreateIssueView = %+v, %v", v, err)
	}
	v.Name = "All bugs"
	if v, err = s.UpdateIssueView(ctx, *v); err != nil || v.Name != "All bugs" {
		t.Fatalf("UpdateIssueView = %+v, %v", v, err)
	}
	if list, _ := s.ListIssueViews(ctx, p.ID); len(list) != 1 {
		t.Fatalf("views = %+v", list)
	}
	if err := s.DeleteIssueView(ctx, v.ID); err != nil {
		t.Fatalf("DeleteIssueView: %v", err)
	}
	if err := s.DeleteIssueView(ctx, v.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	exp, err := s.Export(ctx)
	if err != nil || len(exp.Issues) != 2 || len(exp.IssueProjects) != 1 || exp.IssueProjects[0].LastNumber != 2 {
		t.Fatalf("export = %d issues %+v, %v", len(exp.Issues), exp.IssueProjects, err)
	}
}

func TestListIssuesQueryMatchesEveryWord(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := newIssueProject(t, s, "Delta Agent")
	mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Deploy notes"})
	mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Unrelated"})
	// Multi-word queries need every word, in any order, in the title or
	// the description; a single word is a substring match.
	flaky := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Retry test is flaky under -race"})
	split := mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Retry the push", Description: "Fails when the network is flaky."})
	mustCreateIssue(t, s, model.Issue{ProjectID: p.ID, Title: "Flaky login"})
	ids := func(list []model.Issue) map[string]bool {
		m := map[string]bool{}
		for _, iss := range list {
			m[iss.ID] = true
		}
		return m
	}
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"retry flaky", []string{flaky.ID, split.ID}},
		{"  FLAKY   retry\t", []string{flaky.ID, split.ID}},
		{"retry flaky -race", []string{flaky.ID}},
		{"flaky retry test", []string{flaky.ID}},
		{"retry", []string{flaky.ID, split.ID}},
		{"retry deploy", nil},
		{"#3", []string{flaky.ID}},
		{flaky.Identifier, []string{flaky.ID}},
		{"acm-4", []string{split.ID}},
	} {
		got, err := s.ListIssues(ctx, IssueFilter{ProjectID: p.ID, Query: tc.q})
		if err != nil {
			t.Fatalf("query %q: %v", tc.q, err)
		}
		have := ids(got)
		if len(have) != len(tc.want) {
			t.Fatalf("query %q = %d issues, want %d: %+v", tc.q, len(have), len(tc.want), got)
		}
		for _, id := range tc.want {
			if !have[id] {
				t.Fatalf("query %q misses %s: %+v", tc.q, id, got)
			}
		}
	}
}
