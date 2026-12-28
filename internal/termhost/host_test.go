//go:build linux || darwin

package termhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
)

// fakeAgent is a line-oriented stand-in for a coding agent. Every command
// shows a generic "esc to interrupt" turn before it answers, "ask" raises a
// [y/n] question, "mute" answers nothing and "quit" exits.
const fakeAgent = `#!/bin/sh
sleep 0.3
printf 'fake agent ready\n'
while :; do
  printf '> '
  IFS= read -r line || exit 0
  case "$line" in
    quit) exit 0 ;;
    mute) ;;
    ask)
      printf 'Do you want to proceed? [y/n] '
      IFS= read -r ans
      printf '\033[2J\033[H'
      printf 'answered %s\n' "$ans"
      ;;
    *)
      printf 'esc to interrupt\n'
      sleep 1
      printf '\033[2J\033[H'
      printf 'did %s mark=%s leak=%s\n' "$line" "$FAKE_MARK" "${DELTA_AGENT_TASK_ID:-none}"
      ;;
  esac
done
`

type testHost struct {
	client *herdr.Client
	socket string
	dir    string
	// stopped is closed when Run returns.
	stopped <-chan struct{}

	mu     sync.Mutex
	events []herdr.AgentStatusEvent
}

func (th *testHost) statuses(pane string) []string {
	th.mu.Lock()
	defer th.mu.Unlock()
	var out []string
	for _, e := range th.events {
		if e.PaneID == pane {
			out = append(out, e.AgentStatus)
		}
	}
	return out
}

// startTestHost runs a host on a private socket with /bin/sh panes and the
// fake agent on PATH, and returns a herdr client connected to it.
func startTestHost(t *testing.T) *testHost {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs /bin/sh")
	}
	dir, err := os.MkdirTemp("", "th")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "fakeagent"), []byte(fakeAgent), 0o755); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "h.sock")
	env := []string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"HOME=" + dir,
		"PS1=$ ",
		"LANG=C.UTF-8",
		// Inherited task identity must not leak into panes.
		"DELTA_AGENT_TASK_ID=leaked",
		"HERDR_ENV=1",
	}
	ctx, cancel := context.WithCancel(context.Background())
	var runErr error
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		runErr = Run(ctx, Options{Socket: socket, Shell: "/bin/sh", Env: env, Version: "test"})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
			if runErr != nil {
				t.Errorf("Run: %v", runErr)
			}
		case <-time.After(10 * time.Second):
			t.Error("host did not stop")
		}
	})

	waitHostAccepting(t, socket, stopped, &runErr)
	client, err := herdr.New(herdr.Config{Socket: socket, Protocol: Protocol})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	th := &testHost{client: client, socket: socket, dir: dir, stopped: stopped}
	go func() {
		for ev := range client.Events() {
			if ev.Event != "pane.agent_status_changed" {
				continue
			}
			var data herdr.AgentStatusEvent
			if json.Unmarshal(ev.Data, &data) == nil {
				th.mu.Lock()
				th.events = append(th.events, data)
				th.mu.Unlock()
			}
		}
	}()
	return th
}

