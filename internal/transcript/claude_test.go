package transcript

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
)

type wantMessage struct {
	role    model.MessageRole
	kind    model.MessageKind
	content string
	tool    string
	key     string
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "claude", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create dir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func copyFixture(t *testing.T, dest, name string, mode os.FileMode) {
	t.Helper()
	writeFile(t, dest, readFixture(t, name))
	if err := os.Chmod(dest, mode); err != nil {
		t.Fatalf("chmod %s: %v", dest, err)
	}
}

func TestClaudeMapsBlocksAndIgnoresBookkeeping(t *testing.T) {
	home := t.TempDir()
	repo := "/home/user/dev/demo"
	session := "11111111-2222-3333-4444-555555555555"
	logPath := filepath.Join(home, ".claude", "projects", "-home-user-dev-demo", session+".jsonl")
	copyFixture(t, logPath, "session.jsonl", 0o644)

	reg := NewRegistry(Deps{HomeDir: home})
	src, err := reg.For(RunRef{AgentKind: AgentClaude, AgentSessionID: session, RepoPath: repo, PaneID: "pane-1"})
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })

	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	want := []wantMessage{
		{model.RoleUser, model.KindText, "Please fix the failing parser test.", "", "u-100:0"},
		{model.RoleAssistant, model.KindThinking, "The failure is in the parser.", "", "a-100:0"},
		{model.RoleAssistant, model.KindText, "I'll read the parser first.", "", "a-100:1"},
		{model.RoleAssistant, model.KindToolUse, `{"file_path":"/home/user/dev/demo/internal/parse/parse.go"}`, "Read", "a-100:2"},
		{model.RoleTool, model.KindToolResult, "package parse\n", "", "u-101:0"},
		{model.RoleAssistant, model.KindText, "The parser ignores blank lines.", "", "a-101:0"},
		{model.RoleAssistant, model.KindToolUse, `{"command":"go test ./...","timeout":120000}`, "Bash", "a-101:1"},
		{model.RoleTool, model.KindToolResult, `{"error":true,"content":"--- FAIL: TestParse (0.00s)\n"}`, "", "u-102:0"},
		{model.RoleTool, model.KindToolResult, `[{"type":"text","text":"structured payload"}]`, "", "u-102:1"},
		{model.RoleAssistant, model.KindText, "Found it: the test expected a trailing newline.", "", "a-102:2"},
		{model.RoleAssistant, model.KindText, "Fixed the trailing newline handling.", "", "a-103:0"},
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
		if m.Role != w.role || m.Kind != w.kind || m.Content != w.content || m.ToolName != w.tool || m.SourceKey != w.key {
			t.Errorf("message %d = {%s %s %q tool=%q key=%q}, want {%s %s %q tool=%q key=%q}",
				i, m.Role, m.Kind, m.Content, m.ToolName, m.SourceKey,
				w.role, w.kind, w.content, w.tool, w.key)
		}
		if m.RunID != "" || m.ID != "" || m.Seq != 0 || m.Partial {
			t.Errorf("message %d has orchestrator-owned fields set: %+v", i, m)
		}
		if m.CreatedAt.IsZero() {
			t.Errorf("message %d has zero CreatedAt", i)
		}
		if seen[m.SourceKey] {
			t.Errorf("duplicate SourceKey %q", m.SourceKey)
		}
		seen[m.SourceKey] = true
		if strings.Contains(strings.ToLower(m.Content), "ignored") {
			t.Errorf("message %d came from an ignored record type: %q", i, m.Content)
		}
	}

	wantTime := time.Date(2026, 2, 10, 9, 15, 0, 500_000_000, time.UTC)
	if !msgs[0].CreatedAt.Equal(wantTime) {
		t.Errorf("CreatedAt = %s, want %s", msgs[0].CreatedAt, wantTime)
	}
	if cur.Path != logPath {
		t.Errorf("cursor path = %q, want %q", cur.Path, logPath)
	}
	info, err := os.Stat(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Offset != info.Size() {
		t.Errorf("cursor offset = %d, want file size %d", cur.Offset, info.Size())
	}
}

