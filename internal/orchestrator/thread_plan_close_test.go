//go:build unix

package orchestrator

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
)

// planFinish is an approved plan of two steps, "one" and "two", whose agent is
// on Autopilot and has a task that it can finish.
type planFinish struct {
	*planWorld
	f *finishWorld
}

// newPlanFinish makes one whose task the plan started itself, for "one".
func newPlanFinish(t *testing.T) *planFinish {
	t.Helper()
	return newPlanFinishWith(t, true, func(w *planWorld) string {
		w.pass()
		w.wantStarted("one")
		return w.item("one").Start.TaskID
	})
}

// newPlanFinishWith makes one with the task that start returns.
func newPlanFinishWith(t *testing.T, starts bool, start func(w *planWorld) string) *planFinish {
	t.Helper()
	path := os.Getenv("PATH")
	w := newPlanWorld(t)
	fakes := os.Getenv("PATH")
	f := &finishWorld{t: t, o: w.o, project: w.project, repo: w.repo, owner: w.owner, thread: w.thread}
	f.check = createCheck(t, w.o, w.project.ID, "unit", "test -f a.txt", testCheckTimeoutSeconds, false)
	f.setLevel(model.AutonomyAutopilot)
	w.approveWith(starts, planItemOf("one", "One"), planItemOf("two", "Two", "one"))
	f.task = start(w)
	f.settle(nil)
	w.o.syncIssueStatus(t.Context(), f.now().IssueID, f.task)
	// The checks need more than git and the fake agents.
	t.Setenv("PATH", path)
	f.runChecks()
	t.Setenv("PATH", fakes)
	return &planFinish{w, f}
}

// agentStarts has the agent start an issue in its thread.
func (w *planWorld) agentStarts(iss *model.IssueDetail) string {
	w.t.Helper()
	return startedID(w.t, actingTurn(w.t, w.o, w.owner, w.thread, startIssueCall(iss, nil))[0])
}

func (w *planWorld) issue(id string) *model.IssueDetail {
	w.t.Helper()
	return must(w.o.GetIssue(w.t.Context(), "", w.item(id).IssueID))(w.t)
}

func (w *planFinish) finish() toolAnswer {
	w.t.Helper()
	a := w.f.finish()
	if a.failed || w.f.now().Status != model.TaskDone {
		w.t.Fatalf("not finished: %s", a.text)
	}
	return a
}

func (w *planFinish) wantIssue(what, id string, want model.IssueStatus) {
	w.t.Helper()
	if got := w.issue(id).Status; got != want {
		w.t.Errorf("%s: the issue is %s, want %s", what, got, want)
	}
}

// closedByAgent are the entries on an issue that say an agent closed it.
func (w *planFinish) closedByAgent(id string) (out []model.TimelineEvent) {
	w.t.Helper()
	for _, e := range w.issue(id).Events {
		if e.Type == "issue.status" && e.Payload["to"] == string(model.IssueDone) && e.Payload["by"] == "agent" {
			out = append(out, e)
		}
	}
	return out
}

// A task that the plan started is one the agent started: on Autopilot it
// finishes it by itself, the issue closes with it, and the next work starts
// without a person. The parent issue stays theirs.
func TestPlanGoesOnFromWhatTheAgentFinished(t *testing.T) {
	w := newPlanFinish(t)
	w.pass()
	w.wantWait("two", model.PlanWaitBlocked, "One")
	a := w.finish()
	var told struct {
		Issue  string `json:"issue"`
		Status string `json:"issue_status"`
	}
	if err := json.Unmarshal([]byte(a.text), &told); err != nil || told.Issue != w.issue("one").Identifier || told.Status != "done" {
		t.Errorf("the agent is told %s", a.text)
	}
	if w.f.main() == w.f.base {
		t.Fatal("main has not moved")
	}
	w.wantIssue("finished", "one", model.IssueDone)
	said := w.closedByAgent("one")
	if len(said) != 1 || said[0].Payload["agent"] == nil || said[0].Payload["from"] != "in_review" || said[0].Payload["task"] != w.f.task {
		t.Errorf("the issue says %+v", said)
	}
	w.pass()
	w.wantStarted("one", "two")
	parent := must(w.o.GetIssue(t.Context(), "", w.look().Parent.IssueID))(t)
	if parent.Status.Closed() {
		t.Errorf("the parent issue is %s", parent.Status)
	}
}

// Approving the plan is what counts, not whether its work starts by itself.
func TestAgentClosesAStepItStarted(t *testing.T) {
	w := newPlanFinishWith(t, false, func(w *planWorld) string { return w.agentStarts(w.issue("one")) })
	w.finish()
	w.wantIssue("a step the agent started", "one", model.IssueDone)
}

// Where the issues are in a tracker too, which the outline said, it closes
// there as well.
func TestAgentClosesAStepInTheTracker(t *testing.T) {
	var fake *fakeTracker
	w := newPlanFinishWith(t, false, func(w *planWorld) string {
		fake = trackProject(t, w.o, w.project.ID, true)
		w.approveWith(false, planItemOf("one", "One"))
		w.o.FlushIssueTrackers(t.Context())
		return w.agentStarts(w.issue("one"))
	})
	w.o.FlushIssueTrackers(t.Context())
	w.finish()
	w.o.FlushIssueTrackers(t.Context())
	if iss := w.issue("one"); iss.Status != model.IssueDone || iss.External == nil {
		t.Fatalf("the issue is %s, in the tracker as %+v", iss.Status, iss.External)
	}
	if !slices.ContainsFunc(fakeUpdates(fake), func(f issuetracker.Fields) bool { return f.Status != nil && *f.Status == model.IssueDone }) {
		t.Errorf("the tracker got %+v", fakeUpdates(fake))
	}
}

