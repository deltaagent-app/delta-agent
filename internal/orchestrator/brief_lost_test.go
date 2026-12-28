package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// codexTrustFixture is Codex's folder-trust question as captured.
func codexTrustFixture(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "prompt", "testdata", "codex_trust.ansi"))
	if err != nil {
		t.Fatalf("read codex trust capture: %v", err)
	}
	return string(raw)
}

// codexSetup is how long the fake Codex sets up after its trust question:
// longer than an answer's first status poll, so the answer reads it working,
// as the built-in host did in the reported run.
const codexSetup = time.Second

// startCodexBehindTrust starts a Codex task whose brief is typed into Codex's
// folder-trust question, with the brief "kept" or "lost" behind it, and
// returns the question once the task is parked on it.
func startCodexBehindTrust(t *testing.T, brief, id string) (*Orchestrator, *resumeFakeHerdr, *model.Dialog) {
	t.Helper()
	o, st, fake := newResumeTest(t, false)
	fake.setCodexTrustOnPrompt(codexTrustFixture(t), brief, codexSetup)
	startCodexTestTask(t, o, st, id)
	o.onAgentStatus(context.Background(), herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "blocked"})
	trust := waitParkedDialog(t, o, id)
	if !strings.Contains(trust.Question+trust.Title, "Folder access") {
		t.Fatalf("dialog = %+v, want Codex's folder-trust question", trust)
	}
	return o, fake, trust
}

// The reported bug: on the built-in host a fresh Codex reads idle
// before its folder-trust question is drawn, so the brief is typed into the
// question. Codex usually sends it once the question is answered, but on a
// busy machine it came up idle with an empty input box: no turn, no session
// log, and the task settled in review having done nothing. Answered through
// Delta Agent the agent read working (setting up) at first, so no watch ran;
// answered in the terminal the same goes for herdr's working event. Either
// way the brief must be typed again, once, and the task must not show review
// before that.
func TestCodexBriefLostBehindTrustIsTypedAgain(t *testing.T) {
	for _, where := range []string{"platform", "terminal"} {
		t.Run(where, func(t *testing.T) {
			id := "tsk_codex_brief_lost_" + where
			o, fake, trust := startCodexBehindTrust(t, "lost", id)
			ctx := context.Background()
			if where == "platform" {
				first := 0
				if err := o.AnswerDialog(ctx, id, DialogAnswer{DialogID: trust.ID, Option: &first}); err != nil {
					t.Fatalf("AnswerDialog(trust): %v", err)
				}
			} else {
				fake.answerCodexTrust()
				o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
			}
			// Codex comes up idle with an empty input box; the runtime says
			// so, and the sweep says it again.
			time.Sleep(codexSetup + 100*time.Millisecond)
			o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})
			o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})

			waitRetyped(t, o, id)
			checkNoReviewBefore(t, o, id, "prompt.retyped")
			waitTaskStatus(t, o.st, id, model.TaskReview)

			fake.mu.Lock()
			prompts := append([]string(nil), fake.prompts...)
			fake.mu.Unlock()
			if len(prompts) != 2 || prompts[1] != prompts[0] {
				t.Fatalf("agent.prompt texts = %q, want the brief typed twice", prompts)
			}
			if users := userTexts(t, o, id); len(users) != 1 {
				t.Fatalf("user messages = %q, want the brief recorded once", users)
			}
			// It is typed again once only.
			o.mu.Lock()
			retyped := o.active[id] != nil && o.active[id].briefRetyped
			o.mu.Unlock()
			if !retyped {
				t.Fatal("the run does not record that its brief was typed again")
			}
		})
	}
}

