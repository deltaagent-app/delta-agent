package orchestrator

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

// runningTaskOn links a running task to an issue, which moves it to in progress.
func runningTaskOn(t *testing.T, o *Orchestrator, iss *model.IssueDetail, id string) {
	t.Helper()
	if err := o.st.CreateTask(t.Context(), model.Task{ID: id, ProjectID: iss.ProjectID, IssueID: iss.ID, Title: "Task " + id, Prompt: "Go",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskRunning, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	o.syncIssueStatus(t.Context(), iss.ID, id)
}

func newestAction(t *testing.T, o *Orchestrator, thread string) model.AgentAction {
	t.Helper()
	acts := actionsIn(settledTurns(t, o, chatOwner, thread))
	if len(acts) == 0 {
		t.Fatal("no action")
	}
	return acts[len(acts)-1]
}

// Cancelling and reopening wait for the person at every level. Rejecting
// leaves the issue, accepting moves it with the reason in its history, and a
// running task, sub-issues and waiting issues stay as they are.
func TestCancelAndReopenAlwaysWait(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			w := newSourceWorld(t)
			o := w.o
			thread := agentThread(t, o, chatOwner, level, w.atlas.ID)
			iss := createTestIssue(t, o, w.atlas.ID, "Give up", IssueInput{})
			sub := createTestIssue(t, o, w.atlas.ID, "Part", IssueInput{ParentID: &iss.ID})
			next := createTestIssue(t, o, w.atlas.ID, "Later", IssueInput{BlockedBy: &[]string{iss.ID}})
			runningTaskOn(t, o, iss, "tsk_live")
			cancel := issueCall("cancel_issue", iss, map[string]any{"reason": "Not wanted any more."})

			got := actingTurn(t, o, chatOwner, thread, cancel)[0]
			act := newestAction(t, o, thread)
			if got.State != model.ActionWaiting || act.State != model.ActionWaiting || act.Approval != model.ApprovalCancelling {
				t.Fatalf("answer %s, action %+v", got.text, act)
			}
			want := `{"open_sub_issues":["` + sub.Identifier + `"],"open_tasks":["Task tsk_live"],"status":"in_progress","waiting_issues":["` + next.Identifier + `"]}`
			if now := mustJSON(t, act.Now); now != want {
				t.Errorf("the card shows %s, want %s", now, want)
			}
			if _, err := decide(t, o, chatOwner, thread, act.ID, "reject"); err != nil {
				t.Fatal(err)
			}
			if now := issueNow(t, o, iss.ID); now.Status != model.IssueInProgress {
				t.Fatalf("after the rejection it is %s", now.Status)
			}

			// The same words again in a later reply are a new card.
			actingTurn(t, o, chatOwner, thread, cancel, cancel)
			if done, err := decide(t, o, chatOwner, thread, newestAction(t, o, thread).ID, "accept"); err != nil || done.State != model.ActionDone {
				t.Fatalf("accept %+v, %v", done, err)
			}
			now := issueNow(t, o, iss.ID)
			events := issueEvents(t, o, iss.ID, "issue.status")
			last := events[len(events)-1].Payload
			if now.Status != model.IssueCancelled || last["reason"] != "Not wanted any more." || last["accepted"] != true || last["by"] != "agent" {
				t.Fatalf("status %s, history %+v", now.Status, last)
			}
			if task := must(o.st.GetTask(t.Context(), "tsk_live"))(t); task.Status != model.TaskRunning {
				t.Errorf("the task is %s", task.Status)
			}
			if part := issueNow(t, o, sub.ID); part.Status.Closed() {
				t.Errorf("the sub-issue is %s", part.Status)
			}
			if a := actingTurn(t, o, chatOwner, thread, issueCall("cancel_issue", sub, map[string]any{"reason": "Too."}))[0]; a.State != model.ActionWaiting {
				t.Errorf("a sub-issue of a cancelled one: %s", a.text)
			}

			reopen := issueCall("reopen_issue", iss, map[string]any{"reason": "Wanted after all.", "to": "todo"})
			actingTurn(t, o, chatOwner, thread, reopen)
			act = newestAction(t, o, thread)
			if act.State != model.ActionWaiting || act.Approval != model.ApprovalReopening {
				t.Fatalf("reopen %+v", act)
			}
			if _, err := decide(t, o, chatOwner, thread, act.ID, "reject"); err != nil {
				t.Fatal(err)
			}
			if now := issueNow(t, o, iss.ID); now.Status != model.IssueCancelled {
				t.Fatalf("after the rejection it is %s", now.Status)
			}
			actingTurn(t, o, chatOwner, thread, reopen)
			if done, err := decide(t, o, chatOwner, thread, newestAction(t, o, thread).ID, "accept"); err != nil || done.State != model.ActionDone {
				t.Fatalf("accept %+v, %v", done, err)
			}
			// Its task is still running, so it follows that.
			if now := issueNow(t, o, iss.ID); now.Status != model.IssueInProgress {
				t.Errorf("reopened with a running task it is %s", now.Status)
			}
		})
	}
}

