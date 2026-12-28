package orchestrator

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// TestRecoverEndedTranscriptsCountsUsageToTheRunsEnd pins the usage boot
// recovery stores for Claude runs. An attempt that a later one resumed shares
// its session log, so each is counted up to its own end; a recount below what
// is stored is not written.
func TestRecoverEndedTranscriptsCountsUsageToTheRunsEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	logPath := func(session string) string {
		return filepath.Join(home, ".claude", "projects", "-recovered", session+".jsonl")
	}

	// Attempt 1 made two calls and exited; attempt 2 resumed the session an
	// hour later, made one more and exited.
	writeClaudeLog(t, logPath("sess-shared"),
		claudeCallLine(t0.Add(time.Minute), "r1", 5, 40, 0, 300),
		claudeCallLine(t0.Add(2*time.Minute), "r2", 1, 60, 300, 0),
		claudeCostStateLine(0.10, 6, 100, 300, 300),
		claudeCallLine(t0.Add(time.Hour), "r3", 4, 70, 300, 100),
		claudeCostStateLine(0.25, 10, 170, 600, 400))
	attempt1 := model.Usage{Input: 6, Output: 100, CacheRead: 300, CacheWrite: 300, CostUSD: 0.10, Model: "claude-opus-5-5"}
	session := model.Usage{Input: 10, Output: 170, CacheRead: 600, CacheWrite: 400, CostUSD: 0.25, Model: "claude-opus-5-5"}

	// Neither attempt stored usage: each gets its own share.
	createTestTask(t, st, "tsk_new", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_new1", TaskID: "tsk_new", Attempt: 1, AgentSessionID: "sess-shared",
		StartedAt: t0, EndedAt: at(5 * time.Minute),
	})
	createEndedRun(t, st, model.Run{
		ID: "run_new2", TaskID: "tsk_new", Attempt: 2, AgentSessionID: "sess-shared", Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour),
	})

	// The earlier attempt holds what `delta-agent doctor --fix-usage` wrote; the
	// whole log must not replace it.
	fixed := attempt1
	fixed.ContextWindow = 200000
	createTestTask(t, st, "tsk_fixed", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_fixed1", TaskID: "tsk_fixed", Attempt: 1, AgentSessionID: "sess-shared",
		StartedAt: t0, EndedAt: at(5 * time.Minute), Usage: &fixed,
	})

	// A stored count above the recount is kept.
	writeClaudeLog(t, logPath("sess-kept"), claudeCallLine(t0.Add(time.Minute), "k1", 1, 5, 0, 0))
	kept := model.Usage{Input: 1, Output: 500, CostUSD: 0.5, Model: "claude-opus-5-5"}
	createTestTask(t, st, "tsk_kept", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_kept", TaskID: "tsk_kept", Attempt: 1, AgentSessionID: "sess-kept",
		StartedAt: t0, EndedAt: at(time.Hour), Usage: &kept,
	})

	o.recoverEndedTranscripts(ctx)

	for _, c := range []struct {
		run  string
		want model.Usage
	}{
		{"run_new1", attempt1},
		{"run_new2", session},
		{"run_fixed1", fixed},
		{"run_kept", kept},
	} {
		run, err := st.GetRun(ctx, c.run)
		if err != nil {
			t.Fatalf("GetRun %s: %v", c.run, err)
		}
		if run.Usage == nil || *run.Usage != c.want {
			t.Errorf("%s usage = %+v, want %+v", c.run, run.Usage, c.want)
		}
		if run.TranscriptPath == "" {
			t.Errorf("%s: recovery did not record the transcript path", c.run)
		}
	}
}

// claudeTextLine is one user or assistant text record of a Claude session log.
func claudeTextLine(at time.Time, uuid, role, text string) string {
	return fmt.Sprintf(`{"type":%q,"timestamp":%q,"uuid":%q,"message":{"role":%q,"content":[{"type":"text","text":%q}]}}`+"\n",
		role, at.UTC().Format(time.RFC3339Nano), uuid, role, text)
}

