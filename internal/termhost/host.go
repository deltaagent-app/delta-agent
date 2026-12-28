package termhost

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/buildid"
	"deltaagent.app/delta-agent/internal/herdr"
)

// Protocol is the herdr protocol version the host speaks.
const Protocol = 22

const (
	defaultRows       = 40
	defaultCols       = 120
	defaultScrollback = 5000
	maxFrameSize      = 8 << 20
	tickInterval      = 100 * time.Millisecond
	writeTimeout      = 10 * time.Second
	// stallWindow is how long agent.prompt with a wait gives the agent to
	// show a turn (working) or a dialog (blocked) after its Enter.
	stallWindow = 5 * time.Second
)

// A pane's size, set at start or by pane.set_size, lies within these bounds.
// The lower ones leave room for the input boxes and dialogs the status rules
// read; the upper ones keep a pane's two screens small (about 16 MB at most)
// and within the kernel's 16-bit window size. [runtime] host_rows and
// host_cols are validated against the same numbers.
const (
	MinRows = 10
	MinCols = 40
	MaxRows = 500
	MaxCols = 1000
)

// Options configures a Host.
type Options struct {
	// Socket is the unix socket path Run listens on.
	Socket string
	// Rows and Cols size every pane. They default to 40 by 120.
	Rows, Cols int
	// Scrollback is how many rows a pane keeps above its screen.
	Scrollback int
	// Version is reported by ping.
	Version string
	// Build identifies the binary the host runs. Ping reports it, so the
	// server can tell a host that still runs older code. Its Started
	// defaults to the moment New runs.
	Build buildid.Info
	// Shell overrides $SHELL for new panes.
	Shell string
	// Env is the environment new panes start from. It defaults to the
	// host's own environment.
	Env    []string
	Logger *slog.Logger
}

func (o Options) withDefaults() Options {
	if o.Rows <= 0 {
		o.Rows = defaultRows
	}
	if o.Cols <= 0 {
		o.Cols = defaultCols
	}
	if o.Scrollback <= 0 {
		o.Scrollback = defaultScrollback
	}
	if o.Version == "" {
		o.Version = "dev"
	}
	if o.Build.Started.IsZero() {
		o.Build.Started = time.Now().UTC().Truncate(time.Second)
	}
	if o.Env == nil {
		o.Env = os.Environ()
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return o
}

// Host serves the herdr socket protocol for panes it runs itself.
type Host struct {
	opts Options
	log  *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	workspaces []*workspace
	panes      map[string]*pane
	names      map[string]*pane
	nextWS     int
	subs       map[*subscriber]struct{}
	closed     bool
	// creating counts workspace.create calls between their first check
	// and adding the workspace; host.retire waits for none.
	creating int
	// retiring is set by a successful host.retire: no workspace is created
	// from then on, and retired is closed once the answer is written.
	retiring   bool
	retired    chan struct{}
	retireOnce sync.Once
}

type workspace struct {
	id     string
	label  string
	number int
	pane   *pane
}

// New returns a host with no panes. Call Serve to accept connections and
// Close to end every pane.
func New(opts Options) *Host {
	opts = opts.withDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	h := &Host{
		opts:    opts,
		log:     opts.Logger,
		ctx:     ctx,
		cancel:  cancel,
		panes:   make(map[string]*pane),
		names:   make(map[string]*pane),
		subs:    make(map[*subscriber]struct{}),
		retired: make(chan struct{}),
	}
	go h.tickLoop()
	return h
}

// Serve accepts connections until ln is closed.
func (h *Host) Serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) || h.ctx.Err() != nil {
				return nil
			}
			return err
		}
		go h.handleConn(conn)
	}
}

// Close hangs up every pane. Agents running in them get SIGHUP and, after a
// grace period, SIGKILL.
func (h *Host) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	panes := make([]*pane, 0, len(h.panes))
	for _, p := range h.panes {
		panes = append(panes, p)
	}
	subs := make([]*subscriber, 0, len(h.subs))
	for s := range h.subs {
		subs = append(subs, s)
	}
	h.mu.Unlock()
	h.cancel()
	for _, p := range panes {
		p.close()
	}
	for _, s := range subs {
		_ = s.conn.Close()
	}
}

func (h *Host) tickLoop() {
	t := time.NewTicker(tickInterval)
	defer t.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case now := <-t.C:
			h.mu.Lock()
			panes := make([]*pane, 0, len(h.panes))
			for _, p := range h.panes {
				panes = append(panes, p)
			}
			h.mu.Unlock()
			for _, p := range panes {
				p.tick(now)
			}
		}
	}
}

// ---- wire ----

type request struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *apiError) Error() string { return e.Code + ": " + e.Message }