// Reopening moves only the issue itself: neither its parent nor its
// sub-issues, open or closed.
func TestReopenLeavesParentAndSubIssues(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.atlas.ID)
	closed := func(title, parent string, to model.IssueStatus) *model.IssueDetail {
		iss := createTestIssue(t, o, w.atlas.ID, title, IssueInput{ParentID: &parent})
		return must(o.UpdateIssue(t.Context(), "", iss.ID, IssueInput{Status: issueStatusp(to)}))(t)
	}
	top := closed("Top", "", model.IssueDone)
	middle := closed("Middle", top.ID, model.IssueCancelled)
	finished := closed("Finished part", middle.ID, model.IssueDone)
	dropped := closed("Dropped part", middle.ID, model.IssueCancelled)
	open := createTestIssue(t, o, w.atlas.ID, "Open part", IssueInput{ParentID: &middle.ID})
	want := map[string]model.IssueStatus{top.ID: model.IssueDone, middle.ID: model.IssueCancelled,
		finished.ID: model.IssueDone, dropped.ID: model.IssueCancelled, open.ID: open.Status}
	check := func(when string) {
		t.Helper()
		for id, status := range want {
			if now := issueNow(t, o, id); now.Status != status {
				t.Errorf("%s: %s is %s, want %s", when, now.Title, now.Status, status)
			}
		}
	}
	reopen := func(iss *model.IssueDetail, answer string) {
		t.Helper()
		actingTurn(t, o, chatOwner, thread, issueCall("reopen_issue", iss, map[string]any{"reason": "Wanted after all."}))
		act := newestAction(t, o, thread)
		if act.State != model.ActionWaiting || act.Approval != model.ApprovalReopening {
			t.Fatalf("reopen %s: %+v", iss.Title, act)
		}
		check(iss.Title + " waits")
		if _, err := decide(t, o, chatOwner, thread, act.ID, answer); err != nil {
			t.Fatal(err)
		}
	}

	// It has sub-issues and is itself a sub-issue of a closed one.
	reopen(middle, "reject")
	check("rejected")
	reopen(middle, "accept")
	want[middle.ID] = model.IssueBacklog
	check("a sub-issue with sub-issues")

	reopen(top, "accept")
	want[top.ID] = model.IssueBacklog
	check("its parent")

	reopen(finished, "accept")
	want[finished.ID] = model.IssueBacklog
	check("a part of an open issue")

	if now := issueNow(t, o, middle.ID); now.ParentID != top.ID || len(now.Children) != 3 {
		t.Errorf("parent %q, %d sub-issues", now.ParentID, len(now.Children))
	}
}

func TestCancelAndReopenRefuse(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.atlas.ID)
	open := createTestIssue(t, o, w.atlas.ID, "Open", IssueInput{})
	proposed := inTriage(t, o, w.atlas.ID, "Proposed")
	got := actingTurn(t, o, chatOwner, thread,
		issueCall("reopen_issue", open, map[string]any{"reason": "Again."}),
		issueCall("cancel_issue", proposed, map[string]any{"reason": "No."}),
		issueCall("cancel_issue", open, map[string]any{"reason": " "}))
	for i, want := range []string{"not closed", "triage_issue", "reason must be"} {
		if !got[i].failed || !strings.Contains(got[i].text, want) {
			t.Errorf("call %d: %s, want %q", i, got[i].text, want)
		}
	}

	// A card that waits is refused once the person has done it themselves.
	actingTurn(t, o, chatOwner, thread, issueCall("cancel_issue", open, map[string]any{"reason": "No."}))
	act := newestAction(t, o, thread)
	must(o.UpdateIssue(t.Context(), "", open.ID, IssueInput{Status: issueStatusp(model.IssueDone)}))(t)
	if _, err := decide(t, o, chatOwner, thread, act.ID, "accept"); err == nil || !strings.Contains(err.Error(), "done already") {
		t.Errorf("accept of a stale card: %v", err)
	}
}

