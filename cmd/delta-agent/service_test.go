package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
)

// fakeSystemctl answers like a systemd user manager with one unit.
type fakeSystemctl struct {
	calls   []string
	loaded  bool
	enabled bool
	active  bool
	failed  bool
	pid     int
	// failStart makes the next start fail the way a server that exits at
	// once does.
	failStart bool
	version   string
	// onStart runs when a start or restart brings the server up.
	onStart func()
}

func (f *fakeSystemctl) run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	if name == "loginctl" {
		return "", nil
	}
	if len(args) > 0 && args[0] == "--version" {
		if f.version == "" {
			return "systemd 256 (256.7-1)\n", nil
		}
		return f.version, nil
	}
	switch args[1] {
	case "show":
		load, activeState, sub, unitFile, result := "not-found", "inactive", "dead", "", "success"
		if f.loaded {
			load = "loaded"
			unitFile = "disabled"
		}
		if f.enabled {
			unitFile = "enabled"
		}
		if f.active {
			activeState, sub = "active", "running"
		}
		if f.failed {
			activeState, sub, result = "failed", "failed", "exit-code"
		}
		return fmt.Sprintf("LoadState=%s\nActiveState=%s\nSubState=%s\nMainPID=%d\nUnitFileState=%s\nResult=%s\nExecMainStatus=0\n",
			load, activeState, sub, f.pid, unitFile, result), nil
	case "daemon-reload":
	case "enable":
		f.loaded, f.enabled = true, true
	case "disable":
		f.enabled, f.active, f.pid = false, false, 0
	case "start", "restart":
		if f.failStart {
			f.failed, f.active, f.pid = true, false, 0
			return "", nil
		}
		f.active, f.failed, f.pid = true, false, f.pid+100
		if f.onStart != nil {
			f.onStart()
		}
	case "stop":
		f.active, f.pid = false, 0
	}
	return "", nil
}

// usableSystemd is the systemd manager whose user manager always answers.
type usableSystemd struct{ *systemdUser }

func (usableSystemd) Usable(context.Context) error { return nil }

// serviceWorld is one test's machine: a home with a config, a fake service
// manager and a Delta Agent server that answers once it should.
type serviceWorld struct {
	t      *testing.T
	home   string
	cfg    config.Config
	cfgDir string
	ctl    *fakeSystemctl
	out    bytes.Buffer
	errOut bytes.Buffer
	// outside is the pid of a server running outside the service, or 0.
	outside    int
	terminated []int
	clock      time.Time
	shown      [][]string
	opened     []string
	env        map[string]string
}

func newServiceWorld(t *testing.T) *serviceWorld {
	t.Helper()
	home := t.TempDir()
	w := &serviceWorld{t: t, home: home, ctl: &fakeSystemctl{}, clock: time.Unix(1_700_000_000, 0)}
	w.cfgDir = filepath.Join(home, ".config", "delta-agent")
	data := filepath.Join(home, ".local", "share", "delta-agent")
	w.cfg = config.Defaults()
	w.cfg.Storage.DataDir = data
	w.cfg.Server.DB = filepath.Join(data, "delta-agent.db")
	w.cfg.Server.Addr = "127.0.0.1:8789"
	w.env = map[string]string{"PATH": "/home/u/.local/bin:/usr/bin", "LANG": "C.UTF-8"}
	return w
}

func (w *serviceWorld) defaultConfig() string { return filepath.Join(w.cfgDir, "config.toml") }

// binary is the delta-agent executable the service runs; no file is there.
func (w *serviceWorld) binary() string { return filepath.Join(w.home, "bin", "delta-agent") }

func (w *serviceWorld) cli() serviceCLI {
	mgr := usableSystemd{&systemdUser{run: w.ctl.run, getenv: func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return filepath.Join(w.home, ".config")
		}
		return ""
	}, home: w.home, user: "u", lingerDir: filepath.Join(w.home, "linger")}}
	return w.cliWith(mgr)
}