// TestRecoverEndedTranscriptsStopsAtTheRunsEnd pins what boot recovery
// imports into an ended Claude run whose session a later attempt resumed. The
// log holds both attempts; the earlier run gets only what was written by its
// ended_at, and the later run still gets its own reply.
func TestRecoverEndedTranscriptsStopsAtTheRunsEnd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }

	writeClaudeLog(t, filepath.Join(home, ".claude", "projects", "-recovered", "sess-resumed.jsonl"),
		claudeTextLine(t0, "u1", "user", "do the thing"),
		claudeTextLine(t0.Add(time.Minute), "a1", "assistant", "first attempt reply"),
		claudeTextLine(t0.Add(2*time.Minute), "u2", "user", "first attempt follow-up"),
		claudeTextLine(t0.Add(3*time.Minute), "a2", "assistant", "first attempt done"),
		claudeTextLine(t0.Add(time.Hour), "u3", "user", "carry on"),
		claudeTextLine(t0.Add(time.Hour+time.Minute), "a3", "assistant", "second attempt reply"))

	createTestTask(t, st, "tsk_resumed", model.TaskReview)
	createEndedRun(t, st, model.Run{
		ID: "run_first", TaskID: "tsk_resumed", Attempt: 1, AgentSessionID: "sess-resumed",
		StartedAt: t0, EndedAt: at(5 * time.Minute),
	})
	createEndedRun(t, st, model.Run{
		ID: "run_second", TaskID: "tsk_resumed", Attempt: 2, AgentSessionID: "sess-resumed", Resumed: true,
		StartedAt: t0.Add(50 * time.Minute), EndedAt: at(2 * time.Hour),
	})
	// The first run holds its brief and terminal capture, as such a run did;
	// the resumed one holds the follow-up Delta Agent sent.
	for _, m := range []model.Message{
		{RunID: "run_first", Role: model.RoleUser, Kind: model.KindText, Content: "do the thing", CreatedAt: t0},
		{RunID: "run_first", Role: model.RoleAssistant, Kind: model.KindTerminal, Content: "screen", CreatedAt: t0.Add(time.Minute)},
		{RunID: "run_second", Role: model.RoleUser, Kind: model.KindText, Content: "carry on", CreatedAt: t0.Add(time.Hour)},
		{RunID: "run_second", Role: model.RoleAssistant, Kind: model.KindTerminal, Content: "screen", CreatedAt: t0.Add(time.Hour + time.Minute)},
	} {
		if _, err := st.AppendMessage(ctx, m); err != nil {
			t.Fatalf("AppendMessage: %v", err)
		}
	}

	o.recoverEndedTranscripts(ctx)

	contents := func(runID string) []string {
		t.Helper()
		msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
		if err != nil {
			t.Fatalf("ListMessages %s: %v", runID, err)
		}
		out := make([]string, 0, len(msgs))
		for _, m := range msgs {
			out = append(out, m.Content)
		}
		return out
	}
	want := []string{"do the thing", "first attempt reply", "first attempt follow-up", "first attempt done"}
	if got := contents("run_first"); !slices.Equal(got, want) {
		t.Errorf("run_first messages = %q, want %q", got, want)
	}
	want = []string{"carry on", "second attempt reply"}
	if got := contents("run_second"); !slices.Equal(got, want) {
		t.Errorf("run_second messages = %q, want %q", got, want)
	}
}