// A linked issue's card names the tracker, which hears nothing before the
// person accepts.
func TestCancelAndReopenATrackerIssue(t *testing.T) {
	o, fake, project, thread := trackedThread(t, model.AutonomyAutopilot, true)
	ctx := t.Context()
	iss := createTestIssue(t, o, project, "Exported", IssueInput{})
	o.FlushIssueTrackers(ctx)
	for _, step := range []struct {
		tool, approval string
		to             model.IssueStatus
	}{
		{"cancel_issue", model.ApprovalCancelling, model.IssueCancelled},
		{"reopen_issue", model.ApprovalReopening, model.IssueBacklog},
	} {
		before := fake.updateCount()
		actingTurn(t, o, chatOwner, thread, issueCall(step.tool, iss, map[string]any{"reason": "Because."}))
		act := newestAction(t, o, thread)
		o.FlushIssueTrackers(ctx)
		if act.State != model.ActionWaiting || act.Approval != step.approval || act.Tracker != "github" || fake.updateCount() != before {
			t.Fatalf("%s: %+v, %d updates", step.tool, act, fake.updateCount()-before)
		}
		if done, err := decide(t, o, chatOwner, thread, act.ID, "accept"); err != nil || done.State != model.ActionDone {
			t.Fatalf("%s: accept %+v, %v", step.tool, done, err)
		}
		o.FlushIssueTrackers(ctx)
		if now := issueNow(t, o, iss.ID); now.Status != step.to || fake.updateCount() == before {
			t.Errorf("%s: status %s, %d updates", step.tool, now.Status, fake.updateCount()-before)
		}
	}
}

// An agent assigns only members of the project, clears the assignee, and the
// person can put it back.
func TestAssignIssue(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.atlas.ID, Role: userauth.RoleOperator})
	no := false
	must(o.CreateUser(t.Context(), CreateUserInput{Username: "out", Role: userauth.RoleOperator, Password: "out-password-1", AllProjects: &no,
		Projects: []model.ProjectGrant{{ProjectID: w.pulse.ID, Role: userauth.RoleOperator}}}))(t)
	thread := agentThread(t, o, cas, model.AutonomyManage, w.atlas.ID)
	iss := createTestIssue(t, o, w.atlas.ID, "Whose", IssueInput{})
	assign := func(who string) toolAnswer {
		return actingTurn(t, o, cas, thread, issueCall("update_issue", iss, map[string]any{"assignee": who}))[0]
	}
	if a := assign("out"); !a.failed || !strings.Contains(a.text, "no member") || !strings.Contains(a.text, "(cas)") || strings.Contains(a.text, "(out)") {
		t.Errorf("a stranger: %s", a.text)
	}
	for _, who := range []string{"me", "CAS", cas} {
		createTestIssue(t, o, w.atlas.ID, "Other "+who, IssueInput{})
		if a := assign(who); who == "me" && (a.State != model.ActionDone || issueNow(t, o, iss.ID).Assignee != cas) {
			t.Errorf("%s: %s, assignee %q", who, a.text, issueNow(t, o, iss.ID).Assignee)
		}
	}
	got := actingTurn(t, o, cas, thread, toolCall{"get_issue", map[string]any{"project_id": w.atlas.ID, "issue": iss.Identifier}})[0]
	if !strings.Contains(string(got.Data), `"assignee":"cas (cas)"`) {
		t.Errorf("get_issue: %s", got.Data)
	}
	if a := assign(""); a.State != model.ActionDone || issueNow(t, o, iss.ID).Assignee != "" {
		t.Fatalf("clear: %s", a.text)
	}
	acts := actionsIn(settledTurns(t, o, cas, thread))
	reader, _, err := o.ownerReader(t.Context(), cas, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.UndoAgentAction(t.Context(), cas, thread, acts[len(acts)-1].ID, reader); err != nil {
		t.Fatal(err)
	}
	if now := issueNow(t, o, iss.ID); now.Assignee != cas {
		t.Errorf("after the undo: %q", now.Assignee)
	}
}

// On Ask first, setting and clearing the assignee wait on a card that says who
// it is now. Rejecting keeps them, accepting puts the change on the timeline.
func TestAssignIssueOnACard(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	cas := limitedPerson(t, o, userauth.RoleOperator, model.ProjectGrant{ProjectID: w.atlas.ID, Role: userauth.RoleOperator})
	thread := agentThread(t, o, cas, model.AutonomyAsk, w.atlas.ID)
	iss := createTestIssue(t, o, w.atlas.ID, "Whose", IssueInput{})
	for _, step := range []struct{ name, who, was, to string }{
		{"set", "cas", "", cas},
		{"clear", "", cas, ""},
	} {
		for _, answer := range []string{"reject", "accept"} {
			actingTurn(t, o, cas, thread, issueCall("update_issue", iss, map[string]any{"assignee": step.who}))
			acts := actionsIn(settledTurns(t, o, cas, thread))
			act := acts[len(acts)-1]
			var input struct {
				Assignee *string `json:"assignee"`
			}
			if err := json.Unmarshal(act.Input, &input); err != nil {
				t.Fatal(err)
			}
			if act.State != model.ActionWaiting || act.Approval != model.ApprovalAskFirst || input.Assignee == nil || *input.Assignee != step.to ||
				mustJSON(t, act.Now) != mustJSON(t, map[string]string{"assignee": step.was}) {
				t.Fatalf("%s, %s: the card is %+v, input %s", step.name, answer, act, act.Input)
			}
			if now := issueNow(t, o, iss.ID); now.Assignee != step.was {
				t.Fatalf("%s: %q before the %s", step.name, now.Assignee, answer)
			}
			before := len(issueEvents(t, o, iss.ID, "issue.updated"))
			want, state, events := step.was, model.ActionRejected, before
			if answer == "accept" {
				want, state, events = step.to, model.ActionDone, before+1
			}
			if done, err := decide(t, o, cas, thread, act.ID, answer); err != nil || done.State != state {
				t.Fatalf("%s, %s: %+v, %v", step.name, answer, done, err)
			}
			if now := issueNow(t, o, iss.ID); now.Assignee != want {
				t.Errorf("%s, %s: assignee %q, want %q", step.name, answer, now.Assignee, want)
			}
			if n := len(issueEvents(t, o, iss.ID, "issue.updated")); n != events {
				t.Errorf("%s, %s: %d events, want %d", step.name, answer, n, events)
			}
		}
	}
}

