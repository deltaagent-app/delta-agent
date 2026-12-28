package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

// twoPeople signs up an admin (ada) and an operator (bob) on o.
func twoPeople(t *testing.T, o *Orchestrator) (ada, bob Person) {
	t.Helper()
	ctx := context.Background()
	a, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: "ada-password-1"})
	if err != nil {
		t.Fatalf("CreateUser ada: %v", err)
	}
	b, err := o.CreateUser(ctx, CreateUserInput{Username: "bob", Role: userauth.RoleOperator, Password: "bob-password-1"})
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	return Person{UserID: a.ID, Admin: true}, Person{UserID: b.ID}
}

// createOwnedTask stores a task one person (or nobody) briefed, in status.
func createOwnedTask(t *testing.T, o *Orchestrator, id, owner string, status model.TaskStatus) {
	t.Helper()
	ctx := context.Background()
	if err := o.st.CreateTask(ctx, model.Task{
		ID: id, Title: "Task " + id, Prompt: "do it", RepoPath: "/repo/" + id,
		AgentKind: "claude", Status: status, CreatedByUserID: owner,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
	now := time.Now().UTC()
	if err := o.st.CreateRun(ctx, model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun %s: %v", id, err)
	}
}

// pushPaths collects n pushes and returns their paths, sorted, then checks
// that no other push follows.
func pushPaths(t *testing.T, ps *pushService, n int) []string {
	t.Helper()
	paths := make([]string, 0, n)
	for range n {
		r, _ := ps.wait(t)
		paths = append(paths, r.URL.Path)
	}
	ps.none(t)
	sort.Strings(paths)
	return paths
}

func subscribeAs(t *testing.T, o *Orchestrator, p Person, endpoint string) *PushDeviceView {
	t.Helper()
	dev, _, err := o.SubscribePush(context.Background(), p, PushSubscribeInput{
		Endpoint: endpoint, Keys: newBrowserKeys(t).keys(),
		Events: &[]string{config.WebhookEventNeedsInput, config.WebhookEventReview, config.WebhookEventFailed},
	})
	if err != nil {
		t.Fatalf("SubscribePush %s: %v", endpoint, err)
	}
	return dev
}

// TestPersonalPushReachesOnlyThePeopleATaskConcerns is the issue's "done
// when": two signed-in people each get only their own alerts, a watcher gets
// the watched task's, an unowned task reaches whoever asked for those, and
// a shared device keeps receiving everything.
func TestPersonalPushReachesOnlyThePeopleATaskConcerns(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	ada, bob := twoPeople(t, o)
	subscribeAs(t, o, ada, ps.srv.URL+"/push/ada")
	subscribeAs(t, o, bob, ps.srv.URL+"/push/bob")
	subscribeAs(t, o, Person{}, ps.srv.URL+"/push/shared")

	createOwnedTask(t, o, "tsk_ada", ada.UserID, model.TaskRunning)
	createOwnedTask(t, o, "tsk_bob", bob.UserID, model.TaskRunning)
	createOwnedTask(t, o, "tsk_cron", "", model.TaskRunning)

	o.notifyWebhook("tsk_ada", "run_tsk_ada", "Task tsk_ada", model.TaskNeedsInput, "")
	if got := pushPaths(t, ps, 2); !slices.Equal(got, []string{"/push/ada", "/push/shared"}) {
		t.Fatalf("ada's question reached %v", got)
	}
	o.notifyWebhook("tsk_bob", "run_tsk_bob", "Task tsk_bob", model.TaskReview, "")
	if got := pushPaths(t, ps, 2); !slices.Equal(got, []string{"/push/bob", "/push/shared"}) {
		t.Fatalf("bob's review reached %v", got)
	}

	// A watcher gets the watched task's alerts as its owner does.
	view, err := o.WatchTask(ctx, bob, "tsk_ada", true)
	if err != nil || !view.Watching || view.Why != whyWatching || view.Owner == nil || view.Owner.Name != "ada" {
		t.Fatalf("WatchTask = %+v, %v", view, err)
	}
	o.notifyWebhook("tsk_ada", "run_tsk_ada", "Task tsk_ada", model.TaskFailed, "boom")
	if got := pushPaths(t, ps, 3); !slices.Equal(got, []string{"/push/ada", "/push/bob", "/push/shared"}) {
		t.Fatalf("ada's failure reached %v", got)
	}

	// Nobody briefed the schedule's task: it reaches everyone by default,
	// and no longer ada once she asks for her own tasks only.
	o.notifyWebhook("tsk_cron", "run_tsk_cron", "Task tsk_cron", model.TaskReview, "")
	if got := pushPaths(t, ps, 3); !slices.Equal(got, []string{"/push/ada", "/push/bob", "/push/shared"}) {
		t.Fatalf("the unowned review reached %v", got)
	}
	if _, err := o.UpdateNotifyPrefs(ctx, ada, NotifyPrefsPatch{Tasks: strp(model.NotifyTasksMine)}); err != nil {
		t.Fatalf("UpdateNotifyPrefs: %v", err)
	}
	o.notifyWebhook("tsk_cron", "run_tsk_cron", "Task tsk_cron", model.TaskFailed, "boom")
	if got := pushPaths(t, ps, 2); !slices.Equal(got, []string{"/push/bob", "/push/shared"}) {
		t.Fatalf("the unowned failure reached %v", got)
	}

	// Push switched off, or the account disabled: nothing reaches its
	// devices.
	if _, err := o.UpdateNotifyPrefs(ctx, bob, NotifyPrefsPatch{Push: boolp(false)}); err != nil {
		t.Fatalf("UpdateNotifyPrefs: %v", err)
	}
	createOwnedTask(t, o, "tsk_bob2", bob.UserID, model.TaskRunning)
	o.notifyWebhook("tsk_bob2", "run_tsk_bob2", "Task tsk_bob2", model.TaskReview, "")
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/shared"}) {
		t.Fatalf("with bob's push off the review reached %v", got)
	}
	if _, err := o.UpdateNotifyPrefs(ctx, bob, NotifyPrefsPatch{Push: boolp(true)}); err != nil {
		t.Fatalf("UpdateNotifyPrefs: %v", err)
	}
	if _, err := o.UpdateUser(ctx, bob.UserID, UpdateUserInput{Disabled: boolp(true)}); err != nil {
		t.Fatalf("disable bob: %v", err)
	}
	o.notifyWebhook("tsk_bob2", "run_tsk_bob2", "Task tsk_bob2", model.TaskFailed, "boom")
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/shared"}) {
		t.Fatalf("with bob disabled the failure reached %v", got)
	}
}