// TestRecoverEndedCodexTranscript covers a Codex run from the built-in
// terminal host: no SessionStart hook reported its session id, so the run has
// no assistant reply and its rollout is found by the brief. The gathered
// rollout starts with Codex's AGENTS.md instructions, and its typed brief is a
// later user message, so neither may duplicate what the conversation shows.
func TestRecoverEndedCodexTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	const (
		taskID  = "tsk_codex_recover"
		runID   = "run_codex_recover"
		session = "01a20000-0000-7000-8000-000000000001"
		repo    = "/tmp/codex-recover"
		brief   = "Fix the flaky test."
	)
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(home, ".codex", "sessions", "2026", "12", "06",
		"rollout-2026-12-06T13-00-00-"+session+".jsonl")
	line := func(typ, payload string, at time.Time) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":%q,"payload":%s}`+"\n",
			at.UTC().Format(time.RFC3339Nano), typ, payload)
	}
	writeFile := func(body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, t0.Add(3*time.Second), t0.Add(3*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(
		line("session_meta", fmt.Sprintf(`{"id":%q,"cwd":%q,"timestamp":%q}`,
			session, repo, t0.Format(time.RFC3339Nano)), t0) +
			line("response_item", `{"type":"message","id":"instructions","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for `+repo+`\n\n<INSTRUCTIONS>\nkeep tests green\n</INSTRUCTIONS>\n<environment_context><cwd>`+repo+`</cwd></environment_context>"}]}`, t0) +
			line("response_item", fmt.Sprintf(`{"type":"message","id":"brief","role":"user","content":[{"type":"input_text","text":"## Project agents\n\n## Task\n%s"}]}`, brief), t0.Add(time.Second)) +
			line("response_item", `{"type":"message","id":"reply","role":"assistant","content":[{"type":"output_text","text":"Fixed."}]}`, t0.Add(2*time.Second)))

	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "codex recover", Prompt: brief, RepoPath: repo,
		AgentKind: "codex", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	ended := t0.Add(time.Minute)
	createEndedRun(t, st, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, AgentKind: "codex",
		StartedAt: t0, EndedAt: &ended, LastActivityAt: ended,
	})
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleUser, Kind: model.KindText,
		Content: brief, SourceKey: "user:1", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}

	o.recoverEndedTranscripts(ctx)

	msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Content)
	}
	if want := []string{brief, "Fixed."}; !slices.Equal(got, want) {
		t.Fatalf("conversation = %q, want %q", got, want)
	}
	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.AgentSessionID != session || run.TranscriptPath != path {
		t.Fatalf("run location = (%q, %q), want (%q, %q)",
			run.AgentSessionID, run.TranscriptPath, session, path)
	}
}

// TestRecoverEndedAgyTranscript covers an Agy run from the built-in terminal
// host: no hook reported its session id, so its conversation is found by the
// workspace history and brief, imported with its usage and context, and its
// session and log path recorded.
func TestRecoverEndedAgyTranscript(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	const (
		taskID  = "tsk_agy_recover"
		runID   = "run_agy_recover"
		session = "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
		repo    = "/tmp/agy-recover"
		brief   = "Fix the flaky test."
	)
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	base := filepath.Join(home, ".gemini", "antigravity-cli")
	path := filepath.Join(base, "brain", session, ".system_generated", "logs", "transcript_full.jsonl")
	body := fmt.Sprintf(
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\n%s\n</USER_REQUEST>"}`+"\n"+
			`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-helium-xhigh","input_tokens":100,"cache_read_tokens":200,"output_tokens":20,"content":"Fixed."}`+"\n",
		t0.Add(time.Second).Format(time.RFC3339), brief, t0.Add(2*time.Second).Format(time.RFC3339))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, t0.Add(3*time.Second), t0.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(base, "history.jsonl"),
		fmt.Sprintf(`{"workspace":%q,"conversationId":%q}`+"\n", repo, session))

	if err := st.CreateTask(ctx, model.Task{
		ID: taskID, Title: "agy recover", Prompt: brief, RepoPath: repo,
		AgentKind: "agy", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	ended := t0.Add(time.Minute)
	createEndedRun(t, st, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, AgentKind: "agy",
		StartedAt: t0, EndedAt: &ended, LastActivityAt: ended,
	})
	if _, err := st.AppendMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleUser, Kind: model.KindText,
		Content: brief, SourceKey: "user:1", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}

	o.recoverEndedTranscripts(ctx)

	msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Content)
	}
	if want := []string{brief, "Fixed."}; !slices.Equal(got, want) {
		t.Fatalf("conversation = %q, want %q", got, want)
	}
	run, err := st.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if run.AgentSessionID != session || run.TranscriptPath != path {
		t.Fatalf("run location = (%q, %q), want (%q, %q)",
			run.AgentSessionID, run.TranscriptPath, session, path)
	}
	wantCost := (100*1.5 + 200*0.075 + 20*7.5) / 1e6
	if run.Usage == nil || run.Usage.Input != 100 || run.Usage.CacheRead != 200 ||
		run.Usage.Output != 20 || run.Usage.Model != "gemini-helium-xhigh" ||
		math.Abs(run.Usage.CostUSD-wantCost) > 1e-12 {
		t.Fatalf("run usage = %+v (want cost %v)", run.Usage, wantCost)
	}
	wantContext := model.RunContext{Calls: 1, StartTokens: 300, StartCachedTokens: 200, PeakTokens: 300}
	if run.Context == nil || !run.Context.Equal(wantContext) {
		t.Fatalf("run context = %+v, want %+v", run.Context, wantContext)
	}
}

