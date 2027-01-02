package codexbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxDiff is how much of one file's diff a request carries.
	maxDiff = 4 << 10
	// maxStderr is how much of app-server's stderr is kept for State.Exit.
	maxStderr = 4 << 10
	// maxItems bounds the edits remembered while they are in progress.
	maxItems = 64
	// writeTimeout drops a client that stopped reading.
	writeTimeout = 10 * time.Second
	// stopGrace is how long app-server gets to end after its stdin closed.
	stopGrace = 3 * time.Second
	// maxSocketPath is the longest path a Unix socket can have on every
	// system Delta Agent runs on (104 bytes on macOS, its NUL included).
	maxSocketPath = 103
)

// CheckSocketPath refuses a path no Unix socket can have.
func CheckSocketPath(path string) error {
	if len(path) > maxSocketPath {
		return fmt.Errorf("the socket path %s is longer than %d bytes: use a shorter data directory", path, maxSocketPath)
	}
	return nil
}

// ReadSpec reads the file the server wrote for the bridge.
func ReadSpec(path string) (Spec, error) {
	var s Spec
	raw, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("read %s: %w", path, err)
	}
	if s.Version != Version || s.Socket == "" || s.Command == "" {
		return s, fmt.Errorf("%s is not a bridge description of version %d", path, Version)
	}
	return s, nil
}

// RunFile is Run for the description at path. It leaves why it ended in the
// description's Exit file, unless it was told to stop.
func RunFile(ctx context.Context, path string, out io.Writer) error {
	spec, err := ReadSpec(path)
	if err != nil {
		return err
	}
	if err = Run(ctx, spec, out); err != nil && spec.Exit != "" {
		_ = os.WriteFile(spec.Exit, []byte(err.Error()), 0o600)
	}
	return err
}

// bridge is a running bridge.
type bridge struct {
	out io.Writer // the pane, for a person who looks

	mu       sync.Mutex
	state    State
	clients  map[*clientConn]struct{}
	calls    map[int64]func(rpcMessage)
	nextCall int64
	items    map[string][]Change
	order    []string // items, oldest first
	stderr   []byte

	writeMu sync.Mutex
	stdin   io.WriteCloser
}

// Run starts app-server and serves the socket until app-server ends or ctx
// does. out is the pane.
func Run(ctx context.Context, spec Spec, out io.Writer) error {
	if err := CheckSocketPath(spec.Socket); err != nil {
		return err
	}
	ln, err := listen(spec.Socket)
	if err != nil {
		return err
	}
	defer os.Remove(spec.Socket)
	defer ln.Close()

	b := &bridge{
		out: out, state: State{Version: Version}, clients: map[*clientConn]struct{}{},
		calls: map[int64]func(rpcMessage){}, items: map[string][]Change{},
	}
	cmd := exec.Command(spec.Command, spec.Args...)
	// A session of its own: Ctrl-C typed in the pane ends neither the agent
	// nor its turn, and a wrapper (sudo) finds no terminal to take over.
	detach(cmd)
	if b.stdin, err = cmd.StdinPipe(); err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = stderrTail{b}
	// A process it left behind may hold stderr open.
	cmd.WaitDelay = stopGrace
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start codex app-server: %w", err)
	}
	b.say("Codex runs here without its own screen: Delta Agent drives it over structured messages.")
	b.say("Follow and answer it in the task. Typing here does nothing.")

	go b.accept(ln)
	read := make(chan struct{})
	go func() {
		defer close(read)
		b.readAgent(stdout)
	}()
	b.initialize(spec)

	stopped := false
	select {
	case <-read:
	case <-ctx.Done():
		stopped = true
	}
	// app-server ends when its stdin does, in a container too.
	_ = b.stdin.Close()
	kill := time.AfterFunc(stopGrace, func() { killTree(cmd) })
	<-read
	werr := cmd.Wait()
	kill.Stop()
	how := b.exited(werr)
	if stopped {
		return nil
	}
	return errors.New(how)
}

