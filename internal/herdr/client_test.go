package herdr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeServer is a newline-delimited JSON Herdr stand-in listening on a unix
// socket. It accepts any number of connections and enforces Herdr's rule of one
// in-flight request per connection: a request that arrives while another is
// still being handled resets the connection.
type fakeServer struct {
	t        *testing.T
	ln       net.Listener
	socket   string
	reqs     chan fakeRequest
	closed   chan struct{}
	once     sync.Once
	mu       sync.Mutex
	conns    map[net.Conn]struct{}
	handler  func(*fakeConn, fakeRequest) bool
	accepted atomic.Int32
	resets   atomic.Int32
}

type fakeRequest struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type fakeConn struct {
	srv      *fakeServer
	conn     net.Conn
	wmu      sync.Mutex
	inFlight atomic.Bool
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	dir, err := os.MkdirTemp("", "herdr-test-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return newFakeServerAt(t, filepath.Join(dir, "herdr.sock"))
}

// newFakeServerAt starts a fake server on an existing socket path. It lets a
// test stop a server and start a replacement at the same path, which is the
// shape of a herdr restart.
func newFakeServerAt(t *testing.T, socket string) *fakeServer {
	t.Helper()
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen unix %s: %v", socket, err)
	}
	s := &fakeServer{
		t:      t,
		ln:     ln,
		socket: socket,
		reqs:   make(chan fakeRequest, 1024),
		closed: make(chan struct{}),
		conns:  make(map[net.Conn]struct{}),
	}
	go s.accept()
	t.Cleanup(s.Close)
	return s
}

func (s *fakeServer) setHandler(h func(*fakeConn, fakeRequest) bool) {
	s.mu.Lock()
	s.handler = h
	s.mu.Unlock()
}

func (s *fakeServer) getHandler() func(*fakeConn, fakeRequest) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.handler
}

func (s *fakeServer) accept() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.accepted.Add(1)
		fc := &fakeConn{srv: s, conn: conn}
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		go fc.serve()
	}
}

