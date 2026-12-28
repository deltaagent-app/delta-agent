package orchestrator

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// TestDetectNativeTranscriptPerKind pins the tailer's readiness probes. The
// registry still opens the source, but the probe must see
// every built-in transcript shape once it is on disk.
func TestDetectNativeTranscriptPerKind(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := "/home/user/dev/demo"

	writeFile := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	claudeSession := "claude-sess"
	claudePath := filepath.Join(home, ".claude", "projects", "-home-user-dev-demo", claudeSession+".jsonl")
	writeFile(claudePath, `{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n")

	codexSession := "codex-sess"
	codexPath := filepath.Join(home, ".codex", "sessions", "2026", "01", "01",
		"rollout-2026-01-01T00-00-00-"+codexSession+".jsonl")
	writeFile(codexPath, `{"type":"session_meta","payload":{"id":"`+codexSession+`"}}`+"\n")

	openCodePath := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	writeFile(openCodePath, "")

	agySession := "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	agyPath := filepath.Join(home, ".gemini", "antigravity-cli", "brain", agySession,
		".system_generated", "logs", "transcript_full.jsonl")
	writeFile(agyPath, `{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"2026-12-19T10:35:43Z","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}`+"\n")

	cases := []struct {
		kind    string
		session string
		repo    string
		want    string
	}{
		{transcript.AgentClaude, claudeSession, repo, claudePath},
		{transcript.AgentCodex, codexSession, repo, codexPath},
		{transcript.AgentOpenCode, "ses_any", repo, openCodePath},
		{transcript.AgentAgy, agySession, repo, agyPath},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			got, ok := detectNativeTranscript(home, transcript.RunRef{
				AgentKind: c.kind, RepoPath: c.repo, AgentSessionID: c.session,
			})
			if !ok || got != c.want {
				t.Fatalf("detectNativeTranscript(%q) = %q, %v; want %q, true", c.kind, got, ok, c.want)
			}
		})
	}

	if path, ok := detectNativeTranscript(home, transcript.RunRef{AgentKind: "aider", RepoPath: repo, AgentSessionID: "x"}); ok || path != "" {
		t.Fatalf("detectNativeTranscript(aider) = %q, %v; want no path", path, ok)
	}
	if _, ok := detectNativeTranscript(home, transcript.RunRef{AgentKind: transcript.AgentCodex, RepoPath: repo}); ok {
		t.Fatal("an empty codex session id must not resolve a rollout")
	}
}

// TestOpenTranscriptPrefersNativeCodex exercises the generalized tailer path:
// the log is already on disk, so openTranscript must open the native source
// (not wait for the terminal fallback timeout).
func TestOpenTranscriptPrefersNativeCodex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	session := "codex-open"
	path := filepath.Join(home, ".codex", "sessions", "2026", "01", "01",
		"rollout-2026-01-01T00-00-00-"+session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"`+session+`"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	o, _ := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})

	src, _, err := o.openTranscript(context.Background(), model.Task{ID: "tsk_codex"}, model.Run{ID: "run_codex"}, transcript.RunRef{
		AgentKind: transcript.AgentCodex, AgentSessionID: session,
		RepoPath: "/repo", PaneID: "pane",
	})
	if err != nil {
		t.Fatalf("openTranscript: %v", err)
	}
	defer func() { _ = src.Close() }()
	if _, ok := src.(transcript.UsageReader); !ok {
		t.Fatalf("source = %T, want the native Codex source", src)
	}
}