func TestClaudeIncrementalReadsDoNotDuplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	first := `{"type":"user","uuid":"u-1","timestamp":"2026-02-10T11:00:00Z","message":{"role":"user","content":"one"}}` + "\n"
	second := `{"type":"assistant","uuid":"a-1","timestamp":"2026-02-10T11:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"two"}]}}` + "\n"
	writeFile(t, path, []byte(first))

	src := &claudeSource{path: path}
	ctx := context.Background()

	msgs, cur, err := src.Read(ctx, Cursor{})
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "one" {
		t.Fatalf("first Read = %+v, want one message", msgs)
	}
	if cur.Offset != int64(len(first)) {
		t.Fatalf("first cursor = %d, want %d", cur.Offset, len(first))
	}

	// Reading again with the advanced cursor must be a no-op.
	msgs, curAgain, err := src.Read(ctx, cur)
	if err != nil {
		t.Fatalf("second Read: %v", err)
	}
	if len(msgs) != 0 {
		t.Fatalf("second Read returned %d duplicate messages", len(msgs))
	}
	if curAgain.Offset != cur.Offset {
		t.Fatalf("second cursor = %d, want %d", curAgain.Offset, cur.Offset)
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(second); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Cursors are portable across source instances.
	msgs, cur, err = (&claudeSource{path: path}).Read(ctx, cur)
	if err != nil {
		t.Fatalf("third Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "two" || msgs[0].SourceKey != "a-1:0" {
		t.Fatalf("third Read = %+v, want the appended message", msgs)
	}
	if cur.Offset != int64(len(first)+len(second)) {
		t.Fatalf("third cursor = %d, want %d", cur.Offset, len(first)+len(second))
	}
}

func TestClaudeWaitsForCompleteTrailingLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	complete := `{"type":"user","uuid":"u-1","timestamp":"2026-02-10T12:00:00Z","message":{"role":"user","content":"complete"}}` + "\n"
	partial := `{"type":"assistant","uuid":"a-1","timestamp":"2026-02-10T12:00:01Z","message":{"role":"assistant","content":[{"type":"text","text":"late`
	rest := `"}]}}` + "\n"
	writeFile(t, path, []byte(complete+partial))

	src := &claudeSource{path: path}
	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "complete" {
		t.Fatalf("first Read = %+v, want only the complete line", msgs)
	}
	if cur.Offset != int64(len(complete)) {
		t.Fatalf("cursor = %d, want offset after the complete line (%d)", cur.Offset, len(complete))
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

	msgs, cur, err = src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("second Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "late" || msgs[0].SourceKey != "a-1:0" {
		t.Fatalf("second Read = %+v, want the completed trailing record", msgs)
	}
	if want := int64(len(complete + partial + rest)); cur.Offset != want {
		t.Fatalf("cursor = %d, want %d", cur.Offset, want)
	}
}

func TestClaudeRotationResetsAndReportsStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	first := `{"type":"user","uuid":"u-1","timestamp":"2026-02-10T13:00:00Z","message":{"role":"user","content":"before rotation"}}` + "\n"
	second := `{"type":"assistant","uuid":"a-1","timestamp":"2026-02-10T13:00:01Z","message":{"role":"assistant","content":"after rotation"}}` + "\n"
	writeFile(t, path, []byte(first+second))

	src := &claudeSource{path: path}
	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("initial Read: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("initial Read got %d messages, want 2", len(msgs))
	}
	oldOffset := cur.Offset

	// Simulate truncation to a shorter log.
	writeFile(t, path, []byte(first))
	msgs, cur, err = src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("Read after truncation: %v", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("rotation Read got %d messages, want one status message", len(msgs))
	}
	if msgs[0].Kind != model.KindStatus || msgs[0].Role != model.RoleSystem {
		t.Fatalf("rotation message = %s/%s, want system/status", msgs[0].Role, msgs[0].Kind)
	}
	if !strings.Contains(strings.ToLower(msgs[0].Content), "rotated") {
		t.Errorf("rotation status = %q, want it to mention rotation", msgs[0].Content)
	}
	if cur.Offset != 0 {
		t.Fatalf("cursor after rotation = %d, want 0", cur.Offset)
	}
	if oldOffset <= cur.Offset {
		t.Fatalf("test did not shrink the file: old offset %d, new offset %d", oldOffset, cur.Offset)
	}

	// The next read replays the truncated file from the start.
	msgs, cur, err = src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("Read after reset: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "before rotation" || msgs[0].SourceKey != "u-1:0" {
		t.Fatalf("replay = %+v, want the first record", msgs)
	}
	if cur.Offset != int64(len(first)) {
		t.Fatalf("replay cursor = %d, want %d", cur.Offset, len(first))
	}
}

func TestClaudeUsesLineHashWhenUUIDMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, readFixture(t, "no_uuid.jsonl"))

	src := &claudeSource{path: path}
	msgs, _, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("got %d messages, want 2", len(msgs))
	}
	base, ok := strings.CutSuffix(msgs[0].SourceKey, ":0")
	if !ok {
		t.Fatalf("first key = %q, want a hash plus :0", msgs[0].SourceKey)
	}
	if len(base) != 16 {
		t.Errorf("hash length = %d, want 16 hex chars (%q)", len(base), base)
	}
	if want := base + ":1"; msgs[1].SourceKey != want {
		t.Errorf("second key = %q, want %q", msgs[1].SourceKey, want)
	}
	if msgs[0].SourceKey == msgs[1].SourceKey {
		t.Error("block keys must differ")
	}
}

