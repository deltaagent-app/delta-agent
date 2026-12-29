//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
	"deltaagent.app/delta-agent/internal/worktree"
)

const issueReason = "The export opens, as the issue asks."

// issueWorld is a closeWorld whose agent may close issues and not tasks, with
// an issue of which the task is the only one.
type issueWorld struct {
	*closeWorld
	issue string
}

func newIssueWorld(t *testing.T) *issueWorld {
	t.Helper()
	w := &issueWorld{closeWorld: newCloseWorld(t)}
	w.issue = createTestIssue(t, w.o, w.project.ID, "Export", IssueInput{}).ID
	w.exec(`UPDATE task SET issue_id = ? WHERE id = ?`, w.issue, w.task)
	w.o.syncIssueStatus(t.Context(), w.issue, w.task)
	w.allow(false)
	w.allowIssues(true)
	return w
}

// newDoneIssueWorld is one whose task was merged and then marked done by a
// person.
func newDoneIssueWorld(t *testing.T) *issueWorld {
	t.Helper()
	w := newIssueWorld(t)
	w.squash()
	w.done()
	return w
}

// done marks the task done as a person does, whatever became of its work.
func (w *issueWorld) done() {
	w.t.Helper()
	w.exec(`UPDATE run SET status = 'ended' WHERE task_id = ?`, w.task)
	w.o.mu.Lock()
	delete(w.o.active, w.task)
	w.o.mu.Unlock()
	if _, err := w.o.MarkDoneWithOptions(context.Background(), w.task, MarkDoneOptions{Force: true}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *issueWorld) allowIssues(on bool) {
	w.t.Helper()
	ctx := context.Background()
	reader, _, err := w.o.ownerReader(ctx, w.owner, "UTC")
	if err != nil {
		w.t.Fatal(err)
	}
	th, err := w.o.st.GetThreadSummary(ctx, w.owner, w.thread)
	if err != nil {
		w.t.Fatal(err)
	}
	if a, err := w.o.UpdateThreadAgent(ctx, w.owner, th.AgentID, ThreadAgentPatch{CloseIssues: &on}, reader); err != nil || a.CloseIssues != on {
		w.t.Fatalf("agent %+v, %v", a, err)
	}
}

// linked adds a task to the issue, later than those it has.
func (w *issueWorld) linked(id string, status model.TaskStatus) {
	w.t.Helper()
	if err := w.o.st.CreateTask(context.Background(), model.Task{ID: id, ProjectID: w.project.ID, IssueID: w.issue, Title: "Task " + id, Prompt: "Go", RepoPath: w.repo,
		AgentKind: "claude", Status: status, CreatedAt: time.Now().UTC().Add(time.Hour)}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *issueWorld) sub(status model.IssueStatus) string {
	w.t.Helper()
	return createTestIssue(w.t, w.o, w.project.ID, "Sub", IssueInput{ParentID: &w.issue, Status: &status}).ID
}

func (w *issueWorld) detail() *model.IssueDetail {
	w.t.Helper()
	return must(w.o.GetIssue(context.Background(), "", w.issue))(w.t)
}

func (w *issueWorld) setStatus(id string, status model.IssueStatus) {
	w.t.Helper()
	must(w.o.UpdateIssue(context.Background(), "", id, IssueInput{Status: &status}))(w.t)
}

func (w *issueWorld) call() toolCall {
	return toolCall{closeIssueName, map[string]any{"project_id": w.project.ID, "issue": w.detail().Identifier, "reason": issueReason}}
}

func (w *issueWorld) closeIssue() toolAnswer {
	w.t.Helper()
	return actingTurn(w.t, w.o, w.owner, w.thread, w.call())[0]
}

// closings are the entries in the issue's history that close it.
func (w *issueWorld) closings() (out []model.TimelineEvent) {
	w.t.Helper()
	for _, e := range w.detail().Events {
		if e.Type == "issue.status" && e.Payload["to"] == string(model.IssueDone) {
			out = append(out, e)
		}
	}
	return out
}

func (w *issueWorld) closedIssue(what string, a toolAnswer) map[string]any {
	w.t.Helper()
	said := w.closings()
	if iss := w.detail(); a.failed || a.State != model.ActionDone || iss.Status != model.IssueDone || iss.CompletedAt == nil || len(said) == 0 {
		w.t.Fatalf("%s: %s, the issue is %s, closed %+v", what, a.text, iss.Status, said)
	}
	p := said[len(said)-1].Payload
	if p["by"] != "agent" || p["agent"] == nil || p["reason"] != issueReason {
		w.t.Errorf("%s: closed %+v", what, p)
	}
	return p
}

func (w *issueWorld) issueUntouched(what string) {
	w.t.Helper()
	if iss := w.detail(); iss.Status == model.IssueDone || len(w.closings()) != 0 {
		w.t.Errorf("%s: the issue is %s, closed %+v", what, iss.Status, w.closings())
	}
}

// issueOpen checks that a call changed nothing, left no card and says why.
func (w *issueWorld) issueOpen(what string, a toolAnswer, says string) {
	w.t.Helper()
	if !a.failed || !strings.Contains(a.text, says) {
		w.t.Errorf("%s: %s, want %q", what, a.text, says)
	}
	w.issueUntouched(what)
	if act := lastAction(w.t, w.o, w.owner, w.thread); act.Name != closeIssueName || act.State != model.ActionFailed {
		w.t.Errorf("%s: the action %+v", what, act)
	}
}

func (w *issueWorld) issueWaits(what string, a toolAnswer, approval string) model.AgentAction {
	w.t.Helper()
	act := lastAction(w.t, w.o, w.owner, w.thread)
	if a.failed || a.State != model.ActionWaiting || act.Name != closeIssueName || act.State != model.ActionWaiting || act.Approval != approval {
		w.t.Fatalf("%s: %s, %+v, want a card for %s", what, a.text, act, approval)
	}
	w.issueUntouched(what)
	return act
}

// --- it closes ------------------------------------------------------------------------

// The point of the setting: no card, although the thread holds the result of
// the task, and the history says who, for whom and why.
func TestAgentClosesADeliveredIssue(t *testing.T) {
	w := newDoneIssueWorld(t)
	waiting := createTestIssue(t, w.o, w.project.ID, "After", IssueInput{BlockedBy: &[]string{w.issue}})
	got := actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task), w.call())
	if got[0].failed {
		t.Fatalf("read: %s", got[0].text)
	}
	p := w.closedIssue("done and merged", got[1])
	if p["from"] != "in_review" || p["accepted"] != nil || strings.Contains(mustJSON(t, w.detail().Events), w.thread) {
		t.Errorf("closed %+v", p)
	}
	if after := must(w.o.GetIssue(t.Context(), "", waiting.ID))(t); len(after.BlockedByIssues) != 1 || !after.BlockedByIssues[0].Status.Closed() {
		t.Errorf("what it blocked: %+v", after.BlockedByIssues)
	}
	// Nothing but the issue changed.
	if len(w.dones()) != 1 || w.now().Status != model.TaskDone {
		t.Errorf("the task is %s", w.now().Status)
	}
	if again := w.closeIssue(); !again.failed || !strings.Contains(again.text, "done already") || len(w.closings()) != 1 {
		t.Errorf("again: %s", again.text)
	}
}

