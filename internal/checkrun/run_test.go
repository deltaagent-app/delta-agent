//go:build unix

package checkrun

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestTailBufferKeepsValidTail(t *testing.T) {
	b := NewTailBuffer(8)
	_, _ = b.Write([]byte("hello "))
	_, _ = b.Write([]byte("wörld\r\n"))
	out, truncated := b.Result()
	if !truncated || out != "wörld\n" {
		t.Fatalf("tail = %q truncated=%v", out, truncated)
	}
	small := NewTailBuffer(64)
	_, _ = small.Write([]byte("\x1b[1;32mok\x1b[0m \x1b]0;title\x07done"))
	out, truncated = small.Result()
	if truncated || out != "ok done" {
		t.Fatalf("stripped = %q truncated=%v", out, truncated)
	}
}

func spec(dir, command string, timeout time.Duration) Spec {
	return Spec{Dir: dir, Command: command, Env: Environ(), Timeout: timeout, MaxOutput: 1 << 10}
}

func TestRunPassFailAndOutput(t *testing.T) {
	dir := t.TempDir()
	res := Run(context.Background(), spec(dir, "pwd; echo done", time.Minute))
	if res.Status != model.CheckPassed || res.ExitCode == nil || *res.ExitCode != 0 {
		t.Fatalf("pass = %+v", res)
	}
	if !strings.Contains(res.Output, dir) || !strings.Contains(res.Output, "done") {
		t.Fatalf("output = %q, want the working directory and the echo", res.Output)
	}
	res = Run(context.Background(), spec(dir, "echo nope >&2; exit 3", time.Minute))
	if res.Status != model.CheckFailed || res.ExitCode == nil || *res.ExitCode != 3 || !strings.Contains(res.Output, "nope") {
		t.Fatalf("fail = %+v", res)
	}
}

func TestRunMissingDirectory(t *testing.T) {
	res := Run(context.Background(), spec(filepath.Join(t.TempDir(), "gone"), "true", time.Minute))
	if res.Status != model.CheckError || !strings.Contains(res.Reason, "does not exist") {
		t.Fatalf("missing dir = %+v", res)
	}
}

// pidGone reports whether the process whose pid the check wrote is gone.
func pidGone(t *testing.T, path string) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("pid %q: %v", raw, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestRunTimeoutAndCancelStopTheGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	command := "sleep 30 & echo $! > child.pid; wait"
	res := Run(context.Background(), spec(dir, command, 300*time.Millisecond))
	if res.Status != model.CheckTimeout || !strings.Contains(res.Reason, "timed out") {
		t.Fatalf("timeout = %+v", res)
	}
	if !pidGone(t, pidFile) {
		t.Fatal("the timed-out check's child is still running")
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	res = Run(ctx, spec(dir, command, time.Minute))
	if res.Status != model.CheckCancelled {
		t.Fatalf("cancel = %+v", res)
	}
	if !pidGone(t, pidFile) {
		t.Fatal("the cancelled check's child is still running")
	}
}

func TestRunKillsBackgroundChildrenAfterExit(t *testing.T) {
	dir := t.TempDir()
	res := Run(context.Background(), spec(dir, "(sleep 30 & echo $! > child.pid) ; true", time.Minute))
	if res.Status != model.CheckPassed {
		t.Fatalf("result = %+v", res)
	}
	if !pidGone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("a background child outlived its check")
	}
}

func TestEnvironDrops(t *testing.T) {
	for _, k := range []string{"DELTA_AGENT_TOKEN", "DELTA_AGENT_RUNNER_TOKEN"} {
		t.Setenv(k, "secret")
		if strings.Contains(strings.Join(Environ(), "\n"), k+"=secret") || len(EnvironOnly(k)) != 0 {
			t.Errorf("%s reached check", k)
		}
	}
	t.Setenv("DELTA_AGENT_TOKEN_EXTRA", "kept")
	env := strings.Join(Environ("DELTA_AGENT_TOKEN"), "\n")
	if strings.Contains(env, "DELTA_AGENT_TOKEN=secret") || !strings.Contains(env, "DELTA_AGENT_TOKEN_EXTRA=kept") {
		t.Fatalf("environ kept or dropped the wrong names")
	}
}
