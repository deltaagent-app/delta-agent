package orchestrator

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// deleteWorld is a project in a Git repository with finished tasks.
type deleteWorld struct {
	t       *testing.T
	o       *Orchestrator
	repo    string
	project *model.Project
}

func newDeleteWorld(t *testing.T) *deleteWorld {
	t.Helper()
	o, _ := projectWorld(t)
	repo := newGitRepo(t)
	return &deleteWorld{t: t, o: o, repo: repo, project: createTestProject(t, o, "Atlas", repo)}
}

// branch makes a branch with one commit that main lacks.
func (w *deleteWorld) branch(name string) {
	w.t.Helper()
	gitRun(w.t, w.repo, "checkout", "-q", "-b", name)
	commitFile(w.t, w.repo, strings.ReplaceAll(name, "/", "-")+".txt", name, "work on "+name)
	gitRun(w.t, w.repo, "checkout", "-q", "main")
}

// task is a finished one that worked on branch ("" for one that never ran).
func (w *deleteWorld) task(id, title, branch string) {
	w.t.Helper()
	if err := w.o.st.CreateTask(w.t.Context(), model.Task{ID: id, Title: title, Prompt: "do it", RepoPath: w.repo, AgentKind: "claude",
		Status: model.TaskDone, ProjectID: w.project.ID}); err != nil {
		w.t.Fatal(err)
	}
	if branch == "" {
		return
	}
	now := time.Now().UTC()
	if err := w.o.st.CreateRun(w.t.Context(), model.Run{ID: "run_" + id, TaskID: id, Attempt: 1, AgentKind: "claude", HerdrSession: "test", Status: model.RunEnded,
		StartedAt: now, LastActivityAt: now, WorktreePath: filepath.Join(w.t.TempDir(), "gone"), Branch: branch, BaseBranch: "main"}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *deleteWorld) hasTask(id string) bool {
	w.t.Helper()
	task, err := w.o.st.GetTask(w.t.Context(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		w.t.Fatal(err)
	}
	return err == nil && task != nil
}

func (w *deleteWorld) hasIssue(id string) bool {
	w.t.Helper()
	_, err := w.o.st.GetIssue(w.t.Context(), id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		w.t.Fatal(err)
	}
	return err == nil
}

func (w *deleteWorld) call(name string, ids ...string) toolCall {
	return toolCall{name, map[string]any{"project_id": w.project.ID, "ids": ids, "reason": "They are duplicates."}}
}

func (w *deleteWorld) projectCall() toolCall {
	return toolCall{deleteProjectName, map[string]any{"project_id": w.project.ID, "reason": "It was a test."}}
}

// card proposes and returns the thread and its waiting card.
func (w *deleteWorld) card(c toolCall) (string, model.AgentAction) {
	w.t.Helper()
	thread := agentThread(w.t, w.o, chatOwner, model.AutonomyAsk, w.project.ID)
	return thread, w.cardIn(thread, c)
}

func (w *deleteWorld) cardIn(thread string, c toolCall) model.AgentAction {
	w.t.Helper()
	if got := actingTurn(w.t, w.o, chatOwner, thread, c)[0]; got.failed || got.State != model.ActionWaiting {
		w.t.Fatalf("answer %+v", got)
	}
	return lastAction(w.t, w.o, chatOwner, thread)
}

func (w *deleteWorld) answer(thread, id string, in AgentDecision) (*model.AgentAction, error) {
	w.t.Helper()
	in.Decision = firstNonEmpty(in.Decision, "accept")
	return answerAs(w.t, w.o, chatOwner, thread, id, in, true)
}

// refuses checks that an answer does nothing and leaves the card waiting.
func (w *deleteWorld) refuses(what, thread, id string, in AgentDecision, want error, says string) {
	w.t.Helper()
	_, err := w.answer(thread, id, in)
	if !errors.Is(err, want) || !strings.Contains(err.Error(), says) {
		w.t.Fatalf("%s: %v, want %v with %q", what, err, want, says)
	}
	if a := lastAction(w.t, w.o, chatOwner, thread); a.State != model.ActionWaiting {
		w.t.Fatalf("%s: the card is %+v", what, a)
	}
}

// No level and no permission skips the card, for any of the three.
func TestDeletingAlwaysWaits(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			w := newDeleteWorld(t)
			w.task("tsk_one", "One", "")
			iss := createTestIssue(t, w.o, w.project.ID, "Twice", IssueInput{})
			empty := createTestProject(t, w.o, "Empty", t.TempDir())
			thread := allowEverything(t, w.o, chatOwner, level, w.project.ID, empty.ID)
			for _, c := range []toolCall{w.call(deleteTasksName, "tsk_one"), w.call(deleteIssuesName, iss.Identifier),
				{deleteProjectName, map[string]any{"project_id": empty.ID, "reason": "Unused."}}} {
				if got := actingTurn(t, w.o, chatOwner, thread, c)[0]; got.failed || got.State != model.ActionWaiting || !strings.Contains(got.Note, "sensitive") {
					t.Errorf("%s: %+v", c.name, got)
				}
				card := lastAction(t, w.o, chatOwner, thread)
				if !card.Sensitive || card.Name != c.name {
					t.Errorf("card %+v", card)
				}
				if _, err := answerAs(t, w.o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept", Confirm: card.Confirm}, false); !errors.Is(err, ErrSignedInSession) {
					t.Errorf("%s without a session: %v", c.name, err)
				}
			}
			if !w.hasTask("tsk_one") || !w.hasIssue(iss.ID) || getProject(t, w.o, empty.ID) == nil {
				t.Error("something was deleted")
			}
		})
	}
}