// The task ends, and without another word of the person both are closed.
func TestAgentClosesAnIssueInAnAutomaticTurn(t *testing.T) {
	w := newIssueWorld(t)
	w.squash()
	w.allow(true)
	actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task)) // the thread holds a result from now on
	l := holdFollowUpLoop(t, w.o)
	answers := modelCalls(t, w.o, closeCall(w.task), w.call())
	l.settle(w.task, model.TaskReview)
	l.pass()
	if auto := automatic(l.view(w.owner, w.thread)); len(auto) != 1 || len(*answers) != 2 {
		t.Fatalf("automatic turns %+v, answers %+v", auto, *answers)
	}
	w.closed((*answers)[0], model.ClosedMerged)
	w.closedIssue("automatic", (*answers)[1])
}

// close_task leaves the issue open. With both permissions the agent closes the
// one and then the other, in one turn and without a card.
func TestAgentClosesTheTaskAndThenItsIssue(t *testing.T) {
	w := newIssueWorld(t)
	w.squash()
	w.allow(true)
	first := actingTurn(t, w.o, w.owner, w.thread, closeCall(w.task))[0]
	w.closed(first, model.ClosedMerged)
	w.issueUntouched("closing the task")
	w.closedIssue("then the issue", w.closeIssue())

	w = newIssueWorld(t)
	w.squash()
	w.allow(true)
	got := actingTurn(t, w.o, w.owner, w.thread, closeCall(w.task), w.call())
	w.closed(got[0], model.ClosedMerged)
	w.closedIssue("in one turn", got[1])
}

