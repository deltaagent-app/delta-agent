package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// liveWebhookRun gives the task a live run, as a started agent has.
func liveWebhookRun(t *testing.T, o *Orchestrator, id string) string {
	t.Helper()
	ctx := context.Background()
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	run := model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[id] = &activeRun{task: *task, run: run}
	o.mu.Unlock()
	return run.ID
}

// permissionDialog is a Claude permission prompt for a command: a simple
// approval, so its push carries answer buttons.
func permissionDialog(command string) *model.Dialog {
	return &model.Dialog{
		ID: "bash-" + strings.ReplaceAll(command, " ", "-"), Title: "Bash command", Context: command,
		Question: "Do you want to proceed?", Layout: prompt.LayoutList,
		Options: []model.DialogOption{
			{Index: 0, Number: 1, Label: "Yes"},
			{Index: 1, Number: 2, Label: "Yes, and don't ask again"},
			{Index: 2, Number: 3, Label: "No"},
		},
	}
}

// formTab is one question tab of a two-question form.
func formTab(id, question string) *model.Dialog {
	return &model.Dialog{
		ID: id, Question: question, Layout: prompt.LayoutList,
		Steps: []model.DialogStep{{Label: "Color"}, {Label: "Extras"}},
		Options: []model.DialogOption{
			{Index: 0, Number: 1, Label: "Red"}, {Index: 1, Number: 2, Label: "Blue"},
			{Index: 2, Number: 3, Label: "Type something.", Input: true},
		},
	}
}

// A run's needs_input notifications are keyed on the dialog, not on
// the run. Each new question reaches the phone and the destination, whether
// it comes with a transition or replaces the one shown; the same question
// seen again, a second path to the same transition, and the next tab of the
// same form send nothing.
func TestNeedsInputNotifiesEachNewDialogOfARun(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	srv, hooks := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatSlack
		cfg.Notifications.WebhookEvents = []string{config.WebhookEventNeedsInput}
	})
	o.timing.notifyDialogWait = 300 * time.Millisecond
	ctx := context.Background()
	phone := newBrowserKeys(t)
	if _, _, err := o.SubscribePush(ctx, Person{}, PushSubscribeInput{
		Endpoint: ps.srv.URL + "/push/phone", Keys: phone.keys(), Origin: "https://box.example.ts.net",
	}); err != nil {
		t.Fatalf("SubscribePush: %v", err)
	}
	const id = "tsk_dialogs"
	createWebhookTask(t, st, id, model.TaskRunning)
	runID := liveWebhookRun(t, o, id)

	// expect takes one push and one destination post, both about d.
	expect := func(step string, d *model.Dialog) {
		t.Helper()
		_, body := ps.wait(t)
		var msg pushMessage
		if err := json.Unmarshal(decryptPush(t, body, phone.priv, phone.auth), &msg); err != nil {
			t.Fatalf("%s: push payload: %v", step, err)
		}
		if msg.Event != config.WebhookEventNeedsInput || msg.TaskID != id || msg.Body != dialogLine(d) {
			t.Fatalf("%s: push = %+v, want needs_input with %q", step, msg, dialogLine(d))
		}
		if want := quickAnswers(d); (want == nil) != (msg.Dialog == nil) || (want != nil && msg.Dialog.ID != d.ID) {
			t.Fatalf("%s: push answers %+v, want %+v", step, msg.Dialog, want)
		}
		if got := waitWebhook(t, hooks); !strings.Contains(string(got.body), d.Question) {
			t.Fatalf("%s: destination got %s, want the question %q", step, got.body, d.Question)
		}
	}
	// quiet waits out the dialog wait, after which a notification would
	// have gone, and fails on any.
	quiet := func(step string) {
		t.Helper()
		time.Sleep(o.timing.notifyDialogWait + 200*time.Millisecond)
		select {
		case r := <-ps.got:
			t.Fatalf("%s: unexpected push to %s", step, r.URL.Path)
		case got := <-hooks:
			t.Fatalf("%s: unexpected destination post %s", step, got.body)
		default:
		}
	}
	// block moves the task to needs_input and has its dialog read just after,
	// as the blocked event's capturePending does.
	block := func(step string, d *model.Dialog) {
		t.Helper()
		if err := o.transition(id, model.TaskNeedsInput, model.RunNeedsInput, ""); err != nil {
			t.Fatalf("%s: to needs_input: %v", step, err)
		}
		time.AfterFunc(50*time.Millisecond, func() { o.setPending(id, runID, "", d) })
	}
	toRunning := func(step string) {
		t.Helper()
		if err := o.transition(id, model.TaskRunning, model.RunRunning, ""); err != nil {
			t.Fatalf("%s: to running: %v", step, err)
		}
	}

	npmTest, gitPush, rmBuild := permissionDialog("npm test"), permissionDialog("git push"), permissionDialog("rm -rf build")

	block("first dialog", npmTest)
	expect("first dialog", npmTest)
	quiet("first dialog, read while the transition waited for it")

	// herdr reads the agent working and blocked again on the same dialog,
	// the screen is read again, and a second path reaches the transition.
	toRunning("same dialog")
	block("same dialog", npmTest)
	o.notifyWebhook(id, runID, "Hook task "+id, model.TaskNeedsInput, "")
	quiet("same dialog")

	// "Yes" from the lock screen, and the agent asks its next question at
	// once, still blocked: no transition, yet a new notification.
	la := liveAgent{taskID: id, runID: runID}
	if err := o.nextDialog(ctx, la, npmTest, "Yes", gitPush, ""); err != nil {
		t.Fatalf("nextDialog: %v", err)
	}
	expect("next dialog in place", gitPush)

	// A form's question tabs are one notification.
	color, extras := formTab("form-color", "Which color?"), formTab("form-extras", "Which extras?")
	if err := o.nextDialog(ctx, la, gitPush, "Yes", color, ""); err != nil {
		t.Fatalf("nextDialog: %v", err)
	}
	expect("form", color)
	if err := o.nextDialog(ctx, la, color, "Red", extras, ""); err != nil {
		t.Fatalf("nextDialog: %v", err)
	}
	quiet("next tab of the same form")

	// The form is answered and the agent works on; later it asks the very
	// first command again, which is a new question.
	o.settleAnswered(ctx, id, "working")
	block("same command once more", npmTest)
	expect("same command once more", npmTest)
	quiet("same command once more")

	// Answered in the terminal: herdr reads the agent working, and the old
	// dialog stays cached until the next one is read. The next block must
	// carry the new question, not the stale one.
	toRunning("answered in the terminal")
	block("answered in the terminal", rmBuild)
	expect("answered in the terminal", rmBuild)
	quiet("answered in the terminal")
}

