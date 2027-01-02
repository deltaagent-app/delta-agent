package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// agySubagents plays Antigravity CLI with subagents that wait for an approval,
// on the recorded screens: the card of the oldest request on the main screen,
// and behind alt+j the view of the subagent that asks.
type agySubagents struct {
	*agyFakeDialog
	t *testing.T
	// queue holds the requests that wait, as fixture names without "_open".
	queue []string
	// idle is the status while nothing waits, blocked the one while
	// something does: herdr has no rule for the card.
	idle, blocked string
	view          string // "", "asking", "closed" or "answered"
	cursor        int
	answers       []string
	strayEsc      int
	// stuck ignores Enter, rotate expires the first request when the view
	// is opened.
	stuck, rotate bool
}

// agyWorkingList is the main agent at work on a reply with a numbered list. Its
// footer names Esc, as the one under a dialog does.
var agyWorkingList = "● Spawned 2 subagents\n\n  Steps:\n  1. Writer makes a file\n  2. Runner runs it\n\n" +
	strings.Repeat("─", 40) + "\n>\n" + strings.Repeat("─", 40) + "\nesc to cancel\n"

func subagentScreen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", name+".ansi"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newAgySubagents(t *testing.T, blocked string, queue ...string) *agySubagents {
	s := &agySubagents{agyFakeDialog: newAgyFakeDialog(t, "", nil, false, false, 0), t: t, queue: queue, idle: "idle", blocked: blocked}
	s.press = s.key
	s.draw()
	return s
}

// draw shows the current state. f.mu is held, or nothing else runs yet.
func (s *agySubagents) draw() {
	s.status = s.idle
	if len(s.queue) > 0 {
		s.status = s.blocked
	}
	switch {
	case s.view == "asking":
		s.screen = subagentScreen(s.t, s.queue[0]+"_open")
		if s.cursor == 1 {
			s.screen = strings.NewReplacer("> 1. Yes", "  1. Yes", "  2. No", "> 2. No").Replace(prompt.Plain(s.screen))
		}
	case s.view == "closed":
		s.screen = subagentScreen(s.t, "agy_167_subagent_create_closed")
	case s.view == "answered":
		s.screen = subagentScreen(s.t, "agy_167_subagent_answered")
	case len(s.queue) > 0:
		s.screen = subagentScreen(s.t, s.queue[0])
	case s.idle == "working":
		s.screen = agyWorkingList
	default:
		s.screen = "Done\n" + strings.Repeat("─", 40) + "\n>\n" + strings.Repeat("─", 40) + "\n? for shortcuts\n"
	}
}

func (s *agySubagents) key(key string) {
	switch {
	case key == "alt+j" && s.view == "" && len(s.queue) > 0:
		if s.rotate {
			s.queue = s.queue[1:]
		}
		s.view, s.cursor = "asking", 0
	case key == "down" && s.view == "asking":
		s.cursor = 1
	case key == "enter" && s.view == "asking" && !s.stuck:
		s.answers = append(s.answers, s.queue[0]+[]string{" yes", " no"}[s.cursor])
		s.queue, s.view = s.queue[1:], "answered"
	case key == "esc" && s.view == "asking":
		s.view = "closed"
	case key == "esc" && s.view != "":
		s.view = ""
	case key == "esc":
		s.strayEsc++
	}
	s.draw()
}

func (s *agySubagents) state() (answers []string, view string, strayEsc int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.answers), s.view, s.strayEsc
}

const (
	subagentCreate  = "agy_167_subagent_create"
	subagentCommand = "agy_167_subagent_command"
)