// A person who put it back decides from then on.
func TestReopeningAnIssueKeepsItOpen(t *testing.T) {
	w := newDoneIssueWorld(t)
	w.closedIssue("first", w.closeIssue())
	act := lastAction(t, w.o, w.owner, w.thread)
	if !act.CanUndo {
		t.Errorf("no way back: %+v", act)
	}
	back, err := undo(t, w.o, w.owner, w.thread, act.ID)
	if iss := w.detail(); err != nil || back == nil || iss.Status != model.IssueInReview || iss.CompletedAt != nil {
		t.Fatalf("undone %+v, %v, the issue is %s", back, err, iss.Status)
	}
	for _, on := range []bool{true, false} {
		w.allowIssues(on)
		if a := w.closeIssue(); !a.failed || !strings.Contains(a.text, "opened again") || w.detail().Status != model.IssueInReview {
			t.Errorf("allowed %v: %s", on, a.text)
		}
	}
	// By hand counts the same, also after it was cancelled.
	for _, was := range []model.IssueStatus{model.IssueDone, model.IssueCancelled} {
		w = newDoneIssueWorld(t)
		w.setStatus(w.issue, was)
		w.setStatus(w.issue, model.IssueInProgress)
		if a := w.closeIssue(); !a.failed || !strings.Contains(a.text, "opened again") || w.detail().Status != model.IssueInProgress {
			t.Errorf("%s by hand: %s", was, a.text)
		}
	}
}

// What the person did after it is theirs: undoing does not overwrite it.
func TestUndoingACloseAfterAnotherChange(t *testing.T) {
	w := newDoneIssueWorld(t)
	w.closedIssue("first", w.closeIssue())
	act := lastAction(t, w.o, w.owner, w.thread)
	w.setStatus(w.issue, model.IssueInProgress)
	if _, err := undo(t, w.o, w.owner, w.thread, act.ID); err == nil || w.detail().Status != model.IssueInProgress {
		t.Errorf("undone over it: %v, the issue is %s", err, w.detail().Status)
	}
}

func TestAgentClosesASyncedIssue(t *testing.T) {
	w := newIssueWorld(t)
	fake := trackProject(t, w.o, w.project.ID, true)
	w.issue = createTestIssue(t, w.o, w.project.ID, "Synced", IssueInput{Status: issueStatusp(model.IssueInReview)}).ID
	w.exec(`UPDATE task SET issue_id = ? WHERE id = ?`, w.issue, w.task)
	w.o.FlushIssueTrackers(t.Context())
	w.squash()
	w.done()
	if w.detail().External == nil {
		t.Fatal("the issue is not in the tracker")
	}
	w.closedIssue("synced", w.closeIssue())
	w.o.FlushIssueTrackers(t.Context())
	if !slices.ContainsFunc(fakeUpdates(fake), func(f issuetracker.Fields) bool { return f.Status != nil && *f.Status == model.IssueDone }) {
		t.Errorf("the tracker got %+v", fakeUpdates(fake))
	}
}

// --- who may --------------------------------------------------------------------------

