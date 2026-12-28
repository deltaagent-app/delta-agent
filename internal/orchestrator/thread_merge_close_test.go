//go:build unix

package orchestrator

import (
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// What happens between the merge of a task's request on the Git host and the
// end of the task, with nobody typing: the merge is noticed, the thread hears
// of it once, and its agent closes the task, proposes that or leaves it.

// afterMerge is a task in review with an open request, whose thread was told of
// the review. The model makes calls in every turn from then on.
type afterMerge struct {
	*closeWorld
	loop    *followLoop
	answers *[]toolAnswer
}

func newAfterMerge(t *testing.T, w *closeWorld, calls ...toolCall) *afterMerge {
	t.Helper()
	w.request(model.PullRequestOpen)
	a := &afterMerge{closeWorld: w, loop: holdFollowUpLoop(t, w.o)}
	a.answers = modelCalls(t, w.o)
	a.loop.settle(w.task, model.TaskReview)
	a.round()
	a.answers = modelCalls(t, w.o, calls...)
	return a
}

// round asks the Git host again and gives the thread its turn.
func (a *afterMerge) round() {
	a.t.Helper()
	a.o.prStatus.mu.Lock()
	clear(a.o.prStatus.entries)
	a.o.prStatus.mu.Unlock()
	a.o.followMerges(a.t.Context(), time.Now())
	a.loop.pass()
	waitTurnSlots(a.t, a.o)
}

func (a *afterMerge) merge() {
	a.t.Helper()
	a.request(model.PullRequestMerged)
	a.round()
}

// news wants this many turns about a merge.
func (a *afterMerge) news(what string, want int) {
	a.t.Helper()
	count := 0
	for _, m := range automatic(a.loop.view(a.owner, a.thread)) {
		if strings.HasSuffix(newsOf(m), " merged") {
			count++
		}
	}
	if count != want {
		a.t.Fatalf("%s: %d turns about a merge, want %d", what, count, want)
	}
}

func TestAMergeOnTheHostLetsTheAgentClose(t *testing.T) {
	w := newCloseWorld(t, "It exports")
	a := newAfterMerge(t, w, resultCall(w.task), closeCall(w.task))
	a.merge()
	a.news("merged", 1)
	if len(*a.answers) != 2 {
		t.Fatalf("answers %+v", *a.answers)
	}
	if p := w.closed((*a.answers)[1], model.ClosedRequest); p["url"] != mergeURL || p["accepted"] != nil {
		t.Errorf("done %+v", p)
	}
	for range 3 {
		a.round()
	}
	a.news("later", 1)
}

func TestAMergeWithoutThePermissionGivesACard(t *testing.T) {
	w := newCloseWorld(t)
	w.allow(false)
	a := newAfterMerge(t, w, closeCall(w.task))
	a.merge()
	a.news("merged", 1)
	card := w.waits("not allowed", (*a.answers)[0], model.ApprovalClosing)
	if act, err := decide(t, w.o, w.owner, w.thread, card.ID, "accept"); err != nil || act.State != model.ActionDone || w.now().Status != model.TaskDone {
		t.Fatalf("accepted %+v, %v", act, err)
	}
}

// Whatever the Git host says short of merged is no news and closes nothing,
// also when the agent tries.
func TestARequestThatIsNotMergedClosesNothing(t *testing.T) {
	for what, change := range map[string]func(w *closeWorld){
		"open":            func(w *closeWorld) {},
		"approved":        func(w *closeWorld) { w.host.Review, w.host.CI = model.ReviewApproved, "success" },
		"draft":           func(w *closeWorld) { w.host.Draft = true },
		"failed pipeline": func(w *closeWorld) { w.host.CI = "failure" },
		"closed":          func(w *closeWorld) { w.host.State = model.PullRequestClosed },
	} {
		t.Run(what, func(t *testing.T) {
			w := newCloseWorld(t)
			a := newAfterMerge(t, w, closeCall(w.task))
			change(w)
			a.round()
			a.news(what, 0)
			w.untouched(what)
			w.open(what, w.close(), "its commits are not merged")
		})
	}
}

// Merged is not done: what is still to be validated or answered keeps the task
// open, although its agent has the permission and judged it done.
func TestAMergedTaskWithSomethingOpenStays(t *testing.T) {
	t.Run("a rubric nobody confirmed", func(t *testing.T) {
		w := newCloseWorld(t, "It was tried on a phone")
		w.exec(`DELETE FROM rubric_check WHERE task_id = ?`, w.task)
		a := newAfterMerge(t, w, closeCall(w.task))
		a.merge()
		a.news("merged", 1)
		w.open("rubric", (*a.answers)[0], "definition of done")
	})
	t.Run("the agent sees something missing", func(t *testing.T) {
		w := newCloseWorld(t)
		a := newAfterMerge(t, w, resultCall(w.task))
		a.merge()
		a.news("merged", 1)
		w.untouched("nothing was called")
	})
	t.Run("a question", func(t *testing.T) {
		w := newCloseWorld(t)
		a := newAfterMerge(t, w, closeCall(w.task))
		setTask(t, w.o, w.task, model.TaskNeedsInput)
		w.live(func(ar *activeRun) { ar.task.Status = model.TaskNeedsInput })
		a.merge()
		w.untouched("a question")
		w.open("a question", w.close(), "waits for")
	})
}

// With "Mark tasks done after their merge" on as well, the task is closed once
// and its thread hears of the merge once.
func TestTheProjectSettingAndTheAgentCloseOnce(t *testing.T) {
	for what, calls := range map[string]bool{"the agent tries too": true, "the agent only looks": false} {
		t.Run(what, func(t *testing.T) {
			w := newCloseWorld(t)
			if _, err := w.o.UpdateProject(t.Context(), w.project.ID, ProjectInput{CloseMergedTasks: new(true), CloseMergedExisting: new(true)}); err != nil {
				t.Fatal(err)
			}
			call := resultCall(w.task)
			if calls {
				call = closeCall(w.task)
			}
			a := newAfterMerge(t, w, call)
			a.merge()
			for range 3 {
				a.round()
			}
			a.news(what, 1)
			if n := len(w.dones()); n != 1 || w.now().Status != model.TaskDone {
				t.Errorf("the task is %s with %d done events", w.now().Status, n)
			}
			if acts := actionsIn(settledTurns(t, w.o, w.owner, w.thread)); len(acts) > 1 || len(acts) == 1 && acts[0].State == model.ActionWaiting {
				t.Errorf("actions %+v", acts)
			}
		})
	}
}

// The issue has a permission of its own: without it the task closes and the
// issue is proposed.
func TestTheIssueAfterAMerge(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		w := newIssueWorld(t)
		w.allow(true)
		w.allowIssues(allowed)
		a := newAfterMerge(t, w.closeWorld, closeCall(w.task), w.call())
		a.merge()
		a.news("merged", 1)
		w.closed((*a.answers)[0], model.ClosedRequest)
		if allowed {
			w.closedIssue("allowed", (*a.answers)[1])
		} else {
			w.issueWaits("not allowed", (*a.answers)[1], model.ApprovalClosing)
		}
	}
}
