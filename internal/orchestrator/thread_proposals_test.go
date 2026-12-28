package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

func proposal(key, title string) ThreadProposalInput {
	return ThreadProposalInput{Key: key, Title: title, Description: "Context for " + title + "\n\nDone when it works.", Priority: model.PriorityHigh, Labels: []string{"agent"}}
}

func fileProposals(t *testing.T, o *Orchestrator, owner, thread, project string, ps ...ThreadProposalInput) []ThreadProposalOutcome {
	t.Helper()
	out, err := o.FileThreadProposals(t.Context(), owner, thread, ThreadProposalsInput{ProjectID: project, Proposals: ps})
	if err != nil {
		t.Fatalf("FileThreadProposals: %v", err)
	}
	if len(out) != len(ps) {
		t.Fatalf("outcomes %d, want %d", len(out), len(ps))
	}
	return out
}

func projectIssueCount(t *testing.T, o *Orchestrator, project string) int {
	t.Helper()
	rows, err := o.st.ListIssues(t.Context(), store.IssueFilter{ProjectID: project})
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// Each proposal files one triage issue in the chosen project, with the
// Agent origin and nothing that leads back to the thread. Nothing starts, the
// tracker gets nothing before a person accepts, and every way of sending
// the same key again returns the same issue.
func TestFileThreadProposalsFilesTriageOnly(t *testing.T) {
	o, fake, projectID := withFakeTracker(t, true)
	ctx := t.Context()
	other := createTestProject(t, o, "Elsewhere", t.TempDir())
	thread := testThread(t, o)
	if _, _, err := o.st.StartThreadTurn(ctx, chatOwner, thread, "c1", "Private needle about the release", 0); err != nil {
		t.Fatal(err)
	}
	evs, unsubscribe := o.bus.Subscribe()
	defer unsubscribe()

	first := fileProposals(t, o, chatOwner, thread, projectID, proposal("k1", "Fix the login"), proposal("k2", "Speed up search"))
	ids := map[string]bool{}
	for i, res := range first {
		if res.Err != nil || !res.Created || res.Issue == nil {
			t.Fatalf("outcome %d: %+v", i, res)
		}
		iss := res.Issue
		if iss.ProjectID != projectID || iss.Status != model.IssueTriage || iss.Source != model.IssueSourceAgentThread ||
			iss.SourceTaskID != "" || iss.SourceTriggerID != "" || iss.Priority != model.PriorityHigh || len(iss.Labels) != 1 {
			t.Fatalf("issue %d: %+v", i, iss)
		}
		ids[iss.ID] = true
	}
	if len(ids) != 2 || projectIssueCount(t, o, projectID) != 2 || projectIssueCount(t, o, other.ID) != 0 {
		t.Fatalf("one issue per proposal in the target only: %v", ids)
	}
	created, threadEvents := 0, 0
	deadline := time.After(5 * time.Second)
	for created < 2 || threadEvents < 1 {
		select {
		case ev := <-evs:
			switch ev.Type {
			case events.IssueCreated:
				created++
			case events.ThreadUpdated:
				if ev.ThreadID != thread || ev.ThreadOwner != chatOwner {
					t.Fatalf("thread event: %+v", ev)
				}
				threadEvents++
			case events.TaskCreated:
				t.Fatalf("a task was created: %+v", ev)
			}
		case <-deadline:
			t.Fatalf("events: %d issue.created, %d thread.updated", created, threadEvents)
		}
	}

	// The project's view of the issue says Agent and nothing else.
	detail, err := o.GetIssue(ctx, projectID, first[0].Issue.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(detail)
	for _, private := range []string{thread, "New conversation", "Private needle", "k1"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("issue detail exposes %q: %s", private, raw)
		}
	}
	if detail.SourceTask != nil || len(detail.Events) == 0 || detail.Events[0].Type != "issue.created" || detail.Events[0].Payload["source"] != model.IssueSourceAgentThread {
		t.Fatalf("detail: %+v", detail)
	}

	// No task, no tracker push while in triage.
	o.FlushIssueTrackers(ctx)
	if tasks, err := o.st.ListTasks(ctx, store.TaskFilter{}); err != nil || len(tasks) != 0 {
		t.Fatalf("tasks: %d %v", len(tasks), err)
	}
	if fake.creates != 0 {
		t.Fatalf("tracker creates = %d, want 0 before acceptance", fake.creates)
	}

	// A retry after a lost response, alone or beside new work: same issue,
	// no new number. A changed retry and a malformed entry fail alone.
	settings, _ := o.IssueSettings(ctx, projectID)
	changed := proposal("k2", "Speed up search")
	changed.Description = "Something else"
	again := fileProposals(t, o, chatOwner, thread, projectID,
		proposal("k1", "Fix the login"), changed, proposal("k3", "Document the API"),
		ThreadProposalInput{Key: "k4"}, proposal("k3", "Twice"),
		proposal("k5", "See thr_0123456789abcdef01234567 for context"), ThreadProposalInput{Title: "No key"},
		proposal("k6", "From /agent/x/reports/rpt_0123456789abcdef01234567"))
	if again[0].Err != nil || again[0].Created || again[0].Issue.ID != first[0].Issue.ID {
		t.Fatalf("replay: %+v", again[0])
	}
	if !errors.Is(again[1].Err, ErrProposalChanged) {
		t.Fatalf("changed retry: %+v", again[1])
	}
	if again[2].Err != nil || !again[2].Created || again[2].Issue.Number != settings.NextNumber {
		t.Fatalf("new proposal beside replays: %+v (next %d)", again[2], settings.NextNumber)
	}
	for _, i := range []int{3, 4, 5, 6, 7} {
		if !errors.Is(again[i].Err, ErrInvalid) || again[i].Issue != nil {
			t.Fatalf("outcome %d: %+v", i, again[i])
		}
	}
	if projectIssueCount(t, o, projectID) != 3 {
		t.Fatalf("issues after replay = %d, want 3", projectIssueCount(t, o, projectID))
	}
	// The same key into another project is a conflict, never a second issue.
	moved := fileProposals(t, o, chatOwner, thread, other.ID, proposal("k1", "Fix the login"))
	if !errors.Is(moved[0].Err, ErrProposalChanged) || projectIssueCount(t, o, other.ID) != 0 {
		t.Fatalf("same key elsewhere: %+v", moved[0])
	}

	// The human gates stay: accepting exports it, a replay shows the new
	// status, and a deleted issue is reported gone, not filed again.
	if _, err := o.AcceptIssue(ctx, projectID, first[0].Issue.ID, model.IssueBacklog); err != nil {
		t.Fatal(err)
	}
	o.FlushIssueTrackers(ctx)
	if fake.creates != 1 {
		t.Fatalf("tracker creates after acceptance = %d, want 1", fake.creates)
	}
	if _, err := o.DeleteIssue(ctx, projectID, first[1].Issue.ID); err != nil {
		t.Fatal(err)
	}
	later := fileProposals(t, o, chatOwner, thread, projectID, proposal("k1", "Fix the login"), proposal("k2", "Speed up search"))
	if later[0].Err != nil || later[0].Issue.Status != model.IssueBacklog {
		t.Fatalf("replay after acceptance: %+v", later[0])
	}
	if !errors.Is(later[1].Err, ErrProposalIssueGone) || projectIssueCount(t, o, projectID) != 2 {
		t.Fatalf("replay after delete: %+v", later[1])
	}

	// Deleting the thread leaves the issues in Work; filing from it is over.
	if err := o.DeleteThread(ctx, chatOwner, thread, false); err != nil {
		t.Fatal(err)
	}
	if projectIssueCount(t, o, projectID) != 2 {
		t.Fatal("thread deletion removed Work issues")
	}
	if _, err := o.FileThreadProposals(ctx, chatOwner, thread, ThreadProposalsInput{ProjectID: projectID, Proposals: []ThreadProposalInput{proposal("k1", "Fix the login")}}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted thread: %v", err)
	}
}

// Concurrent submissions of one key file one issue and all learn its id.
func TestFileThreadProposalsConcurrentSubmissions(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	project := createTestProject(t, o, "Atlas", t.TempDir())
	thread := testThread(t, o)
	const n = 8
	var wg sync.WaitGroup
	results := make([]ThreadProposalOutcome, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := o.FileThreadProposals(context.Background(), chatOwner, thread, ThreadProposalsInput{
				ProjectID: project.ID, Proposals: []ThreadProposalInput{proposal("same", "Only once")},
			})
			if err != nil {
				t.Error(err)
				return
			}
			results[i] = out[0]
		}()
	}
	wg.Wait()
	created := 0
	for _, res := range results {
		if res.Err != nil || res.Issue == nil || res.Issue.ID != results[0].Issue.ID {
			t.Fatalf("outcomes: %+v", results)
		}
		if res.Created {
			created++
		}
	}
	if created != 1 || projectIssueCount(t, o, project.ID) != 1 {
		t.Fatalf("created %d, issues %d", created, projectIssueCount(t, o, project.ID))
	}
}

