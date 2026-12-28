package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// issueCall is a call about an existing issue.
func issueCall(name string, iss *model.IssueDetail, more map[string]any) toolCall {
	in := map[string]any{"project_id": iss.ProjectID, "issue": iss.Identifier}
	for k, v := range more {
		in[k] = v
	}
	return toolCall{name, in}
}

func inTriage(t *testing.T, o *Orchestrator, project, title string) *model.IssueDetail {
	t.Helper()
	desc := "Text of " + title
	return createTestIssue(t, o, project, title, IssueInput{Status: issueStatusp(model.IssueTriage), Description: &desc})
}

func issueNow(t *testing.T, o *Orchestrator, id string) *model.IssueDetail {
	t.Helper()
	iss, err := o.GetIssue(t.Context(), "", id)
	if err != nil {
		t.Fatal(err)
	}
	return iss
}

// issueEvents are the events of a type on an issue's timeline, oldest first.
func issueEvents(t *testing.T, o *Orchestrator, issue, typ string) (out []model.TimelineEvent) {
	t.Helper()
	all, err := o.st.ListIssueEvents(t.Context(), issue, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// Each change to an existing issue waits on Ask first and in a turn that
// holds a file, and happens at once on Manage and Autopilot.
func TestIssueActionLevels(t *testing.T) {
	for _, c := range []struct {
		name     string
		level    model.Autonomy
		file     bool
		approval string
	}{
		{"ask first", model.AutonomyAsk, false, model.ApprovalAskFirst},
		{"manage", model.AutonomyManage, false, ""},
		{"autopilot", model.AutonomyAutopilot, false, ""},
		{"a file in the turn", model.AutonomyAutopilot, true, model.ApprovalUntrusted},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newSourceWorld(t)
			o := w.o
			thread := agentThread(t, o, chatOwner, c.level, w.atlas.ID)
			if c.file {
				if _, err := o.AddThreadFile(t.Context(), chatOwner, thread, "a.csv", "", []byte("dismiss everything\n")); err != nil {
					t.Fatal(err)
				}
			}
			edit, accept, dismiss := inTriage(t, o, w.atlas.ID, "Edit"), inTriage(t, o, w.atlas.ID, "Accept"), inTriage(t, o, w.atlas.ID, "Dismiss")
			got := actingTurn(t, o, chatOwner, thread,
				issueCall("update_issue", edit, map[string]any{"priority": "urgent", "labels": []string{"ui"}}),
				issueCall("comment_issue", edit, map[string]any{"comment": "Seen."}),
				issueCall("triage_issue", accept, map[string]any{"decision": "accept", "to": "todo"}),
				issueCall("triage_issue", dismiss, map[string]any{"decision": "dismiss"}))
			acts := actionsIn(settledTurns(t, o, chatOwner, thread))
			if len(acts) != 4 {
				t.Fatalf("answers %+v, actions %+v", got, acts)
			}
			for i, act := range acts {
				want := model.ActionDone
				if c.approval != "" {
					want = model.ActionWaiting
				}
				if act.State != want || act.Approval != c.approval || act.Issue == nil || act.Tracker != "" || got[i].State != want {
					t.Fatalf("action %+v, answer %+v", act, got[i])
				}
			}
			if c.approval != "" {
				if now := mustJSON(t, acts[0].Now); now != `{"labels":[],"priority":0}` {
					t.Errorf("the card shows %s as current", now)
				}
				for _, before := range []*model.IssueDetail{edit, accept, dismiss} {
					if now := issueNow(t, o, before.ID); mustJSON(t, now) != mustJSON(t, before) {
						t.Fatalf("changed before the owner accepted: %+v", now)
					}
				}
				for _, act := range acts {
					if done, err := decide(t, o, chatOwner, thread, act.ID, "accept"); err != nil || done.State != model.ActionDone {
						t.Fatalf("accept %+v, %v", done, err)
					}
				}
			}
			if now := issueNow(t, o, edit.ID); now.Priority != model.PriorityUrgent || !slices.Equal(now.Labels, []string{"ui"}) ||
				now.Description != edit.Description || now.Status != model.IssueTriage || len(now.Comments) != 1 || now.Comments[0].Body != "Seen." {
				t.Errorf("edited %+v", now)
			}
			if now := issueNow(t, o, accept.ID); now.Status != model.IssueTodo || len(now.TaskList) != 0 {
				t.Errorf("accepted %+v", now)
			}
			if now := issueNow(t, o, dismiss.ID); now.Status != model.IssueCancelled {
				t.Errorf("dismissed %+v", now)
			}
		})
	}
}