// Most runs: Codex keeps the brief typed into its trust question and sends it
// once the question is answered. Its session log then holds the brief, and
// Delta Agent must not type it a second time, even when the screen no longer
// shows the brief's last line by the time the turn ends.
func TestCodexBriefKeptBehindTrustIsNotTypedAgain(t *testing.T) {
	const id = "tsk_codex_brief_kept"
	o, fake, trust := startCodexBehindTrust(t, "kept", id)
	ctx := context.Background()
	first := 0
	if err := o.AnswerDialog(ctx, id, DialogAnswer{DialogID: trust.ID, Option: &first}); err != nil {
		t.Fatalf("AnswerDialog(trust): %v", err)
	}
	// Codex sends the brief and starts its session log. The log is not under
	// the session the runtime named, so the tailer does not echo it: only
	// the watch's own lookup can find it.
	view, err := o.GetTask(ctx, id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	cwd := view.Task.RepoPath
	if view.Run.WorktreePath != "" {
		cwd = view.Run.WorktreePath
	}
	writeCodexRollout(t, o.tr.Home(), "codex-kept", cwd, view.Task.Prompt, time.Now())
	waitSubmitted(t, fake, 1)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	// The turn ends.
	fake.setStatus("idle")
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})

	waitTaskStatus(t, o.st, id, model.TaskReview)
	if n := fake.promptCount(); n != 1 {
		t.Fatalf("agent.prompt calls = %d, want 1 (Codex sent the brief itself)", n)
	}
	if timelineHas(t, o, id, "prompt.retyped") {
		t.Fatal("a brief Codex took was typed again")
	}
}

func TestCodexBriefState(t *testing.T) {
	const brief = "Decide the campaign mix.\nInputs: the weekly report §5–6."
	cases := []struct {
		name   string
		screen string
		want   briefPlace
	}{
		{"no input box", "  >_ OpenAI Codex (v0.177.3)\n\n  Booting MCP server: docs", briefUnknown},
		{"waiting in the box", "  >_ OpenAI Codex (v0.177.3)\n\n› Decide the campaign mix.\n  Inputs: the weekly report §5–6.", briefWaiting},
		{"paste placeholder", "› [Pasted Content 8813 chars]", briefWaiting},
		{"echoed above an empty box", "› Decide the campaign mix.\n  Inputs: the weekly report §5–6.\n\n• OK\n\n› Ask Codex to do anything", briefSent},
		{"empty box, never sent", codexScreenEmpty, briefLost},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := briefOn(transcript.AgentCodex, c.screen, brief); got != c.want {
				t.Fatalf("briefOn = %d, want %d", got, c.want)
			}
		})
	}
}

func TestAgyBriefOn(t *testing.T) {
	const (
		brief  = "Decide the campaign mix.\nInputs: the weekly report §5–6."
		banner = "      ▄▀▀▄        Antigravity CLI 1.6.4\n     ▀▀▀▀▀▀       someone@example.com\n\n"
		rule   = "────────────────────────\n"
		footer = "? for shortcuts            auto · Gemini Helium · xhigh"
		empty  = rule + "> Auto mode: edits & safe commands auto-approved\n" + rule + footer
	)
	for name, c := range map[string]struct {
		screen string
		want   briefPlace
	}{
		"nothing drawn yet":           {"~/repo agy --mode auto\n" + brief, briefUnknown},
		"trust question":              {brief + "\nDo you trust the contents of this project?\n> Yes, I trust this folder\n  No, exit", briefUnknown},
		"echoed by the terminal only": {"~/repo agy --mode auto\n" + brief + "\n\n" + banner + empty, briefLost},
		"empty box, never seen":       {banner + empty, briefLost},
		"waiting in the box":          {banner + rule + "> Decide the campaign mix.\n  Inputs: the weekly report §5–6.\n" + rule + footer, briefWaiting},
		"sent":                        {banner + rule + "> Decide the campaign mix.\n  Inputs: the weekly report §5–6.\n\n  OK\n\n" + empty, briefSent},
		"sent, banner scrolled away":  {"  Inputs: the weekly report §5–6.\n\n  OK\n\n" + empty, briefSent},
		"both scrolled away":          {"  A long answer.\n\n" + empty, briefUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			if got := briefOn(transcript.AgentAgy, c.screen, brief); got != c.want {
				t.Fatalf("briefOn = %d, want %d", got, c.want)
			}
		})
	}
}

