package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// A stored token gets one end, which later boots keep, and is deleted once it
// passed. API keys and other agents' sign-ins stay.
func TestClaudeTokenRetirement(t *testing.T) {
	st, ctx := newTestStore(t), context.Background()
	hold := func(kind, account, method string) {
		t.Helper()
		if _, err := st.SetAgentLogin(ctx, AgentLoginRecord{Kind: kind, Account: account, Method: method, Sealed: "v1:x"}); err != nil {
			t.Fatal(err)
		}
	}
	ends := func() map[string]ClaudeTokenRetirement {
		t.Helper()
		m, err := st.ListClaudeTokenRetirements(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	retire := func(at time.Time) {
		t.Helper()
		if err := st.RetireClaudeTokens(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	hold("claude", "default", "oauth_token")
	hold("claude", "cacct_key", "api_key")
	hold("opencode", "mistral", "api_key")
	first := time.UnixMilli(1_800_000_000_000).UTC()
	retire(first)
	retire(first.Add(time.Hour))
	if m := ends(); len(m) != 1 || !m["default"].RetiresAt.Equal(first) || !m["default"].RemovedAt.IsZero() {
		t.Fatalf("ends = %+v", m)
	}

	if got, err := st.DeleteRetiredClaudeTokens(ctx, first.Add(-time.Millisecond)); err != nil || len(got) != 0 {
		t.Fatalf("before the end: %v %v", got, err)
	}
	if got, err := st.DeleteRetiredClaudeTokens(ctx, first); err != nil || !slices.Equal(got, []string{"default"}) {
		t.Fatalf("at the end: %v %v", got, err)
	}
	if _, err := st.GetAgentLogin(ctx, "claude", "default"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the token is still stored: %v", err)
	}
	for kind, account := range map[string]string{"claude": "cacct_key", "opencode": "mistral"} {
		if _, err := st.GetAgentLogin(ctx, kind, account); err != nil {
			t.Fatalf("%s %s went too: %v", kind, account, err)
		}
	}
	if m := ends(); !m["default"].RemovedAt.Equal(first) {
		t.Fatalf("removal not recorded: %+v", m)
	}
	if got, err := st.DeleteRetiredClaudeTokens(ctx, first.Add(time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("a second pass: %v %v", got, err)
	}

	// A restored backup holds the token again: it gets a new end.
	hold("claude", "default", "oauth_token")
	again := first.Add(48 * time.Hour)
	retire(again)
	if m := ends(); !m["default"].RetiresAt.Equal(again) || !m["default"].RemovedAt.IsZero() {
		t.Fatalf("after a restore: %+v", m)
	}

	// Another sign-in in its place is not deleted when the end passes.
	hold("claude", "default", "api_key")
	if got, err := st.DeleteRetiredClaudeTokens(ctx, again); err != nil || len(got) != 0 {
		t.Fatalf("an API key was deleted: %v %v", got, err)
	}
	if err := st.ForgetClaudeTokenRetirement(ctx, "default"); err != nil || len(ends()) != 0 {
		t.Fatalf("forget: %v %v", err, ends())
	}
	if err := st.EndClaudeToken(ctx, "default", again); err != nil || len(ends()) != 0 {
		t.Fatalf("end without a token: %v %v", err, ends())
	}
}
