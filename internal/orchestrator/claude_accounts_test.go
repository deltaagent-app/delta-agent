package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Several Claude accounts may share one config directory, including the
// default ~/.claude, so stored sign-ins serve a directory with no local
// sign-in of its own.
func TestCreateClaudeAccountAllowsSharedConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	shared := filepath.Join(home, ".claude")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	first, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: shared})
	if err != nil {
		t.Fatalf("share the default config dir: %v", err)
	}
	second, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Personal", ConfigDir: "~/.claude"})
	if err != nil {
		t.Fatalf("share an existing account's config dir: %v", err)
	}
	if first.ConfigDir != shared || second.ConfigDir != shared || first.ID == second.ID {
		t.Fatalf("accounts = %+v, %+v, want distinct accounts in %q", first, second, shared)
	}
	accounts, err := o.ListClaudeAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, account := range accounts {
		seen[account.ID] = true
	}
	if len(accounts) != 3 || !accounts[0].Default || !seen[first.ID] || !seen[second.ID] {
		t.Fatalf("list = %+v, want default, Work and Personal", accounts)
	}
}

func TestRunAgentEnvSelectsClaudeAccount(t *testing.T) {
	o := &Orchestrator{}
	env := o.runAgentEnv(
		model.Task{AgentConfigDir: "/accounts/work"},
		model.Run{AgentKind: transcript.AgentClaude}, "",
	)
	if got := env["CLAUDE_CONFIG_DIR"]; got != "/accounts/work" {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q", got)
	}

	if env := o.runAgentEnv(model.Task{}, model.Run{AgentKind: transcript.AgentCodex}, ""); env["CLAUDE_CONFIG_DIR"] != "" {
		t.Fatalf("codex env = %v, want no CLAUDE_CONFIG_DIR", env)
	}

}

