package orchestrator

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// createOpenBakeOff writes a bake-off and its contenders in the given
// statuses, without starting anything. Their ids are <id>_0, <id>_1, ….
func createOpenBakeOff(t *testing.T, st *store.Store, id, projectID, owner string, statuses ...model.TaskStatus) model.BakeOff {
	t.Helper()
	b := model.BakeOff{ID: id, ProjectID: projectID, Title: "Fix the parser", Prompt: "Fix the parser bug", RepoPath: "/repo"}
	models := []string{"opus", "sonnet", "haiku"}
	tasks := make([]model.Task, 0, len(statuses))
	for i, status := range statuses {
		tasks = append(tasks, model.Task{
			ID: id + "_" + string(rune('0'+i)), ProjectID: projectID, Title: "Fix the parser · " + models[i],
			Prompt: b.Prompt, RepoPath: b.RepoPath, AgentKind: "claude", AgentModel: models[i],
			BakeOffID: id, CreatedByUserID: owner, Status: status,
		})
	}
	if err := st.CreateBakeOff(context.Background(), b, tasks, nil); err != nil {
		t.Fatalf("CreateBakeOff: %v", err)
	}
	return b
}

func setContender(t *testing.T, o *Orchestrator, st *store.Store, id string, status model.TaskStatus) {
	t.Helper()
	if err := st.SetTaskStatus(context.Background(), id, status, ""); err != nil {
		t.Fatalf("SetTaskStatus %s: %v", id, err)
	}
	o.publish(events.TaskUpdated, id, "", 0)
}

// afterGrace is a moment at which everything settled so far is due.
func afterGrace() time.Time { return time.Now().Add(time.Minute) }