func TestClosingAnIssueWithoutThePermissionIsACard(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			w := newDoneIssueWorld(t)
			w.allowIssues(false)
			w.allow(true) // the one for tasks is another one
			w.setLevel(level)
			got := actingTurn(t, w.o, w.owner, w.thread, resultCall(w.task), w.call())
			card := w.issueWaits("off", got[1], model.ApprovalClosing)
			other := w.call()
			other.input["reason"] = "In other words."
			if again := actingTurn(t, w.o, w.owner, w.thread, other)[0]; again.State != model.ActionWaiting || len(actionsIn(settledTurns(t, w.o, w.owner, w.thread))) != 2 {
				t.Errorf("a second card: %s", again.text)
			}
			act, err := decide(t, w.o, w.owner, w.thread, card.ID, "accept")
			if err != nil || act.State != model.ActionDone || w.detail().Status != model.IssueDone {
				t.Fatalf("accepted %+v, %v", act, err)
			}
			if p := w.closings()[0].Payload; p["accepted"] != true || p["reason"] != issueReason || p["by"] != "agent" {
				t.Errorf("closed %+v", p)
			}
		})
	}
}

func TestDecliningACloseLeavesTheIssue(t *testing.T) {
	w := newDoneIssueWorld(t)
	w.allowIssues(false)
	card := w.issueWaits("off", w.closeIssue(), model.ApprovalClosing)
	if _, err := decide(t, w.o, w.owner, w.thread, card.ID, "reject"); err != nil {
		t.Fatal(err)
	}
	w.issueUntouched("declined")
}

// Accepting a card checks the facts as they are then.
func TestAcceptingAnIssueCloseChecksAgain(t *testing.T) {
	w := newDoneIssueWorld(t)
	w.allowIssues(false)
	card := w.issueWaits("off", w.closeIssue(), model.ApprovalClosing)
	w.sub(model.IssueTodo)
	if act, err := decide(t, w.o, w.owner, w.thread, card.ID, "accept"); err == nil && act.State == model.ActionDone {
		t.Fatalf("accepted %+v", act)
	}
	w.issueUntouched("a sub-issue since")
}

// Without a task that is done the server has nothing to check: always a card.
func TestAnIssueWithoutADoneTaskIsACard(t *testing.T) {
	w := newDoneIssueWorld(t)
	w.issue = createTestIssue(t, w.o, w.project.ID, "Talk", IssueInput{}).ID
	card := w.issueWaits("no task", w.closeIssue(), model.ApprovalClosing)
	if act, err := decide(t, w.o, w.owner, w.thread, card.ID, "accept"); err != nil || act.State != model.ActionDone || w.detail().Status != model.IssueDone {
		t.Fatalf("accepted %+v, %v", act, err)
	}

	w = newDoneIssueWorld(t)
	w.exec(`UPDATE task SET question = '{}' WHERE id = ?`, w.task)
	if !w.now().IsQuestion() {
		t.Fatal("not a question")
	}
	w.issueWaits("only a question about the code", w.closeIssue(), model.ApprovalClosing)
}

func TestIssuePermissionIsReadAgainBeforeClosing(t *testing.T) {
	w := newDoneIssueWorld(t)
	w.o.beforeClose = func() { w.allowIssues(false) }
	card := w.issueWaits("switched off", w.closeIssue(), model.ApprovalClosing)
	w.o.beforeClose = nil
	if act, err := decide(t, w.o, w.owner, w.thread, card.ID, "accept"); err != nil || act.State != model.ActionDone {
		t.Fatalf("accepted %+v, %v", act, err)
	}
	w = newDoneIssueWorld(t)
	w.o.beforeClose = w.pauseAgent
	w.issueOpen("paused", w.closeIssue(), "")
}

