package orchestrator

import (
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

func TestClaudeCredentialFileSkipsKeychain(t *testing.T) {
	probe := func(string, bool) bool {
		t.Fatal("unexpected Keychain probe")
		return false
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, claudeCredentialsName), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !claudeSignedIn(dir, false, probe) {
		t.Fatal("credential file missed")
	}
}

func TestClaudeKeychainHostOnly(t *testing.T) {
	for _, runtime := range []string{model.LoginRuntimeContainer, model.LoginRuntimeAgentUser} {
		cfg := config.Defaults()
		if runtime == model.LoginRuntimeContainer {
			cfg.Container.Enabled = true
			cfg.Container.Home = t.TempDir()
		} else {
			cfg.AgentUser.Name = "agent"
			cfg.AgentUser.HomeView = t.TempDir()
		}
		dir := t.TempDir()
		calls := 0
		probe := func(path string, def bool) bool {
			calls++
			if path != dir || def {
				t.Fatalf("wrong account %q (default %v)", path, def)
			}
			return true
		}
		entry := model.AgentLogin{Kind: "claude", Account: "work"}
		r := loginRuntimes(cfg, entry, dir, probe, false)
		if len(r) != 2 || !r[0].SignedIn || r[0].Source != model.LoginSourceFiles || r[0].Where != dir || r[1].Runtime != runtime || r[1].SignedIn || calls != 1 {
			t.Fatalf("runtimes %+v, calls %d", r, calls)
		}
		entry.Method = model.LoginAPIKey
		entry.Locked = true
		if r := loginRuntimes(cfg, entry, dir, probe, false); calls != 1 || r[0].SignedIn {
			t.Fatal("held sign-in fell back to Keychain")
		}
		// Beside a stored token the row says that Claude Code is signed in
		// itself, and still does not call the run signed in by it.
		entry.Method = model.LoginOAuthToken
		if r := loginRuntimes(cfg, entry, dir, probe, false); calls != 2 || r[0].SignedIn || !r[0].OwnSignIn || r[1].OwnSignIn {
			t.Fatalf("a token's runtimes %+v, calls %d", r, calls)
		}
	}
}
