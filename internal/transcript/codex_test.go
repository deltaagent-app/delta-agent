package transcript

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const codexFixtureSession = "0199f0c1-aaaa-bbbb-cccc-1234567890ab"

func installCodexFixture(t *testing.T, home, session string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "codex", "rollout.jsonl"))
	if err != nil {
		t.Fatalf("read codex fixture: %v", err)
	}
	path := filepath.Join(home, ".codex", "sessions", "2026", "02", "10",
		"rollout-2026-02-10T09-00-00-"+session+".jsonl")
	writeFile(t, path, data)
	return path
}

func TestCodexMapsRolloutRecords(t *testing.T) {
	home := t.TempDir()
	path := installCodexFixture(t, home, codexFixtureSession)

	src, err := (&codexAdapter{home: home}).Open(context.Background(), RunRef{
		AgentKind:      AgentCodex,
		AgentSessionID: codexFixtureSession,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	want := []wantMessage{
		{model.RoleUser, model.KindText, "Fix the flaky test.", "", "codex:msg-user:text"},
		{model.RoleAssistant, model.KindThinking, "Look at the retry logic.\n\nThen run the test.", "", "codex:rs-1:thinking"},
		{model.RoleTool, model.KindToolUse, "", "shell", "codex:fc-1:tool_use"},
		{model.RoleTool, model.KindToolResult, "--- FAIL: TestRetry\nretry_test.go:42", "", "codex:call-1:tool_result"},
		{model.RoleAssistant, model.KindText, "Found the race.\n\nPatching it now.", "", "codex:msg-assistant:text"},
		{model.RoleTool, model.KindToolUse, "", "apply_patch", "codex:ctc-1:tool_use"},
		{model.RoleTool, model.KindToolResult, "Success", "", "codex:ctco-1:tool_result"},
	}
	if len(msgs) != len(want) {
		for i, m := range msgs {
			t.Logf("msg[%d] = %s/%s key=%s content=%q", i, m.Role, m.Kind, m.SourceKey, m.Content)
		}
		t.Fatalf("got %d messages, want %d", len(msgs), len(want))
	}

	seen := make(map[string]bool, len(msgs))
	for i, w := range want {
		m := msgs[i]
		if m.Role != w.role || m.Kind != w.kind || m.ToolName != w.tool || m.SourceKey != w.key {
			t.Errorf("message %d = {%s %s tool=%q key=%q}, want {%s %s tool=%q key=%q}",
				i, m.Role, m.Kind, m.ToolName, m.SourceKey, w.role, w.kind, w.tool, w.key)
		}
		if w.content != "" && m.Content != w.content {
			t.Errorf("message %d content = %q, want %q", i, m.Content, w.content)
		}
		if m.Partial || m.ID != "" || m.RunID != "" || m.Seq != 0 {
			t.Errorf("message %d has orchestrator-owned fields set: %+v", i, m)
		}
		if m.CreatedAt.IsZero() {
			t.Errorf("message %d has zero CreatedAt", i)
		}
		if seen[m.SourceKey] {
			t.Errorf("duplicate SourceKey %q", m.SourceKey)
		}
		seen[m.SourceKey] = true
	}

	// Function calls render a stable, human-readable JSON payload.
	if !strings.Contains(msgs[2].Content, `"name": "shell"`) ||
		!strings.Contains(msgs[2].Content, `"call_id": "call-1"`) ||
		!strings.Contains(msgs[2].Content, `"timeout_ms": 120000`) {
		t.Errorf("function_call content = %s", msgs[2].Content)
	}
	if !strings.Contains(msgs[5].Content, `"name": "apply_patch"`) ||
		!strings.Contains(msgs[5].Content, `"input": "*** Begin Patch`) {
		t.Errorf("custom_tool_call content = %s", msgs[5].Content)
	}

	// Developer bulk instructions, duplicate event_msg records, encrypted-only
	// reasoning, token counts and unknown records must not leak into messages.
	for _, m := range msgs {
		lower := strings.ToLower(m.Content)
		if strings.Contains(lower, "bulk instructions") || strings.Contains(lower, "opaque") ||
			strings.Contains(lower, "ignored") {
			t.Errorf("ignored record leaked into message: %+v", m)
		}
	}

	wantTime := time.Date(2026, 2, 10, 9, 0, 2, 0, time.UTC)
	if !msgs[0].CreatedAt.Equal(wantTime) {
		t.Errorf("CreatedAt = %s, want %s", msgs[0].CreatedAt, wantTime)
	}
	if cur.Path != path {
		t.Errorf("cursor path = %q, want %q", cur.Path, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Offset != info.Size() {
		t.Errorf("cursor offset = %d, want file size %d", cur.Offset, info.Size())
	}

	// Reading again with the returned cursor is a no-op, including the
	// duplicate response item that shares msg-assistant's id.
	again, curAgain, err := src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("second Read: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("second Read = %+v, want no duplicates", again)
	}
	if curAgain != cur {
		t.Fatalf("second cursor = %+v, want %+v", curAgain, cur)
	}
}

func TestCodexWaitsForCompleteTrailingLine(t *testing.T) {
	home := t.TempDir()
	session := "0199f0c1-1111-2222-3333-444444444444"
	path := filepath.Join(home, ".codex", "sessions", "2026", "02", "11", "rollout-2026-02-11T10-00-00-"+session+".jsonl")
	complete := `{"timestamp":"2026-02-11T10:00:00Z","type":"response_item","payload":{"type":"message","id":"msg-1","role":"user","content":[{"type":"input_text","text":"one"}]}}` + "\n"
	partial := `{"timestamp":"2026-02-11T10:00:01Z","type":"response_item","payload":{"type":"message","id":"msg-2","role":"assistant","content":[{"type":"output_text","text":"tw`
	rest := `o"}]}}` + "\n"
	writeFile(t, path, []byte(complete+partial))

	src, err := (&codexAdapter{home: home}).Open(context.Background(), RunRef{AgentSessionID: session})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "one" {
		t.Fatalf("first Read = %+v, want only the complete line", msgs)
	}
	if cur.Offset != int64(len(complete)) {
		t.Fatalf("cursor = %d, want %d", cur.Offset, len(complete))
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(rest); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Cursors are portable across source instances, which is how the
	// orchestrator resumes after a restart.
	msgs, cur, err = (&codexSource{path: path}).Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("second Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "two" || msgs[0].SourceKey != "codex:msg-2:text" {
		t.Fatalf("second Read = %+v, want the completed trailing record", msgs)
	}
	if want := int64(len(complete + partial + rest)); cur.Offset != want {
		t.Fatalf("cursor = %d, want %d", cur.Offset, want)
	}
}

func TestCodexUsage(t *testing.T) {
	home := t.TempDir()
	installCodexFixture(t, home, codexFixtureSession)

	src, err := (&codexAdapter{home: home}).Open(context.Background(), RunRef{AgentSessionID: codexFixtureSession})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Usage works before the first Read by scanning the rollout itself.
	usage, err := src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	// The model comes from the turn_context record; gpt-test has no list
	// price in the snapshot, so the cost stays zero.
	want := Usage{Input: 1200, Output: 120, Reasoning: 30, CacheRead: 800, CacheWrite: 10, Model: "gpt-test", ContextWindow: 200000}
	if totals(usage) != want {
		t.Fatalf("Usage = %+v, want %+v", usage, want)
	}
	// The newest call: its whole input (cached included) and its time.
	if last := usage.Last; last.Prompt != 400 || !last.At.Equal(time.Date(2026, 2, 10, 9, 0, 9, 0, time.UTC)) || last.CacheTTL != 0 {
		t.Fatalf("Last = %+v, want the 400-token call at 09:00:09 with no known cache lifetime", last)
	}

	// A Read in between changes nothing: Usage keeps its own scan.
	if _, _, err := src.Read(context.Background(), Cursor{}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	usage, err = src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage after Read: %v", err)
	}
	if totals(usage) != want {
		t.Fatalf("Usage after Read = %+v, want %+v", usage, want)
	}
}

func TestCodexUsageWithoutTokenCount(t *testing.T) {
	home := t.TempDir()
	session := "0199f0c1-5555-6666-7777-888888888888"
	path := filepath.Join(home, ".codex", "sessions", "2026", "02", "12", "rollout-2026-02-12T10-00-00-"+session+".jsonl")
	writeFile(t, path, []byte(`{"timestamp":"2026-02-12T10:00:00Z","type":"session_meta","payload":{"id":"`+session+`"}}`+"\n"))

	src := &codexSource{path: path}
	usage, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if usage != (Usage{}) {
		t.Fatalf("Usage = %+v, want zero", usage)
	}
}

func TestCodexMissingSessionIsNoTranscript(t *testing.T) {
	home := t.TempDir()
	src, err := (&codexAdapter{home: home}).Open(context.Background(), RunRef{AgentSessionID: "missing-session"})
	if src != nil || !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("Open = (%v, %v), want nil and ErrNoTranscript", src, err)
	}
}

func TestCodexDetectSearchesNewestFirstAndReadsSessionMeta(t *testing.T) {
	home := t.TempDir()
	session := "0199f0c1-9999-aaaa-bbbb-cccccccccccc"

	newer := filepath.Join(home, ".codex", "sessions", "2026", "02", "11", "rollout-without-id.jsonl")
	writeFile(t, newer, []byte(`{"type":"session_meta","payload":{"session_id":"`+session+`"}}`+"\n"))
	older := filepath.Join(home, ".codex", "sessions", "2026", "02", "10", "rollout-2026-02-10T09-00-00-"+session+".jsonl")
	writeFile(t, older, []byte(`{"type":"session_meta","payload":{"id":"`+session+`"}}`+"\n"))

	got, err := DetectCodexLog(home, "", session)
	if err != nil {
		t.Fatalf("DetectCodexLog: %v", err)
	}
	if got != newer {
		t.Fatalf("DetectCodexLog = %q, want newest match %q", got, newer)
	}
}

// A subagent's rollout carries its parent's session_id under its own id and
// sorts after the parent. Detection must still return the parent's own log,
// not the guardian's approval verdicts or a spawned agent's thread.
func TestCodexDetectSkipsSubagentRollouts(t *testing.T) {
	home := t.TempDir()
	day := filepath.Join(home, ".codex", "sessions", "2026", "12", "05")
	parent := "01a20000-0000-7000-8000-000000000002"
	guardian := "01a20000-0000-7000-8000-000000000003"
	spawned := "01a246ac-0000-7000-8000-000000000001"

	want := filepath.Join(day, "rollout-2026-12-05T15-45-57-"+parent+".jsonl")
	writeFile(t, want, []byte(`{"type":"session_meta","payload":{"session_id":"`+parent+`","id":"`+parent+`","source":"cli"}}`+"\n"))
	writeFile(t, filepath.Join(day, "rollout-2026-12-05T15-45-57-"+guardian+".jsonl"),
		[]byte(`{"type":"session_meta","payload":{"session_id":"`+parent+`","id":"`+guardian+`","parent_thread_id":"`+parent+`","source":{"subagent":{"other":"guardian"}},"thread_source":"guardian_review"}}`+"\n"))
	writeFile(t, filepath.Join(day, "rollout-2026-12-05T15-50-00-"+spawned+".jsonl"),
		[]byte(`{"type":"session_meta","payload":{"session_id":"`+parent+`","id":"`+spawned+`","parent_thread_id":"`+parent+`","source":{"subagent":{"thread_spawn":{"parent_thread_id":"`+parent+`"}}}}}`+"\n"))
	// A rollout whose name carries no id is still matched by its record,
	// but never through a parent's session_id.
	writeFile(t, filepath.Join(day, "rollout-without-id.jsonl"),
		[]byte(`{"type":"session_meta","payload":{"session_id":"`+parent+`","parent_thread_id":"`+parent+`"}}`+"\n"))

	got, err := DetectCodexLog(home, "", parent)
	if err != nil {
		t.Fatalf("DetectCodexLog: %v", err)
	}
	if got != want {
		t.Fatalf("DetectCodexLog = %q, want the parent's own rollout %q", got, want)
	}
}

// Codex keeps its sessions under $CODEX_HOME when that is set.
// The server's own home reads them there; a home Delta Agent names for another
// account (an agent user's view, a container home) keeps <home>/.codex, as
// that agent runs with its own environment.
func TestCodexHonoursCodexHome(t *testing.T) {
	home := t.TempDir()
	codexHome := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", codexHome)
	session := "0199f0c1-1111-2222-3333-444444444444"
	want := filepath.Join(codexHome, "sessions", "2026", "12", "17", "rollout-2026-12-17T09-00-00-"+session+".jsonl")
	writeFile(t, want, []byte(`{"type":"session_meta","payload":{"id":"`+session+`","cwd":"/tmp/demo","timestamp":"2026-12-17T09:00:00Z"}}`+"\n"+
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the parser."}]}}`+"\n"))

	for _, own := range []string{home, ""} {
		got, err := DetectCodexLog(own, "", session)
		if err != nil || got != want {
			t.Fatalf("DetectCodexLog(%q) = (%q, %v), want %q", own, got, err, want)
		}
	}
	found, path, err := FindCodexSessionByPrompt(home, "/tmp/demo", "Fix the parser.", time.Time{}, time.Time{})
	if err != nil || found != session || path != want {
		t.Fatalf("FindCodexSessionByPrompt = (%q, %q, %v), want (%q, %q)", found, path, err, session, want)
	}

	// Another account's home ignores this process's CODEX_HOME.
	other := t.TempDir()
	if got, err := DetectCodexLog(other, "", session); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("DetectCodexLog(other home) = (%q, %v), want ErrNoTranscript", got, err)
	}
	theirs := installCodexFixture(t, other, codexFixtureSession)
	if got, err := DetectCodexLog(other, "", codexFixtureSession); err != nil || got != theirs {
		t.Fatalf("DetectCodexLog(other home) = (%q, %v), want %q", got, err, theirs)
	}

	// A relative CODEX_HOME is not where Codex would write; ~/.codex is read.
	t.Setenv("CODEX_HOME", "relative/codex")
	if dir, err := CodexDir(home); err != nil || dir != filepath.Join(home, ".codex") {
		t.Fatalf("CodexDir with a relative CODEX_HOME = (%q, %v), want ~/.codex", dir, err)
	}
}

func TestFindCodexSessionByPrompt(t *testing.T) {
	home := t.TempDir()
	repo := "/tmp/demo"
	at := time.Date(2026, 2, 10, 9, 0, 0, 0, time.UTC)
	day := filepath.Join(home, ".codex", "sessions", "2026", "02", "10")
	writeRollout := func(name, session, cwd, prompt string, start time.Time) string {
		t.Helper()
		path := filepath.Join(day, name)
		writeFile(t, path, []byte(strings.Join([]string{
			`{"timestamp":"` + start.Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"` + session + `","cwd":"` + cwd + `","timestamp":"` + start.Format(time.RFC3339Nano) + `"}}`,
			`{"timestamp":"` + start.Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"msg-user","role":"user","content":[{"type":"input_text","text":"` + prompt + `"}]}}`,
		}, "\n")+"\n"))
		return path
	}

	first := writeRollout("rollout-2026-02-10T09-00-00-session-one.jsonl", "session-one", repo, "Fix the flaky test.", at)
	// A later attempt for the same brief, and a different checkout with the
	// same brief, must not win over the run's own earliest session.
	writeRollout("rollout-2026-02-10T09-05-00-session-two.jsonl", "session-two", repo, "Fix the flaky test.", at.Add(5*time.Minute))
	writeRollout("rollout-2026-02-10T08-55-00-other-repo.jsonl", "other-repo", "/tmp/other", "Fix the flaky test.", at.Add(-5*time.Minute))
	writeRollout("rollout-2026-02-10T09-10-00-other-brief.jsonl", "other-brief", repo, "Do something else.", at.Add(10*time.Minute))
	// Codex rewrites a resumed session as one gathered turn: AGENTS.md
	// instructions come first, the brief follows, and a follow-up can be
	// appended to it. The brief is still the run's own.
	compacted := filepath.Join(day, "rollout-2026-02-10T09-20-00-session-three.jsonl")
	writeFile(t, compacted, []byte(strings.Join([]string{
		`{"timestamp":"` + at.Add(20*time.Minute).Format(time.RFC3339Nano) + `","type":"session_meta","payload":{"id":"session-three","cwd":"` + repo + `","timestamp":"` + at.Add(20*time.Minute).Format(time.RFC3339Nano) + `"}}`,
		`{"timestamp":"` + at.Add(20*time.Minute).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"instructions","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for ` + repo + `\n\n<INSTRUCTIONS>\nkeep tests green\n</INSTRUCTIONS>"}]}}`,
		`{"timestamp":"` + at.Add(20*time.Minute).Format(time.RFC3339Nano) + `","type":"response_item","payload":{"type":"message","id":"brief","role":"user","content":[{"type":"input_text","text":"## Project agents\n\n## Task\nFix the flaky test.Is this task done?"}]}}`,
	}, "\n")+"\n"))

	session, got, err := FindCodexSessionByPrompt(home, repo, "Fix the flaky test.", at.Add(-time.Minute), time.Time{})
	if err != nil {
		t.Fatalf("FindCodexSessionByPrompt: %v", err)
	}
	if session != "session-one" || got != first {
		t.Fatalf("found (%q, %q), want (%q, %q)", session, got, "session-one", first)
	}

	// The time window keeps a later retry from being attributed to an earlier
	// run.
	session, got, err = FindCodexSessionByPrompt(home, repo, "Fix the flaky test.", at.Add(3*time.Minute), time.Time{})
	if err != nil {
		t.Fatalf("FindCodexSessionByPrompt after retry: %v", err)
	}
	if session != "session-two" {
		t.Fatalf("session after retry = %q, want session-two", session)
	}

	session, got, err = FindCodexSessionByPrompt(home, repo, "Fix the flaky test.", at.Add(19*time.Minute), time.Time{})
	if err != nil {
		t.Fatalf("FindCodexSessionByPrompt compacted: %v", err)
	}
	if session != "session-three" || got != compacted {
		t.Fatalf("compacted = (%q, %q), want (%q, %q)", session, got, "session-three", compacted)
	}

	if _, _, err := FindCodexSessionByPrompt(home, "/tmp/none", "Fix the flaky test.", at.Add(-time.Minute), time.Time{}); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("other checkout = %v, want ErrNoTranscript", err)
	}
	if _, _, err := FindCodexSessionByPrompt(home, repo, "Brief nobody sent.", at.Add(-time.Minute), time.Time{}); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("unknown brief = %v, want ErrNoTranscript", err)
	}
}
