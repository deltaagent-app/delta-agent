package transcript

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/model"
)

func TestACPTranscriptAdapter(t *testing.T) {
	home := t.TempDir()
	sessionID := "acp-ses-1"
	spec, ok := agentadapter.Preset("goose")
	if !ok {
		t.Fatal("missing goose preset")
	}
	reg := NewRegistry(Deps{HomeDir: home})
	if err := reg.RegisterSpec(spec); err != nil {
		t.Fatalf("RegisterSpec: %v", err)
	}

	logPath, err := ACPLogPath(home, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	el, err := acp.OpenEventLog(logPath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_ = el.Append(acp.LogEntry{Time: now, Type: "user", SessionID: sessionID, Text: "Add unit tests"})
	_ = el.Append(acp.LogEntry{
		Time:      now,
		Type:      "update",
		SessionID: sessionID,
		Update:    &acp.SessionUpdate{Type: acp.UpdateAgentThought, Content: &acp.ContentBlock{Type: "text", Text: "Inspecting code"}},
	})
	_ = el.Append(acp.LogEntry{
		Time:      now,
		Type:      "update",
		SessionID: sessionID,
		Update: &acp.SessionUpdate{
			Type:       acp.UpdateToolCall,
			ToolCallID: "tc-1",
			Title:      "Bash",
			Kind:       "execute",
			RawInput:   json.RawMessage(`{"command":"go test ./..."}`),
		},
	})
	_ = el.Append(acp.LogEntry{
		Time:      now,
		Type:      "permission_request",
		SessionID: sessionID,
		Permission: &acp.RequestPermissionParams{
			SessionID: sessionID,
			ToolCall:  acp.ToolCallSummary{ToolCallID: "tc-1", Title: "Bash", Kind: "execute"},
		},
	})
	_ = el.Append(acp.LogEntry{
		Time:              now,
		Type:              "permission_response",
		SessionID:         sessionID,
		PermissionOutcome: &acp.RequestPermissionOutcome{Outcome: acp.OutcomeSelected, OptionID: "allow_once"},
	})
	_ = el.Append(acp.LogEntry{
		Time:      now,
		Type:      "update",
		SessionID: sessionID,
		Update: &acp.SessionUpdate{
			Type:       acp.UpdateToolUpdate,
			ToolCallID: "tc-1",
			Status:     "completed",
			RawOutput:  json.RawMessage(`"PASS"`),
		},
	})
	_ = el.Append(acp.LogEntry{
		Time:      now,
		Type:      "update",
		SessionID: sessionID,
		Update:    &acp.SessionUpdate{Type: acp.UpdateAgentMessage, Content: &acp.ContentBlock{Type: "text", Text: "Tests pass."}},
	})
	_ = el.Append(acp.LogEntry{
		Time:      now,
		Type:      "usage",
		SessionID: sessionID,
		Model:     "claude-sonnet-4-5",
		Usage:     &acp.Usage{InputTokens: 200, OutputTokens: 80, CostUSD: 0.005},
	})
	_ = el.Close()

	src, err := reg.For(RunRef{AgentKind: "goose", AgentSessionID: sessionID})
	if err != nil {
		t.Fatalf("For: %v", err)
	}
	defer src.Close()

	msgs, _, err := src.Read(context.Background(), Cursor{})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(msgs) != 7 {
		t.Fatalf("got %d messages, want 7: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != model.RoleUser || msgs[1].Kind != model.KindThinking || msgs[2].Kind != model.KindToolUse ||
		msgs[3].Kind != model.KindStatus || msgs[4].Kind != model.KindStatus || msgs[5].Kind != model.KindToolResult ||
		msgs[6].Kind != model.KindText {
		t.Fatalf("unexpected message sequence: %+v", msgs)
	}
	u, err := src.(UsageReader).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage: %v", err)
	}
	if u.Input != 200 || u.Output != 80 || u.CostUSD != 0.005 || u.Model != "claude-sonnet-4-5" {
		t.Fatalf("unexpected usage: %+v", u)
	}
}