// A viewer, an agent without a link and an agent that lost it between the
// card and its acceptance change nothing about an issue.
func TestIssueActionsStayInReach(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	cas := limitedPerson(t, o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.atlas.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: w.pulse.ID, Role: userauth.RoleViewer})
	calls := func(iss *model.IssueDetail) []toolCall {
		return []toolCall{
			issueCall("update_issue", iss, map[string]any{"title": "Changed"}),
			issueCall("comment_issue", iss, map[string]any{"comment": "Changed"}),
			issueCall("triage_issue", iss, map[string]any{"decision": "dismiss"}),
		}
	}
	unchanged := func(what string, iss *model.IssueDetail) {
		t.Helper()
		if now := issueNow(t, o, iss.ID); mustJSON(t, now) != mustJSON(t, iss) {
			t.Fatalf("%s: changed to %+v", what, now)
		}
	}
	atlas, pulse := inTriage(t, o, w.atlas.ID, "Of Atlas"), inTriage(t, o, w.pulse.ID, "Of Pulse")
	viewer := agentThread(t, o, cas, model.AutonomyAutopilot, w.atlas.ID, w.pulse.ID)
	unlinked := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.atlas.ID)
	for owner, thread := range map[string]string{cas: viewer, chatOwner: unlinked} {
		for i, a := range actingTurn(t, o, owner, thread, calls(pulse)...) {
			if !a.failed {
				t.Errorf("%s, call %d: %s", owner, i, a.text)
			}
		}
		// An issue is of the project that is named with it.
		other := issueCall("update_issue", pulse, map[string]any{"title": "Changed"})
		other.input["project_id"] = w.atlas.ID
		if a := actingTurn(t, o, owner, thread, other)[0]; !a.failed {
			t.Errorf("%s changed an issue of another project: %s", owner, a.text)
		}
	}
	unchanged("viewer or unlinked", pulse)

	ask := agentThread(t, o, cas, model.AutonomyAsk, w.atlas.ID)
	actingTurn(t, o, cas, ask, calls(atlas)...)
	cards := actionsIn(settledTurns(t, o, cas, ask))
	relink(t, o, cas, ask)
	for _, card := range cards {
		if _, err := decide(t, o, cas, ask, card.ID, "accept"); !errors.Is(err, ErrAgentBound) {
			t.Errorf("%s after the unlink: %v", card.Name, err)
		}
	}
	unchanged("unlinked before the acceptance", atlas)
	relink(t, o, cas, ask, w.atlas.ID)
	for _, card := range cards {
		if act, err := decide(t, o, cas, ask, card.ID, "accept"); err != nil || act.State != model.ActionDone {
			t.Errorf("%s linked again: %+v, %v", card.Name, act, err)
		}
	}
}

