package orchestrator

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// herdr 0.9.5 reports the questions with checkboxes of Claude Code 2.1.358 as
// idle. The task must wait for the answer instead of going to review, and
// nothing but such a question may keep a finished turn from it.
func TestClaudeQuestionReportedIdle(t *testing.T) {
	capture := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", name+".ansi"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	multi, steps := capture("claude_358_question_multi"), capture("claude_358_question_steps_q2")
	for name, c := range map[string]struct {
		screen   string
		from     model.TaskStatus
		reported string // the screen herdr reported blocked before
		answered string // the screen last answered
		want     model.TaskStatus
	}{
		"a running turn asks":               {screen: multi, from: model.TaskRunning, want: model.TaskNeedsInput},
		"the next question":                 {screen: steps, from: model.TaskNeedsInput, reported: capture("claude_358_question_steps_q1"), want: model.TaskNeedsInput},
		"the highlight left the last rows":  {screen: steps, from: model.TaskNeedsInput, reported: capture("claude_358_question_steps_q2_cursor_next"), want: model.TaskNeedsInput},
		"the answered question still drawn": {screen: multi, from: model.TaskNeedsInput, answered: multi, want: model.TaskReview},
		"done":                              {screen: capture("claude_idle_prompt"), from: model.TaskRunning, want: model.TaskReview},
		"a list in the reply": {
			screen: "● Which colour?\n\n  1. Red\n  2. Blue\n  3. Type something else\n\n────────────────────\n❯ \n────────────────────\n  esc to interrupt",
			from:   model.TaskRunning, want: model.TaskReview,
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newAgyFakeDialog(t, "", nil, false, false, 0)
			fake.status, fake.screen = "idle", c.screen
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

			const taskID = "tsk_claude_question"
			ctx := t.Context()
			createTestTask(t, st, taskID, c.from)
			task, err := st.GetTask(ctx, taskID)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			run := model.Run{
				ID: "run_" + taskID, TaskID: taskID, Attempt: 1, HerdrSession: "test",
				PaneID: "pane_1", AgentName: "claude-test", AgentKind: transcript.AgentClaude,
				Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
			}
			if c.from == model.TaskNeedsInput {
				run.Status = model.RunNeedsInput
			}
			if err := st.CreateRun(ctx, run); err != nil {
				t.Fatal(err)
			}
			ar := &activeRun{task: *task, run: run}
			if c.reported != "" {
				ar.dialog = prompt.Parse(transcript.AgentClaude, c.reported)
			}
			if c.answered != "" {
				ar.answeredDialog = prompt.Parse(transcript.AgentClaude, c.answered).ID
			}
			o.mu.Lock()
			o.active[taskID], o.byPane["pane_1"] = ar, taskID
			o.mu.Unlock()

			o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})

			got, err := o.GetTask(ctx, taskID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Task.Status != c.want {
				t.Fatalf("status = %s, want %s", got.Task.Status, c.want)
			}
			if asks := c.want == model.TaskNeedsInput; asks != (got.Dialog != nil && got.Dialog.Question == "Which sizes?") {
				t.Errorf("dialog = %+v", got.Dialog)
			}
		})
	}
}