func TestDetectClaudeLogDirectSlug(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, ".claude", "projects", "-home-user-dev-x", "abcd-1234.jsonl")
	copyFixture(t, want, "session.jsonl", 0o644)

	got, err := DetectClaudeLog(home, "/home/user/dev/x", "abcd-1234")
	if err != nil {
		t.Fatalf("DetectClaudeLog: %v", err)
	}
	if got != want {
		t.Fatalf("DetectClaudeLog = %q, want %q", got, want)
	}

	// A second project with the same session id must not shadow the direct hit.
	copyFixture(t, filepath.Join(home, ".claude", "projects", "-somewhere-else", "abcd-1234.jsonl"), "session.jsonl", 0o644)
	got, err = DetectClaudeLog(home, "/home/user/dev/x", "abcd-1234")
	if err != nil {
		t.Fatalf("DetectClaudeLog with duplicate elsewhere: %v", err)
	}
	if got != want {
		t.Fatalf("DetectClaudeLog = %q, want direct path %q", got, want)
	}
}

func TestDetectClaudeLogInExplicitConfigDir(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), ".claude-work")
	want := filepath.Join(configDir, "projects", "-home-user-dev-x", "work-1234.jsonl")
	copyFixture(t, want, "session.jsonl", 0o644)

	got, err := DetectClaudeLogIn(configDir, "/home/user/dev/x", "work-1234")
	if err != nil {
		t.Fatalf("DetectClaudeLogIn: %v", err)
	}
	if got != want {
		t.Fatalf("DetectClaudeLogIn = %q, want %q", got, want)
	}

	// The adapter must use the run's account directory, not the home default.
	src, err := (&claudeAdapter{home: t.TempDir()}).Open(context.Background(), RunRef{
		AgentKind: AgentClaude, AgentSessionID: "work-1234", RepoPath: "/home/user/dev/x",
		ConfigDir: configDir,
	})
	if err != nil {
		t.Fatalf("Open with ConfigDir: %v", err)
	}
	if src == nil {
		t.Fatal("Open with ConfigDir returned no source")
	}
}

func TestDetectClaudeLogGlobFallback(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, ".claude", "projects", "-different-checkout", "session-9.jsonl")
	copyFixture(t, want, "session.jsonl", 0o644)

	got, err := DetectClaudeLog(home, "/home/user/dev/not-the-same", "session-9")
	if err != nil {
		t.Fatalf("DetectClaudeLog: %v", err)
	}
	if got != want {
		t.Fatalf("DetectClaudeLog = %q, want %q", got, want)
	}
}

func TestDetectClaudeLogErrors(t *testing.T) {
	home := t.TempDir()
	if _, err := DetectClaudeLog(home, "/repo", ""); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("empty session error = %v, want ErrNoTranscript", err)
	}
	if _, err := DetectClaudeLog(home, "/repo", "missing"); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("missing session error = %v, want ErrNoTranscript", err)
	}

	// Ambiguous session ids are rejected rather than guessed.
	copyFixture(t, filepath.Join(home, ".claude", "projects", "-one", "dup.jsonl"), "session.jsonl", 0o644)
	copyFixture(t, filepath.Join(home, ".claude", "projects", "-two", "dup.jsonl"), "session.jsonl", 0o644)
	if _, err := DetectClaudeLog(home, "/repo", "dup"); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("ambiguous session error = %v, want ErrNoTranscript", err)
	}
}

func TestClaudeOpenWithoutSession(t *testing.T) {
	src, err := (&claudeAdapter{home: t.TempDir()}).Open(context.Background(), RunRef{AgentKind: AgentClaude, RepoPath: "/repo"})
	if err == nil || src != nil {
		t.Fatalf("Open = (%v, %v), want nil source and an error", src, err)
	}
	if !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("error = %v, want ErrNoTranscript", err)
	}
}

func TestClaudeSourceReadMissingFileIsNoTranscript(t *testing.T) {
	src := &claudeSource{path: filepath.Join(t.TempDir(), "gone.jsonl")}
	_, _, err := src.Read(context.Background(), Cursor{})
	if !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("error = %v, want ErrNoTranscript", err)
	}
}

func TestClaudeSourceReadEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.jsonl")
	writeFile(t, path, nil)
	msgs, cur, err := (&claudeSource{path: path}).Read(context.Background(), Cursor{Offset: -5})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(msgs) != 0 || cur.Offset != 0 {
		t.Fatalf("Read = (%v, %+v), want no messages and offset 0", msgs, cur)
	}
}

func TestStatusMessageContentFormat(t *testing.T) {
	// Guard the human-readable strings the UI relies on: the English, and
	// the code the panel words it by.
	for _, tc := range []struct {
		m          i18n.Message
		text, code string
	}{
		{msgContextCompacted, "Context compacted", "server.status.contextCompacted"},
		{msgTranscriptRotated, "transcript rotated; resetting to start", "server.status.transcriptRotated"},
	} {
		msg := statusMessage(model.RoleSystem, tc.m, fmt.Sprintf("compact:%d", 3), time.Now())
		if msg.Content != tc.text || msg.Kind != model.KindStatus || msg.ContentMsg == nil ||
			msg.ContentMsg.Code != tc.code || len(msg.ContentMsg.Params) != 0 {
			t.Fatalf("status message = %+v", msg)
		}
	}
}