// Close stops the listener and every accepted connection.
func (s *fakeServer) Close() {
	s.once.Do(func() {
		close(s.closed)
		_ = s.ln.Close()
		s.mu.Lock()
		conns := make([]net.Conn, 0, len(s.conns))
		for conn := range s.conns {
			conns = append(conns, conn)
		}
		s.mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
}

func (fc *fakeConn) serve() {
	defer func() {
		fc.srv.mu.Lock()
		delete(fc.srv.conns, fc.conn)
		fc.srv.mu.Unlock()
		_ = fc.conn.Close()
	}()

	scanner := bufio.NewScanner(fc.conn)
	scanner.Buffer(make([]byte, 64*1024), maxFrameSize)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req fakeRequest
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		// Herdr supports exactly one in-flight request per connection and
		// resets the connection on pipelining.
		if !fc.inFlight.CompareAndSwap(false, true) {
			fc.srv.resets.Add(1)
			return
		}
		select {
		case fc.srv.reqs <- req:
		case <-fc.srv.closed:
			return
		}
		go func(req fakeRequest) {
			defer fc.inFlight.Store(false)
			if h := fc.srv.getHandler(); h != nil && h(fc, req) {
				return
			}
			fc.defaultHandle(req)
		}(req)
	}
}

func (s *fakeServer) resetCount() int {
	return int(s.resets.Load())
}

func (fc *fakeConn) write(v any) {
	line, err := json.Marshal(v)
	if err != nil {
		return
	}
	fc.writeRaw(string(line) + "\n")
}

func (fc *fakeConn) writeRaw(line string) {
	fc.wmu.Lock()
	defer fc.wmu.Unlock()
	// A large line blocks until the client reads it, which under -race on a
	// loaded machine can take seconds; the test deadline is the only safe bound.
	_ = fc.conn.SetWriteDeadline(time.Now().Add(testWaitBound(fc.srv.t)))
	_, _ = fc.conn.Write([]byte(line))
}

func (fc *fakeConn) respond(id string, result any) {
	// The server considers the request complete before the response is
	// written; the next request is allowed as soon as this one is answered.
	fc.inFlight.Store(false)
	fc.write(map[string]any{"id": id, "result": result})
}

func (fc *fakeConn) respondError(id, code, message string) {
	fc.inFlight.Store(false)
	fc.write(map[string]any{"id": id, "error": map[string]string{"code": code, "message": message}})
}

func (fc *fakeConn) notify(event string, data any) {
	fc.write(map[string]any{"event": event, "data": data})
}

func (fc *fakeConn) defaultHandle(req fakeRequest) {
	switch req.Method {
	case "ping":
		fc.respond(req.ID, pongPayload(22))
	case "session.snapshot":
		fc.respond(req.ID, map[string]any{"type": "session_snapshot", "snapshot": snapshotPayload()})
	case "workspace.create":
		fc.respond(req.ID, map[string]any{
			"type":      "workspace_created",
			"workspace": workspacePayload("w1", "probe"),
			"tab":       tabPayload("w1:t1"),
			"root_pane": panePayload("w1:p1"),
		})
	case "workspace.list":
		fc.respond(req.ID, map[string]any{"type": "workspace_list", "workspaces": []any{workspacePayload("w1", "probe")}})
	case "workspace.close", "workspace.rename", "agent.send_keys":
		fc.respond(req.ID, map[string]any{"type": "ok"})
	case "agent.list":
		fc.respond(req.ID, map[string]any{"type": "agent_list", "agents": []any{agentPayload("w1:p1", "idle")}})
	case "agent.get":
		fc.respond(req.ID, map[string]any{"type": "agent_info", "agent": agentPayload("w1:p1", "idle")})
	case "agent.read":
		fc.respond(req.ID, map[string]any{"type": "pane_read", "read": paneReadPayload("hello\n")})
	case "agent.start":
		fc.respond(req.ID, map[string]any{"type": "agent_started", "agent": agentPayload("w1:p1", "working"), "argv": []string{"claude"}})
	case "agent.prompt":
		fc.respond(req.ID, map[string]any{"type": "agent_prompted", "agent": agentPayload("w1:p1", "working")})
	case "agent.wait":
		fc.respond(req.ID, map[string]any{
			"type": "wait_matched",
			"event": map[string]any{
				"event": "pane.agent_status_changed",
				"data": map[string]any{
					"pane_id":      "w1:p1",
					"workspace_id": "w1",
					"agent":        "claude",
					"agent_status": "blocked",
				},
			},
		})
	case "events.subscribe":
		fc.respond(req.ID, map[string]any{"type": "subscription_started"})
	default:
		fc.respondError(req.ID, "method_not_found", "unknown method "+req.Method)
	}
}

func pongPayload(protocol int) map[string]any {
	return map[string]any{
		"type":         "pong",
		"version":      "0.9.0",
		"protocol":     protocol,
		"capabilities": map[string]any{"health_check": true, "surface_interest": true},
	}
}

func workspacePayload(id, label string) map[string]any {
	return map[string]any{
		"workspace_id":  id,
		"number":        1,
		"label":         label,
		"focused":       true,
		"pane_count":    1,
		"tab_count":     1,
		"active_tab_id": id + ":t1",
		"agent_status":  "unknown",
	}
}

func tabPayload(id string) map[string]any {
	return map[string]any{
		"tab_id":       id,
		"workspace_id": "w1",
		"number":       1,
		"label":        "main",
		"focused":      true,
		"pane_count":   1,
		"agent_status": "unknown",
	}
}

func panePayload(id string) map[string]any {
	return map[string]any{
		"pane_id":        id,
		"terminal_id":    "term_1",
		"workspace_id":   "w1",
		"tab_id":         "w1:t1",
		"cwd":            "/tmp",
		"foreground_cwd": "/tmp",
		"agent_status":   "unknown",
		"revision":       1,
	}
}

func agentPayload(paneID, status string) map[string]any {
	return map[string]any{
		"terminal_id":      "term_1",
		"agent":            "claude",
		"agent_status":     status,
		"workspace_id":     "w1",
		"tab_id":           "w1:t1",
		"pane_id":          paneID,
		"cwd":              "/tmp",
		"foreground_cwd":   "/tmp",
		"terminal_title":   "claude",
		"focused":          false,
		"state_change_seq": 7,
		"revision":         3,
		"agent_session": map[string]any{
			"source": "herdr:claude",
			"agent":  "claude",
			"kind":   "id",
			"value":  "uuid-1",
		},
	}
}

func paneReadPayload(text string) map[string]any {
	return map[string]any{
		"pane_id":      "w1:p1",
		"workspace_id": "w1",
		"tab_id":       "w1:t1",
		"source":       "recent_unwrapped",
		"format":       "text",
		"text":         text,
		"revision":     42,
	}
}

func snapshotPayload() map[string]any {
	return map[string]any{
		"version":              "0.9.0",
		"protocol":             22,
		"focused_workspace_id": "w1",
		"focused_tab_id":       "w1:t1",
		"focused_pane_id":      "w1:p1",
		"workspaces":           []any{workspacePayload("w1", "probe")},
		"tabs":                 []any{tabPayload("w1:t1")},
		"panes":                []any{panePayload("w1:p1")},
		"layouts":              []any{},
		"agents":               []any{agentPayload("w1:p1", "idle")},
	}
}

func newTestClient(t *testing.T, srv *fakeServer) *Client {
	t.Helper()
	return newTestClientCallTimeout(t, srv, 2*time.Second)
}

// newTestClientCallTimeout is newTestClient with a chosen Config.CallTimeout,
// for a test whose call does real work (a large payload) and must not be cut
// off by a fixed 2 s bound under -race on a loaded machine.
func newTestClientCallTimeout(t *testing.T, srv *fakeServer, callTimeout time.Duration) *Client {
	t.Helper()
	c, err := New(Config{
		Socket:       srv.socket,
		Protocol:     22,
		StartTimeout: 2 * time.Second,
		CallTimeout:  callTimeout,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func waitRequest(t *testing.T, srv *fakeServer, method string) fakeRequest {
	t.Helper()
	deadline := time.After(testWaitBound(t))
	for {
		select {
		case req := <-srv.reqs:
			if req.Method == method {
				return req
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s request", method)
		}
	}
}

// waitAccepted waits until the fake server has accepted at least want
// connections. Accepting happens in a separate goroutine, so a connect that
// carries no request is not necessarily counted by the time it returns.
func waitAccepted(t *testing.T, srv *fakeServer, want int32) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for srv.accepted.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("accepted %d connections, want %d", srv.accepted.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitEvent(t *testing.T, c *Client) Event {
	t.Helper()
	select {
	case ev, ok := <-c.Events():
		if !ok {
			t.Fatal("events channel closed unexpectedly")
		}
		return ev
	case <-time.After(testWaitBound(t)):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

func pendingCount(c *Client) int {
	c.stateMu.RLock()
	conns := make([]*clientConn, 0, len(c.conns))
	for sc := range c.conns {
		conns = append(conns, sc)
	}
	c.stateMu.RUnlock()

	n := 0
	for _, sc := range conns {
		sc.pmu.Lock()
		n += len(sc.pending)
		sc.pmu.Unlock()
	}
	return n
}

func TestConcurrentRequestsAreCorrelated(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		switch req.Method {
		case "ping":
			// Delay this response so the other call completes first. Each call
			// owns a connection; responses are still correlated by id.
			go func() {
				time.Sleep(100 * time.Millisecond)
				fc.respond(req.ID, pongPayload(22))
			}()
			return true
		case "workspace.list":
			fc.respond(req.ID, map[string]any{
				"type":       "workspace_list",
				"workspaces": []any{workspacePayload("w1", "first"), workspacePayload("w2", "second")},
			})
			return true
		}
		return false
	})
	c := newTestClient(t, srv)

	var wg sync.WaitGroup
	var pong *Pong
	var pingErr error
	var workspaces []Workspace
	var listErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		pong, pingErr = c.Ping(context.Background())
	}()
	go func() {
		defer wg.Done()
		workspaces, listErr = c.WorkspaceList(context.Background())
	}()
	wg.Wait()

	if pingErr != nil {
		t.Fatalf("Ping: %v", pingErr)
	}
	if pong == nil || pong.Protocol != 22 || pong.Version != "0.9.0" {
		t.Fatalf("unexpected pong: %+v", pong)
	}
	if listErr != nil {
		t.Fatalf("WorkspaceList: %v", listErr)
	}
	if len(workspaces) != 2 || workspaces[0].Label != "first" || workspaces[1].WorkspaceID != "w2" {
		t.Fatalf("unexpected workspaces: %+v", workspaces)
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s); requests were pipelined", got)
	}
	if got := srv.accepted.Load(); got < 2 {
		t.Fatalf("accepted %d connections, want two concurrent calls on separate connections", got)
	}
}

func TestErrorFrameAsAPIError(t *testing.T) {
	cases := []struct {
		name    string
		code    string
		message string
	}{
		{name: "not found", code: "not_found", message: "workspace w404 not found"},
		{name: "blocked", code: "agent_blocked", message: "agent is waiting for approval"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t)
			srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
				if req.Method == "workspace.close" {
					fc.respondError(req.ID, tc.code, tc.message)
					return true
				}
				return false
			})
			c := newTestClient(t, srv)

			err := c.WorkspaceClose(context.Background(), "w404")
			if err == nil {
				t.Fatal("expected an error")
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("error is not *APIError: %T %v", err, err)
			}
			if apiErr.Code != tc.code || apiErr.Message != tc.message {
				t.Fatalf("unexpected APIError: %+v", apiErr)
			}
			if !IsCode(err, tc.code) {
				t.Fatalf("IsCode(%q) = false", tc.code)
			}
			if IsCode(err, "something_else") {
				t.Fatal("IsCode matched the wrong code")
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("Error() = %q, want message %q", err, tc.message)
			}
		})
	}
}

