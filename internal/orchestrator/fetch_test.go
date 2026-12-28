package orchestrator

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/worktree"
)

// Callers asking for the same work tree and remote while a fetch runs share
// it; a caller that gives up does not cancel it for the others, and a later
// call starts a new fetch.
func TestFetchUpstreamSharesOneFetch(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	boom := errors.New("fetch result")
	o := &Orchestrator{fetchRemote: func(ctx context.Context, _ *worktree.Upstream) error {
		calls.Add(1)
		started <- struct{}{}
		select {
		case <-release:
			return boom
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	up := &worktree.Upstream{Top: "/repo", Branch: "main", Remote: "origin", Name: "origin/main"}

	// The first caller starts the fetch, then gives up.
	quitter, quit := context.WithCancel(t.Context())
	quitErr := make(chan error, 1)
	go func() { quitErr <- o.fetchUpstream(quitter, &taskGit{o: o}, up) }()
	<-started

	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = o.fetchUpstream(t.Context(), &taskGit{o: o}, up)
		}()
	}
	// Another remote of the same work tree is a separate fetch.
	other := *up
	other.Remote = "upstream"
	otherErr := make(chan error, 1)
	go func() { otherErr <- o.fetchUpstream(t.Context(), &taskGit{o: o}, &other) }()
	<-started

	quit()
	if err := <-quitErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller = %v; want context.Canceled", err)
	}
	// Let the three waiters join the first fetch before it ends.
	deadline := time.Now().Add(5 * time.Second)
	for {
		o.fetchMu.Lock()
		joined := o.fetches["/repo\x00origin"].callers
		o.fetchMu.Unlock()
		if joined == 4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("callers of the shared fetch = %d; want 4", joined)
		}
		time.Sleep(2 * time.Millisecond)
	}
	close(release)
	wg.Wait()
	for i, err := range errs {
		if !errors.Is(err, boom) {
			t.Fatalf("waiter %d = %v; want the shared fetch's result", i, err)
		}
	}
	if err := <-otherErr; !errors.Is(err, boom) {
		t.Fatalf("other remote = %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("fetches run = %d; want 2 (one per remote)", got)
	}

	// Once it finished, the next call fetches again.
	if err := o.fetchUpstream(t.Context(), &taskGit{o: o}, up); !errors.Is(err, boom) {
		t.Fatalf("later fetch = %v", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("fetches run = %d; want 3", got)
	}
}
