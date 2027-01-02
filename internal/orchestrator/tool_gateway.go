package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/mcp"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
)

// A sandboxed agent never talks to an MCP server. It talks to Delta Agent, at
// /api/tasks/{id}/mcp/{connection} on its run's gateway, with its run token;
// the server here holds the connection's token, checks each call against the
// project's settings (tool_rules.go), asks a person where they say so
// (tool_questions.go), and calls the MCP server itself. A run on a runner goes
// the same way: its gateway there passes the API on, so the token stays here.
//
// Each run has a link of its own with each MCP server, made at its first use
// and closed when the run ends or the link is idle. A server that is a program
// runs in a sandbox of its own (tool_program.go).

const (
	// toolConnectTimeout bounds opening a link and its first list; a program
	// may be downloaded first.
	toolConnectTimeout = 3 * time.Minute
	// toolHelloTimeout bounds what the answer to an agent's first request
	// waits for the server behind it.
	toolHelloTimeout = 10 * time.Second
	// toolCallTimeout bounds one call, the time a person takes apart.
	toolCallTimeout = 5 * time.Minute
	// toolListAge is how old a list may be when a call is checked against it.
	toolListAge = time.Minute
	// maxToolCalls bounds the calls of a run at once, maxToolLinks the links of
	// all runs.
	maxToolCalls = 8
	maxToolLinks = 64
	// toolIdle closes a link that nobody used for so long, and toolSweepEvery
	// is how often that is looked at.
	toolIdle       = 30 * time.Minute
	toolSweepEvery = 15 * time.Second
	// maxToolNotes bounds what one run's tools put on its timeline.
	maxToolNotes = 100
)

var (
	msgToolsSignIn = i18n.Define("server.status.toolsSignIn",
		"{connection} is not available: it signs in through the browser, which a sandboxed task cannot do.",
		"Status line in a task's conversation. {connection} is the name of a connection to an MCP server.")
	msgToolsFailed = i18n.Define("server.status.toolsFailed",
		"{connection} is not available: {reason}.",
		"Status line in a task's conversation. {connection} is the name of a connection to an MCP server; {reason} is in English.")
	msgToolsStopped = i18n.Define("server.status.toolsStopped",
		"{connection} stopped working: {reason}. Delta Agent starts it again when the agent calls it.",
		"Status line in a task's conversation. {connection} is the name of a connection to an MCP server that is a program; {reason} is in English.")
)

// toolGateways is what the calls of sandboxed runs need in memory.
type toolGateways struct {
	mu     sync.Mutex
	closed bool
	// links are the open links, by run and connection.
	links map[linkKey]*toolLink
	// busy counts the calls of each run that are going on.
	busy map[string]int
	// programs counts the programs that run (tool_program.go).
	programs int
	// scopes are the scopes of those in bubblewrap (tool_limit.go), and holds
	// keep one that fails again and again from starting each time.
	scopes map[string]bool
	holds  map[linkKey]*toolHold
	// noted are what the timeline and the conversation of a run say already.
	noted map[string]map[string]bool
	// waits are the calls that a person is asked about (tool_questions.go).
	waits map[string]*callWait
	// sweeping is set while the links are looked after, and stop ends that.
	sweeping bool
	stop     chan struct{}
	wg       sync.WaitGroup
}

type linkKey struct{ run, connection string }

// toolLink is a connection with one MCP server.
type toolLink struct {
	projectID string
	conn      model.Connection
	mask      *secretMasker

	// ready is closed once client or err is set.
	ready  chan struct{}
	client *mcp.Client
	err    error
	// program is the server when it is one and started.
	program *toolProgram

	// turn is held while the list is read anew; it lets a caller give up.
	turn chan struct{}
	// mu guards the rest.
	mu      sync.Mutex
	tools   []mcp.Tool
	forms   map[string]string
	dropped int
	listed  time.Time
	used    time.Time
}

func newToolLink(projectID string, c model.Connection) *toolLink {
	return &toolLink{projectID: projectID, conn: c, mask: newSecretMasker(connectionMasked(c)),
		ready: make(chan struct{}), turn: make(chan struct{}, 1), used: time.Now()}
}

func (l *toolLink) close() {
	select {
	case <-l.ready:
		if l.client != nil {
			_ = l.client.Close()
		}
	default:
	}
}

