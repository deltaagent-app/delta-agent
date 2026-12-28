package herdr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

type connKind int

const (
	kindControl connKind = iota
	kindSub
)

// callResult is delivered from a connection's read loop to the goroutine
// waiting for a response.
type callResult struct {
	result json.RawMessage
	err    error
}

// clientConn is one socket connection with its own read loop. Control
// connections carry ordinary request/response calls; subscription connections
// carry events.subscribe and the notifications that follow it.
type clientConn struct {
	c    *Client
	conn net.Conn
	kind connKind

	// quiet suppresses connFailed for a connection that was deliberately
	// abandoned.
	quiet atomic.Bool
	dead  atomic.Bool
	// answered records that a response frame was received. Herdr closes a
	// control connection after answering, so a peer close after an answer is
	// routine rather than a connection failure.
	answered atomic.Bool
	// lost is closed as soon as the connection fails. The subscription
	// supervisor waits on it to reconnect and re-send subscriptions.
	lost     chan struct{}
	lostOnce sync.Once

	wmu sync.Mutex
	pmu sync.Mutex

	pending map[string]chan callResult
}

// newConn registers conn, starts its read loop, and returns the wrapper.
func (c *Client) newConn(conn net.Conn, kind connKind) (*clientConn, error) {
	sc := &clientConn{
		c:       c,
		conn:    conn,
		kind:    kind,
		pending: make(map[string]chan callResult),
		lost:    make(chan struct{}),
	}
	if err := c.addConn(sc); err != nil {
		return nil, err
	}
	go sc.readLoop()
	return sc, nil
}

// dial opens a new unix socket connection to the session, or a connection
// through Config.Dial when one is set.
func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	timeout := c.cfg.StartTimeout
	if timeout <= 0 {
		timeout = defaultStartTimeout
	}
	if c.cfg.Dial != nil {
		dctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		conn, err := c.cfg.Dial(dctx)
		if err != nil {
			return nil, fmt.Errorf("herdr: dial %s: %w", c.socket, err)
		}
		return conn, nil
	}
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf(
				"herdr: socket %s does not exist (is session %q running? enable AutoStart to start it): %w",
				c.socket, c.cfg.Session, err)
		}
		return nil, fmt.Errorf("herdr: dial %s: %w", c.socket, err)
	}
	if pid := PeerPID(conn); pid > 0 {
		c.serverPID.Store(int64(pid))
	}
	return conn, nil
}

// ServerPID is the process that served the client's latest connection, the
// herdr server or the built-in terminal host, or 0 before the first one and
// where the system does not say (PeerPID).
func (c *Client) ServerPID() int { return int(c.serverPID.Load()) }

func (sc *clientConn) readLoop() {
	defer sc.c.wg.Done()

	scanner := bufio.NewScanner(sc.conn)
	scanner.Buffer(make([]byte, 64*1024), maxFrameSize)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		sc.handleFrame(line)
	}

	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	sc.fail(err)
}

func (sc *clientConn) handleFrame(line []byte) {
	var f wireFrame
	if err := json.Unmarshal(line, &f); err != nil {
		logf("herdr: skipping malformed frame: %v", err)
		return
	}

	if f.ID != "" {
		ch := sc.takePending(f.ID)
		if ch == nil {
			logf("herdr: skipping response for unknown request id %q", f.ID)
			return
		}
		sc.answered.Store(true)
		var res callResult
		switch {
		case f.Error != nil:
			res.err = &APIError{Code: f.Error.Code, Message: f.Error.Message}
		case len(f.Result) == 0:
			res.err = fmt.Errorf("herdr: response %q carried neither result nor error", f.ID)
		default:
			res.result = f.Result
		}
		ch <- res
		sc.c.clearErr()
		return
	}

	if f.Event != "" {
		sc.c.deliver(Event{Event: f.Event, Data: f.Data})
		return
	}

	logf("herdr: skipping frame without id or event")
}

func (sc *clientConn) addPending(id string, ch chan callResult) bool {
	sc.pmu.Lock()
	defer sc.pmu.Unlock()
	if sc.dead.Load() {
		return false
	}
	sc.pending[id] = ch
	return true
}

func (sc *clientConn) removePending(id string) {
	sc.pmu.Lock()
	delete(sc.pending, id)
	sc.pmu.Unlock()
}

func (sc *clientConn) takePending(id string) chan callResult {
	sc.pmu.Lock()
	defer sc.pmu.Unlock()
	ch := sc.pending[id]
	if ch != nil {
		delete(sc.pending, id)
	}
	return ch
}

func (sc *clientConn) drainPending() map[string]chan callResult {
	sc.pmu.Lock()
	defer sc.pmu.Unlock()
	pending := sc.pending
	sc.pending = make(map[string]chan callResult)
	return pending
}