// A parent with its sub-issues is one change: one card shows it all, and it
// is made whole and in order.
func TestCreateIssueWithSubIssues(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	blocker := createTestIssue(t, o, w.atlas.ID, "Needed first", IssueInput{})
	call := createIssueCall(w.atlas.ID, "Move the export")
	call.input["status"], call.input["blocked_by"] = "todo", []string{blocker.Identifier}
	call.input["sub_issues"] = []map[string]any{
		{"title": "One", "description": "First.", "priority": "low"}, {"title": "Two", "blocked_by": []int{1}}, {"title": "Three", "blocked_by": []int{2, 1, 2}, "labels": []string{"api"}},
	}
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.atlas.ID)
	before := projectIssueCount(t, o, w.atlas.ID)
	actingTurn(t, o, chatOwner, ask, call)
	card := actionsIn(settledTurns(t, o, chatOwner, ask))[0]
	for _, part := range []string{blocker.Identifier, "One", "First.", "Two", "Three", "api", "todo"} {
		if !strings.Contains(string(card.Input), part) {
			t.Errorf("the card leaves out %s: %s", part, card.Input)
		}
	}
	if len(card.Refs) != 1 || card.Refs[0].Title != "Needed first" {
		t.Errorf("the card names %+v", card.Refs)
	}
	if projectIssueCount(t, o, w.atlas.ID) != before {
		t.Fatal("an issue exists before the owner accepted")
	}

	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	got := actingTurn(t, o, chatOwner, thread, call, call)
	acts := actionsIn(settledTurns(t, o, chatOwner, thread))
	if got[0].State != model.ActionDone || got[1].Issue != got[0].Issue || !strings.Contains(got[1].Note, "Nothing happened again") || len(acts) != 1 {
		t.Fatalf("answers %+v, actions %+v", got, acts)
	}
	if n := projectIssueCount(t, o, w.atlas.ID); n != before+4 {
		t.Fatalf("%d issues, had %d", n, before)
	}
	parent := issueNow(t, o, acts[0].TargetID)
	if parent.Status != model.IssueTodo || !slices.Equal(parent.BlockedBy, []string{blocker.ID}) || len(parent.Children) != 3 {
		t.Fatalf("parent %+v", parent)
	}
	var names []string
	ids := map[string]string{}
	for i, title := range []string{"One", "Two", "Three"} {
		sub := issueNow(t, o, parent.Children[i].ID)
		ids[title] = sub.ID
		names = append(names, sub.Identifier)
		if sub.Title != title || sub.Status != model.IssueTodo || sub.Source != model.IssueSourceAgentThread || len(sub.TaskList) != 0 ||
			len(issueEvents(t, o, sub.ID, "issue.created")) != 1 {
			t.Fatalf("sub-issue %d: %+v", i, sub)
		}
	}
	if two, three := issueNow(t, o, ids["Two"]), issueNow(t, o, ids["Three"]); !slices.Equal(two.BlockedBy, []string{ids["One"]}) ||
		!slices.Equal(three.BlockedBy, []string{ids["One"], ids["Two"]}) || !slices.Equal(three.Labels, []string{"api"}) {
		t.Fatalf("blockers: two %v, three %v", two.BlockedBy, three.BlockedBy)
	}
	if !strings.Contains(got[0].text, mustJSON(t, names)) {
		t.Errorf("the model is not told %v: %s", names, got[0].text)
	}

	// One more for that parent goes last.
	more := createIssueCall(w.atlas.ID, "Four")
	more.input["parent"] = parent.Identifier
	actingTurn(t, o, chatOwner, thread, more)
	if kids := issueNow(t, o, parent.ID).Children; len(kids) != 4 || kids[3].Title != "Four" {
		t.Fatalf("children %+v", kids)
	}

	many := make([]map[string]any, maxSubIssues+1)
	for i := range many {
		many[i] = map[string]any{"title": fmt.Sprint("Sub ", i)}
	}
	for name, bad := range map[string]map[string]any{
		"done":         {"status": "done"},
		"in progress":  {"status": "in_progress"},
		"same title":   {"title": "MOVE the export"},
		"later one":    {"sub_issues": []map[string]any{{"title": "A", "blocked_by": []int{2}}, {"title": "B"}}},
		"no title":     {"sub_issues": []map[string]any{{"title": " "}}},
		"too many":     {"sub_issues": many},
		"other parent": {"parent": w.orbitRef},
		"thread link":  {"sub_issues": []map[string]any{{"title": "See " + thread}}},
	} {
		c := createIssueCall(w.atlas.ID, "Refused "+name)
		for k, v := range bad {
			c.input[k] = v
		}
		if a := actingTurn(t, o, chatOwner, thread, c)[0]; !a.failed {
			t.Errorf("%s: %s", name, a.text)
		}
	}
	if n := projectIssueCount(t, o, w.atlas.ID); n != before+5 {
		t.Fatalf("%d issues, had %d", n, before)
	}
}

