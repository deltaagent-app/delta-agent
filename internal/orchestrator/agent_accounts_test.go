package orchestrator

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

func accountByKey(accounts []model.AgentAccount, kind, account string) (model.AgentAccount, bool) {
	for _, a := range accounts {
		if a.Kind == kind && a.Account == account {
			return a, true
		}
	}
	return model.AgentAccount{}, false
}

func TestListAgentAccountsAndDefaults(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.OtherModels = []string{"claude", "codex"}
	})
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")

	accounts, err := o.ListAgentAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 6 {
		t.Fatalf("accounts = %+v, want 6", accounts)
	}
	checks := []struct {
		kind, account, label string
		kinds                []string
		def                  string
	}{
		{"claude", "default", "Default", []string{"claude", "opencode"}, "claude"},
		{"claude", work.ID, "Work", []string{"claude", "opencode"}, "claude"},
		{"codex", "", "ChatGPT", []string{"codex", "opencode"}, "codex"},
		{"opencode", "", "OpenCode Go", []string{"opencode", "claude", "codex"}, "opencode"},
		{"opencode", "mistral", "Mistral", []string{"opencode"}, "opencode"},
		{"opencode", "google", "Google Gemini", []string{"opencode"}, "opencode"},
	}
	for _, want := range checks {
		got, ok := accountByKey(accounts, want.kind, want.account)
		if !ok {
			t.Errorf("missing %s/%s", want.kind, want.account)
			continue
		}
		if got.Label != want.label || !slices.Equal(got.AgentKinds, want.kinds) || got.DefaultAgentKind != want.def {
			t.Errorf("%s/%s = %+v, want label %q kinds %v default %q",
				want.kind, want.account, got, want.label, want.kinds, want.def)
		}
		if got.UpdatedAt != nil {
			t.Errorf("%s/%s has updated_at before any default was chosen", want.kind, want.account)
		}
	}

	saved, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{
		Kind: "claude", Account: "", DefaultAgentKind: "opencode",
	})
	if err != nil || saved.Account != DefaultClaudeAccountID || saved.DefaultAgentKind != "opencode" ||
		saved.UpdatedAt == nil || !slices.Equal(saved.AgentKinds, []string{"claude", "opencode"}) {
		t.Fatalf("set claude default = %+v, %v", saved, err)
	}
	if _, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{
		Kind: "opencode", Account: "", DefaultAgentKind: "claude",
	}); err != nil {
		t.Fatal(err)
	}
	accounts, err = o.ListAgentAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := accountByKey(accounts, "claude", "default"); got.DefaultAgentKind != "opencode" || got.UpdatedAt == nil {
		t.Fatalf("claude default after save = %+v", got)
	}
	if got, _ := accountByKey(accounts, "opencode", ""); got.DefaultAgentKind != "claude" || got.UpdatedAt == nil {
		t.Fatalf("opencode default after save = %+v", got)
	}

	for name, in := range map[string]AgentAccountInput{
		"empty platform":       {Kind: "claude", Account: "default"},
		"empty kind":           {Account: "default", DefaultAgentKind: "claude"},
		"platform not allowed": {Kind: "claude", Account: "default", DefaultAgentKind: "codex"},
		"provider platform":    {Kind: "opencode", Account: "mistral", DefaultAgentKind: "claude"},
		"missing claude":       {Kind: "claude", Account: "cacct_gone", DefaultAgentKind: "claude"},
		"unknown opencode":     {Kind: "opencode", Account: "nope", DefaultAgentKind: "opencode"},
		"account on codex":     {Kind: "codex", Account: "work", DefaultAgentKind: "codex"},
		"agy disabled":         {Kind: "agy", DefaultAgentKind: "agy"},
		"unknown kind":         {Kind: "aider", DefaultAgentKind: "aider"},
	} {
		if _, err := o.SetAgentAccountDefault(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s = %v, want ErrInvalid", name, err)
		}
	}

	// Removing a Claude account removes its stored default too.
	if _, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{
		Kind: "claude", Account: work.ID, DefaultAgentKind: "opencode",
	}); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteClaudeAccount(ctx, work.ID); err != nil {
		t.Fatal(err)
	}
	stored, err := st.ListAgentAccountDefaults(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range stored {
		if row.Kind == "claude" && row.Account == work.ID {
			t.Fatalf("removed Claude account kept a default row: %+v", stored)
		}
	}
}

