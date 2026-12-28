package transcript

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const openCodeV2Session = "ses_v2fixture"

// installOpenCodeV2Fixture writes an OpenCode 2.3 database (session_v2 and
// session_message only) holding one session in dir, created at created.
func installOpenCodeV2Fixture(t *testing.T, home, dir string, created time.Time) *sql.DB {
	t.Helper()
	path := openCodeDBPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create opencode dir: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mustExec(t, db, `CREATE TABLE session_v2 (
		id text PRIMARY KEY, parent_id text, directory text NOT NULL,
		cost real DEFAULT 0 NOT NULL, tokens_input integer DEFAULT 0 NOT NULL,
		tokens_output integer DEFAULT 0 NOT NULL, tokens_reasoning integer DEFAULT 0 NOT NULL,
		tokens_cache_read integer DEFAULT 0 NOT NULL, tokens_cache_write integer DEFAULT 0 NOT NULL,
		model text, time_created integer NOT NULL)`)
	mustExec(t, db, `CREATE TABLE session_message (
		id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL,
		time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL)`)

	ms := created.UnixMilli()
	mustExec(t, db, `INSERT INTO session_v2 VALUES (?, NULL, ?, 0.5, 100, 40, 7, 30, 2, ?, ?)`,
		openCodeV2Session, dir, `{"id":"glm-5.3","providerID":"opencode-go"}`, ms)
	// A subagent session in the same directory must never be picked.
	mustExec(t, db, `INSERT INTO session_v2 VALUES ('ses_child', ?, ?, 0, 0, 0, 0, 0, 0, NULL, ?)`,
		openCodeV2Session, dir, ms)
	mustExec(t, db, `INSERT INTO session_message VALUES ('msg_child', 'ses_child', 'user', 1, ?, ?, ?)`,
		ms, ms, `{"text":"context\n\nfix the bug"}`)

	rows := []struct{ id, typ, data string }{
		{"msg_sys", "system", `{"text":"you are opencode"}`},
		{"msg_u1", "user", `{"text":"context\n\nfix the bug"}`},
		{"msg_a1", "assistant", `{"time":{"completed":5},"content":[
			{"type":"reasoning","text":"thinking it over"},
			{"type":"tool","name":"bash","state":{"status":"completed","input":{"command":"go test"},"content":[{"type":"text","text":"ok"}]}},
			{"type":"tool","name":"edit","state":{"status":"error","input":{"file":"x.go"},"error":{"type":"x","message":"no such file"}}},
			{"type":"text","text":"fixed"}]}`},
		{"msg_idle", "idle", `{}`},
		{"msg_c", "compaction", `{}`},
		{"msg_a2", "assistant", `{"time":{},"error":{"type":"api","message":"rate limited"},"content":[]}`},
		{"msg_a3", "assistant", `{"time":{},"error":{"type":"aborted","message":"stopped"},"content":[{"type":"text","text":"partial"}]}`},
		{"msg_a4", "assistant", `{"time":{},"content":[{"type":"text","text":"still streaming"}]}`},
		{"msg_u2", "user", `{"text":"after the stream"}`},
	}
	for i, r := range rows {
		mustExec(t, db, `INSERT INTO session_message VALUES (?, ?, ?, ?, ?, ?, ?)`,
			r.id, openCodeV2Session, r.typ, i+1, ms+int64(i), ms+int64(i), r.data)
	}
	return db
}

