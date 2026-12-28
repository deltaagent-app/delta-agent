package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/store"
)

// Screens of an OpenCode 2 TUI opening a session, cut down from the
// internal/prompt opencode_startup_* and opencode_location_* captures.
const (
	ocEdge    = "  ╹▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀▀"
	ocStatus  = "  ~/repo:main  shift+tab agents  ctrl+p commands"
	ocLoading = "  ┃\n  ┃\n" + ocEdge + "\n" + ocStatus
	ocReady   = "  ┃\n  ┃  Build · Step 5 OpenCode Go\n" + ocEdge + "\n" + ocStatus
	ocLost    = "  ┃\n  ┃  △ Session location unavailable\n  ┃\n  ┃  /work/worktrees/tsk_example\n  ┃\n" +
		"  ┃  Choose another directory to continue this session.\n  ┃\n  ┃   Choose directory      enter confirm\n  ┃"
	ocPickerCurrent = "      Worktrees      esc\n      Search\n      Current\n    ● /work/worktrees/tsk_example\n" +
		"      Other\n      /work/repo\n      move ctrl+m  new ctrl+a  delete ctrl+d  refresh ctrl+r\n" + ocLost
	ocPickerOther = "      Worktrees      esc\n      Search\n      Other\n      /work/repo\n" +
		"      move ctrl+m  new ctrl+a  delete ctrl+d  refresh ctrl+r\n" + ocLost
)

// fakeOpenCode is what resumeFakeHerdr's agent shows while OpenCode opens its
// session: the box without its agent row for a few reads, then the composer
// or the location screen. Enter on the location screen opens the picker, Esc
// closes it, and Enter on its entry moves the session. It is only touched
// under the fake's mutex.
type fakeOpenCode struct {
	state prompt.OpenCodeStartup
	// loading is how many more reads show the box without its agent row
	// before the screen turns to next; a negative count never turns.
	loading int
	next    prompt.OpenCodeStartup
	// current makes the picker list the session's directory under Current.
	current bool
	// lostAgain is how many moves meet the location screen again, as a sync
	// that waits out the server's plugins once more does.
	lostAgain int
	// moves counts Enters on the session's own directory, elsewhere the
	// Enters on another entry, which would move the session out of its
	// worktree; escapes counts Esc on the picker.
	moves, elsewhere, escapes int
	reads                     int
	// promptedOn is the screen each agent.prompt landed on.
	promptedOn []prompt.OpenCodeStartup
}

func (oc *fakeOpenCode) read() string {
	oc.reads++
	if oc.state == prompt.OpenCodeLoading && oc.loading >= 0 {
		if oc.loading == 0 {
			oc.state = oc.next
		} else {
			oc.loading--
		}
	}
	switch oc.state {
	case prompt.OpenCodeReady:
		return ocReady
	case prompt.OpenCodeLocationLost:
		return ocLost
	case prompt.OpenCodePickerCurrent:
		return ocPickerCurrent
	case prompt.OpenCodePicker:
		return ocPickerOther
	}
	return ocLoading
}

func (oc *fakeOpenCode) press(keys []string) {
	for _, key := range keys {
		switch {
		case oc.state == prompt.OpenCodeLocationLost && key == "enter":
			oc.state = prompt.OpenCodePicker
			if oc.current {
				oc.state = prompt.OpenCodePickerCurrent
			}
		case oc.state == prompt.OpenCodePickerCurrent && key == "enter":
			oc.moves++
			oc.state, oc.loading, oc.next = prompt.OpenCodeLoading, 1, prompt.OpenCodeReady
			if oc.lostAgain > 0 {
				oc.lostAgain--
				oc.next = prompt.OpenCodeLocationLost
			}
		case oc.state == prompt.OpenCodePicker && key == "enter":
			oc.elsewhere++
			oc.state = prompt.OpenCodeReady
		case (oc.state == prompt.OpenCodePicker || oc.state == prompt.OpenCodePickerCurrent) && key == "esc":
			oc.escapes++
			oc.state = prompt.OpenCodeLocationLost
		}
	}
}

