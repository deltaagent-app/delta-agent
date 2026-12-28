//go:build unix

package orchestrator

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

// A tool call whose Git host CLI hangs, with a child that keeps its output
// open, must not hold the chat: Stop settles the turn and shutdown ends.
func TestAHungToolCallDoesNotHoldTheChat(t *testing.T) {
	for _, c := range []struct {
		what  string
		end   func(w *pushWorld, seq int64) error
		state string
	}{
		{"stop", func(w *pushWorld, seq int64) error {
			_, err := w.o.StopThreadTurn(context.Background(), w.owner, w.thread, seq)
			return err
		}, model.TurnCancelled},
		{"shutdown", func(w *pushWorld, _ int64) error {
			w.o.schedCancel()
			w.o.closeThreadTurns()
			return nil
		}, model.TurnFailed},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newPushWorld(t)
			w.flag("hang")
			w.o.turns.run = func(ctx context.Context, _ []turnText, _ func(string)) (string, *model.Usage, error) {
				callTool(t, turnToolsFrom(ctx), pushCall(w.task, nil))
				return "Reply.", nil, ctx.Err()
			}
			m, err := w.o.StartThreadTurn(t.Context(), w.owner, w.thread, newTestKey(), "Push it.", 0)
			if err != nil {
				t.Fatal(err)
			}
			hung := filepath.Join(w.glab, "hung")
			for bound := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
				if _, err := os.Stat(hung); err == nil {
					break
				}
				if time.Now().After(bound) {
					t.Fatal("the call never reached the CLI")
				}
			}
			done := make(chan error, 1)
			go func() { done <- c.end(w, m.Seq) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(45 * time.Second):
				t.Fatal("it waits for the hung call")
			}
			v, err := w.o.st.GetThread(context.Background(), w.owner, w.thread)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range v.Messages {
				if got.Seq == m.Seq && got.State != c.state {
					t.Errorf("the turn is %s, want %s", got.State, c.state)
				}
			}
		})
	}
}

// A change that has begun is not cut off, so it outlives the grace of a turn
// that is over. Stop and Close do not wait for it, and it is still recorded.
func TestABegunChangeThatHangsDoesNotHoldTheChat(t *testing.T) {
	grace := turnCallGrace
	turnCallGrace = 200 * time.Millisecond
	t.Cleanup(func() { turnCallGrace = grace })

	begin := func(t *testing.T) (*pushWorld, int64) {
		w := newPushWorld(t)
		w.flag("hang-create")
		w.o.turns.run = func(ctx context.Context, _ []turnText, _ func(string)) (string, *model.Usage, error) {
			callTool(t, turnToolsFrom(ctx), pushCall(w.task, nil))
			return "Reply.", nil, ctx.Err()
		}
		m, err := w.o.StartThreadTurn(t.Context(), w.owner, w.thread, newTestKey(), "Push it.", 0)
		if err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the call never reached the CLI", func() bool {
			_, err := os.Stat(filepath.Join(w.glab, "hung"))
			return err == nil
		})
		return w, m.Seq
	}
	within := func(t *testing.T, what string, f func()) {
		done := make(chan struct{})
		go func() { defer close(done); f() }()
		select {
		case <-done:
		case <-time.After(30 * time.Second): // the CLI's own limit is a minute
			t.Fatal(what + " waits for the hung change")
		}
	}
	// release ends the child the CLI waits for, and the CLI goes on.
	release := func(t *testing.T, w *pushWorld) {
		b, err := os.ReadFile(filepath.Join(w.glab, "hung"))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("stop", func(t *testing.T) {
		w, seq := begin(t)
		within(t, "Stop", func() {
			if m, err := w.o.StopThreadTurn(context.Background(), w.owner, w.thread, seq); err != nil || m.State != model.TurnCancelled {
				t.Errorf("stopped %+v, %v", m, err)
			}
		})
		w.o.mu.Lock()
		slots := w.o.turnSlots
		w.o.mu.Unlock()
		if slots != 0 {
			t.Errorf("%d slots are still taken", slots)
		}
		if act := lastAction(t, w.o, w.owner, w.thread); act.State != model.ActionRunning {
			t.Fatalf("the change is %+v before the CLI answered", act)
		}
		release(t, w)
		waitUntil(t, "the change was never recorded", func() bool {
			return lastAction(t, w.o, w.owner, w.thread).State == model.ActionDone
		})
	})
	t.Run("close", func(t *testing.T) {
		w, _ := begin(t)
		w.o.mu.Lock()
		w.o.shutdownBegan = time.Now().Add(-ShutdownGrace) // only the floor is left
		w.o.mu.Unlock()
		within(t, "Close", w.o.Close)
		release(t, w)
		within(t, "the end of the change", w.o.turns.wg.Wait)
	})
}

func waitUntil(t *testing.T, otherwise string, ok func() bool) {
	t.Helper()
	for bound := time.Now().Add(time.Minute); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(bound) {
			t.Fatal(otherwise)
		}
	}
}