// The default account runs without CLAUDE_CONFIG_DIR, so Claude Code keeps
// reading ~/.claude.json (MCP servers, folder trust, history) instead of
// ~/.claude/.claude.json. Its transcript still lands in ~/.claude/projects,
// where the stored AgentConfigDir points the lookup.
func TestRunAgentEnvLeavesDefaultClaudeAccountUnset(t *testing.T) {
	o := &Orchestrator{}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	def := filepath.Join(home, ".claude")
	claude := model.Run{AgentKind: transcript.AgentClaude}

	for name, task := range map[string]model.Task{
		"stored default dir":  {AgentConfigDir: def},
		"unclean default dir": {AgentConfigDir: def + "/"},
		"pre-account row":     {},
	} {
		env := o.runAgentEnv(task, claude, "")
		if v, ok := env["CLAUDE_CONFIG_DIR"]; ok {
			t.Errorf("%s: CLAUDE_CONFIG_DIR = %q, want unset", name, v)
		}
	}

	// A server that itself runs with CLAUDE_CONFIG_DIR=~/.claude keeps its
	// global config there, so default runs get the same value.
	for _, own := range []string{def, "~/.claude", def + "/"} {
		t.Setenv("CLAUDE_CONFIG_DIR", own)
		if got := o.runAgentEnv(model.Task{AgentConfigDir: def}, claude, "")["CLAUDE_CONFIG_DIR"]; got != def {
			t.Errorf("server CLAUDE_CONFIG_DIR=%q: got %q, want %q", own, got, def)
		}
	}

	// A server value naming another directory (typically inherited from the
	// Claude session that started the server) must not move default runs onto
	// that account, and never overrides an added account's directory.
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude-other"))
	if v, ok := o.runAgentEnv(model.Task{AgentConfigDir: def}, claude, "")["CLAUDE_CONFIG_DIR"]; ok {
		t.Errorf("foreign server CLAUDE_CONFIG_DIR leaked into default run: %q", v)
	}
	if got := o.runAgentEnv(model.Task{AgentConfigDir: "/accounts/work"}, claude, "")["CLAUDE_CONFIG_DIR"]; got != "/accounts/work" {
		t.Errorf("added account CLAUDE_CONFIG_DIR = %q", got)
	}

	// Transcript lookup for the default account still resolves ~/.claude.
	slugDir := filepath.Join(def, "projects", "-repo")
	if err := os.MkdirAll(slugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(slugDir, "sess-1.jsonl")
	if err := os.WriteFile(log, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ref := transcript.RunRef{AgentKind: transcript.AgentClaude, AgentSessionID: "sess-1", RepoPath: "/repo", ConfigDir: def}
	if got := selectedClaudeDir(ref); got != def {
		t.Errorf("selectedClaudeDir = %q, want %q", got, def)
	}
	if got, err := transcript.DetectClaudeLogIn(selectedClaudeDir(transcript.RunRef{}), "/repo", "sess-1"); err != nil || got != log {
		t.Errorf("default-account log = %q, %v; want %q", got, err, log)
	}
}

// Every agent kind gets the API coordinates the automation skill relies on and
// the run's own token, never the operator's.
func TestRunAgentEnvCarriesPlatformAPI(t *testing.T) {
	o := &Orchestrator{}
	setConfig(o, func(c *config.Config) {
		c.Server.Addr = "0.0.0.0:8789"
		c.Server.Token = "s3cret"
	})
	task := model.Task{ID: "tsk_a", ProjectID: "prj_a"}
	for _, kind := range []string{transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode} {
		env := o.runAgentEnv(task, model.Run{AgentKind: kind}, "plt_run_abc")
		want := map[string]string{
			"DELTA_AGENT_URL":        "http://127.0.0.1:8789",
			"DELTA_AGENT_TOKEN":      "plt_run_abc",
			"DELTA_AGENT_PROJECT_ID": "prj_a",
			"DELTA_AGENT_TASK_ID":    "tsk_a",
		}
		for k, v := range want {
			if env[k] != v {
				t.Errorf("%s: %s = %q, want %q", kind, k, env[k], v)
			}
		}
	}

	setConfig(o, func(c *config.Config) {
		c.Server.Addr = "[::1]:9000"
		c.Server.Token = ""
	})
	env := o.runAgentEnv(model.Task{ID: "tsk_b"}, model.Run{AgentKind: transcript.AgentCodex}, "")
	if env["DELTA_AGENT_URL"] != "http://[::1]:9000" {
		t.Errorf("DELTA_AGENT_URL = %q", env["DELTA_AGENT_URL"])
	}
	if _, ok := env["DELTA_AGENT_TOKEN"]; ok {
		t.Errorf("token set without one issued: %v", env)
	}
	if _, ok := env["DELTA_AGENT_PROJECT_ID"]; ok {
		t.Errorf("project set for an unfiled task: %v", env)
	}
}

// An added Claude account without a config directory uses the default
// ~/.claude files only through a stored sign-in: it never reports signed in
// from the host's credentials and needs a held login before its runs start.
func TestCreateClaudeAccountWithoutConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	def := filepath.Join(home, ".claude")
	if err := os.MkdirAll(def, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(def, ".credentials.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()

	if _, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "  "}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "label") {
		t.Fatalf("create with no label or dir = %v, want invalid label", err)
	}
	account, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Shared"})
	if err != nil {
		t.Fatalf("CreateClaudeAccount: %v", err)
	}
	if account.ConfigDir != "" || account.Label != "Shared" || account.SignedIn {
		t.Fatalf("created = %+v, want no config dir and not signed in", account)
	}

	list, err := o.ListClaudeAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !list[0].Default || !list[0].SignedIn || list[1].ID != account.ID || list[1].SignedIn {
		t.Fatalf("list before login = %+v, want default signed in and config-less account not", list)
	}

	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{
		Kind: "claude", Account: account.ID, Method: model.LoginOAuthToken, Value: heldClaudeToken,
	}); err != nil {
		t.Fatalf("SetAgentLogin: %v", err)
	}
	list, err = o.ListClaudeAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !list[1].SignedIn {
		t.Fatalf("list after login = %+v, want the config-less account signed in", list)
	}

	view, err := o.CreateTask(ctx, CreateTaskInput{
		Prompt: "use the stored sign-in", RepoPath: t.TempDir(),
		AgentKind: "claude", AgentAccount: &list[1].ID, Autostart: boolp(false),
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if view.AgentAccount != account.ID || view.AgentConfigDir != "" {
		t.Fatalf("task account = %q, dir = %q; want %q and empty", view.AgentAccount, view.AgentConfigDir, account.ID)
	}

	if err := o.DeleteClaudeAccount(ctx, account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.GetAgentLogin(ctx, "claude", account.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the removed account's sign-in = %v, want gone", err)
	}
}
