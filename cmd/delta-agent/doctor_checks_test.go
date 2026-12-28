package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
)

func TestAuthCheck(t *testing.T) {
	cases := []struct {
		name    string
		srv     config.ServerConfig
		status  health.Status
		want    string
		install authInstall
	}{
		{name: "hashed token", srv: config.ServerConfig{TokenSHA256: "ab", Addr: "0.0.0.0:8789"}, status: health.OK, want: "SHA-256"},
		{name: "plain token", srv: config.ServerConfig{Token: "t", Addr: "127.0.0.1:8789"}, status: health.Warn, want: "plain text"},
		{name: "open on loopback", srv: config.ServerConfig{Addr: "127.0.0.1:8789"}, status: health.Warn, want: "this machine only"},
		{name: "open on localhost", srv: config.ServerConfig{Addr: "localhost:8789"}, status: health.Warn, want: "this machine only"},
		{name: "open on every address", srv: config.ServerConfig{Addr: ":8789"}, status: health.Fail, want: "listens on :8789"},
		{name: "open on a LAN address", srv: config.ServerConfig{Addr: "192.168.1.4:8789"}, status: health.Fail, want: "listens on"},
		{name: "open behind a public url", srv: config.ServerConfig{Addr: "127.0.0.1:8789", PublicURL: "https://p.example.ts.net"}, status: health.Fail, want: "public_url is https://p.example.ts.net"},
		{name: "open on the https listener", srv: config.ServerConfig{Addr: "127.0.0.1:8789", TLS: config.TLSFiles, HTTPSAddr: ":443"}, status: health.Fail, want: "listens on :443"},
		{name: "switched off", srv: config.ServerConfig{Addr: "127.0.0.1:8789", Auth: config.AuthOff}, status: health.Warn, want: "switched off"},
		{name: "switched off on every address", srv: config.ServerConfig{Addr: ":8789", Auth: config.AuthOff}, status: health.Fail, want: "listens on :8789"},
		{name: "never started", srv: config.ServerConfig{Addr: ":8789"}, status: health.OK, want: "next start", install: authInstall{fresh: true}},
		{name: "on without a token yet", srv: config.ServerConfig{Addr: "127.0.0.1:8789", Auth: config.AuthOn}, status: health.OK, want: "next start"},
		{name: "accounts alone", srv: config.ServerConfig{Addr: "127.0.0.1:8789", Auth: config.AuthOn}, status: health.OK, want: "accounts", install: authInstall{accounts: true}},
		{name: "accounts alone on every address", srv: config.ServerConfig{Addr: ":8789"}, status: health.Fail, want: "listens on :8789", install: authInstall{accounts: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := authCheck(config.Config{Server: tc.srv}, tc.install)
			if c.Status != tc.status || !strings.Contains(c.Summary, tc.want) {
				t.Fatalf("authCheck = %s %q", c.Status, c.Summary)
			}
			if c.Status != health.OK && c.Fix == nil {
				t.Fatalf("%s check without a fix", c.Status)
			}
		})
	}
}

// Before the first start the key is said to be locked by that start, not
// reported as stored in the open; with sign-in switched off it still is.
func TestSecretsKeyBeforeFirstStart(t *testing.T) {
	cfg := config.Config{Server: config.ServerConfig{Addr: "127.0.0.1:8789", DB: filepath.Join(t.TempDir(), "none.db")}}
	cfg.Storage.DataDir = filepath.Dir(cfg.Server.DB)
	if s := (checkEnv{cfg: cfg}).secretsKey(); !s.Protected || secretsKeyCheck(s).Status != health.OK {
		t.Errorf("before the first start = %+v", s)
	}
	cfg.Server.Auth = config.AuthOff
	if s := (checkEnv{cfg: cfg}).secretsKey(); s.Protected || secretsKeyCheck(s).Status != health.Warn {
		t.Errorf("with sign-in off = %+v", s)
	}
}

// stubAgents answers the agent CLIs' sign-in questions as the outputs say.
func stubAgents(t *testing.T, outputs map[string]agentcheck.Output) {
	t.Helper()
	prev := agentRunner
	agentRunner = func(_ context.Context, name string, args ...string) (agentcheck.Output, error) {
		key := filepath.Base(name) + " " + strings.Join(args, " ")
		out, ok := outputs[key]
		if !ok {
			return agentcheck.Output{}, errors.New("unexpected command " + key)
		}
		return out, nil
	}
	t.Cleanup(func() { agentRunner = prev })
}