func TestAgentCannotAllowItselfToCloseIssues(t *testing.T) {
	w := newDoneIssueWorld(t)
	w.allowIssues(false)
	w.setLevel(model.AutonomyAutopilot)
	for _, tool := range (&TurnTools{autopilot: true}).List() {
		if fields := mustJSON(t, tool.InputSchema); strings.Contains(fields, "close_issues") {
			t.Errorf("%s takes the setting: %s", tool.Name, fields)
		}
	}
	call := w.call()
	call.input["close_issues"] = true
	got := actingTurn(t, w.o, w.owner, w.thread, call, toolCall{"update_agent", map[string]any{"close_issues": true}})
	if !got[0].failed || !got[1].failed {
		t.Errorf("answers %+v", got)
	}
	w.issueUntouched("a made up field")
	if setupAgentInput(w.project.ID, model.ProposedAgent{}).CloseIssues || strings.Contains(mustJSON(t, model.ProposedAgent{}), "close_issues") {
		t.Error("a proposed agent takes the setting")
	}
}

// It is off until its owner switches it on, and the one for tasks says nothing
// about it.
func TestCloseIssuesSettingIsTheOwners(t *testing.T) {
	w := newSourceWorld(t)
	o, ctx := w.o, t.Context()
	a, err := o.CreateThreadAgent(ctx, chatOwner, ThreadAgentInput{Name: "A", CloseTasks: true}, w.reader())
	if err != nil || !a.CloseTasks || a.CloseIssues {
		t.Fatalf("on by default: %+v, %v", a, err)
	}
	if a, err = o.UpdateThreadAgent(ctx, chatOwner, a.ID, ThreadAgentPatch{CloseIssues: new(true)}, w.reader()); err != nil || !a.CloseIssues {
		t.Fatalf("agent %+v, %v", a, err)
	}
	if b, err := o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{CloseTasks: new(true)}); err != nil || b.CloseIssues {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{CloseIssues: new(true)}); err != nil || !b.CloseIssues || !b.CloseTasks {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.UpdateBuiltinAgent(ctx, chatOwner, BuiltinAgentPatch{CloseTasks: new(false)}); err != nil || !b.CloseIssues || b.CloseTasks {
		t.Fatalf("built-in %+v, %v", b, err)
	}
	if b, err := o.BuiltinAgent(ctx, "usr_other"); err != nil || b.CloseIssues {
		t.Fatalf("somebody else's %+v, %v", b, err)
	}
	if setMemberLevel(a); a.CloseIssues {
		t.Error("a shared agent closes for its members")
	}
}

// A page can hold instructions, and there the permission does not reach.
func TestClosingAnIssueAfterAPageIsACard(t *testing.T) {
	w := newDoneIssueWorld(t)
	ctx := context.Background()
	turn, _, err := w.o.st.StartThreadTurn(ctx, w.owner, w.thread, newTestKey(), "Go on.", 0)
	if err != nil {
		t.Fatal(err)
	}
	tools, err := w.o.openTurnTools(ctx, w.owner, w.thread, turn.Seq, turnTaint{untrusted: true})
	if err != nil {
		t.Fatal(err)
	}
	a := callTool(t, tools, w.call())
	tools.end()
	if _, _, err := w.o.st.FinishThreadTurn(ctx, w.owner, w.thread, turn.Seq, model.TurnCompleted, "Reply."); err != nil {
		t.Fatal(err)
	}
	w.issueWaits("a page", a, model.ApprovalUntrusted)
}

func TestClosingAnIssueNeedsTheRoleAndTheLink(t *testing.T) {
	w := newDoneIssueWorld(t)
	other := createTestProject(t, w.o, "Other", t.TempDir())
	w.owner = limitedPerson(t, w.o, userauth.RoleOperator,
		model.ProjectGrant{ProjectID: w.project.ID, Role: userauth.RoleOperator}, model.ProjectGrant{ProjectID: other.ID, Role: userauth.RoleOperator})
	role := func(r string) { w.exec(`UPDATE project_member SET role = ? WHERE user_id = ?`, r, w.owner) }
	w.thread = agentThread(t, w.o, w.owner, model.AutonomyManage, w.project.ID)
	w.allowIssues(true)

	w.o.beforeClose = func() { role(userauth.RoleViewer) }
	w.issueOpen("a viewer since", w.closeIssue(), "only look")
	w.o.beforeClose = nil
	if a := w.closeIssue(); !a.failed || !strings.Contains(a.text, "only look") {
		t.Errorf("a viewer: %s", a.text)
	}
	role(userauth.RoleOperator)
	relink(t, w.o, w.owner, w.thread, other.ID)
	if a := w.closeIssue(); !a.failed {
		t.Errorf("an agent of another project: %s", a.text)
	}
	w.issueUntouched("no role or link")
	relink(t, w.o, w.owner, w.thread, w.project.ID)
	w.closedIssue("role and link", w.closeIssue())
}

