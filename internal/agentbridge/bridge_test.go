package agentbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge/fakeacp"
	"deltaagent.app/delta-agent/internal/agentbridge/fakeclaude"
	"deltaagent.app/delta-agent/internal/agentbridge/fakecodex"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "app-server" {
		fakecodex.Main(os.Stdin, os.Stdout)
		return
	}
	if fakeclaude.IsCall(os.Args[1:]) {
		os.Exit(fakeclaude.Main(os.Args[1:], os.Stdin, os.Stdout))
	}
	if fakeacp.IsCall(os.Args[1:]) {
		os.Exit(fakeacp.Main(os.Args[1:], os.Stdin, os.Stdout))
	}
	os.Exit(m.Run())
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type running struct {
	path, log string
	pane      *syncBuffer
	stop      context.CancelFunc
	ended     chan error
}

func startBridge(t *testing.T) *running {
	t.Helper()
	return startBridgeWith(t, fakecodex.EnvLog, Spec{Args: []string{"app-server"}, ClientName: "delta-agent"})
}

// startBridgeWith runs spec with this test binary as the agent, which logs to
// the file logEnv names.
func startBridgeWith(t *testing.T, logEnv string, spec Spec) *running {
	t.Helper()
	// t.TempDir is too long for a socket on some systems.
	dir, err := os.MkdirTemp("", "cxb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	r := &running{path: filepath.Join(dir, "s", "b.sock"), log: filepath.Join(dir, "log"), pane: &syncBuffer{}, ended: make(chan error, 1)}
	t.Setenv(logEnv, r.log)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	spec.Version, spec.Socket, spec.Command = Version, r.path, self
	ctx, cancel := context.WithCancel(context.Background())
	r.stop = cancel
	go func() {
		r.ended <- Run(ctx, spec, r.pane)
		close(r.ended)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.ended:
		case <-time.After(20 * time.Second):
			t.Error("the bridge did not end")
		}
	})
	return r
}

func (r *running) dial(t *testing.T) *Client {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		c, err := Dial(context.Background(), r.path)
		if err == nil {
			t.Cleanup(c.Close)
			await(t, c, func(s State) bool { return s.Ready })
			return c
		}
		if time.Now().After(deadline) {
			t.Fatalf("dial: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func await(t *testing.T, c *Client, ok func(State) bool) State {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		if s := c.State(); ok(s) {
			return s
		}
		select {
		case <-c.Changed():
		case <-timeout:
			raw, _ := json.Marshal(c.State())
			t.Fatalf("the state never came: %s", raw)
		}
	}
}

func startThread(t *testing.T, c *Client) {
	t.Helper()
	if err := c.Call(context.Background(), "thread/start", map[string]any{"sandbox": "read-only"}, nil); err != nil {
		t.Fatal(err)
	}
	if got := c.State().Thread; got != fakecodex.ThreadID {
		t.Fatalf("thread after thread/start = %q", got)
	}
}