// The card of a task names the commits that are not merged and asks for the
// task's title; what it says goes is gone, and the branch stays.
func TestDeleteTaskWithUnmergedWork(t *testing.T) {
	w := newDeleteWorld(t)
	w.branch("delta/export")
	w.task("tsk_one", "Fix the export", "delta/export")
	thread, card := w.card(w.call(deleteTasksName, "tsk_one"))
	asked := shownIn[deleteListAsked](t, card)
	if len(asked.Items) != 1 || !asked.Items[0].Unsafe || len(asked.Items[0].Branches) != 1 || card.Title != "Fix the export" || card.Confirm != "Fix the export" {
		t.Fatalf("card %+v, %+v", card, asked)
	}
	if b := asked.Items[0].Branches[0]; b.Name != "delta/export" || b.Base != "main" || b.State != branchUnmerged || b.Commits != 1 || b.Commit == "" {
		t.Fatalf("branch %+v", b)
	}
	for _, typed := range []string{"", "fix the export", "tsk_one", "Atlas"} {
		w.refuses("typed "+typed, thread, card.ID, AgentDecision{Confirm: typed}, ErrConfirmation, "")
	}
	done, err := w.answer(thread, card.ID, AgentDecision{Confirm: "Fix the export"})
	if err != nil || done.State != model.ActionDone || w.hasTask("tsk_one") {
		t.Fatalf("%+v, %v", done, err)
	}
	if runs, err := w.o.st.ListRuns(t.Context(), "tsk_one"); err != nil || len(runs) != 0 {
		t.Errorf("runs %+v, %v", runs, err)
	}
	if !gitOK(w.repo, "rev-parse", "--verify", "delta/export") {
		t.Error("the branch is gone")
	}
	types, events := sensitiveSteps(t, w.o)
	if !slices.Equal(types, []string{"proposed", "accepted"}) {
		t.Fatalf("events %v", types)
	}
	if raw := mustJSON(t, events[1].Payload); !strings.Contains(raw, "tsk_one") || strings.Contains(raw, "duplicates") {
		t.Errorf("accepted: %s", raw)
	}
	if _, err := w.answer(thread, card.ID, AgentDecision{Confirm: "Fix the export"}); err != nil && !errors.Is(err, ErrConflict) {
		t.Errorf("a second answer: %v", err)
	}
	if types, _ := sensitiveSteps(t, w.o); len(types) != 2 {
		t.Errorf("a second answer did something: %v", types)
	}
}

