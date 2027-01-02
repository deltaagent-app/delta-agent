package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	deltaagent "deltaagent.app/delta-agent"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

func TestAgentUserScriptArgs(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("[storage]\ndata_dir = \""+data+"\"\n"+text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	plain := write("plain.toml", "")
	named := write("named.toml", "[agent_user]\nname = \"custom-agent\"\nhome_view = \"/srv/view\"\n")
	broken := write("broken.toml", "[agent_user\n")

	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{"defaults", []string{"setup", "--config", plain},
			[]string{"--config", plain, "--data-dir", data, "--agent", "delta-agent-runner", "--view", filepath.Join(data, "agent-home")}},
		{"configured account", []string{"setup", "--config", named, "--dry-run", "--disable-interop"},
			[]string{"--config", named, "--data-dir", data, "--agent", "custom-agent", "--view", "/srv/view", "--disable-interop", "--dry-run"}},
		{"flags win", []string{"setup", "--config", named, "--agent", "other", "--view", "/srv/other"},
			[]string{"--config", named, "--data-dir", data, "--agent", "other", "--view", "/srv/other"}},
		{"remove without a configuration", []string{"remove", "--config", broken, "--agent", "a", "--view", "/v"},
			[]string{"--remove", "--agent", "a", "--view", "/v"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := agentUserScriptArgs(tc.args, "linux", 1000)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("got %q, %v\nwant %q", got, err, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name string
		args []string
		goos string
		euid int
		want string
	}{
		{"root", []string{"setup", "--config", plain}, "linux", 0, "without sudo"},
		{"macOS", []string{"setup", "--config", plain}, "darwin", 501, "needs Linux"},
		{"unknown command", []string{"install"}, "linux", 1000, "unknown command"},
		{"extra argument", []string{"setup", "now"}, "linux", 1000, "takes no arguments"},
		{"remove with a broken configuration", []string{"remove", "--config", broken}, "linux", 1000, "--agent NAME --view DIR"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := agentUserScriptArgs(tc.args, tc.goos, tc.euid); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to say %q", err, tc.want)
			}
		})
	}
}

// The embedded script reaches root as one argument, which Linux caps at
// 128 KiB, and bash reads the arguments after it.
func TestAgentUserSudoArgs(t *testing.T) {
	if n := len(deltaagent.AgentUserScript); n == 0 || n >= 128<<10 {
		t.Fatalf("script is %d bytes", n)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	args := agentUserSudoArgs([]string{"--bogus"})
	if args[0] != "--" || args[1] != "bash" {
		t.Fatalf("args = %q", args[:2])
	}
	out, err := exec.Command(bash, args[2:]...).CombinedOutput()
	if err == nil || string(out) != "unknown argument: --bogus\n" {
		t.Errorf("bash = %v: %s", err, out)
	}
}

func TestAgentUserLoginArgs(t *testing.T) {
	if got := strings.Join(agentUserLoginArgs("runner", ""), " "); got != "-u runner -H -- /bin/sh -lc cd && exec claude" {
		t.Errorf("default account: %q", got)
	}
	got := agentUserLoginArgs("runner", "cacct_1")
	if len(got) != 9 || got[6] != orchestrator.ClaudeHomeLoginScript || got[8] != "cacct_1" {
		t.Errorf("added account: %q", got)
	}
}
