package agentbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
)

// ErrClosed reports a connection to the bridge that ended.
var ErrClosed = errors.New("the connection to the agent's bridge is closed")

// Client is the server's side of one bridge.
type Client struct {
	conn net.Conn

	writeMu sync.Mutex
	mu      sync.Mutex
	state   State
	next    int64
	waits   map[int64]chan fromBridge
	closed  bool

	changed chan struct{}
	done    chan struct{}
}

// Dial connects to the bridge at path and returns once it has its state.
func Dial(ctx context.Context, path string) (*Client, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	return Connect(ctx, conn)
}

// Connect is Dial over conn, a connection to the bridge's socket that was
// made some other way. It closes conn when it fails.
func Connect(ctx context.Context, conn net.Conn) (*Client, error) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	br := bufio.NewReaderSize(conn, 64<<10)
	first, err := readLine(br)
	if !stop() && err == nil {
		err = ctx.Err()
	}
	if err == nil && first.State == nil {
		err = errors.New("the agent's bridge did not say where it is")
	}
	if err == nil && first.State.Version != Version {
		err = fmt.Errorf("the agent's bridge speaks version %d, this server %d", first.State.Version, Version)
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	c := &Client{
		conn: conn, state: *first.State, waits: map[int64]chan fromBridge{},
		changed: make(chan struct{}, 1), done: make(chan struct{}),
	}
	c.changed <- struct{}{}
	go c.read(br)
	return c, nil
}

func readLine(br *bufio.Reader) (fromBridge, error) {
	var m fromBridge
	line, err := br.ReadBytes('\n')
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(line, &m)
}

func (c *Client) read(br *bufio.Reader) {
	for {
		m, err := readLine(br)
		if err != nil {
			break
		}
		if m.State != nil {
			c.mu.Lock()
			c.state = *m.State
			c.mu.Unlock()
			select {
			case c.changed <- struct{}{}:
			default:
			}
			continue
		}
		c.mu.Lock()
		w := c.waits[m.ID]
		delete(c.waits, m.ID)
		c.mu.Unlock()
		if w != nil {
			w <- m
		}
	}
	c.conn.Close()
	c.mu.Lock()
	c.closed = true
	for id, w := range c.waits {
		delete(c.waits, id)
		close(w)
	}
	c.mu.Unlock()
	close(c.done)
}

// State is the agent's state as last received.
func (c *Client) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Changed gets a value when the state changed since it was last received from.
func (c *Client) Changed() <-chan struct{} { return c.changed }

// Done is closed when the connection ended.
func (c *Client) Done() <-chan struct{} { return c.done }

// Close ends the connection; the bridge and its agent go on.
func (c *Client) Close() { c.conn.Close() }

// Call calls a method of the agent. The state a call led to has been
// received when it returns. An error of the agent is a *RPCError.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return c.do(ctx, Command{Method: method, Params: raw}, result)
}

// Answer answers the open request id with result.
func (c *Client) Answer(ctx context.Context, id json.RawMessage, result any) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return c.do(ctx, Command{Answer: id, Result: raw}, nil)
}

// Refuse answers the open request id with an error.
func (c *Client) Refuse(ctx context.Context, id json.RawMessage, message string) error {
	return c.do(ctx, Command{Answer: id, Error: &RPCError{Code: -32601, Message: message}}, nil)
}

// Keep has the bridge keep v for a server that connects later (State.Kept).
func (c *Client) Keep(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.do(ctx, Command{Keep: raw}, nil)
}

func (c *Client) do(ctx context.Context, cmd Command, result any) error {
	w := make(chan fromBridge, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClosed
	}
	c.next++
	cmd.ID = c.next
	c.waits[cmd.ID] = w
	c.mu.Unlock()
	forget := func() {
		c.mu.Lock()
		delete(c.waits, cmd.ID)
		c.mu.Unlock()
	}
	c.writeMu.Lock()
	if err := ctx.Err(); err != nil {
		c.writeMu.Unlock()
		forget()
		return err
	}
	// A connection through a runner can stall. Half a line would garble the
	// next one, so giving up on a write gives up the connection.
	stop := context.AfterFunc(ctx, c.Close)
	_, err := c.conn.Write(encodeLine(cmd))
	stop()
	c.writeMu.Unlock()
	if err != nil {
		forget()
		return fmt.Errorf("%w: %v", ErrClosed, err)
	}
	select {
	case m, ok := <-w:
		switch {
		case !ok:
			return ErrClosed
		case m.Error != nil:
			return m.Error
		case result != nil:
			return json.Unmarshal(m.Result, result)
		}
		return nil
	case <-ctx.Done():
		forget()
		return ctx.Err()
	}
}