// Merged work, a branch that is gone and a task that never ran ask for no
// typing; what Git cannot tell does.
func TestDeleteTaskBranchStates(t *testing.T) {
	w := newDeleteWorld(t)
	w.branch("delta/merged")
	gitRun(t, w.repo, "merge", "-q", "--no-ff", "-m", "merge", "delta/merged")
	w.task("tsk_merged", "Merged", "delta/merged")
	w.task("tsk_gone", "Gone", "delta/gone")
	w.task("tsk_never", "Never ran", "")
	thread, card := w.card(w.call(deleteTasksName, "tsk_merged", "tsk_gone", "tsk_never"))
	states := map[string]string{}
	for _, item := range shownIn[deleteListAsked](t, card).Items {
		if item.Unsafe {
			t.Errorf("unsafe: %+v", item)
		}
		for _, b := range item.Branches {
			states[item.ID] += b.State
		}
	}
	if states["tsk_merged"] != branchMerged || states["tsk_gone"] != branchGone || states["tsk_never"] != "" || card.Confirm != "" {
		t.Fatalf("states %v, card %+v", states, card)
	}
	w.refuses("typed for nothing", thread, card.ID, AgentDecision{Confirm: "Atlas"}, ErrInvalid, "no typed confirmation")
	// Git stops answering: unknown is not merged.
	if err := os.Rename(filepath.Join(w.repo, ".git"), filepath.Join(w.repo, ".hidden")); err != nil {
		t.Fatal(err)
	}
	w.refuses("Git is unreachable", thread, card.ID, AgentDecision{}, ErrConflict, "Nothing was deleted")
	other, card := w.card(w.call(deleteTasksName, "tsk_merged"))
	item := shownIn[deleteListAsked](t, card).Items[0]
	if !item.Unsafe || len(item.Branches) != 1 || item.Branches[0].State != branchUnknown || card.Confirm != "Merged" {
		t.Fatalf("unknown: %+v, card %+v", item, card)
	}
	w.refuses("nothing typed", other, card.ID, AgentDecision{}, ErrConfirmation, "")
	if !w.hasTask("tsk_merged") || !w.hasTask("tsk_gone") {
		t.Error("something was deleted")
	}
}