// TestPersonalPushSubtaskBelongsToTheBriefer: a task an agent created acts
// for whoever briefed the agent's task, so its alerts reach them.
func TestPersonalPushSubtaskBelongsToTheBriefer(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	ada, bob := twoPeople(t, o)
	subscribeAs(t, o, ada, ps.srv.URL+"/push/ada")
	subscribeAs(t, o, bob, ps.srv.URL+"/push/bob")
	createOwnedTask(t, o, "tsk_parent", ada.UserID, model.TaskRunning)
	if err := o.st.CreateTask(ctx, model.Task{
		ID: "tsk_child", Title: "Child", Prompt: "part", RepoPath: "/repo/child", AgentKind: "claude",
		Status: model.TaskRunning, CreatedByTaskID: "tsk_parent",
	}); err != nil {
		t.Fatal(err)
	}
	o.notifyWebhook("tsk_child", "run_child", "Child", model.TaskReview, "")
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/ada"}) {
		t.Fatalf("the subtask's review reached %v", got)
	}
}

// TestPersonalQuietHoursHoldOnlyTheirOwnDevices: a person's own quiet hours
// hold their devices, not anyone else's, and each sees only their own held.
func TestPersonalQuietHoursHoldOnlyTheirOwnDevices(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	ada, bob := twoPeople(t, o)
	adaDev := subscribeAs(t, o, ada, ps.srv.URL+"/push/ada")
	subscribeAs(t, o, bob, ps.srv.URL+"/push/bob")
	q := quietNow()
	prefs, err := o.UpdateNotifyPrefs(ctx, ada, NotifyPrefsPatch{QuietHours: &q})
	if err != nil || prefs.QuietHours == nil || !prefs.Quiet.Active || prefs.ServerQuietHours.Enabled {
		t.Fatalf("UpdateNotifyPrefs = %+v, %v", prefs, err)
	}
	createOwnedTask(t, o, "tsk_both", bob.UserID, model.TaskRunning)
	if _, err := o.WatchTask(ctx, ada, "tsk_both", true); err != nil {
		t.Fatal(err)
	}
	o.notifyWebhook("tsk_both", "run_tsk_both", "Task tsk_both", model.TaskReview, "")
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/bob"}) {
		t.Fatalf("in ada's quiet hours the review reached %v", got)
	}
	held, err := o.HeldNotifications(ctx, ada)
	if err != nil || !held.Quiet.Active || len(held.Held) != 1 || held.Held[0].Channel != adaDev.ID ||
		held.Held[0].Owner == nil || held.Held[0].Owner.Name != "ada" {
		t.Fatalf("ada's held = %+v, %v", held, err)
	}
	if held, _ := o.HeldNotifications(ctx, bob); held.Quiet.Active || len(held.Held) != 0 {
		t.Fatalf("bob's held = %+v", held)
	}
	if _, err := o.ReleaseHeld(ctx, bob, adaDev.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob releasing ada's device = %v", err)
	}
	// End quiet hours while offline. Both automatic and manual releases
	// must leave the digest pending until outbound requests are allowed.
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{"network.offline": true})); err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateNotifyPrefs(ctx, ada, NotifyPrefsPatch{UseServerQuietHours: boolp(true)}); err != nil {
		t.Fatal(err)
	}
	o.releaseDueHolds(ctx)
	if _, err := o.ReleaseHeld(ctx, ada, ""); !errors.Is(err, ErrOffline) {
		t.Fatalf("release offline = %v", err)
	}
	if held, err := o.HeldNotifications(ctx, ada); err != nil || len(held.Held) != 1 {
		t.Fatalf("held offline = %+v, %v", held, err)
	}
	ps.none(t)
	if _, err := o.UpdateSettings(ctx, patch(t, map[string]any{"network.offline": false})); err != nil {
		t.Fatal(err)
	}
	// The background loop may win the release. Exactly one push must arrive.
	if n, err := o.ReleaseHeld(ctx, ada, ""); err != nil || (n != 0 && n != 1) {
		t.Fatalf("ada's release = %d, %v", n, err)
	}
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/ada"}) {
		t.Fatalf("ada's digest went to %v", got)
	}
}