func countTimeline(t *testing.T, st *store.Store, taskID, typ string) int {
	t.Helper()
	list, err := st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range list {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// TestBakeOffProgressStates: the state is read from the decision and the
// contenders' statuses, and a deleted contender counts as settled.
func TestBakeOffProgressStates(t *testing.T) {
	task := func(id string, s model.TaskStatus) model.Task {
		return model.Task{ID: id, AgentKind: "claude", AgentModel: "opus", AgentAccount: "acc_1", Status: s}
	}
	open := model.BakeOff{ID: "bko", TaskIDs: []string{"a", "b"}}
	kept, closed := open, open
	kept.KeptTaskID, kept.Decision = "a", &model.BakeOffDecision{}
	closed.Decision = &model.BakeOffDecision{Closed: true}
	for _, tc := range []struct {
		name    string
		b       model.BakeOff
		tasks   []model.Task
		state   model.BakeOffState
		settled int
	}{
		{"one working", open, []model.Task{task("a", model.TaskReview), task("b", model.TaskRunning)}, model.BakeOffRunning, 1},
		{"one queued", open, []model.Task{task("a", model.TaskReview), task("b", model.TaskQueued)}, model.BakeOffRunning, 1},
		{"one asks", open, []model.Task{task("a", model.TaskReview), task("b", model.TaskNeedsInput)}, model.BakeOffRunning, 1},
		{"one waits on its background work", open, []model.Task{task("a", model.TaskReview), task("b", model.TaskWaiting)}, model.BakeOffRunning, 1},
		{"both settled", open, []model.Task{task("a", model.TaskReview), task("b", model.TaskFailed)}, model.BakeOffReady, 2},
		{"one deleted", open, []model.Task{task("a", model.TaskReview)}, model.BakeOffReady, 2},
		{"kept", kept, []model.Task{task("a", model.TaskDone), task("b", model.TaskStopped)}, model.BakeOffKept, 2},
		{"closed", closed, []model.Task{task("a", model.TaskStopped), task("b", model.TaskStopped)}, model.BakeOffClosed, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := bakeOffProgress(tc.b, tc.tasks, map[string]string{"acc_1": "Work"})
			if p.State != tc.state || p.Settled != tc.settled || len(p.Contenders) != 2 {
				t.Fatalf("progress = %+v, want %s with %d settled", p, tc.state, tc.settled)
			}
			if c := p.Contenders[0]; c.Label != "claude · opus · Work" || c.Status != tc.tasks[0].Status {
				t.Fatalf("contender = %+v", c)
			}
			if len(tc.tasks) == 1 && (!p.Contenders[1].Deleted || p.Contenders[1].Status != "" || p.Contenders[1].Label == "") {
				t.Fatalf("deleted contender = %+v", p.Contenders[1])
			}
		})
	}
}

// TestBakeOffReadyAnnouncedOnce: nothing goes out while a contender works;
// once all have settled for the grace there is one notification that links
// the comparison, and a contender that works again raises no second one.
func TestBakeOffReadyAnnouncedOnce(t *testing.T) {
	srv, got := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatGeneric
		cfg.Notifications.WebhookEvents = []string{config.WebhookEventBakeOffReady}
		cfg.Notifications.PublicURL = "https://platform.example"
	})
	ctx := context.Background()
	stream, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()
	createOpenBakeOff(t, st, "bko_one", "prj_a", "", model.TaskReview, model.TaskRunning, model.TaskFailed)

	o.SyncBakeOffs(ctx, afterGrace())
	if b, _ := st.GetBakeOff(ctx, "bko_one"); b.ReadyAt != nil {
		t.Fatal("announced while a contender works")
	}
	setContender(t, o, st, "bko_one_1", model.TaskReview)
	if wait := o.SyncBakeOffs(ctx, time.Now()); wait > o.timing.bakeOffReadyGrace || wait <= 0 {
		t.Fatalf("inside the grace the loop sleeps %v", wait)
	}
	if b, _ := st.GetBakeOff(ctx, "bko_one"); b.ReadyAt != nil {
		t.Fatal("announced inside the grace")
	}
	o.SyncBakeOffs(ctx, afterGrace())

	var hook webhookCapture
	select {
	case hook = <-got:
	case <-time.After(testWaitBound(t)):
		t.Fatal("no notification")
	}
	var payload genericBakeOffPayload
	if err := json.Unmarshal(hook.body, &payload); err != nil {
		t.Fatalf("%s: %v", hook.body, err)
	}
	if payload.Event != "bake_off_ready" || payload.URL != "https://platform.example/bake-offs/bko_one" ||
		payload.BakeOff.ID != "bko_one" || payload.BakeOff.Title != "Fix the parser" || payload.BakeOff.ProjectID != "prj_a" ||
		len(payload.BakeOff.Contenders) != 3 || payload.BakeOff.Contenders[2].Status != "failed" {
		t.Fatalf("payload = %s", hook.body)
	}
	if n := countTimeline(t, st, "bko_one_0", eventBakeOffReady); n != 1 {
		t.Fatalf("timeline has %d ready rows", n)
	}
	ready := false
	for !ready {
		select {
		case ev := <-stream:
			ready = ev.Type == events.BakeOffReady && ev.BakeOffID == "bko_one" && ev.TaskID == "bko_one_0"
		case <-time.After(testWaitBound(t)):
			t.Fatal("no bake_off.ready event")
		}
	}

	// A follow-up puts a contender back to work, and it settles again.
	setContender(t, o, st, "bko_one_0", model.TaskRunning)
	if list, _ := o.ListBakeOffs(ctx, "prj_a", 0); len(list) != 1 || list[0].State != model.BakeOffRunning || list[0].Settled != 2 {
		t.Fatalf("list while it works again = %+v", list)
	}
	setContender(t, o, st, "bko_one_0", model.TaskReview)
	o.SyncBakeOffs(ctx, afterGrace())
	select {
	case again := <-got:
		t.Fatalf("a second notification: %s", again.body)
	case <-time.After(150 * time.Millisecond):
	}
	if n := countTimeline(t, st, "bko_one_0", eventBakeOffReady); n != 1 {
		t.Fatalf("timeline has %d ready rows after a follow-up", n)
	}
}

// TestBakeOffReadySkipsADecision: keeping one contender stops its rivals
// before the decision is stored, which must not read as the last of them
// settling. A decision that failed leaves the bake-off to the next pass.
func TestBakeOffReadySkipsADecision(t *testing.T) {
	o, st := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	createOpenBakeOff(t, st, "bko_keep", "", "", model.TaskReview, model.TaskStopped)
	o.mu.Lock()
	o.bakeOffDecisions = map[string]bool{"bko_keep": true}
	o.mu.Unlock()
	o.SyncBakeOffs(ctx, afterGrace())
	if b, _ := st.GetBakeOff(ctx, "bko_keep"); b.ReadyAt != nil {
		t.Fatal("announced while a human was deciding")
	}
	o.mu.Lock()
	delete(o.bakeOffDecisions, "bko_keep")
	o.mu.Unlock()
	o.SyncBakeOffs(ctx, afterGrace())
	if b, _ := st.GetBakeOff(ctx, "bko_keep"); b.ReadyAt == nil {
		t.Fatal("not announced after the decision failed")
	}
}

