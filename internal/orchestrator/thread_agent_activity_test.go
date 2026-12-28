package orchestrator

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// logOf is a person's whole log of an agent.
func logOf(t *testing.T, o *Orchestrator, person, agent string, q ActivityQuery) *model.AgentActivity {
	t.Helper()
	reader, _, err := o.ownerReader(t.Context(), person, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	out, err := o.AgentActivity(t.Context(), person, agent, q, reader)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func titlesOf(a *model.AgentActivity) (out []string) {
	for _, e := range a.Entries {
		out = append(out, e.Title)
	}
	return out
}

func undo(t *testing.T, o *Orchestrator, owner, thread, id string) (*model.AgentAction, error) {
	t.Helper()
	reader, _, err := o.ownerReader(t.Context(), owner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return o.UndoAgentAction(t.Context(), owner, thread, id, reader)
}

// The log says what an agent did for a person, over all their threads with
// it, and why; it is theirs alone, tells nothing of a project they cannot open
// any more, and goes with the thread and the agent.
func TestAgentActivityFollowsItsThreads(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	o, ctx := w.o, t.Context()
	one, two, bobs := w.thread(t, w.cas), w.thread(t, w.cas), w.thread(t, w.bob)
	long := strings.Repeat("Much to say. ", 200)
	call := createIssueCall(w.atlas.ID, "Check the export")
	call.input["description"] = long
	actingTurn(t, o, w.cas, one, call)
	actingTurn(t, o, w.cas, two, createIssueCall(w.pulse.ID, "Pulse only"))
	actingTurn(t, o, w.bob, bobs, createIssueCall(w.atlas.ID, "Bob's own"))

	all := logOf(t, o, w.cas, w.agent.ID, ActivityQuery{})
	if !slices.Equal(titlesOf(all), []string{"Pulse only", "Check the export"}) || all.Next != "" || len(all.Projects) != 2 {
		t.Fatalf("the log %+v", all)
	}
	e := all.Entries[1]
	if e.ThreadID != one || e.Why != "Please do it." || e.State != model.ActionDone || e.Issue == nil || e.Project == nil || e.Project.Name != "Atlas" || e.CreatedAt.IsZero() {
		t.Errorf("an entry %+v", e)
	}
	if len(e.Input) > 2*maxActivityText || !strings.Contains(string(e.Input), "Much to say") {
		t.Errorf("its input is %d bytes: %s", len(e.Input), e.Input)
	}
	if got := titlesOf(logOf(t, o, w.cas, w.agent.ID, ActivityQuery{Project: w.atlas.ID})); !slices.Equal(got, []string{"Check the export"}) {
		t.Errorf("of one project: %v", got)
	}
	if got := titlesOf(logOf(t, o, w.bob, w.agent.ID, ActivityQuery{})); !slices.Equal(got, []string{"Bob's own"}) {
		t.Errorf("for the agent's owner: %v", got)
	}
	if got := logOf(t, o, w.cas, BuiltinAgentID, ActivityQuery{}); len(got.Entries) != 0 {
		t.Errorf("of the built-in Agent: %+v", got)
	}

	// Pages follow each other without a gap.
	first := logOf(t, o, w.cas, w.agent.ID, ActivityQuery{Limit: 1})
	second := logOf(t, o, w.cas, w.agent.ID, ActivityQuery{Limit: 1, Before: first.Next})
	if first.Next == "" || second.Next != "" || !slices.Equal(append(titlesOf(first), titlesOf(second)...), titlesOf(all)) {
		t.Errorf("pages %v and %v", titlesOf(first), titlesOf(second))
	}
	for _, q := range []ActivityQuery{{Limit: maxActivityPage + 1}, {Limit: -1}, {Before: "yesterday"}, {Before: "1_"}} {
		if _, err := o.AgentActivity(ctx, w.cas, w.agent.ID, q, w.as(t, w.cas)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", q, err)
		}
	}

	// A project they lost keeps the time and the action, and nothing else.
	w.opens(t, w.atlas)
	lost := logOf(t, o, w.cas, w.agent.ID, ActivityQuery{})
	if raw := mustJSON(t, lost); strings.Contains(raw, "Pulse") || strings.Contains(raw, w.pulse.ID) {
		t.Errorf("it tells of a lost project: %s", raw)
	}
	if e := lost.Entries[0]; !e.Hidden || e.Name != "create_issue" || e.State != model.ActionDone || e.CreatedAt.IsZero() || e.Why != "" || e.Issue != nil || e.CanUndo || lost.Entries[1].Hidden {
		t.Errorf("a hidden entry %+v", e)
	}
	if _, err := o.AgentActivity(ctx, w.cas, w.agent.ID, ActivityQuery{Project: w.pulse.ID}, w.as(t, w.cas)); !errors.Is(err, ErrNotFound) {
		t.Errorf("filtered by a lost project: %v", err)
	}

	// Without the agent they still read what it did for them.
	w.share(t, false)
	if got := logOf(t, o, w.cas, w.agent.ID, ActivityQuery{}); len(got.Entries) != 2 {
		t.Errorf("after it is no longer shared: %+v", got)
	}
	if _, err := o.AgentActivity(ctx, "usr_other", w.agent.ID, ActivityQuery{}, SourceReader{}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("somebody else: %v", err)
	}
	w.share(t, true)

	if err := o.DeleteThread(ctx, w.cas, two, false); err != nil {
		t.Fatal(err)
	}
	if got := titlesOf(logOf(t, o, w.cas, w.agent.ID, ActivityQuery{})); !slices.Equal(got, []string{"Check the export"}) {
		t.Errorf("after a thread went: %v", got)
	}
	if err := o.DeleteThreadAgent(ctx, w.bob, w.agent.ID); err != nil {
		t.Fatal(err)
	}
	for _, person := range []string{w.bob, w.cas} {
		if _, err := o.AgentActivity(ctx, person, w.agent.ID, ActivityQuery{}, w.as(t, person)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("after the agent went: %v", err)
		}
	}
	// The member's thread stays, with its own cards.
	if acts := actionsIn(settledTurns(t, o, w.cas, one)); len(acts) != 1 || acts[0].Title != "Check the export" {
		t.Errorf("their thread keeps %+v", acts)
	}
}

// A deleted project leaves the time and the action in the log, as one that is
// out of reach does.
func TestAgentActivityOfADeletedProject(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID, w.pulse.ID)
	agent := must(o.st.GetThread(t.Context(), chatOwner, thread))(t).AgentID
	actingTurn(t, o, chatOwner, thread, createIssueCall(w.pulse.ID, "Pulse only"), createIssueCall(w.atlas.ID, "Check the export"))
	writeDB(t, o, `DELETE FROM project WHERE id = ?`, w.pulse.ID)
	log := logOf(t, o, chatOwner, agent, ActivityQuery{})
	if len(log.Entries) != 2 || len(log.Projects) != 1 || strings.Contains(mustJSON(t, log), "Pulse") {
		t.Fatalf("the log %s", mustJSON(t, log))
	}
	hidden := slices.IndexFunc(log.Entries, func(e model.AgentActivityEntry) bool { return e.Hidden })
	if hidden < 0 || log.Entries[hidden].Project.Access != model.SourceAccessMissing {
		t.Fatalf("the entry %+v", log.Entries)
	}
}

// Putting back an edit gives every field the agent changed its old value, as
// the person's own change, once, and also while the agent is paused.
func TestUndoAnIssueEdit(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	parent := createTestIssue(t, o, w.atlas.ID, "Epic", IssueInput{})
	blocker := createTestIssue(t, o, w.atlas.ID, "First this", IssueInput{})
	iss := createTestIssue(t, o, w.atlas.ID, "Fix the export", IssueInput{Status: issueStatusp(model.IssueBacklog), Description: strp("It breaks."),
		Labels: &[]string{"bug", "export"}, Priority: new(model.PriorityLow), ParentID: &parent.Identifier, BlockedBy: &[]string{blocker.Identifier}})
	last := createTestIssue(t, o, w.atlas.ID, "Later", IssueInput{})
	before := issueNow(t, o, iss.ID)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	agent := must(o.st.GetThread(ctx, chatOwner, thread))(t).AgentID
	a := actingTurn(t, o, chatOwner, thread, issueCall("update_issue", iss, map[string]any{
		"title": "  Repair   the export ", "description": "It breaks on dates.\n", "labels": []string{"Export", "bug", "dates"}, "priority": "urgent",
		"status": "todo", "parent": "", "blocked_by": []string{}, "before": last.Identifier,
	}))[0]
	if a.State != model.ActionDone {
		t.Fatalf("the edit: %s", a.text)
	}
	act := lastAction(t, o, chatOwner, thread)
	if first := must(o.st.ProjectIssueRefs(ctx, w.atlas.ID))(t)[0]; first.ID != iss.ID {
		t.Fatalf("it did not move: %+v", first)
	}
	if changed := issueNow(t, o, iss.ID); !act.CanUndo || changed.Title != "Repair the export" || changed.ParentID != "" || changed.Status != model.IssueTodo {
		t.Fatalf("card %+v, issue %+v", act, changed)
	}
	if err := o.PauseAgent(ctx, chatOwner, agent, true); err != nil {
		t.Fatal(err)
	}
	for range 2 { // a second time is a no-op
		got, err := undo(t, o, chatOwner, thread, act.ID)
		if err != nil || got.UndoneAt == nil || got.CanUndo || got.State != model.ActionDone {
			t.Fatalf("undone %+v, %v", got, err)
		}
	}
	after := issueNow(t, o, iss.ID)
	if after.Title != before.Title || after.Description != before.Description || !slices.Equal(after.Labels, before.Labels) || after.Priority != before.Priority ||
		after.Status != before.Status || after.ParentID != before.ParentID || !slices.Equal(after.BlockedBy, before.BlockedBy) {
		t.Errorf("before %+v\nafter %+v", before.Issue, after.Issue)
	}
	refs := must(o.st.ProjectIssueRefs(ctx, w.atlas.ID))(t)
	at := func(id string) int {
		return slices.IndexFunc(refs, func(r store.IssueRefRow) bool { return r.ID == id })
	}
	if at(iss.ID) != at(last.ID)+1 {
		t.Errorf("its place is %d, not after %d", at(iss.ID), at(last.ID))
	}
	events := issueEvents(t, o, iss.ID, "issue.updated")
	if e := events[len(events)-1]; len(events) != 2 || e.Payload["undo"] != true || strings.Contains(mustJSON(t, e.Payload), "agent") {
		t.Errorf("the timeline %s", mustJSON(t, events))
	}
	moves := issueEvents(t, o, iss.ID, "issue.status")
	if m := moves[len(moves)-1]; m.Payload["from"] != "todo" || m.Payload["to"] != "backlog" || m.Payload["by"] != Human.actor() {
		t.Errorf("the move %+v", m.Payload)
	}
	if e := logOf(t, o, chatOwner, agent, ActivityQuery{}).Entries[0]; e.UndoneAt == nil || e.CanUndo {
		t.Errorf("in the log %+v", e)
	}
	// The agent is told, so that it does not make the change again by itself.
	if err := o.PauseAgent(ctx, chatOwner, agent, false); err != nil {
		t.Fatal(err)
	}
	seen := captureTurns(t, o)
	if _, err := o.StartThreadTurn(WithSourceReader(ctx, everyProject), chatOwner, thread, "next", "And?", 0); err != nil {
		t.Fatal(err)
	}
	if h := <-seen; !slices.ContainsFunc(h, func(m turnText) bool {
		return m.Role == turnActionsRole && strings.Contains(m.Content, "put back by the person")
	}) {
		t.Errorf("the next turn reads %+v", h)
	}
	settledTurns(t, o, chatOwner, thread)
}

// One field that was changed since keeps all of them as they are, and says
// which. A change of another field stands beside it.
func TestUndoAfterALaterChange(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	iss := createTestIssue(t, o, w.atlas.ID, "Fix the export", IssueInput{Description: strp("It breaks.")})
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	actingTurn(t, o, chatOwner, thread, issueCall("update_issue", iss, map[string]any{"title": "Repair the export", "priority": "high"}))
	act := lastAction(t, o, chatOwner, thread)
	set := func(in IssueInput) {
		t.Helper()
		if _, err := o.UpdateIssue(ctx, w.atlas.ID, iss.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	set(IssueInput{Title: strp("Repair the CSV export"), Description: strp("It breaks on Mondays.")})
	_, err := undo(t, o, chatOwner, thread, act.ID)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "the title of "+iss.Identifier+" was changed since") {
		t.Fatalf("after a later change: %v", err)
	}
	if now := issueNow(t, o, iss.ID); now.Priority != model.PriorityHigh || now.Title != "Repair the CSV export" {
		t.Fatalf("half of it was put back: %+v", now.Issue)
	}
	set(IssueInput{Title: strp("Repair the export")})
	if _, err := undo(t, o, chatOwner, thread, act.ID); err != nil {
		t.Fatal(err)
	}
	if now := issueNow(t, o, iss.ID); now.Priority != model.PriorityNone || now.Title != "Fix the export" || now.Description != "It breaks on Mondays." {
		t.Fatalf("put back %+v", now.Issue)
	}
}

// A decision in triage goes back to where the issue was, until something was
// done with it.
func TestUndoATriageDecision(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	stays := createTestIssue(t, o, w.atlas.ID, "The one that stays", IssueInput{})
	for name, in := range map[string]map[string]any{
		"accept": {"decision": decisionAccept, "to": "todo"}, "dismiss": {"decision": decisionDismiss},
		"merge": {"decision": decisionMerge, "into": stays.Identifier},
	} {
		iss := inTriage(t, o, w.atlas.ID, "To "+name)
		if a := actingTurn(t, o, chatOwner, thread, issueCall("triage_issue", iss, in))[0]; a.State != model.ActionDone {
			t.Fatalf("%s: %s", name, a.text)
		}
		act := lastAction(t, o, chatOwner, thread)
		if got, err := undo(t, o, chatOwner, thread, act.ID); !act.CanUndo || err != nil || got.UndoneAt == nil {
			t.Fatalf("%s: %+v, %v", name, got, err)
		}
		if now := issueNow(t, o, iss.ID); now.Status != model.IssueTriage || now.CompletedAt != nil {
			t.Errorf("%s: the issue is %s, closed %v", name, now.Status, now.CompletedAt)
		}
	}

	iss := inTriage(t, o, w.atlas.ID, "Moved on")
	actingTurn(t, o, chatOwner, thread, issueCall("triage_issue", iss, map[string]any{"decision": decisionAccept}))
	act := lastAction(t, o, chatOwner, thread)
	if _, err := o.UpdateIssue(ctx, w.atlas.ID, iss.ID, IssueInput{Status: issueStatusp(model.IssueTodo)}); err != nil {
		t.Fatal(err)
	}
	if _, err := undo(t, o, chatOwner, thread, act.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("after it moved on: %v", err)
	}
	if _, err := o.UpdateIssue(ctx, w.atlas.ID, iss.ID, IssueInput{Status: issueStatusp(model.IssueBacklog)}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := o.st.CreateTask(ctx, model.Task{ID: "tsk_work", Title: "Work", Prompt: "p", RepoPath: w.atlas.Path, ProjectID: w.atlas.ID, IssueID: iss.ID,
		AgentKind: "claude", Status: model.TaskRunning, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := undo(t, o, chatOwner, thread, act.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "not finished") {
		t.Fatalf("with a task at work: %v", err)
	}
}

// What cannot be put back says why, and nothing changes: another kind of
// change, one that did not happen, one whose old values are not kept, and one
// in a project the person cannot open any more.
func TestUndoThatIsNotPossible(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	o, ctx := w.o, t.Context()
	iss := must(o.GetIssue(ctx, w.atlas.ID, w.atlasIssue))(t)
	thread := w.thread(t, w.cas)
	last := func(c toolCall) model.AgentAction {
		t.Helper()
		actingTurn(t, o, w.cas, thread, c)
		return lastAction(t, o, w.cas, thread)
	}
	refused := func(act model.AgentAction, why string) {
		t.Helper()
		if _, err := undo(t, o, w.cas, thread, act.ID); act.CanUndo || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), why) {
			t.Errorf("%s (%s): can %v, %v", act.Name, act.State, act.CanUndo, err)
		}
	}
	refused(last(createIssueCall(w.atlas.ID, "Check the export")), "cannot be put back")
	refused(last(issueCall("comment_issue", iss, map[string]any{"comment": "Seen."})), "cannot be put back")
	if _, err := o.SetThreadAgentLevel(ctx, w.cas, w.agent.ID, ThreadAgentLevel{Autonomy: new(model.AutonomyAsk), InstructionsVersion: 1}); err != nil {
		t.Fatal(err)
	}
	waits := last(issueCall("update_issue", iss, map[string]any{"title": "Later"}))
	refused(waits, "nothing to put back")
	if _, err := decide(t, o, w.cas, thread, waits.ID, "reject"); err != nil {
		t.Fatal(err)
	}
	refused(lastAction(t, o, w.cas, thread), "nothing to put back")

	if _, err := o.SetThreadAgentLevel(ctx, w.cas, w.agent.ID, ThreadAgentLevel{Autonomy: new(model.AutonomyManage), InstructionsVersion: 1}); err != nil {
		t.Fatal(err)
	}
	old := last(issueCall("update_issue", iss, map[string]any{"title": "Before the upgrade"}))
	writeDB(t, o, `UPDATE agent_action SET event_id = NULL WHERE id = ?`, old.ID)
	refused(lastAction(t, o, w.cas, thread), "did not keep")
	pruned := last(issueCall("update_issue", iss, map[string]any{"title": "Pruned"}))
	writeDB(t, o, `DELETE FROM event WHERE issue_id = ? AND type = 'issue.updated'`, iss.ID)
	if _, err := undo(t, o, w.cas, thread, pruned.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "not kept any more") {
		t.Errorf("after its event went: %v", err)
	}

	moved := last(issueCall("update_issue", iss, map[string]any{"title": "Out of reach"}))
	if !moved.CanUndo {
		t.Fatalf("the card %+v", moved)
	}
	if _, err := undo(t, o, w.bob, thread, moved.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("somebody else's action: %v", err)
	}
	w.opens(t, w.pulse)
	if _, err := undo(t, o, w.cas, thread, moved.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("in a project they lost: %v", err)
	}
	if lastAction(t, o, w.cas, thread).CanUndo {
		t.Error("it is still offered there")
	}
	if now := issueNow(t, o, iss.ID); now.Title != "Out of reach" {
		t.Errorf("the issue is %q", now.Title)
	}
}

// Undo needs what a person needs to edit the issue: a viewer's role does not
// do, although they may read the log.
func TestUndoNeedsTheRole(t *testing.T) {
	w := newShareWorld(t, model.AutonomyManage)
	o := w.o
	iss := must(o.GetIssue(t.Context(), w.atlas.ID, w.atlasIssue))(t)
	thread := w.thread(t, w.cas)
	actingTurn(t, o, w.cas, thread, issueCall("update_issue", iss, map[string]any{"title": "Changed"}))
	act := lastAction(t, o, w.cas, thread)
	grants := []model.ProjectGrant{{ProjectID: w.atlas.ID, Role: "viewer"}}
	w.user(t, w.cas, UpdateUserInput{Projects: &grants})
	if _, err := undo(t, o, w.cas, thread, act.ID); !errors.Is(err, ErrActionRole) {
		t.Fatalf("a viewer: %v", err)
	}
	if e := logOf(t, o, w.cas, w.agent.ID, ActivityQuery{}).Entries[0]; e.Hidden || e.Title == "" {
		t.Fatalf("a viewer reads %+v", e)
	}
	if now := issueNow(t, o, iss.ID); now.Title != "Changed" {
		t.Fatal(fmt.Sprintf("the issue is %q", now.Title))
	}
}