func TestNotificationDemux(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "events.subscribe" {
			fc.respond(req.ID, map[string]any{"type": "subscription_started"})
			fc.notify("pane.agent_status_changed", map[string]any{
				"pane_id":       "w1:p1",
				"workspace_id":  "w1",
				"agent":         "claude",
				"agent_status":  "blocked",
				"title":         "approve?",
				"display_agent": "Claude",
			})
			return true
		}
		return false
	})
	c := newTestClient(t, srv)

	sub := []Subscription{{Type: "pane.agent_status_changed", PaneID: "w1:p1"}}
	if err := c.Subscribe(context.Background(), sub); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	waitRequest(t, srv, "events.subscribe")

	ev := waitEvent(t, c)
	if ev.Event != "pane.agent_status_changed" {
		t.Fatalf("event = %q", ev.Event)
	}
	var status AgentStatusEvent
	if err := json.Unmarshal(ev.Data, &status); err != nil {
		t.Fatalf("decode event data: %v", err)
	}
	if status.PaneID != "w1:p1" || status.AgentStatus != "blocked" || status.DisplayAgent != "Claude" {
		t.Fatalf("unexpected status event: %+v", status)
	}
	if got := c.DroppedEvents(); got != 0 {
		t.Fatalf("DroppedEvents = %d, want 0", got)
	}

	// Duplicate subscriptions must not open another connection or send a
	// second request.
	if err := c.Subscribe(context.Background(), sub); err != nil {
		t.Fatalf("duplicate Subscribe: %v", err)
	}
	select {
	case req := <-srv.reqs:
		t.Fatalf("duplicate Subscribe sent %s", req.Method)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestContextCancellation(t *testing.T) {
	release := make(chan struct{})
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "workspace.list" {
			select {
			case <-release:
				fc.respond(req.ID, map[string]any{"type": "workspace_list", "workspaces": []any{}})
			case <-fc.srv.closed:
			}
			return true
		}
		return false
	})
	c := newTestClient(t, srv)
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseNow)

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := c.WorkspaceList(ctx)
		errCh <- err
	}()
	waitRequest(t, srv, "workspace.list")
	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("call did not return after cancellation")
	}
	if n := pendingCount(c); n != 0 {
		t.Fatalf("%d pending calls remain after cancellation", n)
	}

	// The abandoned request may still be answered; it must be ignored and must
	// not poison the connection.
	releaseNow()
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping after cancellation: %v", err)
	}
}

func TestMalformedFrameTolerance(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "workspace.list" {
			fc.writeRaw("\n")
			fc.writeRaw("this is not json\n")
			fc.writeRaw("{\"foo\":\"bar\"}\n")
			fc.writeRaw("{\"id\":\"not-a-request\",\"result\":{\"type\":\"ok\"}}\n")
			fc.respond(req.ID, map[string]any{
				"type":       "workspace_list",
				"workspaces": []any{workspacePayload("w1", "probe")},
			})
			return true
		}
		return false
	})
	c := newTestClient(t, srv)

	list, err := c.WorkspaceList(context.Background())
	if err != nil {
		t.Fatalf("WorkspaceList: %v", err)
	}
	if len(list) != 1 || list[0].Label != "probe" {
		t.Fatalf("unexpected workspaces: %+v", list)
	}
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatalf("client unusable after malformed frames: %v", err)
	}
}

func TestCloseFailsPendingCalls(t *testing.T) {
	release := make(chan struct{})
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "workspace.list" {
			select {
			case <-release:
			case <-fc.srv.closed:
			}
			return true
		}
		return false
	})
	c := newTestClient(t, srv)
	defer close(release)

	errCh := make(chan error, 1)
	go func() {
		_, err := c.WorkspaceList(context.Background())
		errCh <- err
	}()
	waitRequest(t, srv, "workspace.list")

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-errCh:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("pending call error = %v, want ErrClosed", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("pending call was not failed by Close")
	}

	select {
	case <-c.Done():
	default:
		t.Fatal("Done was not closed by Close")
	}
	if _, ok := <-c.Events(); ok {
		t.Fatal("Events was not closed by Close")
	}
	if c.Healthy() {
		t.Fatal("Healthy = true after Close")
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := c.Ping(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Ping after Close = %v, want ErrClosed", err)
	}
}

func TestLargePayload(t *testing.T) {
	const size = 2 << 20
	big := strings.Repeat("x", size)
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "agent.read" {
			fc.respond(req.ID, map[string]any{"type": "pane_read", "read": paneReadPayload(big)})
			return true
		}
		return false
	})
	// Encoding, sending and decoding 2 MiB is slow under -race on a loaded
	// machine (2.3 s was seen at load 30-44 on 12 cores), so the call is
	// bounded by the test deadline rather than the usual 2 s.
	c := newTestClientCallTimeout(t, srv, testWaitBound(t))

	read, err := c.AgentRead(context.Background(), AgentReadParams{Target: "w1:p1"})
	if err != nil {
		t.Fatalf("AgentRead: %v", err)
	}
	if len(read.Text) != size {
		t.Fatalf("text length = %d, want %d", len(read.Text), size)
	}
	if read.Revision != 42 || read.PaneID != "w1:p1" {
		t.Fatalf("unexpected read: %+v", read)
	}

	req := waitRequest(t, srv, "agent.read")
	var params map[string]any
	if err := json.Unmarshal(req.Params, &params); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	if params["source"] != "recent_unwrapped" {
		t.Fatalf("source = %v, want recent_unwrapped", params["source"])
	}
}

// TestPaneRead reads a pane by its id, for a pane herdr sees no agent in.
func TestPaneRead(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "pane.read" {
			fc.respond(req.ID, map[string]any{"type": "pane_read", "read": paneReadPayload("hello")})
			return true
		}
		return false
	})
	c := newTestClientCallTimeout(t, srv, testWaitBound(t))
	read, err := c.PaneRead(context.Background(), AgentReadParams{Target: "w1:p1", Lines: 7})
	if err != nil || read.Text != "hello" {
		t.Fatalf("PaneRead = %+v, %v", read, err)
	}
	var params map[string]any
	if err := json.Unmarshal(waitRequest(t, srv, "pane.read").Params, &params); err != nil {
		t.Fatal(err)
	}
	if params["pane_id"] != "w1:p1" || params["source"] != "recent_unwrapped" || params["lines"] != float64(7) {
		t.Fatalf("params = %v", params)
	}
	if _, err := c.PaneRead(context.Background(), AgentReadParams{}); err == nil {
		t.Fatal("PaneRead without a pane succeeded")
	}
}