func errorf(code, format string, args ...any) *apiError {
	return &apiError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// handleConn answers one request and closes the connection, as herdr does.
// events.subscribe instead keeps the connection for notifications, and
// pane.attach for an interactive client (see attach).
func (h *Host) handleConn(conn net.Conn) {
	br := bufio.NewReaderSize(conn, 64*1024)
	line, err := readFrame(br)
	if err != nil {
		_ = conn.Close()
		return
	}
	var req request
	if err := json.Unmarshal(line, &req); err != nil || req.Method == "" {
		writeFrame(conn, map[string]any{"id": req.ID, "error": errorf("invalid_request", "malformed request")})
		_ = conn.Close()
		return
	}
	switch req.Method {
	case "events.subscribe":
		h.subscribe(conn, br, req)
		return
	case "pane.attach":
		h.attach(conn, br, req)
		return
	}
	defer conn.Close()
	// A client that gives up on a long wait closes its end; stop waiting.
	ctx, cancel := context.WithCancel(h.ctx)
	defer cancel()
	go func() {
		_, _ = br.ReadByte()
		cancel()
	}()
	result, err := h.dispatch(ctx, req.Method, req.Params)
	frame := map[string]any{"id": req.ID}
	if err != nil {
		var ae *apiError
		if !errors.As(err, &ae) {
			ae = &apiError{Code: "internal_error", Message: err.Error()}
		}
		frame["error"] = ae
	} else {
		frame["result"] = result
	}
	writeFrame(conn, frame)
	if req.Method == methodRetire && err == nil {
		// Only now, with the answer sent, may Run stop serving.
		h.retireOnce.Do(func() { close(h.retired) })
	}
}

func readFrame(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > maxFrameSize {
			return nil, fmt.Errorf("frame too large")
		}
		if err == nil {
			return buf, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if len(strings.TrimSpace(string(buf))) > 0 && errors.Is(err, io.EOF) {
				return buf, nil
			}
			return nil, err
		}
	}
}

func writeFrame(conn net.Conn, frame any) {
	b, err := json.Marshal(frame)
	if err != nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, _ = conn.Write(append(b, '\n'))
}

func (h *Host) dispatch(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "ping":
		return map[string]any{
			"type": "pong", "version": h.opts.Version, "protocol": Protocol,
			"capabilities": map[string]any{
				"host": "platform", "rows": h.opts.Rows, "cols": h.opts.Cols,
				buildid.CapabilityKey: h.opts.Build,
			},
		}, nil
	case methodRetire:
		return h.retire()
	case "session.snapshot":
		return map[string]any{"type": "session_snapshot", "snapshot": h.snapshot()}, nil
	case "workspace.create":
		return h.workspaceCreate(params)
	case "workspace.close":
		return h.workspaceClose(params)
	case "workspace.list":
		return map[string]any{"type": "workspace_list", "workspaces": h.snapshot().Workspaces}, nil
	case "workspace.rename":
		return h.workspaceRename(params)
	case "pane.process_info":
		return h.paneProcessInfo(params)
	case "pane.send_input":
		return h.paneSendInput(params)
	case "pane.send_text":
		return h.paneSendText(params)
	case "pane.read":
		return h.paneRead(params)
	case "pane.set_size":
		return h.paneSetSize(params)
	case "agent.start":
		return h.agentStart(ctx, params)
	case "agent.list":
		return map[string]any{"type": "agent_list", "agents": h.agents()}, nil
	case "agent.get":
		return h.agentGet(params)
	case "agent.read":
		return h.agentRead(params)
	case "agent.send_keys":
		return h.agentSendKeys(params)
	case "agent.prompt":
		return h.agentPrompt(ctx, params)
	case "agent.wait":
		return h.agentWait(ctx, params)
	case "notification.show":
		return h.notificationShow(params)
	}
	return nil, errorf("unknown_method", "unknown method %s", method)
}

func decode(params json.RawMessage, v any) error {
	if len(params) == 0 {
		return nil
	}
	if err := json.Unmarshal(params, v); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	return nil
}

// ---- workspaces and panes ----

