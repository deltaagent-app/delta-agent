package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Settings › Health words each check from the panel's catalogue, so every
// check the server reports carries the messages of its title, summary,
// explanation and fix, and each message words exactly the English doctor
// prints. Only a title that is a name (git, an agent platform, a forge CLI)
// goes without one.
func TestCheckMessages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-ins")
	}
	var c health.Collector
	ctx := context.Background()
	// The login service as one machine has it; each state is worded below.
	stubLoginService(t, loginService{Kind: "systemd"})

	// Security: the API's sign-in, the secrets key, task memory limits.
	for _, srv := range []config.ServerConfig{
		{TokenSHA256: "ab", Addr: "0.0.0.0:8789"}, {Token: "t", Addr: "127.0.0.1:8789"},
		{Addr: "127.0.0.1:8789"}, {Addr: ":8789"}, {Addr: "127.0.0.1:8789", Auth: config.AuthOff},
		{Addr: "127.0.0.1:8789", Auth: config.AuthOn},
	} {
		c.Check(authCheck(config.Config{Server: srv}, authInstall{}))
	}
	c.Check(authCheck(config.Config{Server: config.ServerConfig{Addr: "127.0.0.1:8789"}}, authInstall{accounts: true}))
	dataDir := t.TempDir()
	keyCfg := config.Defaults()
	keyCfg.Storage.DataDir = dataDir
	keyCfg.Server.DB = filepath.Join(dataDir, "delta-agent.db")
	for _, s := range []orchestrator.SecretsKeyStatus{
		{State: "none", Protected: true}, {State: "locked", Protected: true}, {State: "plain"},
		{State: "locked", Protected: true, PasswordsOnly: true, Slots: 1},
		{State: "open", Protected: true, PasswordsOnly: true, Slots: 2},
		orchestrator.SecretsKeyOffline(keyCfg, false),
		orchestrator.SecretsKeyOffline(keyCfg, true),
	} {
		c.Check(secretsKeyCheck(s))
	}
	scope := config.Defaults()
	c.Check(taskScopeCheck(scope))
	scope.Container.Enabled = true
	c.Check(taskScopeCheck(scope))
	off := false
	scope = config.Defaults()
	scope.TaskScope.Enabled = &off
	c.Check(taskScopeCheck(scope))

	// Agents: versions and sign-in, as the agent CLIs answer.
	r, _ := agentcheck.RangeFor("codex")
	for _, ver := range []string{r.Min, "0.1.0", "99.0.0", ""} {
		c.Check(agentVersionCheck("codex", "/bin/codex", ver, nil))
	}
	c.Check(agentVersionCheck("codex", "/bin/codex", "", errors.New("exit status 1")))
	stubAgents(t, map[string]agentcheck.Output{
		"claude auth status --json":        {Stdout: []byte(`{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max"}`)},
		"codex login status":               {Stderr: []byte("Not logged in"), Exit: 1},
		"opencode auth list --format json": {Stdout: []byte("not json"), Exit: 2},
		"agy login --status":               {Stderr: []byte("Error: not signed in; run 'agy login' to sign in"), Exit: 1},
	})
	for _, kind := range []string{"claude", "codex", "opencode", "agy"} {
		c.Check(agentSignInCheck(ctx, config.Config{}, kind, "/bin/"+kind))
	}
	view := t.TempDir()
	au := config.Config{AgentUser: config.AgentUserConfig{Name: "agent", HomeView: view}}
	c.Check(agentSignInCheck(ctx, au, "codex", "/bin/codex"))
	c.Check(agentSignInCheck(ctx, au, "opencode", "/bin/opencode"))
	c.Check(agentSignInCheck(ctx, au, "agy", "/bin/agy"))
	if err := os.MkdirAll(filepath.Join(view, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(view, ".codex", "auth.json"), []byte(`{"x":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c.Check(agentSignInCheck(ctx, au, "codex", "/bin/codex"))

	// The terminal host's build, herdr's Claude rules, claude in the shell.
	self := buildid.Info{Version: "30c0d02", ID: "bbbbbbbbbbbbbbbb"}
	for _, pong := range []herdr.Pong{
		{Version: "30c0d02", Capabilities: map[string]any{buildid.CapabilityKey: map[string]any{"id": "bbbbbbbbbbbbbbbb"}}},
		{Version: "069c8d4", Capabilities: map[string]any{buildid.CapabilityKey: map[string]any{
			"id": "aaaaaaaaaaaaaaaa", "built": "2026-12-06T11:21:00Z", "started": "2026-12-06T12:24:12Z"}}},
		{Version: "069c8d4", Capabilities: map[string]any{"host": "platform"}},
	} {
		for _, agents := range []int{0, 1, 5} {
			c.Check(checkHostBuild(self, &pong, agents))
		}
	}
	plainRules := func(string) ([]byte, error) { return []byte(`id = "claude"`), nil }
	withRule := func(string) ([]byte, error) {
		return []byte(`contains = ["Allow external CLAUDE.md file imports?"]`), nil
	}
	override := func(active, remote string) string {
		return `,{"agent":"claude","active_version":"` + active + `","cached_remote_version":"` + remote +
			`","local_override_shadowing_remote":true,"source":"/o/claude.toml","source_kind":"local override"}`
	}
	for _, tc := range []struct {
		claude string
		read   func(string) ([]byte, error)
	}{
		{`,{"agent":"claude","active_version":"1","local_override_shadowing_remote":false,"source_kind":"remote"}`, plainRules},
		{override("2026.10.11.1", "2026.10.11.1"), plainRules},
		{override("2026.10.11.1", ""), plainRules},
		{override("2026.10.11.1", "2026.10.12.1"), plainRules},
		{override("2026.10.11.1", "2026.10.12.1"), withRule},
		{override("2026.10.11.1", ""), withRule},
		{"", plainRules},
	} {
		c.Check(claudeManifestCheck(claudeManifestLine(manifestJSON(tc.claude), tc.read)))
	}
	c.Check(claudeManifestCheck(claudeManifestLine([]byte("not json"), plainRules)))
	for _, tc := range [][3]string{{"bash", "function", "/rc:3"}, {"zsh", "alias", ""}, {"bash", "file", ""}, {"fish", "", ""}} {
		c.Check(claudeShellCheck(claudeShellLine(tc[0], tc[1], tc[2])))
	}

	// Storage, the state's permissions, the agent home view, the server.
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stateCfg := config.Defaults()
	stateCfg.Storage.DataDir = stateDir
	stateCfg.Server.DB = filepath.Join(stateDir, "delta-agent.db")
	c.Check(checkStateDirPerms(stateCfg))
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	c.Check(checkStateDirPerms(stateCfg))
	c.Check(checkAgentHomeView(filepath.Join(t.TempDir(), "missing")))
	c.Check(checkAgentHomeView(t.TempDir()))
	checkStorage(ctx, checkEnv{cfg: stateCfg}, &c)
	checkServer(ctx, checkEnv{cfg: stateCfg}, &c)
	checkServer(ctx, checkEnv{cfg: stateCfg, server: true}, &c)
	// Configuration keys: clean, deprecated and wrong.
	for _, issues := range [][]config.Issue{
		nil,
		{{Severity: config.SeverityWarning, Key: "notifications.webhook_url", Line: 2, Message: "notifications.webhook_url is deprecated: use [[notifications.webhooks]]"}},
		{{Severity: config.SeverityError, Key: "server.adrr", Line: 3, Message: `unknown key "server.adrr"; did you mean "server.addr"?`, Accepted: "server.addr"}},
	} {
		env := checkEnv{cfg: stateCfg, configPath: "/c.toml", configIssues: issues, configIssuesChecked: true}
		c.Check(configKeysCheck(env))
		checkServer(ctx, env, &c)
	}
	direct := stateCfg
	direct.Runtime.Backend = config.BackendDirect
	direct.Runtime.HostSocket = filepath.Join(stateDir, "host.sock")
	checkServer(ctx, checkEnv{cfg: direct}, &c)

	// The login service in each state it can be in.
	for _, tc := range loginServiceStates(t) {
		if ch, ok := loginServiceCheck(checkEnv{cfg: stateCfg}, tc.ls); ok {
			c.Check(ch)
		}
	}

	// Facts, with each backend, sign-in and container setting.
	for _, env := range []checkEnv{
		{cfg: stateCfg, configPath: "/c.toml"},
		{cfg: direct, fromSettings: true},
	} {
		reportFacts(ctx, env, &c)
	}
	remote := stateCfg
	remote.Herdr.Remote, remote.Server.Token, remote.Container.Enabled = "box", "t", true
	reportFacts(ctx, checkEnv{cfg: remote}, &c)
	remote.Server.Token, remote.Server.TokenSHA256 = "", "ab"
	reportFacts(ctx, checkEnv{cfg: remote}, &c)

	// The runtime, where nothing has to answer: a terminal host that does
	// not run, which doctor leaves to --e2e.
	if checkRuntime(ctx, checkEnv{cfg: direct}, &c) != nil {
		t.Fatal("checkRuntime answered without a host")
	}

	// The machine: another operating system, the addresses the server
	// listens on, herdr missing with and without the terminal host.
	onHost(t, "windows", false)
	checkServer(ctx, checkEnv{cfg: stateCfg}, &c)
	onHost(t, "darwin", true)
	checkSecurity(ctx, checkEnv{cfg: stateCfg}, &c)
	onHost(t, "freebsd", false)
	checkRuntime(ctx, checkEnv{cfg: direct}, &c)
	noHerdr := stateCfg
	noHerdr.Herdr.Binary = "herdr-is-not-here"
	noHerdr.Herdr.Session = "doctor-messages-test"
	checkRuntime(ctx, checkEnv{cfg: noHerdr}, &c)
	onHost(t, "linux", true)
	checkRuntime(ctx, checkEnv{cfg: noHerdr}, &c)
	platformAt := func(db string) string {
		srv := httptest.NewServer(healthAnswer(db))
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	for _, addr := range []string{"127.0.0.1:0", platformAt(stateCfg.Server.DB), platformAt("/other/delta-agent.db"),
		platformAt(""), "192.0.2.1:8789", "127.0.0.1:http-nope"} {
		at := stateCfg
		at.Server.Addr = addr
		checkListeners(ctx, checkEnv{cfg: at}, &c)
	}

	// The container checks: the network, the run gateway's answers, the
	// isolation and sandbox probes inside a container, each project's
	// image and the engine under the agent's name.
	for _, net := range []struct {
		network, addr, token string
		allow                []string
		rt                   container.Runtime
	}{
		{config.ContainerNetworkHost, "", "", []string{"a.com"}, container.Runtime{Name: container.Docker}},
		{config.ContainerNetworkAllowlist, "", "", nil, container.Runtime{Name: container.Docker}},
		{config.ContainerNetworkAllowlist, "", "", []string{"a.com", "b.com"}, container.Runtime{Name: container.Docker}},
		{config.ContainerNetworkFull, "0.0.0.0:8789", "", nil, container.Runtime{Name: container.Docker}},
		{config.ContainerNetworkFull, "127.0.0.1:8789", "", nil, container.Runtime{Name: container.Docker, VM: true}},
		{config.ContainerNetworkFull, "127.0.0.1:8789", "t", nil, container.Runtime{Name: container.Podman, VM: true}},
	} {
		cfg := config.Defaults()
		cfg.Container.Network, cfg.Server.Addr, cfg.Server.Token, cfg.Container.Allow = net.network, net.addr, net.token, net.allow
		for _, ch := range containerNetworkChecks(cfg, net.rt) {
			c.Check(ch)
		}
	}
	good := map[string]string{
		"health": "HTTP/1.1 200 OK", "api_token": "HTTP/1.1 200 OK", "api_none": "HTTP/1.1 401 Unauthorized",
		"allowed": "HTTP/1.1 200 Connection Established", "blocked": "HTTP/1.1 403 Forbidden",
		"loopback": "HTTP/1.1 403 Forbidden", "direct": "closed", "dns": "fails",
	}
	leaky := map[string]string{"health": "HTTP/1.1 200 OK", "api_token": "HTTP/1.1 401 Unauthorized",
		"allowed": "HTTP/1.1 502 Bad Gateway", "blocked": "HTTP/1.1 200 OK", "loopback": "HTTP/1.1 200 OK", "direct": "open", "dns": "resolves"}
	viaVM := gatewayVia(container.Runtime{Name: container.Docker, VM: true}, "127.0.0.1:41234")
	viaForced := gatewayVia(container.Runtime{Name: container.Docker}, "127.0.0.1:41234")
	for _, gw := range []struct {
		got              map[string]string
		allowlist        bool
		allowed, blocked string
		via              *i18n.Msg
	}{
		{good, true, "api.anthropic.com:443", "example.com:443", nil},
		{good, true, "", "", viaVM},
		{leaky, true, "api.anthropic.com:443", "example.com:443", viaForced},
		{map[string]string{}, true, "", "", nil},
		{map[string]string{"health": "HTTP/1.1 502 Bad Gateway"}, false, "", "", viaVM},
	} {
		for _, ch := range gatewayFindings(gw.got, gw.allowlist, gw.allowed, gw.blocked, gw.via) {
			c.Check(ch)
		}
	}
	var probe []string
	targets := append(isolationTargets(keyCfg, true),
		isolationTarget{"w", "/run/docker.sock", msgRiskDockerSocket, true},
		isolationTarget{"w", "/run/WSL/1_interop", msgRiskWSLInterop, true},
		isolationTarget{"w", "/run/WSL/2_interop", msgRiskWSLInterop, true},
		isolationTarget{"w", "/mnt/c", msgRiskWindowsDrive, true},
		isolationTarget{"r", "/home/x/.zshrc", msgRiskHomeFiles, false},
		isolationTarget{"w", "/run/podman/podman.sock", msgRiskEngineSocket, true})
	for _, t := range targets {
		probe = append(probe, t.test+":"+t.path)
	}
	for g := range rootGroups {
		probe = append(probe, "g:"+g)
	}
	rootRisks, exposures := isolationFindings(strings.Join(append(probe, "s:sudo"), "\n"), targets)
	for _, checks := range [][]health.Check{
		isolationChecks("dev", false, rootRisks, exposures),
		isolationChecks("agent", true, rootRisks[:1], exposures[:1]),
		isolationChecks("dev", false, nil, nil),
		containerIsolationChecks(rootRisks, exposures),
		containerIsolationChecks(nil, nil),
	} {
		for _, ch := range checks {
			c.Check(ch)
		}
	}
	c.Check(sandboxCheck("claude", nil))
	c.Check(sandboxCheck("codex", errors.New("exit status 1")))
	failed := errors.New("exit status 125")
	for _, f := range []struct{ title, m i18n.Message }{
		{msgSandboxTitle, msgSandboxError}, {msgIsolationInTitle, msgIsolationInError},
		{msgGatewayTitle, msgGatewayError}, {msgGatewayTitle, msgGatewayRelayFailed}, {msgGatewayTitle, msgGatewayProbeFailed},
		{msgProjectsTitle, msgProjectsUnread},
	} {
		c.Check(probeFailed("probe", f.title, f.m, failed))
	}
	checkProjectImages(projectImagesFixture(t), nil, &c)
	notDB := keyCfg
	notDB.Server.DB = filepath.Join(t.TempDir(), "delta-agent.db")
	if err := os.WriteFile(notDB.Server.DB, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkProjectImages(notDB, nil, &c)
	project := model.Project{ID: "prj_a", Name: "api"}
	for _, plan := range []container.ImagePlan{
		{Kind: container.KindBuiltin}, {Kind: container.KindConfigured}, {Kind: container.KindImage, Base: "node:22"},
		{Kind: container.KindDevcontainer, Definition: ".devcontainer/devcontainer.json", Dockerfile: "Dockerfile",
			Service: "dev", ComposeFiles: []string{"a.yml", "b.yml"}, Features: []string{"a:1", "b:2"}},
	} {
		for _, state := range []string{"none", "ready", "outdated", "build", "unread"} {
			c.Check(projectImageCheck(project, plan, state, failed))
		}
	}
	for _, f := range []container.InstalledFeature{
		{ID: "go"}, {ID: "go", Version: "1.2.0", Resolved: "ghcr.io/x/go@sha256:ab", Dependency: true}, {ID: "node", Ref: "ghcr.io/x/node:1"},
	} {
		c.Check(projectFeatureCheck(project, f))
	}
	engineBin := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(engineBin, []byte("#!/bin/sh\nwhile :; do sleep 1; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c.Check(checkContainerAgentName(container.Runtime{Name: container.Docker, Binary: engineBin}))
	c.Check(checkContainerAgentName(container.Runtime{Name: container.Podman, Binary: filepath.Join(t.TempDir(), "podman")}))
	// The agent CLIs' sign-in methods.
	stubAgents(t, map[string]agentcheck.Output{
		"claude auth status --json":        {Stdout: []byte(`{"loggedIn":true,"authMethod":"api_key"}`)},
		"codex login status":               {Stderr: []byte("Logged in using an access token")},
		"opencode auth list --format json": {Stdout: []byte(`[{"name":"OpenAI","connections":[{}]},{"name":"<x>","connections":[{}]},{"name":"Google","connections":[{}]},{"name":"Groq","connections":[{}]}]`)},
		"agy login --status":               {Stdout: []byte("Signed in")},
	})
	for _, kind := range []string{"claude", "codex", "opencode", "agy"} {
		c.Check(agentSignInCheck(ctx, config.Config{}, kind, "/bin/"+kind))
	}

	// PATH holds only stand-ins from here on.
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("AZURE_DEVOPS_EXT_PAT", "")
	stub := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Agents enabled but missing, none enabled, and the container's.
	agents := config.Defaults()
	checkAgents(ctx, checkEnv{cfg: agents}, &c)
	agents.Container.Enabled = true
	checkAgents(ctx, checkEnv{cfg: agents}, &c)
	none := config.Defaults()
	none.Agents.Allowed, none.Agents.Custom = nil, nil
	checkAgents(ctx, checkEnv{cfg: none}, &c)
	custom := none
	custom.Agents.Custom = []config.CustomAgent{{Kind: "mine", Binary: "my-agent"}}
	checkAgents(ctx, checkEnv{cfg: custom}, &c)
	stub("my-agent", "#!/bin/sh\nexit 0\n")
	checkAgents(ctx, checkEnv{cfg: custom}, &c)
	// Installed but not enabled, and enabled but signed in nowhere.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", "")
	stub("codex", "#!/bin/sh\nexit 0\n")
	stubAgents(t, map[string]agentcheck.Output{
		"codex --version":    {Stdout: []byte("codex-cli 0.174.0")},
		"codex login status": {Stderr: []byte("Not logged in"), Exit: 1},
	})
	checkAgents(ctx, checkEnv{cfg: none}, &c)
	signedOut := none
	signedOut.Agents.Allowed = []string{"codex"}
	checkAgents(ctx, checkEnv{cfg: signedOut}, &c)
	// Claude's sandbox programs, missing and there.
	c.Check(sandboxToolsCheck())
	stub("bwrap", "#!/bin/sh\n")
	c.Check(sandboxToolsCheck())
	stub("socat", "#!/bin/sh\n")
	c.Check(sandboxToolsCheck())
	// What carries out a project's sandbox: every way it can be unusable.
	projectSandboxFindings(t, ctx, &c)
	// git missing, mute, old and current.
	checkGit(ctx, &c)
	for _, script := range []string{"#!/bin/sh\nexit 0\n", "#!/bin/sh\nexit 1\n", "#!/bin/sh\n[ \"$1\" = var ] && exit 128\necho git version 2.47.1\n", "#!/bin/sh\necho git version 2.30.1\n", "#!/bin/sh\necho git version 2.47.1\n"} {
		stub("git", script)
		checkGit(ctx, &c)
	}
	onHost(t, "darwin", true)
	stub("git", "#!/bin/sh\nexit 1\n")
	checkGit(ctx, &c)
	onHost(t, "linux", true)
	// A data directory the server still has to create, or cannot.
	later := stateCfg
	later.Storage.DataDir = filepath.Join(stateDir, "a", "b")
	checkStorage(ctx, checkEnv{cfg: later}, &c)
	closed := filepath.Join(stateDir, "closed")
	if err := os.Mkdir(closed, 0o500); err != nil {
		t.Fatal(err)
	}
	later.Storage.DataDir = filepath.Join(closed, "b")
	checkStorage(ctx, checkEnv{cfg: later}, &c)
	// The forge CLIs: missing, signed out, signed in; az's extension and token.
	checkForgeCLIs(ctx, &c, map[worktree.Provider][]string{worktree.ProviderAzureDevOps: {"dev.azure.com"}})
	for _, p := range worktree.CLIProviders {
		stub(p.CLI(), "#!/bin/sh\nexit 1\n")
		c.Check(forgeCLICheck(ctx, p, nil))
		stub(p.CLI(), "#!/bin/sh\nexit 0\n")
		c.Check(forgeCLICheck(ctx, p, nil))
	}
	stub("az", "#!/bin/sh\n[ \"$1\" = account ] && exit 1\nexit 0\n")
	c.Check(forgeCLICheck(ctx, worktree.ProviderAzureDevOps, nil))
	t.Setenv("AZURE_DEVOPS_EXT_PAT", "token")
	c.Check(forgeCLICheck(ctx, worktree.ProviderAzureDevOps, nil))
	for _, p := range worktree.CLIProviders {
		c.Check(forgeNoAnswer(health.Check{ID: "tools." + p.CLI(), Title: p.CLI() + " (" + p.Label() + ")"}, p, "/bin/"+p.CLI(), nil))
	}
	// No container engine answers.
	engine := config.Defaults()
	engine.Container.Enabled = true
	engine.Container.Runtime = "docker"
	checkContainer(ctx, checkEnv{cfg: engine}, &c)
	// Task memory limits without a systemd user manager to talk to.
	t.Setenv("XDG_RUNTIME_DIR", "")
	c.Check(taskScopeCheck(config.Defaults()))
	// AGENTS.md: within the limits, past them, and past what Codex reads.
	for _, ch := range agentInstructionChecks([]model.Project{
		agentsProject(t, "small", []byte("Short.\n")),
		agentsProject(t, "long", []byte(strings.Repeat("- a\n", agentsFileWarnLines+1))),
		agentsProject(t, "cut", []byte(strings.Repeat("z", codexDocMaxBytes+1))),
	}) {
		c.Check(ch)
	}

	rep := c.Report(time.Now(), health.Options{})
	if len(rep.Checks) < 80 {
		t.Fatalf("only %d checks were made", len(rep.Checks))
	}
	// Titles that are names: they stay as they are in every language.
	names := map[string]bool{"git": true, "Claude Code": true, "Codex": true, "OpenCode": true, "Antigravity CLI": true, "mine": true}
	for _, p := range worktree.CLIProviders {
		names[p.CLI()+" ("+p.Label()+")"] = true
	}
	same := func(where, english string, msg *i18n.Msg) {
		t.Helper()
		if english == "" && msg == nil {
			return
		}
		if msg == nil {
			t.Errorf("%s has no message: %q", where, english)
			return
		}
		if _, ok := i18n.Lookup(msg.Code); !ok {
			t.Errorf("%s names %s, which no message defines", where, msg.Code)
			return
		}
		// doctor pads an agent's kind into a column; the panel does not.
		if got := i18n.Render(msg); strings.Join(strings.Fields(got), " ") != strings.Join(strings.Fields(english), " ") ||
			!strings.Contains(english, "  ") && got != english {
			t.Errorf("%s: %s words %q, the English is %q", where, msg.Code, got, english)
		}
	}
	for _, ch := range rep.Checks {
		where := ch.ID + " (" + ch.Summary + ")"
		if ch.TitleMsg != nil || !names[ch.Title] {
			same(where+" title", ch.Title, ch.TitleMsg)
		}
		if ch.SummaryMsg == nil {
			t.Errorf("%s has no summary message", where)
		}
		same(where+" summary", ch.Summary, ch.SummaryMsg)
		if ch.ID != "security.secrets_key" || ch.ExplainMsg != nil {
			// A secrets key note that is a raw error has none.
			same(where+" explanation", ch.Explain, ch.ExplainMsg)
		}
		if f := ch.Fix; f != nil {
			same(where+" fix", f.Text, f.TextMsg)
			same(where+" fix's link", f.LinkLabel, f.LinkLabelMsg)
			same(where+" fix's button", f.ActionLabel, f.ActionLabelMsg)
		}
	}
	worded := map[string]bool{"schema": true, "backend": true, "remote": true, "auth": true, "secrets": true,
		"container": true, "host state": true, "socket state": true}
	for _, f := range rep.Facts {
		// A path, a version or a name has none.
		if worded[f.Label] || f.ValueMsg != nil {
			same("fact "+f.Label, f.Value, f.ValueMsg)
		}
	}
	for _, l := range rep.Logs {
		same("log "+l.Label, l.Label, l.LabelMsg)
		same("log "+l.Label+" note", l.Note, l.NoteMsg)
	}
}
