package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// PermissionHandler answers an agent's session/request_permission request.
type PermissionHandler func(ctx context.Context, params RequestPermissionParams) (RequestPermissionOutcome, error)

// UpdateHandler receives streaming session/update notifications.
type UpdateHandler func(params SessionUpdateParams)

// Client manages one newline-delimited JSON-RPC 2.0 ACP session over a
// reader/writer pair (typically an agent subprocess's stdout/stdin).
type Client struct {
	r    io.Reader
	w    io.WriteCloser
	cmd  *exec.Cmd
	wmu  sync.Mutex
	mu   sync.Mutex
	next atomic.Int64

	pending map[string]chan RPCMessage
	closed  bool
	done    chan struct{}
	readErr error

	onUpdate     UpdateHandler
	onPermission PermissionHandler
	eventLog     *EventLog
}

// Options configures a Client.
type Options struct {
	OnUpdate     UpdateHandler
	OnPermission PermissionHandler
	EventLog     *EventLog
}

// NewClient wraps r and w and starts the background dispatch loop.
func NewClient(r io.Reader, w io.WriteCloser, opts Options) *Client {
	c := &Client{
		r:            r,
		w:            w,
		pending:      make(map[string]chan RPCMessage),
		done:         make(chan struct{}),
		onUpdate:     opts.OnUpdate,
		onPermission: opts.OnPermission,
		eventLog:     opts.EventLog,
	}
	go c.readLoop()
	return c
}

// StartCommand launches an ACP agent binary over stdio and returns a Client.
func StartCommand(ctx context.Context, cwd, binary string, args []string, env []string, opts Options) (*Client, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = cwd
	if len(env) > 0 {
		cmd.Env = env
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("acp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp: stdout pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("acp: start %s: %w", binary, err)
	}
	c := NewClient(stdout, stdin, opts)
	c.cmd = cmd
	return c, nil
}

// Done closes when the read loop terminates.
func (c *Client) Done() <-chan struct{} { return c.done }

// Initialize performs the ACP protocol handshake.
func (c *Client) Initialize(ctx context.Context, params InitializeParams) (InitializeResult, error) {
	if params.ProtocolVersion == 0 {
		params.ProtocolVersion = ProtocolVersion
	}
	if params.ClientInfo == nil {
		params.ClientInfo = &Implementation{Name: "platform"}
	}
	var res InitializeResult
	if err := c.Call(ctx, MethodInitialize, params, &res); err != nil {
		return InitializeResult{}, err
	}
	return res, nil
}

// NewSession creates a new ACP session.
func (c *Client) NewSession(ctx context.Context, params SessionNewParams) (SessionNewResult, error) {
	if params.MCPServers == nil {
		params.MCPServers = []MCPServer{}
	}
	var res SessionNewResult
	if err := c.Call(ctx, MethodSessionNew, params, &res); err != nil {
		return SessionNewResult{}, err
	}
	return res, nil
}

// LoadSession resumes an existing ACP session.
func (c *Client) LoadSession(ctx context.Context, params SessionLoadParams) error {
	if params.MCPServers == nil {
		params.MCPServers = []MCPServer{}
	}
	return c.Call(ctx, MethodSessionLoad, params, nil)
}

// Prompt sends a user prompt turn and records it in EventLog when attached.
func (c *Client) Prompt(ctx context.Context, params PromptParams) (PromptResult, error) {
	if c.eventLog != nil {
		for _, block := range params.Prompt {
			if block.Type == "text" && block.Text != "" {
				_ = c.eventLog.Append(LogEntry{
					Time:      time.Now().UTC(),
					Type:      "user",
					SessionID: params.SessionID,
					Text:      block.Text,
				})
			}
		}
	}
	var res PromptResult
	if err := c.Call(ctx, MethodSessionPrompt, params, &res); err != nil {
		return PromptResult{}, err
	}
	if c.eventLog != nil && res.Usage != nil {
		_ = c.eventLog.Append(LogEntry{
			Time:      time.Now().UTC(),
			Type:      "usage",
			SessionID: params.SessionID,
			Usage:     res.Usage,
		})
	}
	return res, nil
}

// Cancel sends a session/cancel notification for an active turn.
func (c *Client) Cancel(sessionID string) error {
	return c.Notify(MethodSessionCancel, SessionCancelParams{SessionID: sessionID})
}

// Call sends a JSON-RPC 2.0 request and waits for its response.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	idNum := c.next.Add(1)
	idKey := fmt.Sprintf("%d", idNum)
	idRaw, _ := json.Marshal(idNum)
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("acp: marshal %s params: %w", method, err)
		}
		rawParams = b
	}
	ch := make(chan RPCMessage, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return errors.New("acp: client closed")
	}
	c.pending[idKey] = ch
	c.mu.Unlock()

	msg := RPCMessage{
		JSONRPC: "2.0",
		ID:      idRaw,
		Method:  method,
		Params:  rawParams,
	}
	if err := c.send(msg); err != nil {
		c.mu.Lock()
		delete(c.pending, idKey)
		c.mu.Unlock()
		return err
	}

	select {
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, idKey)
		c.mu.Unlock()
		return ctx.Err()
	case <-c.done:
		c.mu.Lock()
		err := c.readErr
		c.mu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return fmt.Errorf("acp: %s: %w", method, err)
	case resp := <-ch:
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("acp: decode %s result: %w", method, err)
			}
		}
		return nil
	}
}