// TestOpenTranscriptFindsSessionlessCodexRun covers the built-in terminal
// host's fresh codex runs: no SessionStart hook reports the session id, so the
// tailer finds the rollout by the brief Delta Agent typed and starts tailing it.
func TestOpenTranscriptFindsSessionlessCodexRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const (
		repo  = "/tmp/demo"
		brief = "Fix the flaky test."
		sess  = "codex-sessionless"
	)
	started := time.Now().UTC()
	path := filepath.Join(home, ".codex", "sessions", "2026", "01", "01",
		"rollout-2026-01-01T00-00-00-"+sess+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"timestamp":%q,"type":"session_meta","payload":{"id":%q,"cwd":%q,"timestamp":%q}}`+"\n"+
		`{"timestamp":%q,"type":"response_item","payload":{"type":"message","id":"msg-user","role":"user","content":[{"type":"input_text","text":%q}]}}`+"\n",
		started.Format(time.RFC3339Nano), sess, repo, started.Format(time.RFC3339Nano),
		started.Format(time.RFC3339Nano), brief)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	o, _ := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})

	src, _, err := o.openTranscript(context.Background(),
		model.Task{ID: "tsk_codex_sessionless", Prompt: brief},
		model.Run{ID: "run_codex_sessionless", StartedAt: started.Add(-time.Second)},
		transcript.RunRef{AgentKind: transcript.AgentCodex, RepoPath: repo, PaneID: "pane"})
	if err != nil {
		t.Fatalf("openTranscript: %v", err)
	}
	defer func() { _ = src.Close() }()
	if _, ok := src.(transcript.UsageReader); !ok {
		t.Fatalf("source = %T, want the native Codex source", src)
	}
}

// TestOpenTranscriptFindsSessionlessAgyRun covers a fresh agy run from the
// built-in terminal host: no session id is reported, so the tailer finds the
// conversation by the brief it starts with.
func TestOpenTranscriptFindsSessionlessAgyRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const (
		repo  = "/tmp/demo"
		brief = "Fix the flaky test."
		sess  = "6dc042e1-50d9-4136-98a1-659e8bdd8f67"
	)
	started := time.Now().UTC()
	path := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sess,
		".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":%q,"content":%q}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"model":"gemini-helium-xhigh","input_tokens":10,"output_tokens":2,"content":"Fixed."}`+"\n",
		started.Format(time.RFC3339), "<USER_REQUEST>\n"+brief+"\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\ntime\n</ADDITIONAL_METADATA>",
		started.Add(time.Second).Format(time.RFC3339))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	o, _ := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})

	src, _, err := o.openTranscript(context.Background(),
		model.Task{ID: "tsk_agy_sessionless", Prompt: brief},
		model.Run{ID: "run_agy_sessionless", StartedAt: started.Add(-time.Second)},
		transcript.RunRef{AgentKind: transcript.AgentAgy, RepoPath: repo, PaneID: "pane"})
	if err != nil {
		t.Fatalf("openTranscript: %v", err)
	}
	defer func() { _ = src.Close() }()
	if _, ok := src.(transcript.UsageReader); !ok {
		t.Fatalf("source = %T, want the native Agy source", src)
	}
}

// TestOpenTranscriptMissingLogNoticesAndKeepsLooking pins that a missing log
// never turns into terminal output: the conversation gets one notice, and the
// native log is still picked up when it appears later.
func TestOpenTranscriptMissingLogNoticesAndKeepsLooking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	prev := nativeTranscriptWait
	nativeTranscriptWait = 50 * time.Millisecond
	t.Cleanup(func() { nativeTranscriptWait = prev })

	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()
	const taskID, runID, session = "tsk_missing_log", "run_missing_log", "claude-late"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	type result struct {
		src transcript.Source
		err error
	}
	done := make(chan result, 1)
	go func() {
		src, _, err := o.openTranscript(ctx, model.Task{ID: taskID}, model.Run{ID: runID}, transcript.RunRef{
			AgentKind: transcript.AgentClaude, AgentSessionID: session, RepoPath: "/repo", PaneID: "pane",
		})
		done <- result{src, err}
	}()

	var msgs []model.Message
	for deadline := time.Now().Add(testWaitBound(t)); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		msgs, _, _ = st.ListMessages(ctx, runID, 0, 100)
		if len(msgs) > 0 {
			break
		}
	}
	if len(msgs) != 1 || msgs[0].Kind != model.KindStatus ||
		!strings.Contains(msgs[0].Content, "has not found Claude Code's conversation log") ||
		!strings.Contains(msgs[0].Content, "herdr session attach") {
		t.Fatalf("conversation = %+v, want one missing-log notice", msgs)
	}
	select {
	case r := <-done:
		t.Fatalf("openTranscript returned early: %v, %v", r.src, r.err)
	default:
	}

	path := filepath.Join(home, ".claude", "projects", "-repo", session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"type":"user","uuid":"u1","message":{"role":"user","content":"hi"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("openTranscript: %v", r.err)
		}
		_ = r.src.Close()
	case <-time.After(testWaitBound(t)):
		t.Fatal("openTranscript did not pick up the log once it appeared")
	}
	if msgs, _, _ = st.ListMessages(ctx, runID, 0, 100); len(msgs) != 1 {
		t.Fatalf("conversation = %+v, want only the one notice", msgs)
	}
}

