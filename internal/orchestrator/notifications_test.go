package orchestrator

import (
	"context"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// settledTask puts a task with one run into status, as a transition does:
// the status, its timeline event and, with say, a reply of the agent.
type settledTask struct {
	t     *testing.T
	o     *Orchestrator
	st    *store.Store
	id    string
	runID string
}

func newSettledTask(t *testing.T, o *Orchestrator, st *store.Store, id, projectID string) *settledTask {
	t.Helper()
	createNotifyTask(t, st, id, projectID)
	s := &settledTask{t: t, o: o, st: st, id: id, runID: "run_" + id}
	if err := st.CreateRun(context.Background(), model.Run{
		ID: s.runID, TaskID: id, AgentKind: "claude", Status: model.RunRunning, StartedAt: time.Now().UTC(), LastActivityAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	return s
}

func (s *settledTask) to(status model.TaskStatus) {
	s.t.Helper()
	ctx := context.Background()
	if err := s.st.SetTaskStatus(ctx, s.id, status, ""); err != nil {
		s.t.Fatalf("SetTaskStatus: %v", err)
	}
	s.o.timeline(ctx, s.id, s.runID, "task.status", map[string]any{"to": string(status), "run": s.runID})
}

func (s *settledTask) says(text string) {
	s.t.Helper()

	if _, err := s.st.AppendMessage(context.Background(), model.Message{
		RunID: s.runID, Role: model.RoleAssistant, Kind: model.KindText, Content: text,
		CreatedAt: time.Now().UTC(), SourceKey: s.id + ":" + text,
	}); err != nil {
		s.t.Fatalf("AppendMessage: %v", err)
	}
}

// pause is longer than reviewNoticeWait, so a status counts as having lasted.
func (s *settledTask) pause() { time.Sleep(s.o.timing.reviewNoticeWait + 50*time.Millisecond) }

func TestReviewAlertsOncePerTurnThatSaidSomething(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) { c.UI.Notifications = true })
	sub, cancel := o.bus.Subscribe()
	defer cancel()
	cues := make(chan events.Event, 32)
	go func() {
		for ev := range sub {
			if ev.Type == events.TaskAlert {
				cues <- ev
			}
		}
	}()
	s := newSettledTask(t, o, st, "tsk_turns", "")
	settle := func() {
		s.to(model.TaskReview)
		o.notifyTask(s.id, s.runID, "Turns", model.TaskReview, "")
		s.pause()
	}
	want := func(n int, when string) {
		t.Helper()
		if got := len(waitNotifications(t, fake, n)); got != n {
			t.Fatalf("%s: %d popups, want %d", when, got, n)
		}
		if got := len(cues); got != n {
			t.Fatalf("%s: %d task.alert cues, want %d", when, got, n)
		}
	}

	s.says("first answer")
	settle()
	want(1, "the first turn")

	// The terminal reads as working for a moment, and nobody said anything.
	s.to(model.TaskRunning)
	settle()
	want(1, "a settle with nothing new")

	s.to(model.TaskRunning)
	s.says("second answer")
	settle()
	want(2, "the next turn")

	// Left review at once: it waits for background work, or is done.
	s.to(model.TaskRunning)
	s.says("third answer")
	s.to(model.TaskReview)
	o.notifyTask(s.id, s.runID, "Turns", model.TaskReview, "")
	s.to(model.TaskWaiting)
	s.pause()
	want(2, "a review that did not last")

	// That answer was not announced yet, so the review that lasts does it.
	settle()
	want(3, "the review after the background work")

	o.notifyTask(s.id, s.runID, "Turns", model.TaskFailed, "boom")
	want(4, "a failure")
}

func TestServerStartedByAnotherServersTaskStaysOffTheDesktop(t *testing.T) {
	o, st, fake := newPhase3Test(t, func(c *config.Config) {
		c.UI.Notifications = true
		c.Storage.DataDir = t.TempDir()
	})
	createNotifyTask(t, st, "tsk_own", "")
	const unit = "delta-agent-task-tsk_own-run_1"

	o.muteForeignDesktop(InvokingTask{})
	if o.desktopMuted {
		t.Fatal("a server a person started is muted")
	}
	o.muteForeignDesktop(InvokingTask{ID: "tsk_own"})
	if o.desktopMuted {
		t.Fatal("a server its own task restarted is muted")
	}
	o.markScope(context.Background(), o.localHost(), "tsk_own", unit)
	o.muteForeignDesktop(InvokingTask{ID: "tsk_own", Scope: unit})
	if o.desktopMuted {
		t.Fatal("a server its own scoped task restarted is muted")
	}

	// A copy of the data directory knows the task and does not own its scope.
	if o.ownsInvokingTask(context.Background(), InvokingTask{ID: "tsk_own", Scope: "delta-agent-task-tsk_own-run_2"}) {
		t.Fatal("a scope without this server's mark counts as its own")
	}
	o.muteForeignDesktop(InvokingTask{ID: "tsk_elsewhere"})
	if !o.desktopMuted {
		t.Fatal("a server another server's task started is not muted")
	}
	o.notifyTask("tsk_own", "", "Own", model.TaskFailed, "boom")
	time.Sleep(200 * time.Millisecond)
	if calls := fake.notificationCalls(); len(calls) != 0 {
		t.Fatalf("a muted server raised %+v", calls)
	}
}

func TestNotificationTraySpansProjects(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	atlas, borealis := createProject(t, st, "Atlas"), createProject(t, st, "Borealis")

	asks := newSettledTask(t, o, st, "tsk_asks", borealis)
	asks.to(model.TaskNeedsInput)
	review := newSettledTask(t, o, st, "tsk_review", atlas)
	review.says("done")
	review.to(model.TaskReview)
	failed := newSettledTask(t, o, st, "tsk_failed", atlas)
	failed.to(model.TaskFailed)
	running := newSettledTask(t, o, st, "tsk_running", atlas)
	running.to(model.TaskRunning)
	// Failed long ago, and left at that.
	old := newSettledTask(t, o, st, "tsk_old", atlas)
	if err := st.SetTaskStatus(ctx, old.id, model.TaskFailed, "boom"); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendEvent(ctx, model.TimelineEvent{TaskID: old.id, Type: "task.status",
		Payload: map[string]any{"to": "failed"}, CreatedAt: time.Now().Add(-8 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}

	tray := func() *model.Notifications {
		t.Helper()
		n, err := o.NotificationsFor(ctx, Person{})
		if err != nil {
			t.Fatalf("NotificationsFor: %v", err)
		}
		return n
	}
	ids := func(n *model.Notifications) []string {
		var out []string
		for _, item := range n.Items {
			id := item.ID
			if item.Read {
				id += " read"
			}
			out = append(out, id)
		}
		return out
	}
	got := tray()
	if want := []string{"task:tsk_asks", "task:tsk_failed", "task:tsk_review"}; !slices.Equal(ids(got), want) || got.Unread != 3 || got.NeedsInput != 1 {
		t.Fatalf("tray = %v (%d unread, %d need input), want %v", ids(got), got.Unread, got.NeedsInput, want)
	}
	if got.Items[0].ProjectName != "Borealis" || got.Items[2].ProjectName != "Atlas" {
		t.Fatalf("projects = %+v", got.Items)
	}

	// Read it all, as shown. Entries nobody listed are passed over.
	read := []NotificationRead{{ID: "task:tsk_running", At: time.Now()}, {ID: "nonsense", At: time.Now()}}
	for _, item := range got.Items {
		read = append(read, NotificationRead{ID: item.ID, At: item.At})
	}
	got, err := o.MarkNotificationsRead(ctx, Person{}, read)
	if err != nil {
		t.Fatalf("MarkNotificationsRead: %v", err)
	}
	if got.Unread != 0 || got.NeedsInput != 1 || len(got.Items) != 3 {
		t.Fatalf("after reading = %v (%d unread)", ids(got), got.Unread)
	}
	if reads, err := st.NotificationReads(ctx, ""); err != nil || len(reads) != 3 {
		t.Fatalf("stored reads = %v, %v", reads, err)
	}

	// Settling again with nothing new leaves it read; an answer does not.
	time.Sleep(5 * time.Millisecond)
	review.to(model.TaskRunning)
	review.to(model.TaskReview)
	if got = tray(); got.Unread != 0 {
		t.Fatalf("a settle with nothing new = %v", ids(got))
	}
	review.says("done again")
	if got = tray(); got.Unread != 1 || got.Items[2].Read {
		t.Fatalf("a new answer = %v", ids(got))
	}
	// Another person has read nothing.
	if reads, err := st.NotificationReads(ctx, "usr_other"); err != nil || len(reads) != 0 {
		t.Fatalf("another person's reads = %v, %v", reads, err)
	}

	// Dealt with: the entry and, with the task, its mark go.
	asks.to(model.TaskRunning)
	if got = tray(); slices.Contains(ids(got), "task:tsk_asks read") || got.NeedsInput != 0 {
		t.Fatalf("an answered question stays: %v", ids(got))
	}
	if _, err := st.DeleteTask(ctx, "tsk_failed"); err != nil {
		t.Fatal(err)
	}
	if reads, _ := st.NotificationReads(ctx, ""); len(reads) != 2 {
		t.Fatalf("reads after the task was deleted = %v", reads)
	}
	if _, err := o.MarkNotificationsRead(ctx, Person{}, nil); err == nil {
		t.Fatal("marking nothing read was accepted")
	}
}

// A question of the sandbox is in the tray while its task works on, and after
// its agent ended the turn without an answer.
func TestNotificationTrayHoldsSandboxQuestions(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	ctx := context.Background()
	s := newSettledTask(t, o, st, "tsk_boxed", createProject(t, st, "Atlas"))
	s.to(model.TaskRunning)
	q, err := st.CreateSandboxQuestion(ctx, model.SandboxQuestion{TaskID: s.id, RunID: s.runID,
		Kind: model.SandboxQuestionHost, Host: "api.example.com", Port: 443})
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []model.TaskStatus{model.TaskRunning, model.TaskReview} {
		s.to(status)
		got, err := o.NotificationsFor(ctx, Person{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Items) != 1 || got.NeedsInput != 1 || got.Items[0].Kind != model.NotificationNeedsInput ||
			got.Items[0].Text != "New host: api.example.com:443 · May this task reach it?" || !got.Items[0].At.Equal(q.CreatedAt) {
			t.Errorf("tray of a task in %s = %+v", status, got.Items)
		}
	}
	if _, err := st.DecideSandboxQuestion(ctx, q.ID, model.SandboxQuestionAllowed, model.SandboxScopeTask, "", ""); err != nil {
		t.Fatal(err)
	}
	s.to(model.TaskRunning)
	if got, err := o.NotificationsFor(ctx, Person{}); err != nil || len(got.Items) != 0 {
		t.Errorf("tray after the answer = %+v, %v", got, err)
	}
}