// A batch is refused whole when the thread is not the caller's, or the
// project is missing, archived or has Issues off; nothing is filed.
func TestFileThreadProposalsRefusals(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := t.Context()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	thread := testThread(t, o)
	one := []ThreadProposalInput{proposal("k", "Refused")}
	try := func(owner, thread, project string, ps []ThreadProposalInput) error {
		t.Helper()
		_, err := o.FileThreadProposals(ctx, owner, thread, ThreadProposalsInput{ProjectID: project, Proposals: ps})
		return err
	}
	if err := try("usr_someone_else", thread, project.ID, one); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("wrong owner: %v", err)
	}
	if err := try("", thread, project.ID, one); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no identity: %v", err)
	}
	if err := try(chatOwner, thread, "prj_missing", one); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing project: %v", err)
	}
	if err := try(chatOwner, thread, "", one); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no project: %v", err)
	}
	if err := try(chatOwner, thread, project.ID, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty batch: %v", err)
	}
	if err := try(chatOwner, thread, project.ID, make([]ThreadProposalInput, maxThreadProposals+1)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized batch: %v", err)
	}
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{Archived: boolp(true)}); err != nil {
		t.Fatal(err)
	}
	if err := try(chatOwner, thread, project.ID, one); !errors.Is(err, ErrProjectArchived) {
		t.Fatalf("archived: %v", err)
	}
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{Archived: boolp(false), Modules: &map[string]bool{modules.Issues: false}}); err != nil {
		t.Fatal(err)
	}
	var off *ModuleOffError
	if err := try(chatOwner, thread, project.ID, one); !errors.As(err, &off) || off.Module != modules.Issues {
		t.Fatalf("issues off: %v", err)
	}
	if projectIssueCount(t, o, project.ID) != 0 {
		t.Fatal("a refused batch filed an issue")
	}
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{Modules: &map[string]bool{}}); err != nil {
		t.Fatal(err)
	}
	if out := fileProposals(t, o, chatOwner, thread, project.ID, one...); out[0].Err != nil || !out[0].Created {
		t.Fatalf("after restoring: %+v", out[0])
	}
}