// TestOpenTranscriptMissingLogWaitsForTheBrief pins that the missing-log
// notice counts from the brief's delivery: Claude Code writes no log before it
// reads its first prompt, and a first-run dialog plus slow session hooks can
// hold that back past the wait.
func TestOpenTranscriptMissingLogWaitsForTheBrief(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	prev := nativeTranscriptWait
	nativeTranscriptWait = 50 * time.Millisecond
	t.Cleanup(func() { nativeTranscriptWait = prev })

	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const taskID, runID = "tsk_brief_wait", "run_brief_wait"
	createTestTask(t, st, taskID, model.TaskRunning)
	now := time.Now().UTC()
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[taskID] = &activeRun{task: model.Task{ID: taskID}, run: run, initialPrompt: "do the thing"}
	o.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = o.openTranscript(ctx, model.Task{ID: taskID}, run, transcript.RunRef{
			AgentKind: transcript.AgentClaude, AgentSessionID: "claude-brief", RepoPath: "/repo",
		})
	}()
	defer func() {
		cancel()
		<-done
	}()

	// Long enough for a few polls past the wait.
	time.Sleep(3*o.timing.transcriptPoll + nativeTranscriptWait)
	if msgs, _, _ := st.ListMessages(ctx, runID, 0, 100); len(msgs) != 0 {
		t.Fatalf("conversation before the brief went out = %+v, want no notice", msgs)
	}
	o.mu.Lock()
	o.active[taskID].run.PromptDeliveryID = initialDeliveryMarker(1)
	o.mu.Unlock()
	for deadline := time.Now().Add(testWaitBound(t)); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if msgs, _, _ := st.ListMessages(ctx, runID, 0, 100); len(msgs) == 1 {
			return
		}
	}
	t.Fatal("no missing-log notice after the brief went out")
}