// claudeUsageRecord is one assistant record as Claude Code writes it: the
// usage of its API call, repeated on every content-block record of the call.
func claudeUsageRecord(uuid, msgID, modelID string, in, out, thinking, cacheRead, cacheWrite int64) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":%q,"requestId":"req_%s","message":{"id":%q,"role":"assistant","model":%q,"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d,"output_tokens_details":{"thinking_tokens":%d}},"content":[{"type":"text","text":"x"}]}}`+"\n",
		uuid, msgID, msgID, modelID, in, cacheWrite, cacheRead, out, thinking)
}

// unpricedClaude prices no Claude model, so a test of the token counts sees
// no cost but what its cost-state records carry.
var unpricedClaude = func() *pricing.Catalog {
	table, err := pricing.Parse([]byte(`{"openai":{"models":{"gpt-test":{"cost":{"input":1,"output":2}}}}}`))
	if err != nil {
		panic(err)
	}
	c := pricing.NewCatalog()
	c.Set(table)
	return c
}()

// tokenSource is a Claude source that prices no call.
func tokenSource(path string) *claudeSource {
	return &claudeSource{path: path, usage: claudeUsageTally{prices: unpricedClaude}}
}

// usageOf returns a source's cumulative totals; the last call is tested on
// its own.
func usageOf(t *testing.T, src *claudeSource) Usage {
	t.Helper()
	u, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	return totals(u)
}

// totals is u without its last call and context figures: the cumulative
// counters alone.
func totals(u Usage) Usage {
	u.Last = LastCall{}
	u.Context = nil
	return u
}

func TestClaudeUsageSumsEachAPICallOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	user := `{"type":"user","uuid":"u-1","message":{"role":"user","content":"next"}}` + "\n"
	writeFile(t, path, []byte(
		// Call 1: three content-block records. The first was written while
		// the response streamed, before output_tokens reached its total.
		claudeUsageRecord("a-1", "msg_1", "claude-opus-4-5", 2, 1, 0, 100, 50)+
			claudeUsageRecord("a-2", "msg_1", "claude-opus-4-5", 2, 30, 10, 100, 50)+
			claudeUsageRecord("a-3", "msg_1", "claude-opus-4-5", 2, 30, 10, 100, 50)+
			user+
			// Call 2.
			claudeUsageRecord("a-4", "msg_2", "claude-opus-4-5", 3, 40, 5, 150, 20)+
			// Claude Code's own error record: no usage worth counting, no model.
			`{"type":"assistant","uuid":"a-5","message":{"id":"syn-1","role":"assistant","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0},"content":[{"type":"text","text":"API Error"}]}}`+"\n"))

	want := Usage{Input: 5, Output: 70, Reasoning: 15, CacheRead: 250, CacheWrite: 70, Model: "claude-opus-4-5"}
	src := tokenSource(path)
	if got := usageOf(t, src); got != want {
		t.Fatalf("Usage = %+v, want %+v", got, want)
	}
	// Reading the conversation neither moves nor double counts the totals.
	if _, _, err := src.Read(context.Background(), Cursor{}); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got := usageOf(t, src); got != want {
		t.Fatalf("Usage after Read = %+v, want %+v", got, want)
	}
}

func TestClaudeUsageFallsBackToRequestID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	rec := func(uuid, req string, out int64) string {
		return fmt.Sprintf(`{"type":"assistant","uuid":%q,"requestId":%q,"message":{"role":"assistant","model":"claude-sonnet-4-5","usage":{"input_tokens":1,"output_tokens":%d}}}`+"\n", uuid, req, out)
	}
	writeFile(t, path, []byte(rec("a-1", "req_1", 5)+rec("a-2", "req_1", 5)+rec("a-3", "req_2", 7)))
	want := Usage{Input: 2, Output: 12, Model: "claude-sonnet-4-5"}
	if got := usageOf(t, tokenSource(path)); got != want {
		t.Fatalf("Usage = %+v, want %+v", got, want)
	}
}

func TestClaudeUsageIncludesSubagentLogs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess-1.jsonl")
	writeFile(t, path, []byte(claudeUsageRecord("a-1", "msg_main", "claude-opus-4-5", 2, 10, 0, 100, 40)))
	sub := filepath.Join(dir, "sess-1", "subagents")
	writeFile(t, filepath.Join(sub, "agent-a1.jsonl"), []byte(
		claudeUsageRecord("s-1", "msg_sub1", "claude-haiku-4-5", 1, 5, 0, 0, 30)+
			claudeUsageRecord("s-2", "msg_sub1", "claude-haiku-4-5", 1, 5, 0, 0, 30)))
	writeFile(t, filepath.Join(sub, "agent-a2.jsonl"), []byte(claudeUsageRecord("s-3", "msg_sub2", "claude-haiku-4-5", 1, 7, 0, 30, 2)))
	writeFile(t, filepath.Join(sub, "agent-a1.meta.json"), []byte(`{"usage":{"input_tokens":999}}`))

	src := tokenSource(path)
	want := Usage{Input: 4, Output: 22, CacheRead: 130, CacheWrite: 72, Model: "claude-opus-4-5"}
	if got := usageOf(t, src); got != want {
		t.Fatalf("Usage = %+v, want %+v", got, want)
	}

	// A subagent started later is picked up by the next scan.
	writeFile(t, filepath.Join(sub, "agent-a3.jsonl"), []byte(claudeUsageRecord("s-4", "msg_sub3", "claude-haiku-4-5", 1, 3, 0, 0, 0)))
	want.Input, want.Output = 5, 25
	if got := usageOf(t, src); got != want {
		t.Fatalf("Usage with new subagent = %+v, want %+v", got, want)
	}
}

func TestClaudeUsageScansAppendedRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, []byte(claudeUsageRecord("a-1", "msg_1", "claude-opus-4-5", 2, 10, 0, 100, 40)))
	src := tokenSource(path)
	if got := usageOf(t, src); got.Output != 10 {
		t.Fatalf("initial Usage = %+v, want output 10", got)
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	// More records of call 1 with the final output count, call 2, and the
	// first half of call 3, still being written.
	call3 := claudeUsageRecord("a-4", "msg_3", "claude-sonnet-4-5", 1, 100, 0, 0, 0)
	appended := claudeUsageRecord("a-2", "msg_1", "claude-opus-4-5", 2, 25, 0, 100, 40) +
		claudeUsageRecord("a-3", "msg_2", "claude-opus-4-5", 1, 5, 0, 140, 5) +
		call3[:len(call3)/2]
	if _, err := f.WriteString(appended); err != nil {
		t.Fatal(err)
	}
	want := Usage{Input: 3, Output: 30, CacheRead: 240, CacheWrite: 45, Model: "claude-opus-4-5"}
	if got := usageOf(t, src); got != want {
		t.Fatalf("Usage with partial line = %+v, want %+v", got, want)
	}

	if _, err := f.WriteString(call3[len(call3)/2:]); err != nil {
		t.Fatal(err)
	}
	want = Usage{Input: 4, Output: 130, CacheRead: 240, CacheWrite: 45, Model: "claude-sonnet-4-5"}
	if got := usageOf(t, src); got != want {
		t.Fatalf("Usage after completed line = %+v, want %+v", got, want)
	}
}

func TestClaudeUsageRestartsWhenLogShrinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, []byte(
		claudeUsageRecord("a-1", "msg_1", "claude-opus-4-5", 2, 10, 0, 100, 40)+
			claudeUsageRecord("a-2", "msg_2", "claude-opus-4-5", 2, 20, 0, 100, 40)))
	src := tokenSource(path)
	if got := usageOf(t, src); got.Output != 30 {
		t.Fatalf("initial Usage = %+v, want output 30", got)
	}
	writeFile(t, path, []byte(claudeUsageRecord("b-1", "msg_9", "claude-opus-4-5", 1, 4, 0, 0, 0)))
	want := Usage{Input: 1, Output: 4, Model: "claude-opus-4-5"}
	if got := usageOf(t, src); got != want {
		t.Fatalf("Usage after rewrite = %+v, want %+v", got, want)
	}
}

func TestClaudeUsageMissingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gone.jsonl")
	if _, err := (tokenSource(path)).Usage(context.Background()); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("Usage error = %v, want ErrNoTranscript", err)
	}
}

