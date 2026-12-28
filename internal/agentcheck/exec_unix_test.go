//go:build unix

package agentcheck

import (
	"context"
	"strings"
	"testing"
)

func TestExecRunner(t *testing.T) {
	run := ExecRunner(t.TempDir())
	out, err := run(context.Background(), "sh", "-c", "echo hi; echo there >&2; exit 3")
	if err != nil || out.Exit != 3 || strings.TrimSpace(string(out.Stdout)) != "hi" ||
		strings.TrimSpace(string(out.Stderr)) != "there" {
		t.Fatalf("run = %+v, %v", out, err)
	}
	if _, err := run(context.Background(), "platform-no-such-binary"); err == nil {
		t.Error("a missing binary is an error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := run(ctx, "sh", "-c", "sleep 5"); err == nil {
		t.Error("an ended context is an error")
	}
}
