package limits

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"testing"
)

func TestClaudeKeychainMetadata(t *testing.T) {
	const base = "Claude Code-credentials"
	const work = "/Users/test/.claude-work"
	services := []string{base, base + "-03abf0ee"}
	probe, cancel := newClaudeKeychainProbe(context.Background(), "test", func(cmd *exec.Cmd) error {
		if len(services) == 0 {
			t.Fatal("unexpected security call")
		}
		want := []string{"/usr/bin/security", "find-generic-password", "-a", "test", "-s", services[0]}
		if !slices.Equal(cmd.Args, want) || cmd.Stdout != nil || cmd.Stderr != nil || cmd.Cancel == nil {
			t.Fatalf("unexpected security command %v", cmd.Args)
		}
		services = services[1:]
		if len(services) == 0 {
			return os.ErrNotExist
		}
		return nil
	})
	defer cancel()
	if !probe("/Users/test/.claude", true) || probe(work, false) || len(services) != 0 {
		t.Fatal("only the default account should be signed in")
	}
	cancel()
	if probe(work, false) {
		t.Fatal("cancelled lookup succeeded")
	}
}