// Notify sends a JSON-RPC 2.0 notification (no id, no response expected).
func (c *Client) Notify(method string, params any) error {
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("acp: marshal %s params: %w", method, err)
		}
		rawParams = b
	}
	return c.send(RPCMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
}

// Close closes the writer and waits for any subprocess started by StartCommand.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	err := c.w.Close()
	if c.cmd != nil {
		_ = c.cmd.Wait()
	}
	<-c.done
	return err
}

func (c *Client) send(msg RPCMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(data)
	return err
}

func (c *Client) readLoop() {
	defer func() {
		c.mu.Lock()
		c.closed = true
		for k, ch := range c.pending {
			close(ch)
			delete(c.pending, k)
		}
		c.mu.Unlock()
		close(c.done)
	}()

	scanner := bufio.NewScanner(c.r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg RPCMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		// Response to a client request.
		if msg.Method == "" && len(msg.ID) > 0 {
			key := normalizeID(msg.ID)
			c.mu.Lock()
			ch := c.pending[key]
			delete(c.pending, key)
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
			continue
		}
		// Server notification.
		if msg.Method == MethodSessionUpdate && len(msg.ID) == 0 {
			var p SessionUpdateParams
			if err := json.Unmarshal(msg.Params, &p); err != nil {
				continue
			}
			if c.eventLog != nil {
				u := p.Update
				_ = c.eventLog.Append(LogEntry{
					Time:      time.Now().UTC(),
					Type:      "update",
					SessionID: p.SessionID,
					Update:    &u,
					Usage:     u.Usage,
					Model:     u.Model,
				})
			}
			if c.onUpdate != nil {
				c.onUpdate(p)
			}
			continue
		}
		// Server-initiated permission request.
		if msg.Method == MethodRequestPermission && len(msg.ID) > 0 {
			go c.handlePermission(msg.ID, msg.Params)
			continue
		}
		// Unknown server request: reply method-not-found so the agent doesn't hang.
		if len(msg.ID) > 0 {
			_ = c.send(RPCMessage{
				JSONRPC: "2.0",
				ID:      msg.ID,
				Error:   &RPCError{Code: ErrCodeMethodNotFound, Message: "method not supported: " + msg.Method},
			})
		}
	}
	if err := scanner.Err(); err != nil {
		c.mu.Lock()
		c.readErr = err
		c.mu.Unlock()
	}
}

func (c *Client) handlePermission(id json.RawMessage, rawParams json.RawMessage) {
	var p RequestPermissionParams
	if err := json.Unmarshal(rawParams, &p); err != nil {
		_ = c.send(RPCMessage{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()},
		})
		return
	}
	if c.eventLog != nil {
		pp := p
		_ = c.eventLog.Append(LogEntry{
			Time:       time.Now().UTC(),
			Type:       "permission_request",
			SessionID:  p.SessionID,
			Permission: &pp,
		})
	}
	outcome := RequestPermissionOutcome{Outcome: OutcomeCancelled}
	if c.onPermission != nil {
		res, err := c.onPermission(context.Background(), p)
		if err != nil {
			_ = c.send(RPCMessage{
				JSONRPC: "2.0",
				ID:      id,
				Error:   &RPCError{Code: ErrCodeInternal, Message: err.Error()},
			})
			return
		}
		outcome = res
	}
	if c.eventLog != nil {
		po := outcome
		_ = c.eventLog.Append(LogEntry{
			Time:              time.Now().UTC(),
			Type:              "permission_response",
			SessionID:         p.SessionID,
			Permission:        &p,
			PermissionOutcome: &po,
		})
	}
	raw, _ := json.Marshal(RequestPermissionResult{Outcome: outcome})
	_ = c.send(RPCMessage{
		JSONRPC: "2.0",
		ID:      id,
		Result:  raw,
	})
}

func normalizeID(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return string(raw)
}

// EventLog appends newline-delimited JSON LogEntry records for tailing by
// transcript.acpAdapter.
type EventLog struct {
	mu   sync.Mutex
	path string
	f    *os.File
}

// OpenEventLog opens or creates an append-only ACP event log at path.
func OpenEventLog(path string) (*EventLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &EventLog{path: path, f: f}, nil
}

// Path returns the log file path.
func (l *EventLog) Path() string { return l.path }

// Append writes one JSONL record to the log.
func (l *EventLog) Append(entry LogEntry) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return errors.New("acp: event log closed")
	}
	_, err = l.f.Write(data)
	return err
}

// Close closes the underlying file.
func (l *EventLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