func TestScanCompleteLinesSkipsOversizeLines(t *testing.T) {
	long := strings.Repeat("x", 200<<10) // spans several reader buffers
	input := "short\n" + long + "\n" + "mid-" + strings.Repeat("y", 70<<10) + "\nlast\npartial"
	var got []string
	n, err := scanCompleteLines(context.Background(), strings.NewReader(input), 100<<10, func(line []byte) {
		got = append(got, string(line[:min(len(line), 4)]))
	})
	if err != nil {
		t.Fatalf("scanCompleteLines: %v", err)
	}
	if want := []string{"shor", "mid-", "last"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
	if want := int64(len(input) - len("partial")); n != want {
		t.Fatalf("consumed = %d, want %d", n, want)
	}
}

// claudeCostStateRecord is the cost-state record Claude Code appends on exit.
// The session title call runs on Haiku, so its tokens sit under a model of
// their own and are summed with the main model's.
func claudeCostStateRecord(cost float64, in, out, thinking, cacheRead, cacheWrite int64) string {
	return fmt.Sprintf(`{"type":"cost-state","sessionId":"sess-1","totalCostUSD":%g,"totalAPIDuration":1000,"modelUsage":{`+
		`"claude-haiku-4-5":{"inputTokens":100,"outputTokens":10,"thinkingTokens":0,"cacheReadInputTokens":0,"cacheCreationInputTokens":0,"costUSD":0.001},`+
		`"claude-opus-4-5":{"inputTokens":%d,"outputTokens":%d,"thinkingTokens":%d,"cacheReadInputTokens":%d,"cacheCreationInputTokens":%d,"costUSD":%g}},"hasUnknownModelCost":false}`+"\n",
		cost, in-100, out-10, thinking, cacheRead, cacheWrite, cost-0.001)
}

func exitUsageOf(t *testing.T, src *claudeSource) (Usage, bool) {
	t.Helper()
	u, closed, err := src.ExitUsage(context.Background())
	if err != nil {
		t.Fatalf("ExitUsage: %v", err)
	}
	return totals(u), closed
}

func appendFile(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeUsageTakesTheCostStateRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	// A tool result that quotes a cost-state record is not one.
	quoted := `{"type":"user","uuid":"u-2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"{\"type\":\"cost-state\",\"totalCostUSD\":99}"}]}}` + "\n"
	writeFile(t, path, []byte(
		claudeUsageRecord("a-1", "msg_1", "claude-opus-4-5", 2, 30, 10, 100, 50)+
			quoted+
			claudeUsageRecord("a-2", "msg_2", "claude-opus-4-5", 3, 40, 5, 150, 20)))
	src := tokenSource(path)
	u, closed := exitUsageOf(t, src)
	if want := (Usage{Input: 5, Output: 70, Reasoning: 15, CacheRead: 250, CacheWrite: 70, Model: "claude-opus-4-5"}); u != want || closed {
		t.Fatalf("before exit: ExitUsage = %+v, %v; want %+v, false", u, closed, want)
	}

	// On exit Claude Code records more than the calls of the conversation:
	// the title call, and summaries on the main model.
	appendFile(t, path, claudeCostStateRecord(0.75, 105, 90, 15, 300, 70))
	u, closed = exitUsageOf(t, src)
	want := Usage{Input: 105, Output: 90, Reasoning: 15, CacheRead: 300, CacheWrite: 70, CostUSD: 0.75, Model: "claude-opus-4-5"}
	if u != want || !closed {
		t.Fatalf("after exit: ExitUsage = %+v, %v; want %+v, true", u, closed, want)
	}
	// A fresh source reading the whole log agrees.
	if got := usageOf(t, tokenSource(path)); got != want {
		t.Fatalf("Usage from a full scan = %+v, want %+v", got, want)
	}
}

func TestClaudeUsageAddsCallsAfterTheCostStateRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess-1.jsonl")
	sub := filepath.Join(dir, "sess-1", "subagents")
	// The first process: one main call and a subagent, then its exit record.
	writeFile(t, path, []byte(
		claudeUsageRecordAt(time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC), "a-1", "msg_1", "claude-opus-4-5", 2, 30, 0, 100, 50)+
			claudeUsageRecordAt(time.Date(2026, 11, 20, 10, 5, 0, 0, time.UTC), "a-2", "msg_2", "claude-opus-4-5", 1, 10, 0, 100, 0)+
			claudeCostStateRecord(1.5, 110, 60, 0, 250, 60)))
	writeFile(t, filepath.Join(sub, "agent-old.jsonl"), []byte(
		claudeUsageRecordAt(time.Date(2026, 11, 20, 10, 1, 0, 0, time.UTC), "s-1", "msg_s1", "claude-opus-4-5", 1, 5, 0, 0, 10)))
	src := tokenSource(path)
	if u, closed := exitUsageOf(t, src); u.Output != 60 || u.CostUSD != 1.5 || !closed {
		t.Fatalf("after first exit: ExitUsage = %+v, %v; want output 60, cost 1.5, true", u, closed)
	}

	// The session is resumed: a main call and a new subagent's call.
	appendFile(t, path, claudeUsageRecordAt(time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC), "a-3", "msg_3", "claude-opus-4-5", 1, 20, 4, 300, 5))
	writeFile(t, filepath.Join(sub, "agent-new.jsonl"), []byte(
		claudeUsageRecordAt(time.Date(2026, 11, 21, 9, 1, 0, 0, time.UTC), "s-2", "msg_s2", "claude-haiku-4-5", 1, 7, 0, 40, 0)))
	u, closed := exitUsageOf(t, src)
	// The record plus the two later calls. The cost is still the record's.
	want := Usage{Input: 112, Output: 87, Reasoning: 4, CacheRead: 590, CacheWrite: 65, CostUSD: 1.5, Model: "claude-opus-4-5"}
	if u != want || closed {
		t.Fatalf("resumed: ExitUsage = %+v, %v; want %+v, false", u, closed, want)
	}
	// So does a fresh source, which scans the main log before the subagents.
	if got := usageOf(t, tokenSource(path)); got != want {
		t.Fatalf("resumed, full scan: Usage = %+v, want %+v", got, want)
	}

	// The resumed process exits; its record covers everything.
	appendFile(t, path, claudeCostStateRecord(2.25, 130, 100, 4, 600, 70))
	want = Usage{Input: 130, Output: 100, Reasoning: 4, CacheRead: 600, CacheWrite: 70, CostUSD: 2.25, Model: "claude-opus-4-5"}
	if u, closed := exitUsageOf(t, src); u != want || !closed {
		t.Fatalf("after second exit: ExitUsage = %+v, %v; want %+v, true", u, closed, want)
	}
}