// What is not certain leaves the issue to the person, and the plan says so.
func TestAgentLeavesTheIssueOfAPlan(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(w *planFinish)
		status model.IssueStatus
		wait   string
	}{
		{"the person cancelled it", func(w *planFinish) { w.setIssue("one", model.IssueCancelled) }, model.IssueCancelled, model.PlanWaitCancelled},
		{"the person put it off", func(w *planFinish) { w.setIssue("one", model.IssueDeferred) }, model.IssueDeferred, model.PlanWaitIssueOpen},
		{"another task works on it", func(w *planFinish) {
			other := *w.f.now()
			other.ID, other.Status = "tsk_other", model.TaskQueued
			if err := w.o.st.CreateTask(w.t.Context(), other); err != nil {
				w.t.Fatal(err)
			}
			w.o.syncIssueStatus(w.t.Context(), other.IssueID, other.ID)
		}, model.IssueInProgress, model.PlanWaitBlocked},
		{"it has an open sub-issue", func(w *planFinish) {
			parent := w.item("one").IssueID
			createTestIssue(w.t, w.o, w.project.ID, "More", IssueInput{ParentID: &parent, Status: issueStatusp(model.IssueTodo)})
		}, model.IssueInReview, model.PlanWaitIssueOpen},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newPlanFinish(t)
			c.change(w)
			w.finish()
			w.wantIssue(c.name, "one", c.status)
			if said := w.closedByAgent("one"); len(said) != 0 {
				t.Errorf("the issue says %+v", said)
			}
			w.pass()
			w.wantWait("two", c.wait, "One")
		})
	}
}

// Right before the issue closes, who may is asked again. A server that stopped
// between the two steps closes it at boot, and no issue is closed twice.
func TestPlanIssueClosesOnlyWhileTheAgentMay(t *testing.T) {
	w := newPlanFinish(t)
	w.setIssue("one", model.IssueDeferred) // so that finishing leaves it
	w.finish()
	w.setIssue("one", model.IssueInReview)
	again := func() { w.o.closePlanIssue(t.Context(), w.owner, w.thread, *w.f.now()) }

	w.f.setLevel(model.AutonomyManage)
	again()
	w.wantIssue("on Manage", "one", model.IssueInReview)
	w.f.setLevel(model.AutonomyAutopilot)
	w.f.pauseAgent()
	again()
	w.wantIssue("paused", "one", model.IssueInReview)
	th := must(w.o.st.GetThreadSummary(t.Context(), w.owner, w.thread))(t)
	if err := w.o.PauseAgent(t.Context(), w.owner, th.AgentID, false); err != nil {
		t.Fatal(err)
	}
	// The same person, another agent.
	other := agentThread(t, w.o, w.owner, model.AutonomyAutopilot, w.project.ID)
	w.o.closePlanIssue(t.Context(), w.owner, other, *w.f.now())
	w.wantIssue("another agent", "one", model.IssueInReview)

	stopped := func() {
		w.f.exec(`UPDATE agent_action SET state = 'running' WHERE name = ?`, finishTaskName)
		w.o.recoverAgentActions(t.Context())
	}
	stopped()
	w.wantIssue("after a restart", "one", model.IssueDone)
	w.setIssue("one", model.IssueTodo)
	stopped()
	w.wantIssue("reopened by the person", "one", model.IssueTodo)
	if n := len(w.closedByAgent("one")); n != 1 {
		t.Errorf("closed %d times", n)
	}
}

// Every other issue stays the person's: one that no plan has, and the parent
// of a plan.
func TestAgentClosesNoOtherIssue(t *testing.T) {
	var plain *model.IssueDetail
	w := newPlanFinishWith(t, false, func(w *planWorld) string {
		plain = createTestIssue(t, w.o, w.project.ID, "Plain", IssueInput{Status: issueStatusp(model.IssueTodo)})
		return w.agentStarts(plain)
	})
	ctx := t.Context()
	agent := must(w.o.st.GetThreadSummary(ctx, w.owner, w.thread))(t).AgentID
	for _, c := range []struct {
		name, agent, project, issue string
		want                        bool
	}{
		{"a step", agent, w.project.ID, w.item("one").IssueID, true},
		{"the parent", agent, w.project.ID, w.look().Parent.IssueID, false},
		{"no plan", agent, w.project.ID, plain.ID, false},
		{"another agent", "", w.project.ID, w.item("one").IssueID, false},
		{"another project", agent, "prj_other", w.item("one").IssueID, false},
	} {
		if got, err := w.o.st.ApprovedPlanStep(ctx, w.owner, c.agent, c.project, c.issue); err != nil || got != c.want {
			t.Errorf("%s: %v, %v", c.name, got, err)
		}
	}
	w.finish()
	if got := must(w.o.GetIssue(ctx, "", plain.ID))(t); got.Status != model.IssueInReview {
		t.Errorf("an issue of no plan is %s", got.Status)
	}
}