// fail marks the connection dead, fails every pending call, and reports the
// failure to the client.
func (sc *clientConn) fail(err error) {
	if !sc.dead.CompareAndSwap(false, true) {
		return
	}
	sc.lostOnce.Do(func() { close(sc.lost) })
	_ = sc.conn.Close()

	pending := sc.drainPending()
	delivered := err
	switch {
	case errors.Is(err, ErrClosed):
		delivered = ErrClosed
	case sc.c.isClosed():
		delivered = ErrClosed
	case err == nil:
		delivered = fmt.Errorf("herdr: connection closed")
	default:
		delivered = fmt.Errorf("herdr: connection lost: %w", err)
	}
	for _, ch := range pending {
		select {
		case ch <- callResult{err: delivered}:
		default:
		}
	}
	sc.c.connFailed(sc, err)
}

// quietClose abandons a connection without treating its failure as a loss of
// the client's event stream. It is used when a connection is deliberately
// abandoned, for example during subscription setup or replacement.
func (sc *clientConn) quietClose() {
	sc.quiet.Store(true)
	_ = sc.conn.Close()
}

func (c *Client) connFailed(sc *clientConn, err error) {
	if sc.quiet.Load() {
		c.dropConn(sc)
		return
	}
	if c.isClosed() {
		c.dropConn(sc)
		return
	}

	if sc.kind == kindSub {
		// A lost subscription connection is recoverable: the subscription
		// supervisor notices sc.lost, redials, and re-sends the desired set.
		// Events and Done stay open, and no pending call is treated as fatal.
		c.dropConn(sc)
		return
	}

	base := err
	if base == nil {
		base = errors.New("connection closed")
	}
	if !errors.Is(base, ErrClosed) && !errors.Is(base, io.EOF) {
		base = fmt.Errorf("herdr: connection lost: %w", base)
	} else if errors.Is(base, io.EOF) {
		base = fmt.Errorf("herdr: connection closed by peer: %w", base)
	}

	c.dropConn(sc)
	if !sc.answered.Load() {
		// The connection failed before answering its request. A peer close
		// after a response is the server's normal single-use behavior.
		c.setErr(base)
	}
}

// doCall writes one request and waits for its response. hard, when non-zero,
// overrides Config.CallTimeout while still obeying an earlier context
// deadline.
func (sc *clientConn) doCall(ctx context.Context, method string, params, out any, hard time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := sc.c.deadline(ctx, hard)
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return fmt.Errorf("herdr: %s: %w", method, context.DeadlineExceeded)
	}

	payload := []byte("{}")
	if params != nil {
		var err error
		payload, err = json.Marshal(params)
		if err != nil {
			return fmt.Errorf("herdr: encode %s params: %w", method, err)
		}
	}
	id := sc.c.nextRequestID()
	line, err := json.Marshal(wireRequest{ID: id, Method: method, Params: payload})
	if err != nil {
		return fmt.Errorf("herdr: encode %s request: %w", method, err)
	}
	line = append(line, '\n')

	ch := make(chan callResult, 1)
	if !sc.addPending(id, ch) {
		return ErrClosed
	}
	defer sc.removePending(id)

	sc.wmu.Lock()
	if sc.dead.Load() {
		sc.wmu.Unlock()
		return ErrClosed
	}
	if deadline.IsZero() {
		_ = sc.conn.SetWriteDeadline(time.Time{})
	} else {
		_ = sc.conn.SetWriteDeadline(deadline)
	}
	_, werr := sc.conn.Write(line)
	sc.wmu.Unlock()
	if werr != nil {
		sc.fail(werr)
		return fmt.Errorf("herdr: write %s: %w", method, werr)
	}

	var timer *time.Timer
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		timer = time.NewTimer(time.Until(deadline))
		timeout = timer.C
		defer timer.Stop()
	}

	for {
		select {
		case res := <-ch:
			return decodeCallResult(method, out, res)
		case <-ctx.Done():
			// Prefer a response that raced with cancellation.
			select {
			case res := <-ch:
				return decodeCallResult(method, out, res)
			default:
				return ctx.Err()
			}
		case <-timeout:
			select {
			case res := <-ch:
				return decodeCallResult(method, out, res)
			default:
				return fmt.Errorf("herdr: %s: %w", method, context.DeadlineExceeded)
			}
		case <-sc.c.done:
			select {
			case res := <-ch:
				return decodeCallResult(method, out, res)
			default:
				return ErrClosed
			}
		}
	}
}

func decodeCallResult(method string, out any, res callResult) error {
	if res.err != nil {
		return res.err
	}
	if out != nil && len(res.result) > 0 {
		if err := json.Unmarshal(res.result, out); err != nil {
			return fmt.Errorf("herdr: decode %s response: %w", method, err)
		}
	}
	return nil
}