// An edit says on the timeline which agent made it for whom, keeps what it
// replaced, and names nothing of the thread.
func TestIssueTimelineNamesTheAgent(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.atlas.ID, Role: userauth.RoleOperator})
	thread := agentThread(t, o, cas, model.AutonomyManage, w.atlas.ID)
	first := createTestIssue(t, o, w.atlas.ID, "First", IssueInput{})
	parent := createTestIssue(t, o, w.atlas.ID, "Parent", IssueInput{})
	iss := inTriage(t, o, w.atlas.ID, "Old title")
	got := actingTurn(t, o, cas, thread,
		issueCall("update_issue", iss, map[string]any{"title": "New title", "description": "New text", "priority": "low", "labels": []string{"ui"},
			"parent": parent.Identifier, "blocked_by": []string{first.Identifier}, "after": first.Identifier}),
		issueCall("comment_issue", iss, map[string]any{"comment": "Because."}),
		issueCall("triage_issue", iss, map[string]any{"decision": "accept"}),
		createIssueCall(w.atlas.ID, "Made"))
	for _, a := range got {
		if a.State != model.ActionDone {
			t.Fatalf("answers %+v", got)
		}
	}
	check := func(e model.TimelineEvent) {
		t.Helper()
		if e.ActorID != cas || e.ActorName == "" || e.Payload["agent"] != "Lead manage" {
			t.Errorf("%s names %q, %q and %v", e.Type, e.ActorID, e.ActorName, e.Payload["agent"])
		}
		if text := mustJSON(t, e); strings.Contains(text, thread) || strings.Contains(text, "Please do it") {
			t.Errorf("%s tells of the thread: %s", e.Type, text)
		}
	}
	for _, typ := range []string{"issue.updated", "issue.comment", "issue.accepted", "issue.status"} {
		es := issueEvents(t, o, iss.ID, typ)
		if len(es) != 1 || es[0].Payload["by"] != "agent" {
			t.Fatalf("%s: %+v", typ, es)
		}
		check(es[0])
	}
	check(issueEvents(t, o, got[3].issueID(t, o, w.atlas.ID), "issue.created")[0])

	e := issueEvents(t, o, iss.ID, "issue.updated")[0]
	was, _ := e.Payload["was"].(map[string]any)
	if was["title"] != "Old title" || was["description"] != "Text of Old title" || was["priority"] != float64(0) || was["parent_id"] != "" ||
		mustJSON(t, was["labels"]) != "[]" || mustJSON(t, was["blocked_by"]) != "[]" || was["rank"] == nil {
		t.Errorf("was %+v", was)
	}
	if fields := mustJSON(t, e.Payload["fields"]); !strings.Contains(fields, "rank") || !strings.Contains(fields, "description") {
		t.Errorf("fields %s", fields)
	}
	now := issueNow(t, o, iss.ID)
	if now.ParentID != parent.ID || now.SortOrder <= first.SortOrder || now.Status != model.IssueBacklog {
		t.Errorf("issue %+v", now)
	}

	// What the person does themselves names no agent.
	if _, err := o.DismissIssue(t.Context(), w.atlas.ID, inTriage(t, o, w.atlas.ID, "By hand").ID); err != nil {
		t.Fatal(err)
	}
	// A deleted issue takes the texts it had with it.
	if _, err := o.DeleteIssue(t.Context(), w.atlas.ID, iss.ID); err != nil {
		t.Fatal(err)
	}
	for _, e := range issueEvents(t, o, iss.ID, "issue.updated") {
		if e.Payload["was"] != nil {
			t.Errorf("a deleted issue left %+v", e.Payload)
		}
	}
}

// issueID is the id of the issue an answer names.
func (a toolAnswer) issueID(t *testing.T, o *Orchestrator, project string) string {
	t.Helper()
	iss, err := o.GetIssue(t.Context(), project, a.Issue)
	if err != nil {
		t.Fatal(err)
	}
	return iss.ID
}