// TestOpenTranscriptRecoversSessionlessClaudeRun covers runs started before
// Delta Agent chose Claude session ids: the log is found by its brief, the
// terminal capture is replaced by it, and tailing continues after it.
func TestOpenTranscriptRecoversSessionlessClaudeRun(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: home})
	ctx := context.Background()

	const taskID, runID = "tsk_recover", "run_recover"
	createTestTask(t, st, taskID, model.TaskRunning)
	task, err := st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	task.AgentConfigDir = filepath.Join(home, ".claude-work")
	started := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	run := model.Run{
		ID: runID, TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: started, LastActivityAt: started,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	// What the terminal fallback stored: the brief, screen dumps, a reset
	// notice, a follow-up recorded by Delta Agent, and a dialog answer.
	for _, m := range []model.Message{
		{Role: model.RoleUser, Kind: model.KindText, Content: task.Prompt},
		{Role: model.RoleTool, Kind: model.KindTerminal, Content: "✻ Crunched for 2m", SourceKey: "term:1"},
		{Role: model.RoleSystem, Kind: model.KindStatus, Content: "terminal output reset", SourceKey: "term-reset:1"},
		{Role: model.RoleSystem, Kind: model.KindStatus, Content: "Answered the trust dialog"},
		{Role: model.RoleUser, Kind: model.KindText, Content: "and the tests?"},
		{Role: model.RoleTool, Kind: model.KindTerminal, Content: "status line", SourceKey: "term:2"},
	} {
		m.RunID = runID
		if _, err := st.AppendMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	slugDir := filepath.Join(task.AgentConfigDir, "projects", strings.NewReplacer("/", "-", ".", "-", "_", "-").Replace(task.RepoPath))
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	line := func(typ, uuid, ts, content string) string {
		return `{"type":"` + typ + `","uuid":"` + uuid + `","timestamp":"` + ts + `","message":{"role":"` + typ + `","content":` + content + `}}` + "\n"
	}
	// An older session with the same brief belongs to an earlier run.
	older := line("user", "o1", "2026-11-16T09:00:00Z", `"context\n\n`+task.Prompt+`"`)
	if err := os.WriteFile(filepath.Join(slugDir, "11111111-1111-4111-8111-111111111111.jsonl"), []byte(older), 0o644); err != nil {
		t.Fatal(err)
	}
	log := line("user", "u1", "2026-11-16T10:00:05Z", `"context\n\n`+task.Prompt+`"`) +
		`{"type":"user","uuid":"m1","isMeta":true,"timestamp":"2026-11-16T10:00:06Z","message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill"}]}}` + "\n" +
		line("assistant", "a1", "2026-11-16T10:00:10Z", `[{"type":"text","text":"Done."}]`) +
		line("user", "u2", "2026-11-16T10:01:00Z", `"and the tests?"`) +
		line("assistant", "a2", "2026-11-16T10:01:10Z", `[{"type":"text","text":"They pass."}]`)
	const session = "22222222-2222-4222-8222-222222222222"
	logPath := filepath.Join(slugDir, session+".jsonl")
	if err := os.WriteFile(logPath, []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	// File mtimes must not predate the run for the scan to consider them.
	if err := os.Chtimes(logPath, started.Add(time.Hour), started.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	src, _, err := o.openTranscript(ctx, *task, run, transcript.RunRef{
		AgentKind: transcript.AgentClaude, RepoPath: task.RepoPath, PaneID: "pane", ConfigDir: task.AgentConfigDir,
	})
	if err != nil {
		t.Fatalf("openTranscript: %v", err)
	}
	defer func() { _ = src.Close() }()

	msgs, _, err := st.ListMessages(ctx, runID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, string(m.Role)+":"+m.Content)
	}
	want := []string{
		"user:" + task.Prompt,
		"system:Answered the trust dialog",
		"assistant:Done.",
		"user:and the tests?",
		"assistant:They pass.",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("conversation =\n%q\nwant\n%q", got, want)
	}
}

func writeOpenCodeV2DB(t *testing.T, path, sessionID, dir, brief, reply string, created time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	ms := created.UnixMilli()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS session_v2 (
			id text PRIMARY KEY, parent_id text, directory text NOT NULL,
			cost real DEFAULT 0 NOT NULL, tokens_input integer DEFAULT 0 NOT NULL,
			tokens_output integer DEFAULT 0 NOT NULL, tokens_reasoning integer DEFAULT 0 NOT NULL,
			tokens_cache_read integer DEFAULT 0 NOT NULL, tokens_cache_write integer DEFAULT 0 NOT NULL,
			model text, time_created integer NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS session_message (
			id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL,
			time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("exec schema: %v", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO session_v2 (id, directory, model, time_created) VALUES (?, ?, ?, ?)`,
		sessionID, dir, `{"id":"glm-5.3","providerID":"opencode-go"}`, ms); err != nil {
		t.Fatalf("insert session: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO session_message VALUES (?, ?, 'user', 1, ?, ?, ?)`,
		sessionID+"_u1", sessionID, ms, ms, `{"text":"`+brief+`"}`); err != nil {
		t.Fatalf("insert user message: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO session_message VALUES (?, ?, 'assistant', 2, ?, ?, ?)`,
		sessionID+"_a1", sessionID, ms+10, ms+10, `{"time":{"completed":5},"content":[{"type":"text","text":"`+reply+`"}]}`); err != nil {
		t.Fatalf("insert assistant message: %v", err)
	}
}

// TestOpenTranscriptOpenCodeHonoursXDGDataHome pins the lookup: when the server
// reads its own home (no explicit HomeDir on the registry), XDG_DATA_HOME
// selects the OpenCode database recorded and tailed; an explicit home (an
// agent user's view or container home) ignores XDG_DATA_HOME.
func TestOpenTranscriptOpenCodeHonoursXDGDataHome(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", xdg)
	started := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	homeDB := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	xdgDB := filepath.Join(xdg, "opencode", "opencode.db")
	writeOpenCodeV2DB(t, homeDB, "ses_home", "/repo", "do the thing", "from home", started)
	writeOpenCodeV2DB(t, xdgDB, "ses_xdg", "/repo", "do the thing", "from xdg", started)

	ctx := context.Background()
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{})

	createTestTask(t, st, "tsk_oc_xdg", model.TaskRunning)
	run := model.Run{
		ID: "run_oc_xdg", TaskID: "tsk_oc_xdg", Attempt: 1, AgentKind: transcript.AgentOpenCode,
		AgentSessionID: "ses_xdg", Status: model.RunRunning, StartedAt: started, LastActivityAt: started,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active["tsk_oc_xdg"] = &activeRun{run: run}
	o.mu.Unlock()

	src, cur, err := o.openTranscript(ctx, model.Task{ID: "tsk_oc_xdg"}, run, transcript.RunRef{
		AgentKind: transcript.AgentOpenCode, AgentSessionID: "ses_xdg", RepoPath: "/repo",
	})
	if err != nil {
		t.Fatalf("openTranscript(ses_xdg): %v", err)
	}
	defer func() { _ = src.Close() }()

	gotRun, err := st.GetRun(ctx, "run_oc_xdg")
	if err != nil {
		t.Fatal(err)
	}
	if gotRun.TranscriptPath != xdgDB {
		t.Fatalf("run.TranscriptPath = %q, want %q", gotRun.TranscriptPath, xdgDB)
	}
	msgs, _, err := src.Read(ctx, cur)
	if err != nil {
		t.Fatalf("src.Read: %v", err)
	}
	if len(msgs) != 2 || msgs[1].Content != "from xdg" {
		t.Fatalf("messages = %+v, want assistant reply from xdg", msgs)
	}

	// An explicit home (agent user view, container home) ignores XDG_DATA_HOME.
	agentHome := t.TempDir()
	agentDB := filepath.Join(agentHome, ".local", "share", "opencode", "opencode.db")
	writeOpenCodeV2DB(t, agentDB, "ses_agent", "/repo", "do the thing", "from agent", started)

	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: agentHome})
	createTestTask(t, st, "tsk_oc_agent", model.TaskRunning)
	agentRun := model.Run{
		ID: "run_oc_agent", TaskID: "tsk_oc_agent", Attempt: 1, AgentKind: transcript.AgentOpenCode,
		AgentSessionID: "ses_agent", Status: model.RunRunning, StartedAt: started, LastActivityAt: started,
	}
	if err := st.CreateRun(ctx, agentRun); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active["tsk_oc_agent"] = &activeRun{run: agentRun}
	o.mu.Unlock()

	agentSrc, agentCur, err := o.openTranscript(ctx, model.Task{ID: "tsk_oc_agent"}, agentRun, transcript.RunRef{
		AgentKind: transcript.AgentOpenCode, AgentSessionID: "ses_agent", RepoPath: "/repo",
	})
	if err != nil {
		t.Fatalf("openTranscript(ses_agent): %v", err)
	}
	defer func() { _ = agentSrc.Close() }()

	gotAgentRun, err := st.GetRun(ctx, "run_oc_agent")
	if err != nil {
		t.Fatal(err)
	}
	if gotAgentRun.TranscriptPath != agentDB {
		t.Fatalf("agent run.TranscriptPath = %q, want %q", gotAgentRun.TranscriptPath, agentDB)
	}
	agentMsgs, _, err := agentSrc.Read(ctx, agentCur)
	if err != nil {
		t.Fatalf("agentSrc.Read: %v", err)
	}
	if len(agentMsgs) != 2 || agentMsgs[1].Content != "from agent" {
		t.Fatalf("agent messages = %+v, want assistant reply from agent", agentMsgs)
	}
}