func (w *serviceWorld) cliWith(mgr serviceManager) serviceCLI {
	return serviceCLI{
		openLink: func(_ context.Context, link string) bool { w.opened = append(w.opened, link); return true },
		out:      &w.out, errOut: &w.errOut, getenv: func(k string) string { return w.env[k] },
		mgr: mgr, goos: "linux",
		loadConfig: func(path string) (config.Config, error) {
			cfg := w.cfg
			if path != w.defaultConfig() {
				cfg.Server.Addr = "127.0.0.1:8790"
				cfg.Server.DB = filepath.Join(filepath.Dir(path), "delta-agent.db")
				cfg.Storage.DataDir = filepath.Dir(path)
			}
			return cfg, nil
		},
		configPath: func() (string, error) { return w.defaultConfig(), nil },
		binary:     func() (string, error) { return w.binary(), nil },
		home:       func() (string, error) { return w.home, nil },
		probe: func(_ context.Context, addr string) (string, int) {
			switch {
			case w.outside > 0:
				return w.cfg.Server.DB, w.outside
			case w.ctl.active && addr == w.cfg.Server.Addr:
				return w.cfg.Server.DB, w.ctl.pid
			}
			return "", 0
		},
		dbLocked:  func(config.Config) bool { return w.outside > 0 },
		holder:    func(config.Config) int { return w.outside },
		terminate: func(pid int) error { w.terminated = append(w.terminated, pid); return nil },
		sleep: func(d time.Duration) {
			w.clock = w.clock.Add(d)
			// The outside server lets the database go a little after SIGTERM.
			if len(w.terminated) > 0 && w.clock.Sub(time.Unix(1_700_000_000, 0)) > 2*time.Second {
				w.outside = 0
			}
		},
		now:  func() time.Time { return w.clock },
		show: func(argv []string) error { w.shown = append(w.shown, argv); return nil },
	}
}

func (w *serviceWorld) run(args ...string) int {
	w.t.Helper()
	w.out.Reset()
	w.errOut.Reset()
	return w.cli().main(context.Background(), args)
}

func (w *serviceWorld) unitFile(name string) string {
	return filepath.Join(w.home, ".config", "systemd", "user", name+".service")
}

func (w *serviceWorld) called(want string) bool { return slices.Contains(w.ctl.calls, want) }

func TestServiceInstallStartsAtLogin(t *testing.T) {
	w := newServiceWorld(t)
	if code := w.run("install"); code != 0 {
		t.Fatalf("install: %d\n%s%s", code, w.out.String(), w.errOut.String())
	}
	unit, err := os.ReadFile(w.unitFile("delta-agent"))
	if err != nil {
		t.Fatal(err)
	}
	def, ok := parseSystemdUnit(unit)
	if !ok || def.Binary != w.binary() || def.Config != w.defaultConfig() ||
		def.Log != filepath.Join(w.cfg.Storage.DataDir, "server.log") {
		t.Fatalf("unit:\n%s", unit)
	}
	if !slices.Contains(def.Env, serviceEnv{"PATH", "/home/u/.local/bin:/usr/bin"}) {
		t.Errorf("the shell's PATH is not the service's: %v", def.Env)
	}
	for _, want := range []string{"systemctl --user daemon-reload", "systemctl --user enable delta-agent.service", "systemctl --user start delta-agent.service"} {
		if !w.called(want) {
			t.Errorf("no %q in %v", want, w.ctl.calls)
		}
	}
	if !strings.Contains(w.out.String(), "Delta Agent runs at http://127.0.0.1:8789 (pid 100)") {
		t.Errorf("install said:\n%s", w.out.String())
	}
	// The data directory exists, owner-only, before the log is appended to.
	if info, err := os.Stat(w.cfg.Storage.DataDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("data dir: %v %v", info, err)
	}

	// Installing again changes nothing and leaves the server running.
	w.ctl.calls = nil
	if code := w.run("install"); code != 0 || w.called("systemctl --user restart delta-agent.service") {
		t.Fatalf("a second install restarted: %d %v", code, w.ctl.calls)
	}
	if !strings.Contains(w.out.String(), "up to date") || !strings.Contains(w.out.String(), "It runs (pid 100)") {
		t.Errorf("second install said:\n%s", w.out.String())
	}

	// A new PATH changes the unit, and the running server is restarted on it.
	w.env["PATH"] = "/new/bin:/usr/bin"
	w.ctl.calls = nil
	if code := w.run("install"); code != 0 || !w.called("systemctl --user restart delta-agent.service") {
		t.Fatalf("a changed install did not restart: %d %v\n%s", code, w.ctl.calls, w.out.String())
	}
	if !strings.Contains(w.out.String(), "Updated") || !strings.Contains(w.out.String(), "agents keep running") {
		t.Errorf("changed install said:\n%s", w.out.String())
	}
}