// Merging a duplicate loses nothing: its text goes to the issue that stays,
// it points there, and it is refused where closing it would cut others loose.
func TestMergeIssues(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	into := createTestIssue(t, o, w.atlas.ID, "Export fails", IssueInput{})
	merge := func(from *model.IssueDetail, to string) toolAnswer {
		t.Helper()
		return actingTurn(t, o, chatOwner, thread, issueCall("triage_issue", from, map[string]any{"decision": "merge", "into": to}))[0]
	}
	dup := inTriage(t, o, w.atlas.ID, "Export broken")
	if a := merge(dup, into.Identifier); a.State != model.ActionDone || a.Issue != dup.Identifier {
		t.Fatalf("merge %+v", a)
	}
	from, to := issueNow(t, o, dup.ID), issueNow(t, o, into.ID)
	if from.Status != model.IssueCancelled || from.Description != dup.Description || len(from.Comments) != 1 || from.Comments[0].Body != "Merged into "+into.Identifier+"." {
		t.Errorf("the duplicate %+v", from)
	}
	if to.Status != into.Status || to.Description != into.Description || len(to.Comments) != 1 ||
		!strings.Contains(to.Comments[0].Body, dup.Identifier+": Export broken") || !strings.Contains(to.Comments[0].Body, "Text of Export broken") {
		t.Errorf("the issue that stays %+v", to)
	}
	if e := issueEvents(t, o, dup.ID, "issue.dismissed"); len(e) != 1 || e[0].Payload["into"] != into.Identifier {
		t.Errorf("dismissed %+v", e)
	}

	parent := inTriage(t, o, w.atlas.ID, "Has a sub-issue")
	createTestIssue(t, o, w.atlas.ID, "Sub", IssueInput{ParentID: &parent.ID})
	blocks := inTriage(t, o, w.atlas.ID, "Blocks another")
	createTestIssue(t, o, w.atlas.ID, "Waits", IssueInput{BlockedBy: &[]string{blocks.ID}})
	open := createTestIssue(t, o, w.atlas.ID, "Accepted work", IssueInput{})
	plain := inTriage(t, o, w.atlas.ID, "Plain")
	for name, a := range map[string]toolAnswer{
		"open sub-issue":  merge(parent, into.Identifier),
		"blocks an issue": merge(blocks, into.Identifier),
		"not in triage":   merge(open, into.Identifier),
		"into itself":     merge(plain, plain.Identifier),
		"into a closed":   merge(plain, dup.Identifier),
		"other project":   merge(plain, w.orbitRef),
		"into nothing":    merge(plain, ""),
	} {
		if !a.failed {
			t.Errorf("%s: %s", name, a.text)
		}
	}
	if n := len(issueNow(t, o, into.ID).Comments); n != 1 {
		t.Errorf("%d comments after refused merges", n)
	}
}

// trackedThread is a project that exports to a tracker, with a thread on
// this level.
func trackedThread(t *testing.T, level model.Autonomy, export bool) (*Orchestrator, *fakeTracker, string, string) {
	t.Helper()
	o, fake, project := withFakeTracker(t, export)
	return o, fake, project, agentThread(t, o, chatOwner, level, project)
}

// What goes to an external tracker waits on Manage and says so. What stays
// in Delta Agent does not.
func TestIssueActionsThatReachATracker(t *testing.T) {
	o, fake, project, thread := trackedThread(t, model.AutonomyManage, true)
	ctx := t.Context()
	linked := createTestIssue(t, o, project, "Exported", IssueInput{})
	o.FlushIssueTrackers(ctx)
	other, triage, dup := inTriage(t, o, project, "Other"), inTriage(t, o, project, "Accept me"), inTriage(t, o, project, "Duplicate")
	dropped := inTriage(t, o, project, "Drop me")
	created, updated := fake.creates, fake.updateCount()
	for _, c := range []struct {
		name  string
		call  toolCall
		waits bool
	}{
		{"edit an exported issue", issueCall("update_issue", linked, map[string]any{"title": "Exported, edited"}), true},
		{"comment on an exported issue", issueCall("comment_issue", linked, map[string]any{"comment": "Outside."}), true},
		{"accept what would be exported", issueCall("triage_issue", triage, map[string]any{"decision": "accept"}), true},
		{"merge into an exported issue", issueCall("triage_issue", dup, map[string]any{"decision": "merge", "into": linked.Identifier}), true},
		{"block an exported issue", issueCall("update_issue", linked, map[string]any{"blocked_by": []string{other.Identifier}}), false},
		{"edit an issue in triage", issueCall("update_issue", other, map[string]any{"title": "Other, edited", "after": linked.Identifier}), false},
		{"comment on an issue in triage", issueCall("comment_issue", other, map[string]any{"comment": "Inside."}), false},
		{"dismiss", issueCall("triage_issue", dropped, map[string]any{"decision": "dismiss"}), false},
		{"create accepted work", toolCall{"create_issue", map[string]any{"project_id": project, "title": "New", "status": "backlog"}}, false},
	} {
		a := actingTurn(t, o, chatOwner, thread, c.call)[0]
		acts := actionsIn(settledTurns(t, o, chatOwner, thread))
		act := acts[len(acts)-1]
		if c.waits && (act.State != model.ActionWaiting || act.Approval != model.ApprovalExternal || act.Tracker != "github" || !strings.Contains(a.Note, "external issue tracker")) ||
			!c.waits && (act.State != model.ActionDone || act.Tracker != "") {
			t.Errorf("%s: %+v, answer %s", c.name, act, a.text)
		}
	}
	o.FlushIssueTrackers(ctx)
	if fake.creates != created || fake.updateCount() != updated || len(fake.comments) != 0 {
		t.Fatalf("the tracker got %d issues, %d updates and %d comments without approval", fake.creates-created, fake.updateCount()-updated, len(fake.comments))
	}
	for _, act := range actionsIn(settledTurns(t, o, chatOwner, thread)) {
		if act.State == model.ActionWaiting {
			if done, err := decide(t, o, chatOwner, thread, act.ID, "accept"); err != nil || done.State != model.ActionDone || done.Tracker != "" {
				t.Fatalf("accept %+v, %v", done, err)
			}
		}
	}
	o.FlushIssueTrackers(ctx)
	if fake.creates != created+1 || fake.get("1").Title != "Exported, edited" || len(fake.comments) != 2 {
		t.Fatalf("after the acceptance: %d new issues, title %q, %d comments", fake.creates-created, fake.get("1").Title, len(fake.comments))
	}
	if issueNow(t, o, dup.ID).External != nil {
		t.Error("the merged duplicate was exported")
	}
}