// TestControlConnectionsAreSingleUse verifies that New closes its socket probe
// and that every control call dials its own connection. Herdr closes a control
// connection after one request/response, so reuse is impossible.
func TestControlConnectionsAreSingleUse(t *testing.T) {
	srv := newFakeServer(t)
	c := newTestClient(t, srv)
	waitAccepted(t, srv, 1)
	if got := c.poolSize(); got != 0 {
		t.Fatalf("poolSize after New = %d, want 0 (the probe must be closed)", got)
	}

	base := srv.accepted.Load()
	for i := 0; i < 4; i++ {
		if _, err := c.Ping(context.Background()); err != nil {
			t.Fatalf("Ping %d: %v", i, err)
		}
	}
	if got := srv.accepted.Load() - base; got != 4 {
		t.Fatalf("accepted %d connections for 4 calls, want one per call", got)
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s)", got)
	}
	if !c.Healthy() {
		t.Fatalf("client unhealthy after single-use calls: %v", c.Err())
	}
}

// TestSequentialCallsClosingServer covers the live herdr behavior: the server
// closes each control connection immediately after answering. A normal close
// after a response must not fail the next call or mark the client unhealthy.
func TestSequentialCallsClosingServer(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		switch req.Method {
		case "ping":
			fc.respond(req.ID, pongPayload(22))
		case "workspace.list":
			fc.respond(req.ID, map[string]any{
				"type":       "workspace_list",
				"workspaces": []any{workspacePayload("w1", "probe")},
			})
		default:
			return false
		}
		_ = fc.conn.Close()
		return true
	})
	c := newTestClient(t, srv)

	for i := 0; i < 4; i++ {
		if _, err := c.Ping(context.Background()); err != nil {
			t.Fatalf("Ping %d against a closing server: %v", i, err)
		}
	}
	list, err := c.WorkspaceList(context.Background())
	if err != nil {
		t.Fatalf("WorkspaceList against a closing server: %v", err)
	}
	if len(list) != 1 || list[0].Label != "probe" {
		t.Fatalf("unexpected workspaces: %+v", list)
	}
	if !c.Healthy() {
		t.Fatalf("normal post-response closes marked the client unhealthy: %v", c.Err())
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s)", got)
	}
}

// TestConcurrentCallsClosingServer checks that concurrent calls each get their
// own connection and survive the server closing it after every response.
func TestConcurrentCallsClosingServer(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method != "agent.get" {
			return false
		}
		// Hold the request briefly so the calls overlap and use separate
		// connections.
		time.Sleep(30 * time.Millisecond)
		fc.respond(req.ID, map[string]any{
			"type":  "agent_info",
			"agent": agentPayload("w1:p1", "idle"),
		})
		_ = fc.conn.Close()
		return true
	})
	c := newTestClient(t, srv)
	waitAccepted(t, srv, 1)
	base := srv.accepted.Load()

	const calls = 6
	start := make(chan struct{})
	errs := make(chan error, calls)
	for i := 0; i < calls; i++ {
		go func() {
			<-start
			_, err := c.AgentGet(context.Background(), "w1:p1")
			errs <- err
		}()
	}
	close(start)

	for i := 0; i < calls; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("AgentGet: %v", err)
			}
		case <-time.After(testWaitBound(t)):
			t.Fatal("concurrent calls did not finish")
		}
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s); requests were pipelined", got)
	}
	if got := srv.accepted.Load() - base; got < calls {
		t.Fatalf("accepted %d connections for %d calls, want one each", got, calls)
	}
	if !c.Healthy() {
		t.Fatalf("client unhealthy after concurrent closes: %v", c.Err())
	}
}

func TestSubscribeErrorDoesNotKillClient(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "events.subscribe" {
			fc.respondError(req.ID, "pane_not_found", "pane w9:p9 not found")
			return true
		}
		return false
	})
	c := newTestClient(t, srv)

	err := c.Subscribe(context.Background(), []Subscription{{
		Type:   "pane.agent_status_changed",
		PaneID: "w9:p9",
	}})
	if !IsCode(err, "pane_not_found") {
		t.Fatalf("Subscribe error = %v, want pane_not_found", err)
	}
	if !c.Healthy() {
		t.Fatalf("client unhealthy after a rejected subscription: %v", c.Err())
	}
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatalf("Ping after rejected subscription: %v", err)
	}
}

func TestPingProtocolMismatch(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "ping" {
			fc.respond(req.ID, pongPayload(23))
			return true
		}
		return false
	})
	c := newTestClient(t, srv)

	pong, err := c.Ping(context.Background())
	if err == nil {
		t.Fatal("expected a protocol mismatch error")
	}
	if pong == nil || pong.Protocol != 23 {
		t.Fatalf("pong = %+v, want protocol 23", pong)
	}
	msg := err.Error()
	if !strings.Contains(msg, "22") || !strings.Contains(msg, "23") {
		t.Fatalf("error %q does not name both protocols", msg)
	}
}

// herdr itself may be newer than the version Delta Agent needs, never older.
func TestAcceptNewerProtocol(t *testing.T) {
	for _, tc := range []struct {
		protocol int
		newer    bool
		ok       bool
	}{
		{21, true, false}, {22, true, true}, {23, true, true},
		{21, false, false}, {22, false, true}, {23, false, false},
	} {
		cfg := Config{Protocol: 22, AcceptNewer: tc.newer}
		err := cfg.checkProtocol(&Pong{Version: "9.9.9", Protocol: tc.protocol})
		if (err == nil) != tc.ok {
			t.Errorf("protocol %d, AcceptNewer %v: %v", tc.protocol, tc.newer, err)
			continue
		}
		if err == nil {
			continue
		}
		p, ok := AsProtocolError(fmt.Errorf("session not ready: %w", err))
		if !ok || p.Protocol != tc.protocol || p.Version != "9.9.9" || p.Want != 22 {
			t.Errorf("protocol %d: error %#v does not carry the versions", tc.protocol, p)
		}
		if strings.Contains(err.Error(), "or later") != tc.newer {
			t.Errorf("protocol %d, AcceptNewer %v: %q", tc.protocol, tc.newer, err)
		}
	}
}

