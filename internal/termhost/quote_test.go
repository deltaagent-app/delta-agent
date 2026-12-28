package termhost

import (
	"slices"
	"strings"
	"testing"
)

func TestCommandLine(t *testing.T) {
	cases := []struct {
		shell string
		argv  []string
		want  string
	}{
		{"/bin/bash", []string{"claude", "--session-id", "0b1c"}, "claude --session-id 0b1c"},
		{"/bin/bash", []string{"claude", "--append-system-prompt", "it's a test"}, `claude --append-system-prompt 'it'\''s a test'`},
		{"/bin/zsh", []string{"codex", ""}, "codex ''"},
		{"/usr/bin/fish", []string{"opencode", `a\b 'c'`}, `opencode 'a\\b \'c\''`},
		{"/bin/sh", []string{"claude", "$HOME;rm -rf /"}, `claude '$HOME;rm -rf /'`},
	}
	for _, c := range cases {
		if got := commandLine(c.shell, c.argv); got != c.want {
			t.Errorf("commandLine(%s, %q) = %s, want %s", c.shell, c.argv, got, c.want)
		}
	}
}

func TestPaneEnv(t *testing.T) {
	h := &Host{opts: Options{Env: []string{
		"PATH=/data/task-scope/tsk_a/bin:/home/u/.local/bin:/usr/bin",
		"HOME=/home/u",
		"TERM=xterm-kitty",
		"CLAUDECODE=1",
		"CLAUDE_CODE_SESSION_ID=abc",
		"CLAUDE_CODE_USE_BEDROCK=1",
		"DELTA_AGENT_TASK_ID=tsk_a",
		"HERDR_PANE_ID=w1:p1",
		"KITTY_WINDOW_ID=3",
		"KEEP=yes",
		"CLAUDE_CONFIG_DIR=/home/u/.claude-rd",
		"CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-inherited",
		"DELTA_AGENT_CLAUDE_API_KEY=sk-ant-api03-inherited",
	}}}
	env := h.paneEnv("/work", map[string]string{"DELTA_AGENT_TASK_ID": "tsk_b", "KEEP": "override"})
	got := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := got[k]; dup {
			t.Errorf("%s set twice", k)
		}
		got[k] = v
	}
	want := map[string]string{
		"PATH":                    "/home/u/.local/bin:/usr/bin",
		"HOME":                    "/home/u",
		"TERM":                    "xterm-256color",
		"COLORTERM":               "truecolor",
		"PWD":                     "/work",
		"CLAUDE_CODE_USE_BEDROCK": "1",
		"DELTA_AGENT_TASK_ID":     "tsk_b",
		"KEEP":                    "override",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for _, k := range []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "HERDR_PANE_ID", "KITTY_WINDOW_ID", "CLAUDE_CONFIG_DIR",
		"CLAUDE_CODE_OAUTH_TOKEN", "DELTA_AGENT_CLAUDE_API_KEY"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s leaked into the pane", k)
		}
	}
	// An added account's directory still reaches the pane explicitly.
	env = h.paneEnv("/work", map[string]string{"CLAUDE_CONFIG_DIR": "/home/u/.claude-work"})
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") {
			n++
			if kv != "CLAUDE_CONFIG_DIR=/home/u/.claude-work" {
				t.Errorf("pane env %s, want the account's directory", kv)
			}
		}
	}
	if n != 1 {
		t.Errorf("CLAUDE_CONFIG_DIR set %d times, want once", n)
	}
	// A run's own held sign-in reaches its pane.
	env = h.paneEnv("/work", map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "sk-ant-oat01-own"})
	if !slices.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-own") {
		t.Errorf("the workspace's own token did not reach the pane: %q", env)
	}
}