func TestClaudeUsageKeepsTheCallSumAboveAStaleCostState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	// A killed process wrote no record, so the next process restored an older
	// total and its own record lacks the killed process's calls.
	writeFile(t, path, []byte(
		claudeUsageRecordAt(time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC), "a-1", "msg_1", "claude-opus-4-5", 2, 30, 0, 100, 50)+
			claudeUsageRecordAt(time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC), "a-2", "msg_2", "claude-opus-4-5", 1, 500, 0, 9000, 400)+
			claudeUsageRecordAt(time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC), "a-3", "msg_3", "claude-opus-4-5", 1, 20, 0, 200, 10)+
			claudeCostStateRecord(0.9, 160, 70, 0, 320, 70)))
	want := Usage{Input: 160, Output: 550, CacheRead: 9300, CacheWrite: 460, CostUSD: 0.9, Model: "claude-opus-4-5"}
	if u, closed := exitUsageOf(t, tokenSource(path)); u != want || !closed {
		t.Fatalf("ExitUsage = %+v, %v; want %+v, true", u, closed, want)
	}
}

func TestClaudeUsageWithoutUsageRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, []byte(`{"type":"user","uuid":"u-1","message":{"role":"user","content":"hello"}}`+"\n"))
	usage, err := (tokenSource(path)).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if usage != (Usage{}) {
		t.Fatalf("Usage = %+v, want zero", usage)
	}
}

func TestClaudeSkipsInjectedUserRecords(t *testing.T) {
	at := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	meta := []byte(`{"type":"user","uuid":"m1","isMeta":true,"timestamp":"2026-11-16T10:00:00Z","message":{"role":"user","content":[{"type":"text","text":"Base directory for this skill"}]}}`)
	if got := parseClaudeLine(meta, at); len(got) != 0 {
		t.Fatalf("meta record = %+v, want nothing", got)
	}
	compact := []byte(`{"type":"user","uuid":"c1","isCompactSummary":true,"timestamp":"2026-11-16T10:00:00Z","message":{"role":"user","content":"This session is being continued from a previous conversation"}}`)
	got := parseClaudeLine(compact, at)
	if len(got) != 1 || got[0].Kind != model.KindStatus || got[0].Role != model.RoleSystem || got[0].Content != "Context compacted" {
		t.Fatalf("compact summary = %+v, want one status message", got)
	}
}

