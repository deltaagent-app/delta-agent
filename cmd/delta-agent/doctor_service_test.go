package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/health"
)

// stubLoginService makes the checks see ls instead of this machine's
// service manager.
func stubLoginService(t *testing.T, ls loginService) {
	t.Helper()
	prev := lookupLoginService
	lookupLoginService = func(context.Context, checkEnv) loginService { return ls }
	t.Cleanup(func() { lookupLoginService = prev })
}

// loginServiceStates are the states the login service check words, each
// with the status and command it should give.
func loginServiceStates(t *testing.T) []struct {
	name    string
	ls      loginService
	status  health.Status
	command string
} {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "platform")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	def := serviceDef{Name: "platform", Binary: bin, Config: "/c.toml"}
	installed := func(st serviceState, outside bool) loginService {
		return loginService{Kind: "systemd", Installed: true, Unit: "delta-agent.service", Def: def, State: st, Outside: outside}
	}
	gone := installed(serviceState{Enabled: true}, false)
	gone.Def.Binary = filepath.Join(t.TempDir(), "platform")
	running := serviceState{Enabled: true, Running: true, PID: 7}
	self := filepath.Join(filepath.Dir(bin), "delta-agent")
	if err := os.WriteFile(self, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := installed(running, false)
	other.Self = self
	same := installed(running, false)
	same.Self, same.Checkout = bin, "/src/delta-agent"
	behind := same
	behind.Version, behind.Behind = "0.0.0-dev+g1a2b3c4", 3
	return []struct {
		name    string
		ls      loginService
		status  health.Status
		command string
	}{
		{"unusable", loginService{Kind: "systemd", Unusable: errors.New("no systemd user manager")}, health.Info, ""},
		{"none", loginService{Kind: "systemd"}, health.Info, "delta-agent service install"},
		{"running", installed(serviceState{Enabled: true, Running: true, PID: 7}, false), health.OK, ""},
		{"running, not at login", installed(serviceState{Running: true, PID: 7}, false), health.Info, "delta-agent service install"},
		{"disabled", installed(serviceState{}, false), health.Warn, "delta-agent service install"},
		{"outside", installed(serviceState{Enabled: true, Failed: true, Detail: "exit-code"}, true), health.Info, "delta-agent service start --replace"},
		{"failed", installed(serviceState{Enabled: true, Failed: true, Detail: "exit-code"}, false), health.Warn, "delta-agent service logs"},
		{"stopped", installed(serviceState{Enabled: true}, false), health.Info, "delta-agent service start"},
		{"binary gone", gone, health.Warn, "delta-agent service install"},
		{"another binary", other, health.Warn, self + " service install --name platform --config /c.toml"},
		{"this binary, up to date", same, health.OK, ""},
		{"behind its checkout", behind, health.Warn, "/src/delta-agent/scripts/restart.sh --build"},
	}
}

func TestLoginServiceCheck(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, tc := range loginServiceStates(t) {
		c, ok := loginServiceCheck(checkEnv{}, tc.ls)
		if !ok {
			t.Fatalf("%s: no check", tc.name)
		}
		got := ""
		if c.Fix != nil {
			got = c.Fix.Command
		}
		if c.Status != tc.status || got != tc.command || c.ID != "server.login_service" {
			t.Errorf("%s: %s %q (%s), want %s %q", tc.name, c.Status, got, c.Summary, tc.status, tc.command)
		}
	}
	// Nothing to say where Delta Agent installs no service.
	if _, ok := loginServiceCheck(checkEnv{}, loginService{}); ok {
		t.Error("a check without a service manager")
	}
	// Another configuration's commands name it.
	c, _ := loginServiceCheck(checkEnv{configPath: "/srv/p2/config.toml"}, loginService{Kind: "launchd"})
	if c.Fix == nil || c.Fix.Command != "delta-agent service install --config /srv/p2/config.toml" {
		t.Errorf("fix for another config: %+v", c.Fix)
	}
}

// Doctor and Settings › Health report the login service among the server's
// checks.
func TestCheckServerReportsLoginService(t *testing.T) {
	stubLoginService(t, loginService{Kind: "systemd", Installed: true, Unit: "delta-agent.service",
		Def:   serviceDef{Binary: os.Args[0]},
		State: serviceState{Enabled: true, Running: true, PID: 7}})
	cfg := newServiceWorld(t).cfg
	checks, _ := checksOf(func(r health.Reporter) { checkServer(context.Background(), checkEnv{cfg: cfg, server: true}, r) })
	c, ok := checks["server.login_service"]
	if !ok || c.Status != health.OK || !strings.Contains(c.Summary, "delta-agent.service, which runs (pid 7)") {
		t.Fatalf("login service check: %+v (%v)", c, ok)
	}
}

// A build knows its commit, so the checkout it was built in says how far it
// has moved on; a binary installed any other way has nothing to compare.
func TestCheckoutAhead(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com",
			"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	bin := filepath.Join(root, "bin", "delta-agent")
	for _, f := range []string{bin, filepath.Join(root, "scripts", "version.sh"), filepath.Join(root, "cmd", "delta-agent", "main.go")} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "first")
	git("tag", "v1.4.2")
	first := git("rev-parse", "--short", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "second")
	git("commit", "-q", "--allow-empty", "-m", "third")
	head := git("rev-parse", "--short", "HEAD")

	for ver, want := range map[string]int{
		"0.0.0-dev+g" + first:            2,
		"0.0.0-dev+g" + first + ".dirty": 2,
		"1.4.2":                          2,
		"1.4.2+dirty":                    2,
		"1.4.3-dev.2+g" + head:           0,
		"0.0.0-dev+gfffffff":             0, // a commit this checkout lacks
		"0.0.0-dev":                      0,
	} {
		if _, got := checkoutAhead(context.Background(), bin, ver); got != want {
			t.Errorf("%s: %d commits behind, want %d", ver, got, want)
		}
	}
	installed := filepath.Join(t.TempDir(), "bin", "delta-agent")
	if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if root, n := checkoutAhead(context.Background(), installed, "0.0.0-dev+g"+first); root != "" || n != 0 {
		t.Errorf("an installed binary has checkout %q, %d behind", root, n)
	}
}
