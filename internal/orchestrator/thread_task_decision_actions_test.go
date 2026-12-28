package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

var everyLevel = []model.Autonomy{model.AutonomyAsk, model.AutonomyManage, model.AutonomyAutopilot}

func modeCall(task, mode string) toolCall {
	return toolCall{changeTaskPermissionName, map[string]any{"task_id": task, "mode": mode, "reason": "It has to edit files."}}
}

func liftCall(task string) toolCall {
	return toolCall{liftSpendPauseName, map[string]any{"task_id": task, "reason": "It is nearly done."}}
}

func switchCall(task, kind, account string) toolCall {
	return toolCall{switchSubscriptionName, map[string]any{"task_id": task, "kind": kind, "account": account, "reason": "There is room."}}
}

func criterionCall(task string, at int, evidence string) toolCall {
	return toolCall{confirmCriterionName, map[string]any{"task_id": task, "criterion": at, "evidence": evidence}}
}

// waitingCard proposes c and returns its card, which nothing may skip.
func waitingCard(t *testing.T, o *Orchestrator, owner, thread string, c toolCall) model.AgentAction {
	t.Helper()
	got := actingTurn(t, o, owner, thread, c)[0]
	if got.failed || got.State != model.ActionWaiting {
		t.Fatalf("%s: %+v", c.name, got)
	}
	card := lastAction(t, o, owner, thread)
	// The turn was sent the project's Work as its sources.
	if !card.Sensitive || card.Approval != model.ApprovalWorkText || card.DecidedAt != nil || card.Name != c.name {
		t.Fatalf("card %+v", card)
	}
	return card
}

// stillWaits accepts a card whose facts moved.
func stillWaits(t *testing.T, o *Orchestrator, owner, thread string, card model.AgentAction, want string) {
	t.Helper()
	if _, err := accept(t, o, owner, thread, card.ID); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), want) {
		t.Fatalf("accept: %v, want %q", err, want)
	}
	if now := lastAction(t, o, owner, thread); now.State != model.ActionWaiting || string(now.Input) != string(card.Input) {
		t.Fatalf("the card is %+v", now)
	}
}

func setProjectMode(t *testing.T, o *Orchestrator, project, mode string) {
	t.Helper()
	if _, err := o.UpdateProject(t.Context(), project, ProjectInput{PermissionMode: &mode}); err != nil {
		t.Fatal(err)
	}
}

// queuedIn stores a queued task with a permission mode.
func queuedIn(t *testing.T, o *Orchestrator, project *model.Project, id, mode string) {
	t.Helper()
	createQueuedIn(t, o, project, id)
	if _, err := o.EditTask(t.Context(), id, EditTaskInput{PermissionMode: &mode}); err != nil {
		t.Fatal(err)
	}
}

func modeNow(t *testing.T, o *Orchestrator, id string) string {
	t.Helper()
	return permissionModeOf(*taskNow(t, o, id))
}

func TestTaskPermissionAlwaysWaits(t *testing.T) {
	for _, level := range everyLevel {
		for _, free := range []bool{false, true} {
			t.Run(string(level), func(t *testing.T) {
				w := newStartWorld(t)
				o := w.o
				setProjectMode(t, o, w.project.ID, model.PermissionEdit)
				queuedIn(t, o, w.project, "tsk_a", model.PermissionReadOnly)
				start := agentThread
				if free {
					start = allowEverything
				}
				thread := start(t, o, chatOwner, level, w.project.ID)
				card := waitingCard(t, o, chatOwner, thread, modeCall("tsk_a", model.PermissionEdit))
				var asked permissionAsked
				if err := json.Unmarshal(card.Input, &asked); err != nil {
					t.Fatal(err)
				}
				if asked != (permissionAsked{"tsk_a", model.PermissionReadOnly, model.PermissionEdit, model.PermissionEdit, "It has to edit files."}) {
					t.Fatalf("asked %+v", asked)
				}
				if now := modeNow(t, o, "tsk_a"); now != model.PermissionReadOnly {
					t.Fatalf("mode %s before the person decided", now)
				}
				if _, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "accept"}, false); err == nil || modeNow(t, o, "tsk_a") != model.PermissionReadOnly {
					t.Fatalf("accepted without a session: %v", err)
				}
				for range 2 {
					if done, err := accept(t, o, chatOwner, thread, card.ID); err != nil || done.State != model.ActionDone {
						t.Fatalf("accept: %+v, %v", done, err)
					}
				}
				if now := modeNow(t, o, "tsk_a"); now != model.PermissionEdit {
					t.Fatalf("mode %s", now)
				}
				steps, events := sensitiveSteps(t, o)
				if !slices.Equal(steps, []string{"proposed", "accepted"}) || strings.Contains(mustJSON(t, events), "edit files") {
					t.Errorf("recorded %v %+v", steps, events)
				}
			})
		}
	}
}

