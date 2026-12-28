//go:build linux || darwin

package termhost

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/vt"
)

// testScreen is the user's terminal in an attach test.
type testScreen struct {
	mu   sync.Mutex
	term *vt.Terminal
}

func newTestScreen(rows, cols int) *testScreen {
	return &testScreen{term: vt.New(rows, cols, vt.Options{})}
}

func (s *testScreen) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.term.Write(b)
}

func (s *testScreen) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.term.Visible(false)
}

func (s *testScreen) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(min(15*time.Second, testWaitBound(t)))
	for !strings.Contains(s.text(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("screen never showed %q:\n%s", want, s.text())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type attachResult struct {
	end AttachEnd
	err error
}

func startAttach(ctx context.Context, opts AttachOptions) <-chan attachResult {
	done := make(chan attachResult, 1)
	go func() {
		end, err := Attach(ctx, opts)
		done <- attachResult{end, err}
	}()
	return done
}

func waitAttach(t *testing.T, done <-chan attachResult) attachResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(min(15*time.Second, testWaitBound(t))):
		t.Fatal("attach did not end")
		return attachResult{}
	}
}

func TestAttachEndToEnd(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	ws, pane, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "task-attach"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AgentStart(ctx, herdr.AgentStartParams{Name: "attach-agent", Kind: "fakeagent", PaneID: pane.PaneID}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AgentWait(ctx, herdr.AgentWaitParams{Target: "attach-agent", Until: []string{"idle"}, TimeoutMS: 15000}); err != nil {
		t.Fatal(err)
	}

	big := func() (int, int) { return 50, 140 }
	_, err = Attach(ctx, AttachOptions{Socket: th.socket, Target: "nope", In: strings.NewReader(""), Out: io.Discard, Size: big})
	if !herdr.IsCode(err, "agent_not_found") {
		t.Fatalf("attach to an unknown target = %v, want agent_not_found", err)
	}

	// By workspace label: the screen shows, typing reaches the agent, and
	// the detach key ends the attach without passing it on.
	screen := newTestScreen(50, 140)
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	var rows, cols atomic.Int32
	rows.Store(50)
	cols.Store(140)
	resized := make(chan struct{}, 1)
	done := startAttach(ctx, AttachOptions{
		Socket: th.socket, Target: "task-attach", In: inR, Out: screen,
		Size:    func() (int, int) { return int(rows.Load()), int(cols.Load()) },
		Resized: resized,
	})
	screen.waitFor(t, "fake agent ready")
	screen.waitFor(t, "task-attach · fakeagent idle · Ctrl-] detaches")
	if _, err := inW.Write([]byte("work\r")); err != nil {
		t.Fatal(err)
	}
	screen.waitFor(t, "did work")
	screen.waitFor(t, "fakeagent idle")

	// A smaller terminal gets the part of the pane that fits.
	rows.Store(10)
	cols.Store(30)
	resized <- struct{}{}
	deadline := time.Now().Add(10 * time.Second)
	for {
		lines := strings.Split(screen.text(), "\n")
		fits := len(lines) <= 10
		for _, l := range lines {
			fits = fits && utf8.RuneCountInString(l) <= 30
		}
		if fits && strings.Contains(screen.text(), "task-attach · fakeagent idle") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("screen does not fit 10x30 after the resize:\n%s", screen.text())
		}
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := inW.Write([]byte{DetachKey}); err != nil {
		t.Fatal(err)
	}
	r := waitAttach(t, done)
	if r.err != nil || r.end.Reason != "detached" || r.end.PaneID != pane.PaneID || r.end.Label != "task-attach" {
		t.Fatalf("attach ended with %+v, %v", r.end, r.err)
	}
	screen.mu.Lock()
	alt := screen.term.AltScreen()
	screen.mu.Unlock()
	if alt {
		t.Fatal("the terminal was left on the alternate screen")
	}
	if a, err := c.AgentGet(ctx, "attach-agent"); err != nil || a.AgentStatus != "idle" {
		t.Fatalf("agent after detach = %+v, %v", a, err)
	}

	// By agent name: closing the workspace ends the attach.
	screen = newTestScreen(50, 140)
	inR2, inW2 := io.Pipe()
	t.Cleanup(func() { _ = inW2.Close() })
	done = startAttach(ctx, AttachOptions{Socket: th.socket, Target: "attach-agent", In: inR2, Out: screen, Size: big})
	screen.waitFor(t, "did work")
	if err := c.WorkspaceClose(ctx, ws.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	r = waitAttach(t, done)
	if r.err != nil || r.end.Reason != "the pane was closed" || r.end.Label != "task-attach" {
		t.Fatalf("attach ended with %+v, %v", r.end, r.err)
	}
}

func TestResolveAttachPrefersLiveAgent(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// An older workspace of the same task runs the agent; a newer one is an
	// empty shell. The agent wins over the newer workspace.
	_, live, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "task-dup"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AgentStart(ctx, herdr.AgentStartParams{Name: "dup-agent", Kind: "fakeagent", PaneID: live.PaneID}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "task-dup"}); err != nil {
		t.Fatal(err)
	}
	screen := newTestScreen(50, 140)
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	done := startAttach(ctx, AttachOptions{
		Socket: th.socket, Target: "task-dup", In: inR, Out: screen,
		Size: func() (int, int) { return 50, 140 },
	})
	screen.waitFor(t, "fake agent ready")
	if _, err := inW.Write([]byte{DetachKey}); err != nil {
		t.Fatal(err)
	}
	if r := waitAttach(t, done); r.err != nil || r.end.PaneID != live.PaneID {
		t.Fatalf("attach ended with %+v, %v; want pane %s", r.end, r.err, live.PaneID)
	}
}

func TestAttachResize(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_, pane, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "task-resize"})
	if err != nil {
		t.Fatal(err)
	}
	// Stands in for an agent that redraws on SIGWINCH: it prints the size
	// the pane has after every one.
	job := `sh -c 'trap "echo winch \$(stty size)" WINCH; echo start $(stty size); while :; do sleep 0.1; done'`
	if err := c.PaneRun(ctx, pane.PaneID, job); err != nil {
		t.Fatal(err)
	}
	waitScreen(ctx, t, c, pane.PaneID, fmt.Sprintf("start %d %d", defaultRows, defaultCols))

	screen := newTestScreen(31, 100)
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close() })
	var rows, cols atomic.Int32
	rows.Store(31)
	cols.Store(100)
	resized := make(chan struct{}, 1)
	done := startAttach(ctx, AttachOptions{
		Socket: th.socket, Target: "task-resize", In: inR, Out: screen,
		Size:    func() (int, int) { return int(rows.Load()), int(cols.Load()) },
		Resized: resized, Resize: true,
	})
	// On start the pane takes the terminal's size less the footer row.
	screen.waitFor(t, "winch 30 100")
	screen.waitFor(t, "task-resize · no agent · Ctrl-] detaches")

	// Every resize of the terminal resizes the pane.
	rows.Store(21)
	cols.Store(60)
	resized <- struct{}{}
	screen.waitFor(t, "winch 20 60")

	// A terminal below the smallest pane makes the smallest pane.
	rows.Store(6)
	cols.Store(30)
	resized <- struct{}{}
	screen.waitFor(t, "winch 10 40")

	if _, err := inW.Write([]byte{DetachKey}); err != nil {
		t.Fatal(err)
	}
	if r := waitAttach(t, done); r.err != nil || r.end.Reason != "detached" {
		t.Fatalf("attach ended with %+v, %v", r.end, r.err)
	}
	// The pane keeps the size after the detach.
	if err := c.AgentSendKeys(ctx, pane.PaneID, []string{"ctrl+c"}); err != nil {
		t.Fatal(err)
	}
	if err := c.PaneRun(ctx, pane.PaneID, "echo after $(stty size)"); err != nil {
		t.Fatal(err)
	}
	waitScreen(ctx, t, c, pane.PaneID, "after 10 40")

	// Without the option the pane keeps its size.
	screen = newTestScreen(50, 140)
	inR2, inW2 := io.Pipe()
	t.Cleanup(func() { _ = inW2.Close() })
	done = startAttach(ctx, AttachOptions{
		Socket: th.socket, Target: "task-resize", In: inR2, Out: screen,
		Size: func() (int, int) { return 50, 140 },
	})
	screen.waitFor(t, "after 10 40")
	if _, err := inW2.Write([]byte{DetachKey}); err != nil {
		t.Fatal(err)
	}
	if r := waitAttach(t, done); r.err != nil {
		t.Fatal(r.err)
	}
	if err := c.PaneRun(ctx, pane.PaneID, "echo plain $(stty size)"); err != nil {
		t.Fatal(err)
	}
	waitScreen(ctx, t, c, pane.PaneID, "plain 10 40")
}

func TestPaneSizeFor(t *testing.T) {
	for _, tc := range []struct{ rows, cols, wantRows, wantCols int }{
		{41, 120, 40, 120},
		{5, 20, MinRows, MinCols},
		{1000, 2000, MaxRows, MaxCols},
	} {
		if r, c := PaneSizeFor(tc.rows, tc.cols); r != tc.wantRows || c != tc.wantCols {
			t.Errorf("PaneSizeFor(%d, %d) = %d, %d; want %d, %d", tc.rows, tc.cols, r, c, tc.wantRows, tc.wantCols)
		}
	}
}