func (f *resumeFakeHerdr) openCode() fakeOpenCode {
	f.mu.Lock()
	defer f.mu.Unlock()
	oc := *f.oc
	oc.promptedOn = slices.Clone(oc.promptedOn)
	return oc
}

// newOpenCodeStartTest is newResumeTest with an OpenCode agent showing oc and
// short waits. `opencode api` is stubbed with the fake that answers
// session.create.
func newOpenCodeStartTest(t *testing.T, oc *fakeOpenCode) (*Orchestrator, *store.Store, *resumeFakeHerdr) {
	t.Helper()
	o, st, fake := newResumeTest(t, false)
	o.opencodeAPI = (&fakeOpenCodeAPI{}).run
	fake.mu.Lock()
	fake.oc = oc
	fake.mu.Unlock()
	setVar(t, &opencodeComposerTimeout, 20*time.Second)
	setVar(t, &opencodePickerTimeout, time.Millisecond)
	setVar(t, &opencodeKeyGap, 2*time.Second)
	setVar(t, &opencodeLocationAttempts, 2)
	return o, st, fake
}

func setVar[T any](t *testing.T, v *T, value T) {
	t.Helper()
	old := *v
	*v = value
	t.Cleanup(func() { *v = old })
}

func createOpenCodeTask(t *testing.T, st *store.Store, id string) {
	t.Helper()
	err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: "test " + id, Prompt: "do the thing",
		RepoPath: t.TempDir(), AgentKind: "opencode", Status: model.TaskQueued,
	})
	if err != nil {
		t.Fatalf("CreateTask(%s): %v", id, err)
	}
}

func startOpenCodeTask(t *testing.T, o *Orchestrator, st *store.Store, id string) *model.TaskView {
	t.Helper()
	createOpenCodeTask(t, st, id)
	view, err := o.StartTask(context.Background(), id)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	return view
}

// herdr reports OpenCode idle while the TUI still draws its box without the
// agent row; the brief goes in only once the composer shows.
func TestOpenCodeBriefWaitsForComposer(t *testing.T) {
	o, st, fake := newOpenCodeStartTest(t, &fakeOpenCode{loading: 3, next: prompt.OpenCodeReady})
	const id = "tsk_opencode_composer"

	startOpenCodeTask(t, o, st, id)

	oc := fake.openCode()
	if !slices.Equal(oc.promptedOn, []prompt.OpenCodeStartup{prompt.OpenCodeReady}) {
		t.Fatalf("brief typed on %v, want once on the composer", oc.promptedOn)
	}
	if keys := fake.sentKeys(); len(keys) != 0 {
		t.Fatalf("keys sent = %v, want none on a plain start", keys)
	}
	for _, typ := range []string{"agent.recovering", "agent.ready_unconfirmed", "run.failed"} {
		if timelineHas(t, o, id, typ) {
			t.Fatalf("timeline has %s on a plain start", typ)
		}
	}
}

// The location screen is recovered with Enter (open the picker) and Enter on
// the session's own directory, again when the move meets the screen once more,
// and the brief goes into the composer that follows.
func TestOpenCodeLocationScreenIsRecovered(t *testing.T) {
	o, st, fake := newOpenCodeStartTest(t, &fakeOpenCode{
		loading: 1, next: prompt.OpenCodeLocationLost, current: true, lostAgain: 1,
	})
	const id = "tsk_opencode_location"

	view := startOpenCodeTask(t, o, st, id)
	if view.Status == model.TaskFailed {
		t.Fatalf("start failed: %s", view.Error)
	}

	oc := fake.openCode()
	if oc.moves != 2 || oc.elsewhere != 0 || oc.escapes != 0 {
		t.Fatalf("moves %d, elsewhere %d, escapes %d; want 2 moves onto the session's own directory",
			oc.moves, oc.elsewhere, oc.escapes)
	}
	if !slices.Equal(oc.promptedOn, []prompt.OpenCodeStartup{prompt.OpenCodeReady}) {
		t.Fatalf("brief typed on %v, want once on the composer", oc.promptedOn)
	}
	if got := fake.sentKeys(); len(got) != 4 || !slices.EqualFunc(got, [][]string{{"enter"}, {"enter"}, {"enter"}, {"enter"}}, slices.Equal) {
		t.Fatalf("keys = %v, want Enter, Enter twice", got)
	}
	events, err := st.ListEvents(context.Background(), id, 0)
	if err != nil {
		t.Fatalf("ListEvents: %v", err)
	}
	attempts := 0
	for _, ev := range events {
		if ev.Type == "agent.recovering" {
			attempts++
		}
	}
	if attempts != 2 {
		t.Fatalf("agent.recovering events = %d, want one per recovery", attempts)
	}
}