// TestBakeOffReadyLoopWakesOnTaskUpdates: the loop itself announces, with
// nobody calling SyncBakeOffs.
func TestBakeOffReadyLoopWakesOnTaskUpdates(t *testing.T) {
	withTimings(t, func(v *timings) { v.bakeOffReadyGrace = 200 * time.Millisecond })
	o, st := newWebhookOrchestrator(t, nil)
	stream, unsubscribe := o.Bus().Subscribe()
	defer unsubscribe()
	createOpenBakeOff(t, st, "bko_loop", "", "", model.TaskReview, model.TaskRunning)
	setContender(t, o, st, "bko_loop_1", model.TaskReview)
	deadline := time.After(o.timing.bakeOffReadyGrace + testWaitBound(t))
	for {
		select {
		case ev := <-stream:
			if ev.Type == events.BakeOffReady {
				return
			}
		case <-deadline:
			t.Fatal("the loop did not announce the bake-off")
		}
	}
}

// TestBakeOffReadyReachesWhoStartedIt: personal devices take it when the
// bake-off concerns their owner, Waiting on me lists it for the same people,
// and an open tab asks the same question.
func TestBakeOffReadyReachesWhoStartedIt(t *testing.T) {
	ps := newPushService(t, http.StatusCreated)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) { cfg.UI.Notifications = true })
	ctx := context.Background()
	ada, bob := twoPeople(t, o)
	for _, d := range []struct {
		p        Person
		endpoint string
	}{{ada, "/push/ada"}, {bob, "/push/bob"}} {
		if _, _, err := o.SubscribePush(ctx, d.p, PushSubscribeInput{
			Endpoint: ps.srv.URL + d.endpoint, Keys: newBrowserKeys(t).keys(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	createOpenBakeOff(t, st, "bko_ada", "", ada.UserID, model.TaskReview, model.TaskReview)
	o.SyncBakeOffs(ctx, afterGrace())
	if got := pushPaths(t, ps, 1); !slices.Equal(got, []string{"/push/ada"}) {
		t.Fatalf("ada's bake-off reached %v", got)
	}

	waiting := func(p Person) []string {
		w, err := o.WaitingOn(ctx, p, "")
		if err != nil {
			t.Fatal(err)
		}
		if w.Counts.BakeOffs != len(w.BakeOffs) || w.Counts.Total != len(w.Questions)+len(w.Review)+len(w.BakeOffs)+len(w.Issues) {
			t.Fatalf("counts = %+v for %d bake-offs", w.Counts, len(w.BakeOffs))
		}
		out := []string{}
		for _, b := range w.BakeOffs {
			out = append(out, b.ID+":"+b.Why)
		}
		return out
	}
	if got := waiting(ada); !slices.Equal(got, []string{"bko_ada:briefed"}) {
		t.Fatalf("ada waits on %v", got)
	}
	if got := waiting(bob); len(got) != 0 {
		t.Fatalf("bob waits on %v", got)
	}
	if got := waiting(Person{}); !slices.Equal(got, []string{"bko_ada:operator"}) {
		t.Fatalf("the operator waits on %v", got)
	}
	event := config.WebhookEventBakeOffReady
	if a := o.DesktopAlertFor(ctx, ada, "", "bko_ada_0", event); !a.Alert {
		t.Fatalf("ada's tab = %+v", a)
	}
	if a := o.DesktopAlertFor(ctx, bob, "", "bko_ada_0", event); a.Alert || a.Reason != desktopNotYours {
		t.Fatalf("bob's tab = %+v", a)
	}

	// A watcher of any contender is told as well, whichever one the event
	// names.
	if _, err := o.WatchTask(ctx, bob, "bko_ada_1", true); err != nil {
		t.Fatal(err)
	}
	if got := waiting(bob); !slices.Equal(got, []string{"bko_ada:watching"}) {
		t.Fatalf("bob, watching, waits on %v", got)
	}
	if a := o.DesktopAlertFor(ctx, bob, "", "bko_ada_0", event); !a.Alert {
		t.Fatalf("bob's tab, watching = %+v", a)
	}

	// Back at work: it waits on nobody.
	setContender(t, o, st, "bko_ada_0", model.TaskRunning)
	if got := waiting(ada); len(got) != 0 {
		t.Fatalf("ada waits on a working bake-off: %v", got)
	}
}

// TestDashboardListsOpenBakeOffs: the dashboard carries the project's
// undecided bake-offs, ready ones first, and the list keeps the decided.
func TestDashboardListsOpenBakeOffs(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	createOpenBakeOff(t, st, "bko_ready", project.ID, "", model.TaskReview, model.TaskDone)
	createOpenBakeOff(t, st, "bko_closed", project.ID, "", model.TaskStopped, model.TaskStopped)
	createOpenBakeOff(t, st, "bko_live", project.ID, "", model.TaskReview, model.TaskRunning, model.TaskQueued)
	createOpenBakeOff(t, st, "bko_other", "prj_other", "", model.TaskRunning, model.TaskRunning)
	if _, err := st.SetBakeOffDecision(ctx, "bko_closed", model.BakeOffDecision{Closed: true}, time.Now()); err != nil {
		t.Fatal(err)
	}

	d, err := o.Dashboard(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, b := range d.BakeOffs {
		got = append(got, b.ID+":"+string(b.State))
	}
	if !slices.Equal(got, []string{"bko_ready:ready", "bko_live:running"}) {
		t.Fatalf("dashboard bake-offs = %v", got)
	}
	if live := d.BakeOffs[1]; live.Settled != 1 || len(live.Contenders) != 3 || live.Contenders[1].Status != model.TaskRunning {
		t.Fatalf("live bake-off = %+v", live)
	}
	list, err := o.ListBakeOffs(ctx, project.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]model.BakeOffState{}
	for _, b := range list {
		states[b.ID] = b.State
	}
	if len(states) != 3 || states["bko_closed"] != model.BakeOffClosed || states["bko_ready"] != model.BakeOffReady {
		t.Fatalf("list = %v", states)
	}
}

// TestBakeOffReadyMessage: every chat format links the comparison, each
// bake-off has a push tag of its own, and the digest of one opens it.
func TestBakeOffReadyMessage(t *testing.T) {
	o, _ := newWebhookOrchestrator(t, func(cfg *config.Config) { cfg.Notifications.PublicURL = "https://platform.example" })
	b := model.BakeOff{ID: "bko_x", Title: "Fix the parser", RepoPath: "/repo", TaskIDs: []string{"a", "b"}}
	p := bakeOffProgress(b, []model.Task{
		{ID: "a", AgentKind: "claude", AgentModel: "opus", Status: model.TaskReview},
		{ID: "b", AgentKind: "codex", Status: model.TaskFailed},
	}, nil)
	msg := o.bakeOffReadyOutbound(b, p)
	for _, format := range config.WebhookFormatNames() {
		raw, err := json.Marshal(msg.payload(format))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "https://platform.example/bake-offs/bko_x") {
			t.Fatalf("%s payload has no link: %s", format, raw)
		}
	}
	raw, _ := json.Marshal(msg.payload(formatWebPush))
	if !strings.Contains(string(raw), `"platform-bake_off_ready-bko_x"`) || !strings.Contains(string(raw), `"/bake-offs/bko_x"`) {
		t.Fatalf("push payload = %s", raw)
	}
	if want := "All 2 contenders have settled, 1 with work to review: compare them and keep one."; bakeOffSummary(p) != want {
		t.Fatalf("summary = %q", bakeOffSummary(p))
	}
	digest := o.digestOutbound([]model.NotificationHold{{
		Event: config.WebhookEventBakeOffReady, Title: b.Title, Summary: bakeOffSummary(p), Path: "/bake-offs/bko_x",
	}})
	if digest.notice.Path != "/bake-offs/bko_x" {
		t.Fatalf("digest opens %q", digest.notice.Path)
	}
}