// A subagent's request is approved and refused in its own view, and the next
// one in the queue follows as a dialog of its own.
func TestAgySubagentAnswer(t *testing.T) {
	fake := newAgySubagents(t, "blocked", subagentCreate, subagentCommand)
	const taskID = "tsk_agy_subagent"
	o, d := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
	yes, no := 0, 1
	if err := o.AnswerDialog(t.Context(), taskID, DialogAnswer{DialogID: d.ID, Option: &no}); err != nil {
		t.Fatalf("refuse: %v", err)
	}
	got, err := o.GetTask(t.Context(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Task.Status != model.TaskNeedsInput || got.Dialog == nil || got.Dialog.Title != "self: Runner needs approval for Bash" {
		t.Fatalf("after the first answer: %s, dialog %+v", got.Task.Status, got.Dialog)
	}
	if err := o.AnswerDialog(t.Context(), taskID, DialogAnswer{DialogID: got.Dialog.ID, Option: &yes}); err != nil {
		t.Fatalf("approve: %v", err)
	}
	answers, view, stray := fake.state()
	if !slices.Equal(answers, []string{subagentCreate + " no", subagentCommand + " yes"}) || view != "" || stray != 0 {
		t.Fatalf("answers %v, view %q, %d stray esc, keys %v", answers, view, stray, fake.keys)
	}
	if got, err = o.GetTask(t.Context(), taskID); err != nil || got.Task.Status != model.TaskReview || got.Dialog != nil {
		t.Fatalf("after both answers: %+v, %v", got, err)
	}
}

// Two subagents can ask the very same thing: the second is a new request.
func TestAgySubagentSameRequestTwice(t *testing.T) {
	fake := newAgySubagents(t, "blocked", subagentCreate, subagentCreate)
	const taskID = "tsk_agy_subagent_twice"
	o, d := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
	yes := 0
	for range 2 {
		if err := o.AnswerDialog(t.Context(), taskID, DialogAnswer{DialogID: d.ID, Option: &yes}); err != nil {
			t.Fatal(err)
		}
	}
	if answers, _, _ := fake.state(); len(answers) != 2 {
		t.Fatalf("answers %v", answers)
	}
}

// The request the person saw expired and another took its place: nothing is
// answered, and the agent is left on its main screen.
func TestAgySubagentRequestReplaced(t *testing.T) {
	fake := newAgySubagents(t, "blocked", subagentCreate, subagentCommand)
	fake.rotate = true
	const taskID = "tsk_agy_subagent_replaced"
	o, d := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
	yes := 0
	err := o.AnswerDialog(t.Context(), taskID, DialogAnswer{DialogID: d.ID, Option: &yes})
	if !errors.Is(err, ErrDialogChanged) {
		t.Fatalf("err = %v, want ErrDialogChanged", err)
	}
	answers, view, stray := fake.state()
	if len(answers) != 0 || view != "" || stray != 0 {
		t.Fatalf("answers %v, view %q, %d stray esc", answers, view, stray)
	}
	got, err := o.GetTask(t.Context(), taskID)
	if err != nil || got.Dialog == nil || got.Dialog.Title != "self: Runner needs approval for Bash" {
		t.Fatalf("dialog = %+v, %v", got, err)
	}
}

// An answer the CLI does not take is not reported as given.
func TestAgySubagentAnswerNotTaken(t *testing.T) {
	fake := newAgySubagents(t, "blocked", "agy_167_subagent_narrow")
	fake.stuck = true
	const taskID = "tsk_agy_subagent_stuck"
	o, d := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
	yes := 0
	if err := o.AnswerDialog(t.Context(), taskID, DialogAnswer{DialogID: d.ID, Option: &yes}); err == nil {
		t.Fatal("an answer that was not taken passed")
	}
	if _, view, stray := fake.state(); view != "" || stray != 0 {
		t.Fatalf("view %q, %d stray esc", view, stray)
	}
	if got, err := o.GetTask(t.Context(), taskID); err != nil || got.Task.Status != model.TaskNeedsInput {
		t.Fatalf("task = %+v, %v", got, err)
	}
}

// herdr reads the card idle. A waiting task is looked at while its subagents
// run, shows the request, and waits on once it is gone.
func TestAgySubagentRequestReportedIdle(t *testing.T) {
	old := subagentLook
	subagentLook = 0
	t.Cleanup(func() { subagentLook = old })
	for _, c := range []struct {
		name, screen string
		readable     bool
	}{{"readable", subagentCreate, true}, {"too long", "agy_167_subagent_long", false}} {
		t.Run(c.name, func(t *testing.T) {
			fake := newAgySubagents(t, "idle", subagentCreate)
			taskID := "tsk_agy_subagent_idle"
			o, _ := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
			fake.mu.Lock()
			fake.queue = nil
			fake.draw()
			fake.mu.Unlock()
			o.mu.Lock()
			ar := o.active[taskID]
			runID := ar.run.ID
			ar.task.Status, ar.lastStatus = model.TaskWaiting, "idle"
			ar.background = []model.BackgroundJob{{ID: "sub_1", Kind: model.BackgroundAgent}}
			o.byPane["pane_1"] = taskID
			o.mu.Unlock()
			if err := o.st.SetTaskStatus(t.Context(), taskID, model.TaskWaiting, ""); err != nil {
				t.Fatal(err)
			}
			var last time.Time
			want := func(status model.TaskStatus, dialog bool) {
				t.Helper()
				o.watchSubagents(context.Background(), taskID, runID, &last)
				got, err := o.GetTask(t.Context(), taskID)
				if err != nil || got.Task.Status != status || (got.Dialog != nil) != dialog {
					t.Fatalf("status %s, dialog %+v, err %v; want %s, %v", got.Task.Status, got.Dialog, err, status, dialog)
				}
				if text, _ := o.shownPending(t.Context(), taskID, ""); status == model.TaskNeedsInput && text == "" {
					t.Fatal("the screen's text is not shown")
				}
			}
			want(model.TaskWaiting, false)
			fake.mu.Lock()
			fake.screen = subagentScreen(t, c.screen)
			fake.mu.Unlock()
			want(model.TaskNeedsInput, c.readable)
			want(model.TaskNeedsInput, c.readable)
			fake.mu.Lock()
			fake.draw()
			fake.mu.Unlock()
			want(model.TaskWaiting, false)
		})
	}
}

// On a host that reports the card blocked, the next request takes the place of
// one that expired without a status event.
func TestAgySubagentRequestExpired(t *testing.T) {
	old := subagentLook
	subagentLook = 0
	t.Cleanup(func() { subagentLook = old })
	fake := newAgySubagents(t, "blocked", subagentCreate, subagentCommand)
	const taskID = "tsk_agy_subagent_expired"
	o, _ := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
	o.mu.Lock()
	o.byPane["pane_1"] = taskID
	ar := o.active[taskID]
	ar.background = []model.BackgroundJob{{ID: "sub_1", Kind: model.BackgroundAgent}}
	runID := ar.run.ID
	o.mu.Unlock()
	o.onAgentStatus(t.Context(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "blocked"})
	fake.mu.Lock()
	fake.queue = fake.queue[1:]
	fake.draw()
	fake.mu.Unlock()
	var last time.Time
	o.watchSubagents(t.Context(), taskID, runID, &last)
	got, err := o.GetTask(t.Context(), taskID)
	if err != nil || got.Dialog == nil || got.Dialog.Title != "self: Runner needs approval for Bash" {
		t.Fatalf("dialog = %+v, %v", got, err)
	}
}

// herdr reads the card of a subagent working while the main agent works. The
// task shows the request, keeps it through the working status that herdr goes on
// reporting, and runs on once it was answered or expired.
func TestAgySubagentRequestWhileWorking(t *testing.T) {
	old := subagentLook
	subagentLook = 0
	t.Cleanup(func() { subagentLook = old })
	for _, c := range []struct {
		name, request string
		answer        bool
	}{
		{"approved", subagentCreate, true},
		{"expired", subagentCreate, false},
		{"too long", "agy_167_subagent_long", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := newAgySubagents(t, "working", subagentCreate)
			const taskID = "tsk_agy_subagent_working"
			o, _ := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
			show := func(queue ...string) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				fake.idle, fake.queue = "working", queue
				fake.draw()
			}
			show()
			if err := o.st.SetTaskStatus(t.Context(), taskID, model.TaskRunning, ""); err != nil {
				t.Fatal(err)
			}
			o.mu.Lock()
			ar := o.active[taskID]
			runID := ar.run.ID
			ar.task.Status, ar.lastStatus, ar.turnID = model.TaskRunning, "working", 1
			ar.background = []model.BackgroundJob{{ID: "sub_1", Kind: model.BackgroundAgent}}
			o.byPane["pane_1"] = taskID
			o.mu.Unlock()
			var last time.Time
			look := func() { o.watchSubagents(t.Context(), taskID, runID, &last) }
			working := func() {
				o.onAgentStatus(t.Context(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
			}
			want := func(after string, status model.TaskStatus, dialog bool) *model.Dialog {
				t.Helper()
				got, err := o.GetTask(t.Context(), taskID)
				if err != nil {
					t.Fatal(err)
				}
				if got.Task.Status != status || (got.Dialog != nil) != dialog {
					t.Fatalf("after %s: status %s, dialog %+v; want %s, %v", after, got.Task.Status, got.Dialog, status, dialog)
				}
				return got.Dialog
			}
			readable := c.request == subagentCreate

			look()
			want("a look at a list in a reply", model.TaskRunning, false)
			show(c.request)
			look()
			want("the request came up", model.TaskNeedsInput, readable)
			working()
			want("another working status", model.TaskNeedsInput, readable)
			o.settleTurn(t.Context(), taskID, 1, nil, true)
			want("the wait for the turn ended early", model.TaskNeedsInput, readable)
			look()
			d := want("the next look", model.TaskNeedsInput, readable)

			if !c.answer {
				show()
				look()
				want("the request expired", model.TaskRunning, false)
				return
			}
			yes := 0
			if err := o.AnswerDialog(t.Context(), taskID, DialogAnswer{DialogID: d.ID, Option: &yes}); err != nil {
				t.Fatal(err)
			}
			want("the answer", model.TaskRunning, false)
			answers, view, stray := fake.state()
			if !slices.Equal(answers, []string{subagentCreate + " yes"}) || view != "" || stray != 0 {
				t.Fatalf("answers %v, view %q, %d stray esc", answers, view, stray)
			}
			look()
			want("a look after the answer", model.TaskRunning, false)
		})
	}
}

// A subagent's request answered in the terminal while the main agent works: the
// next working status is enough to go on, without another look.
func TestAgySubagentAnsweredInTerminalWhileWorking(t *testing.T) {
	fake := newAgySubagents(t, "working", subagentCreate)
	const taskID = "tsk_agy_subagent_terminal"
	o, d := newAgyDialogOrchestrator(t, fake.agyFakeDialog, taskID)
	o.mu.Lock()
	ar := o.active[taskID]
	ar.lastStatus, ar.dialog, ar.unreported = "working", d, true
	o.byPane["pane_1"] = taskID
	o.mu.Unlock()
	fake.mu.Lock()
	fake.idle, fake.queue = "working", nil
	fake.draw()
	fake.mu.Unlock()
	o.onAgentStatus(t.Context(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	if got, err := o.GetTask(t.Context(), taskID); err != nil || got.Task.Status != model.TaskRunning || got.Dialog != nil {
		t.Fatalf("task = %+v, %v", got, err)
	}
}