// A server started by hand holds the database: the service is not started
// beside it unless --replace stops it first.
func TestServiceInstallBesideARunningServer(t *testing.T) {
	w := newServiceWorld(t)
	w.outside = 4321
	if code := w.run("install"); code != 0 {
		t.Fatalf("install: %d %s", code, w.errOut.String())
	}
	if w.called("systemctl --user start delta-agent.service") || len(w.terminated) > 0 {
		t.Fatalf("started beside a running server: %v %v", w.ctl.calls, w.terminated)
	}
	if !strings.Contains(w.out.String(), "(pid 4321) already runs outside the service") ||
		!strings.Contains(w.out.String(), "delta-agent service start --replace") {
		t.Errorf("install said:\n%s", w.out.String())
	}
	if !w.called("systemctl --user enable delta-agent.service") {
		t.Error("the service does not start at login")
	}

	if code := w.run("start", "--replace"); code != 0 {
		t.Fatalf("start --replace: %d %s", code, w.errOut.String())
	}
	if !slices.Equal(w.terminated, []int{4321}) || !w.called("systemctl --user start delta-agent.service") {
		t.Fatalf("terminated %v, calls %v", w.terminated, w.ctl.calls)
	}
	if !strings.Contains(w.out.String(), "Stopping the server running outside the service (pid 4321)") {
		t.Errorf("start --replace said:\n%s", w.out.String())
	}
}