// TestPushDeviceOwnership: a person sees their own and the shared devices,
// changes only their own, and a browser subscribed again by someone else
// moves to them.
func TestPushDeviceOwnership(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	o, _ := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	ada, bob := twoPeople(t, o)
	adaDev := subscribeAs(t, o, ada, ps.srv.URL+"/push/ada")
	shared := subscribeAs(t, o, Person{}, ps.srv.URL+"/push/shared")
	if !adaDev.Mine || adaDev.Owner == nil || adaDev.Owner.ID != ada.UserID || shared.Owner != nil {
		t.Fatalf("devices = %+v / %+v", adaDev, shared)
	}

	info, err := o.PushInfo(ctx, bob)
	if err != nil || len(info.Devices) != 1 || info.Devices[0].ID != shared.ID {
		t.Fatalf("bob sees %+v, %v", info, err)
	}
	if info, _ := o.PushInfo(ctx, ada); len(info.Devices) != 2 {
		t.Fatalf("the admin sees %+v", info.Devices)
	}
	if _, err := o.UpdatePushDevice(ctx, bob, adaDev.ID, PushDevicePatch{Label: strp("Mine now")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob renaming ada's device = %v", err)
	}
	if err := o.DeletePushDevice(ctx, bob, shared.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob removing the shared device = %v", err)
	}
	if _, err := o.TestPushDevice(ctx, bob, adaDev.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob testing ada's device = %v", err)
	}

	// Bob signs in on ada's browser and turns push on: the device is his,
	// with fresh routing.
	moved, created, err := o.SubscribePush(ctx, bob, PushSubscribeInput{Endpoint: ps.srv.URL + "/push/ada", Keys: newBrowserKeys(t).keys()})
	if err != nil || !created || moved.ID == adaDev.ID || !moved.Mine || moved.Owner.ID != bob.UserID {
		t.Fatalf("resubscribe as bob = %+v, %v, %v", moved, created, err)
	}
	if info, _ := o.PushInfo(ctx, ada); len(info.Devices) != 2 || slices.ContainsFunc(info.Devices, func(d PushDeviceView) bool { return d.ID == adaDev.ID }) {
		t.Fatalf("after the move the admin sees %+v", info.Devices)
	}

	// Deleting an account removes its devices.
	if err := o.DeleteUser(ctx, bob.UserID); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if info, _ := o.PushInfo(ctx, ada); len(info.Devices) != 1 || info.Devices[0].ID != shared.ID {
		t.Fatalf("after deleting bob the admin sees %+v", info.Devices)
	}
}

// TestWaitingOnMeIsPersonal: each person's list holds the questions and
// reviews of their own and watched tasks, the unowned ones they asked for,
// and their own issues; without an account it holds everything.
func TestWaitingOnMeIsPersonal(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	ada, bob := twoPeople(t, o)
	project := createTestProject(t, o, "Delta Agent", t.TempDir())

	createOwnedTask(t, o, "tsk_ada_q", ada.UserID, model.TaskNeedsInput)
	createOwnedTask(t, o, "tsk_ada_r", ada.UserID, model.TaskReview)
	createOwnedTask(t, o, "tsk_bob_q", bob.UserID, model.TaskNeedsInput)
	createOwnedTask(t, o, "tsk_cron_r", "", model.TaskReview)
	createOwnedTask(t, o, "tsk_ada_run", ada.UserID, model.TaskRunning)
	if _, err := o.WatchTask(ctx, bob, "tsk_ada_r", true); err != nil {
		t.Fatal(err)
	}
	adaCtx := model.WithActor(ctx, model.Actor{ID: ada.UserID, Name: "ada"})
	bobCtx := model.WithActor(ctx, model.Actor{ID: bob.UserID, Name: "bob"})
	mine, err := o.CreateIssue(adaCtx, project.ID, IssueInput{Title: strp("Ada's issue"), Assignee: strp("me"), Status: issueStatusp(model.IssueTodo)})
	if err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	if mine.Assignee != ada.UserID || mine.AssigneeUser == nil || mine.AssigneeUser.Name != "ada" {
		t.Fatalf("assigned \"me\" as ada stored %q (%+v)", mine.Assignee, mine.AssigneeUser)
	}
	if _, err := o.CreateIssue(bobCtx, project.ID, IssueInput{Title: strp("Bob's issue"), Assignee: strp("me"), Status: issueStatusp(model.IssueTodo)}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateIssue(ctx, project.ID, IssueInput{Title: strp("Operator's issue"), Assignee: strp("me"), Status: issueStatusp(model.IssueTodo)}); err != nil {
		t.Fatal(err)
	}

	ids := func(list []WaitingTask) []string {
		out := make([]string, 0, len(list))
		for _, w := range list {
			out = append(out, w.TaskID+":"+w.Why)
		}
		sort.Strings(out)
		return out
	}
	w, err := o.WaitingOn(ctx, ada, "")
	if err != nil {
		t.Fatalf("WaitingOn ada: %v", err)
	}
	if !w.Personal || !slices.Equal(ids(w.Questions), []string{"tsk_ada_q:briefed"}) ||
		!slices.Equal(ids(w.Review), []string{"tsk_ada_r:briefed", "tsk_cron_r:unowned"}) ||
		len(w.Issues) != 1 || w.Issues[0].Title != "Ada's issue" || w.Counts.Total != 4 {
		t.Fatalf("ada waits on %+v", w)
	}
	w, err = o.WaitingOn(ctx, bob, "")
	if err != nil {
		t.Fatalf("WaitingOn bob: %v", err)
	}
	if !slices.Equal(ids(w.Questions), []string{"tsk_bob_q:briefed"}) ||
		!slices.Equal(ids(w.Review), []string{"tsk_ada_r:watching", "tsk_cron_r:unowned"}) ||
		len(w.Issues) != 1 || w.Issues[0].Title != "Bob's issue" {
		t.Fatalf("bob waits on %+v", w)
	}
	// Mine only: the unowned review leaves bob's list.
	if _, err := o.UpdateNotifyPrefs(ctx, bob, NotifyPrefsPatch{Tasks: strp(model.NotifyTasksMine)}); err != nil {
		t.Fatal(err)
	}
	if w, _ := o.WaitingOn(ctx, bob, ""); !slices.Equal(ids(w.Review), []string{"tsk_ada_r:watching"}) {
		t.Fatalf("bob (mine only) waits on %+v", w.Review)
	}
	// The operator token sees every question and review, and the issues
	// assigned to "me".
	w, err = o.WaitingOn(ctx, Person{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if w.Personal || len(w.Questions) != 2 || len(w.Review) != 2 || len(w.Issues) != 1 || w.Issues[0].Title != "Operator's issue" {
		t.Fatalf("the operator waits on %+v", w)
	}

	// A filter on "me" is each person's own.
	list, err := o.ListIssues(bobCtx, issueFilterAssignee(project.ID, "me"))
	if err != nil || len(list.Issues) != 1 || list.Issues[0].Title != "Bob's issue" {
		t.Fatalf("bob's \"me\" filter = %+v, %v", list, err)
	}
}

// TestIssueAssigneeNamesAnAccount: an issue takes a user as its assignee,
// but not an unknown or disabled one.
func TestIssueAssigneeNamesAnAccount(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	_, bob := twoPeople(t, o)
	project := createTestProject(t, o, "Delta Agent", t.TempDir())
	iss, err := o.CreateIssue(ctx, project.ID, IssueInput{Title: strp("For bob"), Assignee: strp(bob.UserID)})
	if err != nil || iss.Assignee != bob.UserID || iss.AssigneeUser == nil || iss.AssigneeUser.Name != "bob" || iss.AssigneeProfile != nil {
		t.Fatalf("CreateIssue = %+v, %v", iss, err)
	}
	if _, err := o.CreateIssue(ctx, project.ID, IssueInput{Title: strp("Nobody"), Assignee: strp("usr_missing")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown user = %v", err)
	}
	if _, err := o.UpdateUser(ctx, bob.UserID, UpdateUserInput{Disabled: boolp(true)}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateIssue(ctx, project.ID, IssueInput{Title: strp("Off"), Assignee: strp(bob.UserID)}); err == nil ||
		!strings.Contains(err.Error(), "disabled") {
		t.Fatalf("a disabled user = %v", err)
	}
}

// TestDesktopAlertForPerson: a signed-in person's tab alerts only about a
// task that concerns them, for the events they keep, outside their quiet
// hours.
func TestDesktopAlertForPerson(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, func(cfg *config.Config) { cfg.UI.Notifications = true })
	ctx := context.Background()
	ada, bob := twoPeople(t, o)
	createOwnedTask(t, o, "tsk_ada", ada.UserID, model.TaskNeedsInput)

	if a := o.DesktopAlertFor(ctx, ada, "", "tsk_ada", config.WebhookEventNeedsInput); !a.Alert {
		t.Fatalf("ada's own question = %+v", a)
	}
	if a := o.DesktopAlertFor(ctx, bob, "", "tsk_ada", config.WebhookEventNeedsInput); a.Alert || a.Reason != desktopNotYours {
		t.Fatalf("bob on ada's question = %+v", a)
	}
	if a := o.DesktopAlertFor(ctx, Person{}, "", "tsk_ada", config.WebhookEventNeedsInput); !a.Alert {
		t.Fatalf("the operator's tab = %+v", a)
	}
	if _, err := o.UpdateNotifyPrefs(ctx, ada, NotifyPrefsPatch{Events: &[]string{config.WebhookEventReview}}); err != nil {
		t.Fatal(err)
	}
	if a := o.DesktopAlertFor(ctx, ada, "", "tsk_ada", config.WebhookEventNeedsInput); a.Alert || a.Reason != desktopMuted {
		t.Fatalf("ada without question alerts = %+v", a)
	}
	q := quietNow()
	if _, err := o.UpdateNotifyPrefs(ctx, ada, NotifyPrefsPatch{QuietHours: &q}); err != nil {
		t.Fatal(err)
	}
	if a := o.DesktopAlertFor(ctx, ada, "", "tsk_ada", config.WebhookEventReview); a.Alert || a.Reason != desktopQuiet || a.QuietUntil == nil {
		t.Fatalf("ada in her quiet hours = %+v", a)
	}
	if _, err := o.UpdateNotifyPrefs(ctx, ada, NotifyPrefsPatch{Events: &[]string{"pause"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a tab event it cannot alert = %v", err)
	}
	if _, err := o.UpdateNotifyPrefs(ctx, ada, NotifyPrefsPatch{Tasks: strp("everything")}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown tasks choice = %v", err)
	}
	if _, err := o.NotifyPrefs(ctx, Person{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the operator's preferences = %v", err)
	}
	if _, err := o.WatchTask(ctx, Person{}, "tsk_ada", true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the operator watching = %v", err)
	}
}

func issueFilterAssignee(projectID, assignee string) store.IssueFilter {
	return store.IssueFilter{ProjectID: projectID, Assignees: []string{assignee}}
}
