package orchestrator

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// adviceWorld is a task that a thread started and that asks for a permission.
type adviceWorld struct {
	o       *Orchestrator
	fake    *resumeFakeHerdr
	project *model.Project
	thread  string
	task    string
}

func newAdviceWorld(t *testing.T, level model.Autonomy) *adviceWorld {
	t.Helper()
	w := &adviceWorld{}
	w.o, w.fake, w.project = startWork(t)
	holdFollowUpLoop(t, w.o)
	w.thread = agentThread(t, w.o, chatOwner, level, w.project.ID)
	starter := w.thread
	if level == model.AutonomyAsk {
		// At this level a start waits on a card of its own.
		starter = agentThread(t, w.o, chatOwner, model.AutonomyManage, w.project.ID)
	}
	w.fake.setPermission(permissionScreen("rm -rf build"))
	w.task = startTasks(t, w.o, chatOwner, starter, w.project.ID, "Clean")[0]
	w.asks(t)
	return w
}

// asks waits for the task's permission request and returns its id.
func (w *adviceWorld) asks(t *testing.T) string {
	t.Helper()
	until := time.Now().Add(testWaitBound(t))
	for {
		if r := w.o.taskWaitsFor(w.task).request; r != nil && taskNow(t, w.o, w.task).Status == model.TaskNeedsInput {
			return r.RequestID
		}
		if time.Now().After(until) {
			t.Fatalf("it waits for %+v", w.o.taskWaitsFor(w.task))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (w *adviceWorld) call(request string, option int, reason string) toolCall {
	return toolCall{recommendAnswerName, map[string]any{"task_id": w.task, "request_id": request, "option": option, "reason": reason}}
}

// advice is what the person reads in the thread, oldest first.
func (w *adviceWorld) advice(t *testing.T) (out []model.RequestAdvice) {
	t.Helper()
	view := settledTurns(t, w.o, chatOwner, w.thread)
	reader, _, err := w.o.ownerReader(t.Context(), chatOwner, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.o.DescribeThreadAdvice(t.Context(), chatOwner, view, reader); err != nil {
		t.Fatal(err)
	}
	for _, m := range view.Messages {
		out = append(out, m.Advice...)
	}
	return out
}

func (w *adviceWorld) recommended(t *testing.T) int {
	t.Helper()
	return len(must(w.o.st.TaskEvents(t.Context(), w.task, "dialog.recommended"))(t))
}

func TestRecommendationAnswersNothing(t *testing.T) {
	for _, level := range []model.Autonomy{model.AutonomyManage, model.AutonomyAutopilot} {
		t.Run(string(level), func(t *testing.T) {
			w := newAdviceWorld(t, level)
			o := w.o
			id := w.asks(t)
			got := actingTurn(t, o, chatOwner, w.thread,
				toolCall{"get_task", map[string]any{"task_id": w.task, "result": true}},
				w.call(id, 2, "It removes the build folder."), w.call(id, 2, "It removes the build folder."))
			var read struct {
				Request *askedPermission `json:"permission_request"`
			}
			if err := json.Unmarshal(got[0].Data, &read); err != nil || read.Request == nil || read.Request.ID != id ||
				!strings.Contains(read.Request.Asks, "rm -rf build") || len(read.Request.Options) != 3 {
				t.Fatalf("get_task: %s", got[0].text)
			}
			if got[1].failed || got[1].State != "shown" || got[2].failed {
				t.Fatalf("recommend: %+v", got)
			}
			all := w.advice(t)
			if len(all) != 1 || all[0].State != model.AdviceOpen || all[0].Request != id || all[0].Option != 2 || all[0].Label != read.Request.Options[2].Label ||
				all[0].Reason != "It removes the build folder." {
				t.Fatalf("advice %+v", all)
			}
			if n := w.fake.permissionAnswers(); len(n) != 0 || w.asks(t) != id {
				t.Fatalf("answered %v", n)
			}
			if n := w.recommended(t); n != 1 {
				t.Errorf("%d events", n)
			}
			for _, e := range must(o.st.TaskEvents(t.Context(), w.task, "dialog.recommended"))(t) {
				if strings.Contains(mustJSON(t, e.Payload), "removes the build") {
					t.Errorf("the timeline has the reason: %+v", e.Payload)
				}
			}
			// A second thought replaces it, on the same card.
			actingTurn(t, o, chatOwner, w.thread, w.call(id, 0, "On reflection it is only output."))
			if all = w.advice(t); len(all) != 1 || all[0].Option != 0 {
				t.Fatalf("advice %+v", all)
			}

			// The person answers where they always do, and it says so.
			zero := 0
			if err := o.AnswerDialog(t.Context(), w.task, DialogAnswer{DialogID: o.taskWaitsFor(w.task).request.ID, Option: &zero}); err != nil {
				t.Fatal(err)
			}
			if all = w.advice(t); len(all) != 1 || all[0].State != model.AdviceAnswered || all[0].Answer == "" || all[0].ByRule {
				t.Fatalf("answered: %+v", all)
			}
			if a := actingTurn(t, o, chatOwner, w.thread, w.call(id, 0, "Too late."))[0]; !a.failed {
				t.Fatalf("a recommendation for an answered request: %+v", a)
			}
		})
	}
}

// The same command asked again looks the same, but is another request.
func TestRecommendationIsForOneRequest(t *testing.T) {
	w := newAdviceWorld(t, model.AutonomyManage)
	o := w.o
	first := w.asks(t)
	actingTurn(t, o, chatOwner, w.thread, w.call(first, 0, "Fine this time."))
	dialog := o.taskWaitsFor(w.task).request.ID
	o.mu.Lock()
	ar := o.active[w.task]
	shown := ar.dialog
	ar.dialog = nil
	ar.askedLocked()
	ar.dialog = shown
	ar.askedLocked()
	o.mu.Unlock()
	second := w.asks(t)
	if second == first || o.taskWaitsFor(w.task).request.ID != dialog {
		t.Fatalf("requests %s and %s", first, second)
	}
	if all := w.advice(t); len(all) != 1 || all[0].State != model.AdviceClosed {
		t.Fatalf("advice %+v", all)
	}
	if a := actingTurn(t, o, chatOwner, w.thread, w.call(first, 0, "Fine."))[0]; !a.failed || !strings.Contains(a.text, "no longer open") {
		t.Fatalf("an expired request: %+v", a)
	}
	// Stopped, the request is gone too.
	actingTurn(t, o, chatOwner, w.thread, w.call(second, 0, "Fine again."))
	if _, err := o.StopTask(t.Context(), w.task); err != nil {
		t.Fatal(err)
	}
	for _, a := range w.advice(t) {
		if a.State != model.AdviceClosed {
			t.Errorf("after a stop: %+v", a)
		}
	}
}

func TestRecommendationRefusals(t *testing.T) {
	w := newAdviceWorld(t, model.AutonomyManage)
	o := w.o
	id := w.asks(t)
	for name, c := range map[string]toolCall{
		"no such option": w.call(id, 3, "x"),
		"no reason":      w.call(id, 0, "  "),
		"a long reason":  w.call(id, 0, strings.Repeat("x", maxProposalReason+1)),
		"no request":     w.call("", 0, "x"),
	} {
		if a := actingTurn(t, o, chatOwner, w.thread, c)[0]; !a.failed {
			t.Errorf("%s: %+v", name, a)
		}
	}
	other := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	if a := actingTurn(t, o, chatOwner, other, w.call(id, 0, "x"))[0]; !a.failed || !strings.Contains(a.text, "did not start that task") {
		t.Errorf("another conversation: %+v", a)
	}
	elsewhere := createTestProject(t, o, "Shop", t.TempDir())
	away := agentThread(t, o, chatOwner, model.AutonomyAutopilot, elsewhere.ID)
	if a := actingTurn(t, o, chatOwner, away, w.call(id, 0, "x"))[0]; !a.failed {
		t.Errorf("an agent of another project: %+v", a)
	}
	if len(w.advice(t)) != 0 || w.recommended(t) != 0 || len(w.fake.permissionAnswers()) != 0 {
		t.Error("a refused recommendation left something")
	}
}

// No other tool answers the request or changes what the four cards change.
func TestNoToolAnswersAPermissionRequest(t *testing.T) {
	w := newAdviceWorld(t, model.AutonomyAutopilot)
	id := w.asks(t)
	dialog := w.o.taskWaitsFor(w.task).request.ID
	for _, q := range []string{id, dialog} {
		if a := actingTurn(t, w.o, chatOwner, w.thread, toolCall{answerTaskName, map[string]any{"task_id": w.task, "question_id": q, "options": []int{0}}})[0]; !a.failed {
			t.Errorf("answer_task: %+v", a)
		}
	}
	if a := actingTurn(t, w.o, chatOwner, w.thread, replyCall(w.task, "Yes"))[0]; !a.failed {
		t.Errorf("reply_task: %+v", a)
	}
	if n := w.fake.permissionAnswers(); len(n) != 0 || w.asks(t) != id {
		t.Fatalf("answered %v", n)
	}
}