func TestEventDropCounter(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method != "events.subscribe" {
			return false
		}
		fc.respond(req.ID, map[string]any{"type": "subscription_started"})
		go func() {
			for i := 0; i < eventBufferSize+64; i++ {
				select {
				case <-fc.srv.closed:
					return
				default:
				}
				fc.notify("pane.agent_status_changed", map[string]any{
					"pane_id":      "w1:p1",
					"workspace_id": "w1",
					"agent_status": "working",
				})
			}
		}()
		return true
	})
	c := newTestClient(t, srv)

	if err := c.Subscribe(context.Background(), []Subscription{{
		Type:   "pane.agent_status_changed",
		PaneID: "w1:p1",
	}}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	deadline := time.Now().Add(testWaitBound(t))
	for c.DroppedEvents() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no events were dropped while the consumer was idle")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestParamsOnWire(t *testing.T) {
	cases := []struct {
		name   string
		method string
		call   func(*Client) error
		want   map[string]any
	}{
		{
			name:   "workspace create omits false focus",
			method: "workspace.create",
			call: func(c *Client) error {
				_, _, err := c.WorkspaceCreate(context.Background(), WorkspaceCreateParams{
					Cwd:   "/tmp/repo",
					Label: "task-1",
				})
				return err
			},
			want: map[string]any{"cwd": "/tmp/repo", "label": "task-1"},
		},
		{
			name:   "agent start",
			method: "agent.start",
			call: func(c *Client) error {
				_, err := c.AgentStart(context.Background(), AgentStartParams{
					Name:      "task-a1b2",
					Kind:      "claude",
					PaneID:    "w1:p1",
					TimeoutMS: 60000,
					Args:      []string{"--foo"},
				})
				return err
			},
			want: map[string]any{
				"name":       "task-a1b2",
				"kind":       "claude",
				"pane_id":    "w1:p1",
				"timeout_ms": float64(60000),
				"args":       []any{"--foo"},
			},
		},
		{
			name:   "agent prompt wait",
			method: "agent.prompt",
			call: func(c *Client) error {
				return c.AgentPrompt(context.Background(), AgentPromptParams{
					Target: "task-a1b2",
					Text:   "hello",
					Wait: &PromptWait{
						Until:     []string{"idle", "done", "blocked"},
						TimeoutMS: 600000,
					},
				})
			},
			want: map[string]any{
				"target": "task-a1b2",
				"text":   "hello",
				"wait": map[string]any{
					"until":      []any{"idle", "done", "blocked"},
					"timeout_ms": float64(600000),
				},
			},
		},
		{
			name:   "agent read defaults",
			method: "agent.read",
			call: func(c *Client) error {
				_, err := c.AgentRead(context.Background(), AgentReadParams{
					Target: "w1:p1",
					Lines:  200,
				})
				return err
			},
			want: map[string]any{
				"target": "w1:p1",
				"source": "recent_unwrapped",
				"lines":  float64(200),
			},
		},
		{
			name:   "agent read with ansi",
			method: "agent.read",
			call: func(c *Client) error {
				_, err := c.AgentRead(context.Background(), AgentReadParams{
					Target: "w1:p1",
					Source: "visible",
					Format: "ansi",
				})
				return err
			},
			want: map[string]any{
				"target": "w1:p1",
				"source": "visible",
				"format": "ansi",
			},
		},
		{
			name:   "agent wait",
			method: "agent.wait",
			call: func(c *Client) error {
				_, err := c.AgentWait(context.Background(), AgentWaitParams{
					Target:    "task-a1b2",
					Until:     []string{"blocked"},
					TimeoutMS: 120000,
				})
				return err
			},
			want: map[string]any{
				"target":     "task-a1b2",
				"until":      []any{"blocked"},
				"timeout_ms": float64(120000),
			},
		},
		{
			name:   "subscribe",
			method: "events.subscribe",
			call: func(c *Client) error {
				return c.Subscribe(context.Background(), []Subscription{{
					Type:   "pane.agent_status_changed",
					PaneID: "w1:p1",
				}})
			},
			want: map[string]any{
				"subscriptions": []any{
					map[string]any{"type": "pane.agent_status_changed", "pane_id": "w1:p1"},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newFakeServer(t)
			c := newTestClient(t, srv)
			if err := tc.call(c); err != nil {
				t.Fatalf("%s: %v", tc.method, err)
			}
			req := waitRequest(t, srv, tc.method)
			var got map[string]any
			if err := json.Unmarshal(req.Params, &got); err != nil {
				t.Fatalf("decode params: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("params = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestAgentWaitReturnsCurrentAgent(t *testing.T) {
	srv := newFakeServer(t)
	c := newTestClient(t, srv)

	agent, err := c.AgentWait(context.Background(), AgentWaitParams{
		Target:    "w1:p1",
		Until:     []string{"blocked"},
		TimeoutMS: 1000,
	})
	if err != nil {
		t.Fatalf("AgentWait: %v", err)
	}
	if agent.PaneID != "w1:p1" || agent.AgentStatus != "idle" || agent.Agent != "claude" {
		t.Fatalf("unexpected agent: %+v", agent)
	}
}

func TestSnapshot(t *testing.T) {
	srv := newFakeServer(t)
	c := newTestClient(t, srv)

	snap, err := c.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if snap.Protocol != 22 || snap.Version != "0.9.0" {
		t.Fatalf("unexpected snapshot header: %+v", snap)
	}
	if snap.FocusedPaneID != "w1:p1" || len(snap.Workspaces) != 1 || len(snap.Tabs) != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if len(snap.Agents) != 1 || snap.Agents[0].Session == nil || snap.Agents[0].Session.Value != "uuid-1" {
		t.Fatalf("unexpected snapshot agents: %+v", snap.Agents)
	}
}

func TestAgentStartNameValidation(t *testing.T) {
	srv := newFakeServer(t)
	c := newTestClient(t, srv)

	_, err := c.AgentStart(context.Background(), AgentStartParams{
		Name:   "Invalid Name",
		Kind:   "claude",
		PaneID: "w1:p1",
	})
	if err == nil {
		t.Fatal("expected a validation error")
	}
	if !strings.Contains(err.Error(), "[a-z]") {
		t.Fatalf("error = %v, want the name rule", err)
	}
}

// TestAgentPromptNotCappedByCallTimeout verifies that a server-side wait longer
// than Config.CallTimeout is honoured. The call deadline for a prompt with a
// wait is Wait.TimeoutMS plus a 60s margin, not CallTimeout.
func TestAgentPromptNotCappedByCallTimeout(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "agent.prompt" {
			time.Sleep(400 * time.Millisecond)
			fc.respond(req.ID, map[string]any{
				"type":  "agent_prompted",
				"agent": agentPayload("w1:p1", "idle"),
			})
			return true
		}
		return false
	})
	c, err := New(Config{
		Socket:       srv.socket,
		Protocol:     22,
		StartTimeout: 2 * time.Second,
		CallTimeout:  100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	start := time.Now()
	err = c.AgentPrompt(context.Background(), AgentPromptParams{
		Target: "w1:p1",
		Text:   "hello",
		Wait: &PromptWait{
			Until:     []string{"idle", "done", "blocked"},
			TimeoutMS: 5000,
		},
	})
	if err != nil {
		t.Fatalf("AgentPrompt: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond {
		t.Fatalf("AgentPrompt returned after %v, expected the server-side delay", elapsed)
	}
}

// TestSubscriptionLossIsRecoverable verifies that losing the subscription
// connection is not fatal: pending control calls keep running, Events and Done
// stay open, and the client redials and re-sends the desired subscriptions.
func TestSubscriptionLossIsRecoverable(t *testing.T) {
	srv := newFakeServer(t)
	subReqs := make(chan []Subscription, 8)
	subConns := make(chan *fakeConn, 8)
	promptConns := make(chan *fakeConn, 1)
	release := make(chan struct{})
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		switch req.Method {
		case "events.subscribe":
			var p subscribeParams
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return false
			}
			subReqs <- p.Subscriptions
			subConns <- fc
			fc.respond(req.ID, map[string]any{"type": "subscription_started"})
			fc.notify("pane.agent_status_changed", map[string]any{
				"pane_id":      "w1:p1",
				"workspace_id": "w1",
				"agent_status": "working",
			})
			return true
		case "agent.prompt":
			promptConns <- fc
			select {
			case <-release:
				fc.respond(req.ID, map[string]any{
					"type":  "agent_prompted",
					"agent": agentPayload("w1:p1", "working"),
				})
			case <-fc.srv.closed:
			}
			return true
		}
		return false
	})
	c := newReconnectingClient(t, srv)
	waitReady(t, c, true)

	sub := []Subscription{{Type: "pane.agent_status_changed", PaneID: "w1:p1"}}
	if err := c.Subscribe(context.Background(), sub); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	assertSubscriptions(t, <-subReqs, sub)
	first := <-subConns
	if ev := waitEvent(t, c); ev.Event != "pane.agent_status_changed" {
		t.Fatalf("event = %q", ev.Event)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- c.AgentPrompt(context.Background(), AgentPromptParams{
			Target: "w1:p1",
			Text:   "hello",
			Wait: &PromptWait{
				Until:     []string{"idle", "done", "blocked"},
				TimeoutMS: 10000,
			},
		})
	}()
	select {
	case <-promptConns:
	case <-time.After(testWaitBound(t)):
		t.Fatal("prompt was not sent")
	}

	_ = first.conn.Close()

	select {
	case <-c.Done():
		t.Fatal("Done closed after a subscription connection loss")
	default:
	}
	select {
	case req := <-subReqs:
		assertSubscriptions(t, req, sub)
	case <-time.After(testWaitBound(t)):
		t.Fatal("client did not re-subscribe after the connection loss")
	}
	if ev := waitEvent(t, c); ev.Event != "pane.agent_status_changed" {
		t.Fatalf("event after reconnect = %q", ev.Event)
	}

	// A pending control call must survive the subscription loss.
	close(release)
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("AgentPrompt failed after a recoverable subscription loss: %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("AgentPrompt did not complete")
	}
	if !c.Ready() {
		t.Fatal("client lost readiness because of a subscription connection loss")
	}
}

// TestUnsubscribeResubscribesRemaining verifies that removing one subscription
// re-establishes only the remaining ones on the shared connection.
func TestUnsubscribeResubscribesRemaining(t *testing.T) {
	srv := newFakeServer(t)
	subReqs := make(chan []Subscription, 8)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method != "events.subscribe" {
			return false
		}
		var p subscribeParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return false
		}
		subReqs <- p.Subscriptions
		fc.respond(req.ID, map[string]any{"type": "subscription_started"})
		for _, sub := range p.Subscriptions {
			if sub.PaneID == "w1:p2" {
				fc.notify("pane.agent_status_changed", map[string]any{
					"pane_id":      "w1:p2",
					"workspace_id": "w1",
					"agent_status": "working",
				})
			}
		}
		return true
	})
	c := newTestClient(t, srv)
	ctx := context.Background()
	p1 := Subscription{Type: "pane.agent_status_changed", PaneID: "w1:p1"}
	p2 := Subscription{Type: "pane.agent_status_changed", PaneID: "w1:p2"}

	if err := c.Subscribe(ctx, []Subscription{p1}); err != nil {
		t.Fatalf("Subscribe p1: %v", err)
	}
	assertSubscriptions(t, <-subReqs, []Subscription{p1})

	if err := c.Subscribe(ctx, []Subscription{p2}); err != nil {
		t.Fatalf("Subscribe p2: %v", err)
	}
	assertSubscriptions(t, <-subReqs, []Subscription{p1, p2})
	if ev := waitEvent(t, c); ev.Event != "pane.agent_status_changed" {
		t.Fatalf("event = %q", ev.Event)
	}

	if err := c.Unsubscribe(ctx, []Subscription{p1}); err != nil {
		t.Fatalf("Unsubscribe p1: %v", err)
	}
	select {
	case req := <-subReqs:
		assertSubscriptions(t, req, []Subscription{p2})
	case <-time.After(testWaitBound(t)):
		t.Fatal("remaining subscription was not re-established")
	}
	select {
	case ev := <-c.Events():
		var status AgentStatusEvent
		if err := json.Unmarshal(ev.Data, &status); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if status.PaneID != "w1:p2" {
			t.Fatalf("event for pane %q after unsubscribe, want w1:p2", status.PaneID)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("no events after re-subscribing the remaining pane")
	}

	// Removing the last subscription closes the connection without a new
	// subscribe request (and is idempotent).
	if err := c.Unsubscribe(ctx, []Subscription{p2}); err != nil {
		t.Fatalf("Unsubscribe p2: %v", err)
	}
	if err := c.Unsubscribe(ctx, []Subscription{p2}); err != nil {
		t.Fatalf("repeat Unsubscribe p2: %v", err)
	}
	select {
	case req := <-subReqs:
		t.Fatalf("unexpected subscribe request after removing every subscription: %+v", req)
	case <-time.After(150 * time.Millisecond):
	}
}

func assertSubscriptions(t *testing.T, got, want []Subscription) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("subscriptions = %+v, want %+v", got, want)
	}
}

func reconnectTestConfig(socket string) Config {
	return Config{
		Socket:           socket,
		Protocol:         22,
		StartTimeout:     time.Second,
		CallTimeout:      time.Second,
		reconnectInitial: 10 * time.Millisecond,
		reconnectMax:     50 * time.Millisecond,
		readyCheck:       20 * time.Millisecond,
	}
}

func newReconnectingClient(t *testing.T, srv *fakeServer) *Client {
	t.Helper()
	c, err := NewReconnecting(reconnectTestConfig(srv.socket))
	if err != nil {
		t.Fatalf("NewReconnecting: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func waitReady(t *testing.T, c *Client, want bool) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for c.Ready() != want {
		if time.Now().After(deadline) {
			t.Fatalf("Ready() never became %v (err=%v)", want, c.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestReconnectingClientRecoversAfterServerRestart proves that control calls
// are dialed lazily and succeed again after herdr is restarted, without the
// process being recreated.
func TestReconnectingClientRecoversAfterServerRestart(t *testing.T) {
	srv := newFakeServer(t)
	socket := srv.socket
	c := newReconnectingClient(t, srv)
	waitReady(t, c, true)

	if _, err := c.WorkspaceList(context.Background()); err != nil {
		t.Fatalf("WorkspaceList before restart: %v", err)
	}

	srv.Close()
	waitReady(t, c, false)

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	_, err := c.WorkspaceList(ctx)
	cancel()
	if err == nil {
		t.Fatal("WorkspaceList succeeded while the server was down")
	}

	newFakeServerAt(t, socket)
	deadline := time.Now().Add(testWaitBound(t))
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, err := c.WorkspaceList(ctx)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("control calls did not recover after the restart: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	waitReady(t, c, true)
}

// TestSubscriptionsRecoverAfterServerRestart verifies the subscription
// supervisor keeps retrying through a full server outage and re-sends the
// desired set once a server is listening again.
func TestSubscriptionsRecoverAfterServerRestart(t *testing.T) {
	srv := newFakeServer(t)
	socket := srv.socket
	c := newReconnectingClient(t, srv)
	waitReady(t, c, true)

	sub := []Subscription{{Type: "pane.agent_status_changed", PaneID: "w1:p1"}}
	if err := c.Subscribe(context.Background(), sub); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	assertSubscribeRequest(t, waitRequest(t, srv, "events.subscribe"), sub)

	srv.Close()

	srv2 := newFakeServerAt(t, socket)
	assertSubscribeRequest(t, waitRequest(t, srv2, "events.subscribe"), sub)
	waitReady(t, c, true)
}

func assertSubscribeRequest(t *testing.T, req fakeRequest, want []Subscription) {
	t.Helper()
	var params subscribeParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		t.Fatalf("decode subscribe params: %v", err)
	}
	assertSubscriptions(t, params.Subscriptions, want)
}

// TestWaitReady verifies that readiness can be awaited without polling and
// that cancellation and Close unblock the wait.
func TestWaitReady(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "late.sock")
	c, err := NewReconnecting(reconnectTestConfig(socket))
	if err != nil {
		t.Fatalf("NewReconnecting: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	err = c.WaitReady(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitReady without a server = %v, want context.DeadlineExceeded", err)
	}

	newFakeServerAt(t, socket)
	ctx, cancel = context.WithTimeout(context.Background(), testWaitBound(t))
	err = c.WaitReady(ctx)
	cancel()
	if err != nil {
		t.Fatalf("WaitReady after the server started: %v", err)
	}
	if !c.Ready() {
		t.Fatal("Ready = false after WaitReady returned nil")
	}

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.WaitReady(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("WaitReady after Close = %v, want ErrClosed", err)
	}
}

// TestWaitReadyOnStrictClient verifies that New is immediately ready.
func TestWaitReadyOnStrictClient(t *testing.T) {
	srv := newFakeServer(t)
	c := newTestClient(t, srv)
	if err := c.WaitReady(context.Background()); err != nil {
		t.Fatalf("WaitReady on a strictly constructed client: %v", err)
	}
}

// TestNewReconnectingWithoutLiveSocket verifies the non-strict constructor:
// invalid configuration fails, but an unreachable socket does not.
func TestNewReconnectingWithoutLiveSocket(t *testing.T) {
	if _, err := NewReconnecting(Config{Session: "bad/name"}); err == nil {
		t.Fatal("NewReconnecting accepted an invalid session name")
	}

	socket := filepath.Join(t.TempDir(), "missing.sock")
	c, err := NewReconnecting(reconnectTestConfig(socket))
	if err != nil {
		t.Fatalf("NewReconnecting: %v", err)
	}
	if c.Ready() {
		t.Fatal("Ready = true without a live socket")
	}
	if c.Healthy() {
		t.Fatal("Healthy = true without a live socket")
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if c.Ready() {
		t.Fatal("Ready = true after Close")
	}
	if _, ok := <-c.Events(); ok {
		t.Fatal("Events was not closed by Close")
	}
	if err := c.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if _, err := c.Ping(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("Ping after Close = %v, want ErrClosed", err)
	}

	// The strict constructor keeps failing when the socket is absent.
	if _, err := New(Config{Socket: socket, StartTimeout: 100 * time.Millisecond}); err == nil {
		t.Fatal("New succeeded without a live socket")
	}
}

func TestPoolConcurrentAgentGets(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "agent.get" {
			time.Sleep(100 * time.Millisecond)
			fc.respond(req.ID, map[string]any{
				"type":  "agent_info",
				"agent": agentPayload("w1:p1", "idle"),
			})
			return true
		}
		return false
	})
	c := newTestClient(t, srv)

	start := make(chan struct{})
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			_, err := c.AgentGet(context.Background(), "w1:p1")
			errs <- err
		}()
	}
	close(start)

	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("AgentGet: %v", err)
			}
		case <-time.After(testWaitBound(t)):
			t.Fatal("concurrent AgentGet calls did not finish")
		}
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s); requests were pipelined", got)
	}
	if got := srv.accepted.Load(); got < 2 {
		t.Fatalf("accepted %d connections, want two", got)
	}
}