// openLink connects with an MCP server. owner tells the sandboxes of programs
// apart.
func (o *Orchestrator) openLink(ctx context.Context, projectID string, c model.Connection, owner string) (*toolLink, error) {
	l := newToolLink(projectID, c)
	l.client, l.program, l.err = o.connectTools(ctx, projectID, c, owner)
	close(l.ready)
	return l, l.err
}

// ended closes the link after err, and is why its program ended when that is
// known, err otherwise.
func (l *toolLink) ended(err error) error {
	l.close()
	if l.program != nil && l.program.oom != nil {
		return l.program.oom
	}
	return err
}

// connectTools also returns the program of a server that is one, once it
// started, whether or not it answered.
func (o *Orchestrator) connectTools(ctx context.Context, projectID string, c model.Connection, owner string) (*mcp.Client, *toolProgram, error) {
	remote := mcp.Remote{URL: c.URL, Headers: c.Headers, Transport: OutboundTransport{Offline: o.Offline, Base: o.toolTransport}}
	switch c.Transport {
	case model.TransportHTTP:
		client, err := mcp.Connect(ctx, remote)
		return client, nil, err
	case model.TransportSSE:
		client, err := mcp.ConnectSSE(ctx, remote)
		return client, nil, err
	case model.TransportStdio:
		program, err := o.startToolProgram(ctx, projectID, c, owner)
		if err != nil {
			return nil, nil, err
		}
		client, err := mcp.Program(ctx, program.pipes)
		if err != nil {
			_ = program.pipes.Stop()
			if why := strings.TrimSpace(program.said()); program.oom != nil {
				err = program.oom
			} else if why != "" {
				err = fmt.Errorf("%w: %s", err, why)
			}
			return nil, program, err
		}
		return client, program, nil
	}
	return nil, nil, fmt.Errorf("the transport %q is not known", c.Transport)
}

