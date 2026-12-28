package orchestrator

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// openQuestionTest is a task whose agent the runtime reports idle, with a
// screen and a log of its own.
type openQuestionTest struct {
	o      *Orchestrator
	st     *store.Store
	fake   *agyFakeDialog
	taskID string
	runID  string
	log    string
	start  time.Time
}

func newOpenQuestionTest(t *testing.T, kind string, from model.TaskStatus, screen string) *openQuestionTest {
	t.Helper()
	fake := newAgyFakeDialog(t, "", nil, false, false, 0)
	fake.status, fake.screen = "idle", screen
	t.Setenv("HOME", t.TempDir())
	st := newTestStore(t)
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	cfg := config.Defaults()
	cfg.Herdr.Session = "test"
	o := New(Deps{
		Config: cfg, Store: st, Bus: events.New(), Herdr: client,
		Transcript: transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()}),
	})
	t.Cleanup(o.Close)
	q := &openQuestionTest{
		o: o, st: st, fake: fake, taskID: "tsk_open_question", runID: "run_open_question",
		log: filepath.Join(t.TempDir(), "log.jsonl"), start: time.Now().UTC().Add(-time.Minute),
	}
	createTestTask(t, st, q.taskID, from)
	task, err := st.GetTask(t.Context(), q.taskID)
	if err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: q.runID, TaskID: q.taskID, Attempt: 1, HerdrSession: "test", PaneID: "pane_1", AgentName: "a",
		AgentKind: kind, Status: model.RunRunning, StartedAt: q.start, LastActivityAt: q.start, TranscriptPath: q.log,
	}
	if err := st.CreateRun(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[q.taskID], o.byPane["pane_1"] = &activeRun{task: *task, run: run, lastStatus: "idle", turnID: 1}, q.taskID
	o.mu.Unlock()
	return q
}