func TestOpenCodeV2ReadsWholeMessagesAndWaitsForStreams(t *testing.T) {
	home := t.TempDir()
	db := installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	src, err := (&opencodeAdapter{home: home}).Open(context.Background(), RunRef{
		AgentKind: AgentOpenCode, AgentSessionID: openCodeV2Session,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	if _, ok := src.(*opencodeV2Source); !ok {
		t.Fatalf("source = %T, want *opencodeV2Source", src)
	}

	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := []wantMessage{
		{model.RoleUser, model.KindText, "context\n\nfix the bug", "", "opencode:msg_u1:0:text"},
		{model.RoleAssistant, model.KindThinking, "thinking it over", "", "opencode:msg_a1:0:thinking"},
		{model.RoleAssistant, model.KindToolUse, `{"command":"go test"}`, "bash", "opencode:msg_a1:1:tool_use"},
		{model.RoleTool, model.KindToolResult, "ok", "bash", "opencode:msg_a1:1:tool_result"},
		{model.RoleAssistant, model.KindToolUse, `{"file":"x.go"}`, "edit", "opencode:msg_a1:2:tool_use"},
		{model.RoleTool, model.KindError, "no such file", "edit", "opencode:msg_a1:2:error"},
		{model.RoleAssistant, model.KindText, "fixed", "", "opencode:msg_a1:3:text"},
		{model.RoleSystem, model.KindStatus, "Context compacted", "", "opencode:msg_c:0:status"},
		{model.RoleSystem, model.KindError, "rate limited", "", "opencode:msg_a2:0:error"},
		{model.RoleAssistant, model.KindText, "partial", "", "opencode:msg_a3:0:text"},
	}
	assertMessages(t, msgs, want)
	if cur.Offset != 7 {
		t.Fatalf("cursor = %d, want 7 (stopped before the streaming row)", cur.Offset)
	}

	// Nothing new while the row streams; once it completes, it and the rows
	// after it are read.
	if more, again, err := src.Read(context.Background(), cur); err != nil || len(more) != 0 || again.Offset != 7 {
		t.Fatalf("re-read while streaming = %d msgs, cursor %d, %v", len(more), again.Offset, err)
	}
	mustExec(t, db, `UPDATE session_message SET data = ? WHERE id = 'msg_a4'`,
		`{"time":{"completed":9},"content":[{"type":"text","text":"done streaming"}]}`)
	more, cur, err := src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("Read after completion: %v", err)
	}
	assertMessages(t, more, []wantMessage{
		{model.RoleAssistant, model.KindText, "done streaming", "", "opencode:msg_a4:0:text"},
		{model.RoleUser, model.KindText, "after the stream", "", "opencode:msg_u2:0:text"},
	})
	if cur.Offset != 9 {
		t.Fatalf("cursor = %d, want 9", cur.Offset)
	}

	usage, err := src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if usage.Input != 100 || usage.Output != 40 || usage.Reasoning != 7 || usage.CacheRead != 30 ||
		usage.CacheWrite != 2 || usage.CostUSD != 0.5 || usage.Model == "" {
		t.Fatalf("usage = %+v", usage)
	}
}

// TestOpenCodeV24ReadsSessionParts follows OpenCode 2.4.3's storage (captured
// 2 Dec 2026): assistant rows keep "content":[] and their items live in
// session_part, one row per item in ordinal order.
func TestOpenCodeV24ReadsSessionParts(t *testing.T) {
	home := t.TempDir()
	db := installOpenCodeV2Fixture(t, home, "/repo", time.UnixMilli(1_000_000))
	mustExec(t, db, `DELETE FROM session_message WHERE session_id = ?`, openCodeV2Session)
	mustExec(t, db, `CREATE TABLE session_part (
		message_id text NOT NULL, session_id text NOT NULL, ordinal integer NOT NULL,
		type text NOT NULL, call_id text, time_created integer NOT NULL,
		time_updated integer NOT NULL, data text NOT NULL,
		CONSTRAINT session_part_pk PRIMARY KEY(message_id, ordinal))`)
	done := func(ms int) string {
		return fmt.Sprintf(`{"time":{"created":%d,"completed":%d},"agent":"build","content":[],"finish":"stop"}`, ms, ms+5)
	}
	msgs := []struct {
		id, typ string
		seq     int
		data    string
	}{
		{"msg_u1", "user", 4, `{"text":"run it","files":[]}`},
		{"msg_a1", "assistant", 7, done(10)},
		{"msg_a2", "assistant", 17, done(20)},
		{"msg_a3", "assistant", 27, `{"time":{"created":30},"content":[]}`},
		{"msg_bg", "synthetic", 40, `{"metadata":{"source":"shell","shellID":"sh_1","state":"completed"},"text":"<background-result>"}`},
		{"msg_idle", "idle", 43, `{"outcome":"succeeded"}`},
	}
	for _, m := range msgs {
		mustExec(t, db, `INSERT INTO session_message VALUES (?, ?, ?, ?, 1, 1, ?)`,
			m.id, openCodeV2Session, m.typ, m.seq, m.data)
	}
	parts := []struct {
		msg     string
		ordinal int
		typ     string
		data    string
	}{
		// Inserted out of order: ordinal decides.
		{"msg_a1", 1, "tool", `{"type":"tool","id":"call_1","name":"shell","executed":false,"state":{"status":"completed","input":{"command":"echo hi"},"content":[{"type":"text","text":"hi\n"}],"metadata":{"status":"completed","exit":0}}}`},
		{"msg_a1", 0, "text", `{"type":"text","text":"Running it."}`},
		{"msg_a2", 0, "tool", `{"type":"tool","id":"call_2","name":"read","state":{"status":"error","input":{"path":"nope.txt"},"error":{"type":"tool.execution","message":"File not found: nope.txt"}}}`},
		{"msg_a2", 1, "text", `{"type":"text","text":"DONE"}`},
		{"msg_a2", 2, "tool", `{"type":"tool","id":"call_3","name":"shell","state":{"status":"completed","input":{"command":"sleep 3","background":true},"content":[{"type":"text","text":"Command moved to the background (shell ID: sh_1)."}],"metadata":{"status":"running","shellID":"sh_1"}}}`},
		{"msg_a3", 0, "text", `{"type":"text","text":"still streaming"}`},
	}
	for _, p := range parts {
		mustExec(t, db, `INSERT INTO session_part VALUES (?, ?, ?, ?, NULL, 1, 1, ?)`,
			p.msg, openCodeV2Session, p.ordinal, p.typ, p.data)
	}

	src, err := (&opencodeAdapter{home: home}).Open(context.Background(), RunRef{
		AgentKind: AgentOpenCode, AgentSessionID: openCodeV2Session,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	got, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	assertMessages(t, got, []wantMessage{
		{model.RoleUser, model.KindText, "run it", "", "opencode:msg_u1:0:text"},
		{model.RoleAssistant, model.KindText, "Running it.", "", "opencode:msg_a1:0:text"},
		{model.RoleAssistant, model.KindToolUse, `{"command":"echo hi"}`, "shell", "opencode:msg_a1:1:tool_use"},
		{model.RoleTool, model.KindToolResult, "hi\n", "shell", "opencode:msg_a1:1:tool_result"},
		{model.RoleAssistant, model.KindToolUse, `{"path":"nope.txt"}`, "read", "opencode:msg_a2:0:tool_use"},
		{model.RoleTool, model.KindError, "File not found: nope.txt", "read", "opencode:msg_a2:0:error"},
		{model.RoleAssistant, model.KindText, "DONE", "", "opencode:msg_a2:1:text"},
		{model.RoleAssistant, model.KindToolUse, `{"command":"sleep 3","background":true}`, "shell", "opencode:msg_a2:2:tool_use"},
		{model.RoleTool, model.KindToolResult, "Command moved to the background (shell ID: sh_1).", "shell", "opencode:msg_a2:2:tool_result"},
	})
	if cur.Offset != 17 {
		t.Fatalf("cursor = %d, want 17 (stopped before the streaming row)", cur.Offset)
	}
	bg := src.(*opencodeV2Source).Background()
	if len(bg) != 1 || bg[0].ID != "sh_1" || bg[0].Command != "sleep 3" {
		t.Fatalf("background = %+v, want the running shell sh_1", bg)
	}

	mustExec(t, db, `UPDATE session_message SET data = ? WHERE id = 'msg_a3'`, done(30))
	mustExec(t, db, `UPDATE session_part SET data = ? WHERE message_id = 'msg_a3'`, `{"type":"text","text":"streamed"}`)
	got, cur, err = src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("Read after completion: %v", err)
	}
	assertMessages(t, got, []wantMessage{
		{model.RoleAssistant, model.KindText, "streamed", "", "opencode:msg_a3:0:text"},
	})
	if cur.Offset != 43 {
		t.Fatalf("cursor = %d, want 43", cur.Offset)
	}
	if bg := src.(*opencodeV2Source).Background(); len(bg) != 0 {
		t.Fatalf("background after the shell ended = %+v", bg)
	}
}

func TestOpenCodeWithContentKeepsInlineItems(t *testing.T) {
	data := `{"time":{"completed":1},"content":[{"type":"text","text":"inline"}]}`
	if got := opencodeWithContent(data, []json.RawMessage{json.RawMessage(`{"type":"text","text":"part"}`)}); got != data {
		t.Fatalf("inline content replaced: %s", got)
	}
}

func TestFindOpenCodeSessionByPrompt(t *testing.T) {
	home := t.TempDir()
	created := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	installOpenCodeV2Fixture(t, home, "/repo", created)

	id, err := FindOpenCodeSessionByPrompt(home, "/repo", "fix the bug", created.Add(-time.Minute), created.Add(time.Hour))
	if err != nil || id != openCodeV2Session {
		t.Fatalf("find = %q, %v; want %s", id, err, openCodeV2Session)
	}
	if id, err := FindOpenCodeSessionByPrompt(home, "/repo", "fix the bug", created.Add(-time.Minute), time.Time{}); err != nil || id != openCodeV2Session {
		t.Fatalf("open-ended find = %q, %v", id, err)
	}
	for name, tc := range map[string]struct {
		dir, prompt string
		from, until time.Time
	}{
		"other brief":     {"/repo", "write docs", created.Add(-time.Minute), time.Time{}},
		"other directory": {"/elsewhere", "fix the bug", created.Add(-time.Minute), time.Time{}},
		"started later":   {"/repo", "fix the bug", created.Add(time.Hour), time.Time{}},
		"ended before":    {"/repo", "fix the bug", created.Add(-time.Hour), created.Add(-time.Minute)},
	} {
		if id, err := FindOpenCodeSessionByPrompt(home, tc.dir, tc.prompt, tc.from, tc.until); !errors.Is(err, ErrNoTranscript) {
			t.Errorf("%s: find = %q, %v; want ErrNoTranscript", name, id, err)
		}
	}
}

func assertMessages(t *testing.T, got []model.Message, want []wantMessage) {
	t.Helper()
	if len(got) != len(want) {
		for i, m := range got {
			t.Logf("msg[%d] = %s/%s key=%s content=%q", i, m.Role, m.Kind, m.SourceKey, m.Content)
		}
		t.Fatalf("got %d messages, want %d", len(got), len(want))
	}
	for i, w := range want {
		m := got[i]
		if m.Role != w.role || m.Kind != w.kind || m.Content != w.content || m.ToolName != w.tool || m.SourceKey != w.key {
			t.Errorf("message %d = {%s %s %q tool=%q key=%q}, want {%s %s %q tool=%q key=%q}",
				i, m.Role, m.Kind, m.Content, m.ToolName, m.SourceKey, w.role, w.kind, w.content, w.tool, w.key)
		}
	}
}