// What the Work screen refuses is refused before there is a card, and again
// when it came up since.
func TestDeleteTaskRefusals(t *testing.T) {
	w := newDeleteWorld(t)
	w.task("tsk_one", "One", "")
	w.task("tsk_two", "Two", "")
	thread := agentThread(t, w.o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	refused := func(what string, c toolCall) {
		t.Helper()
		if got := actingTurn(t, w.o, chatOwner, thread, c)[0]; !got.failed {
			t.Errorf("%s: %+v", what, got)
		}
	}
	refused("nothing", w.call(deleteTasksName))
	refused("an unknown one", w.call(deleteTasksName, "tsk_one", "tsk_none"))
	refused("no reason", toolCall{deleteTasksName, map[string]any{"project_id": w.project.ID, "ids": []string{"tsk_one"}, "reason": " "}})
	for _, status := range []model.TaskStatus{model.TaskRunning, model.TaskReview} {
		setTaskStatus(t, w.o, "tsk_two", status)
		refused(string(status), w.call(deleteTasksName, "tsk_one", "tsk_two"))
	}
	setTaskStatus(t, w.o, "tsk_two", model.TaskDone)
	other := createTestProject(t, w.o, "Other", t.TempDir())
	refused("a task of another project", toolCall{deleteTasksName, map[string]any{"project_id": other.ID, "ids": []string{"tsk_one"}, "reason": "x"}})
	if acts := actionsIn(settledTurns(t, w.o, chatOwner, thread)); len(acts) != 0 {
		t.Fatalf("stored %+v", acts)
	}

	// One item starts after the card was made: nothing goes, and the person can
	// leave it out and delete the other.
	thread, card := w.card(w.call(deleteTasksName, "tsk_one", "tsk_two"))
	setTaskStatus(t, w.o, "tsk_two", model.TaskRunning)
	w.refuses("a running task", thread, card.ID, AgentDecision{}, ErrConflict, "Nothing was deleted")
	if !w.hasTask("tsk_one") {
		t.Fatal("the other one was deleted")
	}
	if done, err := w.answer(thread, card.ID, AgentDecision{LeaveOut: []string{"tsk_two"}}); err != nil || done.State != model.ActionDone {
		t.Fatalf("%+v, %v", done, err)
	}
	if w.hasTask("tsk_one") || !w.hasTask("tsk_two") {
		t.Error("it deleted something else")
	}
}

// New commits on one branch of a list stop the whole list.
func TestDeleteListWithOneChanged(t *testing.T) {
	w := newDeleteWorld(t)
	w.branch("delta/a")
	w.task("tsk_a", "Work A", "delta/a")
	w.task("tsk_b", "Work B", "")
	thread, card := w.card(w.call(deleteTasksName, "tsk_a", "tsk_b"))
	if card.Title != "Atlas" || card.Confirm != "Atlas" {
		t.Fatalf("card %+v", card)
	}
	gitRun(t, w.repo, "checkout", "-q", "delta/a")
	commitFile(t, w.repo, "more.txt", "more", "more")
	gitRun(t, w.repo, "checkout", "-q", "main")
	w.refuses("a new commit", thread, card.ID, AgentDecision{Confirm: "Atlas"}, ErrConflict, "Work A is not as this card shows it")
	if !w.hasTask("tsk_a") || !w.hasTask("tsk_b") {
		t.Fatal("half the list was deleted")
	}
	// Asked again, the agent gets a new card with the new facts.
	again := w.cardIn(thread, w.call(deleteTasksName, "tsk_b", "tsk_a"))
	if again.ID == card.ID || shownIn[deleteListAsked](t, again).Items[0].Branches[0].Commits != 2 {
		t.Fatalf("again: %+v", again)
	}
	// And the same question about the same facts is the same card.
	if same := w.cardIn(thread, w.call(deleteTasksName, "tsk_a", "tsk_b")); same.ID != again.ID {
		t.Errorf("a repeated call made %s beside %s", same.ID, again.ID)
	}
}

// A person takes items off the list and can do nothing else to it.
func TestDeleteLeavingItemsOut(t *testing.T) {
	w := newDeleteWorld(t)
	w.branch("delta/a")
	w.task("tsk_a", "Work A", "delta/a")
	w.task("tsk_b", "Work B", "")
	w.task("tsk_c", "Work C", "")
	w.task("tsk_other", "Not on it", "")
	thread, card := w.card(w.call(deleteTasksName, "tsk_a", "tsk_b", "tsk_c"))
	for what, ids := range map[string][]string{
		"an item that is not on it": {"tsk_other"},
		"an unknown id":             {"tsk_b", "tsk_none"},
		"an empty id":               {""},
		"the same twice":            {"tsk_b", "tsk_b"},
		"everything":                {"tsk_a", "tsk_b", "tsk_c"},
	} {
		w.refuses(what, thread, card.ID, AgentDecision{Confirm: "Atlas", LeaveOut: ids}, ErrInvalid, "leave_out")
	}
	w.refuses("options", thread, card.ID, AgentDecision{Confirm: "Atlas", Options: json.RawMessage(`{"items":[{"id":"tsk_other"}]}`)}, ErrInvalid, "")
	// An empty list leaves nothing out: tsk_a still asks for the name.
	w.refuses("an empty list", thread, card.ID, AgentDecision{LeaveOut: []string{}}, ErrConfirmation, "")
	if got := string(lastAction(t, w.o, chatOwner, thread).Input); got != string(card.Input) {
		t.Fatalf("the card changed: %s", got)
	}
	// Without the unmerged one there is nothing to type.
	done, err := w.answer(thread, card.ID, AgentDecision{LeaveOut: []string{"tsk_a", "tsk_c"}})
	if err != nil || done.State != model.ActionDone {
		t.Fatalf("%+v, %v", done, err)
	}
	if !w.hasTask("tsk_a") || w.hasTask("tsk_b") || !w.hasTask("tsk_c") || !w.hasTask("tsk_other") {
		t.Fatal("it deleted something else")
	}
	asked := shownIn[deleteListAsked](t, *done)
	if len(asked.Items) != 1 || asked.Items[0].ID != "tsk_b" || !slices.Equal(refIDs(asked.LeftOut), []string{"tsk_a", "tsk_c"}) {
		t.Errorf("the card keeps %+v", asked)
	}
	types, events := sensitiveSteps(t, w.o)
	if !slices.Equal(types, []string{"proposed", "accepted"}) {
		t.Fatalf("events %v", types)
	}
	var accepted struct {
		Delete  []struct{ ID string }
		LeftOut []string `json:"left_out"`
	}
	raw := mustJSON(t, events[1].Payload)
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, part := range append([]json.RawMessage{json.RawMessage(raw)}, slicesOfValues(payload)...) {
		if json.Unmarshal(part, &accepted) == nil && len(accepted.Delete) == 1 {
			found = accepted.Delete[0].ID == "tsk_b" && slices.Equal(accepted.LeftOut, []string{"tsk_a", "tsk_c"})
			break
		}
	}
	if !found {
		t.Errorf("the accepted event does not hold the final list: %s", raw)
	}
}

func slicesOfValues(m map[string]json.RawMessage) (out []json.RawMessage) {
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// Leaving out is for lists: an action without one refuses it.
func TestLeaveOutNeedsAList(t *testing.T) {
	w := newDeleteWorld(t)
	thread, card := w.card(protectCall(w.project.ID, []string{"main"}, nil))
	w.refuses("a card without a list", thread, card.ID, AgentDecision{LeaveOut: []string{"main"}}, ErrInvalid, "no list")
}

// An issue: its comments go, its sub-issues and tasks stay without it.
func TestDeleteIssues(t *testing.T) {
	w := newDeleteWorld(t)
	o := w.o
	parent := createTestIssue(t, o, w.project.ID, "Parent", IssueInput{})
	child := createTestIssue(t, o, w.project.ID, "Child", IssueInput{ParentID: &parent.ID})
	alone := createTestIssue(t, o, w.project.ID, "Alone", IssueInput{})
	w.branch("delta/p")
	w.task("tsk_p", "Work on it", "delta/p")
	w.exec(`UPDATE task SET issue_id = ? WHERE id = 'tsk_p'`, parent.ID)
	thread, card := w.card(w.call(deleteIssuesName, alone.Identifier, parent.Identifier))
	asked := shownIn[deleteListAsked](t, card)
	if len(asked.Items) != 2 || asked.Items[0].Name != parent.Identifier || asked.Items[1].Unsafe || card.Confirm != "Atlas" {
		t.Fatalf("card %+v: %+v", card, asked)
	}
	got := asked.Items[0]
	if !got.Unsafe || len(got.SubIssues) != 1 || got.SubIssues[0].Name != child.Identifier || len(got.Tasks) != 1 || got.Tasks[0].Title != "Work on it" || len(got.Branches) != 1 {
		t.Fatalf("the parent: %+v", got)
	}

	// A sub-issue more than the card shows.
	late := createTestIssue(t, o, w.project.ID, "Late", IssueInput{ParentID: &parent.ID})
	w.refuses("a new sub-issue", thread, card.ID, AgentDecision{Confirm: "Atlas"}, ErrConflict, parent.Identifier+" is not as this card shows it: its sub-issues changed")
	if !w.hasIssue(parent.ID) || !w.hasIssue(alone.ID) {
		t.Fatal("something was deleted")
	}
	one := w.cardIn(thread, w.call(deleteIssuesName, parent.Identifier))
	if one.Title != parent.Identifier || one.Confirm != parent.Identifier {
		t.Fatalf("one: %+v", one)
	}
	if done, err := w.answer(thread, one.ID, AgentDecision{Confirm: parent.Identifier}); err != nil || done.State != model.ActionDone {
		t.Fatalf("%+v, %v", done, err)
	}
	if w.hasIssue(parent.ID) || !w.hasIssue(alone.ID) {
		t.Fatal("it deleted something else")
	}
	for _, id := range []string{child.ID, late.ID} {
		if iss := issueNow(t, o, id); iss.ParentID != "" {
			t.Errorf("%s still has a parent", iss.Identifier)
		}
	}
	if task, err := o.st.GetTask(t.Context(), "tsk_p"); err != nil || task.IssueID != "" {
		t.Errorf("the task: %+v, %v", task, err)
	}
}

// A project: typed always, refused with tasks, and its record survives it.
func TestDeleteProjectCard(t *testing.T) {
	w := newDeleteWorld(t)
	w.branch("delta/loose")
	iss := createTestIssue(t, w.o, w.project.ID, "Left over", IssueInput{})
	thread, card := w.card(w.projectCall())
	asked := shownIn[deleteProjectAsked](t, card)
	if card.Confirm != "Atlas" || asked.Contents["issues"] != 1 || asked.Contents["open_issues"] != 1 || asked.Folder != w.repo ||
		len(asked.Branches) != 1 || asked.Branches[0].Name != "delta/loose" || asked.Unread {
		t.Fatalf("card %+v: %+v", card, asked)
	}
	w.refuses("nothing typed", thread, card.ID, AgentDecision{}, ErrConfirmation, "")
	w.refuses("a part", thread, card.ID, AgentDecision{Confirm: "Atla"}, ErrConfirmation, "")
	w.refuses("leaving out", thread, card.ID, AgentDecision{Confirm: "Atlas", LeaveOut: []string{iss.ID}}, ErrInvalid, "no list")
	more := createTestIssue(t, w.o, w.project.ID, "One more", IssueInput{})
	w.refuses("a new issue", thread, card.ID, AgentDecision{Confirm: "Atlas"}, ErrConflict, "what is in it changed")
	w.task("tsk_new", "New", "")
	w.refuses("a task", thread, card.ID, AgentDecision{Confirm: "Atlas"}, ErrConflict, "")
	if got := actingTurn(t, w.o, chatOwner, thread, w.projectCall())[0]; !got.failed {
		t.Fatalf("a project with a task: %+v", got)
	}
	if _, err := w.o.DeleteTaskAs(t.Context(), Caller{}, "tsk_new"); err != nil {
		t.Fatal(err)
	}

	card = w.cardIn(thread, w.projectCall())
	done, err := w.answer(thread, card.ID, AgentDecision{Confirm: "Atlas"})
	if err != nil || done.State != model.ActionDone {
		t.Fatalf("%+v, %v", done, err)
	}
	if _, err := w.o.GetProject(t.Context(), w.project.ID); !errors.Is(err, ErrNotFound) && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the project: %v", err)
	}
	if w.hasIssue(iss.ID) || w.hasIssue(more.ID) {
		t.Error("its issues stayed")
	}
	if !gitOK(w.repo, "rev-parse", "--verify", "delta/loose") {
		t.Error("the folder or its branch is gone")
	}
	after := lastAction(t, w.o, chatOwner, thread)
	if after.Title != "Atlas" || shownIn[deleteProjectAsked](t, after).Contents["issues"] != 2 {
		t.Errorf("the card afterwards: %+v", after)
	}
	types, events := sensitiveSteps(t, w.o)
	if len(types) == 0 || types[len(types)-1] != "accepted" || !strings.Contains(mustJSON(t, events[len(events)-1].Payload), "Atlas") {
		t.Errorf("events %v", types)
	}
}

// Only the roles of the Work screens: tasks and issues for an operator, a
// project for an admin. Rejecting deletes nothing.
func TestDeletingAsksForTheRole(t *testing.T) {
	w := newDeleteWorld(t)
	_, bob := twoPeople(t, w.o)
	w.task("tsk_one", "One", "")
	thread := agentThread(t, w.o, bob.UserID, model.AutonomyAutopilot, w.project.ID)
	actingTurn(t, w.o, bob.UserID, thread, w.projectCall())
	acts := actionsIn(settledTurns(t, w.o, bob.UserID, thread))
	for _, a := range acts {
		if _, err := answerAs(t, w.o, bob.UserID, thread, a.ID, AgentDecision{Decision: "accept", Confirm: "Atlas"}, true); !errors.Is(err, ErrActionRole) {
			t.Errorf("an operator deletes a project: %v", err)
		}
	}
	getProject(t, w.o, w.project.ID)
	actingTurn(t, w.o, bob.UserID, thread, w.call(deleteTasksName, "tsk_one"))
	card := lastAction(t, w.o, bob.UserID, thread)
	if card.Name != deleteTasksName {
		t.Fatalf("card %+v", card)
	}
	// The role is read on acceptance, not when the card was made.
	reader, _, err := w.o.ownerReader(t.Context(), bob.UserID, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	reader.SignedIn, reader.DeletesWork = true, false
	if _, err := w.o.AnswerAgentAction(t.Context(), bob.UserID, thread, card.ID, AgentDecision{Decision: "accept"}, reader); !errors.Is(err, ErrActionRole) {
		t.Fatalf("without the role: %v", err)
	}
	if done, err := answerAs(t, w.o, bob.UserID, thread, card.ID, AgentDecision{Decision: "reject"}, true); err != nil || done.State != model.ActionRejected || !w.hasTask("tsk_one") {
		t.Fatalf("reject: %+v, %v", done, err)
	}
	if types, _ := sensitiveSteps(t, w.o); types[len(types)-1] != "rejected" {
		t.Errorf("events %v", types)
	}
	if _, err := answerAs(t, w.o, bob.UserID, thread, card.ID, AgentDecision{Decision: "accept"}, true); !errors.Is(err, ErrConflict) || !w.hasTask("tsk_one") {
		t.Errorf("accepting it after all: %v", err)
	}
}

// The server stopped between the decision and the deletion: nothing is
// deleted by the restart, the card waits again and says nothing false.
func TestDeleteAfterRestart(t *testing.T) {
	w := newDeleteWorld(t)
	w.task("tsk_one", "One", "")
	w.task("tsk_two", "Two", "")
	thread, card := w.card(w.call(deleteTasksName, "tsk_one", "tsk_two"))
	if _, err := w.o.st.DecideAgentAction(t.Context(), chatOwner, thread, card.ID, model.ActionRunning, nil); err != nil {
		t.Fatal(err)
	}
	w.o.recoverAgentActions(t.Context())
	a := lastAction(t, w.o, chatOwner, thread)
	if a.State != model.ActionWaiting || !w.hasTask("tsk_one") || !w.hasTask("tsk_two") {
		t.Fatalf("after a restart: %+v", a)
	}
	if done, err := w.answer(thread, card.ID, AgentDecision{}); err != nil || done.State != model.ActionDone || w.hasTask("tsk_one") || w.hasTask("tsk_two") {
		t.Fatalf("%+v, %v", done, err)
	}
	// Once done a restart leaves it alone.
	w.o.recoverAgentActions(t.Context())
	if a := lastAction(t, w.o, chatOwner, thread); a.State != model.ActionDone {
		t.Errorf("after another: %+v", a)
	}
}

func (w *deleteWorld) exec(query string, args ...any) {
	w.t.Helper()
	execDB(w.t, w.o, query, args...)
}

// execDB changes the database behind the store's back.
func execDB(t *testing.T, o *Orchestrator, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", o.st.Path()+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res, err := db.Exec(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t.Fatalf("nothing changed: %s", query)
	}
}
