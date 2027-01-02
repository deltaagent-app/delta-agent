package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// planItemOf is an item a model sends: waits are the ids it waits for.
func planItemOf(id, title string, waits ...string) map[string]any {
	return map[string]any{"id": id, "title": title, "description": "Make " + title + ".\n\nDone when it works.", "priority": "medium",
		"difficulty": "normal", "reason": "one part", "blocked_by": waits}
}

func with(m map[string]any, more ...any) map[string]any {
	for i := 0; i < len(more); i += 2 {
		m[more[i].(string)] = more[i+1]
	}
	return m
}

func draftCall(project string, items ...map[string]any) toolCall {
	in := map[string]any{"parent": map[string]any{"title": "Launch the shop", "description": "All of it.\n\nDone when customers can buy.", "priority": "high"}, "items": items}
	if project != "" {
		in["project_id"] = project
	}
	return toolCall{draftPlanName, in}
}

// draftWithProject is a draft whose approval makes the project first.
func draftWithProject(create map[string]any, items ...map[string]any) toolCall {
	c := draftCall("", items...)
	c.input["new_project"] = create
	return c
}

func reviseCall(plan *model.AgentPlan, more ...any) toolCall {
	return toolCall{revisePlanName, with(map[string]any{"plan_id": plan.ID, "revision": plan.Revision}, more...)}
}

// threeSteps is an outline whose order is not the order of its blockers: the
// first item waits for the last.
func threeSteps() []map[string]any {
	return []map[string]any{planItemOf("pay", "Payments", "cart"), planItemOf("ads", "Adverts"), planItemOf("cart", "The cart", "ads")}
}

