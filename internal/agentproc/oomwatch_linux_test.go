package agentproc

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatchOOM(t *testing.T) {
	const unit = "delta-agent-mcp-0123456789abcdef.scope"
	root := t.TempDir()
	events := filepath.Join(root, "tasks", unit, "memory.events")
	write := func(text string) {
		if err := os.MkdirAll(filepath.Dir(events), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(events, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\noom_group_kill 0\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen, done := make(chan OOMEvents, 8), make(chan error, 1)
	go func() { done <- WatchOOM(ctx, root, unit, "/tasks/"+unit, func(e OOMEvents) { seen <- e }) }()
	write("low 0\nhigh 0\nmax 9\noom 1\noom_kill 3\noom_group_kill 1\n")
	select {
	case e := <-seen:
		if e != (OOMEvents{Limit: 1, Kills: 3}) {
			t.Errorf("seen %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Error("the events were not seen")
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if len(seen) > 0 {
		t.Errorf("the same counts twice: %+v", <-seen)
	}
	if err := WatchOOM(context.Background(), root, "session-1.scope", "/tasks/session-1.scope", nil); err == nil {
		t.Error("watched a cgroup that is not Delta Agent's")
	}
}