func TestAgentSignInCheck(t *testing.T) {
	stubAgents(t, map[string]agentcheck.Output{
		"claude auth status --json":        {Stdout: []byte(`{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max"}`)},
		"codex login status":               {Stderr: []byte("Not logged in"), Exit: 1},
		"opencode auth list --format json": {Stdout: []byte("not json"), Exit: 2},
		"agy login --status":               {Stderr: []byte("Error: not signed in; run 'agy login' to sign in"), Exit: 1},
	})
	ctx := context.Background()
	cfg := config.Config{}
	if c := agentSignInCheck(ctx, cfg, "claude", "/bin/claude"); c.Status != health.OK || c.Summary != "Claude Code is signed in (Claude account (Max))" {
		t.Fatalf("claude = %+v", c)
	}
	if c := agentSignInCheck(ctx, cfg, "codex", "/bin/codex"); c.Status != health.Warn || c.Fix == nil || c.Fix.Command != "codex login" {
		t.Fatalf("codex = %+v", c)
	}
	if c := agentSignInCheck(ctx, cfg, "opencode", "/bin/opencode"); c.Status != health.Info || c.Detail == "" || c.Fix.Command != "opencode auth login" {
		t.Fatalf("opencode = %+v", c)
	}
	if c := agentSignInCheck(ctx, cfg, "agy", "/bin/agy"); c.Status != health.Warn || c.Fix == nil || c.Fix.Command != "agy login" {
		t.Fatalf("agy = %+v", c)
	}

	// Under an agent user the account's home counts, and the fix runs as it.
	view := t.TempDir()
	au := config.Config{AgentUser: config.AgentUserConfig{Name: "agent", HomeView: view}}
	c := agentSignInCheck(ctx, au, "codex", "/bin/codex")
	if c.Status != health.Warn || c.Fix.Command != "sudo -u agent -i codex login" || !strings.Contains(c.Summary, "agent user agent") {
		t.Fatalf("agent user codex = %+v", c)
	}
	if err := os.MkdirAll(filepath.Join(view, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(view, ".codex", "auth.json"), []byte(`{"x":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := agentSignInCheck(ctx, au, "codex", "/bin/codex"); c.Status != health.OK {
		t.Fatalf("agent user codex signed in = %+v", c)
	}
}

func TestAgentVersionCheck(t *testing.T) {
	r, _ := agentcheck.RangeFor("codex")
	// A supported version names the range Delta Agent was tested with.
	if c := agentVersionCheck("codex", "/bin/codex", r.Min, nil); c.Status != health.OK ||
		!strings.Contains(c.Summary, "("+r.Min+", tested with "+r.String()+")") {
		t.Fatalf("supported = %+v", c)
	}
	if c := agentVersionCheck("codex", "/bin/codex", "0.1.0", nil); c.Status != health.Warn || c.Fix == nil || c.Fix.Command != "npm install -g @openai/codex" {
		t.Fatalf("old = %+v", c)
	}
	// A version newer than tested is a warning, with the tested range.
	if c := agentVersionCheck("codex", "/bin/codex", "99.0.0", nil); c.Status != health.Warn ||
		!strings.Contains(c.Summary, "newer than the versions Delta Agent was tested with ("+r.String()+")") {
		t.Fatalf("new = %+v", c)
	}
	if c := agentVersionCheck("codex", "/bin/codex", "", errors.New("codex --version exited with status 1")); c.Status != health.Info || c.Detail == "" {
		t.Fatalf("unreadable = %+v", c)
	}
}

func TestCheckGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script stand-in")
	}
	run := func(script string) health.Check {
		dir := t.TempDir()
		if script != "" {
			if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir)
		var c health.Collector
		checkGit(context.Background(), &c)
		r := c.Report(time.Now(), health.Options{})
		if len(r.Checks) == 0 || r.Checks[0].ID != "tools.git" {
			t.Fatalf("checks = %+v", r.Checks)
		}
		return r.Checks[0]
	}
	if c := run(""); c.Status != health.Fail || c.Fix == nil {
		t.Fatalf("no git = %+v", c)
	}
	// A git that cannot run is no git: macOS ships such a stand-in.
	if c := run("#!/bin/sh\necho 'xcode-select: note: No developer tools were found' >&2\nexit 1\n"); c.Status != health.Fail ||
		c.Fix == nil || !strings.Contains(c.Detail, "No developer tools") {
		t.Fatalf("broken git = %+v", c)
	}
	if c := run("#!/bin/sh\necho hello\n"); c.Status != health.Warn || c.Explain == "" || c.Fix == nil {
		t.Fatalf("mute git = %+v", c)
	}
	if c := run("#!/bin/sh\necho git version 2.30.1\n"); c.Status != health.Warn || !strings.Contains(c.Summary, "older than 2.39") {
		t.Fatalf("old git = %+v", c)
	}
	if c := run("#!/bin/sh\necho 'git version 2.47.1 (Apple Git-154)'\n"); c.Status != health.OK || !strings.Contains(c.Summary, "git 2.47.1") {
		t.Fatalf("current git = %+v", c)
	}
}

func TestListensBeyondLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8789": false, "[::1]:8789": false, "localhost:8789": false,
		":8789": true, "0.0.0.0:8789": true, "box.tailnet:8789": true, "10.0.0.2:80": true,
	} {
		if got := config.ListensBeyondLoopback(addr); got != want {
			t.Errorf("ListensBeyondLoopback(%q) = %v, want %v", addr, got, want)
		}
	}
}
