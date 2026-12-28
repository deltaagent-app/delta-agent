package orchestrator

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

func TestDesktopAlertRouting(t *testing.T) {
	now := time.Now()
	base := config.Defaults()
	base.UI.Notifications = true
	quiet := quietNow()

	cases := []struct {
		name         string
		mutate       func(*config.Config)
		project      string
		instanceWide bool
		alert        bool
		reason       string
	}{
		{name: "every project", project: "prj_a", alert: true},
		{name: "unfiled", project: "", alert: true},
		{name: "server alerts off", mutate: func(c *config.Config) { c.UI.Notifications = false }, project: "prj_a", reason: desktopOff},
		{name: "quiet hours", mutate: func(c *config.Config) { c.Notifications.QuietHours = quiet }, project: "prj_a", reason: desktopQuiet},
		{name: "quiet hours ignored", mutate: func(c *config.Config) {
			c.Notifications.QuietHours = quiet
			c.Notifications.Desktop.IgnoreQuietHours = true
		}, project: "prj_a", alert: true},
		{name: "listed project", mutate: func(c *config.Config) { c.Notifications.Desktop.Projects = []string{"prj_a"} }, project: "prj_a", alert: true},
		{name: "other project", mutate: func(c *config.Config) { c.Notifications.Desktop.Projects = []string{"prj_a"} }, project: "prj_b", reason: desktopProject},
		{name: "unfiled under a filter", mutate: func(c *config.Config) { c.Notifications.Desktop.Projects = []string{"prj_a"} }, project: "", reason: desktopProject},
		{name: "instance-wide under a filter", mutate: func(c *config.Config) { c.Notifications.Desktop.Projects = []string{"prj_a"} }, instanceWide: true, alert: true},
		{name: "filter before quiet hours", mutate: func(c *config.Config) {
			c.Notifications.QuietHours = quiet
			c.Notifications.Desktop.Projects = []string{"prj_a"}
		}, project: "prj_b", reason: desktopProject},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base.Clone()
			if tc.mutate != nil {
				tc.mutate(&cfg)
			}
			got := desktopAlertAt(&cfg, tc.project, tc.instanceWide, now)
			if got.Alert != tc.alert || got.Reason != tc.reason {
				t.Fatalf("desktopAlertAt = %+v, want alert %t reason %q", got, tc.alert, tc.reason)
			}
			if (got.QuietUntil != nil) != (tc.reason == desktopQuiet) {
				t.Fatalf("quiet_until = %v for reason %q", got.QuietUntil, tc.reason)
			}
			if got.QuietUntil != nil && !got.QuietUntil.After(now) {
				t.Fatalf("quiet_until %v is not after now", got.QuietUntil)
			}
		})
	}
}

// waitNotifications waits for want herdr popups, then a little longer so a
// popup raised by mistake has the time to arrive too.
func waitNotifications(t *testing.T, fake *resumeFakeHerdr, want int) []notificationCall {
	t.Helper()
	pollUntil(t, func() bool { return len(fake.notificationCalls()) >= want })
	time.Sleep(100 * time.Millisecond)
	return fake.notificationCalls()
}

func TestQuietHoursSilenceHerdrNeedsInput(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.UI.Notifications = true
		c.Notifications.QuietHours = quietNow()
	})
	fake.setStatus("blocked")
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_night", Title: "Asked at night", Prompt: "do it",
		RepoPath: t.TempDir(), AgentKind: "claude", Status: model.TaskQueued,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(ctx, "tsk_night"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	waitTaskStatus(t, st, "tsk_night", model.TaskNeedsInput)

	// The desktop set to alert during quiet hours raises the next question.
	o.setConfigForTest(func(c *config.Config) { c.Notifications.Desktop.IgnoreQuietHours = true })
	next := permissionDialog("npm test")
	o.setPending("tsk_night", "", "", next)
	calls := waitNotifications(t, fake, 1)
	if len(calls) != 1 || calls[0].Title != "Asked at night" || calls[0].Body != dialogLine(next) {
		t.Fatalf("notifications = %+v, want only the next question, sent with ignore_quiet_hours", calls)
	}
}