// TestPoolLongPromptWithPolls reproduces the orchestrator shape: a blocking
// agent.prompt holds one connection while AgentGet polls run concurrently.
// With one request per connection they must not be pipelined onto the prompt's
// connection.
func TestPoolLongPromptWithPolls(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		switch req.Method {
		case "agent.prompt":
			time.Sleep(600 * time.Millisecond)
			fc.respond(req.ID, map[string]any{
				"type":  "agent_prompted",
				"agent": agentPayload("w1:p1", "idle"),
			})
			return true
		case "agent.get":
			fc.respond(req.ID, map[string]any{
				"type":  "agent_info",
				"agent": agentPayload("w1:p1", "working"),
			})
			return true
		}
		return false
	})
	c := newTestClient(t, srv)

	promptErr := make(chan error, 1)
	go func() {
		promptErr <- c.AgentPrompt(context.Background(), AgentPromptParams{
			Target: "w1:p1",
			Text:   "hello",
			Wait: &PromptWait{
				Until:     []string{"idle", "done", "blocked"},
				TimeoutMS: 10000,
			},
		})
	}()
	waitRequest(t, srv, "agent.prompt")

	polls := 0
	deadline := time.Now().Add(testWaitBound(t))
	for {
		select {
		case err := <-promptErr:
			if err != nil {
				t.Fatalf("AgentPrompt: %v", err)
			}
			if polls == 0 {
				t.Fatal("no AgentGet polls were made while the prompt was pending")
			}
			if got := srv.resetCount(); got != 0 {
				t.Fatalf("server reset %d connection(s); polling was pipelined onto the prompt", got)
			}
			return
		default:
		}

		if time.Now().After(deadline) {
			t.Fatal("AgentPrompt did not complete")
		}
		if _, err := c.AgentGet(context.Background(), "w1:p1"); err != nil {
			t.Fatalf("AgentGet poll: %v", err)
		}
		polls++
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPoolCapWaitsAndCompletes(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "agent.get" {
			time.Sleep(150 * time.Millisecond)
			fc.respond(req.ID, map[string]any{
				"type":  "agent_info",
				"agent": agentPayload("w1:p1", "idle"),
			})
			return true
		}
		return false
	})
	c := newTestClient(t, srv)
	waitAccepted(t, srv, 1)
	base := srv.accepted.Load()
	c.maxConns = 2

	start := make(chan struct{})
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() {
			<-start
			_, err := c.AgentGet(context.Background(), "w1:p1")
			errs <- err
		}()
	}
	close(start)

	for i := 0; i < 3; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("AgentGet: %v", err)
			}
		case <-time.After(testWaitBound(t)):
			t.Fatal("pool waiters deadlocked")
		}
	}
	if got := srv.accepted.Load() - base; got != 3 {
		t.Fatalf("accepted %d connections for 3 calls, want one per call", got)
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s)", got)
	}
}