func TestFindClaudeSessionByPrompt(t *testing.T) {
	cfg := t.TempDir()
	dir := filepath.Join(cfg, "projects", "-repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(id, ts, text string) {
		t.Helper()
		line := `{"type":"user","uuid":"u-` + id + `","timestamp":"` + ts + `","message":{"role":"user","content":"` + text + `"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("first", "2026-11-16T10:00:05Z", "context fix the bug")
	write("retry", "2026-11-16T10:05:05Z", "context fix the bug")
	write("other", "2026-11-16T10:00:01Z", "context something else")

	from := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	id, path, err := FindClaudeSessionByPrompt(cfg, "/repo", "fix the bug", from, time.Time{})
	if err != nil || id != "first" || path != filepath.Join(dir, "first.jsonl") {
		t.Fatalf("earliest match = %q %q %v, want first", id, path, err)
	}
	// The retry run started later: its own session is the earliest after it.
	if id, _, _ := FindClaudeSessionByPrompt(cfg, "/repo", "fix the bug", from.Add(4*time.Minute), time.Time{}); id != "retry" {
		t.Fatalf("retry match = %q, want retry", id)
	}
	if _, _, err := FindClaudeSessionByPrompt(cfg, "/repo", "fix the bug", from, from.Add(time.Second)); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("outside window err = %v, want ErrNoTranscript", err)
	}
	if _, _, err := FindClaudeSessionByPrompt(cfg, "/repo", "", from, time.Time{}); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("empty prompt err = %v, want ErrNoTranscript", err)
	}
}

// claudeUsageRecordAt is claudeUsageRecord with the record timestamp Claude
// Code writes on every line.
func claudeUsageRecordAt(at time.Time, uuid, msgID, modelID string, in, out, thinking, cacheRead, cacheWrite int64) string {
	rec := claudeUsageRecord(uuid, msgID, modelID, in, out, thinking, cacheRead, cacheWrite)
	return `{"timestamp":"` + at.UTC().Format("2006-01-02T15:04:05.000Z") + `",` + rec[1:]
}

func TestClaudeLogUsageCountsUpToCutoff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess-1.jsonl")
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	// Attempt 1 made calls 1 and 2 (call 2 straddles its end with a late
	// content block); attempt 2 resumed the session and made call 3.
	writeFile(t, path, []byte(
		// No timestamp: it cannot be placed, so it always counts.
		claudeUsageRecord("c-1", "msg_0", "claude-opus-4-5", 0, 1, 0, 0, 0)+
			claudeUsageRecordAt(t0, "a-1", "msg_1", "claude-opus-4-5", 2, 10, 0, 100, 40)+
			claudeUsageRecordAt(t0.Add(time.Minute), "a-2", "msg_2", "claude-opus-4-5", 3, 5, 0, 140, 0)+
			claudeUsageRecordAt(t0.Add(2*time.Minute), "a-3", "msg_2", "claude-opus-4-5", 3, 20, 0, 140, 0)+
			claudeUsageRecordAt(t0.Add(time.Hour), "b-1", "msg_3", "claude-sonnet-4-5", 1, 7, 0, 300, 9)))
	sub := filepath.Join(dir, "sess-1", "subagents")
	writeFile(t, filepath.Join(sub, "agent-a1.jsonl"), []byte(
		claudeUsageRecordAt(t0.Add(30*time.Second), "s-1", "msg_sub1", "claude-haiku-4-5", 1, 4, 0, 0, 30)+
			claudeUsageRecordAt(t0.Add(time.Hour+time.Second), "s-2", "msg_sub2", "claude-haiku-4-5", 1, 6, 0, 0, 0)))

	ctx := context.Background()
	end1 := t0.Add(90 * time.Second)
	got, _, err := ClaudeLogUsage(ctx, path, time.Time{}, end1, unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage(end of attempt 1): %v", err)
	}
	want := Usage{Input: 6, Output: 20, CacheRead: 240, CacheWrite: 70, Model: "claude-opus-4-5"}
	if totals(got) != want {
		t.Fatalf("usage at end of attempt 1 = %+v, want %+v", got, want)
	}

	got, _, err = ClaudeLogUsage(ctx, path, time.Time{}, time.Time{}, unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage(no cutoff): %v", err)
	}
	want = Usage{Input: 8, Output: 48, CacheRead: 540, CacheWrite: 79, Model: "claude-sonnet-4-5"}
	if totals(got) != want {
		t.Fatalf("whole-session usage = %+v, want %+v", got, want)
	}
	// A source reading the same log live reports the same total.
	if live := usageOf(t, tokenSource(path)); live != want {
		t.Fatalf("live Usage = %+v, want %+v", live, want)
	}
}

func TestClaudeLogUsageTakesTheCostStateUpToCutoff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sess-1.jsonl")
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	// Attempt 1 made call 1, whose last content block was written just after
	// the attempt's end, and exited; attempt 2 resumed, made call 2 and
	// exited. Neither cost-state record has a time of its own.
	writeFile(t, path, []byte(
		claudeUsageRecordAt(t0, "a-1", "msg_1", "claude-opus-4-5", 2, 30, 0, 100, 50)+
			claudeUsageRecordAt(t0.Add(2*time.Minute), "a-2", "msg_1", "claude-opus-4-5", 2, 35, 0, 100, 50)+
			claudeCostStateRecord(0.5, 110, 45, 0, 120, 50)+
			claudeUsageRecordAt(t0.Add(time.Hour), "b-1", "msg_2", "claude-opus-4-5", 1, 20, 0, 300, 5)+
			claudeCostStateRecord(0.9, 120, 70, 0, 430, 55)))

	ctx := context.Background()
	got, _, err := ClaudeLogUsage(ctx, path, time.Time{}, t0.Add(time.Minute), unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage(end of attempt 1): %v", err)
	}
	want := Usage{Input: 110, Output: 45, CacheRead: 120, CacheWrite: 50, CostUSD: 0.5, Model: "claude-opus-4-5"}
	if totals(got) != want {
		t.Fatalf("usage at end of attempt 1 = %+v, want %+v", got, want)
	}

	got, _, err = ClaudeLogUsage(ctx, path, time.Time{}, time.Time{}, unpricedClaude)
	if err != nil {
		t.Fatalf("ClaudeLogUsage(no cutoff): %v", err)
	}
	want = Usage{Input: 120, Output: 70, CacheRead: 430, CacheWrite: 55, CostUSD: 0.9, Model: "claude-opus-4-5"}
	if totals(got) != want {
		t.Fatalf("whole-session usage = %+v, want %+v", got, want)
	}
}

func TestClaudeLogUsageMissingLog(t *testing.T) {
	ctx := context.Background()
	if _, _, err := ClaudeLogUsage(ctx, filepath.Join(t.TempDir(), "gone.jsonl"), time.Time{}, time.Time{}, nil); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("ClaudeLogUsage(missing) error = %v, want ErrNoTranscript", err)
	}
	if _, _, err := ClaudeLogUsage(ctx, " ", time.Time{}, time.Time{}, nil); !errors.Is(err, ErrNoTranscript) {
		t.Fatalf("ClaudeLogUsage(empty path) error = %v, want ErrNoTranscript", err)
	}
}