func TestDesktopProjectFilterSilencesHerdr(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) { c.UI.Notifications = true })
	wanted := createProject(t, st, "Wanted")
	other := createProject(t, st, "Other")
	createNotifyTask(t, st, "tsk_other", other)
	createNotifyTask(t, st, "tsk_unfiled", "")
	createNotifyTask(t, st, "tsk_wanted", wanted)
	o.setConfigForTest(func(c *config.Config) { c.Notifications.Desktop.Projects = []string{wanted} })

	o.notifyTask("tsk_other", "", "Other project", model.TaskFailed, "boom")
	o.notifyTask("tsk_unfiled", "", "Unfiled", model.TaskNeedsInput, "")
	o.notifyTask("tsk_wanted", "", "Wanted project", model.TaskNeedsInput, "")
	calls := waitNotifications(t, fake, 1)
	if len(calls) != 1 || calls[0].Title != "Wanted project" {
		t.Fatalf("notifications = %+v, want only the listed project's", calls)
	}

	// A spend alert about every project passes the filter; one about
	// another project does not.
	o.notifySpend(spendAlert{Scope: spendScopeProject, Period: "daily", Level: spendLevelWarning, ProjectID: other, SpentUSD: 8, LimitUSD: 10})
	o.notifySpend(spendAlert{Scope: spendScopePlatform, Period: "daily", Level: spendLevelWarning, SpentUSD: 8, LimitUSD: 10})
	if calls = waitNotifications(t, fake, 2); len(calls) != 2 {
		t.Fatalf("notifications = %+v, want the instance-wide spend alert as the second", calls)
	}
}

func TestDesktopAlertForTab(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) { c.UI.Notifications = true })
	project := createProject(t, st, "Tab")
	if a := o.DesktopAlert(project); !a.Alert {
		t.Fatalf("default = %+v, want an alert", a)
	}
	o.setConfigForTest(func(c *config.Config) { c.Notifications.QuietHours = quietNow() })
	if a := o.DesktopAlert(project); a.Alert || a.Reason != desktopQuiet || a.QuietUntil == nil {
		t.Fatalf("quiet = %+v, want silenced until the end of quiet hours", a)
	}
	o.setConfigForTest(func(c *config.Config) {
		c.Notifications.Desktop = config.DesktopRouting{Projects: []string{project}, IgnoreQuietHours: true}
	})
	if a := o.DesktopAlert(" " + project + " "); !a.Alert {
		t.Fatalf("listed project, quiet ignored = %+v, want an alert", a)
	}
	if a := o.DesktopAlert(""); a.Alert || a.Reason != desktopProject {
		t.Fatalf("unfiled under a filter = %+v", a)
	}
}

