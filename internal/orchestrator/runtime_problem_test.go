package orchestrator

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runtimebackend"
)

// newHerdrOrchestrator runs the herdr backend against a session's socket in
// a config home of its own, with binary as the herdr program.
func newHerdrOrchestrator(t *testing.T, binary string, autoStart bool) (*Orchestrator, string) {
	t.Helper()
	// Unix socket paths are short; t.TempDir() can exceed the limit.
	home, err := os.MkdirTemp("", "hp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("XDG_CONFIG_HOME", home)
	socket, err := herdr.SocketPath("delta-agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	o, _ := newTestOrchestrator(t)
	cfg := *o.conf()
	cfg.Runtime.Backend = config.BackendHerdr
	cfg.Herdr.Binary = binary
	cfg.Herdr.AutoStart = autoStart
	o.cfg.Store(&cfg)
	hcfg, err := runtimebackend.ClientConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client, err := herdr.NewReconnecting(hcfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	o.h.Store(client)
	return o, socket
}

func TestHealthSaysWhyHerdrCannotBeUsed(t *testing.T) {
	const missing = "herdr-that-is-not-installed"
	installed := filepath.Join(t.TempDir(), "herdr")
	if err := os.WriteFile(installed, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	switchTo := ""
	if runtimebackend.HostSupported() {
		switchTo = config.BackendDirect
	}
	for _, tc := range []struct {
		name     string
		binary   string
		protocol int // of the server that answers; 0: none runs
		ok       bool
		problem  string
		hint     []string
	}{
		{"not installed", missing, 0, false, model.RuntimeMissing, []string{missing, "herdr " + herdr.MinVersion + " or later"}},
		{"installed, not running", installed, 0, false, "", []string{"cannot reach its runtime"}},
		{"too old", installed, 20, false, model.RuntimeProtocol, []string{"0.8.2", "protocol 20", "herdr " + herdr.MinVersion + " or later (protocol 22)"}},
		{"the version it needs", installed, 22, true, "", nil},
		{"newer", installed, 23, true, "", nil},
		{"running, its program elsewhere", missing, 22, true, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, socket := newHerdrOrchestrator(t, tc.binary, false)
			if tc.protocol > 0 {
				ln, err := net.Listen("unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = ln.Close() })
				host := &fakeBuildHost{t: t, socket: socket, ln: ln, version: "0.8.2", protocol: tc.protocol}
				go host.accept()
			}
			h := o.Health(context.Background())
			if h.OK != tc.ok || h.Problem != tc.problem {
				t.Fatalf("health = %+v, want ok %v, problem %q", h, tc.ok, tc.problem)
			}
			for _, want := range tc.hint {
				if !strings.Contains(h.Hint, want) {
					t.Errorf("hint %q lacks %q", h.Hint, want)
				}
			}
			if h.Hint != "" && i18n.Render(h.HintMsg) != h.Hint {
				t.Errorf("message words %q, hint is %q", i18n.Render(h.HintMsg), h.Hint)
			}
			if tc.problem == "" {
				if h.InstallURL != "" || h.SwitchTo != "" {
					t.Errorf("no known problem, yet install %q, switch to %q", h.InstallURL, h.SwitchTo)
				}
				return
			}
			if h.InstallURL != herdr.InstallURL || h.SwitchTo != switchTo {
				t.Errorf("install %q, switch to %q; want %q and %q", h.InstallURL, h.SwitchTo, herdr.InstallURL, switchTo)
			}
			if offered := strings.Contains(h.Hint, "terminal host"); offered != (switchTo != "") {
				t.Errorf("hint %q offers the terminal host: %v", h.Hint, offered)
			}
		})
	}
}

// A start that waited in vain says that herdr is missing, not that it timed
// out.
func TestStartWithoutHerdrSaysWhy(t *testing.T) {
	o, _ := newHerdrOrchestrator(t, "herdr-that-is-not-installed", true)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := asUnavailable(o.waitRuntimeReady(ctx, ""))
	if !errors.Is(err, ErrUnavailable) || !isBinaryMissing(err) {
		t.Fatalf("wait = %v", err)
	}
	if hint := health.Explain(err); !strings.Contains(hint, "herdr is not installed") {
		t.Fatalf("hint = %q", hint)
	}
}

// The built-in host's own trouble is not herdr's.
func TestHealthOfTheHostNamesNoHerdrProblem(t *testing.T) {
	socket := hostSocket(t)
	host := startFakeBuildHost(t, socket, "30c0d02", nil)
	o := newHostBuildOrchestrator(t, socket)
	_ = host.ln.Close()
	if h := o.Health(context.Background()); h.OK || h.Problem != "" || h.SwitchTo != "" {
		t.Fatalf("health = %+v", h)
	}
}
