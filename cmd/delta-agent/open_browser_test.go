//go:build unix

package main

import (
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
)

func TestOpener(t *testing.T) {
	const link = "http://127.0.0.1:8789/#token=pll_AbC-123_x"
	for _, tc := range []struct {
		name      string
		goos      string
		wsl, task bool
		noTTY     bool
		env       map[string]string
		installed []string
		want      string // the program, "" for none
	}{
		{name: "mac", goos: "darwin", installed: []string{"open"}, want: "open"},
		{name: "linux desktop", goos: "linux", env: map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, installed: []string{"xdg-open"}, want: "xdg-open"},
		{name: "linux without a screen", goos: "linux", installed: []string{"xdg-open"}},
		{name: "linux without an opener", goos: "linux", env: map[string]string{"DISPLAY": ":0"}},
		{name: "over ssh", goos: "darwin", env: map[string]string{"SSH_CONNECTION": "x"}, installed: []string{"open"}},
		{name: "no terminal", goos: "darwin", noTTY: true, installed: []string{"open"}},
		{name: "a task's pane", goos: "darwin", task: true, installed: []string{"open"}},
		{name: "wsl", goos: "linux", wsl: true, installed: []string{"powershell.exe", "xdg-open"}, want: "powershell.exe"},
		{name: "wsl without Windows' PATH", goos: "linux", wsl: true, installed: []string{windowsPowerShell}, want: windowsPowerShell},
		{name: "wsl without interop", goos: "linux", wsl: true, env: map[string]string{"DISPLAY": ":0"}, installed: []string{"xdg-open"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv := desktop{goos: tc.goos, wsl: tc.wsl, terminal: !tc.noTTY, task: tc.task,
				getenv: func(k string) string { return tc.env[k] },
				look: func(name string) (string, error) {
					if slices.Contains(tc.installed, name) {
						return name, nil
					}
					return "", exec.ErrNotFound
				}}.opener(link)
			if tc.want == "" {
				if argv != nil {
					t.Fatalf("opens with %q", argv)
				}
				return
			}
			if len(argv) == 0 || argv[0] != tc.want {
				t.Fatalf("argv = %q, want %s", argv, tc.want)
			}
			if !tc.wsl {
				if !slices.Equal(argv[1:], []string{link}) {
					t.Fatalf("argv = %q", argv)
				}
				return
			}
			raw, err := base64.StdEncoding.DecodeString(argv[len(argv)-1])
			if err != nil {
				t.Fatal(err)
			}
			script := strings.ReplaceAll(string(raw), "\x00", "")
			if len(raw) != 2*len(script) || !strings.Contains(script, "TcpClient('127.0.0.1', 8789)") ||
				!strings.HasSuffix(script, "Start-Process '"+link+"'") {
				t.Fatalf("script = %q", script)
			}
		})
	}
}

// The opener is a real process, apart from this terminal's group.
func TestStartOpener(t *testing.T) {
	out := filepath.Join(t.TempDir(), "opened")
	if err := startOpener([]string{"/bin/sh", "-c", `printf %s "$1" >"$0.new" && mv "$0.new" "$0"`, out, "http://x/#token=pll_a"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := os.ReadFile(out)
		if err == nil {
			if string(got) != "http://x/#token=pll_a" {
				t.Fatalf("opened %q", got)
			}
			return
		}
		if !errors.Is(err, os.ErrNotExist) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Without an agent the server still starts, and doctor says so; any other
// failure gets no such promise.
func TestStartAnyway(t *testing.T) {
	agents := health.Check{ID: "agents.none", Group: health.GroupAgents, Status: health.Fail}
	other := health.Check{ID: "server.port", Group: "server", Status: health.Fail}
	if got := startAnyway([]health.Check{agents}); !strings.Contains(got, "run `delta-agent`") {
		t.Errorf("only an agent missing: %q", got)
	}
	for _, failing := range [][]health.Check{nil, {other}, {agents, other}} {
		if got := startAnyway(failing); got != "" {
			t.Errorf("%v: %q", failing, got)
		}
	}
}

// An agent installed where its own installer puts it is found, and what was on
// PATH before still comes first.
func TestAddAgentInstallDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	local, opencode := filepath.Join(home, ".local/bin"), filepath.Join(home, ".opencode/bin")
	for _, tc := range []struct{ path, want string }{
		{"/usr/bin", "/usr/bin:" + local + ":" + opencode},
		{local + ":/usr/bin", local + ":/usr/bin:" + opencode},
		{"", local + ":" + opencode},
	} {
		t.Setenv("PATH", tc.path)
		for range 2 {
			addAgentInstallDirs(config.Config{})
		}
		if got := os.Getenv("PATH"); got != tc.want {
			t.Errorf("PATH %q became %q, want %q", tc.path, got, tc.want)
		}
	}
	t.Setenv("PATH", "/usr/bin")
	addAgentInstallDirs(config.Config{AgentUser: config.AgentUserConfig{Name: "agents"}})
	if got := os.Getenv("PATH"); got != "/usr/bin" {
		t.Errorf("with an agent user PATH became %q", got)
	}
}