// TestTailerSkipsTheEarlierAttemptOfAResumedRun drives the real tailer on a
// resumed Claude run. Its session log starts with the attempt before it,
// including an issue block; the run must get only what was written after it
// started, and must not capture the old issue block again.
func TestTailerSkipsTheEarlierAttemptOfAResumedRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()

	const taskID, runID, session = "tsk_resumed_tail", "run_resumed_tail", "sess-resumed-tail"
	repo := filepath.Join(t.TempDir(), "repo")
	logPath := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(repo, "/", "-"), session+".jsonl")
	now := time.Now().UTC()
	earlier := now.Add(-time.Hour)
	writeClaudeLog(t, logPath,
		claudeTextLine(earlier, "u1", "user", "do the thing"),
		claudeTextLine(earlier.Add(time.Minute), "a1", "assistant", "first attempt reply"),
		claudeTextLine(earlier.Add(2*time.Minute), "a2", "assistant",
			"first attempt done\n\n````delta-agent:issue\ntitle: Old follow-up\n---\nFiled by the first attempt.\n````"))

	task := model.Task{
		ID: taskID, Title: "resumed tail", Prompt: "do the thing", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskReview, CreatedAt: earlier, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 2, HerdrSession: "s", AgentKind: "claude",
		AgentSessionID: session, Resumed: true, Status: model.RunRunning,
		StartedAt: now, LastActivityAt: now, PromptDeliveryID: resumedDeliveryMarker,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.attach(ctx, task, run, "pane_resumed_tail")

	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(claudeTextLine(now.Add(time.Second), "a3", "assistant", "second attempt reply"))
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	deadline := time.Now().Add(testWaitBound(t))
	for {
		msgs, _, err := st.ListMessages(ctx, runID, 0, 0)
		if err != nil {
			t.Fatalf("ListMessages: %v", err)
		}
		got = got[:0]
		for _, m := range msgs {
			got = append(got, m.Content)
		}
		if slices.Contains(got, "second attempt reply") || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Capturing the old issue block again would show up here too: the task
	// has no project, so the capture appends a notice saying so.
	if want := []string{"second attempt reply"}; !slices.Equal(got, want) {
		t.Errorf("resumed run messages = %q, want %q", got, want)
	}
}

func TestMessagesSince(t *testing.T) {
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{Content: "before", CreatedAt: t0.Add(-time.Millisecond)},
		{Content: "at", CreatedAt: t0},
		{Content: "untimed"},
		{Content: "after", CreatedAt: t0.Add(time.Second)},
	}
	var got []string
	for _, m := range messagesSince(msgs, t0) {
		got = append(got, m.Content)
	}
	if want := []string{"at", "untimed", "after"}; !slices.Equal(got, want) {
		t.Errorf("messagesSince(t0) = %q, want %q", got, want)
	}
	if got := messagesSince(msgs, time.Time{}); len(got) != len(msgs) {
		t.Errorf("messagesSince(zero) kept %d of %d messages", len(got), len(msgs))
	}
}