// --- what has to hold -----------------------------------------------------------------

func TestWhatKeepsAnIssueOpen(t *testing.T) {
	for _, c := range []struct {
		what  string
		spoil func(w *issueWorld)
		says  string
	}{
		{"an open task", func(w *issueWorld) { w.linked("tsk_b", model.TaskQueued) }, "not finished (queued)"},
		{"a task that asks something", func(w *issueWorld) { w.linked("tsk_b", model.TaskNeedsInput) }, "not finished (needs input)"},
		{"a task in review", func(w *issueWorld) { w.linked("tsk_b", model.TaskReview) }, "in review"},
		{"a later task that stopped", func(w *issueWorld) { w.linked("tsk_b", model.TaskStopped) }, "it is stopped, and no later task"},
		{"a later task that failed", func(w *issueWorld) { w.linked("tsk_b", model.TaskFailed) }, "it is failed, and no later task"},
		{"an open sub-issue", func(w *issueWorld) { w.sub(model.IssueInReview) }, "sub-issues are still open"},
		{"a sub-issue in triage", func(w *issueWorld) { w.sub(model.IssueTriage) }, "sub-issues are still open"},
		{"in triage", func(w *issueWorld) {
			// Under the lock, or an update of the issue that is under way
			// (its fix, after done) writes the old status back.
			w.o.issueMu.Lock()
			defer w.o.issueMu.Unlock()
			w.exec(`UPDATE issue SET status = 'triage' WHERE id = ?`, w.issue)
		}, "it is in triage"},
		{"deferred", func(w *issueWorld) { w.setStatus(w.issue, model.IssueDeferred) }, "it is in deferred"},
		{"a later commit", func(w *issueWorld) { commitFile(w.t, w.dir, "more.txt", "more\n", "more") }, "not merged"},
		{"something not committed", func(w *issueWorld) {
			if err := os.WriteFile(w.dir+"/left.txt", []byte("left\n"), 0o644); err != nil {
				w.t.Fatal(err)
			}
		}, "not committed"},
		{"a folder that is gone", func(w *issueWorld) {
			if err := os.RemoveAll(w.dir); err != nil {
				w.t.Fatal(err)
			}
		}, "folder is gone"},
		{"a repository that cannot be read", func(w *issueWorld) {
			if err := os.Rename(w.repo+"/.git", w.repo+"/.hidden"); err != nil {
				w.t.Fatal(err)
			}
		}, "could not read"},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newDoneIssueWorld(t)
			c.spoil(w)
			w.issueOpen(c.what, w.closeIssue(), c.says)
			// Without the permission there is no card for it either.
			w.allowIssues(false)
			w.issueOpen(c.what+", proposed", w.closeIssue(), c.says)
		})
	}
}

func TestIssueWithWorkThatIsNotMerged(t *testing.T) {
	for _, c := range []struct {
		what  string
		spoil func(w *issueWorld)
		says  string
	}{
		{"no request", func(w *issueWorld) {}, "no merged request"},
		{"an open request", func(w *issueWorld) { w.request(model.PullRequestOpen) }, "its request is open"},
		{"a host that does not answer", func(w *issueWorld) {
			w.request(model.PullRequestMerged)
			w.hostErr = errors.New("dial tcp: no route to host")
		}, "Git host does not say"},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newIssueWorld(t)
			c.spoil(w)
			w.done()
			w.issueOpen(c.what, w.closeIssue(), c.says)
		})
	}
	w := newIssueWorld(t)
	w.request(model.PullRequestMerged)
	w.done()
	w.closedIssue("a request merged on the host only", w.closeIssue())
}