func TestSaveIssueView(t *testing.T) {
	save := func(args map[string]any) toolCall {
		return toolCall{callToolName, map[string]any{"name": saveViewName, "arguments": args}}
	}
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	args := map[string]any{"project_id": w.atlas.ID, "name": "Urgent and closed", "layout": "board", "priority": []string{"urgent"},
		"status": []string{"todo", "done"}, "assignee": []string{"me", "none"}, "labels": []string{"ui"}, "query": "export"}
	ask := agentThread(t, o, chatOwner, model.AutonomyAsk, w.atlas.ID)
	actingTurn(t, o, chatOwner, ask, save(args))
	act := newestAction(t, o, ask)
	if act.State != model.ActionWaiting || act.Name != saveViewName || len(must(o.ListIssueViews(ctx, w.atlas.ID))(t)) != 0 {
		t.Fatalf("on ask first: %+v", act)
	}
	if _, err := decide(t, o, chatOwner, ask, act.ID, "reject"); err != nil {
		t.Fatal(err)
	}
	if views := must(o.ListIssueViews(ctx, w.atlas.ID))(t); len(views) != 0 {
		t.Fatalf("rejected, yet %+v", views)
	}

	// Accepted, it is there once, with what the card showed.
	args["name"] = "Accepted"
	actingTurn(t, o, chatOwner, ask, save(args))
	act = newestAction(t, o, ask)
	if act.State != model.ActionWaiting || act.Approval != model.ApprovalAskFirst || act.Title != "Accepted" {
		t.Fatalf("on ask first: %+v", act)
	}
	if done, err := decide(t, o, chatOwner, ask, act.ID, "accept"); err != nil || done.State != model.ActionDone {
		t.Fatalf("accept %+v, %v", done, err)
	}
	accepted := must(o.ListIssueViews(ctx, w.atlas.ID))(t)
	if len(accepted) != 1 {
		t.Fatalf("accepted, yet %+v", accepted)
	}
	if v := accepted[0]; v.Name != "Accepted" || v.Layout != "board" || !v.Filters.ShowClosed || v.Filters.Query != "export" ||
		!slices.Equal(v.Filters.Statuses, []model.IssueStatus{model.IssueTodo, model.IssueDone}) || !slices.Equal(v.Filters.Labels, []string{"ui"}) ||
		!slices.Equal(v.Filters.Priorities, []int{model.PriorityUrgent}) || !slices.Equal(v.Filters.Assignees, []string{"me", "none"}) {
		t.Errorf("accepted view %+v", v)
	}
	must(struct{}{}, o.DeleteIssueView(ctx, w.atlas.ID, accepted[0].ID))(t)
	args["name"] = "Urgent and closed"

	manage := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	if a := actingTurn(t, o, chatOwner, manage, save(args))[0]; a.State != model.ActionDone {
		t.Fatalf("on manage: %s", a.text)
	}
	views := must(o.ListIssueViews(ctx, w.atlas.ID))(t)
	if len(views) != 1 {
		t.Fatalf("views %+v", views)
	}
	v := views[0]
	if v.Layout != "board" || v.GroupBy != "status" || !v.Filters.ShowClosed || v.Filters.Query != "export" ||
		!slices.Equal(v.Filters.Priorities, []int{model.PriorityUrgent}) || !slices.Equal(v.Filters.Assignees, []string{"me", "none"}) {
		t.Errorf("view %+v", v)
	}
	args["name"] = "urgent AND closed"
	if a := actingTurn(t, o, chatOwner, manage, save(args))[0]; !a.failed || !strings.Contains(a.text, "already") {
		t.Errorf("a second of the name: %s", a.text)
	}
}