func TestTaskPermissionLimits(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	setProjectMode(t, o, w.project.ID, model.PermissionEdit)
	queuedIn(t, o, w.project, "tsk_a", model.PermissionReadOnly)
	createQueuedIn(t, o, w.project, "tsk_runs")
	setTask(t, o, "tsk_runs", model.TaskRunning)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	got := actingTurn(t, o, chatOwner, thread,
		modeCall("tsk_a", model.PermissionFull), modeCall("tsk_a", "root"), modeCall("tsk_runs", model.PermissionReadOnly), modeCall("tsk_none", model.PermissionReadOnly),
		toolCall{editTaskName, map[string]any{"task_id": "tsk_a", "permission_mode": model.PermissionEdit}})
	for i, a := range got {
		if !a.failed {
			t.Errorf("call %d: %+v", i, a)
		}
	}
	if !strings.Contains(got[0].text, "goes beyond what the project gives") || !strings.Contains(got[2].text, "running") {
		t.Errorf("%s / %s", got[0].text, got[2].text)
	}
	if v := settledTurns(t, o, chatOwner, thread); len(actionsIn(v)) != 0 || modeNow(t, o, "tsk_a") != model.PermissionReadOnly {
		t.Fatalf("stored %+v", actionsIn(v))
	}
	if a := actingTurn(t, o, chatOwner, thread, modeCall("tsk_a", model.PermissionReadOnly))[0]; a.State != "nothing_to_do" {
		t.Errorf("the mode it has: %+v", a)
	}

	// The project allows less by the time the person accepts.
	card := waitingCard(t, o, chatOwner, thread, modeCall("tsk_a", model.PermissionEdit))
	setProjectMode(t, o, w.project.ID, model.PermissionReadOnly)
	stillWaits(t, o, chatOwner, thread, card, "beyond what the project gives")
	setProjectMode(t, o, w.project.ID, model.PermissionEdit)
	// Somebody changed the mode, or it started.
	other := model.PermissionEdit
	must(o.EditTask(t.Context(), "tsk_a", EditTaskInput{PermissionMode: &other}))(t)
	stillWaits(t, o, chatOwner, thread, card, "changed after the agent proposed")
	from, full := model.PermissionReadOnly, model.PermissionFull
	if _, err := o.EditTask(t.Context(), "tsk_a", EditTaskInput{PermissionMode: &full, modeWas: &from}); !errors.Is(err, store.ErrPermissionChanged) {
		t.Errorf("the write does not compare: %v", err)
	}
	must(o.EditTask(t.Context(), "tsk_a", EditTaskInput{PermissionMode: &from}))(t)
	setTask(t, o, "tsk_a", model.TaskRunning)
	stillWaits(t, o, chatOwner, thread, card, "running")
	setTask(t, o, "tsk_a", model.TaskQueued)

	// The same proposal is the same card, and a rejection changes nothing.
	again := modeCall("tsk_a", model.PermissionEdit)
	again.input["reason"] = "In other words."
	actingTurn(t, o, chatOwner, thread, again)
	if acts := actionsIn(settledTurns(t, o, chatOwner, thread)); len(acts) != 1 {
		t.Fatalf("%d cards", len(acts))
	}
	if done, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "reject"}, true); err != nil || done.State != model.ActionRejected {
		t.Fatalf("reject: %+v, %v", done, err)
	}
	if modeNow(t, o, "tsk_a") != model.PermissionReadOnly {
		t.Error("a rejected card changed the mode")
	}
	if steps, _ := sensitiveSteps(t, o); !slices.Equal(steps, []string{"proposed", "rejected"}) {
		t.Errorf("recorded %v", steps)
	}
}