// A task that was given up does not hold an issue that a later one finished.
func TestALaterTaskFinishesTheIssue(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStopped, model.TaskFailed} {
		w := newDoneIssueWorld(t)
		w.linked("tsk_a", status)
		w.exec(`UPDATE task SET created_at = 1 WHERE id = 'tsk_a'`)
		w.closedIssue(string(status), w.closeIssue())
	}
}

// A parent closes only after all its sub-issues.
func TestAParentClosesAfterItsSubIssues(t *testing.T) {
	w := newDoneIssueWorld(t)
	one, two := w.sub(model.IssueInReview), w.sub(model.IssueTodo)
	w.issueOpen("two open", w.closeIssue(), "sub-issues are still open")
	w.setStatus(one, model.IssueDone)
	w.issueOpen("one open", w.closeIssue(), "sub-issues are still open")
	w.setStatus(two, model.IssueCancelled)
	w.closedIssue("none open", w.closeIssue())
}

// After cleaning up, the branch or what is on record about it is the proof.
func TestIssueOfATaskThatWasCleanedUp(t *testing.T) {
	ctx := context.Background()
	clean := func(w *issueWorld, force bool) {
		w.t.Helper()
		if res, err := w.o.CleanupTask(ctx, w.task, force); err != nil || !res.Removed {
			w.t.Fatalf("%+v, %v", res, err)
		}
	}
	branch := func(w *issueWorld, force bool) {
		w.t.Helper()
		if _, err := w.o.CleanupBranch(ctx, BranchCleanupInput{ProjectID: w.project.ID, Repo: w.repo, Branch: w.branch, DeleteBranch: true, Force: force}); err != nil {
			w.t.Fatal(err)
		}
	}
	newWorld := func(merged bool) *issueWorld {
		w := newIssueWorld(t)
		w.o.wt = worktree.New(filepath.Dir(w.dir))
		if merged {
			w.squash()
			w.done()
		}
		return w
	}
	w := newWorld(true)
	clean(w, false)
	w.closedIssue("only the folder", w.closeIssue())

	w = newWorld(true)
	clean(w, false)
	branch(w, false)
	w.closedIssue("folder and branch", w.closeIssue())

	w = newWorld(true)
	clean(w, true)
	w.issueOpen("forced", w.closeIssue(), "folder is gone")

	w = newWorld(false)
	w.done()
	clean(w, false)
	w.issueOpen("not merged", w.closeIssue(), "no merged request")
	branch(w, true)
	w.issueOpen("a branch thrown away", w.closeIssue(), "no merged request")

	w = newWorld(false)
	w.request(model.PullRequestMerged)
	w.done()
	clean(w, false)
	w.closedIssue("merged on the host, folder gone", w.closeIssue())
}

