package transcript

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

func TestDeclarativeGeminiAdapterConversationAndUsage(t *testing.T) {
	home := t.TempDir()
	repo := "/work/demo"
	sessionID := "gem-session-1"

	spec, ok := agentadapter.Preset("gemini")
	if !ok {
		t.Fatal("missing gemini preset")
	}
	reg := NewRegistry(Deps{HomeDir: home})
	if err := reg.RegisterSpec(spec); err != nil {
		t.Fatalf("RegisterSpec: %v", err)
	}
	if !reg.Native("gemini") {
		t.Fatal("expected gemini to be registered as native")
	}

	logPath, err := agentadapter.ResolveTranscriptPath(spec.Transcript.PathTemplate, home, "", repo, sessionID)
	if err != nil {
		t.Fatalf("ResolveTranscriptPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"id":"m1","type":"user","content":"Fix the bug","timestamp":"2026-12-19T12:00:00Z"}
{"id":"m2","type":"gemini","content":"Running tests","toolCall":{"name":"run_shell","args":{"cmd":"go test"}},"model":"gemini-2.5-pro","tokens":{"input":100,"output":25,"cached":10},"timestamp":"2026-12-19T12:00:01Z"}
{"id":"m3","type":"gemini","content":"Done.","tokens":{"input":50,"output":15},"timestamp":"2026-12-19T12:00:02Z"}
`
	if err := os.WriteFile(logPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	ref := RunRef{AgentKind: "gemini", AgentSessionID: sessionID, RepoPath: repo}
	if got, found := reg.DetectLog(ref); !found || got != logPath {
		t.Fatalf("DetectLog = (%q, %v), want (%q, true)", got, found, logPath)
	}

	src, err := reg.For(ref)
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	defer src.Close()

	msgs, cur, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3", len(msgs))
	}
	if msgs[0].Role != model.RoleUser || msgs[0].Content != "Fix the bug" {
		t.Fatalf("msg[0] = %+v", msgs[0])
	}
	if msgs[1].Role != model.RoleAssistant || msgs[1].Kind != model.KindToolUse || msgs[1].ToolName != "run_shell" {
		t.Fatalf("msg[1] = %+v", msgs[1])
	}
	if msgs[2].Role != model.RoleAssistant || msgs[2].Content != "Done." {
		t.Fatalf("msg[2] = %+v", msgs[2])
	}

	ur, ok := src.(UsageReader)
	if !ok {
		t.Fatal("expected UsageReader")
	}
	u, err := ur.Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if u.Input != 150 || u.Output != 40 || u.CacheRead != 10 || u.Model != "gemini-2.5-pro" {
		t.Fatalf("unexpected usage: %+v", u)
	}

	// Incremental read yields nothing new.
	more, _, err := src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("second Read: %v", err)
	}
	if len(more) != 0 {
		t.Fatalf("expected 0 new messages, got %d", len(more))
	}

	// Append one line and verify tailing picks it up without repeating.
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"id":"m4","type":"gemini","content":"Verified.","timestamp":"2026-12-19T12:00:03Z"}` + "\n")
	_ = f.Close()

	more, _, err = src.Read(context.Background(), cur)
	if err != nil {
		t.Fatalf("third Read: %v", err)
	}
	if len(more) != 1 || more[0].Content != "Verified." {
		t.Fatalf("expected 1 appended message, got %+v", more)
	}

	// Prompt-based session discovery.
	foundSID, foundPath, err := reg.FindSessionByPrompt(RunRef{AgentKind: "gemini", RepoPath: repo}, "Fix the bug", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("FindSessionByPrompt: %v", err)
	}
	if foundSID != sessionID || foundPath != logPath {
		t.Fatalf("FindSessionByPrompt = (%q, %q), want (%q, %q)", foundSID, foundPath, sessionID, logPath)
	}
}