// A task blocked with no dialog read (a hold at the spend limit, or a screen
// the parser does not know) is notified once per turn: an agent that keeps
// spending settles into the hold again after each interrupt, and the idle
// that ends each pass must not send it again. A person's reply starts a new
// turn, after which a hold is news again.
func TestNeedsInputWithoutDialogIsNotifiedOncePerTurn(t *testing.T) {
	srv, hooks := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookEvents = []string{config.WebhookEventNeedsInput}
	})
	o.timing.notifyDialogWait = 100 * time.Millisecond
	const id = "tsk_hold"
	createWebhookTask(t, st, id, model.TaskRunning)
	runID := liveWebhookRun(t, o, id)

	for pass := range 3 {
		if err := o.transition(id, model.TaskNeedsInput, model.RunNeedsInput, "paused at the task limit"); err != nil {
			t.Fatal(err)
		}
		if pass == 0 {
			waitWebhook(t, hooks)
		}
		// The interrupted agent goes idle: the cache is cleared.
		o.clearPending(id)
		if err := o.transition(id, model.TaskRunning, model.RunRunning, ""); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(o.timing.notifyDialogWait + 200*time.Millisecond)
	assertNoWebhook(t, hooks)

	// A new turn forgets it.
	o.forgetDialogNotices(id, runID, true)
	if err := o.transition(id, model.TaskNeedsInput, model.RunNeedsInput, "paused at the task limit"); err != nil {
		t.Fatal(err)
	}
	waitWebhook(t, hooks)
}