// Antigravity CLI drew nothing for some seconds on a busy machine. A brief
// typed by then was echoed by the terminal only, its folder-trust question
// came next, and once that was answered its input box was empty: the task
// settled in review having done nothing. The brief must be typed again.
func TestAgyBriefLostBehindTrustIsTypedAgain(t *testing.T) {
	const id = "tsk_agy_brief_lost"
	o, st, fake := newResumeTest(t, false)
	ctx := context.Background()
	brief := "Decide the campaign mix.\nInputs: the weekly report §5–6."
	echo := "~/repo agy --mode auto\n" + brief + "\n\n"
	fake.screenOnPrompt = echo + promptFixture(t, "agy_trust.ansi")
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "test " + id, Prompt: brief,
		RepoPath: t.TempDir(), AgentKind: transcript.AgentAgy, Status: model.TaskQueued,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := o.StartTask(ctx, id); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "blocked"})
	if trust := waitParkedDialog(t, o, id); !strings.Contains(trust.Question+trust.Title, "Do you trust") {
		t.Fatalf("dialog = %+v, want Antigravity CLI's folder-trust question", trust)
	}

	// Answered in the terminal, it comes up idle with an empty input box.
	rule := strings.Repeat("─", 24) + "\n"
	fake.setScreen(echo+"      ▄▀▀▄        Antigravity CLI 1.6.4\n\n"+rule+"> \n"+rule+"? for shortcuts", "idle")
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "working"})
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{PaneID: "pane_1", AgentStatus: "idle"})

	waitRetyped(t, o, id)
	checkNoReviewBefore(t, o, id, "prompt.retyped")
	waitTaskStatus(t, o.st, id, model.TaskReview)
	fake.mu.Lock()
	prompts := append([]string(nil), fake.prompts...)
	fake.mu.Unlock()
	if len(prompts) != 2 || prompts[1] != prompts[0] {
		t.Fatalf("agent.prompt texts = %q, want the brief typed twice", prompts)
	}
}

// waitRetyped polls until task id's timeline records its brief typed again,
// and fails at once when the task settles into review first.
func waitRetyped(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	within := testWaitBound(t)
	deadline := time.Now().Add(within)
	for !timelineHas(t, o, id, "prompt.retyped") {
		task, err := o.st.GetTask(context.Background(), id)
		if err != nil {
			t.Fatalf("GetTask: %v", err)
		}
		if task.Status == model.TaskReview {
			t.Fatal("the task settled into review without its lost brief typed again")
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeline has no prompt.retyped event after %v", within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// userTexts returns the user text messages of task id's current run.
func userTexts(t *testing.T, o *Orchestrator, id string) []string {
	t.Helper()
	view, err := o.GetTask(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	msgs, _, err := o.st.ListMessages(context.Background(), view.Run.ID, 0, 0)
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var out []string
	for _, m := range msgs {
		if m.Role == model.RoleUser && m.Kind == model.KindText {
			out = append(out, m.Content)
		}
	}
	return out
}

// writeCodexRollout writes the start of a Codex session log for cwd whose
// first user message is brief, as Codex writes it when it starts the turn.
func writeCodexRollout(t *testing.T, home, session, cwd, brief string, at time.Time) {
	t.Helper()
	day := filepath.Join(home, ".codex", "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	meta := `{"timestamp":"` + stamp + `","type":"session_meta","payload":{"id":"` + session + `","cwd":` + jsonString(cwd) + `,"timestamp":"` + stamp + `"}}`
	user := `{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"message","id":"brief","role":"user","content":[{"type":"input_text","text":` + jsonString(brief) + `}]}}`
	path := filepath.Join(day, "rollout-"+at.UTC().Format("2006-01-02T15-04-05")+"-"+session+".jsonl")
	if err := os.WriteFile(path, []byte(meta+"\n"+user+"\n"), 0o644); err != nil {
		t.Fatalf("write rollout: %v", err)
	}
}
