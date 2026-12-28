package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/orchestrator"
)

// TestServerScriptOutwaitsShutdown keeps the SIGKILL deadline of
// scripts/server.sh stop at or above the longest graceful shutdown serve
// allows itself. runServe cancels the starts in flight when shutdown begins
// (Orchestrator.BeginShutdown), then gives HTTP shutdown up to ShutdownGrace,
// and the deferred Orchestrator.Close drains the same attempts against that
// one deadline. A shorter deadline SIGKILLs the server mid-drain,
// which is the git worktree create the grace exists for.
func TestServerScriptOutwaitsShutdown(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "scripts", "server.sh"))
	if err != nil {
		t.Fatalf("read server.sh: %v", err)
	}
	m := regexp.MustCompile(`(?m)^STOP_TIMEOUT_DEFAULT=([0-9]+)$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("scripts/server.sh has no STOP_TIMEOUT_DEFAULT=<seconds> line")
	}
	secs, err := strconv.Atoi(string(m[1]))
	if err != nil {
		t.Fatalf("STOP_TIMEOUT_DEFAULT=%s: %v", m[1], err)
	}
	got := time.Duration(secs) * time.Second
	if want := orchestrator.ShutdownGrace; got < want {
		t.Fatalf("scripts/server.sh STOP_TIMEOUT_DEFAULT is %s, below serve's worst-case graceful shutdown %s (ShutdownGrace); raise it and the 180 s in its docs",
			got, want)
	}
}