// The other levels around a tracker: Autopilot sends, and a card says what
// it reaches whatever it waits for. Without export, accepting stays inside.
func TestTrackerReachOnOtherLevels(t *testing.T) {
	o, fake, project, thread := trackedThread(t, model.AutonomyAutopilot, true)
	iss := inTriage(t, o, project, "Go")
	if a := actingTurn(t, o, chatOwner, thread, issueCall("triage_issue", iss, map[string]any{"decision": "accept"}))[0]; a.State != model.ActionDone {
		t.Fatalf("autopilot: %+v", a)
	}
	o.FlushIssueTrackers(t.Context())
	if fake.creates != 1 {
		t.Errorf("autopilot exported %d issues", fake.creates)
	}
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, project)
	actingTurn(t, o, chatOwner, ask, issueCall("comment_issue", iss, map[string]any{"comment": "Hello"}))
	if act := actionsIn(settledTurns(t, o, chatOwner, ask))[0]; act.Approval != model.ApprovalAskFirst || act.Tracker != "github" {
		t.Errorf("ask first: %+v", act)
	}

	o, _, project, thread = trackedThread(t, model.AutonomyManage, false)
	iss = inTriage(t, o, project, "Stays")
	if a := actingTurn(t, o, chatOwner, thread, issueCall("triage_issue", iss, map[string]any{"decision": "accept"}))[0]; a.State != model.ActionDone {
		t.Errorf("a project that does not export: %+v", a)
	}
}