func TestServiceInstallRefusals(t *testing.T) {
	w := newServiceWorld(t)
	// Someone else's delta-agent.service is left alone.
	if err := os.MkdirAll(filepath.Dir(w.unitFile("delta-agent")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.unitFile("delta-agent"), []byte("[Service]\nExecStart=/bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := w.run("install"); code != 1 || !strings.Contains(w.errOut.String(), "not written by delta-agent service install") {
		t.Fatalf("a foreign unit was overwritten: %d %s", code, w.errOut.String())
	}
	if err := os.Remove(w.unitFile("delta-agent")); err != nil {
		t.Fatal(err)
	}

	if code := w.run("install"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	// A second config needs a name of its own; then it gets one.
	second := filepath.Join(w.home, "second", "config.toml")
	if code := w.run("install", "--config", second); code != 1 || !strings.Contains(w.errOut.String(), "pass --name") {
		t.Fatalf("the first service was taken over: %d %s", code, w.errOut.String())
	}
	if code := w.run("install", "--config", second, "--name", "delta-agent-2", "--no-start"); code != 0 {
		t.Fatalf("second: %d %s", code, w.errOut.String())
	}
	// The same config under a third name would fight the second over it.
	if code := w.run("install", "--config", second, "--name", "platform-3"); code != 1 ||
		!strings.Contains(w.errOut.String(), "already serves") {
		t.Fatalf("one config, two services: %d %s", code, w.errOut.String())
	}
	if code := w.run("install", "--name", "a/b"); code != 2 {
		t.Fatalf("a bad name: %d", code)
	}
}

func TestServiceStatus(t *testing.T) {
	w := newServiceWorld(t)
	if code := w.run("status"); code != serviceExitNotInstalled || !strings.Contains(w.out.String(), "not installed") {
		t.Fatalf("status before install: %d %s", code, w.out.String())
	}
	if code := w.run("install"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	if code := w.run("status"); code != 0 {
		t.Fatalf("status: %d", code)
	}
	for _, want := range []string{"login service: running (pid 100)", "systemd user service delta-agent.service",
		"starts   at login\n", "binary   " + w.binary() + " (missing", "url      http://127.0.0.1:8789"} {
		if !strings.Contains(w.out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, w.out.String())
		}
	}
	// --json, and the service found by the config it serves.
	if code := w.run("status", "--json", "--config", w.defaultConfig()); code != 0 {
		t.Fatalf("status --json: %d %s", code, w.errOut.String())
	}
	var s serviceStatusJSON
	if err := json.Unmarshal(w.out.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Name != "delta-agent" || s.Unit != "delta-agent.service" || !s.Installed || !s.Enabled || !s.Running || s.PID != 100 ||
		s.Manager != "systemd" || !s.BinaryMissing || s.Boot {
		t.Errorf("status --json: %+v", s)
	}
	if code := w.run("status", "--quiet", "--config", filepath.Join(w.home, "other.toml")); code != serviceExitNotInstalled || w.out.Len() > 0 {
		t.Errorf("another config's status: %d %q", code, w.out.String())
	}
	// Linger shows as starting at boot.
	if err := os.MkdirAll(filepath.Join(w.home, "linger"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.home, "linger", "u"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w.run("status")
	if !strings.Contains(w.out.String(), "at login, and at boot") {
		t.Errorf("linger not shown:\n%s", w.out.String())
	}

	if code := w.run("stop"); code != 0 || !w.called("systemctl --user stop delta-agent.service") {
		t.Fatalf("stop: %d %v", code, w.ctl.calls)
	}
	if !strings.Contains(w.out.String(), "agents keep running") {
		t.Errorf("stop said:\n%s", w.out.String())
	}
	if code := w.run("status", "--quiet"); code != serviceExitStopped {
		t.Errorf("status after stop: %d", code)
	}
	w.ctl.calls = nil
	if code := w.run("stop"); code != 0 || w.called("systemctl --user stop delta-agent.service") {
		t.Errorf("stopping a stopped service: %d %v", code, w.ctl.calls)
	}
	if code := w.run("restart"); code != 0 || !w.called("systemctl --user start delta-agent.service") {
		t.Errorf("restart of a stopped service: %d %v", code, w.ctl.calls)
	}
	if code := w.run("restart"); code != 0 || !w.called("systemctl --user restart delta-agent.service") {
		t.Errorf("restart: %d %v", code, w.ctl.calls)
	}
}

func TestServiceStartFails(t *testing.T) {
	w := newServiceWorld(t)
	if code := w.run("install", "--no-start"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	if err := os.MkdirAll(w.cfg.Storage.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.cfg.Storage.DataDir, "server.log"), []byte("level=ERROR msg=\"load config\" err=boom\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.ctl.failStart = true
	if code := w.run("start"); code != 1 {
		t.Fatalf("a failed start: %d", code)
	}
	if !strings.Contains(w.errOut.String(), "did not start (exit-code)") || !strings.Contains(w.errOut.String(), "err=boom") {
		t.Errorf("start said:\n%s", w.errOut.String())
	}
	if !w.called("systemctl --user reset-failed delta-agent.service") {
		t.Error("an earlier failure was not cleared before the start")
	}
}

func TestServiceUninstall(t *testing.T) {
	w := newServiceWorld(t)
	if code := w.run("uninstall"); code != 0 || !strings.Contains(w.out.String(), "not installed") {
		t.Fatalf("uninstall of nothing: %d %s", code, w.out.String())
	}
	if code := w.run("install"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	if code := w.run("uninstall"); code != 0 {
		t.Fatalf("uninstall: %d %s", code, w.errOut.String())
	}
	if _, err := os.Stat(w.unitFile("delta-agent")); !os.IsNotExist(err) {
		t.Errorf("the unit is still there: %v", err)
	}
	if !w.called("systemctl --user disable --now delta-agent.service") || w.ctl.calls[len(w.ctl.calls)-2] != "systemctl --user daemon-reload" {
		t.Errorf("calls %v", w.ctl.calls)
	}
	if !strings.Contains(w.out.String(), "no longer starts at login") || !strings.Contains(w.out.String(), "agents keep running") {
		t.Errorf("uninstall said:\n%s", w.out.String())
	}
}

func TestServiceLogs(t *testing.T) {
	w := newServiceWorld(t)
	if code := w.run("logs"); code != serviceExitNotInstalled {
		t.Fatalf("logs before install: %d", code)
	}
	if code := w.run("install"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	log := filepath.Join(w.cfg.Storage.DataDir, "server.log")
	if err := os.WriteFile(log, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := w.run("logs", "-f", "-n", "10"); code != 0 {
		t.Fatalf("logs: %d %s", code, w.errOut.String())
	}
	if want := []string{"tail", "-n", "10", "-F", log}; len(w.shown) != 1 || !slices.Equal(w.shown[0], want) {
		t.Errorf("logs ran %v, want %v", w.shown, want)
	}
	// systemd 239 keeps the output in the journal.
	w.ctl.version = "systemd 239 (239-74.el8)\n"
	w.env["PATH"] = "/changed"
	if code := w.run("install"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	w.shown = nil
	if code := w.run("logs"); code != 0 {
		t.Fatalf("journal logs: %d %s", code, w.errOut.String())
	}
	if want := []string{"journalctl", "--user", "-u", "delta-agent.service", "-n", "50"}; len(w.shown) != 1 || !slices.Equal(w.shown[0], want) {
		t.Errorf("logs ran %v, want %v", w.shown, want)
	}
}

func TestServiceBoot(t *testing.T) {
	w := newServiceWorld(t)
	if code := w.run("install", "--boot", "--no-start"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	if !w.called("loginctl enable-linger u") || !strings.Contains(w.out.String(), "starts at boot too") {
		t.Errorf("--boot: %v\n%s", w.ctl.calls, w.out.String())
	}
	// launchd has no boot-time user agents.
	l := &launchdAgent{run: w.ctl.run, home: w.home, uid: 501}
	w.out.Reset()
	w.errOut.Reset()
	if code := w.cliWith(launchdUsable{l}).main(context.Background(), []string{"install", "--boot"}); code != 1 ||
		!strings.Contains(w.errOut.String(), "--boot") {
		t.Errorf("launchd --boot: %d %s", code, w.errOut.String())
	}
}

func TestServiceUnsupportedSystem(t *testing.T) {
	w := newServiceWorld(t)
	cli := w.cliWith(nil)
	cli.goos = "windows"
	if code := cli.main(context.Background(), []string{"install"}); code != 1 || !strings.Contains(w.errOut.String(), "not on windows") {
		t.Errorf("windows: %d %s", code, w.errOut.String())
	}
}

// fakeLaunchctl answers like launchd with one agent.
type fakeLaunchctl struct {
	calls    []string
	loaded   bool
	running  bool
	disabled bool
	pid      int
}

func (f *fakeLaunchctl) run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch args[0] {
	case "print-disabled":
		if f.disabled {
			return "\t\"local.delta-agent\" => disabled\n", nil
		}
		return "", nil
	case "print":
		if !f.loaded {
			return "Could not find service", fmt.Errorf("exit status 113")
		}
		state := "not running"
		if f.running {
			state = "running"
		}
		return fmt.Sprintf("\tstate = %s\n\tpid = %d\n\tlast exit code = 0\n", state, f.pid), nil
	case "bootstrap":
		f.loaded, f.running, f.pid = true, true, 900
	case "bootout":
		f.loaded, f.running = false, false
	case "enable":
		f.disabled = false
	}
	return "", nil
}

type launchdUsable struct{ *launchdAgent }

func (launchdUsable) Usable(context.Context) error { return nil }

func TestLaunchdAgent(t *testing.T) {
	home := t.TempDir()
	ctl := &fakeLaunchctl{disabled: true}
	gone := map[int]bool{}
	l := &launchdAgent{run: ctl.run, home: home, uid: 501,
		alive: func(pid int) bool { return !gone[pid] },
		sleep: func(time.Duration) { gone[900] = true }}
	ctx := context.Background()
	if l.File("delta-agent") != filepath.Join(home, "Library", "LaunchAgents", "local.delta-agent.plist") ||
		l.NameOf("local.delta-agent-2.plist") != "delta-agent-2" || l.NameOf("com.apple.x.plist") != "" {
		t.Fatal("paths")
	}
	if err := l.Register(ctx, "delta-agent"); err != nil || ctl.disabled {
		t.Fatalf("register: %v %v", err, ctl.calls)
	}
	if err := l.Start(ctx, "delta-agent"); err != nil {
		t.Fatal(err)
	}
	want := "launchctl bootstrap gui/501 " + l.File("delta-agent")
	if ctl.calls[len(ctl.calls)-1] != want {
		t.Fatalf("start ran %v, want %s", ctl.calls, want)
	}
	st, err := l.State(ctx, "delta-agent")
	if err != nil || st != (serviceState{Loaded: true, Enabled: true, Running: true, PID: 900}) {
		t.Fatalf("state %+v %v", st, err)
	}
	ctl.calls = nil
	if err := l.Start(ctx, "delta-agent"); err != nil || slices.ContainsFunc(ctl.calls, func(c string) bool { return strings.Contains(c, "bootstrap") }) {
		t.Fatalf("a running agent was started again: %v", ctl.calls)
	}
	// Stop unloads the job and waits for the server to exit.
	if err := l.Stop(ctx, "delta-agent"); err != nil || !gone[900] || !slices.Contains(ctl.calls, "launchctl bootout gui/501/local.delta-agent") {
		t.Fatalf("stop: %v %v", err, ctl.calls)
	}
	// A loaded job that does not run is reloaded, so a changed plist starts.
	ctl.loaded, ctl.running = true, false
	ctl.calls = nil
	if err := l.Start(ctx, "delta-agent"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ctl.calls[len(ctl.calls)-2:], []string{"launchctl bootout gui/501/local.delta-agent", want}) {
		t.Errorf("restart of a loaded job ran %v", ctl.calls)
	}
}

// The whole install against launchd, through the CLI.
func TestServiceInstallLaunchd(t *testing.T) {
	w := newServiceWorld(t)
	ctl := &fakeLaunchctl{}
	l := &launchdAgent{run: ctl.run, home: w.home, uid: 501, alive: func(int) bool { return false }}
	cli := w.cliWith(launchdUsable{l})
	cli.goos = "darwin"
	cli.probe = func(context.Context, string) (string, int) {
		if ctl.running {
			return w.cfg.Server.DB, ctl.pid
		}
		return "", 0
	}
	if code := cli.main(context.Background(), []string{"install"}); code != 0 {
		t.Fatalf("install: %d %s", code, w.errOut.String())
	}
	data, err := os.ReadFile(l.File("delta-agent"))
	if err != nil {
		t.Fatal(err)
	}
	def, ok := parseLaunchdPlist(data)
	if !ok || def.Name != "delta-agent" || def.Config != w.defaultConfig() || def.Home != w.home {
		t.Fatalf("plist:\n%s", data)
	}
	if !strings.Contains(w.out.String(), "launchd agent local.delta-agent") || !strings.Contains(w.out.String(), "(pid 900)") {
		t.Errorf("install said:\n%s", w.out.String())
	}
}

// A misspelt command never starts a server: an older binary without
// `service` would have served on `delta-agent service status`.
func TestServeRefusesUnknownCommand(t *testing.T) {
	if code := runServe([]string{"servce"}); code != 2 {
		t.Fatalf("runServe(servce) = %d, want 2", code)
	}
}

// The first start makes the operator token and writes its one-time link to
// the log; install repeats it, since the service has no terminal. A link an
// earlier start left in the log is not shown again.
func TestServiceShowsFirstSignInLink(t *testing.T) {
	w := newServiceWorld(t)
	log := filepath.Join(w.cfg.Storage.DataDir, "server.log")
	appendLog := func(line string) {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(w.cfg.Storage.DataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	appendLog("  http://127.0.0.1:8789/#token=pll_old")
	first := "http://127.0.0.1:8789/#token=pll_AbC-123_x"
	w.ctl.onStart = func() {
		appendLog("time=… level=INFO msg=starting")
		appendLog("\nPlatform asks for a sign-in. Open this link to sign your browser in:\n\n  " + first)
	}
	if code := w.run("install"); code != 0 {
		t.Fatalf("install: %d\n%s%s", code, w.out.String(), w.errOut.String())
	}
	out := w.out.String()
	if !strings.Contains(out, "Open this link once to sign your browser in:\n  "+first+"\n") ||
		strings.Contains(out, "pll_old") {
		t.Fatalf("install said:\n%s", out)
	}
	if !slices.Equal(w.opened, []string{first}) {
		t.Fatalf("opened %q, want the new link once", w.opened)
	}

	// A restart whose server made no new link says nothing of signing in.
	w.ctl.onStart = func() { appendLog("time=… level=INFO msg=starting") }
	if code := w.run("restart"); code != 0 {
		t.Fatalf("restart: %d\n%s%s", code, w.out.String(), w.errOut.String())
	}
	if strings.Contains(w.out.String(), "sign-in") || strings.Contains(w.out.String(), "pll_") {
		t.Fatalf("restart repeated an old link:\n%s", w.out.String())
	}
}

// A service can be reinstalled from any shell: --keep-env leaves the service the environment it has.
func TestServiceInstallKeepsEnvironment(t *testing.T) {
	w := newServiceWorld(t)
	w.env["PATH"] = "/of/the/service"
	if code := w.run("install"); code != 0 {
		t.Fatal(w.errOut.String())
	}
	w.env["PATH"] = "/of/this/shell"
	path := func() string {
		data, err := os.ReadFile(w.unitFile("delta-agent"))
		if err != nil {
			t.Fatal(err)
		}
		def, _ := parseSystemdUnit(data)
		for _, e := range def.Env {
			if e.Key == "PATH" {
				return e.Value
			}
		}
		return ""
	}
	if code := w.run("install", "--keep-env"); code != 0 || path() != "/of/the/service" {
		t.Fatalf("install --keep-env: %d, PATH %q", code, path())
	}
	if code := w.run("install"); code != 0 || path() != "/of/this/shell" {
		t.Fatalf("install: %d, PATH %q", code, path())
	}
}