// The role on the task's project counts, of the account as it is now.
func TestTaskDecisionsNeedTheRole(t *testing.T) {
	w := newStartWorld(t)
	o := w.o
	setProjectMode(t, o, w.project.ID, model.PermissionEdit)
	queuedIn(t, o, w.project, "tsk_a", model.PermissionReadOnly)
	_, bob := twoPeople(t, o)
	role := func(name string) {
		t.Helper()
		if _, err := o.UpdateUser(t.Context(), bob.UserID, UpdateUserInput{Role: &name}); err != nil {
			t.Fatal(err)
		}
	}
	thread := agentThread(t, o, bob.UserID, model.AutonomyAutopilot, w.project.ID)
	card := waitingCard(t, o, bob.UserID, thread, modeCall("tsk_a", model.PermissionEdit))
	role("viewer")
	if _, err := accept(t, o, bob.UserID, thread, card.ID); err == nil || modeNow(t, o, "tsk_a") != model.PermissionReadOnly {
		t.Fatalf("a viewer accepted: %v", err)
	}
	if a := actingTurn(t, o, bob.UserID, thread, modeCall("tsk_a", model.PermissionEdit))[0]; !a.failed {
		t.Fatalf("a viewer's agent: %+v", a)
	}
	role("operator")
	if done, err := accept(t, o, bob.UserID, thread, card.ID); err != nil || done.DecidedByID != bob.UserID || modeNow(t, o, "tsk_a") != model.PermissionEdit {
		t.Fatalf("accept: %+v, %v", done, err)
	}
}

// pausedAtLimit is a task that the spend limit holds, and its run.
func pausedAtLimit(t *testing.T) (*Orchestrator, *resumeFakeHerdr, *model.Project, model.Run) {
	t.Helper()
	o, fake, project := startWork(t)
	o.timing.spendInterruptEvery = 0
	limit := int64(50)
	if err := o.SetSpendPolicy(t.Context(), 1, model.SpendPolicy{TaskLimitCents: &limit}); err != nil {
		t.Fatal(err)
	}
	run := startMetered(t, o, o.st, fake, project, "tsk_metered")
	pauseAt(t, o, fake, run, 0.52)
	return o, fake, project, run
}

func pauseAt(t *testing.T, o *Orchestrator, fake *resumeFakeHerdr, run model.Run, cost float64) {
	t.Helper()
	if err := o.st.SetRunUsage(t.Context(), run.ID, model.Usage{CostUSD: cost}); err != nil {
		t.Fatal(err)
	}
	o.enforceTaskSpend(t.Context(), run.TaskID, run.ID)
	waitSpendIdle(t, o, run.TaskID)
	waitTaskStatus(t, o.st, run.TaskID, model.TaskNeedsInput)
	fake.setStatus("idle")
}

func lifted(t *testing.T, o *Orchestrator) int {
	t.Helper()
	return len(spendEvents(t, o, "tsk_metered", eventSpendTaskResumed))
}

