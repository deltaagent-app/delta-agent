package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAgentLogins(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	if _, err := s.GetAgentLogin(ctx, "claude", "default"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get before set = %v", err)
	}
	first := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r, err := s.SetAgentLogin(ctx, AgentLoginRecord{
		Kind: "claude", Account: "default", Method: "oauth_token", Sealed: "sealed-1", UpdatedAt: first,
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Method != "oauth_token" || r.Sealed != "sealed-1" || !r.CreatedAt.Equal(first) || !r.UpdatedAt.Equal(first) {
		t.Fatalf("set = %+v", r)
	}
	// A replacement keeps created_at and changes the rest.
	later := first.Add(time.Hour)
	r, err = s.SetAgentLogin(ctx, AgentLoginRecord{
		Kind: "claude", Account: "default", Method: "api_key", Sealed: "sealed-2", UpdatedAt: later,
	})
	if err != nil || r.Method != "api_key" || r.Sealed != "sealed-2" || !r.CreatedAt.Equal(first) || !r.UpdatedAt.Equal(later) {
		t.Fatalf("replace = %+v, %v", r, err)
	}
	if _, err := s.SetAgentLogin(ctx, AgentLoginRecord{Kind: "claude", Account: "cacct_1", Method: "oauth_token", Sealed: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetAgentLogin(ctx, AgentLoginRecord{Kind: "claude", Account: "x", Method: "oauth_token"}); err == nil {
		t.Fatal("a login without a sealed credential was stored")
	}
	list, err := s.ListAgentLogins(ctx)
	if err != nil || len(list) != 2 || list[0].Account != "cacct_1" || list[1].Account != "default" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := s.DeleteAgentLogin(ctx, "claude", "default"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteAgentLogin(ctx, "claude", "default"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}