func (h *Host) snapshot() herdr.Snapshot {
	// Copy the workspaces themselves, not their pointers: workspace.rename
	// changes a label under h.mu.
	h.mu.Lock()
	wss := make([]workspace, len(h.workspaces))
	for i, ws := range h.workspaces {
		wss[i] = *ws
	}
	h.mu.Unlock()
	snap := herdr.Snapshot{
		Agents: []herdr.Agent{}, Panes: []herdr.Pane{}, Workspaces: []herdr.Workspace{}, Tabs: []herdr.Tab{},
		Protocol: Protocol, Version: h.opts.Version,
	}
	for _, ws := range wss {
		p := ws.pane
		p.mu.Lock()
		pi := p.paneInfoLocked()
		var ai *agentInfo
		if p.agent != nil {
			info := p.agentInfoLocked()
			ai = &info
		}
		p.mu.Unlock()
		snap.Workspaces = append(snap.Workspaces, herdr.Workspace{
			WorkspaceID: ws.id, Label: ws.label, Number: ws.number, PaneCount: 1, TabCount: 1,
			ActiveTabID: p.tabID, AgentStatus: pi.AgentStatus,
		})
		snap.Tabs = append(snap.Tabs, herdr.Tab{
			TabID: p.tabID, WorkspaceID: ws.id, Label: "1", Number: 1, PaneCount: 1, AgentStatus: pi.AgentStatus,
		})
		snap.Panes = append(snap.Panes, pi)
		if ai != nil {
			snap.Agents = append(snap.Agents, ai.Agent)
		}
	}
	return snap
}

func (h *Host) workspaceCreate(params json.RawMessage) (any, error) {
	var p herdr.WorkspaceCreateParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	cwd := p.Cwd
	if cwd == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errorf("invalid_params", "cwd is required")
		}
		cwd = home
	}
	if !filepath.IsAbs(cwd) {
		return nil, errorf("invalid_params", "cwd %q must be absolute", cwd)
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return nil, errorf("invalid_params", "cwd %q is not a directory", cwd)
	}
	h.mu.Lock()
	if h.closed || h.retiring {
		h.mu.Unlock()
		return nil, errorf("shutting_down", "host is shutting down")
	}
	h.nextWS++
	n := h.nextWS
	h.creating++
	h.mu.Unlock()
	id := "w" + strconv.Itoa(n)
	label := p.Label
	if label == "" {
		label = strconv.Itoa(n)
	}
	pn, err := h.startPane(id+":p1", id, cwd, p.Env)
	if err != nil {
		h.mu.Lock()
		h.creating--
		h.mu.Unlock()
		return nil, errorf("pane_start_failed", "%v", err)
	}
	ws := &workspace{id: id, label: label, number: n, pane: pn}
	h.mu.Lock()
	h.creating--
	if h.closed {
		h.mu.Unlock()
		pn.close()
		return nil, errorf("shutting_down", "host is shutting down")
	}
	h.workspaces = append(h.workspaces, ws)
	h.panes[pn.id] = pn
	h.mu.Unlock()
	h.log.Info("workspace created", "workspace", id, "label", label, "cwd", cwd, "shell", pn.shell, "pid", pn.shellPID)
	pn.mu.Lock()
	pi := pn.paneInfoLocked()
	pn.mu.Unlock()
	return map[string]any{
		"type": "workspace_created",
		"workspace": herdr.Workspace{
			WorkspaceID: id, Label: label, Number: n, PaneCount: 1, TabCount: 1,
			ActiveTabID: pn.tabID, AgentStatus: statusUnknown,
		},
		"tab":       herdr.Tab{TabID: pn.tabID, WorkspaceID: id, Label: "1", Number: 1, PaneCount: 1, AgentStatus: statusUnknown},
		"root_pane": pi,
	}, nil
}

func (h *Host) workspaceClose(params json.RawMessage) (any, error) {
	var p struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	var ws *workspace
	for i, w := range h.workspaces {
		if w.id == p.WorkspaceID {
			ws = w
			h.workspaces = append(h.workspaces[:i], h.workspaces[i+1:]...)
			delete(h.panes, w.pane.id)
			break
		}
	}
	h.mu.Unlock()
	if ws == nil {
		return nil, errorf("workspace_not_found", "workspace %s not found", p.WorkspaceID)
	}
	ws.pane.close()
	h.log.Info("workspace closed", "workspace", ws.id, "label", ws.label)
	return map[string]any{"type": "ok"}, nil
}