func listen(path string) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// Every run has a socket of its own name; one that is there was left by
	// a bridge that was killed.
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, fmt.Errorf("another bridge serves %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// The directory is private already.
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (b *bridge) say(format string, args ...any) {
	fmt.Fprintf(b.out, format+"\n", args...)
}

// stderrTail keeps the end of app-server's stderr. It is not copied to the
// pane: a warning there would read as the agent's state.
type stderrTail struct{ b *bridge }

func (t stderrTail) Write(p []byte) (int, error) {
	t.b.mu.Lock()
	defer t.b.mu.Unlock()
	t.b.stderr = append(t.b.stderr, p...)
	if over := len(t.b.stderr) - maxStderr; over > 0 {
		t.b.stderr = append([]byte(nil), t.b.stderr[over:]...)
	}
	return len(p), nil
}

func (b *bridge) initialize(spec Spec) {
	params, _ := json.Marshal(map[string]any{
		"clientInfo": map[string]string{
			"name": spec.ClientName, "title": spec.ClientTitle, "version": spec.ClientVersion,
		},
		"capabilities": map[string]any{"experimentalApi": true},
	})
	b.call("initialize", params, func(m rpcMessage) {
		if m.Error != nil {
			b.say("Codex refused the connection: %s", m.Error.Message)
			_ = b.stdin.Close()
			return
		}
		b.send(rpcMessage{Method: "initialized"})
		b.change(func(s *State) { s.Ready = true })
	})
}

// send writes one message to app-server.
func (b *bridge) send(m rpcMessage) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	_, err = b.stdin.Write(append(line, '\n'))
	return err
}

// call sends a request; done gets its answer on the reader's goroutine.
func (b *bridge) call(method string, params json.RawMessage, done func(rpcMessage)) {
	b.mu.Lock()
	if b.state.Exited {
		b.mu.Unlock()
		done(rpcMessage{Error: &RPCError{Code: CodeExited, Message: "codex app-server has ended"}})
		return
	}
	b.nextCall++
	id := b.nextCall
	b.calls[id] = done
	b.mu.Unlock()
	if err := b.send(rpcMessage{ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: method, Params: params}); err != nil {
		b.mu.Lock()
		_, mine := b.calls[id]
		delete(b.calls, id)
		b.mu.Unlock()
		if mine {
			done(rpcMessage{Error: &RPCError{Code: CodeExited, Message: "write to codex app-server: " + err.Error()}})
		}
	}
}

// change applies fn to the state and sends it to every client.
func (b *bridge) change(fn func(*State)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fn(&b.state)
	b.broadcastLocked()
}

func (b *bridge) broadcastLocked() {
	line := encodeLine(fromBridge{State: &b.state})
	for c := range b.clients {
		c.push(line, true)
	}
}

func encodeLine(v any) []byte {
	line, err := json.Marshal(v)
	if err != nil {
		// Only raw JSON that app-server or the server sent is embedded, and
		// that was decoded before.
		line = []byte(`{}`)
	}
	return append(line, '\n')
}

func (b *bridge) readAgent(r io.Reader) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var m rpcMessage
			if json.Unmarshal(line, &m) == nil {
				b.receive(m)
			}
		}
		if err != nil {
			return
		}
	}
}

// receive takes in one message of app-server.
func (b *bridge) receive(m rpcMessage) {
	switch {
	case m.Method != "" && len(m.ID) > 0:
		b.change(func(s *State) {
			s.Requests = append(s.Requests, Request{
				ID: m.ID, Method: m.Method, Params: m.Params, Changes: b.itemOf(m.Params),
			})
		})
		b.say("Codex asks something (%s).", m.Method)
	case m.Method != "":
		b.notified(m.Method, m.Params)
	default:
		id, err := strconv.ParseInt(string(m.ID), 10, 64)
		if err != nil {
			return
		}
		b.mu.Lock()
		done := b.calls[id]
		delete(b.calls, id)
		b.mu.Unlock()
		if done != nil {
			done(m)
		}
	}
}

// itemOf is the edit a request's params name. b.mu is held.
func (b *bridge) itemOf(params json.RawMessage) []Change {
	var p struct {
		ItemID string `json:"itemId"`
	}
	_ = json.Unmarshal(params, &p)
	return b.items[p.ItemID]
}