func (q *openQuestionTest) write(t *testing.T, lines ...string) {
	t.Helper()
	if err := os.WriteFile(q.log, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (q *openQuestionTest) setScreen(screen string) {
	q.fake.mu.Lock()
	q.fake.screen = screen
	q.fake.mu.Unlock()
}

func (q *openQuestionTest) idle(t *testing.T) {
	t.Helper()
	q.o.onAgentStatus(t.Context(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
}

func (q *openQuestionTest) view(t *testing.T) *model.TaskView {
	t.Helper()
	view, err := q.o.GetTask(t.Context(), q.taskID)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

// loggedCall is the line kind logs for a call of tool at the time at.
func loggedCall(t *testing.T, kind, id, tool string, at time.Time) string {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339Nano)
	rec := map[string]any{"type": "assistant", "timestamp": ts, "message": map[string]any{
		"id": "msg_" + id, "role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": id, "name": tool, "input": map[string]any{}}},
	}}
	if kind == transcript.AgentCodex {
		rec = map[string]any{"type": "response_item", "timestamp": ts, "payload": map[string]any{
			"type": "function_call", "name": tool, "call_id": id, "arguments": "{}",
		}}
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// codexQuestionScreen is the question Codex waits on, as captured.
var codexQuestionScreen = func() string {
	raw, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", "codex_180_question.ansi"))
	if err != nil {
		panic(err)
	}
	return string(raw)
}()

const (
	// unknownQuestionScreen is a question no parser knows.
	unknownQuestionScreen = "◇ Pick a colour with the arrows\n   blue / green\n"
	// replyScreen is an ended turn whose reply reads like a question.
	replyScreen = "Which colour?\n\n  1. Blue\n  2. Green\n\n› \n\n  ? for shortcuts\n"
)

// Whatever the runtime reports, a task whose agent has a question open in its
// log waits for the answer, and one whose turn is over goes to review.
func TestIdleAgentWithAnOpenQuestion(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		kind, screen, tool string
		at                 time.Time
		want               model.TaskStatus
		question           string
	}{
		"codex asks":                    {transcript.AgentCodex, codexQuestionScreen, "request_user_input", now, model.TaskNeedsInput, "Which colour should the header get?"},
		"codex, a form nobody knows":    {transcript.AgentCodex, unknownQuestionScreen, "request_user_input", now, model.TaskNeedsInput, ""},
		"claude, a form nobody knows":   {transcript.AgentClaude, unknownQuestionScreen, "AskUserQuestion", now, model.TaskNeedsInput, ""},
		"a call that asks nothing":      {transcript.AgentCodex, replyScreen, "exec_command", now, model.TaskReview, ""},
		"no call at all":                {transcript.AgentCodex, replyScreen, "", now, model.TaskReview, ""},
		"left open by an earlier start": {transcript.AgentClaude, replyScreen, "AskUserQuestion", now.Add(-time.Hour), model.TaskReview, ""},
	} {
		t.Run(name, func(t *testing.T) {
			q := newOpenQuestionTest(t, c.kind, model.TaskRunning, c.screen)
			if c.tool != "" {
				q.write(t, loggedCall(t, c.kind, "call_1", c.tool, c.at))
			}
			q.idle(t)
			view := q.view(t)
			if view.Task.Status != c.want {
				t.Fatalf("status = %s, want %s", view.Task.Status, c.want)
			}
			got := ""
			if view.Dialog != nil {
				got = view.Dialog.Question
			}
			if got != c.question {
				t.Errorf("question = %q, want %q", got, c.question)
			}
			if c.want == model.TaskNeedsInput && c.question == "" {
				q.o.mu.Lock()
				pending := q.o.active[q.taskID].pending
				q.o.mu.Unlock()
				if !strings.Contains(pending, "Pick a colour") {
					t.Errorf("the task shows %q, not the agent's screen", pending)
				}
			}
		})
	}
}

// The wait for a prompt ends on the runtime's idle too. When it is here
// before the status event, it must not settle the task over the question.
func TestTurnSettleSeesAnOpenQuestion(t *testing.T) {
	q := newOpenQuestionTest(t, transcript.AgentCodex, model.TaskRunning, codexQuestionScreen)
	q.write(t, loggedCall(t, transcript.AgentCodex, "call_1", "request_user_input", time.Now()))
	q.o.finishTurn(q.taskID, 1, nil)
	if got := q.view(t).Task.Status; got != model.TaskNeedsInput {
		t.Fatalf("status after the settle = %s, want needs_input", got)
	}
	// The status event that comes after it changes nothing.
	q.idle(t)
	if view := q.view(t); view.Task.Status != model.TaskNeedsInput || view.Dialog == nil {
		t.Fatalf("after the event: status = %s, dialog = %+v", view.Task.Status, view.Dialog)
	}
}

// An idle read before the question was logged and drawn settles the task; the
// log's news of the question brings it back.
func TestQuestionLoggedAfterTheTaskSettled(t *testing.T) {
	delay := questionDrawDelay
	questionDrawDelay = 10 * time.Millisecond
	t.Cleanup(func() { questionDrawDelay = delay })
	q := newOpenQuestionTest(t, transcript.AgentCodex, model.TaskRunning, replyScreen)
	q.idle(t)
	if got := q.view(t).Task.Status; got != model.TaskReview {
		t.Fatalf("status before the question = %s, want review", got)
	}
	q.setScreen(codexQuestionScreen)
	q.write(t, loggedCall(t, transcript.AgentCodex, "call_1", "request_user_input", time.Now()))
	q.o.questionLogged(q.taskID, q.runID)
	waitTaskStatus(t, q.st, q.taskID, model.TaskNeedsInput)
}

// The same question asked again is a new one; the one just answered, still
// drawn while the log has no result yet, is not.
func TestAnsweredQuestionAskedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		after time.Duration
		want  model.TaskStatus
	}{
		"still drawn": {-time.Second, model.TaskReview},
		"asked again": {time.Second, model.TaskNeedsInput},
	} {
		t.Run(name, func(t *testing.T) {
			q := newOpenQuestionTest(t, transcript.AgentCodex, model.TaskNeedsInput, codexQuestionScreen)
			answered := time.Now()
			q.o.mu.Lock()
			ar := q.o.active[q.taskID]
			ar.answeredDialog, ar.answeredAt = prompt.Parse(transcript.AgentCodex, codexQuestionScreen).ID, answered
			q.o.mu.Unlock()
			q.write(t, loggedCall(t, transcript.AgentCodex, "call_1", "request_user_input", answered.Add(c.after)))
			q.idle(t)
			if got := q.view(t).Task.Status; got != c.want {
				t.Fatalf("status = %s, want %s", got, c.want)
			}
		})
	}
}

// A follow-up typed into an open question would answer it with its first
// letters. It is refused, and the task shows the question.
func TestFollowUpIsRefusedOverAnOpenQuestion(t *testing.T) {
	q := newOpenQuestionTest(t, transcript.AgentCodex, model.TaskReview, codexQuestionScreen)
	q.write(t, loggedCall(t, transcript.AgentCodex, "call_1", "request_user_input", time.Now()))
	_, err := q.o.SendMessage(t.Context(), q.taskID, "Use tabs.", nil, nil)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if got := q.view(t).Task.Status; got != model.TaskNeedsInput {
		t.Fatalf("status = %s, want needs_input", got)
	}
	q.fake.mu.Lock()
	defer q.fake.mu.Unlock()
	if len(q.fake.texts) > 0 {
		t.Fatalf("typed %q into the question", q.fake.texts)
	}
}

// After a restart the first read of the agent is all there is.
func TestRestartFindsAnOpenQuestion(t *testing.T) {
	q := newOpenQuestionTest(t, transcript.AgentCodex, model.TaskReview, codexQuestionScreen)
	q.write(t, loggedCall(t, transcript.AgentCodex, "call_1", "request_user_input", time.Now()))
	q.o.parkIfStillAsking(t.Context(), q.taskID, q.runID)
	if got := q.view(t).Task.Status; got != model.TaskNeedsInput {
		t.Fatalf("status = %s, want needs_input", got)
	}
}

// Codex titles its window "Action Required" for a question it asks in passing,
// so the runtime reads it blocked while its turn runs. The task keeps running,
// waits for an approval that comes up meanwhile, and goes to review when the
// turn ends.
func TestQuestionInPassingKeepsTheTaskRunning(t *testing.T) {
	passing := promptFixture(t, "codex_180_question_passing.ansi")
	q := newOpenQuestionTest(t, transcript.AgentCodex, model.TaskRunning, passing)
	report := func(status string) {
		t.Helper()
		q.fake.mu.Lock()
		q.fake.status = status
		q.fake.mu.Unlock()
		q.o.onAgentStatus(t.Context(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: status})
	}
	want := func(status model.TaskStatus) {
		t.Helper()
		if got := q.view(t).Task.Status; got != status {
			t.Fatalf("task status = %s, want %s", got, status)
		}
	}
	report("blocked")
	want(model.TaskRunning)
	// The wait for the prompt ends on the runtime's blocked too.
	q.o.finishTurn(q.taskID, 1, nil)
	want(model.TaskRunning)

	// The runtime reports nothing new for the approval: it was blocked before.
	q.setScreen(promptFixture(t, "codex_command.ansi"))
	q.o.sweep(t.Context())
	want(model.TaskNeedsInput)

	q.setScreen(passing)
	report("working")
	report("blocked")
	want(model.TaskRunning)
	q.setScreen(promptFixture(t, "codex_179_idle.ansi"))
	report("idle")
	want(model.TaskReview)
}

// promptFixture is a screen captured for the parser's tests.
func promptFixture(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