// listTools reads the server's tools into the link, and into what the project
// knows about them. Its words are masked first, so the form of a tool does not
// hang on a token.
func (o *Orchestrator) listTools(ctx context.Context, l *toolLink) error {
	raw, dropped, err := l.client.Tools(ctx)
	if err != nil {
		return err
	}
	tools := make([]mcp.Tool, 0, len(raw))
	forms := make(map[string]string, len(raw))
	rows := make([]model.ConnectionTool, 0, len(raw))
	for _, t := range raw {
		if l.mask.Mask(t.Name) != t.Name {
			dropped++
			continue
		}
		t.Title, t.Description = l.mask.Mask(t.Title), l.mask.Mask(t.Description)
		schema, ok := l.masked(t.InputSchema)
		notes, ok2 := l.masked(t.Annotations)
		if !ok || !ok2 {
			dropped++
			continue
		}
		t.InputSchema, t.Annotations = schema, notes
		row := seenTool(t)
		tools, rows = append(tools, t), append(rows, row)
		forms[t.Name] = row.Seen
	}
	if err := o.st.SeeConnectionTools(ctx, l.projectID, l.conn.ID, rows); err != nil {
		return fmt.Errorf("store the tools: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tools, l.forms, l.dropped, l.listed = tools, forms, dropped, time.Now()
	return nil
}

// masked is what a server sent without the connection's own values. false
// means that one is left where it cannot be taken out, such as in a key.
func (l *toolLink) masked(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return raw, true
	}
	out := l.mask.MaskJSON(string(raw))
	if l.mask.HasValues() && l.mask.r.Replace(out) != out {
		return nil, false
	}
	return json.RawMessage(out), true
}

// current are the link's tools, read again when they are older than age or the
// server said that they changed.
func (o *Orchestrator) currentTools(ctx context.Context, l *toolLink, age time.Duration) ([]mcp.Tool, map[string]string, error) {
	select {
	case l.turn <- struct{}{}:
		defer func() { <-l.turn }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	l.mu.Lock()
	old := l.listed.IsZero() || time.Since(l.listed) > age
	l.mu.Unlock()
	if l.client.Changed() || old {
		if err := o.listTools(ctx, l); err != nil {
			return nil, nil, err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.tools, l.forms, nil
}

// link is the run's link with a connection, opened when there is none. It is
// opened apart from the request, which may end before a program is there.
func (o *Orchestrator) link(ctx context.Context, runID, projectID string, c model.Connection) (*toolLink, error) {
	g, key := &o.tools, linkKey{runID, c.ID}
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil, errors.New("Delta Agent is stopping")
	}
	l := g.links[key]
	if l != nil && !sameConnection(l.conn, c) {
		// It was changed since: the old token is not used any more.
		delete(g.links, key)
		go l.close()
		l = nil
	}
	if l == nil {
		if len(g.links) >= maxToolLinks {
			g.mu.Unlock()
			return nil, errors.New("too many connections are in use on this server; try again later")
		}
		if err := g.heldLocked(key, c, time.Now()); err != nil {
			g.mu.Unlock()
			return nil, err
		}
		l = newToolLink(projectID, c)
		if g.links == nil {
			g.links = map[linkKey]*toolLink{}
		}
		g.links[key] = l
		g.wg.Add(1)
		go func(l *toolLink) {
			defer g.wg.Done()
			cctx, cancel := context.WithTimeout(o.schedCtx, toolConnectTimeout)
			defer cancel()
			l.client, l.program, l.err = o.connectTools(cctx, projectID, c, runID)
			g.mu.Lock()
			gone := g.links[key] != l
			if l.err != nil && !gone {
				delete(g.links, key)
				if l.program != nil && l.program.boxed {
					l.err = stoppedFor(l.err, o.failedProgramLocked(key, l, time.Now()))
				}
			}
			close(l.ready)
			g.mu.Unlock()
			if gone {
				l.close()
			}
		}(l)
		o.sweepToolsLocked()
	}
	g.mu.Unlock()
	l.mu.Lock()
	l.used = time.Now()
	l.mu.Unlock()
	select {
	case <-l.ready:
		return l, l.err
	case <-ctx.Done():
		return nil, fmt.Errorf("the MCP server of %s is not ready yet", c.Name)
	}
}

// dropLink forgets a link that broke with err: the next request opens another.
// It returns why it broke.
func (o *Orchestrator) dropLink(runID string, l *toolLink, err error) error {
	key, boxed := linkKey{runID, l.conn.ID}, l.program != nil && l.program.boxed
	if boxed {
		// How it ended is known before another one may start.
		err = l.ended(err)
	}
	g := &o.tools
	g.mu.Lock()
	wait := time.Duration(0)
	if g.links[key] == l {
		delete(g.links, key)
		var oom *toolOOM
		if boxed && (errors.As(err, &oom) || errors.Is(err, mcp.ErrClosed)) {
			wait = o.failedProgramLocked(key, l, time.Now())
		}
	} else if h := g.holds[key]; h != nil {
		wait = max(0, time.Until(h.until)).Round(time.Second)
	}
	g.mu.Unlock()
	l.close()
	return stoppedFor(err, wait)
}

// stoppedFor adds to the error of a program that the kernel ended when it can
// start again.
func stoppedFor(err error, wait time.Duration) error {
	var oom *toolOOM
	if !errors.As(err, &oom) {
		return err
	}
	return &toolStopped{toolOOM: oom, wait: wait}
}

func sameConnection(a, b model.Connection) bool {
	return a.Transport == b.Transport && a.URL == b.URL && a.Command == b.Command && slices.Equal(a.Args, b.Args) &&
		maps.Equal(a.Env, b.Env) && maps.Equal(a.Headers, b.Headers)
}

// sweepToolsLocked looks after the links for as long as there are any. The
// caller holds o.tools.mu.
func (o *Orchestrator) sweepToolsLocked() {
	g := &o.tools
	if g.sweeping {
		return
	}
	g.sweeping = true
	if g.stop == nil {
		g.stop = make(chan struct{})
	}
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		tick := time.NewTicker(toolSweepEvery)
		defer tick.Stop()
		for {
			select {
			case <-g.stop:
				return
			case <-tick.C:
			}
			if !o.sweepTools(o.schedCtx) {
				return
			}
		}
	}()
}

// sweepTools closes the links of ended runs and idle ones, forgets their holds,
// and reports whether any is left.
func (o *Orchestrator) sweepTools(ctx context.Context) bool {
	g := &o.tools
	g.mu.Lock()
	links := maps.Clone(g.links)
	keys := slices.AppendSeq(slices.Collect(maps.Keys(links)), maps.Keys(g.holds))
	g.mu.Unlock()
	over := map[string]bool{}
	for _, key := range keys {
		if _, known := over[key.run]; known {
			continue
		}
		run, err := o.st.GetRun(ctx, key.run)
		over[key.run] = err == nil && run != nil && run.EndedAt != nil
	}
	var closing []*toolLink
	g.mu.Lock()
	for key, l := range links {
		l.mu.Lock()
		idle := time.Since(l.used) > toolIdle && g.busy[key.run] == 0
		l.mu.Unlock()
		if g.links[key] == l && (over[key.run] || idle) {
			delete(g.links, key)
			closing = append(closing, l)
		}
	}
	for run, ended := range over {
		if ended {
			delete(g.noted, run)
		}
	}
	for key, h := range g.holds {
		if over[key.run] || time.Since(h.until) > toolHoldForget && g.links[key] == nil {
			delete(g.holds, key)
		}
	}
	left := len(g.links)+len(g.holds) > 0
	if !left {
		g.sweeping = false
	}
	g.mu.Unlock()
	for _, l := range closing {
		l.close()
	}
	return left
}

// closeTools ends every link, and the programs behind them.
func (o *Orchestrator) closeTools() {
	g := &o.tools
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	links := g.links
	g.links = nil
	if g.stop != nil {
		close(g.stop)
	}
	g.mu.Unlock()
	var wg sync.WaitGroup
	for _, l := range links {
		wg.Go(l.close)
	}
	wg.Wait()
	g.wg.Wait()
}

// --- answering an agent ----------------------------------------------------------

// toolBackend answers the agent of one run about one connection
// (mcp.Backend).
type toolBackend struct {
	o    *Orchestrator
	task model.Task
	run  model.Run
	conn model.Connection
}

// TaskTools is what the agent of a task reaches as the MCP server of a
// connection. Only the task's own agent gets it, in a live run whose sandbox
// holds the tools to the project's settings.
func (o *Orchestrator) TaskTools(ctx context.Context, c Caller, taskID, connectionID string) (name string, b mcp.Backend, err error) {
	if !c.Agent || c.TaskID == "" || c.TaskID != taskID {
		return "", nil, conflict("only the task's own agent calls the tools of its connections here")
	}
	task, run, err := o.sandboxedRun(ctx, taskID)
	if err != nil {
		return "", nil, err
	}
	conn, err := o.projectConnection(ctx, task.ProjectID, connectionID)
	if err != nil {
		return "", nil, err
	}
	if conn.Kind != model.ConnectionMCP {
		return "", nil, fmt.Errorf("%w: %s is no MCP server", ErrInvalid, conn.Name)
	}
	if why := o.connectionUnavailable(ctx, *task, *conn); why != "" {
		return "", nil, conflict("%s: %s", conn.Name, why)
	}
	return conn.Name, &toolBackend{o: o, task: *task, run: *run, conn: *conn}, nil
}

// sandboxedRun is a task's live run, when its sandbox holds the tools of
// connections to their settings.
func (o *Orchestrator) sandboxedRun(ctx context.Context, taskID string) (*model.Task, *model.Run, error) {
	task, err := o.taskForSecrets(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case run == nil || run.EndedAt != nil:
		return nil, nil, fmt.Errorf("%w: the run of task %s has ended", ErrTaskNotLive, taskID)
	case run.Sandbox == nil || run.Sandbox.Tools.Now == model.SandboxAgent:
		return nil, nil, conflict("this run does not use its connections through Delta Agent")
	case task.IsQuestion():
		return nil, nil, conflict("a question about the code gets no connections")
	}
	return task, run, nil
}

// connectionUnavailable says why a run of task cannot have a connection, "" when
// it can.
func (o *Orchestrator) connectionUnavailable(ctx context.Context, task model.Task, c model.Connection) string {
	switch {
	case c.Locked:
		return "the secrets key is locked until the operator token opens it, or an admin signs in with their password or a passkey that opens it"
	case c.Unreadable:
		return "its stored values cannot be opened with this instance's key; re-enter them"
	case !o.moduleOn(ctx, task.ProjectID, modules.Connections):
		return "connections are switched off for this project"
	}
	return o.sandboxUnavailable(ctx, task.ProjectID, c)
}

func (b *toolBackend) link(ctx context.Context) (*toolLink, error) {
	l, err := b.o.link(ctx, b.run.ID, b.task.ProjectID, b.conn)
	if err != nil {
		b.failed(ctx, err)
	}
	return l, err
}

// failed says once, in the task's conversation, that a connection does not work.
func (b *toolBackend) failed(ctx context.Context, err error) {
	// That the kernel stopped its program is said apart from what failed
	// before.
	what, msg := "failed", msgToolsFailed
	var oom *toolOOM
	if errors.As(err, &oom) {
		what, msg, err = "stopped", msgToolsStopped, oom
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || !b.o.noteOnce(b.run.ID, what+"\x00"+b.conn.ID) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	why := b.o.toolProblem(b.conn, err)
	b.o.timeline(ctx, b.task.ID, b.run.ID, "connection.unavailable", map[string]any{
		"connection": b.conn.ID, "name": b.conn.Name, "reason": why,
	})
	if errors.Is(err, mcp.ErrSignIn) {
		b.o.appendRunStatus(ctx, b.task.ID, b.run.ID, msgToolsSignIn, i18n.Args{"connection": b.conn.Name})
		return
	}
	b.o.appendRunStatus(ctx, b.task.ID, b.run.ID, msg, i18n.Args{"connection": b.conn.Name, "reason": why})
}

// toolProblem is an error of an MCP server's as people and agents read it:
// one line, without the connection's values.
func (o *Orchestrator) toolProblem(c model.Connection, err error) string {
	if errors.Is(err, mcp.ErrSignIn) {
		return "the MCP server asks for a sign-in that this connection does not hold; one through the browser is not available in a sandbox"
	}
	return strings.TrimSuffix(plainLine(newSecretMasker(connectionMasked(c)).Mask(err.Error()), 300), ".")
}

// noteOnce reports whether a run has not said what yet, within a bound.
func (o *Orchestrator) noteOnce(runID, what string) bool {
	g := &o.tools
	g.mu.Lock()
	defer g.mu.Unlock()
	said := g.noted[runID]
	if said[what] || len(said) >= maxToolNotes {
		return false
	}
	if said == nil {
		said = map[string]bool{}
		if g.noted == nil {
			g.noted = map[string]map[string]bool{}
		}
		g.noted[runID] = said
	}
	said[what] = true
	return true
}

// Instructions are the server's own, when it is there in time.
func (b *toolBackend) Instructions(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, toolHelloTimeout)
	defer cancel()
	l, err := b.o.link(ctx, b.run.ID, b.task.ProjectID, b.conn)
	if err != nil {
		return ""
	}
	return l.mask.Mask(l.client.Instructions)
}

// rule is the recipe's word for the tools, read for each request: a run keeps
// its recipe, and one that cannot be read allows nothing.
func (b *toolBackend) rule() string { return b.run.Sandbox.Tools.Now }

// settings are the project's, by tool.
func (b *toolBackend) settings(ctx context.Context) (map[string]*model.ConnectionTool, error) {
	rows, err := b.o.st.ConnectionTools(ctx, b.task.ProjectID, b.conn.ID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*model.ConnectionTool, len(rows))
	for i := range rows {
		out[rows[i].Tool] = &rows[i]
	}
	return out, nil
}

// Tools are those that the run may call, or ask for.
func (b *toolBackend) Tools(ctx context.Context) ([]mcp.Tool, error) {
	l, err := b.link(ctx)
	if err != nil {
		return nil, errors.New(b.o.toolProblem(b.conn, err))
	}
	tools, forms, err := b.o.currentTools(ctx, l, toolListAge)
	if err != nil {
		err = b.broke(ctx, l, err)
		return nil, errors.New(b.o.toolProblem(b.conn, err))
	}
	settings, err := b.settings(ctx)
	if err != nil {
		b.o.log.Warn("tools: read the settings", "task", b.task.ID, "connection", b.conn.ID, "err", err)
		return nil, errors.New("Delta Agent could not read the settings of these tools, so none is available")
	}
	out := make([]mcp.Tool, 0, len(tools))
	for _, t := range tools {
		if verdictFor(b.rule(), settings[t.Name], forms[t.Name]) != verdictRefuse {
			out = append(out, t)
		}
	}
	return out, nil
}

// broke forgets a link that no longer works, and returns why it does not.
func (b *toolBackend) broke(ctx context.Context, l *toolLink, err error) error {
	var rpc *mcp.RPCError
	if ctx.Err() != nil || errors.As(err, &rpc) {
		return err
	}
	err = b.o.dropLink(b.run.ID, l, err)
	b.failed(ctx, err)
	return err
}

// Call checks one call, asks a person about it where the settings say so, and
// makes it. What goes wrong is a result, which the model reads.
func (b *toolBackend) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	g := &b.o.tools
	g.mu.Lock()
	if g.busy[b.run.ID] >= maxToolCalls {
		g.mu.Unlock()
		return mcp.ErrorResult(fmt.Sprintf("This task already has %d tool calls going on. Wait for one to finish.", maxToolCalls)), nil
	}
	if g.busy == nil {
		g.busy = map[string]int{}
	}
	g.busy[b.run.ID]++
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.busy[b.run.ID]--; g.busy[b.run.ID] <= 0 {
			delete(g.busy, b.run.ID)
		}
	}()
	l, err := b.link(ctx)
	if err != nil {
		return mcp.ErrorResult(b.o.toolProblem(b.conn, err)), nil
	}
	// A yes leads to a second look: the server may have changed the tool while
	// the person looked at it.
	asked, age := false, toolListAge
	for {
		tools, forms, err := b.o.currentTools(ctx, l, age)
		if err != nil {
			err = b.broke(ctx, l, err)
			return mcp.ErrorResult(b.o.toolProblem(b.conn, err)), nil
		}
		i := slices.IndexFunc(tools, func(t mcp.Tool) bool { return t.Name == tool })
		if i < 0 {
			return mcp.ErrorResult(fmt.Sprintf("%s has no tool %s.", b.conn.Name, tool)), nil
		}
		verdict, err := b.verdict(ctx, tool, forms[tool])
		if err != nil {
			b.o.log.Warn("tools: read the settings", "task", b.task.ID, "connection", b.conn.ID, "err", err)
			return mcp.ErrorResult("Delta Agent could not read the setting of this tool, so the call is refused."), nil
		}
		if verdict == verdictAllow {
			break
		}
		if verdict == verdictRefuse || asked {
			b.note(ctx, tool, "refused")
			return mcp.ErrorResult(b.refusal(tool)), nil
		}
		if why := b.ask(ctx, tools[i], forms[tool], args); why != "" {
			return mcp.ErrorResult(why), nil
		}
		asked, age = true, 0
	}
	b.note(ctx, tool, "called")
	cctx, cancel := context.WithTimeout(ctx, toolCallTimeout)
	defer cancel()
	raw, err := l.client.Call(cctx, tool, args)
	l.mu.Lock()
	l.used = time.Now()
	l.mu.Unlock()
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return mcp.ErrorResult(fmt.Sprintf("%s did not answer within %s.", b.conn.Name, toolCallTimeout)), nil
		}
		err = b.broke(ctx, l, err)
		return mcp.ErrorResult(b.o.toolProblem(b.conn, err)), nil
	}
	out, ok := l.masked(raw)
	if !ok {
		return mcp.ErrorResult("The result holds a credential of the connection, so Delta Agent keeps it back."), nil
	}
	return out, nil
}