func TestSpendPauseLiftsOnlyWhenAccepted(t *testing.T) {
	for _, level := range everyLevel {
		t.Run(string(level), func(t *testing.T) {
			o, fake, project, run := pausedAtLimit(t)
			thread := allowEverything(t, o, chatOwner, level, project.ID)
			card := waitingCard(t, o, chatOwner, thread, liftCall(run.TaskID))
			var asked liftAsked
			if err := json.Unmarshal(card.Input, &asked); err != nil || asked.Run != run.ID || asked.SpentUSD != 0.52 || asked.LimitUSD != 0.5 || asked.Message != spendGoesOn {
				t.Fatalf("asked %+v, %v", asked, err)
			}
			prompts := fake.promptCount()
			if lifted(t, o) != 0 {
				t.Fatal("lifted before the person decided")
			}
			for range 2 {
				if done, err := accept(t, o, chatOwner, thread, card.ID); err != nil || done.State != model.ActionDone {
					t.Fatalf("accept: %+v, %v", done, err)
				}
			}
			if lifted(t, o) != 1 || fake.promptCount() != prompts+1 || !strings.Contains(fake.lastPrompt(), spendGoesOn) {
				t.Fatalf("lifted %d times, told %q", lifted(t, o), fake.lastPrompt())
			}
			if id, err := madeLift(t.Context(), o, chatOwner, thread, card.ID); err != nil || id != run.TaskID {
				t.Errorf("a restart would not see it: %q, %v", id, err)
			}
			if a := actingTurn(t, o, chatOwner, thread, liftCall(run.TaskID))[0]; !a.failed || !strings.Contains(a.text, "not paused") {
				t.Errorf("without a pause: %+v", a)
			}
		})
	}
}

// The card is about one pause: a later one of the same run needs its own.
func TestSpendPauseCardIsForOnePause(t *testing.T) {
	o, fake, project, run := pausedAtLimit(t)
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, project.ID)
	card := waitingCard(t, o, chatOwner, thread, liftCall(run.TaskID))

	// Another limit is another question.
	higher := int64(51)
	if err := o.SetSpendPolicy(t.Context(), 2, model.SpendPolicy{TaskLimitCents: &higher}); err != nil {
		t.Fatal(err)
	}
	stillWaits(t, o, chatOwner, thread, card, "no longer what the card shows")
	limit := int64(50)
	if err := o.SetSpendPolicy(t.Context(), 3, model.SpendPolicy{TaskLimitCents: &limit}); err != nil {
		t.Fatal(err)
	}

	// The person lets it go on themselves, and it pauses again.
	if _, err := o.SendMessage(t.Context(), run.TaskID, "Go on", nil, nil); err != nil {
		t.Fatal(err)
	}
	if lifted(t, o) != 1 {
		t.Fatalf("lifted %d times", lifted(t, o))
	}
	stillWaits(t, o, chatOwner, thread, card, "not paused")
	holdRunning(t, o, o.st, fake, run.TaskID)
	pauseAt(t, o, fake, run, 1.10)
	stillWaits(t, o, chatOwner, thread, card, "no longer what the card shows")

	// Also when it changes between the check and the message.
	o.mu.Lock()
	ar := o.active[run.TaskID]
	var asked liftAsked
	if err := json.Unmarshal(card.Input, &asked); err != nil {
		t.Fatal(err)
	}
	stale := o.sameSpendPause(context.WithValue(t.Context(), spendPauseKey{}, spendPause{asked.Run, asked.Window}), ar)
	own := o.sameSpendPause(t.Context(), ar)
	o.mu.Unlock()
	if !errors.Is(stale, ErrConflict) || own != nil {
		t.Fatalf("under the lock: %v, a person's own reply %v", stale, own)
	}
	if lifted(t, o) != 1 {
		t.Errorf("lifted %d times", lifted(t, o))
	}
}

