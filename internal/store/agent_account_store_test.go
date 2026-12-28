package store

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestAgentAccountDefaultRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	at := time.Date(2026, time.December, 18, 9, 0, 0, 0, time.UTC)
	if err := s.SetAgentAccountDefault(ctx, model.AgentAccount{Kind: "claude", Account: "default", DefaultAgentKind: "claude"}, at); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentAccountDefault(ctx, model.AgentAccount{Kind: "claude", Account: "default", DefaultAgentKind: "opencode",
		DefaultModel: "claude-agent/claude-opus-5-6", DefaultEffort: "high"}, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentAccountDefault(ctx, model.AgentAccount{Kind: "codex", Account: "", DefaultAgentKind: "opencode"}, at); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAgentAccountDefault(ctx, model.AgentAccount{Kind: "codex", Account: "", DefaultAgentKind: " "}, at); err == nil {
		t.Fatal("empty platform stored")
	}
	list, err := s.ListAgentAccountDefaults(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if list[0].Kind != "claude" || list[0].Account != "default" ||
		list[0].DefaultAgentKind != "opencode" || list[0].DefaultModel != "claude-agent/claude-opus-5-6" ||
		list[0].DefaultEffort != "high" || list[0].UpdatedAt == nil ||
		!list[0].UpdatedAt.Equal(at.Add(time.Minute)) {
		t.Fatalf("claude default = %+v", list[0])
	}
	if list[1].Kind != "codex" || list[1].Account != "" || list[1].DefaultAgentKind != "opencode" {
		t.Fatalf("codex default = %+v", list[1])
	}
	if err := s.DeleteAgentAccountDefault(ctx, "claude", "default"); err != nil {
		t.Fatal(err)
	}
	// Deleting a missing row is not an error.
	if err := s.DeleteAgentAccountDefault(ctx, "claude", "default"); err != nil {
		t.Fatal(err)
	}
	list, err = s.ListAgentAccountDefaults(ctx)
	if err != nil || len(list) != 1 || list[0].Kind != "codex" {
		t.Fatalf("after delete = %+v, %v", list, err)
	}
}