// The desktop follows the per-question rule of push devices and
// destinations. Each new question of a run raises herdr's popup,
// with the question in it, and the task.question cue an open tab raises its
// alert on, whether it comes with a transition or replaces the one shown. The
// same question seen again, a second path to the same transition and the
// next tab of the same form raise neither, and a hold with no dialog raises
// them once per turn.
func TestDesktopAlertsEachNewDialogOfARun(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) { c.UI.Notifications = true })
	o.timing.notifyDialogWait = 300 * time.Millisecond
	ctx := context.Background()
	const id = "tsk_desk"
	createNotifyTask(t, st, id, "")
	runID := liveWebhookRun(t, o, id)

	// Count the tab's cues as they come: the bus drops what a full
	// subscriber does not read.
	frames, unsubscribe := o.bus.Subscribe()
	t.Cleanup(unsubscribe)
	var cues atomic.Int64
	go func() {
		for ev := range frames {
			if ev.Type == events.TaskQuestion && ev.TaskID == id && ev.RunID == runID {
				cues.Add(1)
			}
		}
	}()

	var alerted int
	// expect takes one popup saying body and one cue.
	expect := func(step, body string) {
		t.Helper()
		alerted++
		pollUntil(t, func() bool { return len(fake.notificationCalls()) >= alerted && cues.Load() >= int64(alerted) })
		time.Sleep(100 * time.Millisecond)
		calls := fake.notificationCalls()
		if len(calls) != alerted || cues.Load() != int64(alerted) {
			t.Fatalf("%s: %d popups and %d cues, want %d of each", step, len(calls), cues.Load(), alerted)
		}
		got := calls[len(calls)-1]
		if got.Title != "Task "+id || got.Body != body || got.Sound != herdr.NotificationSoundRequest {
			t.Fatalf("%s: popup %+v, want %q", step, got, body)
		}
	}
	// quiet waits out the dialog wait, after which an alert would have gone,
	// and fails on any.
	quiet := func(step string) {
		t.Helper()
		time.Sleep(o.timing.notifyDialogWait + 200*time.Millisecond)
		if n, c := len(fake.notificationCalls()), cues.Load(); n != alerted || c != int64(alerted) {
			t.Fatalf("%s: %d popups and %d cues, want %d of each", step, n, c, alerted)
		}
	}
	// block moves the task to needs_input and has its dialog read just after,
	// as the blocked event's capturePending does.
	block := func(step, reason string, d *model.Dialog) {
		t.Helper()
		if err := o.transition(id, model.TaskNeedsInput, model.RunNeedsInput, reason); err != nil {
			t.Fatalf("%s: to needs_input: %v", step, err)
		}
		if d != nil {
			time.AfterFunc(50*time.Millisecond, func() { o.setPending(id, runID, "", d) })
		}
	}
	toRunning := func(step string) {
		t.Helper()
		if err := o.transition(id, model.TaskRunning, model.RunRunning, ""); err != nil {
			t.Fatalf("%s: to running: %v", step, err)
		}
	}

	npmTest, gitPush, rmBuild := permissionDialog("npm test"), permissionDialog("git push"), permissionDialog("rm -rf build")

	block("first dialog", "", npmTest)
	expect("first dialog", dialogLine(npmTest))
	quiet("first dialog, read while the transition waited for it")

	// herdr reads the agent working and blocked again on the same dialog,
	// and a second path reaches the transition.
	toRunning("same dialog")
	block("same dialog", "", npmTest)
	o.notifyTask(id, runID, "Task "+id, model.TaskNeedsInput, "")
	quiet("same dialog")

	// Answered, and the agent asks its next question at once, still blocked:
	// no transition, yet a new alert.
	la := liveAgent{taskID: id, runID: runID}
	if err := o.nextDialog(ctx, la, npmTest, "Yes", gitPush, ""); err != nil {
		t.Fatalf("nextDialog: %v", err)
	}
	expect("next dialog in place", dialogLine(gitPush))

	// A form's question tabs are one alert.
	color, extras := formTab("form-color", "Which color?"), formTab("form-extras", "Which extras?")
	if err := o.nextDialog(ctx, la, gitPush, "Yes", color, ""); err != nil {
		t.Fatalf("nextDialog: %v", err)
	}
	expect("form", dialogLine(color))
	if err := o.nextDialog(ctx, la, color, "Red", extras, ""); err != nil {
		t.Fatalf("nextDialog: %v", err)
	}
	quiet("next tab of the same form")

	// The form is answered and the agent works on; later it asks the very
	// first command again, which is a new question.
	o.settleAnswered(ctx, id, "working")
	block("same command once more", "", npmTest)
	expect("same command once more", dialogLine(npmTest))
	quiet("same command once more")

	// Answered in the terminal: the old dialog stays cached until the next
	// one is read, and the next block alerts with the new question.
	toRunning("answered in the terminal")
	block("answered in the terminal", "", rmBuild)
	expect("answered in the terminal", dialogLine(rmBuild))

	// Held at the spend limit with no dialog: the reason, once per turn,
	// however often the agent is interrupted into the hold again.
	const hold = "paused at the task limit"
	for pass := range 3 {
		o.clearPending(id)
		toRunning("hold")
		block("hold", hold, nil)
		if pass == 0 {
			expect("hold", hold)
		}
	}
	quiet("hold again in the same turn")
}