func TestListAgentAccountsFallsBackWhenDefaultDisabled(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Allowed, c.Agents.OtherModels = []string{"claude"}, []string{"claude", "codex"}
	})
	ctx := context.Background()
	at := time.Date(2026, time.December, 18, 10, 0, 0, 0, time.UTC)
	if err := st.SetAgentAccountDefault(ctx, model.AgentAccount{Kind: "claude", Account: "default", DefaultAgentKind: "codex"}, at); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAgentAccountDefault(ctx, model.AgentAccount{Kind: "codex", Account: "", DefaultAgentKind: "codex"}, at); err != nil {
		t.Fatal(err)
	}
	accounts, err := o.ListAgentAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Claude accounts and OpenCode Go (the latter on Claude) exist while only
	// Claude is allowed; the stored platform that is not one of its enabled
	// platforms falls back to the first.
	if len(accounts) != 2 {
		t.Fatalf("accounts = %+v", accounts)
	}
	claude, ok := accountByKey(accounts, "claude", "default")
	if !ok || !slices.Equal(claude.AgentKinds, []string{"claude"}) || claude.DefaultAgentKind != "claude" ||
		claude.UpdatedAt == nil {
		t.Fatalf("fallback claude account = %+v, present %v", claude, ok)
	}
	opencode, ok := accountByKey(accounts, "opencode", "")
	if !ok || !slices.Equal(opencode.AgentKinds, []string{"claude"}) || opencode.DefaultAgentKind != "claude" {
		t.Fatalf("opencode account on Claude = %+v, present %v", opencode, ok)
	}
	// A row for an account that is not enabled at all is ignored.
	if _, ok := accountByKey(accounts, "codex", ""); ok {
		t.Fatalf("codex listed while not allowed: %+v", accounts)
	}
}

// Without the Other models switch OpenCode Go's plan pays for OpenCode only,
// and an app's own plan is its only one.
func TestListAgentAccountsOtherModelsOff(t *testing.T) {
	for name, tc := range map[string]struct {
		allowed, other, want []string
	}{
		"no OpenCode":       {allowed: []string{"claude", "codex"}},
		"OpenCode":          {allowed: []string{"claude", "codex", "opencode"}, want: []string{"opencode"}},
		"one switch":        {allowed: []string{"claude", "codex", "opencode"}, other: []string{"codex"}, want: []string{"opencode", "codex"}},
		"switch of no plan": {allowed: []string{"codex"}, other: []string{"claude"}},
	} {
		o, _, _ := newPhase3Test(t, func(c *config.Config) {
			c.Agents.Allowed, c.Agents.OtherModels = tc.allowed, tc.other
		})
		accounts, err := o.ListAgentAccounts(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := accountByKey(accounts, "opencode", ""); !slices.Equal(got.AgentKinds, tc.want) {
			t.Errorf("%s: OpenCode Go runs on %v, want %v", name, got.AgentKinds, tc.want)
		}
	}
}

func TestListAgentAccountsOpenCodeClaudeAccounts(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Allowed = []string{"opencode"}
	})
	ctx := context.Background()
	work := addTestClaudeAccount(t, o, "Work")
	accounts, err := o.ListAgentAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	claudeDefault, ok := accountByKey(accounts, "claude", "default")
	if !ok || !slices.Equal(claudeDefault.AgentKinds, []string{"opencode"}) ||
		claudeDefault.DefaultAgentKind != "opencode" {
		t.Fatalf("claude default = %+v, present %v", claudeDefault, ok)
	}
	if workAccount, ok := accountByKey(accounts, "claude", work.ID); !ok ||
		!slices.Equal(workAccount.AgentKinds, []string{"opencode"}) {
		t.Fatalf("work account = %+v, present %v", workAccount, ok)
	}
	if _, ok := accountByKey(accounts, "opencode", "mistral"); !ok {
		t.Fatal("missing mistral while opencode is allowed")
	}
	if _, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{
		Kind: "claude", Account: work.ID, DefaultAgentKind: "claude",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("claude on opencode-only Claude account err = %v, want ErrInvalid", err)
	}
}

func TestListAgentAccountsCustomAgent(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Agents.Custom = []config.CustomAgent{{Kind: "goose", Label: "Goose", Binary: "goose"}}
	})
	ctx := context.Background()
	accounts, err := o.ListAgentAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	goose, ok := accountByKey(accounts, "goose", "")
	if !ok || goose.Label != "Goose" || !slices.Equal(goose.AgentKinds, []string{"goose"}) ||
		goose.DefaultAgentKind != "goose" {
		t.Fatalf("custom account = %+v, present %v", goose, ok)
	}
	if got, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{
		Kind: "goose", DefaultAgentKind: "goose",
	}); err != nil || got.DefaultAgentKind != "goose" {
		t.Fatalf("set custom default = %+v, %v", got, err)
	}
	if _, err := o.SetAgentAccountDefault(ctx, AgentAccountInput{
		Kind: "goose", DefaultAgentKind: "claude",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("custom platform override err = %v, want ErrInvalid", err)
	}
}