// waitHostAccepting returns once the host started on socket accepts a
// connection. The socket file is no sign of that: net.Listen creates it at
// bind, before listen, and a dial between the two is refused. On a loaded
// machine that gap has been wide enough for herdr.New's probe to land in it.
// stopped closes when Run returns, with its error in *runErr.
func waitHostAccepting(t *testing.T, socket string, stopped <-chan struct{}, runErr *error) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		d := net.Dialer{Deadline: deadline}
		conn, err := d.Dial("unix", socket)
		if err == nil {
			_ = conn.Close()
			return
		}
		select {
		case <-stopped:
			t.Fatalf("host stopped before it accepted a connection: Run = %v", *runErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("host never accepted a connection on %s: %v", socket, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestHostEndToEnd(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	pong, err := c.Ping(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pong.Protocol != Protocol || pong.Version != "test" {
		t.Fatalf("pong = %+v", pong)
	}
	if pid := PID(th.socket); pid != os.Getpid() {
		t.Fatalf("PID = %d, want %d", pid, os.Getpid())
	}
	if err := Run(ctx, Options{Socket: th.socket}); !errors.Is(err, ErrRunning) {
		t.Fatalf("second Run = %v, want ErrRunning", err)
	}

	ws, pane, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{
		Cwd: th.dir, Label: "task-e2e", Env: map[string]string{"FAKE_MARK": "m1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ws.WorkspaceID == "" || pane.PaneID == "" {
		t.Fatalf("workspace %+v pane %+v", ws, pane)
	}
	if err := c.Subscribe(ctx, []herdr.Subscription{{Type: "pane.agent_status_changed", PaneID: pane.PaneID}}); err != nil {
		t.Fatal(err)
	}

	const name = "task-e2e"
	if _, err := c.AgentStart(ctx, herdr.AgentStartParams{Name: name, Kind: "fakeagent", PaneID: pane.PaneID}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AgentStart(ctx, herdr.AgentStartParams{Name: "task-other", Kind: "fakeagent", PaneID: pane.PaneID}); !herdr.IsCode(err, "agent_pane_busy") {
		t.Fatalf("second agent on a busy pane = %v, want agent_pane_busy", err)
	}
	a, err := c.AgentWait(ctx, herdr.AgentWaitParams{Target: name, Until: []string{"idle"}, TimeoutMS: 15000})
	if err != nil {
		t.Fatalf("wait for idle after launch: %v", err)
	}
	if a.AgentStatus != "idle" || a.Agent != "fakeagent" {
		t.Fatalf("agent after launch = %+v", a)
	}

	// A turn: working, then idle again.
	err = c.AgentPrompt(ctx, herdr.AgentPromptParams{
		Target: name, Text: "work",
		Wait: &herdr.PromptWait{Until: []string{"idle"}, TimeoutMS: 20000},
	})
	if err != nil {
		t.Fatalf("prompt: %v", err)
	}
	read, err := c.AgentRead(ctx, herdr.AgentReadParams{Target: name, Source: "visible"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read.Text, "did work mark=m1 leak=none") {
		t.Fatalf("screen after the turn:\n%s", read.Text)
	}

	// A question blocks; a prompt is refused until it is answered by keys.
	err = c.AgentPrompt(ctx, herdr.AgentPromptParams{
		Target: name, Text: "ask",
		Wait: &herdr.PromptWait{Until: []string{"blocked"}, TimeoutMS: 15000},
	})
	if err != nil {
		t.Fatalf("prompt ask: %v", err)
	}
	if err := c.AgentPrompt(ctx, herdr.AgentPromptParams{Target: name, Text: "work"}); !herdr.IsCode(err, "agent_blocked") {
		t.Fatalf("prompt while blocked = %v, want agent_blocked", err)
	}
	if err := c.AgentSendKeys(ctx, name, []string{"y", "enter"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AgentWait(ctx, herdr.AgentWaitParams{Target: name, Until: []string{"idle"}, TimeoutMS: 15000}); err != nil {
		t.Fatalf("wait for idle after the answer: %v", err)
	}
	read, err = c.AgentRead(ctx, herdr.AgentReadParams{Target: name, Source: "visible"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read.Text, "answered y") {
		t.Fatalf("screen after the answer:\n%s", read.Text)
	}

	// A prompt that starts no turn is reported as stalled.
	err = c.AgentPrompt(ctx, herdr.AgentPromptParams{
		Target: name, Text: "mute",
		Wait: &herdr.PromptWait{Until: []string{"idle"}, TimeoutMS: 20000},
	})
	if !herdr.IsCode(err, "agent_prompt_stalled") {
		t.Fatalf("mute prompt = %v, want agent_prompt_stalled", err)
	}

	got := strings.Join(th.statuses(pane.PaneID), ",")
	for _, want := range []string{"idle", "working", "blocked"} {
		if !strings.Contains(got, want) {
			t.Fatalf("status events %q lack %s", got, want)
		}
	}

	// The agent exits: the pane is free again.
	if err := c.AgentPrompt(ctx, herdr.AgentPromptParams{Target: name, Text: "quit"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		agents, err := c.AgentList(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(agents) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent still listed after quit: %+v", agents)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := c.AgentGet(ctx, name); err == nil {
		t.Fatal("agent.get found an exited agent")
	}
	// A start waits on the pane and takes agent_not_found as the agent's
	// exit (orchestrator waitAgentReady).
	if _, err := c.AgentGet(ctx, pane.PaneID); !herdr.IsCode(err, "agent_not_found") {
		t.Fatalf("agent.get of the pane after the agent exited = %v, want agent_not_found", err)
	}

	if err := c.WorkspaceClose(ctx, ws.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	snap, err := c.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Workspaces) != 0 || len(snap.Panes) != 0 {
		t.Fatalf("snapshot after close: %+v", snap)
	}
	if err := c.WorkspaceClose(ctx, ws.WorkspaceID); !herdr.IsCode(err, "workspace_not_found") {
		t.Fatalf("closing a closed workspace = %v, want workspace_not_found", err)
	}
}

// waitScreen polls a pane's recent output until it contains want.
func waitScreen(ctx context.Context, t *testing.T, c *herdr.Client, paneID, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := c.AgentRead(ctx, herdr.AgentReadParams{Target: paneID, Source: "recent", Lines: 100})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.Text, want) {
			return r.Text
		}
		if time.Now().After(deadline) {
			t.Fatalf("%q never showed:\n%s", want, r.Text)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A custom agent's kind can differ from its binary: agent.start types the
// binary field while the agent reports the kind for its identity and status.
func TestHostTypesConfiguredBinaryForCustomKind(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, pane, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "task-custom"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AgentStart(ctx, herdr.AgentStartParams{
		Name: "task-custom", Kind: "customkind", Binary: "fakeagent", PaneID: pane.PaneID,
	}); err != nil {
		t.Fatal(err)
	}
	a, err := c.AgentWait(ctx, herdr.AgentWaitParams{Target: "task-custom", Until: []string{"idle"}, TimeoutMS: 15000})
	if err != nil {
		t.Fatalf("wait for idle: %v", err)
	}
	if a.Agent != "customkind" {
		t.Fatalf("agent kind = %q, want customkind", a.Agent)
	}
	read, err := c.AgentRead(ctx, herdr.AgentReadParams{Target: "task-custom", Source: "visible"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read.Text, "fake agent ready") {
		t.Fatalf("screen after start:\n%s", read.Text)
	}
}

// A custom agent can be a silent process (sleep is the example in its docs):
// once its binary owns the terminal and the pane is quiet, it counts as ready.
func TestHostStartsSilentCustomBinary(t *testing.T) {
	th := startTestHost(t)
	if err := os.WriteFile(filepath.Join(th.dir, "bin", "silent"), []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, pane, err := th.client.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "task-silent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := th.client.AgentStart(ctx, herdr.AgentStartParams{
		Name: "task-silent", Kind: "sleeper", Binary: "silent", PaneID: pane.PaneID,
	}); err != nil {
		t.Fatal(err)
	}
	a, err := th.client.AgentWait(ctx, herdr.AgentWaitParams{Target: "task-silent", Until: []string{"idle"}, TimeoutMS: 10000})
	if err != nil {
		t.Fatalf("wait for idle: %v", err)
	}
	if a.Agent != "sleeper" {
		t.Fatalf("agent kind = %q, want sleeper", a.Agent)
	}
}

func TestHostPaneSetSize(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	ws, pane, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "size"})
	if err != nil {
		t.Fatal(err)
	}
	// A foreground job that reports the size it starts with and every
	// SIGWINCH, as an agent redraws on one. It is a job of its own because
	// the kernel signals the terminal's foreground process group.
	job := `sh -c 'trap "echo winch \$(stty size)" WINCH; echo start $(stty size); while :; do sleep 0.1; done'`
	if err := c.PaneRun(ctx, pane.PaneID, job); err != nil {
		t.Fatal(err)
	}
	waitScreen(ctx, t, c, pane.PaneID, fmt.Sprintf("start %d %d", defaultRows, defaultCols))

	size, err := c.PaneSetSize(ctx, pane.PaneID, herdr.PaneSize{Rows: 30, Cols: 100})
	if err != nil {
		t.Fatal(err)
	}
	if *size != (herdr.PaneSize{Rows: 30, Cols: 100}) {
		t.Fatalf("pane.set_size = %+v, want 30 by 100", *size)
	}
	waitScreen(ctx, t, c, pane.PaneID, "winch 30 100")
	// The same size again changes nothing and is not an error.
	if _, err := c.PaneSetSize(ctx, pane.PaneID, herdr.PaneSize{Rows: 30, Cols: 100}); err != nil {
		t.Fatalf("same size again: %v", err)
	}

	// The screen has the new size too: a 130-column line wraps after 100
	// and the visible screen holds 30 rows.
	if err := c.AgentSendKeys(ctx, pane.PaneID, []string{"ctrl+c"}); err != nil {
		t.Fatal(err)
	}
	if err := c.PaneRun(ctx, pane.PaneID, "seq 60; printf '%0130d\\n' 0; echo end-of-size"); err != nil {
		t.Fatal(err)
	}
	waitScreen(ctx, t, c, pane.PaneID, "\nend-of-size")
	r, err := c.AgentRead(ctx, herdr.AgentReadParams{Target: pane.PaneID, Source: "visible"})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(r.Text, "\n")
	if len(lines) != 30 {
		t.Fatalf("visible screen has %d rows, want 30:\n%s", len(lines), r.Text)
	}
	if !strings.Contains(r.Text, "\n"+strings.Repeat("0", 100)+"\n"+strings.Repeat("0", 30)+"\n") {
		t.Fatalf("a 130-column line did not wrap at 100:\n%s", r.Text)
	}

	for _, bad := range []herdr.PaneSize{
		{Rows: MinRows - 1, Cols: 100}, {Rows: MaxRows + 1, Cols: 100},
		{Rows: 30, Cols: MinCols - 1}, {Rows: 30, Cols: MaxCols + 1},
	} {
		if _, err := c.PaneSetSize(ctx, pane.PaneID, bad); !herdr.IsCode(err, "invalid_params") {
			t.Fatalf("pane.set_size %+v = %v, want invalid_params", bad, err)
		}
	}
	if err := c.WorkspaceClose(ctx, ws.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PaneSetSize(ctx, pane.PaneID, herdr.PaneSize{Rows: 30, Cols: 100}); !herdr.IsCode(err, "pane_not_found") {
		t.Fatalf("pane.set_size on a closed pane = %v, want pane_not_found", err)
	}
}

// TestRunRejectsSizeOutOfBounds checks the start size against the bounds
// pane.set_size uses. The context is already cancelled, so a Run that
// wrongly accepted the size returns nil at once instead of serving.
func TestRunRejectsSizeOutOfBounds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, o := range []Options{{Rows: MinRows - 1}, {Rows: MaxRows + 1}, {Cols: MinCols - 1}, {Cols: 70000}} {
		dir, err := os.MkdirTemp("", "th")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		o.Socket = filepath.Join(dir, "h.sock")
		if err := Run(ctx, o); err == nil || !strings.Contains(err.Error(), "rows must be") {
			t.Fatalf("Run with %d by %d = %v, want a size error", o.Rows, o.Cols, err)
		}
	}
}

func TestHostPaneInput(t *testing.T) {
	th := startTestHost(t)
	c := th.client
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, pane, err := c.WorkspaceCreate(ctx, herdr.WorkspaceCreateParams{Cwd: th.dir, Label: "shell"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.PaneRun(ctx, pane.PaneID, "echo hel''lo-$((6*7))"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		r, err := c.AgentRead(ctx, herdr.AgentReadParams{Target: pane.PaneID, Source: "recent", Lines: 20})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(r.Text, "hello-42") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("shell output never showed:\n%s", r.Text)
		}
		time.Sleep(50 * time.Millisecond)
	}
	info, err := c.PaneProcessInfo(ctx, pane.PaneID)
	if err != nil {
		t.Fatal(err)
	}
	if info == nil {
		t.Fatal("no process info")
	}
}
