package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestHeldAgentLogins(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	cfg.Server.DB = filepath.Join(t.TempDir(), "delta-agent.db")
	if got := heldAgentLogins(ctx, cfg); len(got) != 0 {
		t.Fatalf("no database = %v", got)
	}
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{"default", "cacct_1"} {
		if _, err := st.SetAgentLogin(ctx, store.AgentLoginRecord{Kind: "claude", Account: account, Method: "oauth_token", Sealed: "v1:x"}); err != nil {
			t.Fatal(err)
		}
	}
	// A Mistral key held for OpenCode does not sign OpenCode itself in.
	if _, err := st.SetAgentLogin(ctx, store.AgentLoginRecord{Kind: "opencode", Account: "mistral", Method: "api_key", Sealed: "v1:x"}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if got := heldAgentLogins(ctx, cfg); got["claude"] != 2 || len(got) != 1 {
		t.Fatalf("held = %v", got)
	}
}

func TestContainerSignInCheck(t *testing.T) {
	home := t.TempDir()
	check := func(kind string, n int) health.Check {
		c, ok := containerSignInCheck(home, kind, n)
		if !ok {
			t.Fatalf("%s: no check", kind)
		}
		return c
	}
	if c := check("claude", 0); c.Status != health.Warn || c.Fix == nil || c.Fix.Link == "" ||
		!strings.Contains(c.Fix.Text, "Settings › Subscriptions › Advanced") || c.Fix.Command != "delta-agent container login claude" {
		t.Errorf("claude, none = %+v", c)
	}
	if c := check("codex", 0); c.Status != health.Warn || c.Fix == nil || c.Fix.Command != "delta-agent container login codex" || c.Fix.Link != "" {
		t.Errorf("codex, none = %+v", c)
	}
	if c := check("claude", 1); c.Status != health.Info || !strings.Contains(c.Summary, "1 account;") ||
		!strings.Contains(c.Summary, "not signed in inside the container") || c.ID != "container.claude.signed_in" {
		t.Errorf("claude, held for one, home not signed in = %+v", c)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := check("claude", 2); c.Status != health.OK || !strings.Contains(c.Summary, "2 accounts; an account without one uses the container home's") {
		t.Errorf("claude, held for two, home signed in = %+v", c)
	}
	if c := check("claude", 0); c.Status != health.OK || c.Summary != "container: claude is signed in" {
		t.Errorf("claude, home only = %+v", c)
	}
	if _, ok := containerSignInCheck(home, "aider", 0); ok {
		t.Errorf("unknown kind reported")
	}
}

func TestWithHeldSignIns(t *testing.T) {
	out := health.Check{Status: health.Warn, Summary: "Claude Code is not signed in for this user",
		Fix: &health.Fix{Text: "Sign Claude Code in, in a terminal", Command: "claude"}}
	if c := withHeldSignIns(out, 0); c.Status != health.Warn || c.Summary != out.Summary {
		t.Errorf("none held = %+v", c)
	}
	c := withHeldSignIns(out, 2)
	if c.Status != health.Info || !strings.HasPrefix(c.Summary, "Delta Agent holds the sign-in for 2 accounts; ") ||
		c.Fix.Link == "" || !strings.Contains(c.Fix.Text, "Settings › Subscriptions › Advanced") || c.Fix.Command != "claude" {
		t.Errorf("held, signed out = %+v", c)
	}
	in := health.Check{Status: health.OK, Summary: "Claude Code is signed in"}
	if c := withHeldSignIns(in, 1); c.Status != health.OK || c.Summary != "Claude Code is signed in; Delta Agent holds the sign-in for 1 account" {
		t.Errorf("held, signed in = %+v", c)
	}
}

// The held sign-ins' checks word their text for the panel exactly as the
// CLI prints it, the check's own summary and fix nested in the longer
// sentence; a summary without a message leaves the sentence English.
func TestHeldSignInMessages(t *testing.T) {
	same := func(name, english string, msg *i18n.Msg) {
		t.Helper()
		if msg == nil {
			t.Errorf("%s: %q has no message", name, english)
		} else if got := i18n.Render(msg); got != english {
			t.Errorf("%s: message renders %q, the English is %q", name, got, english)
		}
	}
	home := t.TempDir()
	for _, n := range []int{0, 1, 3} {
		c, ok := containerSignInCheck(home, "claude", n)
		if !ok {
			t.Fatalf("claude, %d held: no check", n)
		}
		same("title", c.Title, c.TitleMsg)
		same("summary", c.Summary, c.SummaryMsg)
		same("explain", c.Explain, c.ExplainMsg)
		same("fix", c.Fix.Text, c.Fix.TextMsg)
		same("link", c.Fix.LinkLabel, c.Fix.LinkLabelMsg)
	}

	base := health.Check{Status: health.Warn}
	base.Summary, base.SummaryMsg = msgInContainersSignedOut.Say(i18n.Args{"kind": "claude"})
	base.Fix = health.NewFix(msgInContainersFix, nil).WithCommand("claude")
	c := withHeldSignIns(base, 2)
	same("held summary", c.Summary, c.SummaryMsg)
	same("held explain", c.Explain, c.ExplainMsg)
	same("held fix", c.Fix.Text, c.Fix.TextMsg)
	if inner, ok := c.SummaryMsg.Params["summary"].(*i18n.Msg); !ok || inner.Code != "server.health.container.signedOut" {
		t.Errorf("held summary does not nest the check's own: %+v", c.SummaryMsg)
	}
	ok := health.Check{Status: health.OK}
	ok.Summary, ok.SummaryMsg = msgInContainersSignedIn.Say(i18n.Args{"kind": "codex"})
	c = withHeldSignIns(ok, 1)
	same("held, signed in", c.Summary, c.SummaryMsg)

	if c := withHeldSignIns(health.Check{Status: health.OK, Summary: "probe line"}, 1); c.SummaryMsg != nil ||
		c.Summary != "probe line; Delta Agent holds the sign-in for 1 account" {
		t.Errorf("an English summary = %q, %+v", c.Summary, c.SummaryMsg)
	}
}

// The sign-in commands take an account by its name or id.
func TestClaudeAccountRef(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	cfg.Server.DB = filepath.Join(t.TempDir(), "delta-agent.db")
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	for id, label := range map[string]string{"cacct_1": "Work", "cacct_2": "Twice", "cacct_3": "twice"} {
		if err := st.CreateClaudeAccount(ctx, model.ClaudeAccount{ID: id, Label: label, ConfigDir: "/srv/" + id}); err != nil {
			t.Fatal(err)
		}
	}
	_ = st.Close()
	for ref, want := range map[string]string{"": "", "Default": "", "work": "cacct_1", "cacct_2": "cacct_2", "cacct_elsewhere": "cacct_elsewhere"} {
		if got, err := claudeAccountRef(ctx, cfg, ref); err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", ref, got, err, want)
		}
	}
	for _, ref := range []string{"twice", "nobody", "../x", "$(id)"} {
		if got, err := claudeAccountRef(ctx, cfg, ref); err == nil {
			t.Errorf("%q = %q, want an error", ref, got)
		}
	}
}

// Doctor names each account with a stored token and the day it goes, and says
// nothing about an API key.
func TestClaudeTokenChecks(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	cfg.Server.DB = filepath.Join(t.TempDir(), "delta-agent.db")
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateClaudeAccount(ctx, model.ClaudeAccount{ID: "cacct_1", Label: "Work"}); err != nil {
		t.Fatal(err)
	}
	for account, method := range map[string]string{"default": model.LoginAPIKey, "cacct_1": model.LoginOAuthToken} {
		if _, err := st.SetAgentLogin(ctx, store.AgentLoginRecord{Kind: "claude", Account: account, Method: method, Sealed: "v1:x"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := claudeTokenChecks(ctx, cfg); len(got) != 1 || got[0].Status != health.Warn || !strings.Contains(got[0].Summary, "Work") {
		t.Fatalf("before the first start: %+v", got)
	}
	if err := st.RetireClaudeTokens(ctx, time.Date(2027, 2, 1, 12, 0, 0, 0, time.Local)); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	got := claudeTokenChecks(ctx, cfg)
	if len(got) != 1 || !strings.Contains(got[0].Summary, "2027-02-01") || got[0].Fix == nil || got[0].Fix.Link == "" {
		t.Fatalf("with an end: %+v", got)
	}
}