func (h *Host) workspaceRename(params json.RawMessage) (any, error) {
	var p struct {
		WorkspaceID string `json:"workspace_id"`
		Label       string `json:"label"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, w := range h.workspaces {
		if w.id == p.WorkspaceID {
			w.label = p.Label
			return map[string]any{"type": "workspace_info", "workspace": herdr.Workspace{
				WorkspaceID: w.id, Label: w.label, Number: w.number, PaneCount: 1, TabCount: 1, ActiveTabID: w.pane.tabID,
			}}, nil
		}
	}
	return nil, errorf("workspace_not_found", "workspace %s not found", p.WorkspaceID)
}

func (h *Host) pane(id string) (*pane, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.panes[id]
	if !ok {
		return nil, errorf("pane_not_found", "pane %s not found", id)
	}
	return p, nil
}

func (h *Host) paneProcessInfo(params json.RawMessage) (any, error) {
	var p struct {
		PaneID string `json:"pane_id"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.pane(p.PaneID)
	if err != nil {
		return nil, err
	}
	info, err := pn.processInfo()
	if err != nil {
		return nil, errorf("process_info_failed", "%v", err)
	}
	return map[string]any{"type": "pane_process_info", "process_info": info}, nil
}

func (h *Host) paneSendInput(params json.RawMessage) (any, error) {
	var p struct {
		PaneID string   `json:"pane_id"`
		Text   string   `json:"text"`
		Keys   []string `json:"keys"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.pane(p.PaneID)
	if err != nil {
		return nil, err
	}
	if p.Text != "" {
		if err := pn.typeText(p.Text); err != nil {
			return nil, err
		}
		if len(p.Keys) > 0 {
			time.Sleep(keyGap)
		}
	}
	if err := pn.sendKeys(p.Keys); err != nil {
		return nil, err
	}
	return map[string]any{"type": "ok"}, nil
}

func (h *Host) paneSendText(params json.RawMessage) (any, error) {
	var p struct {
		PaneID string `json:"pane_id"`
		Text   string `json:"text"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.pane(p.PaneID)
	if err != nil {
		return nil, err
	}
	if err := pn.typeText(p.Text); err != nil {
		return nil, err
	}
	return map[string]any{"type": "ok"}, nil
}

type readParams struct {
	Target string `json:"target"`
	PaneID string `json:"pane_id"`
	Source string `json:"source"`
	Lines  int    `json:"lines"`
	Format string `json:"format"`
}

func (h *Host) paneRead(params json.RawMessage) (any, error) {
	var p readParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.pane(p.PaneID)
	if err != nil {
		return nil, err
	}
	return readResult(pn, p)
}

// paneSetSize changes a pane's terminal size, so a client that shows the
// pane (an attach, the UI) can match its own. herdr has no such method: its
// pane.resize moves a split. The last caller wins; new panes still start at
// the host's size.
func (h *Host) paneSetSize(params json.RawMessage) (any, error) {
	var p struct {
		PaneID string `json:"pane_id"`
		Rows   int    `json:"rows"`
		Cols   int    `json:"cols"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.Rows < MinRows || p.Rows > MaxRows || p.Cols < MinCols || p.Cols > MaxCols {
		return nil, errorf("invalid_params", "rows must be %d to %d and cols %d to %d, not %d by %d",
			MinRows, MaxRows, MinCols, MaxCols, p.Rows, p.Cols)
	}
	pn, err := h.pane(p.PaneID)
	if err != nil {
		return nil, err
	}
	if err := pn.resize(p.Rows, p.Cols); err != nil {
		return nil, err
	}
	h.log.Debug("pane resized", "pane", pn.id, "rows", p.Rows, "cols", p.Cols)
	return map[string]any{"type": "pane_size", "pane_id": pn.id, "rows": p.Rows, "cols": p.Cols}, nil
}

func readResult(pn *pane, p readParams) (any, error) {
	if p.Lines < 0 {
		return nil, errorf("invalid_params", "lines must not be negative")
	}
	r, err := pn.read(p.Source, p.Lines, p.Format == "ansi")
	if err != nil {
		return nil, err
	}
	return map[string]any{"type": "pane_read", "read": r}, nil
}

// ---- agents ----

// agentNameRE is herdr's rule for live agent names.
var agentNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// resolve finds the pane a target names: a live agent name or a pane id.
func (h *Host) resolve(target string) (*pane, error) {
	if target == "" {
		return nil, errorf("invalid_params", "target is required")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if p, ok := h.names[target]; ok {
		return p, nil
	}
	if p, ok := h.panes[target]; ok {
		return p, nil
	}
	return nil, errorf("agent_not_found", "agent %s not found", target)
}

// resolveAgent is resolve for calls that need an agent in the pane.
func (h *Host) resolveAgent(target string) (*pane, error) {
	p, err := h.resolve(target)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	ok := p.agent != nil
	p.mu.Unlock()
	if !ok {
		return nil, errorf("agent_not_found", "agent %s not found", target)
	}
	return p, nil
}

func (h *Host) forgetAgentName(name string, p *pane) {
	h.mu.Lock()
	if h.names[name] == p {
		delete(h.names, name)
	}
	h.mu.Unlock()
}

func (h *Host) agents() []agentInfo {
	h.mu.Lock()
	wss := append([]*workspace(nil), h.workspaces...)
	h.mu.Unlock()
	out := []agentInfo{}
	for _, ws := range wss {
		p := ws.pane
		p.mu.Lock()
		if p.agent != nil {
			out = append(out, p.agentInfoLocked())
		}
		p.mu.Unlock()
	}
	return out
}

func (h *Host) agentStart(ctx context.Context, params json.RawMessage) (any, error) {
	var p herdr.AgentStartParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if !agentNameRE.MatchString(p.Name) {
		return nil, errorf("invalid_params", "name %q must match [a-z][a-z0-9_-]{0,31}", p.Name)
	}
	if p.Kind == "" || !agentNameRE.MatchString(p.Kind) {
		return nil, errorf("invalid_params", "kind %q is not a valid agent kind", p.Kind)
	}
	// The built-in host types Binary when Delta Agent names the configured
	// binary or its wrapper, and keeps Kind as the agent's identity for
	// status, screens and events. A caller that names only a kind (herdr's
	// protocol) still types the kind.
	binary := p.Binary
	if binary == "" {
		binary = p.Kind
	}
	if strings.TrimSpace(binary) == "" || strings.ContainsAny(binary, "\r\n\x00") {
		return nil, errorf("invalid_params", "binary %q is not a valid command", p.Binary)
	}
	pn, err := h.pane(p.PaneID)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	if other, taken := h.names[p.Name]; taken && other != pn {
		h.mu.Unlock()
		return nil, errorf("agent_name_taken", "agent name %s is in use", p.Name)
	}
	h.mu.Unlock()

	pn.mu.Lock()
	if pn.exited || pn.closing {
		pn.mu.Unlock()
		return nil, errorf("pane_not_found", "pane %s has exited", pn.id)
	}
	if pn.agent != nil {
		pn.mu.Unlock()
		return nil, errorf("agent_pane_busy", "pane %s already runs agent %s", pn.id, pn.agent.name)
	}
	fg, err := pn.foregroundPgrp()
	if err == nil && fg > 0 && fg != pn.shellPID {
		pn.mu.Unlock()
		return nil, errorf("agent_pane_busy", "pane %s is running another program", pn.id)
	}
	argv := append([]string{binary}, p.Args...)
	a := &agent{name: p.Name, kind: p.Kind, binary: binary, started: time.Now(), status: statusUnknown, session: sessionFromArgs(p.Kind, p.Args)}
	pn.agent = a
	pn.notifyLocked()
	shell := filepath.Base(pn.shell)
	pn.mu.Unlock()

	h.mu.Lock()
	h.names[p.Name] = pn
	h.mu.Unlock()

	line := commandLine(shell, argv)
	if err := pn.typeText(line); err != nil {
		pn.mu.Lock()
		pn.dropAgentLocked()
		pn.mu.Unlock()
		return nil, err
	}
	time.Sleep(keyGap)
	if err := pn.write([]byte("\r")); err != nil {
		pn.mu.Lock()
		pn.dropAgentLocked()
		pn.mu.Unlock()
		return nil, err
	}
	h.log.Info("agent started", "pane", pn.id, "agent", p.Name, "kind", p.Kind)

	// Give the shell a moment to hand the terminal to the agent so the
	// answer usually already lists it as running.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		pn.tick(time.Now())
		pn.mu.Lock()
		running := pn.agent == a && a.running
		pn.mu.Unlock()
		if running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	pn.mu.Lock()
	info := pn.agentInfoLocked()
	if pn.agent != a {
		// The agent exited at once (an unknown flag, a missing binary).
		info.Name, info.Agent.Agent, info.LaunchPending = p.Name, p.Kind, false
	}
	pn.mu.Unlock()
	return map[string]any{"type": "agent_started", "agent": info, "argv": argv}, nil
}

func (h *Host) agentGet(params json.RawMessage) (any, error) {
	var p struct {
		Target string `json:"target"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.resolveAgent(p.Target)
	if err != nil {
		return nil, err
	}
	pn.mu.Lock()
	defer pn.mu.Unlock()
	if pn.agent == nil {
		return nil, errorf("agent_not_found", "agent %s not found", p.Target)
	}
	return map[string]any{"type": "agent_info", "agent": pn.agentInfoLocked()}, nil
}

func (h *Host) agentRead(params json.RawMessage) (any, error) {
	var p readParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.resolve(p.Target)
	if err != nil {
		return nil, err
	}
	return readResult(pn, p)
}

func (h *Host) agentSendKeys(params json.RawMessage) (any, error) {
	var p struct {
		Target string   `json:"target"`
		Keys   []string `json:"keys"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.resolve(p.Target)
	if err != nil {
		return nil, err
	}
	if err := pn.sendKeys(p.Keys); err != nil {
		return nil, err
	}
	return map[string]any{"type": "agent_keys_sent"}, nil
}

// agentPrompt types a prompt and presses Enter. With a wait it then holds
// the answer until the agent settles in one of the requested states. A
// prompt that produces neither working nor blocked within stallWindow is
// reported as agent_prompt_stalled: the text may sit unsent in the input.
func (h *Host) agentPrompt(ctx context.Context, params json.RawMessage) (any, error) {
	var p herdr.AgentPromptParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.resolveAgent(p.Target)
	if err != nil {
		return nil, err
	}
	pn.mu.Lock()
	a := pn.agent
	if a == nil {
		pn.mu.Unlock()
		return nil, errorf("agent_not_found", "agent %s not found", p.Target)
	}
	switch {
	case !a.running || a.status == statusUnknown:
		pn.mu.Unlock()
		return nil, errorf("agent_not_ready", "agent %s is not an active named agent", a.name)
	case a.status == statusBlocked:
		pn.mu.Unlock()
		return nil, errorf("agent_blocked", "agent %s is waiting on a dialog", a.name)
	case !a.uiSeen:
		// Busy setting up behind an answered startup dialog: typing now
		// would land in a screen that is about to be redrawn.
		pn.mu.Unlock()
		return nil, errorf("agent_not_ready", "agent %s has not drawn its input yet", a.name)
	}
	before := a.activity
	pn.mu.Unlock()

	if err := pn.submit(p.Text); err != nil {
		return nil, err
	}
	if p.Wait == nil {
		return map[string]any{"type": "agent_prompted"}, nil
	}

	// The turn must show up.
	stall := time.Now().Add(stallWindow)
	for {
		pn.mu.Lock()
		cur := pn.agent
		if cur != a {
			pn.mu.Unlock()
			return nil, errorf("agent_not_found", "agent %s exited", a.name)
		}
		started := a.activity != before || a.status == statusWorking || a.status == statusBlocked
		status := a.status
		ch := pn.statusCh
		pn.mu.Unlock()
		if started {
			break
		}
		remaining := time.Until(stall)
		if remaining <= 0 {
			return nil, errorf("agent_prompt_stalled",
				"agent prompt produced no observed working or blocked state within %d ms; current status is %s",
				stallWindow.Milliseconds(), status)
		}
		if err := waitOn(ctx, ch, remaining); err != nil {
			return nil, err
		}
	}
	info, err := h.waitStatus(ctx, pn, a, p.Wait.Until, p.Wait.TimeoutMS)
	if err != nil {
		return nil, err
	}
	// A startup redraw or dialog can bounce the status through working and
	// back to idle while the prompt's Enter was swallowed. The text still in
	// the input box is proof the turn never started: report it as stalled so
	// the orchestrator's recovery presses Enter again. A turn that did start
	// echoes the prompt above the input box and leaves the composer empty.
	if info.AgentStatus == statusIdle && pn.promptStalled(a, p.Text) {
		return nil, errorf("agent_prompt_stalled",
			"agent %s still shows the prompt in its input after Enter; current status is %s", a.name, info.AgentStatus)
	}
	return map[string]any{"type": "agent_prompted", "agent": info}, nil
}

func (h *Host) agentWait(ctx context.Context, params json.RawMessage) (any, error) {
	var p herdr.AgentWaitParams
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	pn, err := h.resolveAgent(p.Target)
	if err != nil {
		return nil, err
	}
	pn.mu.Lock()
	a := pn.agent
	pn.mu.Unlock()
	if a == nil {
		return nil, errorf("agent_not_found", "agent %s not found", p.Target)
	}
	if _, err := h.waitStatus(ctx, pn, a, p.Until, p.TimeoutMS); err != nil {
		return nil, err
	}
	pn.mu.Lock()
	ev := pn.statusEventLocked(a)
	pn.mu.Unlock()
	data, _ := json.Marshal(ev)
	return map[string]any{"type": "wait_matched", "event": herdr.Event{Event: "pane.agent_status_changed", Data: data}}, nil
}

// waitStatus blocks until agent a reads one of until (idle, done and
// blocked by default). "done" is read as idle: the host never tells the two
// apart.
func (h *Host) waitStatus(ctx context.Context, pn *pane, a *agent, until []string, timeoutMS int) (agentInfo, error) {
	want := map[string]bool{}
	if len(until) == 0 {
		until = []string{statusIdle, "done", statusBlocked}
	}
	for _, u := range until {
		if u == "done" {
			u = statusIdle
		}
		want[u] = true
	}
	var deadline time.Time
	if timeoutMS > 0 {
		deadline = time.Now().Add(time.Duration(timeoutMS) * time.Millisecond)
	}
	for {
		pn.mu.Lock()
		if pn.agent != a {
			pn.mu.Unlock()
			return agentInfo{}, errorf("agent_not_found", "agent %s exited", a.name)
		}
		if want[a.status] {
			info := pn.agentInfoLocked()
			pn.mu.Unlock()
			return info, nil
		}
		status := a.status
		ch := pn.statusCh
		pn.mu.Unlock()
		wait := time.Hour
		if !deadline.IsZero() {
			wait = time.Until(deadline)
			if wait <= 0 {
				return agentInfo{}, errorf("timeout", "wait timed out after %d ms; current status is %s", timeoutMS, status)
			}
		}
		if err := waitOn(ctx, ch, wait); err != nil {
			return agentInfo{}, err
		}
	}
}

// waitOn waits for ch to close, d to pass or ctx to end. Only the last is an
// error.
func waitOn(ctx context.Context, ch <-chan struct{}, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
	case <-ctx.Done():
		return errorf("cancelled", "request cancelled")
	}
	return nil
}

func (h *Host) notificationShow(params json.RawMessage) (any, error) {
	var p struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	if p.Title == "" {
		return nil, errorf("invalid_params", "title is required")
	}
	notifyDesktop(p.Title, p.Body)
	return map[string]any{"type": "notification_shown"}, nil
}

// ---- events ----

type subKey struct{ typ, pane string }

type subscriber struct {
	conn net.Conn
	subs map[subKey]bool
	out  chan []byte
}

// subscribe acknowledges an events.subscribe and keeps the connection for
// the notifications that follow, until the client closes it.
func (h *Host) subscribe(conn net.Conn, br *bufio.Reader, req request) {
	defer conn.Close()
	var p struct {
		Subscriptions []herdr.Subscription `json:"subscriptions"`
	}
	if err := decode(req.Params, &p); err != nil {
		writeFrame(conn, map[string]any{"id": req.ID, "error": err})
		return
	}
	s := &subscriber{conn: conn, subs: map[subKey]bool{}, out: make(chan []byte, 256)}
	for _, sub := range p.Subscriptions {
		if sub.Type == "" {
			writeFrame(conn, map[string]any{"id": req.ID, "error": errorf("invalid_params", "subscription type is required")})
			return
		}
		s.subs[subKey{sub.Type, sub.PaneID}] = true
	}
	writeFrame(conn, map[string]any{"id": req.ID, "result": map[string]any{"type": "subscription_started"}})
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.subs, s)
		h.mu.Unlock()
	}()
	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, br)
		close(gone)
	}()
	for {
		select {
		case b := <-s.out:
			_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
			if _, err := conn.Write(b); err != nil {
				return
			}
		case <-gone:
			return
		case <-h.ctx.Done():
			return
		}
	}
}

// publishStatus notifies the subscribers of a pane's agent status. A
// subscriber that falls behind loses events; herdr clients re-read state
// on their own sweep.
func (h *Host) publishStatus(ev herdr.AgentStatusEvent) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	frame, err := json.Marshal(map[string]any{"event": "pane.agent_status_changed", "data": json.RawMessage(data)})
	if err != nil {
		return
	}
	frame = append(frame, '\n')
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		if s.subs[subKey{"pane.agent_status_changed", ev.PaneID}] || s.subs[subKey{"pane.agent_status_changed", ""}] {
			select {
			case s.out <- frame:
			default:
			}
		}
	}
}

// ---- helpers ----

func (h *Host) shell() string {
	if h.opts.Shell != "" {
		return h.opts.Shell
	}
	if s := envValue(h.opts.Env, "SHELL"); s != "" {
		if _, err := os.Stat(s); err == nil {
			return s
		}
	}
	for _, s := range []string{"/bin/bash", "/bin/sh"} {
		if _, err := os.Stat(s); err == nil {
			return s
		}
	}
	return "/bin/sh"
}

// strippedEnv are variables a pane must not inherit from the process that
// started the host: another terminal's identity, another agent session, or
// the credentials of whichever task happened to start the server. A server
// restarted from inside a Claude session carries that session's identity;
// an agent that inherited it would take itself for that session's child.
var strippedEnv = []string{
	"TMUX", "TMUX_PANE", "STY", "WINDOW", "TERM_PROGRAM", "TERM_PROGRAM_VERSION", "TERM_SESSION_ID",
	"VTE_VERSION", "WT_SESSION", "WT_PROFILE_ID", "COLUMNS", "LINES",
	"CLAUDECODE", "CLAUDE_PID", "CLAUDE_EFFORT", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_SSE_PORT",
	"CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_CHILD_SESSION",
	"CLAUDE_CODE_CHILD_NOTES_DIR", "CLAUDE_CODE_MESSAGING_SOCKET", "CLAUDE_CODE_MESSAGING_TOKEN",
	"CLAUDE_CODE_EXECPATH",
	// The account a server started from a Claude session inherited. Delta Agent
	// passes an added account's directory explicitly, and a default-account
	// run must not land under the inherited one.
	"CLAUDE_CONFIG_DIR",
	// The sign-in Delta Agent holds for one account, inherited by a server
	// restarted from that task's pane. A run gets its own account's in the
	// workspace's variables, and one without must not run on it.
	// Delta Agent's own API key variable goes with the DELTA_AGENT_ prefix.
	"CLAUDE_CODE_OAUTH_TOKEN",
}

var strippedEnvPrefixes = []string{"HERDR_", "KITTY_", "WEZTERM_", "ALACRITTY_", "ITERM_", "DELTA_AGENT_"}

// paneEnv builds a pane's environment: the host's own, minus terminal and
// session identity, plus TERM and the workspace's variables.
func (h *Host) paneEnv(cwd string, extra map[string]string) []string {
	out := make([]string, 0, len(h.opts.Env)+len(extra)+4)
	for _, kv := range h.opts.Env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "TERM" || k == "COLORTERM" || k == "PWD" || k == "OLDPWD" {
			continue
		}
		if _, ok := extra[k]; ok {
			continue
		}
		skip := false
		for _, s := range strippedEnv {
			skip = skip || k == s
		}
		for _, pfx := range strippedEnvPrefixes {
			skip = skip || strings.HasPrefix(k, pfx)
		}
		if skip {
			continue
		}
		if k == "PATH" {
			kv = "PATH=" + withoutTaskScopes(kv[len("PATH="):])
		}
		out = append(out, kv)
	}
	out = append(out, "TERM=xterm-256color", "COLORTERM=truecolor", "PWD="+cwd)
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+extra[k])
	}
	return out
}

// withoutTaskScopes drops Delta Agent task-scope wrapper directories
// (<data dir>/task-scope/<task>/bin) from a PATH. They belong to the task
// whose shell started the host: a later agent that found its wrapper would
// try to start that task's scope again. Each run installs its own wrapper.
func withoutTaskScopes(path string) string {
	dirs := filepath.SplitList(path)
	kept := dirs[:0]
	for _, d := range dirs {
		clean := filepath.Clean(d)
		if filepath.Base(clean) == "bin" && filepath.Base(filepath.Dir(filepath.Dir(clean))) == "task-scope" {
			continue
		}
		kept = append(kept, d)
	}
	return strings.Join(kept, string(os.PathListSeparator))
}

func envValue(env []string, key string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if k, v, ok := strings.Cut(env[i], "="); ok && k == key {
			return v
		}
	}
	return ""
}

func randomID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

// sessionFromArgs reads the native session an agent was told to start or
// resume, which herdr otherwise learns from the agent's own hooks.
func sessionFromArgs(kind string, args []string) *herdr.AgentSession {
	value := ""
	for i := 0; i < len(args); i++ {
		arg := args[i]
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch kind {
		case "claude":
			if (arg == "--session-id" || arg == "--resume" || arg == "-r") && next != "" && !strings.HasPrefix(next, "-") {
				value = next
			} else if v, ok := strings.CutPrefix(arg, "--session-id="); ok {
				value = v
			} else if v, ok := strings.CutPrefix(arg, "--resume="); ok {
				value = v
			}
		case "codex":
			if arg == "resume" && next != "" && !strings.HasPrefix(next, "-") {
				value = next
			}
		case "opencode":
			if (arg == "--session" || arg == "-s") && next != "" && !strings.HasPrefix(next, "-") {
				value = next
			} else if v, ok := strings.CutPrefix(arg, "--session="); ok {
				value = v
			}
		case "agy":
			if (arg == "--conversation" || arg == "--resume" || arg == "-r") && next != "" && !strings.HasPrefix(next, "-") {
				value = next
			} else if v, ok := strings.CutPrefix(arg, "--conversation="); ok {
				value = v
			} else if v, ok := strings.CutPrefix(arg, "--resume="); ok {
				value = v
			}
		default:
			if launch, ok := agentadapter.LookupLaunch(kind); ok {
				if v := agentadapter.SessionIDFromArgs(launch, args); v != "" {
					return &herdr.AgentSession{Source: "platform:" + kind, Agent: kind, Kind: "id", Value: v}
				}
			}
		}
	}
	if value == "" {
		return nil
	}
	return &herdr.AgentSession{Source: "platform:" + kind, Agent: kind, Kind: "id", Value: value}
}