// notified takes in what the state depends on and drops the rest: the
// conversation is read from Codex's own log.
func (b *bridge) notified(method string, params json.RawMessage) {
	switch method {
	case "thread/status/changed":
		var p struct {
			ThreadID string       `json:"threadId"`
			Status   threadStatus `json:"status"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		b.change(func(s *State) {
			if p.ThreadID == s.Thread {
				p.Status.apply(s)
			}
		})
	case "turn/started", "turn/completed":
		var p struct {
			ThreadID string     `json:"threadId"`
			Turn     threadTurn `json:"turn"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		ours := false
		b.change(func(s *State) {
			ours = p.ThreadID == s.Thread
			if method == "turn/started" {
				if ours {
					s.Turn = p.Turn.ID
				}
				return
			}
			// What a turn asked ends with it, a subagent's too.
			s.Requests = slices.DeleteFunc(s.Requests, func(r Request) bool {
				var q struct {
					TurnID string `json:"turnId"`
				}
				return json.Unmarshal(r.Params, &q) == nil && q.TurnID != "" && q.TurnID == p.Turn.ID
			})
			if !ours {
				return
			}
			s.Last = p.Turn.ended()
			if s.Turn == p.Turn.ID {
				s.Turn = ""
			}
		})
		if ours && method == "turn/started" {
			b.say("Turn started.")
		} else if ours {
			b.say("Turn %s.", p.Turn.Status)
		}
	case "serverRequest/resolved":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		b.change(func(s *State) { removeRequest(s, p.RequestID) })
	case "item/started", "item/completed":
		var p struct {
			Item struct {
				Type    string `json:"type"`
				ID      string `json:"id"`
				Changes []struct {
					Path string `json:"path"`
					Kind struct {
						Type     string `json:"type"`
						MovePath string `json:"move_path"`
					} `json:"kind"`
					Diff string `json:"diff"`
				} `json:"changes"`
			} `json:"item"`
		}
		if json.Unmarshal(params, &p) != nil || p.Item.Type != "fileChange" {
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		b.order = slices.DeleteFunc(b.order, func(id string) bool { return id == p.Item.ID })
		delete(b.items, p.Item.ID)
		if method == "item/completed" {
			return
		}
		changes := make([]Change, 0, len(p.Item.Changes))
		for _, c := range p.Item.Changes {
			diff, cut := c.Diff, false
			if len(diff) > maxDiff {
				diff, cut = strings.ToValidUTF8(diff[:maxDiff], ""), true
			}
			changes = append(changes, Change{Path: c.Path, Kind: c.Kind.Type, Moved: c.Kind.MovePath, Diff: diff, Cut: cut})
		}
		b.items[p.Item.ID] = changes
		if b.order = append(b.order, p.Item.ID); len(b.order) > maxItems {
			delete(b.items, b.order[0])
			b.order = b.order[1:]
		}
	}
}

type threadStatus struct {
	Type  string   `json:"type"`
	Flags []string `json:"activeFlags"`
}

func (t threadStatus) apply(s *State) {
	s.Active, s.Flags = t.Type == "active", t.Flags
}

type threadTurn struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string          `json:"message"`
		Info    json.RawMessage `json:"codexErrorInfo"`
	} `json:"error"`
}

func (t threadTurn) ended() *Turn {
	out := &Turn{ID: t.ID, Status: t.Status}
	if t.Error != nil {
		out.Error = t.Error.Message
		// A name, or an object keyed by the name.
		var name string
		var keyed map[string]json.RawMessage
		if json.Unmarshal(t.Error.Info, &name) == nil {
			out.ErrorKind = name
		} else if json.Unmarshal(t.Error.Info, &keyed) == nil {
			for k := range keyed {
				out.ErrorKind = k
			}
		}
	}
	return out
}

func removeRequest(s *State, id json.RawMessage) bool {
	n := len(s.Requests)
	s.Requests = slices.DeleteFunc(s.Requests, func(r Request) bool { return bytes.Equal(r.ID, id) })
	return len(s.Requests) != n
}

// answered takes in the answer to a call a client made, before the client
// gets it: the state then already names the thread or the turn.
func (b *bridge) answered(method string, m rpcMessage) {
	if m.Error != nil {
		return
	}
	switch method {
	case "thread/start", "thread/resume":
		var r struct {
			Thread struct {
				ID     string       `json:"id"`
				Status threadStatus `json:"status"`
			} `json:"thread"`
		}
		if json.Unmarshal(m.Result, &r) == nil && r.Thread.ID != "" {
			b.change(func(s *State) {
				s.Thread = r.Thread.ID
				r.Thread.Status.apply(s)
			})
		}
	case "turn/start":
		var r struct {
			Turn threadTurn `json:"turn"`
		}
		if json.Unmarshal(m.Result, &r) == nil && r.Turn.Status == "inProgress" {
			b.change(func(s *State) {
				if s.Last == nil || s.Last.ID != r.Turn.ID {
					s.Turn = r.Turn.ID
				}
			})
		}
	}
}

