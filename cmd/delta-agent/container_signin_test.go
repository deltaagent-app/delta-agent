package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// Only a project with the sandbox on makes the agents' sign-in folders a
// subject, and only for the agents that have one.
func TestSandboxSignInCheck(t *testing.T) {
	cfg := config.Defaults()
	cfg.Storage.DataDir = t.TempDir()
	cfg.Server.DB = filepath.Join(cfg.Storage.DataDir, "delta-agent.db")
	cfg.Agents.Allowed = []string{"claude", "codex", "opencode", "agy"}
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	p, err := st.CreateProject(t.Context(), model.Project{Name: "shop", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	run := func() map[string]health.Check {
		t.Helper()
		var c health.Collector
		checkSandboxSignIns(t.Context(), cfg, &c)
		got := map[string]health.Check{}
		for _, ch := range c.Report(time.Now(), health.Options{}).Checks {
			got[ch.ID] = ch
		}
		return got
	}
	if got := run(); len(got) != 0 {
		t.Fatalf("no project has the sandbox on: %+v", got)
	}
	if err := st.SetProjectSandbox(t.Context(), p.ID, true); err != nil {
		t.Fatal(err)
	}
	login, err := taskhome.NewLogin(cfg.Storage.DataDir, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(login.Home, ".codex", "auth.json"), []byte("stand-in"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := login.Close(); err != nil {
		t.Fatal(err)
	}
	got := run()
	claude := got["container.claude.sandbox_signed_in"]
	if claude.Status != health.Info || claude.Fix == nil || claude.Fix.Command != "delta-agent container login claude --sandbox" {
		t.Fatalf("claude = %+v", claude)
	}
	if len(got) != 3 || got["container.codex.sandbox_signed_in"].Status != health.OK {
		t.Fatalf("checks = %+v", got)
	}
	agy := got["container.agy.sandbox_signed_in"]
	if agy.Status != health.Info || agy.Fix == nil || agy.Fix.Command != "delta-agent container login agy --sandbox" {
		t.Fatalf("agy = %+v", agy)
	}
}

func TestSandboxLoginRefusal(t *testing.T) {
	for kind, want := range map[string]string{"codex": "", "agy": "", "claude": "", "opencode": "", "aider": "", "../claude": "cannot name"} {
		got := sandboxLoginRefusal(t.TempDir(), kind, true)
		if (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q", kind, got)
		}
	}
	if got := sandboxLoginRefusal(t.TempDir(), "cluade", false); !strings.Contains(got, "not an agent") {
		t.Errorf("an unknown kind: %q", got)
	}
}

// An agent whose sign-in stays in its home signs in there, in bubblewrap:
// what tasks left in that home gets nothing of this machine but its network.
func TestBoxAgentHomeLogin(t *testing.T) {
	if _, err := sandbox.Bubblewrap(t.Context(), ""); err != nil {
		t.Skip(err)
	}
	self := filepath.Join(t.TempDir(), "delta-agent")
	if out, err := exec.Command("go", "build", "-o", self, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	old := loginBoxSelf
	loginBoxSelf = func() (string, error) { return self, nil }
	t.Cleanup(func() { loginBoxSelf = old })
	cfg := config.Defaults()
	cfg.Storage.DataDir = t.TempDir()
	t.Setenv("DELTA_AGENT_TOKEN", "not-for-it")
	outside := filepath.Join(cfg.Storage.DataDir, "secrets.key")
	if err := os.WriteFile(outside, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	cli := func(script string) []string {
		path := filepath.Join(t.TempDir(), "claude")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
		return []string{path, outside}
	}
	if code := boxAgentHomeLogin(t.Context(), cfg, "claude", "", cli("exit 7\n")); code != 7 {
		t.Errorf("code = %d, want the CLI's own", code)
	}
	if code := boxAgentHomeLogin(t.Context(), cfg, "claude", "", cli("exit 0\n")); code != 1 {
		t.Errorf("code = %d for a Claude Code that left no sign-in", code)
	}
	if code := boxAgentHomeLogin(t.Context(), cfg, "claude", "", cli(`[ ! -e "$1" ] && [ -z "$DELTA_AGENT_TOKEN" ] && [ "$PWD" = "$HOME" ] || exit 3
grep -q "hosts: files dns" /etc/nsswitch.conf || exit 4
mkdir -p "$HOME/.claude" && echo '{}' > "$HOME/.claude/.credentials.json"
`)); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if in, _ := taskhome.AgentSignedIn(cfg.Storage.DataDir, "claude", ""); !in {
		t.Error("claude is not signed in")
	}
	// An added account signs in beside it, in a folder of its own.
	if code := boxAgentHomeLogin(t.Context(), cfg, "claude", "cacct_work", cli(`[ "$CLAUDE_CONFIG_DIR" = "$HOME/.claude-accounts/cacct_work" ] || exit 3
echo '{}' > "$CLAUDE_CONFIG_DIR/.credentials.json"
`)); code != 0 {
		t.Fatalf("an added account: code = %d", code)
	}
	for account, want := range map[string]bool{"cacct_work": true, "cacct_other": false} {
		if in, _ := taskhome.AgentSignedIn(cfg.Storage.DataDir, "claude", account); in != want {
			t.Errorf("%s signed in = %v, want %v", account, in, want)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(cfg.Storage.DataDir, taskhome.AgentHomesName, "claude", "*")); len(left) != 1 {
		t.Errorf("left beside the home: %v", left)
	}
}

// Without containers the machine's own CLI signs in, in a home made for it
// alone and without what this process has of the person's.
func TestMachineSandboxLogin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in CLI is a shell script")
	}
	cfg := config.Defaults()
	cfg.Storage.DataDir = t.TempDir()
	t.Setenv("CODEX_HOME", "/the/persons")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/bus")
	write := `#!/bin/sh
[ -z "$CODEX_HOME$DBUS_SESSION_BUS_ADDRESS" ] && [ "$PWD" = "$HOME" ] && [ "$1" = login ] || exit 3
echo stand-in > "$HOME/.codex/auth.json"
echo more > "$HOME/.codex/history"
`
	cli := func(script string) []string {
		path := filepath.Join(t.TempDir(), "codex")
		if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return []string{path, "login"}
	}
	for script, want := range map[string]int{"#!/bin/sh\nexit 7\n": 7, "#!/bin/sh\nexit 0\n": 1} {
		if code := machineSandboxLogin(t.Context(), cfg, "codex", cli(script)); code != want {
			t.Errorf("code = %d, want %d for %q", code, want, script)
		}
	}
	if code := machineSandboxLogin(t.Context(), cfg, "codex", cli(write)); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if in, _ := taskhome.SignedIn(cfg.Storage.DataDir, "codex"); !in {
		t.Error("codex is not signed in")
	}
	dir := taskhome.SignInDir(cfg.Storage.DataDir, "codex")
	kept, err := filepath.Glob(filepath.Join(filepath.Dir(dir), "*", "*"))
	if err != nil || len(kept) != 1 || kept[0] != filepath.Join(dir, "auth.json") {
		t.Errorf("kept %v, %v; want the sign-in alone", kept, err)
	}
}

func TestSignsInHere(t *testing.T) {
	off, on := config.Defaults(), config.Defaults()
	on.Container.Enabled = true
	if !signsInHere(off, "linux", "") || signsInHere(on, "linux", "") || signsInHere(off, "darwin", "") || signsInHere(off, "linux", "/runner") {
		t.Error("only a Linux server without containers signs in with its own CLI")
	}
}
