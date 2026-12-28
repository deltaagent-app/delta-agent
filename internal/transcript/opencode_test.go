package transcript

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const openCodeFixtureSession = "ses_test"

func openCodeDBPath(home string) string {
	return filepath.Join(home, ".local", "share", "opencode", "opencode.db")
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("exec %q: %v", query, err)
	}
}

func createOpenCodeSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	statements := []string{
		`CREATE TABLE session (
			id TEXT PRIMARY KEY,
			model TEXT,
			cost REAL NOT NULL DEFAULT 0,
			tokens_input INTEGER NOT NULL DEFAULT 0,
			tokens_output INTEGER NOT NULL DEFAULT 0,
			tokens_reasoning INTEGER NOT NULL DEFAULT 0,
			tokens_cache_read INTEGER NOT NULL DEFAULT 0,
			tokens_cache_write INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE message (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			time_created INTEGER NOT NULL,
			data TEXT NOT NULL
		)`,
		`CREATE TABLE part (
			id TEXT PRIMARY KEY,
			message_id TEXT NOT NULL,
			session_id TEXT NOT NULL,
			time_created INTEGER NOT NULL,
			data TEXT NOT NULL
		)`,
	}
	for _, statement := range statements {
		mustExec(t, db, statement)
	}
}

func installOpenCodeFixture(t *testing.T, home, sessionID string) string {
	t.Helper()
	path := openCodeDBPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create opencode dir: %v", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	defer db.Close()

	createOpenCodeSchema(t, db)
	mustExec(t, db, `INSERT INTO session
		(id, model, cost, tokens_input, tokens_output, tokens_reasoning, tokens_cache_read, tokens_cache_write)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		sessionID, `{"id":"gpt-test","providerID":"acme"}`, 1.25, 100, 50, 10, 20, 5)

	mustExec(t, db, `INSERT INTO message (id, session_id, time_created, data) VALUES (?, ?, ?, ?)`,
		"m1", sessionID, 1000, `{"role":"user"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p1", "m1", sessionID, 1000, `{"type":"text","text":"hello"}`)

	mustExec(t, db, `INSERT INTO message (id, session_id, time_created, data) VALUES (?, ?, ?, ?)`,
		"m2", sessionID, 2000, `{"role":"assistant"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p2", "m2", sessionID, 2001, `{"type":"reasoning","text":"considering"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p3", "m2", sessionID, 2002, `{"type":"text","text":"answer"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p4", "m2", sessionID, 2003, `{"type":"tool","callID":"call_1","tool":"bash","state":{"status":"completed","input":{"command":"go test ./..."},"output":"ok\n2 tests"}}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p5", "m2", sessionID, 2004, `{"type":"tool","callID":"call_2","tool":"edit","state":{"status":"error","input":{"file":"x.go"},"error":"boom"}}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p6", "m2", sessionID, 2005, `{"type":"patch","hash":"abc","files":["x.go"],"diff":"--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p7", "m2", sessionID, 2006, `{"type":"step-start"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p8", "m2", sessionID, 2007, `{"type":"step-finish"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p9", "m2", sessionID, 2008, `{"type":"snapshot"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p10", "m2", sessionID, 2009, `{"type":"mystery","text":"ignored"}`)
	mustExec(t, db, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p11", "m2", sessionID, 2010, `{not json`)

	return path
}

func openCodeTestSource(t *testing.T, home, sessionID string) *opencodeSource {
	t.Helper()
	src, err := (&opencodeAdapter{home: home}).Open(context.Background(), RunRef{
		AgentKind:      AgentOpenCode,
		AgentSessionID: sessionID,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = src.Close() })
	typed, ok := src.(*opencodeSource)
	if !ok {
		t.Fatalf("source = %T, want *opencodeSource", src)
	}
	return typed
}

func TestOpenCodeMapsPartsAndCursor(t *testing.T) {
	home := t.TempDir()
	path := installOpenCodeFixture(t, home, openCodeFixtureSession)
	src := openCodeTestSource(t, home, openCodeFixtureSession)

	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	want := []wantMessage{
		{model.RoleUser, model.KindText, "hello", "", "opencode:p1:text"},
		{model.RoleAssistant, model.KindThinking, "considering", "", "opencode:p2:thinking"},
		{model.RoleAssistant, model.KindText, "answer", "", "opencode:p3:text"},
		{model.RoleAssistant, model.KindToolUse, `{"command":"go test ./..."}`, "bash", "opencode:p4:tool_use"},
		{model.RoleTool, model.KindToolResult, "ok\n2 tests", "bash", "opencode:p4:tool_result"},
		{model.RoleAssistant, model.KindToolUse, `{"file":"x.go"}`, "edit", "opencode:p5:tool_use"},
		{model.RoleTool, model.KindError, "boom", "edit", "opencode:p5:error"},
		{model.RoleAssistant, model.KindDiff, "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n", "", "opencode:p6:diff"},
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
		if seen[m.SourceKey] {
			t.Errorf("duplicate SourceKey %q", m.SourceKey)
		}
		seen[m.SourceKey] = true
	}

	if cur.Path != path || cur.Offset != 2000 {
		t.Fatalf("cursor = %+v, want path %s offset 2000", cur, path)
	}
	wantTime := time.UnixMilli(1000).UTC()
	if !msgs[0].CreatedAt.Equal(wantTime) {
		t.Fatalf("CreatedAt = %s, want %s", msgs[0].CreatedAt, wantTime)
	}

	// A new part on the boundary message is visible without advancing past it,
	// and the already-seen parts are not re-emitted.
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	defer writer.Close()
	mustExec(t, writer, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p12", "m2", openCodeFixtureSession, 2011, `{"type":"text","text":"late part"}`)

	msgs, cur, err = src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("boundary Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "late part" || msgs[0].SourceKey != "opencode:p12:text" {
		t.Fatalf("boundary Read = %+v, want only the appended part", msgs)
	}
	if cur.Offset != 2000 {
		t.Fatalf("boundary cursor = %+v, want unix millis 2000", cur)
	}

	// A fresh source starts at the boundary timestamp and re-reads the newest
	// message. Every repeated key is one the store already dedupes, and later
	// parts are never lost.
	fresh := openCodeTestSource(t, home, openCodeFixtureSession)
	replayed, freshCur, err := fresh.Read(context.Background(), Cursor{Path: path, Offset: 2000})
	if err != nil {
		t.Fatalf("fresh Read: %v", err)
	}
	for _, m := range replayed {
		if !seen[m.SourceKey] && m.SourceKey != "opencode:p12:text" {
			t.Fatalf("fresh Read emitted an unknown key: %+v", m)
		}
	}
	if freshCur.Offset != 2000 {
		t.Fatalf("fresh cursor = %+v, want 2000", freshCur)
	}

	mustExec(t, writer, `INSERT INTO message (id, session_id, time_created, data) VALUES (?, ?, ?, ?)`,
		"m3", openCodeFixtureSession, 3000, `{"role":"assistant"}`)
	mustExec(t, writer, `INSERT INTO part (id, message_id, session_id, time_created, data) VALUES (?, ?, ?, ?, ?)`,
		"p13", "m3", openCodeFixtureSession, 3001, `{"type":"text","text":"next turn"}`)

	msgs, cur, err = src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("next Read: %v", err)
	}
	if len(msgs) != 1 || msgs[0].Content != "next turn" || msgs[0].SourceKey != "opencode:p13:text" {
		t.Fatalf("next Read = %+v, want the new message", msgs)
	}
	if cur.Offset != 3000 {
		t.Fatalf("next cursor = %+v, want 3000", cur)
	}
}

func TestOpenCodeUsage(t *testing.T) {
	home := t.TempDir()
	installOpenCodeFixture(t, home, openCodeFixtureSession)
	src := openCodeTestSource(t, home, openCodeFixtureSession)

	usage, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	want := Usage{
		Input:      100,
		Output:     50,
		Reasoning:  10,
		CacheRead:  20,
		CacheWrite: 5,
		CostUSD:    1.25,
		Model:      "acme/gpt-test",
	}
	if usage != want {
		t.Fatalf("Usage = %+v, want %+v", usage, want)
	}
}

func TestOpenCodeMissingSchemaIsNoTranscript(t *testing.T) {
	cases := []struct {
		name   string
		schema []string
	}{
		{
			name: "missing part",
			schema: []string{
				`CREATE TABLE session (id TEXT PRIMARY KEY)`,
				`CREATE TABLE message (id TEXT PRIMARY KEY)`,
			},
		},
		{
			name:   "missing everything",
			schema: []string{`CREATE TABLE unrelated (id TEXT PRIMARY KEY)`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			path := openCodeDBPath(home)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range tc.schema {
				mustExec(t, db, statement)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			src, err := (&opencodeAdapter{home: home}).Open(context.Background(), RunRef{AgentSessionID: openCodeFixtureSession})
			if src != nil || !errors.Is(err, ErrNoTranscript) {
				t.Fatalf("Open = (%v, %v), want nil and ErrNoTranscript", src, err)
			}
		})
	}
}

func TestOpenCodeCorruptOrMissingDBIsNoTranscript(t *testing.T) {
	t.Run("corrupt", func(t *testing.T) {
		home := t.TempDir()
		path := openCodeDBPath(home)
		writeFile(t, path, []byte("not a sqlite database"))
		src, err := (&opencodeAdapter{home: home}).Open(context.Background(), RunRef{AgentSessionID: openCodeFixtureSession})
		if src != nil || !errors.Is(err, ErrNoTranscript) {
			t.Fatalf("Open = (%v, %v), want nil and ErrNoTranscript", src, err)
		}
	})

	t.Run("missing", func(t *testing.T) {
		src, err := (&opencodeAdapter{home: t.TempDir()}).Open(context.Background(), RunRef{AgentSessionID: openCodeFixtureSession})
		if src != nil || !errors.Is(err, ErrNoTranscript) {
			t.Fatalf("Open = (%v, %v), want nil and ErrNoTranscript", src, err)
		}
	})
}

func TestOpenCodeOpensReadOnly(t *testing.T) {
	home := t.TempDir()
	installOpenCodeFixture(t, home, openCodeFixtureSession)
	src := openCodeTestSource(t, home, openCodeFixtureSession)

	if _, err := src.db.ExecContext(context.Background(), `CREATE TABLE write_probe (x INTEGER)`); err == nil {
		t.Fatal("write through the transcript source succeeded, want a read-only error")
	}
	if _, err := src.db.ExecContext(context.Background(), `UPDATE session SET cost = 0`); err == nil {
		t.Fatal("update through the transcript source succeeded, want a read-only error")
	}
	if _, err := src.Usage(context.Background()); err != nil {
		t.Fatalf("Usage after rejected writes: %v", err)
	}
}

func TestOpenCodeUsageWithoutSessionRow(t *testing.T) {
	home := t.TempDir()
	installOpenCodeFixture(t, home, openCodeFixtureSession)
	src := openCodeTestSource(t, home, openCodeFixtureSession)

	// Point the source at a different id without reopening: the row is simply
	// absent, which is not an error.
	src.sessionID = "ses_missing"
	usage, err := src.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if usage != (Usage{}) {
		t.Fatalf("Usage = %+v, want zero", usage)
	}
}

func TestOpenCodeModelName(t *testing.T) {
	cases := map[string]string{
		`{"id":"mimo-v2.6-pro","providerID":"opencode-go"}`:    "opencode-go/mimo-v2.6-pro",
		`{"providerID":"anthropic","modelID":"claude-sonnet"}`: "anthropic/claude-sonnet",
		`{"id":"glm-5.3"}`: "glm-5.3",
		`"plain-model"`:    "plain-model",
		``:                 "",
	}
	for raw, want := range cases {
		if got := opencodeModelName(raw); got != want {
			t.Errorf("opencodeModelName(%q) = %q, want %q", raw, got, want)
		}
	}
}