// exited tells the clients how app-server ended, waits for them to read it
// and returns it.
func (b *bridge) exited(err error) string {
	how := "codex app-server ended"
	if err != nil {
		how += ": " + err.Error()
	}
	b.mu.Lock()
	if tail := strings.TrimSpace(strings.ToValidUTF8(string(b.stderr), "")); tail != "" {
		how += "\n" + tail
	}
	b.state.Exited, b.state.Exit = true, how
	b.state.Active, b.state.Flags, b.state.Turn, b.state.Requests = false, nil, "", nil
	calls := b.calls
	b.calls = map[int64]func(rpcMessage){}
	b.broadcastLocked()
	b.mu.Unlock()
	for _, done := range calls {
		done(rpcMessage{Error: &RPCError{Code: CodeExited, Message: "codex app-server has ended"}})
	}
	b.mu.Lock()
	clients := make([]*clientConn, 0, len(b.clients))
	for c := range b.clients {
		clients = append(clients, c)
	}
	b.mu.Unlock()
	for _, c := range clients {
		c.finish()
		c.conn.Close()
	}
	return how
}

func (b *bridge) accept(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		if err := checkPeer(conn); err != nil {
			b.say("Refused a connection: %v", err)
			conn.Close()
			continue
		}
		c := newClientConn(conn)
		b.mu.Lock()
		b.clients[c] = struct{}{}
		c.push(encodeLine(fromBridge{State: &b.state}), true)
		b.mu.Unlock()
		go c.write()
		go func() {
			b.serve(c)
			b.mu.Lock()
			delete(b.clients, c)
			b.mu.Unlock()
			c.conn.Close()
			c.finish()
		}()
	}
}

func (b *bridge) serve(c *clientConn) {
	br := bufio.NewReaderSize(c.conn, 64<<10)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return
		}
		var cmd Command
		if json.Unmarshal(line, &cmd) != nil {
			return
		}
		b.command(c, cmd)
	}
}

func (b *bridge) command(c *clientConn, cmd Command) {
	reply := func(result json.RawMessage, err *RPCError) {
		if err == nil && len(result) == 0 {
			result = json.RawMessage(`{}`)
		}
		c.push(encodeLine(fromBridge{ID: cmd.ID, Result: result, Error: err}), false)
	}
	switch {
	case len(cmd.Keep) > 0:
		b.change(func(s *State) { s.Kept = cmd.Keep })
		reply(nil, nil)
	case len(cmd.Answer) > 0:
		// Taken off the list first: of two answers only one is passed on.
		open := false
		b.change(func(s *State) { open = removeRequest(s, cmd.Answer) })
		if !open {
			reply(nil, &RPCError{Code: CodeNotPending, Message: "Codex no longer waits for this answer"})
			return
		}
		if err := b.send(rpcMessage{ID: cmd.Answer, Result: cmd.Result, Error: cmd.Error}); err != nil {
			reply(nil, &RPCError{Code: CodeExited, Message: "write to codex app-server: " + err.Error()})
			return
		}
		reply(nil, nil)
	case cmd.Method != "":
		b.call(cmd.Method, cmd.Params, func(m rpcMessage) {
			b.answered(cmd.Method, m)
			reply(m.Result, m.Error)
		})
	default:
		reply(nil, &RPCError{Code: -32600, Message: "empty command"})
	}
}

// clientConn is one connected server. Lines queue up without holding the
// bridge; of states only the newest waits.
type clientConn struct {
	conn net.Conn
	mu   sync.Mutex
	cond *sync.Cond
	out  []outLine
	end  bool
	done chan struct{}
}

type outLine struct {
	line  []byte
	state bool
}

func newClientConn(conn net.Conn) *clientConn {
	c := &clientConn{conn: conn, done: make(chan struct{})}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *clientConn) push(line []byte, state bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.end {
		return
	}
	if n := len(c.out); state && n > 0 && c.out[n-1].state {
		c.out[n-1].line = line
	} else {
		c.out = append(c.out, outLine{line, state})
	}
	c.cond.Signal()
}

// finish lets the writer end once it wrote what waits, and waits for that.
func (c *clientConn) finish() {
	c.mu.Lock()
	c.end = true
	c.cond.Signal()
	c.mu.Unlock()
	<-c.done
}

func (c *clientConn) write() {
	defer close(c.done)
	for {
		c.mu.Lock()
		for len(c.out) == 0 && !c.end {
			c.cond.Wait()
		}
		if len(c.out) == 0 {
			c.mu.Unlock()
			return
		}
		next := c.out[0]
		c.out = c.out[1:]
		c.mu.Unlock()
		_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := c.conn.Write(next.line); err != nil {
			c.conn.Close()
			c.mu.Lock()
			c.end, c.out = true, nil
			c.mu.Unlock()
			return
		}
	}
}