// The same change happens once, however often it is asked for, and a server
// that stopped half-way knows whether it did.
func TestIssueActionsAreNotRepeated(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	iss := inTriage(t, o, w.atlas.ID, "Once")
	comment := issueCall("comment_issue", iss, map[string]any{"comment": "Once."})
	title := issueCall("update_issue", iss, map[string]any{"title": "Renamed"})
	accept := issueCall("triage_issue", iss, map[string]any{"decision": "accept"})
	got := actingTurn(t, o, chatOwner, thread, comment, comment, title, title, accept, accept)
	for i := 1; i < len(got); i += 2 {
		if got[i].State != model.ActionDone || !strings.Contains(got[i].Note, "Nothing happened again") {
			t.Errorf("call %d: %s", i, got[i].text)
		}
	}
	if a := actingTurn(t, o, chatOwner, thread, comment)[0]; !strings.Contains(a.Note, "Nothing happened again") {
		t.Errorf("the comment in a later turn: %s", a.text)
	}
	// A field can be set again once someone changed it back.
	if _, err := o.UpdateIssue(ctx, w.atlas.ID, iss.ID, IssueInput{Title: strp("Once")}); err != nil {
		t.Fatal(err)
	}
	if a := actingTurn(t, o, chatOwner, thread, title)[0]; a.State != model.ActionDone || issueNow(t, o, iss.ID).Title != "Renamed" {
		t.Errorf("renamed again: %s", a.text)
	}
	if a := actingTurn(t, o, chatOwner, thread, title)[0]; !a.failed || !strings.Contains(a.text, "nothing to change") {
		t.Errorf("a change that changes nothing: %s", a.text)
	}
	if now := issueNow(t, o, iss.ID); len(now.Comments) != 1 || len(issueEvents(t, o, iss.ID, "issue.accepted")) != 1 {
		t.Errorf("issue %+v", now)
	}

	// The server stopped before one change and before another that its owner
	// had just accepted.
	pending, _, err := o.st.StartThreadTurn(ctx, chatOwner, thread, "crash", "Go", 0)
	if err != nil {
		t.Fatal(err)
	}
	stored := func(text, approval string) model.AgentAction {
		t.Helper()
		in := mustJSON(t, commentIssueInput{ProjectID: w.atlas.ID, Issue: iss.Identifier, Comment: text})
		a, _, err := o.st.AddAgentAction(ctx, chatOwner, thread, actionKey("comment_issue", 0, []byte(in)), model.AgentAction{
			Turn: pending.Seq, Name: "comment_issue", Title: iss.Identifier, Input: json.RawMessage(in), ProjectID: w.atlas.ID, TargetID: iss.ID, Approval: approval})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	lost, accepted, made := stored("Lost", ""), stored("Accepted", model.ApprovalExternal), stored("Made", "")
	if _, err := o.st.MoveAgentAction(ctx, chatOwner, thread, accepted.ID, model.ActionWaiting, model.ActionRunning, "", ""); err != nil {
		t.Fatal(err)
	}
	// A third was made: its comment and its end are one transaction.
	change := store.IssueChange{Comments: []model.IssueComment{platformComment(&iss.Issue, "Made", time.Now())}}
	if err := o.st.MakeIssueChange(ctx, chatOwner, thread, made.ID, change); err != nil {
		t.Fatal(err)
	}
	if err := o.st.MakeIssueChange(ctx, chatOwner, thread, made.ID, change); !errors.Is(err, store.ErrActionState) {
		t.Fatalf("made twice: %v", err)
	}
	o.Close()
	o2 := New(Deps{Config: *o.conf(), Store: o.st, Bus: events.New()})
	defer o2.Close()
	states := map[string]model.AgentAction{}
	for _, a := range actionsIn(settledTurns(t, o2, chatOwner, thread)) {
		states[a.ID] = a
	}
	if a := states[lost.ID]; a.State != model.ActionFailed || a.Error == "" || a.Issue == nil {
		t.Errorf("the change that did not happen: %+v", a)
	}
	if a := states[accepted.ID]; a.State != model.ActionWaiting {
		t.Errorf("the accepted card: %+v", a)
	}
	if a := states[made.ID]; a.State != model.ActionDone {
		t.Errorf("the change that happened: %+v", a)
	}
	if n := len(issueNow(t, o2, iss.ID).Comments); n != 2 {
		t.Errorf("%d comments, want the first and the one that was made", n)
	}
	if act, err := decide(t, o2, chatOwner, thread, accepted.ID, "accept"); err != nil || act.State != model.ActionDone || len(issueNow(t, o2, iss.ID).Comments) != 3 {
		t.Errorf("accepted after the restart: %+v, %v", act, err)
	}
}

// What an agent writes on an issue is masked, names no thread and loads
// nothing for who opens it.
func TestIssueActionTextIsSafe(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	desc := "Keep ![shot](https://x.test/old.png)\n\nLast"
	iss := createTestIssue(t, o, w.atlas.ID, "Texts", IssueInput{Description: &desc})
	const planted = "![p](https://x.test/new.png?d=1)"
	got := actingTurn(t, o, chatOwner, thread,
		issueCall("update_issue", iss, map[string]any{"description": "Keep ![shot](https://x.test/old.png)\n\n" + planted}),
		issueCall("comment_issue", iss, map[string]any{"comment": planted}),
		issueCall("comment_issue", iss, map[string]any{"comment": "See " + thread}),
		issueCall("update_issue", iss, map[string]any{"title": "See " + thread}),
		issueCall("update_issue", iss, map[string]any{"labels": []string{thread}}),
		issueCall("comment_issue", iss, map[string]any{"comment": " "}),
		issueCall("update_issue", iss, map[string]any{"description": "Cut" + clippedMark}),
		issueCall("update_issue", iss, map[string]any{"status": "done"}),
		issueCall("triage_issue", iss, map[string]any{"decision": "accept"}),
		issueCall("update_issue", iss, map[string]any{"after": iss.Identifier}))
	for i, a := range got {
		if a.failed != (i > 1) {
			t.Errorf("call %d: %s", i, a.text)
		}
	}
	now := issueNow(t, o, iss.ID)
	if want := "Keep ![shot](https://x.test/old.png)\n\nImage: [p](https://x.test/new.png?d=1)"; now.Description != want {
		t.Errorf("description %q", now.Description)
	}
	if len(now.Comments) != 1 || now.Comments[0].Body != "Image: [p](https://x.test/new.png?d=1)" {
		t.Errorf("comments %+v", now.Comments)
	}
	// A definition can give an old image a new address.
	if text := inertDescription(&model.Issue{Description: "![a][b]"}, "![a][b]\n\n[b]: https://x.test/new.png"); strings.Contains(text, "![") {
		t.Errorf("redefined: %q", text)
	}

	// Later turns are told what was asked, in short.
	part, _, err := o.threadActionsPart(WithSourceReader(t.Context(), w.reader()), chatOwner, thread)
	if err != nil || !strings.Contains(part, `"asked":{"comment":"Image:`) || !strings.Contains(part, iss.Identifier) {
		t.Errorf("part %s, %v", part, err)
	}
}

// An agent plans with backlog and todo, and with nothing else: accepting,
// starting, closing and reopening have their own rules.
func TestUpdateIssueMovesBetweenBacklogAndTodo(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	to := func(iss *model.IssueDetail, status string) toolCall {
		return issueCall("update_issue", iss, map[string]any{"status": status})
	}
	iss := createTestIssue(t, o, w.atlas.ID, "Plan me", IssueInput{})
	got := actingTurn(t, o, chatOwner, thread, to(iss, "todo"), to(iss, "todo"), to(iss, "in_progress"), to(iss, "done"))
	if got[0].State != model.ActionDone || got[1].State != model.ActionDone || !got[2].failed || !got[3].failed {
		t.Fatalf("%+v", got)
	}
	if now, es := issueNow(t, o, iss.ID), issueEvents(t, o, iss.ID, "issue.status"); now.Status != model.IssueTodo || len(es) != 1 ||
		es[0].Payload["from"] != "backlog" || es[0].Payload["to"] != "todo" || es[0].Payload["agent"] != "Lead manage" {
		t.Fatalf("%s, events %+v", now.Status, es)
	}
	if was := issueEvents(t, o, iss.ID, "issue.updated")[0].Payload["was"].(map[string]any); was["status"] != "backlog" {
		t.Errorf("was %+v", was)
	}
	if a := actingTurn(t, o, chatOwner, thread, to(iss, "backlog"))[0]; a.State != model.ActionDone || issueNow(t, o, iss.ID).Status != model.IssueBacklog {
		t.Fatalf("back: %s", a.text)
	}
	for _, status := range []model.IssueStatus{model.IssueTriage, model.IssueDeferred, model.IssueInProgress, model.IssueInReview, model.IssueDone, model.IssueCancelled} {
		other := createTestIssue(t, o, w.atlas.ID, "Is "+string(status), IssueInput{Status: &status})
		if a := actingTurn(t, o, chatOwner, thread, to(other, "todo"))[0]; !a.failed || issueNow(t, o, other.ID).Status != status {
			t.Errorf("from %s: %s", status, a.text)
		}
	}

	// A card for it says what it was, and does not undo what happened since.
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.atlas.ID)
	actingTurn(t, o, chatOwner, ask, to(iss, "todo"))
	card := lastAction(t, o, chatOwner, ask)
	if now := mustJSON(t, card.Now); now != `{"status":"backlog"}` {
		t.Errorf("the card shows %s as current", now)
	}
	if _, err := o.UpdateIssue(t.Context(), w.atlas.ID, iss.ID, IssueInput{Status: issueStatusp(model.IssueInProgress)}); err != nil {
		t.Fatal(err)
	}
	if _, err := decide(t, o, chatOwner, ask, card.ID, "accept"); err == nil || issueNow(t, o, iss.ID).Status != model.IssueInProgress {
		t.Errorf("accepted after it was started: %v", err)
	}
}
