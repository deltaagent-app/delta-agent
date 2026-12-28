//go:build unix

package childproc

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunEndsWhatTheCommandStarted(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	// The child ignores SIGTERM and keeps the output open, as a hung
	// credential helper does.
	cmd := exec.CommandContext(ctx, "sh", "-c", `(trap "" TERM; exec sleep 600) & echo $!; wait`)
	var out bytes.Buffer
	cmd.Stdout = &out
	start := time.Now()
	if err := Run(cmd); err == nil {
		t.Fatal("a command cut off by its context succeeded")
	}
	if took := time.Since(start); took > time.Minute {
		t.Errorf("the wait took %s", took)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(out.String()))
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(time.Minute); !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the child outlived its command")
		}
	}
}

func TestRunSucceedsWithADaemonLeftBehind(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sh", "-c", `sleep 30 & echo done`)
	var out bytes.Buffer
	cmd.Stdout = &out
	start := time.Now()
	if err := Run(cmd); err != nil || out.String() != "done\n" {
		t.Fatalf("%q, %v", out.String(), err)
	}
	if took := time.Since(start); took > 25*time.Second {
		t.Errorf("waited %s for the daemon", took)
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

func TestRunKeepsAFailure(t *testing.T) {
	var exit *exec.ExitError
	if err := Run(exec.CommandContext(t.Context(), "sh", "-c", "exit 3")); !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("got %v", err)
	}
}
