package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// onHost makes the checks see another operating system for the test.
func onHost(t *testing.T, system string, terminalHost bool) {
	t.Helper()
	prevOS, prevSupported := hostOS, hostSupported
	hostOS, hostSupported = system, func() bool { return terminalHost }
	t.Cleanup(func() { hostOS, hostSupported = prevOS, prevSupported })
}

// onDisk makes the storage checks measure this much free space for the test.
func onDisk(t *testing.T, free uint64) {
	t.Helper()
	prev := diskSpace
	diskSpace = func(string) (uint64, uint64, error) { return free, 100 << 30, nil }
	t.Cleanup(func() { diskSpace = prev })
}

// healthAnswer answers like a Delta Agent server on database db, or like some
// other program when db is empty.
func healthAnswer(db string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if db == "" || r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "version": "test", "db": map[string]any{"path": db}})
	})
}

// checksOf runs one section and returns its checks by id.
func checksOf(run func(health.Reporter)) (map[string]health.Check, health.Report) {
	var c health.Collector
	run(&c)
	rep := c.Report(time.Now(), health.Options{})
	out := map[string]health.Check{}
	for _, ch := range rep.Checks {
		out[ch.ID] = ch
	}
	return out, rep
}

func TestCheckListeners(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "delta-agent.db")
	listen := func(h http.Handler) string {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	port := func(addr string) string {
		_, p, _ := net.SplitHostPort(addr)
		return p
	}
	// A port that was free a moment ago.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := ln.Addr().String()
	_ = ln.Close()
	ours, other, web := listen(healthAnswer(db)), listen(healthAnswer("/elsewhere/delta-agent.db")), listen(healthAnswer(""))

	for _, tc := range []struct {
		name, addr string
		status     health.Status
		want, fix  string
	}{
		{"free", free, health.OK, "is free", ""},
		{"this Delta Agent runs", ours, health.OK, "Delta Agent's server listens on", ""},
		{"another Delta Agent", other, health.Fail, "its database is /elsewhere/delta-agent.db", "Stop that server"},
		{"another program", web, health.Fail, "another program already listens on " + web, port(web)},
		{"not an address of this machine", "192.0.2.1:8789", health.Fail, "does not have the address", "[server] addr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Server.Addr, cfg.Server.DB = tc.addr, db
			checks, rep := checksOf(func(r health.Reporter) { checkListeners(context.Background(), checkEnv{cfg: cfg}, r) })
			c := checks["server.port"]
			if c.Status != tc.status || !strings.Contains(c.Summary, tc.want) || len(rep.Checks) != 1 {
				t.Fatalf("checks = %+v", rep.Checks)
			}
			if tc.status == health.OK {
				if c.Fix != nil {
					t.Fatalf("a listener that works has a fix: %+v", c.Fix)
				}
				return
			}
			if c.Explain == "" || c.Detail == "" || c.Fix == nil || !strings.Contains(c.Fix.Text+" "+c.Fix.Command, tc.fix) {
				t.Fatalf("failing listener = %+v, fix %+v", c, c.Fix)
			}
		})
	}

	// A running server's HTTPS listener is its own; with another program on
	// the plain address nothing vouches for it.
	cfg := config.Defaults()
	cfg.Server.DB, cfg.Server.TLS, cfg.Server.HTTPSAddr = db, config.TLSFiles, web
	cfg.Server.Addr = ours
	checks, _ := checksOf(func(r health.Reporter) { checkListeners(context.Background(), checkEnv{cfg: cfg}, r) })
	if c := checks["server.port.https"]; c.Status != health.OK {
		t.Fatalf("own https listener = %+v", c)
	}
	cfg.Server.Addr = free
	checks, _ = checksOf(func(r health.Reporter) { checkListeners(context.Background(), checkEnv{cfg: cfg}, r) })
	if c := checks["server.port.https"]; c.Status != health.Fail || !strings.Contains(c.Fix.Text, "https_addr") {
		t.Fatalf("taken https listener = %+v", c)
	}
	// Inside the server nothing is bound or asked.
	cfg.Server.Addr = "192.0.2.1:8789"
	checks, _ = checksOf(func(r health.Reporter) { checkListeners(context.Background(), checkEnv{cfg: cfg, server: true}, r) })
	if c := checks["server.port"]; c.Status != health.OK {
		t.Fatalf("in the server = %+v", c)
	}
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// stubPath puts only the named stand-in programs on PATH.
func stubPath(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// Whether a first task can run depends on one agent that is enabled,
// installed and signed in; doctor fails when there is none, and only then.
func TestAgentsReadiness(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-ins")
	}
	in := agentcheck.Output{Stdout: []byte(`{"loggedIn":true,"authMethod":"claude.ai"}`)}
	out := agentcheck.Output{Stdout: []byte(`{"loggedIn":false}`), Exit: 1}
	answers := func(claude agentcheck.Output) map[string]agentcheck.Output {
		return map[string]agentcheck.Output{
			"claude --version": {Stdout: []byte("2.1.300 (Claude Code)")}, "claude auth status --json": claude,
			"codex --version": {Stdout: []byte("codex-cli 0.174.0")}, "codex login status": {Stderr: []byte("Not logged in"), Exit: 1},
			"opencode --version": {Stdout: []byte("2.3.0")}, "opencode auth list --format json": {Stdout: []byte("[]")},
			"agy --version": {Stdout: []byte("1.6.1")}, "agy login --status": {Stdout: []byte("Signed in")},
		}
	}
	// database gives the configuration a database that edit fills.
	database := func(edit func(*store.Store) error) func(*testing.T, *config.Config) {
		return func(t *testing.T, cfg *config.Config) {
			st, err := store.Open(cfg.Server.DB)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := edit(st); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name      string
		installed []string
		allowed   []string
		custom    []config.CustomAgent
		claude    agentcheck.Output
		setup     func(*testing.T, *config.Config)
		fails     string // the failing check, or "" when ready
		fix       string
	}{
		{name: "nothing installed", fails: "agents.none", fix: "curl -fsSL https://claude.ai/install.sh | bash"},
		{name: "installed, not enabled", installed: []string{"claude", "codex"}, claude: in, fails: "agents.none", fix: "delta-agent config set agents.allowed=claude,codex"},
		{name: "enabled, not installed", allowed: []string{"claude"}, fails: "agents.usable"},
		{name: "signed out", installed: []string{"claude", "codex"}, allowed: []string{"codex", "claude"}, claude: out, fails: "agents.signed_in", fix: "claude auth login"},
		{name: "one signed in", installed: []string{"claude", "codex"}, allowed: []string{"codex", "claude"}, claude: in},
		{name: "one of them missing", installed: []string{"claude"}, allowed: []string{"codex", "claude"}, claude: in},
		{name: "sign-in unreadable", installed: []string{"claude"}, allowed: []string{"claude"}, claude: agentcheck.Output{Exit: 2}},
		{name: "OpenCode without a provider", installed: []string{"opencode"}, allowed: []string{"opencode"}},
		{name: "Antigravity CLI signed in", installed: []string{"agy"}, allowed: []string{"agy"}},
		{name: "a custom agent", installed: []string{"codex", "mine"}, allowed: []string{"codex"}, custom: []config.CustomAgent{{Kind: "mine", Binary: "mine"}}},
		{name: "another Claude account", installed: []string{"claude"}, allowed: []string{"claude"}, claude: out, setup: database(func(st *store.Store) error {
			return st.CreateClaudeAccount(context.Background(), model.ClaudeAccount{ID: "cla_work", Label: "Work", ConfigDir: "/home/x/.claude-work"})
		})},
		{name: "Codex on another provider", installed: []string{"codex"}, allowed: []string{"codex"}, setup: func(t *testing.T, _ *config.Config) {
			writeFile(t, filepath.Join(os.Getenv("HOME"), ".codex", "config.toml"), "model_provider = \"my-proxy\"\n")
		}},
		{name: "containers, Claude with a key helper", allowed: []string{"claude"}, setup: func(t *testing.T, cfg *config.Config) {
			cfg.Container.Enabled = true
			writeFile(t, filepath.Join(cfg.Container.Home, ".claude", "settings.json"), `{"apiKeyHelper":"/bin/key"}`)
		}},
		{name: "containers, signed out", allowed: []string{"codex"}, setup: func(_ *testing.T, cfg *config.Config) { cfg.Container.Enabled = true },
			fails: "agents.signed_in", fix: "delta-agent container login codex"},
		{name: "containers, signed in", allowed: []string{"codex"}, setup: func(t *testing.T, cfg *config.Config) {
			cfg.Container.Enabled = true
			writeFile(t, filepath.Join(cfg.Container.Home, ".codex", "auth.json"), `{"x":1}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("CODEX_HOME", "")
			cfg := config.Defaults()
			cfg.Storage.DataDir, cfg.Server.DB, cfg.Container.Home = dir, filepath.Join(dir, "delta-agent.db"), filepath.Join(dir, "home")
			cfg.Agents.Allowed, cfg.Agents.Custom = tc.allowed, tc.custom
			if tc.setup != nil {
				tc.setup(t, &cfg)
			}
			stubPath(t, tc.installed...)
			stubAgents(t, answers(tc.claude))
			checks, rep := checksOf(func(r health.Reporter) { checkAgents(context.Background(), checkEnv{cfg: cfg}, r) })
			if rep.Summary.Ready != (tc.fails == "") {
				t.Fatalf("ready = %v, checks %+v", rep.Summary.Ready, rep.Checks)
			}
			if tc.fails == "" {
				return
			}
			c := checks[tc.fails]
			if rep.Summary.Fail != 1 || c.Status != health.Fail || c.Explain == "" || c.Fix == nil || c.Fix.Command != tc.fix {
				t.Fatalf("%s = %+v, fix %+v; all: %+v", tc.fails, c, c.Fix, rep.Checks)
			}
		})
	}
}

// Before the first start there is no data directory; that is no failure as
// long as the server can make it. A full disk is a finding of its own.
func TestStorageBeforeFirstStart(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	home := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir = filepath.Join(home, ".local", "share", "platform")
	cfg.Server.DB = filepath.Join(cfg.Storage.DataDir, "delta-agent.db")
	for _, disk := range []struct {
		free uint64
		want health.Status
	}{{diskWarnBytes, health.OK}, {diskFailBytes - 1, health.Fail}} {
		onDisk(t, disk.free)
		checks, rep := checksOf(func(r health.Reporter) { checkStorage(context.Background(), checkEnv{cfg: cfg}, r) })
		if c := checks["storage.data_dir"]; c.Status != health.OK || !strings.Contains(c.Summary, "is created when the server starts") {
			t.Errorf("%d bytes free: storage.data_dir = %+v", disk.free, c)
		}
		if c := checks["storage.disk"]; c.Status != disk.want {
			t.Errorf("%d bytes free: storage.disk = %+v, want status %s", disk.free, c, disk.want)
		}
		for _, c := range rep.Checks {
			if c.ID != "storage.disk" && c.Status == health.Fail {
				t.Errorf("%d bytes free: %s failed: %+v", disk.free, c.ID, c)
			}
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("the check left %v in the home (%v)", entries, err)
	}
	if err := os.Chmod(home, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(home, 0o700) })
	checks, _ := checksOf(func(r health.Reporter) { checkStorage(context.Background(), checkEnv{cfg: cfg}, r) })
	c := checks["storage.data_dir"]
	if runtime.GOOS != "windows" && (c.Status != health.Fail || !strings.Contains(c.Summary, home+" is not writable") ||
		!strings.Contains(c.Fix.Command, cfg.Storage.DataDir)) {
		t.Fatalf("data directory in a closed home = %+v, fix %+v", c, c.Fix)
	}
}

func TestChecksByOperatingSystem(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-ins")
	}
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir, cfg.Server.DB = dir, filepath.Join(dir, "delta-agent.db")
	cfg.Server.Addr = "127.0.0.1:0"
	ctx := context.Background()
	stubPath(t)

	onHost(t, "darwin", true)
	checks, _ := checksOf(func(r health.Reporter) { checkSecurity(ctx, checkEnv{cfg: cfg}, r) })
	if c := checks["security.linux_only"]; c.Status != health.Info || c.Fix == nil || c.Fix.Command == "" {
		t.Fatalf("Linux-only protections on macOS = %+v", c)
	}
	for _, want := range []string{"prctl", "scratchpad", "OpenCode", "/proc"} {
		if !strings.Contains(health.Format(checks["security.host_features"]), want) {
			t.Fatalf("missing %q in macOS host diagnostics", want)
		}
	}
	if _, ok := checks["security.task_scope"]; ok {
		t.Fatal("macOS got a task scope check beside the summary")
	}
	contained := cfg
	contained.Container.Enabled = true
	checks, _ = checksOf(func(r health.Reporter) { checkSecurity(ctx, checkEnv{cfg: contained}, r) })
	if _, ok := checks["security.linux_only"]; ok || checks["security.task_scope"].Status != health.OK || checks["security.host_features"].Status != health.Info {
		t.Fatalf("containers on macOS = %+v", checks)
	}
	// A Mac without herdr can switch to the built-in host.
	cfg.Herdr.Session = "doctor-install-test"
	checks, _ = checksOf(func(r health.Reporter) { checkRuntime(ctx, checkEnv{cfg: cfg}, r) })
	c := checks["runtime.ping"]
	if c.Status != health.Fail || !strings.Contains(c.Summary, "herdr is not installed") || c.Fix == nil || c.Fix.Command != "delta-agent config set runtime.backend=direct" || c.Fix.Action != health.ActionUseHost || c.Fix.URL != herdr.InstallURL {
		t.Fatalf("herdr missing on macOS = %+v, fix %+v", c, c.Fix)
	}
	direct := cfg
	direct.Runtime.Backend = config.BackendDirect
	checks, _ = checksOf(func(r health.Reporter) { checkRuntime(ctx, checkEnv{cfg: direct}, r) })
	if c := checks["runtime.host"]; c.Status != health.Info || c.Fix != nil {
		t.Fatalf("terminal host on macOS = %+v", c)
	}

	onHost(t, "linux", true)
	checks, _ = checksOf(func(r health.Reporter) { checkRuntime(ctx, checkEnv{cfg: cfg}, r) })
	if c := checks["runtime.ping"]; c.Fix == nil || c.Fix.Command != "delta-agent config set runtime.backend=direct" ||
		c.Fix.Action != health.ActionUseHost || c.Fix.URL != herdr.InstallURL || !strings.Contains(c.Fix.Text, "herdr "+herdr.MinVersion+" or later") {
		t.Fatalf("herdr missing on Linux = %+v, fix %+v", c, c.Fix)
	}

	onHost(t, "windows", false)
	checks, rep := checksOf(func(r health.Reporter) { checkServer(ctx, checkEnv{cfg: cfg}, r) })
	if c := checks["server.os"]; c.Status != health.Fail || c.Fix == nil || rep.Summary.Ready {
		t.Fatalf("Windows = %+v", c)
	}
}

// serveHerdr answers pings and snapshots for session in a config home of its
// own, as a herdr of the given version and protocol does.
func serveHerdr(t *testing.T, session, version string, protocol int) {
	t.Helper()
	// Unix socket paths are short; t.TempDir() can exceed the limit.
	home, err := os.MkdirTemp("", "dh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("XDG_CONFIG_HOME", home)
	socket, err := herdr.SocketPath(session)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	answer := func(conn net.Conn) {
		defer conn.Close()
		var req struct {
			ID     string `json:"id"`
			Method string `json:"method"`
		}
		if json.NewDecoder(conn).Decode(&req) != nil {
			return
		}
		result := map[string]any{"type": "pong", "version": version, "protocol": protocol, "capabilities": map[string]any{}}
		if req.Method == "session.snapshot" {
			result = map[string]any{"type": "session_snapshot", "snapshot": map[string]any{"version": version, "protocol": protocol}}
		}
		_ = json.NewEncoder(conn).Encode(map[string]any{"id": req.ID, "result": result})
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go answer(conn)
		}
	}()
}

// A herdr that is too old keeps tasks from running and says what to install
// or switch to; one newer than Delta Agent was checked with only warns.
func TestHerdrVersions(t *testing.T) {
	ctx := context.Background()
	cfg := config.Defaults()
	cfg.Herdr.Session = "doctor-versions-test"
	for _, tc := range []struct {
		version  string
		protocol int
		id       string
		status   health.Status
		summary  string
	}{
		{"0.8.2", 20, "runtime.protocol", health.Fail, "herdr 0.8.2 speaks protocol 20; this Delta Agent needs 22 or later"},
		{"0.9.5", 22, "runtime.ping", health.OK, "herdr 0.9.5, protocol 22"},
		{"1.0.0", 23, "runtime.ping", health.Warn, "herdr 1.0.0 speaks protocol 23, newer than this Delta Agent was checked with (0.9.5, protocol 22)"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			onHost(t, "linux", true)
			serveHerdr(t, cfg.Herdr.Session, tc.version, tc.protocol)
			checks, rep := checksOf(func(r health.Reporter) {
				if c := checkRuntime(ctx, checkEnv{cfg: cfg}, r); c != nil {
					_ = c.Close()
				}
			})
			c := checks[tc.id]
			if c.Status != tc.status || c.Summary != tc.summary || i18n.Render(c.SummaryMsg) != tc.summary {
				t.Fatalf("check = %+v", c)
			}
			if ready := tc.status != health.Fail; rep.Summary.Ready != ready {
				t.Errorf("ready = %v, want %v", rep.Summary.Ready, ready)
			}
			if tc.status != health.Fail {
				return
			}
			line := health.Format(c)
			for _, want := range []string{
				"herdr to " + herdr.MinVersion + " or later", "built-in terminal host",
				": delta-agent config set runtime.backend=direct", herdr.InstallURL,
			} {
				if !strings.Contains(line, want) {
					t.Errorf("doctor's lines lack %q:\n%s", want, line)
				}
			}
			if c.Fix.Action != health.ActionUseHost {
				t.Errorf("fix = %+v, want the one-click switch", c.Fix)
			}
			// A backend chosen in Settings wins over config.toml, so no command.
			checks, _ = checksOf(func(r health.Reporter) { checkRuntime(ctx, checkEnv{cfg: cfg, fromSettings: true}, r) })
			if fix := checks[tc.id].Fix; fix.Command != "" || fix.Action != health.ActionUseHost {
				t.Errorf("fix with the backend from Settings = %+v", fix)
			}
		})
	}
}

func TestGitIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-ins")
	}
	git := filepath.Join(t.TempDir(), "git")
	for script, want := range map[string]health.Status{
		"#!/bin/sh\necho 'Ada <ada@example.com> 1 +0000'\n":                            health.OK,
		"#!/bin/sh\necho 'fatal: unable to auto-detect email address' >&2\nexit 128\n": health.Warn,
	} {
		if err := os.WriteFile(git, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		c := gitIdentityCheck(context.Background(), git)
		if c.Status != want || strings.Contains(health.Format(c), "ada@") {
			t.Fatalf("identity check for %q = %+v", script, c)
		}
		if want != health.OK && (c.Fix == nil || !strings.Contains(c.Fix.Command, "user.email")) {
			t.Fatalf("fix = %+v", c.Fix)
		}
	}
}

func TestInstallCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-ins")
	}
	stubPath(t)
	if got := health.InstallCommand("git"); got != "" {
		t.Fatalf("without a package manager = %q", got)
	}
	stubPath(t, "dnf", "brew")
	want := "sudo dnf install bubblewrap socat"
	if os.Getuid() == 0 {
		want = "dnf install bubblewrap socat"
	}
	if got := health.InstallCommand("bubblewrap", "socat"); got != want {
		t.Fatalf("installCommand = %q, want %q", got, want)
	}
}

// Doctor checks the server's configuration: what Settings stored counts,
// and one stored value that no longer applies does not take the rest along.
func TestEffectiveConfigFollowsSettings(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.Storage.DataDir, cfg.Server.DB = dir, filepath.Join(dir, "delta-agent.db")
	cfg.Agents.Allowed = nil

	if got, _, err := effectiveConfig(ctx, cfg); err != nil || len(got.AgentKinds()) != 0 {
		t.Fatalf("without a database: agents %v, err %v", got.AgentKinds(), err)
	}
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplySettingsChange(ctx, store.SettingsChange{Set: []model.SettingOverride{
		{Key: config.KeyAgentsAllowed, Value: []byte(`["claude"]`)},
		{Key: config.KeyRuntimeBackend, Value: []byte(`"direct"`)},
		{Key: config.KeyQueueMaxConcurrent, Value: []byte(`0`)},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	got, fromSettings, err := effectiveConfig(ctx, cfg)
	if err == nil || !strings.Contains(err.Error(), config.KeyQueueMaxConcurrent) {
		t.Fatalf("the skipped setting is not named: %v", err)
	}
	if kinds := got.AgentKinds(); len(kinds) != 1 || kinds[0] != "claude" || !got.Runtime.Direct() || !fromSettings {
		t.Fatalf("agents %v, backend %q, from Settings %v", kinds, got.Runtime.Backend, fromSettings)
	}
	if got.Queue.MaxConcurrent != cfg.Queue.MaxConcurrent {
		t.Fatalf("max_concurrent = %d, want the file's %d", got.Queue.MaxConcurrent, cfg.Queue.MaxConcurrent)
	}
}