func TestMessagesUntil(t *testing.T) {
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{Content: "before", CreatedAt: t0.Add(-time.Second)},
		{Content: "at", CreatedAt: t0},
		{Content: "untimed"},
		{Content: "after", CreatedAt: t0.Add(time.Millisecond)},
	}
	names := func(ms []model.Message) []string {
		out := make([]string, 0, len(ms))
		for _, m := range ms {
			out = append(out, m.Content)
		}
		return out
	}
	if got, want := names(messagesUntil(msgs, t0)), []string{"before", "at", "untimed"}; !slices.Equal(got, want) {
		t.Errorf("messagesUntil(t0) = %q, want %q", got, want)
	}
	if got := messagesUntil(msgs, time.Time{}); len(got) != len(msgs) {
		t.Errorf("messagesUntil(zero) kept %d of %d messages", len(got), len(msgs))
	}
}

// TestOpenLocalRecoveryOpenCodeHonoursXDGDataHome verifies that recovery reads
// OpenCode's database under XDG_DATA_HOME when the server reads its own home,
// and ignores XDG_DATA_HOME when an agent user's home is configured.
func TestOpenLocalRecoveryOpenCodeHonoursXDGDataHome(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", xdg)
	started := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	ended := started.Add(time.Minute)

	ctx := context.Background()
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{})

	createTestTask(t, st, "tsk_rec_xdg", model.TaskReview)
	task, err := st.GetTask(ctx, "tsk_rec_xdg")
	if err != nil {
		t.Fatal(err)
	}
	writeOpenCodeV2DB(t, filepath.Join(home, ".local", "share", "opencode", "opencode.db"), "ses_home", task.RepoPath, task.Prompt, "from home", started)
	xdgDB := filepath.Join(xdg, "opencode", "opencode.db")
	writeOpenCodeV2DB(t, xdgDB, "ses_xdg", task.RepoPath, task.Prompt, "recovered from xdg", started)

	run := model.Run{
		ID: "run_rec_xdg", TaskID: task.ID, Attempt: 1, AgentKind: transcript.AgentOpenCode,
		AgentSessionID: "ses_xdg", Status: model.RunEnded, StartedAt: started, EndedAt: &ended, LastActivityAt: ended,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.recoverEndedRun(ctx, run)

	gotRun, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.TranscriptPath != xdgDB {
		t.Fatalf("recovered TranscriptPath = %q, want %q", gotRun.TranscriptPath, xdgDB)
	}
	msgs, _, err := st.ListMessages(ctx, run.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Content != "recovered from xdg" {
		t.Fatalf("recovered messages = %+v, want reply from xdg", msgs)
	}

	// With an agent user configured, XDG_DATA_HOME must not be used.
	agentHome := t.TempDir()
	agentDB := filepath.Join(agentHome, ".local", "share", "opencode", "opencode.db")
	cfg := *o.conf()
	cfg.AgentUser.Name = "agent"
	cfg.AgentUser.HomeView = agentHome
	o.cfg.Store(&cfg)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: agentHome})

	createTestTask(t, st, "tsk_rec_agent", model.TaskReview)
	agentTask, err := st.GetTask(ctx, "tsk_rec_agent")
	if err != nil {
		t.Fatal(err)
	}
	writeOpenCodeV2DB(t, agentDB, "ses_agent", agentTask.RepoPath, agentTask.Prompt, "recovered from agent", started)

	agentRun := model.Run{
		ID: "run_rec_agent", TaskID: agentTask.ID, Attempt: 1, AgentKind: transcript.AgentOpenCode,
		AgentSessionID: "ses_agent", Status: model.RunEnded, StartedAt: started, EndedAt: &ended, LastActivityAt: ended,
	}
	if err := st.CreateRun(ctx, agentRun); err != nil {
		t.Fatal(err)
	}
	o.recoverEndedRun(ctx, agentRun)

	gotAgentRun, err := st.GetRun(ctx, agentRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotAgentRun.TranscriptPath != agentDB {
		t.Fatalf("agent recovered TranscriptPath = %q, want %q", gotAgentRun.TranscriptPath, agentDB)
	}
	agentMsgs, _, err := st.ListMessages(ctx, agentRun.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(agentMsgs) != 1 || agentMsgs[0].Content != "recovered from agent" {
		t.Fatalf("agent recovered messages = %+v, want reply from agent", agentMsgs)
	}
}
