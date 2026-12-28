package main

import (
	"strings"
	"testing"
)

func TestParseClaudeShellProbe(t *testing.T) {
	out := "motd banner\n@@kind function\n@@where claude 76 /home/u/.claude/mods/launchers.bash\n"
	kind, where, ok := parseClaudeShellProbe(out)
	if !ok || kind != "function" || where != "/home/u/.claude/mods/launchers.bash:76" {
		t.Fatalf("parse = %q, %q, %v", kind, where, ok)
	}
	if kind, _, ok := parseClaudeShellProbe("@@kind \n"); !ok || kind != "" {
		t.Fatalf("parse(not found) = %q, %v", kind, ok)
	}
	if _, _, ok := parseClaudeShellProbe("bash: no job control\n"); ok {
		t.Fatal("parse without a marker must report no answer")
	}
}

func TestClaudeShellReport(t *testing.T) {
	if got := claudeShellReport("bash", "function", "/rc:3"); !strings.HasPrefix(got, "INFO") || !strings.Contains(got, "CLAUDE_CONFIG_DIR") || !strings.Contains(got, "/rc:3") {
		t.Fatalf("function report = %q", got)
	}
	if got := claudeShellReport("zsh", "alias", ""); !strings.HasPrefix(got, "INFO") {
		t.Fatalf("alias report = %q", got)
	}
	if got := claudeShellReport("bash", "file", ""); !strings.HasPrefix(got, "OK") {
		t.Fatalf("file report = %q", got)
	}
}