// plansIn are the plans of a thread as their owner sees them, by turn.
func plansIn(t *testing.T, o *Orchestrator, owner, thread string) (out []model.AgentPlan) {
	t.Helper()
	view := settledTurns(t, o, owner, thread)
	reader, _, err := o.ownerReader(t.Context(), owner, "UTC")
	if err == nil {
		err = o.DescribeThreadPlans(t.Context(), owner, view, reader)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range view.Messages {
		out = append(out, m.Plans...)
	}
	return out
}

func planIn(t *testing.T, o *Orchestrator, owner, thread string) *model.AgentPlan {
	t.Helper()
	plans := plansIn(t, o, owner, thread)
	if len(plans) == 0 {
		t.Fatal("the thread has no plan")
	}
	return &plans[len(plans)-1]
}

// drafted has the agent of a thread draft a plan.
func drafted(t *testing.T, o *Orchestrator, owner, thread string, call toolCall) *model.AgentPlan {
	t.Helper()
	if a := actingTurn(t, o, owner, thread, call)[0]; a.failed || a.State != model.PlanDraft {
		t.Fatalf("not drafted: %s", a.text)
	}
	return planIn(t, o, owner, thread)
}

func approve(t *testing.T, o *Orchestrator, owner, thread string, plan *model.AgentPlan, start bool) (*model.AgentPlan, error) {
	t.Helper()
	reader, _, err := o.ownerReader(t.Context(), owner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	in := PlanApproval{Revision: plan.Revision, Start: start, Tracker: plan.Tracker}
	if plan.NewProject != nil {
		in.RunsIn = model.SandboxStateHost
	}
	return o.ApproveThreadPlan(t.Context(), owner, thread, plan.ID, in, reader)
}

func approved(t *testing.T, o *Orchestrator, owner, thread string, plan *model.AgentPlan, start bool) *model.AgentPlan {
	t.Helper()
	out, err := approve(t, o, owner, thread, plan, start)
	if err != nil || out.State != model.PlanCreated || out.Error != "" {
		t.Fatalf("approved: %+v, %v", out, err)
	}
	return out
}

// editOf is the outline as it is, for the person to change.
func editOf(p *model.AgentPlan) PlanEdit {
	text := func(i model.PlanIssue) PlanIssueEdit {
		return PlanIssueEdit{Title: i.Title, Description: i.Description, Priority: i.Priority, Labels: i.Labels}
	}
	e := PlanEdit{Revision: p.Revision, Parent: text(p.Parent)}
	for _, i := range p.Items {
		e.Items = append(e.Items, PlanItemEdit{ID: i.ID, PlanIssueEdit: text(i.PlanIssue), BlockedBy: i.BlockedBy, Difficulty: i.Difficulty, Reason: i.Reason})
	}
	return e
}

func editPlan(t *testing.T, o *Orchestrator, owner, thread, id string, e PlanEdit) (*model.AgentPlan, error) {
	t.Helper()
	reader, _, err := o.ownerReader(t.Context(), owner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	return o.EditThreadPlan(t.Context(), owner, thread, id, e, reader)
}

func planItems(p *model.AgentPlan) (ids []string) {
	for _, i := range p.Items {
		ids = append(ids, i.ID)
	}
	return ids
}

func planCode(err error) string {
	var refused *ThreadPlanError
	if errors.As(err, &refused) && errors.Is(err, ErrConflict) {
		return refused.Code
	}
	return fmt.Sprint(err)
}

func issueCount(t *testing.T, o *Orchestrator) int {
	t.Helper()
	list, err := o.st.ListIssues(t.Context(), store.IssueFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

// The whole way: a draft changes nothing at any level, one approval creates
// the parent and its sub-issues in the outline's order with their blockers,
// and approving again, in any way, creates nothing new.
func TestPlanFromDraftToIssues(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			w := newSourceWorld(t)
			o, ctx := w.o, t.Context()
			thread := agentThread(t, o, chatOwner, level, w.atlas.ID)
			before := issueCount(t, o)
			call := draftCall(w.atlas.ID, threeSteps()...)
			got := actingTurn(t, o, chatOwner, thread, call)[0]
			if got.failed || got.State != model.PlanDraft || !strings.Contains(got.Note, "Nothing exists in Work") {
				t.Fatalf("answer %s", got.text)
			}
			plan := planIn(t, o, chatOwner, thread)
			if plan.State != model.PlanDraft || plan.Revision != 1 || plan.Project.Name != "Atlas" || !slices.Equal(planItems(plan), []string{"pay", "ads", "cart"}) ||
				plan.Items[0].Difficulty != "normal" || plan.Items[0].Reason != "one part" || plan.Parent.Priority != model.PriorityHigh {
				t.Fatalf("plan %+v", plan)
			}
			if n := issueCount(t, o); n != before || len(actionsIn(settledTurns(t, o, chatOwner, thread))) != 0 {
				t.Fatalf("a draft made something: %d issues, had %d", n, before)
			}

			made := approved(t, o, chatOwner, thread, plan, false)
			if made.Starts != "" || made.Parent.Issue == nil || made.Parent.Issue.Status != model.IssueTodo {
				t.Fatalf("created %+v", made)
			}
			parent := issueNow(t, o, made.Parent.IssueID)
			if parent.Title != "Launch the shop" || parent.Priority != model.PriorityHigh || parent.Source != model.IssueSourceAgentThread || !strings.Contains(parent.Description, "Done when") {
				t.Fatalf("parent %+v", parent.Issue)
			}
			subs, err := o.st.ListIssues(ctx, store.IssueFilter{ProjectID: w.atlas.ID, ParentID: parent.ID})
			if err != nil || len(subs) != 3 {
				t.Fatalf("%d sub-issues, %v", len(subs), err)
			}
			slices.SortFunc(subs, func(a, b model.Issue) int { return int(a.SortOrder - b.SortOrder) })
			byItem := map[string]*model.IssueDetail{}
			for i, item := range made.Items {
				byItem[item.ID] = issueNow(t, o, item.IssueID)
				if subs[i].ID != item.IssueID || item.Issue == nil || item.Issue.Identifier != subs[i].Identifier {
					t.Fatalf("item %d is %+v; the issue there is %s", i, item, subs[i].Title)
				}
			}
			if b := byItem["pay"].BlockedBy; !slices.Equal(b, []string{byItem["cart"].ID}) {
				t.Fatalf("payments wait for %v", b)
			}
			if b := byItem["cart"].BlockedBy; !slices.Equal(b, []string{byItem["ads"].ID}) || len(byItem["ads"].BlockedBy) != 0 {
				t.Fatalf("the cart waits for %v", b)
			}
			// Made in the order they can be done, so that is how they are numbered.
			if !(parent.Number < byItem["ads"].Number && byItem["ads"].Number < byItem["cart"].Number && byItem["cart"].Number < byItem["pay"].Number) {
				t.Fatalf("numbers %d, %d, %d, %d", parent.Number, byItem["ads"].Number, byItem["cart"].Number, byItem["pay"].Number)
			}
			if evs := issueEvents(t, o, parent.ID, "issue.created"); len(evs) != 1 {
				t.Fatalf("the parent's timeline: %+v", evs)
			}
			if tasks := tasksIn(t, o, w.atlas.ID); slices.ContainsFunc(tasks, func(k model.Task) bool { return k.IssueID != "" }) {
				t.Fatal("work started that nobody chose")
			}

			after := issueCount(t, o)
			if again := approved(t, o, chatOwner, thread, plan, true); again.Parent.IssueID != parent.ID || again.Starts != "" {
				t.Fatalf("approved again: %+v", again)
			}
			if a := actingTurn(t, o, chatOwner, thread, call)[0]; !a.failed && a.State != model.PlanCreated && a.State != model.PlanDraft {
				t.Fatalf("drafted again: %s", a.text)
			}
			if n := issueCount(t, o); n != after || n != before+4 {
				t.Fatalf("%d issues, had %d and made 4", n, before)
			}
		})
	}
}

// Approvals at the same moment, and one after a restart, find what the first
// one made.
func TestPlanApprovedAtOnce(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	before := issueCount(t, o)
	plan := drafted(t, o, chatOwner, thread, draftCall(w.atlas.ID, threeSteps()...))
	var wg sync.WaitGroup
	got := make([]*model.AgentPlan, 6)
	errs := make([]error, len(got))
	reader, _, _ := o.ownerReader(t.Context(), chatOwner, "UTC")
	for i := range got {
		wg.Go(func() {
			got[i], errs[i] = o.ApproveThreadPlan(t.Context(), chatOwner, thread, plan.ID, PlanApproval{Revision: plan.Revision}, reader)
		})
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i].State != model.PlanCreated || got[i].Parent.IssueID != got[0].Parent.IssueID {
			t.Fatalf("approval %d: %+v, %v", i, got[i], errs[i])
		}
	}
	o.Close()
	o2 := New(Deps{Config: *o.conf(), Store: o.st, Bus: events.New()})
	defer o2.Close()
	if again := approved(t, o2, chatOwner, thread, plan, false); again.Parent.IssueID != got[0].Parent.IssueID {
		t.Fatalf("after a restart: %+v", again)
	}
	if n := issueCount(t, o2); n != before+4 {
		t.Fatalf("%d issues, had %d", n, before)
	}
}

// A failure in the middle of creating leaves no issue at all; the plan stays a
// draft, and the next approval creates all of it.
func TestPlanCreationIsWhole(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	before := issueCount(t, o)
	plan := drafted(t, o, chatOwner, thread, draftCall(w.atlas.ID, threeSteps()...))
	writeDB(t, o, `CREATE TRIGGER break_plan BEFORE INSERT ON issue WHEN NEW.title = 'Payments' BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	if out, err := approve(t, o, chatOwner, thread, plan, true); err == nil {
		t.Fatalf("approved %+v", out)
	}
	if n := issueCount(t, o); n != before {
		t.Fatalf("half a plan was made: %d issues, had %d", n, before)
	}
	now := planIn(t, o, chatOwner, thread)
	if now.State != model.PlanDraft || now.Starts != "" || now.Parent.IssueID != "" {
		t.Fatalf("after the failure: %+v", now)
	}
	writeDB(t, o, `DROP TRIGGER break_plan`)
	approved(t, o, chatOwner, thread, now, false)
	if n := issueCount(t, o); n != before+4 {
		t.Fatalf("%d issues, had %d", n, before)
	}
}

// Items that wait for each other are refused wherever they arise, by name: in
// a draft, in what the agent changes, and in the person's edit.
func TestPlanCircles(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	circle := []string{`"Payments" waits for "The cart"`, `"The cart" waits for "Adverts"`, `"Adverts" waits for "Payments"`}
	names := func(text string) bool {
		return !slices.ContainsFunc(circle, func(c string) bool { return !strings.Contains(text, c) })
	}
	items := threeSteps()
	items[1]["blocked_by"] = []string{"pay"}
	a := actingTurn(t, o, chatOwner, thread, draftCall(w.atlas.ID, items...),
		draftCall(w.atlas.ID, planItemOf("pay", "Payments", "pay")))
	if !a[0].failed || !names(a[0].text) || !a[1].failed || !strings.Contains(a[1].text, `"Payments" waits for itself`) {
		t.Fatalf("drafts: %s; %s", a[0].text, a[1].text)
	}
	if len(plansIn(t, o, chatOwner, thread)) != 0 {
		t.Fatal("a plan was made")
	}

	plan := drafted(t, o, chatOwner, thread, draftCall(w.atlas.ID, threeSteps()...))
	if a := actingTurn(t, o, chatOwner, thread, reviseCall(plan, "change", []any{map[string]any{"id": "ads", "blocked_by": []string{"pay"}}}))[0]; !a.failed || !names(a.text) {
		t.Fatalf("revised: %s", a.text)
	}
	e := editOf(plan)
	e.Items[1].BlockedBy = []string{"pay"}
	if _, err := editPlan(t, o, chatOwner, thread, plan.ID, e); !errors.Is(err, ErrInvalid) || !names(err.Error()) {
		t.Fatalf("edited: %v", err)
	}
	if now := planIn(t, o, chatOwner, thread); now.Revision != 1 || len(now.Items[1].BlockedBy) != 0 {
		t.Fatalf("the plan changed: %+v", now)
	}
}

// Everything the person can do to the outline, and what an edit may not say.
func TestPlanEdits(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	plan := drafted(t, o, chatOwner, thread, draftCall(w.atlas.ID, threeSteps()...))

	e := editOf(plan)
	e.Parent.Title = "  Open the  shop "
	// Changed, moved, one removed and one added; blockers in outline order.
	e.Items = []PlanItemEdit{e.Items[2], e.Items[0], {ID: "new-1", PlanIssueEdit: PlanIssueEdit{Title: "Terms", Priority: 1}, Difficulty: "small", BlockedBy: []string{"pay", "cart", "pay"}}}
	e.Items[0].BlockedBy = nil
	e.Items[1].Description = "Card and invoice."
	now, err := editPlan(t, o, chatOwner, thread, plan.ID, e)
	if err != nil {
		t.Fatal(err)
	}
	if now.Revision != 2 || !now.Edited || now.Parent.Title != "Open the shop" || !slices.Equal(planItems(now), []string{"cart", "pay", "new-1"}) ||
		now.Items[1].Description != "Card and invoice." || !slices.Equal(now.Items[2].BlockedBy, []string{"cart", "pay"}) {
		t.Fatalf("edited %+v", now)
	}
	// The same edit again, after a lost answer, is no conflict and no change.
	if again, err := editPlan(t, o, chatOwner, thread, plan.ID, e); err != nil || again.Revision != 2 {
		t.Fatalf("the same edit: %+v, %v", again, err)
	}
	// One made from what the person no longer sees is.
	old := editOf(plan)
	old.Parent.Title = "Another"
	if _, err := editPlan(t, o, chatOwner, thread, plan.ID, old); planCode(err) != "plan_stale" {
		t.Fatalf("an edit of revision 1: %v", err)
	}
	if _, err := approve(t, o, chatOwner, thread, plan, false); planCode(err) != "plan_stale" {
		t.Fatalf("an approval of revision 1: %v", err)
	}

	for name, c := range map[string]struct {
		change func(*PlanEdit)
		says   string
	}{
		"no title":         {func(e *PlanEdit) { e.Items[0].Title = " " }, "title"},
		"no items":         {func(e *PlanEdit) { e.Items = nil }, "1 to 30"},
		"two of one id":    {func(e *PlanEdit) { e.Items[1].ID = "cart" }, "two items"},
		"an odd id":        {func(e *PlanEdit) { e.Items[1].ID = "Pay!" }, "lowercase"},
		"unknown blocker":  {func(e *PlanEdit) { e.Items[0].BlockedBy = []string{"gone"} }, "not in the plan"},
		"difficulty":       {func(e *PlanEdit) { e.Items[0].Difficulty = "easy" }, "difficulty"},
		"priority":         {func(e *PlanEdit) { e.Parent.Priority = 9 }, "priority"},
		"too much text":    {func(e *PlanEdit) { e.Items[0].Description = strings.Repeat("x", maxPlanDescription+1) }, "at most"},
		"a new project":    {func(e *PlanEdit) { e.NewProject = &model.PlanProject{Start: "new_folder", Name: "X"} }, "exists"},
		"the conversation": {func(e *PlanEdit) { e.Items[0].Description = "See /agent/" + thread }, "private thread"},
	} {
		e := editOf(now)
		c.change(&e)
		if _, err := editPlan(t, o, chatOwner, thread, plan.ID, e); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}

	made := approved(t, o, chatOwner, thread, now, false)
	if _, err := editPlan(t, o, chatOwner, thread, plan.ID, editOf(now)); planCode(err) != "plan_state" {
		t.Fatalf("an edit of a created plan: %v", err)
	}
	if err := o.DiscardThreadPlan(t.Context(), chatOwner, thread, plan.ID); planCode(err) != "plan_state" {
		t.Fatalf("a created plan was discarded: %v", err)
	}
	if a := actingTurn(t, o, chatOwner, thread, reviseCall(made, "remove", []string{"pay"}))[0]; !a.failed || !strings.Contains(a.text, "update_issue") {
		t.Fatalf("the agent changes a created plan: %s", a.text)
	}
}

// A revision asked for in the chat starts from what the person made of the
// plan, and leaves alone what it does not name.
func TestPlanRevisionsKeepEdits(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	plan := drafted(t, o, chatOwner, thread, draftCall(w.atlas.ID, threeSteps()...))
	e := editOf(plan)
	e.Items[2].Title, e.Items[2].Description = "The basket", "My words."
	mine, err := editPlan(t, o, chatOwner, thread, plan.ID, e)
	if err != nil {
		t.Fatal(err)
	}

	stale := reviseCall(plan, "change", []any{map[string]any{"id": "ads", "title": "Banners"}})
	read := toolCall{"get_plan", map[string]any{"plan_id": plan.ID}}
	fresh := reviseCall(mine,
		"change", []any{map[string]any{"id": "ads", "title": "Banners", "priority": "low"}},
		"add", []any{with(planItemOf("terms", "Terms"), "after", ""), planItemOf("news", "Newsletter", "pay")},
		"remove", []string{"cart"})
	a := actingTurn(t, o, chatOwner, thread, stale, read, fresh)
	if !a[0].failed || !strings.Contains(a[0].text, "read it again") {
		t.Fatalf("from an old revision: %s", a[0].text)
	}
	if a[1].failed || !strings.Contains(a[1].text, "My words.") || !strings.Contains(a[1].text, `"edited_by_the_person":true`) {
		t.Fatalf("read: %s", a[1].text)
	}
	if a[2].failed {
		t.Fatalf("revised: %s", a[2].text)
	}
	plans := plansIn(t, o, chatOwner, thread)
	if len(plans) != 1 {
		t.Fatalf("%d plans", len(plans))
	}
	now := &plans[0]
	if now.Revision != 3 || now.Edited || now.Turn == plan.Turn || !slices.Equal(planItems(now), []string{"terms", "pay", "ads", "news"}) {
		t.Fatalf("revised %+v", now)
	}
	// Payments waited for the removed cart, which waited for the adverts.
	if !slices.Equal(now.Items[1].BlockedBy, []string{"ads"}) || now.Items[2].Title != "Banners" || now.Items[2].Description != plan.Items[1].Description || now.Items[2].Priority != model.PriorityLow {
		t.Fatalf("items %+v", now.Items)
	}

	// An edit of words the person made stays through a change of something else.
	e = editOf(now)
	e.Items[1].Title = "Paying"
	if mine, err = editPlan(t, o, chatOwner, thread, plan.ID, e); err != nil {
		t.Fatal(err)
	}
	if a := actingTurn(t, o, chatOwner, thread, reviseCall(mine, "order", []string{"news", "pay", "ads", "terms"}, "parent", map[string]any{"title": "Go live"})); a[0].failed {
		t.Fatalf("reordered: %s", a[0].text)
	}
	now = planIn(t, o, chatOwner, thread)
	if !slices.Equal(planItems(now), []string{"news", "pay", "ads", "terms"}) || now.Items[1].Title != "Paying" || now.Parent.Title != "Go live" || !strings.Contains(now.Parent.Description, "Done when") {
		t.Fatalf("reordered %+v", now)
	}

	for says, call := range map[string]toolCall{
		"has no item": reviseCall(now, "remove", []string{"cart"}),
		"must name":   reviseCall(now, "order", []string{"news"}),
		"two items":   reviseCall(now, "add", []any{planItemOf("ads", "Again")}),
		"reason is":   reviseCall(now, "add", []any{with(planItemOf("x", "X"), "reason", "")}),
	} {
		if a := actingTurn(t, o, chatOwner, thread, call)[0]; !a.failed || !strings.Contains(a.text, says) {
			t.Errorf("%s: %s", says, a.text)
		}
	}
	if a := actingTurn(t, o, chatOwner, thread, draftCall(w.atlas.ID, planItemOf("x", "X")))[0]; !a.failed || !strings.Contains(a.text, "revise_plan") {
		t.Fatalf("a second plan beside it: %s", a.text)
	}
	// After it is thrown away there is room for another.
	if err := o.DiscardThreadPlan(t.Context(), chatOwner, thread, plan.ID); err != nil {
		t.Fatal(err)
	}
	drafted(t, o, chatOwner, thread, draftCall(w.atlas.ID, planItemOf("x", "X")))
}

// What later turns are told: an open plan as it is, with what it rests on; a
// created one only that it is there.
func TestLaterTurnsKnowThePlan(t *testing.T) {
	w := newSourceWorld(t)
	o := w.o
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	plan := drafted(t, o, chatOwner, thread, draftCall(w.atlas.ID, threeSteps()...))
	ctx := WithSourceReader(t.Context(), w.reader())
	part, rests, err := o.threadPlansPart(ctx, chatOwner, thread, nil)
	if err != nil || rests != (turnTaint{}) || !strings.Contains(part, "The cart") || !strings.Contains(part, `"revision":1`) || strings.Contains(part, "Done when") {
		t.Fatalf("a draft: %s, %+v, %v", part, rests, err)
	}
	writeDB(t, o, `UPDATE agent_plan SET untrusted = 1, task_output = 1`)
	if _, rests, err = o.threadPlansPart(ctx, chatOwner, thread, nil); err != nil || !rests.untrusted || !rests.taskOutput {
		t.Fatalf("after reading the web: %+v, %v", rests, err)
	}
	if now := planIn(t, o, chatOwner, thread); !now.Untrusted || !now.TaskOutput {
		t.Fatalf("the outline does not say so: %+v", now)
	}
	made := approved(t, o, chatOwner, thread, plan, false)
	part, rests, err = o.threadPlansPart(ctx, chatOwner, thread, nil)
	if err != nil || rests != (turnTaint{}) || strings.Contains(part, "cart") || !strings.Contains(part, made.Parent.Issue.Identifier) {
		t.Fatalf("a created one: %s, %+v, %v", part, rests, err)
	}
	// Asked for, it tells how things are in Work now.
	if _, err := o.UpdateIssue(t.Context(), w.atlas.ID, made.Items[1].IssueID, IssueInput{Status: issueStatusp(model.IssueDone)}); err != nil {
		t.Fatal(err)
	}
	a := actingTurn(t, o, chatOwner, thread, toolCall{"get_plan", map[string]any{"plan_id": plan.ID}})[0]
	if a.failed || !strings.Contains(a.text, `"status":"done"`) || strings.Contains(a.text, "Make Adverts") {
		t.Fatalf("read: %s", a.text)
	}
}

// Work is what counts for a created plan: what was renamed, finished or
// deleted there shows as it is, and without the project nothing is told.
func TestPlanShowsWorkAsItIs(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	person := limitedPerson(t, o, "operator", model.ProjectGrant{ProjectID: w.atlas.ID, Role: "operator"})
	thread := agentThread(t, o, person, model.AutonomyManage, w.atlas.ID)
	made := approved(t, o, person, thread, drafted(t, o, person, thread, draftCall(w.atlas.ID, threeSteps()...)), false)
	title := "Pay by card"
	if _, err := o.UpdateIssue(ctx, w.atlas.ID, made.Items[0].IssueID, IssueInput{Title: &title, Status: issueStatusp(model.IssueInReview)}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.DeleteIssue(ctx, w.atlas.ID, made.Items[1].IssueID); err != nil {
		t.Fatal(err)
	}
	now := planIn(t, o, person, thread)
	if i := now.Items[0].Issue; i == nil || i.Title != title || i.Status != model.IssueInReview {
		t.Fatalf("a changed issue: %+v", now.Items[0])
	}
	if now.Items[1].Issue != nil || now.Items[1].IssueID == "" {
		t.Fatalf("a deleted issue: %+v", now.Items[1])
	}

	if _, err := o.UpdateUser(ctx, person, UpdateUserInput{Projects: &[]model.ProjectGrant{{ProjectID: w.pulse.ID, Role: "operator"}}}); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(planIn(t, o, person, thread))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{title, "Launch", "Atlas", "cart", "issue_id", "one part"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("without the project the plan tells %q: %s", secret, b)
		}
	}
	reader := SourceReader{Reaches: func(id string) bool { return id == w.pulse.ID }}
	part, _, err := o.threadPlansPart(WithSourceReader(ctx, reader), person, thread, nil)
	if err != nil || strings.Contains(part, "Launch") || strings.Contains(part, "Atlas") {
		t.Fatalf("a later turn is told %s, %v", part, err)
	}
}

// A plan is its owner's: nobody else reads, edits, approves, starts or
// discards it, whatever their role.
func TestPlansArePersonal(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	ada, bob := twoPeople(t, o)
	thread := agentThread(t, o, ada.UserID, model.AutonomyManage, w.atlas.ID)
	plan := drafted(t, o, ada.UserID, thread, draftCall(w.atlas.ID, threeSteps()...))
	before := issueCount(t, o)
	for _, other := range []string{bob.UserID, chatOwner} {
		if _, err := approve(t, o, other, thread, plan, false); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s approves: %v", other, err)
		}
		if _, err := editPlan(t, o, other, thread, plan.ID, editOf(plan)); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s edits: %v", other, err)
		}
		if err := o.DiscardThreadPlan(ctx, other, thread, plan.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s discards: %v", other, err)
		}
		if _, err := o.SetThreadPlanStarts(ctx, other, thread, plan.ID, true, everyProject); err == nil {
			t.Errorf("%s starts it", other)
		}
	}
	// Nor through a thread of their own.
	mine := agentThread(t, o, chatOwner, model.AutonomyManage, w.atlas.ID)
	if a := actingTurn(t, o, chatOwner, mine, toolCall{"get_plan", map[string]any{"plan_id": plan.ID}})[0]; !a.failed || strings.Contains(a.text, "cart") {
		t.Fatalf("read from another thread: %s", a.text)
	}
	if now := planIn(t, o, ada.UserID, thread); now.State != model.PlanDraft || now.Revision != 1 || issueCount(t, o) != before {
		t.Fatalf("changed: %+v", now)
	}
}

// What changed since the draft counts at the approval: the pause, the
// person's project and role, the agent, and a tracker that was connected.
func TestPlanApprovalChecksAgain(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	person := limitedPerson(t, o, "operator", model.ProjectGrant{ProjectID: w.atlas.ID, Role: "operator"})
	thread := agentThread(t, o, person, model.AutonomyManage, w.atlas.ID)
	plan := drafted(t, o, person, thread, draftCall(w.atlas.ID, threeSteps()...))
	before := issueCount(t, o)
	refused := func(name string, start bool, says string) {
		t.Helper()
		if _, err := approve(t, o, person, thread, plan, start); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := o.Pause(ctx, PauseInput{ProjectID: w.atlas.ID}); err != nil {
		t.Fatal(err)
	}
	refused("a paused project", false, "paused")
	if _, err := o.Resume(ctx, PauseInput{ProjectID: w.atlas.ID}); err != nil {
		t.Fatal(err)
	}
	th, err := o.st.GetThread(ctx, person, thread)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.PauseAgent(ctx, person, th.AgentID, true); err != nil {
		t.Fatal(err)
	}
	refused("a paused agent", false, "paused")
	if err := o.PauseAgent(ctx, person, th.AgentID, false); err != nil {
		t.Fatal(err)
	}
	// Without the link the agent starts nothing, and creates nothing either.
	relink(t, o, person, thread)
	refused("no link, with work", true, "not linked")
	refused("no link", false, "")
	relink(t, o, person, thread, w.atlas.ID)
	grants := func(role string) {
		t.Helper()
		g := []model.ProjectGrant{{ProjectID: w.pulse.ID, Role: "operator"}}
		if role != "" {
			g = append(g, model.ProjectGrant{ProjectID: w.atlas.ID, Role: role})
		}
		if _, err := o.UpdateUser(ctx, person, UpdateUserInput{Projects: &g}); err != nil {
			t.Fatal(err)
		}
	}
	grants("viewer")
	refused("a viewer", false, "")
	grants("")
	refused("no project", false, "")
	grants("operator")
	if n := issueCount(t, o); n != before {
		t.Fatalf("%d issues, had %d", n, before)
	}
	approved(t, o, person, thread, plan, false)
}

// The outline names the tracker its issues would also go to, and an approval
// that does not know of it is refused.
func TestPlanNamesTheTracker(t *testing.T) {
	o, _, project, thread := trackedThread(t, model.AutonomyManage, true)
	plan := drafted(t, o, chatOwner, thread, draftCall(project, threeSteps()...))
	if plan.Tracker == "" {
		t.Fatalf("the outline names no tracker: %+v", plan)
	}
	if _, err := o.ApproveThreadPlan(t.Context(), chatOwner, thread, plan.ID, PlanApproval{Revision: plan.Revision}, everyProject); planCode(err) != "plan_stale" || !strings.Contains(err.Error(), plan.Tracker) {
		t.Fatalf("without knowing it: %v", err)
	}
	approved(t, o, chatOwner, thread, plan, false)
}

// One approval makes the project, links it and creates the issues in it.
func TestPlanWithANewProject(t *testing.T) {
	o, root := projectWorld(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot)
	plan := drafted(t, o, chatOwner, thread, draftWithProject(map[string]any{"start": "new_folder", "name": "Atlas Shop"}, threeSteps()...))
	noProjectMade(t, o, thread, root)
	if plan.Project != nil || plan.NewProject == nil || plan.NewProject.Folder != filepath.Join(root, "Atlas-Shop") {
		t.Fatalf("the draft %+v", plan)
	}
	// The person can give it another name and folder.
	e := editOf(plan)
	e.NewProject = &model.PlanProject{Start: "new_folder", Name: "Shop", Folder: "shop"}
	plan, err := editPlan(t, o, chatOwner, thread, plan.ID, e)
	if err != nil || plan.Revision != 2 || plan.NewProject.Folder != filepath.Join(root, "shop") {
		t.Fatalf("edited %+v, %v", plan, err)
	}
	made := approved(t, o, chatOwner, thread, plan, true)
	ps := allProjects(t, o)
	if len(ps) != 1 || ps[0].Name != "Shop" || made.Project == nil || made.Project.ID != ps[0].ID || made.NewProject != nil || made.Starts != model.PlanStartsOn {
		t.Fatalf("created %+v in %+v", made, ps)
	}
	if links := linksOf(t, o, chatOwner, thread); !slices.Equal(links, []string{ps[0].ID}) {
		t.Fatalf("the agent is linked to %v", links)
	}
	approved(t, o, chatOwner, thread, plan, true)
	if n := issueCount(t, o); n != 4 || len(allProjects(t, o)) != 1 {
		t.Fatalf("%d issues in %d projects", n, len(allProjects(t, o)))
	}
}

// A new project that cannot be made: no issues, nothing on disk, and a draft
// that says why and can be changed and approved again.
func TestPlanWhoseProjectFails(t *testing.T) {
	t.Run("folder", func(t *testing.T) {
		o, root := projectWorld(t)
		thread := agentThread(t, o, chatOwner, model.AutonomyManage)
		plan := drafted(t, o, chatOwner, thread, draftWithProject(map[string]any{"start": "new_folder", "name": "atlas"}, threeSteps()...))
		// Somebody else took the folder since.
		theirs := filepath.Join(root, "atlas")
		if err := os.MkdirAll(theirs, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := approve(t, o, chatOwner, thread, plan, true); err == nil && out.Error == "" {
			t.Fatalf("approved %+v", out)
		}
		now := planIn(t, o, chatOwner, thread)
		if now.State != model.PlanDraft || now.Starts != "" || now.NewProject == nil || len(allProjects(t, o)) != 0 || issueCount(t, o) != 0 {
			t.Fatalf("after the failure %+v", now)
		}
		e := editOf(now)
		e.NewProject = &model.PlanProject{Start: "new_folder", Name: "Atlas", Folder: "atlas-2"}
		now, err := editPlan(t, o, chatOwner, thread, plan.ID, e)
		if err != nil || now.Error != "" {
			t.Fatalf("edited %+v, %v", now, err)
		}
		approved(t, o, chatOwner, thread, now, false)
	})

	t.Run("clone", func(t *testing.T) {
		o, root := projectWorld(t)
		fake := newFakeClone(o)
		thread := agentThread(t, o, chatOwner, model.AutonomyManage)
		plan := drafted(t, o, chatOwner, thread, draftWithProject(map[string]any{"start": "clone", "url": atlasURL}, threeSteps()...))
		out, err := approve(t, o, chatOwner, thread, plan, true)
		if err != nil || out.State != model.PlanCreating || out.CloneJob == "" {
			t.Fatalf("approved %+v, %v", out, err)
		}
		fake.waitStarted(t)
		// Meanwhile it can be neither changed nor thrown away, and approving it
		// again starts no second clone.
		if again, err := approve(t, o, chatOwner, thread, plan, true); err != nil || again.State != model.PlanCreating || again.CloneJob != out.CloneJob {
			t.Fatalf("approved twice: %+v, %v", again, err)
		}
		if _, err := editPlan(t, o, chatOwner, thread, plan.ID, editOf(plan)); planCode(err) != "plan_state" {
			t.Fatalf("edited meanwhile: %v", err)
		}
		fake.release <- fmt.Errorf("%w: the host could not be reached", worktree.ErrClone)
		now := waitPlan(t, o, chatOwner, thread, model.PlanDraft)
		if !strings.Contains(now.Error, "could not be reached") || now.Starts != "" || now.CloneJob != "" || issueCount(t, o) != 0 {
			t.Fatalf("after the failure %+v", now)
		}
		noProjectMade(t, o, thread, root)

		// The person stops the next one.
		out, err = approve(t, o, chatOwner, thread, now, false)
		if err != nil {
			t.Fatal(err)
		}
		fake.waitStarted(t)
		if _, err := o.CancelCloneJob(t.Context(), out.CloneJob); err != nil {
			t.Fatal(err)
		}
		if now = waitPlan(t, o, chatOwner, thread, model.PlanDraft); !strings.Contains(now.Error, "stopped") || issueCount(t, o) != 0 {
			t.Fatalf("after a stop %+v", now)
		}
		noProjectMade(t, o, thread, root)

		if _, err := approve(t, o, chatOwner, thread, now, true); err != nil {
			t.Fatal(err)
		}
		fake.waitStarted(t)
		fake.release <- nil
		made := waitPlan(t, o, chatOwner, thread, model.PlanCreated)
		if ps := allProjects(t, o); len(ps) != 1 || made.Project.ID != ps[0].ID || made.Starts != model.PlanStartsOn || issueCount(t, o) != 4 {
			t.Fatalf("created %+v in %+v", made, ps)
		}
	})
}

func waitPlan(t *testing.T, o *Orchestrator, owner, thread, state string) *model.AgentPlan {
	t.Helper()
	until := time.Now().Add(testWaitBound(t))
	for {
		p := planIn(t, o, owner, thread)
		if p.State == state {
			return p
		}
		if time.Now().After(until) {
			t.Fatalf("the plan is %+v, want %s", p, state)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The project was made and its issues were not: the plan says exactly that,
// and the next approval creates them in it.
func TestPlanWhoseIssuesFailInANewProject(t *testing.T) {
	o, _ := projectWorld(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyManage)
	plan := drafted(t, o, chatOwner, thread, draftWithProject(map[string]any{"start": "new_folder", "name": "atlas"}, threeSteps()...))
	writeDB(t, o, `CREATE TRIGGER break_plan BEFORE INSERT ON issue BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	out, err := approve(t, o, chatOwner, thread, plan, false)
	ps := allProjects(t, o)
	if err != nil || out.State != model.PlanDraft || out.Error == "" || len(ps) != 1 || out.Project == nil || out.Project.ID != ps[0].ID || out.NewProject != nil {
		t.Fatalf("approved %+v, %v; projects %+v", out, err, ps)
	}
	writeDB(t, o, `DROP TRIGGER break_plan`)
	approved(t, o, chatOwner, thread, out, false)
	if len(allProjects(t, o)) != 1 || issueCount(t, o) != 4 {
		t.Fatalf("%d projects, %d issues", len(allProjects(t, o)), issueCount(t, o))
	}
}

// A server that stops while it makes the project: the next one finds the
// project and creates the issues, or finds none and gives the draft back.
func TestRestartDuringAPlansProject(t *testing.T) {
	o, root := projectWorld(t)
	fake := newFakeClone(o)
	cloning := agentThread(t, o, chatOwner, model.AutonomyManage)
	plan := drafted(t, o, chatOwner, cloning, draftWithProject(map[string]any{"start": "clone", "url": atlasURL}, threeSteps()...))
	if _, err := approve(t, o, chatOwner, cloning, plan, false); err != nil {
		t.Fatal(err)
	}
	fake.waitStarted(t)
	// Another had its project before its issues were made.
	made := agentThread(t, o, chatOwner, model.AutonomyManage)
	other := drafted(t, o, chatOwner, made, draftWithProject(map[string]any{"start": "new_folder", "name": "orbit"}, planItemOf("one", "One")))
	writeDB(t, o, `CREATE TRIGGER break_plan BEFORE INSERT ON issue BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	if _, err := approve(t, o, chatOwner, made, other, false); err != nil {
		t.Fatal(err)
	}
	writeDB(t, o, `DROP TRIGGER break_plan`)
	project, err := json.Marshal(other.NewProject)
	if err != nil {
		t.Fatal(err)
	}
	writeDB(t, o, `UPDATE agent_plan SET state = 'creating', error = '', project_id = '', new_project_json = ? WHERE id = ?`, string(project), other.ID)
	o.Close()
	if err := os.MkdirAll(filepath.Join(workFolder(filepath.Join(root, "atlas"), plan.ID), ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	o2 := New(Deps{Config: *o.conf(), Store: o.st, Bus: events.New()})
	defer o2.Close()
	if p := waitPlan(t, o2, chatOwner, cloning, model.PlanDraft); !strings.Contains(p.Error, "stopped before") || p.NewProject == nil {
		t.Fatalf("the interrupted clone: %+v", p)
	}
	if p := waitPlan(t, o2, chatOwner, made, model.PlanCreated); p.Project == nil || p.Project.Name != "orbit" || p.Items[0].Issue == nil {
		t.Fatalf("the one with a project: %+v", p)
	}
	if names := entries(t, root); !slices.Equal(names, []string{"orbit"}) || issueCount(t, o2) != 2 {
		t.Fatalf("after the restart: %v, %d issues", names, issueCount(t, o2))
	}
}

// Who may not create a project gets no plan for one.
func TestPlanWithANewProjectNeedsTheRole(t *testing.T) {
	o, _ := projectWorld(t)
	person := limitedPerson(t, o, "operator")
	thread := agentThread(t, o, person, model.AutonomyAutopilot)
	if a := actingTurn(t, o, person, thread, draftWithProject(map[string]any{"start": "new_folder", "name": "atlas"}, planItemOf("one", "One")))[0]; !a.failed || !strings.Contains(a.text, "admin") {
		t.Fatalf("drafted: %s", a.text)
	}
}