// A subtask hands its work to the task that delegated it: it is not merged
// before that one's is.
func TestIssueOfASubtask(t *testing.T) {
	w := newDoneIssueWorld(t)
	ctx := context.Background()
	lead := "tsk_lead"
	if err := w.o.st.CreateTask(ctx, model.Task{ID: lead, ProjectID: w.project.ID, Title: "Lead", Prompt: "Go", RepoPath: w.repo, AgentKind: "claude", Status: model.TaskReview, Worktree: true}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir() + "/lead"
	gitRun(t, w.repo, "worktree", "add", "-q", "-b", "delta/lead", dir, w.base)
	gitRun(t, dir, "merge", "-q", "--ff-only", w.branch)
	now := time.Now().UTC()
	if err := w.o.st.CreateRun(ctx, model.Run{ID: "run_lead", TaskID: lead, Attempt: 1, HerdrSession: "s", AgentKind: "claude", Status: model.RunEnded, StartedAt: now, LastActivityAt: now,
		WorktreePath: dir, Branch: "delta/lead", BaseBranch: "main", BaseCommit: w.base}); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE task SET parent_id = ?, subtask_key = 'sub' WHERE id = ?`, lead, w.task)
	w.exec(`UPDATE run SET base_branch = 'delta/lead' WHERE task_id = ?`, w.task)
	w.issueOpen("the lead is in review", w.closeIssue(), "delegated it")
	setTask(t, w.o, lead, model.TaskDone)
	w.closedIssue("the lead is done and merged", w.closeIssue())
}

func TestCloseIssueRaces(t *testing.T) {
	for _, c := range []struct {
		what   string
		change func(w *issueWorld)
	}{
		{"a new task", func(w *issueWorld) { w.linked("tsk_b", model.TaskQueued) }},
		{"its task is taken up again", func(w *issueWorld) {
			must(1, w.o.st.SetTaskStatus(context.Background(), w.task, model.TaskRunning, ""))(w.t)
		}},
		{"a sub-issue", func(w *issueWorld) { w.sub(model.IssueTodo) }},
		{"put off", func(w *issueWorld) { w.setStatus(w.issue, model.IssueDeferred) }},
		{"cancelled", func(w *issueWorld) { w.setStatus(w.issue, model.IssueCancelled) }},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newDoneIssueWorld(t)
			w.o.beforeClose = func() { c.change(w) }
			w.issueOpen(c.what, w.closeIssue(), "")
		})
	}
}

func TestCloseIssueInput(t *testing.T) {
	w := newDoneIssueWorld(t)
	id := w.detail().Identifier
	for what, in := range map[string]map[string]any{
		"no reason": {"project_id": w.project.ID, "issue": id},
		"blank":     {"project_id": w.project.ID, "issue": id, "reason": " \n "},
		"long":      {"project_id": w.project.ID, "issue": id, "reason": strings.Repeat("a", maxCloseReason+1)},
		"no issue":  {"project_id": w.project.ID, "reason": issueReason},
		"a status":  {"project_id": w.project.ID, "issue": id, "reason": issueReason, "status": "cancelled"},
	} {
		if a := actingTurn(t, w.o, w.owner, w.thread, toolCall{closeIssueName, in})[0]; !a.failed {
			t.Errorf("%s: %s", what, a.text)
		}
	}
	w.issueUntouched("bad input")
}

// --- what the agent reads ---------------------------------------------------------------

func (w *issueWorld) closing() *issueClosing {
	w.t.Helper()
	a := actingTurn(w.t, w.o, w.owner, w.thread, toolCall{"get_issue", map[string]any{"project_id": w.project.ID, "issue": w.detail().Identifier}})[0]
	var d struct {
		Closing *issueClosing `json:"closing"`
	}
	if a.failed {
		w.t.Fatal(a.text)
	}
	if err := json.Unmarshal(a.Data, &d); err != nil {
		w.t.Fatal(err)
	}
	return d.Closing
}

func TestGetIssueSaysWhatBlocksClosing(t *testing.T) {
	w := newDoneIssueWorld(t)
	c := w.closing()
	if c == nil || !c.Directly || c.Blocks == nil || len(c.Blocks) != 0 || len(c.Tasks) != 1 || c.Tasks[0] != (issueClosingOfTask{w.task, "merged", "main"}) {
		t.Fatalf("closing %+v", c)
	}
	w.sub(model.IssueTodo)
	w.linked("tsk_b", model.TaskReview)
	w.allowIssues(false)
	if c = w.closing(); c.Directly || len(c.Blocks) != 2 || !strings.Contains(c.Blocks[0], "sub-issues") || !strings.Contains(c.Blocks[1], `"Task tsk_b"`) {
		t.Errorf("closing %+v", c)
	}
	w.setStatus(w.issue, model.IssueDone)
	if c = w.closing(); c != nil {
		t.Errorf("a closed issue: %+v", c)
	}
}

func TestTurnIsToldWhetherItMayCloseIssues(t *testing.T) {
	on, off := stepFor(&TurnTools{closesIssues: true}).instructions, stepFor(&TurnTools{closes: true, autopilot: true}).instructions
	if !strings.Contains(on, closeIssueInstructions) || strings.Contains(on, proposeCloseIssueInstructions) || strings.Contains(off, closeIssueInstructions) || !strings.Contains(off, proposeCloseIssueInstructions) {
		t.Error("the instructions do not follow the permission")
	}
}