// verdict is verdictFor with what a person allowed or refused for this task.
func (b *toolBackend) verdict(ctx context.Context, tool, form string) (toolVerdict, error) {
	settings, err := b.settings(ctx)
	if err != nil {
		return verdictRefuse, err
	}
	v := verdictFor(b.rule(), settings[tool], form)
	if v != verdictAsk {
		return v, nil
	}
	asked, err := b.o.st.ListTaskSandboxQuestions(ctx, b.task.ID)
	if err != nil {
		return verdictRefuse, err
	}
	return answeredFor(asked, b.run.ID, model.SandboxQuestionTool, b.conn.ID, tool, form), nil
}

func (b *toolBackend) refusal(tool string) string {
	switch b.rule() {
	case model.SandboxReading:
		return fmt.Sprintf("This task runs in Read only, and nobody marked the tool %s as one that only reads. Go on without it.", tool)
	case model.SandboxAllowed:
		return fmt.Sprintf("This task runs without asking anybody, and the project does not allow the tool %s. "+
			"Go on without it and say in your reply what you need it for.", tool)
	}
	return fmt.Sprintf("The tool %s is not allowed here. Go on without it.", tool)
}

// note puts the first use of each tool, and the first refusal, on the run's
// timeline.
func (b *toolBackend) note(ctx context.Context, tool, outcome string) {
	if !b.o.noteOnce(b.run.ID, outcome+"\x00"+b.conn.ID+"\x00"+tool) {
		return
	}
	b.o.timeline(context.WithoutCancel(ctx), b.task.ID, b.run.ID, "connection.tool", map[string]any{
		"connection": b.conn.ID, "name": b.conn.Name, "tool": tool, "outcome": outcome,
	})
}