// A picker that does not offer the session's directory is closed with Esc,
// never confirmed, and the start fails once the attempts are used up.
func TestOpenCodeLocationWithoutCurrentEntryFailsStart(t *testing.T) {
	o, st, fake := newOpenCodeStartTest(t, &fakeOpenCode{loading: 1, next: prompt.OpenCodeLocationLost})
	const id = "tsk_opencode_lost"

	view := startOpenCodeTask(t, o, st, id)

	if view.Status != model.TaskFailed || !strings.HasPrefix(view.Error, "agent_location_unavailable") {
		t.Fatalf("task = %s %q, want failed with agent_location_unavailable", view.Status, view.Error)
	}
	oc := fake.openCode()
	if oc.elsewhere != 0 || oc.moves != 0 {
		t.Fatalf("picker confirmed: moves %d, elsewhere %d", oc.moves, oc.elsewhere)
	}
	if oc.escapes != opencodeLocationAttempts {
		t.Fatalf("escapes = %d, want one per attempt (%d)", oc.escapes, opencodeLocationAttempts)
	}
	if n := fake.promptCount(); n != 0 {
		t.Fatalf("agent.prompt calls = %d, want none", n)
	}
	if !slices.Contains(fake.closedWorkspaces(), "ws_1") {
		t.Fatalf("closed workspaces = %v, want the run's", fake.closedWorkspaces())
	}
	runs, err := st.ListRuns(context.Background(), id)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if last := runs[len(runs)-1]; last.Status != model.RunEnded || !strings.HasPrefix(last.ExitReason, "agent_location_unavailable") {
		t.Fatalf("run = %s %q, want ended with agent_location_unavailable", last.Status, last.ExitReason)
	}
}

// A screen these rules do not recognise costs the wait, not the brief: it is
// typed as before, with the miss on the timeline.
func TestOpenCodeUnrecognisedScreenStillGetsBrief(t *testing.T) {
	o, st, fake := newOpenCodeStartTest(t, &fakeOpenCode{loading: -1})
	setVar(t, &opencodeComposerTimeout, 500*time.Millisecond)
	const id = "tsk_opencode_unconfirmed"

	startOpenCodeTask(t, o, st, id)

	if !timelineHas(t, o, id, "agent.ready_unconfirmed") {
		t.Fatal("timeline has no agent.ready_unconfirmed")
	}
	if oc := fake.openCode(); len(oc.promptedOn) != 1 {
		t.Fatalf("brief typed %d times, want once", len(oc.promptedOn))
	}
}

// A stop while the start waits for the composer wins, and nothing is typed.
func TestStopDuringOpenCodeComposerWait(t *testing.T) {
	o, st, fake := newOpenCodeStartTest(t, &fakeOpenCode{loading: -1})
	setVar(t, &opencodeComposerTimeout, testWaitBound(t))
	ctx := context.Background()
	const id = "tsk_opencode_stop"
	createOpenCodeTask(t, st, id)

	errCh := make(chan error, 1)
	go func() {
		_, err := o.StartTask(ctx, id)
		errCh <- err
	}()
	deadline := time.Now().Add(testWaitBound(t))
	for fake.openCode().reads < 2 {
		if time.Now().After(deadline) {
			t.Fatal("start never read the OpenCode screen")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := o.StopTask(ctx, id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("StartTask after a stop = %v, want the stopped task", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("StartTask did not return after the stop")
	}
	waitTaskStatus(t, st, id, model.TaskStopped)
	if n := fake.promptCount(); n != 0 {
		t.Fatalf("agent.prompt calls = %d, want none after the stop", n)
	}
}