func TestPoolCapContextCancellation(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }

	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "agent.get" {
			select {
			case <-release:
				fc.respond(req.ID, map[string]any{
					"type":  "agent_info",
					"agent": agentPayload("w1:p1", "idle"),
				})
			case <-fc.srv.closed:
			}
			return true
		}
		return false
	})
	c := newTestClient(t, srv)
	c.maxConns = 1
	t.Cleanup(releaseNow)

	firstErr := make(chan error, 1)
	go func() {
		_, err := c.AgentGet(context.Background(), "w1:p1")
		firstErr <- err
	}()
	waitRequest(t, srv, "agent.get")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.AgentGet(ctx, "w1:p1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting call error = %v, want context.DeadlineExceeded", err)
	}

	releaseNow()
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("occupying call: %v", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("occupying call did not finish")
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s)", got)
	}
}

func TestPoolConnectionErrorIsolation(t *testing.T) {
	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method != "agent.get" {
			return false
		}
		var p struct {
			Target string `json:"target"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.Target == "bad" {
			_ = fc.conn.Close()
			return true
		}
		time.Sleep(100 * time.Millisecond)
		fc.respond(req.ID, map[string]any{
			"type":  "agent_info",
			"agent": agentPayload("w1:p1", "idle"),
		})
		return true
	})
	c := newTestClient(t, srv)

	type result struct {
		target string
		err    error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, target := range []string{"bad", "good"} {
		target := target
		go func() {
			<-start
			_, err := c.AgentGet(context.Background(), target)
			results <- result{target: target, err: err}
		}()
	}
	close(start)

	for i := 0; i < 2; i++ {
		select {
		case res := <-results:
			if res.target == "bad" && res.err == nil {
				t.Fatal("call on the broken connection succeeded")
			}
			if res.target == "good" && res.err != nil {
				t.Fatalf("unrelated call failed: %v", res.err)
			}
		case <-time.After(testWaitBound(t)):
			t.Fatal("calls did not finish")
		}
	}

	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatalf("client unusable after a single connection error: %v", err)
	}
	if got := srv.resetCount(); got != 0 {
		t.Fatalf("server reset %d connection(s)", got)
	}
}

func TestPoolCloseUnblocksWaiter(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }

	srv := newFakeServer(t)
	srv.setHandler(func(fc *fakeConn, req fakeRequest) bool {
		if req.Method == "agent.get" {
			select {
			case <-release:
				fc.respond(req.ID, map[string]any{
					"type":  "agent_info",
					"agent": agentPayload("w1:p1", "idle"),
				})
			case <-fc.srv.closed:
			}
			return true
		}
		return false
	})
	c := newTestClient(t, srv)
	c.maxConns = 1
	t.Cleanup(releaseNow)

	firstErr := make(chan error, 1)
	go func() {
		_, err := c.AgentGet(context.Background(), "w1:p1")
		firstErr <- err
	}()
	waitRequest(t, srv, "agent.get")

	waiterErr := make(chan error, 1)
	go func() {
		_, err := c.AgentGet(context.Background(), "w1:p1")
		waiterErr <- err
	}()
	time.Sleep(50 * time.Millisecond)

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-waiterErr:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("pool waiter error = %v, want ErrClosed", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("pool waiter was not unblocked by Close")
	}
	select {
	case err := <-firstErr:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("checked-out call error = %v, want ErrClosed", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("checked-out call was not failed by Close")
	}
	releaseNow()
}

func TestErrClosedSentinel(t *testing.T) {
	if !errors.Is(fmt.Errorf("wrapped: %w", ErrClosed), ErrClosed) {
		t.Fatal("ErrClosed does not survive wrapping")
	}
}

// A client given Dial reaches its server through it, never through the
// socket path, which then only names the server (a remote runner's host is
// reached through its tunnel).
func TestDialReplacesTheSocket(t *testing.T) {
	srv := newFakeServer(t)
	var dials atomic.Int32
	c, err := NewReconnecting(Config{
		Session: "runner",
		Socket:  "runner rnr_test",
		Dial: func(ctx context.Context) (net.Conn, error) {
			dials.Add(1)
			var d net.Dialer
			return d.DialContext(ctx, "unix", srv.socket)
		},
		reconnectInitial: 10 * time.Millisecond,
		reconnectMax:     20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewReconnecting: %v", err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.WaitReady(ctx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
	if _, err := c.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if dials.Load() == 0 || srv.accepted.Load() == 0 {
		t.Fatalf("dials = %d, accepted = %d", dials.Load(), srv.accepted.Load())
	}
}
