package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Commands of OpenCode in one home run one after the other; another home, and
// the same path on another machine, do not wait.
func TestOpenCodeCommandsTakeTurnsInAHome(t *testing.T) {
	t.Parallel()
	o := &Orchestrator{}
	ctx := context.Background()
	shared := &host{o: o, home: "/data/sandbox-homes/opencode/home"}
	release, err := o.takeOpenCodeHome(ctx, shared)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []*host{{o: o}, {o: o, home: "/data/task-homes/tsk_a/home"}, {o: o, home: shared.home, rc: &runnerConn{id: "run_b"}}} {
		free, err := o.takeOpenCodeHome(ctx, other)
		if err != nil {
			t.Fatal(err)
		}
		free()
	}

	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := o.takeOpenCodeHome(short, &host{o: o, home: shared.home}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second command in the same home: %v", err)
	}
	next := make(chan error, 1)
	go func() {
		free, err := o.takeOpenCodeHome(ctx, &host{o: o, home: shared.home})
		if err == nil {
			free()
		}
		next <- err
	}()
	release()
	if err := <-next; err != nil {
		t.Fatal(err)
	}
}