func turn(t *testing.T, c *Client, text string) {
	t.Helper()
	if err := c.Call(context.Background(), "turn/start", map[string]any{
		"threadId": fakecodex.ThreadID, "input": []map[string]string{{"type": "text", "text": text}},
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func asks(s State) bool { return len(s.Requests) == 1 }

// The state a call leads to is there when the call returns.
func TestStateComesBeforeTheReply(t *testing.T) {
	c := startBridge(t).dial(t)
	startThread(t, c)
	turn(t, c, "work")
	if s := c.State(); s.Turn != "turn-1" {
		t.Fatalf("turn after turn/start = %+v", s)
	}
	if err := c.Call(context.Background(), "turn/interrupt", map[string]any{"threadId": fakecodex.ThreadID, "turnId": "turn-1"}, nil); err != nil {
		t.Fatal(err)
	}
	s := await(t, c, func(s State) bool { return s.Turn == "" && !s.Active })
	if s.Last == nil || s.Last.Status != "interrupted" {
		t.Fatalf("last turn = %+v", s.Last)
	}
	var rpc *RPCError
	if err := c.Call(context.Background(), "turn/interrupt", map[string]any{}, nil); !errors.As(err, &rpc) || rpc.Code != -32600 {
		t.Fatalf("interrupt without a turn: %v", err)
	}
}

// A server that went away finds the open request again and answers it, and
// what it had the bridge keep.
func TestRequestOutlivesTheConnection(t *testing.T) {
	r := startBridge(t)
	c := r.dial(t)
	startThread(t, c)
	turn(t, c, "edit")
	first := await(t, c, asks).Requests[0]
	if len(first.Changes) != 1 || first.Changes[0].Path != "/work/notes.txt" || first.Changes[0].Kind != "add" {
		t.Fatalf("changes = %+v", first.Changes)
	}
	if err := c.Keep(context.Background(), map[string]string{"q": "a"}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	<-c.Done()
	if err := c.Keep(context.Background(), 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("call on a closed connection: %v", err)
	}

	c = r.dial(t)
	s := c.State()
	if len(s.Requests) != 1 || !bytes.Equal(s.Requests[0].ID, first.ID) || s.Turn != "turn-1" || string(s.Kept) != `{"q":"a"}` {
		t.Fatalf("state after reconnecting = %+v", s)
	}
	if err := c.Answer(context.Background(), first.ID, map[string]string{"decision": "accept"}); err != nil {
		t.Fatal(err)
	}
	await(t, c, func(s State) bool { return s.Last != nil && s.Last.Status == "completed" && len(s.Requests) == 0 })
	var rpc *RPCError
	if err := c.Answer(context.Background(), first.ID, map[string]string{"decision": "accept"}); !errors.As(err, &rpc) || rpc.Code != CodeNotPending {
		t.Fatalf("second answer: %v", err)
	}
	log, _ := os.ReadFile(r.log)
	if n := strings.Count(string(log), `"decision":"accept"`); n != 1 {
		t.Fatalf("Codex got %d answers:\n%s", n, log)
	}
}

// Of two servers only the first answer reaches Codex.
func TestOneAnswerWins(t *testing.T) {
	r := startBridge(t)
	a, b := r.dial(t), r.dial(t)
	startThread(t, a)
	turn(t, a, "command")
	id := await(t, b, asks).Requests[0].ID
	errs := make(chan error, 2)
	for _, c := range []*Client{a, b} {
		go func() { errs <- c.Answer(context.Background(), id, map[string]string{"decision": "accept"}) }()
	}
	one, two := <-errs, <-errs
	if (one == nil) == (two == nil) {
		t.Fatalf("answers: %v, %v; want one refused", one, two)
	}
}

func TestInterruptDropsTheRequest(t *testing.T) {
	c := startBridge(t).dial(t)
	startThread(t, c)
	turn(t, c, "question")
	await(t, c, asks)
	if err := c.Call(context.Background(), "turn/interrupt", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	await(t, c, func(s State) bool { return len(s.Requests) == 0 && s.Last != nil && s.Last.Status == "interrupted" })
}

func TestTurnError(t *testing.T) {
	c := startBridge(t).dial(t)
	startThread(t, c)
	turn(t, c, "limit")
	s := await(t, c, func(s State) bool { return s.Last != nil })
	if s.Last.Status != "failed" || s.Last.ErrorKind != "usageLimitExceeded" || s.Last.Error == "" {
		t.Fatalf("last turn = %+v", s.Last)
	}
}

// An agent that ends ends the bridge, which says how first.
func TestAgentEnds(t *testing.T) {
	r := startBridge(t)
	c := r.dial(t)
	startThread(t, c)
	_ = c.Call(context.Background(), "turn/start", map[string]any{
		"threadId": fakecodex.ThreadID, "input": []map[string]string{{"text": "crash"}},
	}, nil)
	select {
	case <-c.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("the connection stayed")
	}
	if s := c.State(); !s.Exited || !strings.Contains(s.Exit, "exit status 7") || !strings.Contains(s.Exit, "fake codex: crashed") {
		t.Fatalf("state = %+v", s)
	}
	if err := <-r.ended; err == nil {
		t.Fatal("the bridge reported no error")
	}
	if _, err := os.Stat(r.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket is still there: %v", err)
	}
}

// A server that was away reads from the exit file how the agent ended.
func TestExitFile(t *testing.T) {
	dir := t.TempDir()
	spec, exit := filepath.Join(dir, "spec"), filepath.Join(dir, "exit")
	raw, _ := json.Marshal(Spec{Version: Version, Socket: filepath.Join(dir, "s"), Exit: exit, Command: filepath.Join(dir, "no-codex")})
	if err := os.WriteFile(spec, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RunFile(context.Background(), spec, &syncBuffer{}); err == nil {
		t.Fatal("a missing binary was no error")
	}
	if got, _ := os.ReadFile(exit); !strings.Contains(string(got), "no-codex") {
		t.Fatalf("exit file: %q", got)
	}
}

// Stopping the bridge (the pane closes) ends the agent.
func TestStop(t *testing.T) {
	r := startBridge(t)
	c := r.dial(t)
	r.stop()
	if err := <-r.ended; err != nil {
		t.Fatalf("stopped bridge: %v", err)
	}
	<-c.Done()
}

// The pane never shows what the agent asks or is told.
func TestPaneHoldsNoContents(t *testing.T) {
	r := startBridge(t)
	c := r.dial(t)
	startThread(t, c)
	turn(t, c, "command with a private word")
	await(t, c, asks)
	// The pane's line follows the state a client sees.
	for end := time.Now().Add(10 * time.Second); !strings.Contains(r.pane.String(), "requestApproval") && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	if out := r.pane.String(); strings.Contains(out, "private") || strings.Contains(out, "go test") || !strings.Contains(out, "requestApproval") {
		t.Fatalf("pane:\n%s", out)
	}
}

func TestSocketIsPrivate(t *testing.T) {
	r := startBridge(t)
	r.dial(t)
	for path, want := range map[string]os.FileMode{r.path: 0o600, filepath.Dir(r.path): 0o700} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %v, want %v", path, info.Mode().Perm(), want)
		}
	}
	if err := CheckSocketPath("/" + strings.Repeat("x", maxSocketPath)); err == nil {
		t.Error("a path too long for a socket was accepted")
	}
}

func TestReadSpec(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spec.json")
	for body, ok := range map[string]bool{
		`{"version":1,"socket":"/s","command":"codex"}`: true,
		`{"version":2,"socket":"/s","command":"codex"}`: false,
		`{"version":1,"command":"codex"}`:               false,
		`{`:                                             false,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadSpec(path); (err == nil) != ok {
			t.Errorf("%s: %v", body, err)
		}
	}
}
