package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// setupFakeRunner answers the agent CLIs' commands from a table keyed by the
// binary's base name and its arguments, and counts the calls.
type setupFakeRunner struct {
	mu    sync.Mutex
	calls int
	out   map[string]string
	codes map[string]int
}

func (f *setupFakeRunner) run(_ context.Context, name string, args ...string) (agentcheck.Output, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	key := filepath.Base(name) + " " + strings.Join(args, " ")
	out, ok := f.out[key]
	if !ok {
		return agentcheck.Output{Exit: -1}, errors.New("unexpected command " + key)
	}
	return agentcheck.Output{Stdout: []byte(out), Exit: f.codes[key]}, nil
}

func (f *setupFakeRunner) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// setupOrchestrator is a test orchestrator whose PATH holds only the given
// fake agent executables.
func setupOrchestrator(t *testing.T, kinds ...string) (*Orchestrator, *setupFakeRunner) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	o, _ := newTestOrchestrator(t)
	dir := t.TempDir()
	for _, kind := range kinds {
		if err := os.WriteFile(filepath.Join(dir, kind), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	f := &setupFakeRunner{
		out: map[string]string{
			"claude --version":                 "2.1.346 (Claude Code)\n",
			"claude auth status --json":        `{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max","email":"someone@example.com"}`,
			"codex --version":                  "codex-cli 0.160.0\n",
			"codex login status":               "Not logged in\n",
			"opencode --version":               "opencode v2.3.0\n",
			"opencode auth list --format json": `[{"name":"OpenCode Go","connections":[{}]}]`,
			"agy --version":                    "1.6.1\n",
			"agy login --status":               "Signed in\n",
		},
		codes: map[string]int{"codex login status": 1},
	}
	o.setupRunner = f.run
	return o, f
}

func setupAgentByKind(t *testing.T, status SetupStatus, kind string) SetupAgent {
	t.Helper()
	for _, a := range status.Agents {
		if a.Kind == kind {
			return a
		}
	}
	t.Fatalf("no %s in %+v", kind, status.Agents)
	return SetupAgent{}
}

// checkVersionNote checks an agent's version note and that its message words
// the same English.
func checkVersionNote(t *testing.T, a SetupAgent, want string) {
	t.Helper()
	if a.Version != "" || a.VersionNote != want {
		t.Errorf("%s version = %q, note %q, want the note %q", a.Kind, a.Version, a.VersionNote, want)
	}
	if a.VersionNoteMsg == nil || i18n.Render(a.VersionNoteMsg) != a.VersionNote {
		t.Errorf("%s version note %q has message %v", a.Kind, a.VersionNote, a.VersionNoteMsg)
	}
}

func withSetupConfig(o *Orchestrator, change func(*config.Config)) {
	cfg := o.conf().Clone()
	change(&cfg)
	o.cfg.Store(&cfg)
}

func TestSetupStatusAsksTheAgentCLIs(t *testing.T) {
	o, f := setupOrchestrator(t, "claude", "codex")
	withSetupConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude"} })
	ctx := context.Background()

	status := o.SetupStatus(ctx, false)
	if status.Isolation != IsolationHost {
		t.Errorf("isolation = %q", status.Isolation)
	}
	if len(status.Agents) != 4 {
		t.Fatalf("agents = %+v, want every built-in", status.Agents)
	}

	claude := setupAgentByKind(t, status, "claude")
	if !claude.Installed || !claude.Configured || claude.Version != "2.1.346" || claude.Compat != agentcheck.CompatOK {
		t.Errorf("claude = %+v", claude)
	}
	if claude.SignIn.State != agentcheck.SignedIn || claude.SignIn.Method != "Claude account (Max)" {
		t.Errorf("claude sign-in = %+v", claude.SignIn)
	}
	if claude.LoginCommand != "claude auth login" || claude.Install != nil {
		t.Errorf("claude login/install = %q %+v", claude.LoginCommand, claude.Install)
	}

	codex := setupAgentByKind(t, status, "codex")
	if !codex.Installed || codex.Configured || codex.Compat != agentcheck.CompatOld {
		t.Errorf("codex = %+v", codex)
	}
	if codex.SignIn.State != agentcheck.SignedOut || codex.LoginCommand != "codex login" {
		t.Errorf("codex sign-in = %+v, login %q", codex.SignIn, codex.LoginCommand)
	}

	opencode := setupAgentByKind(t, status, "opencode")
	if opencode.Installed || opencode.Install == nil {
		t.Errorf("opencode = %+v, want not installed with an install hint", opencode)
	}
	checkVersionNote(t, opencode, "opencode is not on the server's PATH.")
	agy := setupAgentByKind(t, status, "agy")
	if agy.Installed || agy.Install == nil {
		t.Errorf("agy = %+v, want not installed with an install hint", agy)
	}
	checkVersionNote(t, agy, "agy is not on the server's PATH.")
	if claude.VersionNote != "" || claude.VersionNoteMsg != nil {
		t.Errorf("claude has a version and the note %q %v", claude.VersionNote, claude.VersionNoteMsg)
	}
	if status.Runtime.ReasonMsg == nil || i18n.Render(status.Runtime.ReasonMsg) != status.Runtime.Reason {
		t.Errorf("runtime reason %q has message %v", status.Runtime.Reason, status.Runtime.ReasonMsg)
	}
	if opencode.SignIn.DetailMsg == nil || i18n.Render(opencode.SignIn.DetailMsg) != opencode.SignIn.Detail {
		t.Errorf("opencode sign-in detail %q has message %v", opencode.SignIn.Detail, opencode.SignIn.DetailMsg)
	}

	asked := f.count()
	if asked != 4 {
		t.Fatalf("ran %d commands, want version and sign-in of claude and codex", asked)
	}
	// The answer is cached, and a refresh right after the probe is not a
	// second probe.
	o.SetupStatus(ctx, false)
	o.SetupStatus(ctx, true)
	if f.count() != asked {
		t.Errorf("a cached status ran %d more commands", f.count()-asked)
	}
	// The configuration is read fresh: adding a platform shows at once.
	withSetupConfig(o, func(c *config.Config) { c.Agents.Allowed = []string{"claude", "codex"} })
	if !setupAgentByKind(t, o.SetupStatus(ctx, false), "codex").Configured {
		t.Error("codex is configured now")
	}
	// A refresh once the minimum interval has passed asks again.
	o.setup.mu.Lock()
	o.setup.at = time.Now().Add(-setupRefreshMin - time.Second)
	o.setup.mu.Unlock()
	o.SetupStatus(ctx, true)
	if f.count() != 2*asked {
		t.Errorf("a refresh ran %d commands, want %d", f.count()-asked, asked)
	}
}

// A version command that fails leaves its raw error in the note as a value.
func TestSetupStatusVersionUnreadable(t *testing.T) {
	o, f := setupOrchestrator(t, "claude", "codex")
	delete(f.out, "claude --version")
	f.out["codex --version"] = "no number here\n"
	status := o.SetupStatus(context.Background(), false)

	claude := setupAgentByKind(t, status, "claude")
	checkVersionNote(t, claude, "Could not read the version: unexpected command claude --version.")
	if claude.VersionNoteMsg != nil && claude.VersionNoteMsg.Params["error"] != "unexpected command claude --version" {
		t.Errorf("claude version note params = %v, want the raw error", claude.VersionNoteMsg.Params)
	}
	codex := setupAgentByKind(t, status, "codex")
	checkVersionNote(t, codex, "Could not read the version: "+codex.Path+" --version printed no version.")
}

func TestSetupStatusReadsTheContainerHome(t *testing.T) {
	o, f := setupOrchestrator(t)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"x":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	withSetupConfig(o, func(c *config.Config) {
		c.Container.Enabled = true
		c.Container.Home = home
	})
	status := o.SetupStatus(context.Background(), false)
	if status.Isolation != IsolationContainer {
		t.Errorf("isolation = %q", status.Isolation)
	}
	codex := setupAgentByKind(t, status, "codex")
	if !codex.Installed || codex.SignIn.State != agentcheck.SignedIn || codex.LoginCommand != "delta-agent container login codex" {
		t.Errorf("codex = %+v", codex)
	}
	if codex.SignIn.Method != "credentials in the container home" ||
		codex.SignIn.MethodMsg == nil || i18n.Render(codex.SignIn.MethodMsg) != codex.SignIn.Method {
		t.Errorf("codex sign-in method %q has message %v", codex.SignIn.Method, codex.SignIn.MethodMsg)
	}
	claude := setupAgentByKind(t, status, "claude")
	if claude.SignIn.State != agentcheck.SignedOut || claude.Install != nil {
		t.Errorf("claude = %+v", claude)
	}
	checkVersionNote(t, claude, "Agents run from the container image, so its version is the image's.")
	if claude.SignIn.DetailMsg == nil || i18n.Render(claude.SignIn.DetailMsg) != claude.SignIn.Detail {
		t.Errorf("claude sign-in detail %q has message %v", claude.SignIn.Detail, claude.SignIn.DetailMsg)
	}
	if f.count() != 0 {
		t.Errorf("ran %d host commands for agents that run in containers", f.count())
	}

	// A sign-in Delta Agent holds for the default account signs Claude in
	// inside the container too.
	if _, err := o.SetAgentLogin(context.Background(), AgentLoginInput{
		Kind: "claude", Method: model.LoginOAuthToken, Value: "sk-ant-oat01-SetupWizardToken0123456789abcdef",
	}); err != nil {
		t.Fatal(err)
	}
	claude = setupAgentByKind(t, o.SetupStatus(context.Background(), false), "claude")
	if claude.SignIn.State != agentcheck.SignedIn || claude.SignIn.Method != "token held by Delta Agent" {
		t.Errorf("claude with a held sign-in = %+v", claude.SignIn)
	}
	if claude.SignIn.MethodMsg == nil || i18n.Render(claude.SignIn.MethodMsg) != claude.SignIn.Method {
		t.Errorf("held sign-in method %q has message %v", claude.SignIn.Method, claude.SignIn.MethodMsg)
	}
	apiKey := heldSignIn(model.LoginAPIKey)
	if apiKey.Method != "API key held by Delta Agent" || apiKey.MethodMsg == nil || i18n.Render(apiKey.MethodMsg) != apiKey.Method {
		t.Errorf("held API key sign-in = %+v", apiKey)
	}
	unset := fileSignIn("", "claude", msgSignInWhereContainerHome)
	if unset.Detail != "The home agents sign in to is not configured." ||
		unset.DetailMsg == nil || i18n.Render(unset.DetailMsg) != unset.Detail {
		t.Errorf("unconfigured home sign-in = %+v", unset)
	}
	unknown := fileSignIn(home, "aider", msgSignInWhereContainerHome)
	if unknown.DetailMsg == nil || i18n.Render(unknown.DetailMsg) != unknown.Detail {
		t.Errorf("unknown kind sign-in = %+v", unknown)
	}
}

func TestSetupStatusReadsTheAgentUsersHome(t *testing.T) {
	o, _ := setupOrchestrator(t, "claude")
	view := t.TempDir()
	if err := os.MkdirAll(filepath.Join(view, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(view, ".claude", ".credentials.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	withSetupConfig(o, func(c *config.Config) {
		c.AgentUser.Name = "platform-agent"
		c.AgentUser.HomeView = view
	})
	status := o.SetupStatus(context.Background(), false)
	if status.Isolation != IsolationAgentUser || status.AgentUser != "platform-agent" {
		t.Errorf("isolation = %q %q", status.Isolation, status.AgentUser)
	}
	claude := setupAgentByKind(t, status, "claude")
	if claude.SignIn.State != agentcheck.SignedIn || claude.Version != "2.1.346" {
		t.Errorf("claude = %+v", claude)
	}
	if claude.SignIn.Method != "credentials in the agent user's home" ||
		claude.SignIn.MethodMsg == nil || i18n.Render(claude.SignIn.MethodMsg) != claude.SignIn.Method {
		t.Errorf("claude sign-in method %q has message %v", claude.SignIn.Method, claude.SignIn.MethodMsg)
	}
	if claude.LoginCommand != "sudo -u platform-agent -i claude auth login" {
		t.Errorf("login = %q", claude.LoginCommand)
	}
}

func TestRecommendBackend(t *testing.T) {
	ok := model.HerdrHealth{OK: true}
	down := model.HerdrHealth{Error: "herdr: find binary"}
	installed := SetupHerdr{Installed: true}
	for _, tc := range []struct {
		name   string
		rt     SetupRuntime
		want   string
		reason string
	}{
		{"herdr answers", SetupRuntime{Backend: "herdr", Health: ok, HostSupported: true}, "herdr",
			"herdr answers. Keep it if you want its own terminal view of every agent."},
		{"host answers", SetupRuntime{Backend: "direct", Health: ok, HostSupported: true}, "direct",
			"The built-in terminal host is running and needs nothing else installed."},
		{"no herdr on linux", SetupRuntime{Backend: "herdr", Health: down, HostSupported: true}, "direct",
			"herdr is not installed. The built-in terminal host needs nothing else and runs the same agents."},
		{"herdr down on linux", SetupRuntime{Backend: "herdr", Health: down, HostSupported: true, Herdr: installed}, "direct",
			"herdr is installed but does not answer. The built-in terminal host needs nothing else and runs the same agents."},
		{"old herdr on linux", SetupRuntime{Backend: "herdr", Health: model.HerdrHealth{Problem: model.RuntimeProtocol}, HostSupported: true, Herdr: installed}, "direct",
			"This herdr is older than Delta Agent needs. The built-in terminal host needs nothing else and runs the same agents."},
		{"host down, old herdr", SetupRuntime{Backend: "direct", Health: down, HostSupported: true, Herdr: SetupHerdr{Installed: true, Compat: "old"}}, "direct",
			"The runtime does not answer yet. Check again in a moment."},
		{"unsupported host", SetupRuntime{Backend: "herdr", Health: down}, "herdr",
			"The built-in terminal host needs Linux or macOS. Use herdr on this machine."},
		{"host down, herdr there", SetupRuntime{Backend: "direct", Health: down, HostSupported: true, Herdr: installed}, "herdr",
			"The built-in terminal host does not answer here; herdr is installed."},
		{"host down, no herdr", SetupRuntime{Backend: "direct", Health: down, HostSupported: true}, "direct",
			"The runtime does not answer yet. Check again in a moment."},
	} {
		got, reason := recommendBackend(tc.rt)
		if got != tc.want {
			t.Errorf("%s: recommend = %q, want %q", tc.name, got, tc.want)
		}
		if text, msg := reason.Say(nil); text != tc.reason || i18n.Render(msg) != text {
			t.Errorf("%s: reason = %q, message words %q, want %q", tc.name, text, i18n.Render(msg), tc.reason)
		}
	}
}

func TestSetupAccess(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8789": true, "localhost:8789": true, "[::1]:8789": true,
		"0.0.0.0:8789": false, ":8789": false, "192.168.1.4:8789": false,
	} {
		if got := loopbackAddr(addr); got != want {
			t.Errorf("loopbackAddr(%q) = %v, want %v", addr, got, want)
		}
	}
	cfg := config.Defaults()
	if a := setupAccess(cfg); a.Auth != "off" || !a.Loopback {
		t.Errorf("default access = %+v", a)
	}
	cfg.Server.TokenSHA256 = strings.Repeat("ab", 32)
	if a := setupAccess(cfg); a.Auth != "token_sha256" {
		t.Errorf("hashed token access = %+v", a)
	}
	cfg.Server.Token = "secret"
	if a := setupAccess(cfg); a.Auth != "token" {
		t.Errorf("plain token access = %+v", a)
	}
}

// The page polls while "Check again" forces a refresh: concurrent calls share
// the cache and each gets a whole answer.
func TestSetupStatusConcurrentCalls(t *testing.T) {
	o, _ := setupOrchestrator(t, "claude", "codex", "opencode", "agy")
	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status := o.SetupStatus(context.Background(), i%2 == 0)
			if len(status.Agents) != 4 {
				errs <- "agents missing"
				return
			}
			for _, a := range status.Agents {
				if a.Version == "" || a.SignIn.State == "" {
					errs <- a.Kind + " half checked"
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}
