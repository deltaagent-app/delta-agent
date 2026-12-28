package orchestrator

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestShellOverrideLine(t *testing.T) {
	posix := " unalias claude 2>/dev/null; unset -f claude 2>/dev/null"
	for _, tc := range []struct{ shell, binary, want string }{
		{"bash", "claude", posix},
		{"zsh", "claude", posix},
		{"sh", "claude", posix},
		{"fish", "claude", " abbr -e claude 2>/dev/null; function claude; command claude $argv; end"},
		{"nu", "claude", ""},
		{"pwsh", "claude", ""},
		{"bash", "claude; rm -rf ~", ""},
		{"bash", "", ""},
	} {
		if got := shellOverrideLine(tc.shell, tc.binary); got != tc.want {
			t.Errorf("shellOverrideLine(%q, %q) = %q, want %q", tc.shell, tc.binary, got, tc.want)
		}
	}
}

func TestShellName(t *testing.T) {
	for in, want := range map[string]string{
		"bash": "bash", "-zsh": "zsh", "/usr/bin/fish": "fish", " -/bin/bash ": "bash",
	} {
		if got := shellName(in); got != want {
			t.Errorf("shellName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A Claude start clears a `claude` alias or function in the pane's shell
// before herdr types the command, so a wrapper cannot drop the account's
// CLAUDE_CONFIG_DIR.
func TestStartClearsClaudeShellOverride(t *testing.T) {
	// The server inherited another account's directory: a
	// default-account run unsets it in the pane's shell as well.
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), ".claude-rd"))
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createSharedTask(t, st, "tsk_shell", repo)

	if _, err := o.StartTask(context.Background(), "tsk_shell"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	want := []string{
		"pane.process_info",
		"pane.send_input  unalias claude 2>/dev/null; unset -f claude 2>/dev/null; unset CLAUDE_CONFIG_DIR enter",
		"agent.start",
	}
	if got := fake.paneCallLog(); !reflect.DeepEqual(got, want) {
		t.Fatalf("pane calls = %q, want %q", got, want)
	}
}

// A run on an added account gets that account's CLAUDE_CONFIG_DIR through the
// workspace env, so the shell line must leave it alone.
func TestStartKeepsAddedAccountConfigDir(t *testing.T) {
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	now := time.Now().UTC()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: "tsk_acct", Title: "tsk_acct", Prompt: "do it", RepoPath: repo, AgentKind: "claude",
		AgentAccount: "cacct_x", AgentConfigDir: filepath.Join(t.TempDir(), ".claude-work"),
		Status: model.TaskQueued, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := o.StartTask(context.Background(), "tsk_acct"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	want := []string{
		"pane.process_info",
		"pane.send_input  unalias claude 2>/dev/null; unset -f claude 2>/dev/null enter",
		"agent.start",
	}
	if got := fake.paneCallLog(); !reflect.DeepEqual(got, want) {
		t.Fatalf("pane calls = %q, want %q", got, want)
	}
}

func TestShellUnsetLine(t *testing.T) {
	for _, tc := range []struct{ shell, want string }{
		{"bash", "unset CLAUDE_CONFIG_DIR"},
		{"zsh", "unset CLAUDE_CONFIG_DIR"},
		{"fish", "set -e CLAUDE_CONFIG_DIR"},
		{"nu", ""},
	} {
		if got := shellUnsetLine(tc.shell, claudeConfigDirEnvName); got != tc.want {
			t.Errorf("shellUnsetLine(%q) = %q, want %q", tc.shell, got, tc.want)
		}
	}
}

// When herdr cannot name the shell, the start goes ahead without typing
// anything; the account check stays the fallback.
func TestStartWithoutShellInfoStillStarts(t *testing.T) {
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, nil)
	createSharedTask(t, st, "tsk_noshell", repo)

	if _, err := o.StartTask(context.Background(), "tsk_noshell"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	want := []string{"pane.process_info", "agent.start"}
	if got := fake.paneCallLog(); !reflect.DeepEqual(got, want) {
		t.Fatalf("pane calls = %q, want %q", got, want)
	}
}