// The web client hashes a recommendation the same way (textHash): these
// vectors are also in web/scripts/agentProposals.test.mjs.
func TestProposalTextHash(t *testing.T) {
	for _, c := range []struct{ title, description, want string }{
		{"Fix  the\tlogin ", " Café context\n\n**Done when:** it works", "d91a6986"},
		{"Fix the login", "", "dcdb7d9c"},
	} {
		if got := proposalTextHash(c.title, c.description); got != c.want {
			t.Errorf("proposalTextHash(%q, %q) = %s, want %s", c.title, c.description, got, c.want)
		}
	}
}

// The list carries the hash of the text as filed: an edit in Work does not
// change it, the project does not matter, and a proposal filed before the
// hash was recorded falls back to its issue's current text.
func TestThreadProposalStatusTextHash(t *testing.T) {
	o, _, projectID := withFakeTracker(t, true)
	ctx := t.Context()
	other := createTestProject(t, o, "Elsewhere", t.TempDir())
	thread := testThread(t, o)
	p := proposal("k1", "Fix the login")
	want := proposalTextHash(p.Title, p.Description)
	iss := fileProposals(t, o, chatOwner, thread, projectID, p)[0].Issue
	p.Key = "k2"
	if res := fileProposals(t, o, chatOwner, thread, other.ID, p)[0]; res.Err != nil || !res.Created {
		t.Fatalf("filing the same text again: %+v", res)
	}
	hidden := ""
	hashes := func() map[string]string {
		t.Helper()
		list, err := o.ThreadProposalStatuses(ctx, chatOwner, thread, func(id string) bool { return id != hidden })
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, st := range list.Proposals {
			out[st.Key] = st.TextHash
		}
		return out
	}
	title := "Renamed in Work"
	if _, err := o.UpdateIssue(ctx, projectID, iss.ID, IssueInput{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if got := hashes(); got["k1"] != want || got["k2"] != want {
		t.Fatalf("hashes = %v, want %s", got, want)
	}
	if _, _, err := o.st.FileThreadProposal(ctx, store.ThreadProposal{Owner: chatOwner, ThreadID: thread, Key: "old", Digest: "d"},
		model.Issue{ProjectID: projectID, Title: "Speed up search", Description: "As it is now", Status: model.IssueTriage, Source: model.IssueSourceAgentThread}, "ATL"); err != nil {
		t.Fatal(err)
	}
	if got := hashes(); got["old"] != proposalTextHash("Speed up search", "As it is now") || got["k1"] != want {
		t.Fatalf("hashes with an older row = %v", got)
	}
	hidden = other.ID
	if got := hashes(); got["k2"] != "" {
		t.Fatalf("an unreadable project's proposal carries a hash: %v", got)
	}
}