// None of the tools that work without this card lifts the pause.
func TestNoOtherToolLiftsASpendPause(t *testing.T) {
	o, fake, project, run := pausedAtLimit(t)
	thread := allowEverything(t, o, chatOwner, model.AutonomyAutopilot, project.ID)
	id := run.TaskID
	_, before, err := o.st.TaskSpend(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []toolCall{
		replyCall(id, "Go on"), taskCall("start_queued_task", id), taskCall(handBackName, id), taskCall("retry_task", id),
		{answerTaskName, map[string]any{"task_id": id, "question_id": "x", "options": []int{0}}},
		{resumeProjectName, map[string]any{"project_id": project.ID}},
	} {
		actingTurn(t, o, chatOwner, thread, c)
		if n := lifted(t, o); n != 0 {
			t.Fatalf("%s lifted it", c.name)
		}
	}
	// Stopped and tried again, it still has what it spent against its limit.
	actingTurn(t, o, chatOwner, thread, taskCall("stop_task", id))
	waitTaskStatus(t, o.st, id, model.TaskStopped)
	fake.setStatus("idle")
	actingTurn(t, o, chatOwner, thread, taskCall("retry_task", id))
	if _, after, err := o.st.TaskSpend(t.Context(), id); err != nil || after != before || lifted(t, o) != 0 {
		t.Fatalf("a retry gave it another limit: %v to %v, %v", before, after, err)
	}
}

// inReview is a task in review with a definition of done.
func inReview(t *testing.T, o *Orchestrator, project *model.Project, id string, criteria ...string) {
	t.Helper()
	now := time.Now().UTC()
	if err := o.st.CreateTask(t.Context(), model.Task{ID: id, ProjectID: project.ID, Title: "Export", Prompt: "Do it", RepoPath: project.Path,
		AgentKind: "claude", Status: model.TaskQueued, Rubric: criteria, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := o.st.CreateRun(t.Context(), model.Run{ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude", Status: model.RunEnded, StartedAt: now, LastActivityAt: now}); err != nil {
		t.Fatal(err)
	}
	setTask(t, o, id, model.TaskReview)
	o.timeline(t.Context(), id, "run_"+id, "task.status", map[string]any{"status": "review"})
}

func confirmed(t *testing.T, o *Orchestrator, id string) (out []model.RubricCheck) {
	t.Helper()
	for _, c := range must(o.st.ListRubricChecks(t.Context(), id))(t) {
		if c.State == model.RubricStatePass {
			out = append(out, c)
		}
	}
	return out
}

func TestCriterionNeedsThePerson(t *testing.T) {
	for _, level := range everyLevel {
		t.Run(string(level), func(t *testing.T) {
			o, _ := projectWorld(t)
			p := createTestProject(t, o, "Atlas", t.TempDir())
			inReview(t, o, p, "tsk_a", "The export has a header", "Tests pass")
			thread := allowEverything(t, o, chatOwner, level, p.ID)
			c := criterionCall("tsk_a", 1, "make test ended without a failure.")
			card := waitingCard(t, o, chatOwner, thread, c)
			if len(confirmed(t, o, "tsk_a")) != 0 {
				t.Fatal("confirmed before the person decided")
			}
			again := criterionCall("tsk_a", 1, "In other words.")
			actingTurn(t, o, chatOwner, thread, c, again)
			if acts := actionsIn(settledTurns(t, o, chatOwner, thread)); len(acts) != 1 || !strings.Contains(string(card.Input), `"text":"Tests pass"`) {
				t.Fatalf("cards %+v", acts)
			}
			for range 2 {
				if done, err := accept(t, o, chatOwner, thread, card.ID); err != nil || done.State != model.ActionDone {
					t.Fatalf("accept: %+v, %v", done, err)
				}
			}
			got := confirmed(t, o, "tsk_a")
			if len(got) != 1 || got[0].Position != 1 || !strings.HasPrefix(got[0].Note, "Evidence given by the agent ") || !strings.HasSuffix(got[0].Note, ": make test ended without a failure.") {
				t.Fatalf("confirmed %+v", got)
			}
			// The other one still blocks done.
			if _, err := o.MarkDone(t.Context(), "tsk_a"); err == nil {
				t.Error("done with an open criterion")
			}
			if a := actingTurn(t, o, chatOwner, thread, c)[0]; a.State != "nothing_to_do" {
				t.Errorf("confirmed already: %+v", a)
			}
		})
	}
}

func TestCriterionMovedOrRefused(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	inReview(t, o, p, "tsk_a", "Tests pass")
	inReview(t, o, p, "tsk_plain")
	thread := agentThread(t, o, chatOwner, model.AutonomyAutopilot, p.ID)
	for name, c := range map[string]toolCall{
		"no evidence":           criterionCall("tsk_a", 0, " "),
		"too much":              criterionCall("tsk_a", 0, strings.Repeat("x", maxEvidence+1)),
		"no such criterion":     criterionCall("tsk_a", 1, "x"),
		"no definition of done": criterionCall("tsk_plain", 0, "x"),
	} {
		if a := actingTurn(t, o, chatOwner, thread, c)[0]; !a.failed {
			t.Errorf("%s: %+v", name, a)
		}
	}
	setTask(t, o, "tsk_a", model.TaskRunning)
	if a := actingTurn(t, o, chatOwner, thread, criterionCall("tsk_a", 0, "x"))[0]; !a.failed || !strings.Contains(a.text, "running") {
		t.Errorf("a running task: %+v", a)
	}
	setTask(t, o, "tsk_a", model.TaskReview)
	card := waitingCard(t, o, chatOwner, thread, criterionCall("tsk_a", 0, "They passed."))
	var asked criterionAsked
	if err := json.Unmarshal(card.Input, &asked); err != nil {
		t.Fatal(err)
	}
	// It worked on and came back to review: that is other work.
	o.timeline(t.Context(), "tsk_a", "run_tsk_a", "task.status", map[string]any{"status": "running"})
	o.timeline(t.Context(), "tsk_a", "run_tsk_a", "task.status", map[string]any{"status": "review"})
	stillWaits(t, o, chatOwner, thread, card, "went on")
	act, err := o.st.DecideAgentAction(t.Context(), chatOwner, thread, card.ID, model.ActionRunning, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = o.st.MakeCriterionConfirmation(t.Context(), chatOwner, thread, act.ID, store.CriterionConfirmation{Task: "tsk_a", Position: 0, Text: "Tests pass", Status: asked.Status})
	if !errors.Is(err, store.ErrCriterionChanged) || len(confirmed(t, o, "tsk_a")) != 0 {
		t.Fatalf("the write: %v", err)
	}
	if now := must(o.st.GetAgentAction(t.Context(), chatOwner, thread, card.ID))(t); now.State != model.ActionRunning {
		t.Fatalf("a refused write left it %s", now.State)
	}
	o.recoverAgentActions(t.Context())
	if done, err := answerAs(t, o, chatOwner, thread, card.ID, AgentDecision{Decision: "reject"}, true); err != nil || done.State != model.ActionRejected {
		t.Fatalf("reject: %+v, %v", done, err)
	}
	if len(confirmed(t, o, "tsk_a")) != 0 {
		t.Error("a rejected card confirmed it")
	}
}

func TestSubscriptionSwitchNeedsThePerson(t *testing.T) {
	w := newLimitWorld(t)
	o := w.o
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	w.usage.set(claudeUsage("default", fullWindow(resets)), claudeUsage(w.work, sessionAt(10)))
	id, _ := w.ran("Export", "claude", "claude-opus-5-6", model.TaskReview, atLimit("You've hit your limit"))
	thread := allowEverything(t, o, chatOwner, model.AutonomyAutopilot, w.project.ID)
	if a := actingTurn(t, o, chatOwner, thread, switchCall(id, "claude", w.work))[0]; !a.failed || !strings.Contains(a.text, "no usage limit") {
		t.Fatalf("without a limit: %+v", a)
	}
	w.mark(id)
	got := actingTurn(t, o, chatOwner, thread, toolCall{getTaskChoicesName, map[string]any{"task_id": id}},
		switchCall(id, "claude", ""), switchCall(id, "nothing", ""), taskCall("retry_task", id))
	if got[0].failed || !strings.Contains(got[0].text, "Claude Code (Work)") || !strings.Contains(got[0].text, `"recommended"`) {
		t.Fatalf("choices: %+v", got[0])
	}
	if !got[1].failed || !got[2].failed {
		t.Fatalf("refusals: %+v", got[1:])
	}
	card := waitingCard(t, o, chatOwner, thread, switchCall(id, "claude", w.work))
	var asked switchAsked
	if err := json.Unmarshal(card.Input, &asked); err != nil || asked.From.Account == w.work || asked.To.Account != w.work || asked.To.Model != "claude-opus-5-6" || !strings.Contains(asked.To.Label, "Work") {
		t.Fatalf("asked %s, %v", card.Input, err)
	}
	if now := taskNow(t, o, id); now.AgentAccount == w.work {
		t.Fatal("switched before the person decided")
	}

	// The other one is used up by now.
	w.usage.set(claudeUsage("default", fullWindow(resets)), claudeUsage(w.work, fullWindow(resets)))
	expireUsageCache(o)
	stillWaits(t, o, chatOwner, thread, card, "reached its usage limit too")
	w.usage.set(claudeUsage("default", fullWindow(resets)), claudeUsage(w.work, sessionAt(40)))
	expireUsageCache(o)

	done, err := accept(t, o, chatOwner, thread, card.ID)
	if err != nil || done.State != model.ActionDone {
		t.Fatalf("accept: %+v, %v", done, err)
	}
	if now := taskNow(t, o, id); now.AgentAccount != w.work || now.AgentModel != "claude-opus-5-6" {
		t.Fatalf("it runs on %+v", now)
	}
	if made, err := madeSwitch(t.Context(), o, chatOwner, thread, card.ID); err != nil || made != id {
		t.Errorf("a restart would not see it: %q, %v", made, err)
	}
	switched := len(must(o.st.TaskEvents(t.Context(), id, "task.switched"))(t))
	if _, err := accept(t, o, chatOwner, thread, card.ID); err != nil || len(must(o.st.TaskEvents(t.Context(), id, "task.switched"))(t)) != switched || switched != 1 {
		t.Fatalf("again: %v, %d switches", err, switched)
	}
}

func TestSubscriptionSwitchMovedOrRejected(t *testing.T) {
	w := newLimitWorld(t)
	o := w.o
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	w.usage.set(claudeUsage("default", fullWindow(resets)), claudeUsage(w.work, sessionAt(10)))
	id, _ := w.ran("Export", "claude", "claude-opus-5-6", model.TaskReview, atLimit("You've hit your limit"))
	w.mark(id)
	card := waitingCard(t, o, chatOwner, w.thread, switchCall(id, "claude", w.work))
	// Another model on the task is another starting point.
	row := taskNow(t, o, id)
	row.AgentModel = "claude-sonnet-5-6"
	if err := o.st.UpdateTask(t.Context(), *row); err != nil {
		t.Fatal(err)
	}
	stillWaits(t, o, chatOwner, w.thread, card, "changed after the agent proposed")
	// Compared once more when nothing else can switch it.
	moved := conflict("moved")
	if _, err := o.SwitchTask(t.Context(), id, SwitchTaskInput{AgentKind: "claude", AgentAccount: w.work, still: func(context.Context) error { return moved }}); !errors.Is(err, moved) {
		t.Fatalf("the switch does not compare: %v", err)
	}
	if done, err := answerAs(t, o, chatOwner, w.thread, card.ID, AgentDecision{Decision: "reject"}, true); err != nil || done.State != model.ActionRejected {
		t.Fatalf("reject: %+v, %v", done, err)
	}
	if now := taskNow(t, o, id); now.AgentAccount == w.work {
		t.Error("a rejected card switched it")
	}
}

// Secrets in what an agent writes are masked before anything is stored.
func TestTaskDecisionsMaskSecrets(t *testing.T) {
	o, _ := projectWorld(t)
	p := createTestProject(t, o, "Atlas", t.TempDir())
	inReview(t, o, p, "tsk_a", "Tests pass")
	thread := agentThread(t, o, chatOwner, model.AutonomyManage, p.ID)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	card := waitingCard(t, o, chatOwner, thread, criterionCall("tsk_a", 0, "It ran with "+token))
	if strings.Contains(string(card.Input), token) {
		t.Fatalf("the card holds a token: %s", card.Input)
	}
}
