package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// A run with a model.Run.Transport is driven over structured messages instead
// of its agent's terminal app. A bridge (internal/agentbridge) runs the agent
// in the run's pane and serves a private socket; the session here is the
// server's end of it, and bridgeAgent what differs per agent (codex_session.go,
// claude_session.go, acp_session.go). The pane, and so the agent, outlives this
// server: a new one connects again and reads from the bridge where the agent is.
//
// For a run on a remote runner all of that is on the runner: the pane, the
// bridge and its files. The socket is reached through the runner's connection
// (runnerapi.PathCodexBridge). While that connection is away the session
// keeps what it last knew and waits: only the bridge's own absence, or what it
// left behind, says that the agent ended.
//
// Everything else of a run stays as it is. The router answers AgentGet for
// these runs from the session and refuses what would read or type into the
// terminal, and the session feeds the same status events the runtime sends
// for other runs.

const (
	// bridgeCallTimeout bounds one call of the agent. Starting a thread
	// starts the MCP servers of the run too.
	bridgeCallTimeout = 60 * time.Second
	// bridgeDialPoll is the wait between attempts to connect.
	bridgeDialPoll = 100 * time.Millisecond
	// bridgeAwayPoll is that wait while the run's runner is not connected.
	// The runner's return ends it early.
	bridgeAwayPoll = 2 * time.Second
	// bridgeDialTimeout bounds one attempt: a connection through a runner can
	// stall where a local one fails.
	bridgeDialTimeout = 10 * time.Second
	// bridgeAttachTimeout is how long a server that restarted tries to reach
	// the bridge of a run.
	bridgeAttachTimeout = 5 * time.Second
	// bridgeRunnerTimeout is that time for a run on a runner that connected,
	// and how long its files take to remove.
	bridgeRunnerTimeout = 20 * time.Second
	// bridgeTurnGrace is how long a turn may take to show after a connection
	// that broke while it was being started is back.
	bridgeTurnGrace = 3 * time.Second
	// maxBridgeExit bounds what is read of how an agent ended.
	maxBridgeExit = 64 << 10
)

var (
	errNoScreen  = conflict("this run has no terminal app: its agent runs over structured messages, so there is no screen to read or type into")
	errNoBridged = conflict("the connection to this task's agent is gone")
	// errBridgeRejoin is a runner that is back before its session is.
	errBridgeRejoin = conflict("the connection to this task's agent is being restored; try again in a moment")
	// errNoBridge is a bridge that proved not to be there.
	errNoBridge = errors.New("no bridge serves this run")
	// errBridgeUnreached is a wait for a bridge that ended without an answer.
	// The agent may well go on.
	errBridgeUnreached = errors.New("could not reach the agent")
)

// msgAppServerRunner says why a run does not use the structured route
// although the setting is on.
var msgAppServerRunner = i18n.Define("server.status.appServerRunner",
	"{agent} runs in its terminal app: this runner's version of Delta Agent is too old to drive it over structured messages. Update the runner to change that.",
	"Status line in a task's conversation when a run starts on a remote runner of an older version while the setting agents.codex_app_server or agents.claude_stream_json is on. {agent} is Codex or Claude Code.")

// bridgeAgent is one agent that runs behind a bridge.
type bridgeAgent interface {
	// name is the agent for a person, kind its name in the code.
	name() string
	kind() string
	// spec says how the bridge starts the agent with the arguments of its
	// terminal app. An argument that cannot be carried over fails.
	spec(args []string) (agentbridge.Spec, error)
	// open begins or resumes the conversation on a bridge that just became
	// ready, and fails unless the agent confirms the run's limits.
	open(ctx context.Context, s *bridgeSession, c *agentbridge.Client, l agentLaunch) error
	// ask is a request as a dialog, nil for one no person can answer.
	ask(req agentbridge.Request, pages *askPages) *agentAsk
	// send starts a turn. It returns once the agent has the text.
	send(ctx context.Context, s *bridgeSession, c *agentbridge.Client, text string) error
	// interrupt ends the running turn.
	interrupt(ctx context.Context, c *agentbridge.Client, st agentbridge.State) error
	// limited reports whether a failed turn ran into the plan's limit.
	limited(st agentbridge.State) bool
	// noted takes in what else a changed state tells.
	noted(ctx context.Context, s *bridgeSession, st agentbridge.State)
}

// bridgeAgentOf is the agent of a run of kind with transport.
func (o *Orchestrator) bridgeAgentOf(transport, kind string) bridgeAgent {
	switch transport {
	case model.TransportStreamJSON:
		return claudeBridged{}
	case model.TransportACP:
		return acpBridged{agentKind: kind, label: o.agentLabel(kind)}
	}
	return codexBridged{}
}

// runTransport is the transport of a new run of task (model.Run.Transport).
// An ACP agent has no other: a runner that is too old for it refuses the
// start (refuseRunnerStart, bridgeRoute.start).
func (o *Orchestrator) runTransport(task model.Task, kind string) string {
	transport := o.wantedTransport(kind)
	if transport == model.TransportACP {
		return transport
	}
	if transport == "" || (task.RunnerID != "" && !runnerBridges(o.runnerConn(task.RunnerID), transport)) {
		return ""
	}
	return transport
}

// wantedTransport is the structured route the settings choose for runs of
// kind, "" for the terminal app.
func (o *Orchestrator) wantedTransport(kind string) string {
	if _, custom := o.conf().CustomAgent(kind); custom {
		if o.isACP(kind) {
			return model.TransportACP
		}
		return ""
	}
	switch agents := o.conf().Agents; {
	case kind == transcript.AgentCodex && agents.CodexAppServer:
		return model.TransportAppServer
	case kind == transcript.AgentClaude && agents.ClaudeStreamJSON:
		return model.TransportStreamJSON
	}
	return ""
}

// runnerBridges reports whether a runner can run the bridge of transport.
func runnerBridges(rc *runnerConn, transport string) bool {
	feature := runnerapi.FeatureCodexBridge
	switch transport {
	case model.TransportStreamJSON:
		feature = runnerapi.FeatureClaudeBridge
	case model.TransportACP:
		feature = runnerapi.FeatureACPBridge
	}
	return rc != nil && rc.facts != nil && rc.facts.Executable != "" && rc.hello.Has(feature)
}

// bridgeKept is what the bridge keeps for a server that connects later.
type bridgeKept struct {
	// Policy is what every turn of a Codex run may do.
	Policy codexPolicy `json:"policy"`
	// Mode is the permission mode a Claude run was started in.
	Mode string `json:"mode,omitempty"`
	// ACP is set for a run over ACP, which has no limits to confirm.
	ACP bool `json:"acp,omitempty"`
	// Usage has the plan usage a Claude run reports stored for its account.
	Usage bool `json:"usage,omitempty"`
	// OwnSignIn says that usage is of the machine's own sign-in, not of a
	// token Delta Agent holds.
	OwnSignIn bool      `json:"own_sign_in,omitempty"`
	Pages     *askPages `json:"pages,omitempty"`
}

// opened reports whether the conversation was opened and its limits
// confirmed.
func (k bridgeKept) opened() bool { return k.Policy.Sandbox != nil || k.Mode != "" || k.ACP }

// bridgeFiles are the files of run's bridge on h, the machine it runs on.
func bridgeFiles(h *host, runID string) agentbridge.Files {
	return agentbridge.FilesOf(h.dataDir(), fsSafe(runID))
}

// bridgeLeftovers lists the files of bridges on h. cleanBridges takes the
// list: made before the runs are read, it never holds the files of a run that
// started since.
func bridgeLeftovers(ctx context.Context, h *host) []string {
	entries, err := h.readDir(ctx, filepath.Dir(bridgeFiles(h, "x").Spec))
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.name)
	}
	return names
}

// cleanBridges removes the files in names of runs that ended while this
// server, or its connection to the runner, was away.
func (o *Orchestrator) cleanBridges(ctx context.Context, h *host, names []string, active []model.Run) {
	dir := filepath.Dir(bridgeFiles(h, "x").Spec)
	for _, name := range names {
		id := strings.TrimSuffix(name, filepath.Ext(name))
		if slices.ContainsFunc(active, func(r model.Run) bool { return fsSafe(r.ID) == id }) {
			continue
		}
		if err := h.remove(ctx, filepath.Join(dir, name), false); err != nil {
			o.log.Debug("remove a bridge's file", "file", name, "runner", h.runnerID(), "err", err)
		}
	}
}

// bridgeSession is the live connection to one run's agent.
type bridgeSession struct {
	o           *Orchestrator
	drive       bridgeAgent
	taskID      string
	runID       string
	name        string
	paneID      string
	workspaceID string
	runnerID    string // "" for this machine

	ctx    context.Context // ends with the session
	cancel context.CancelFunc
	// poke has the watch look again.
	poke  chan struct{}
	watch sync.Once

	// answerMu keeps two answers to one request of several questions apart.
	answerMu sync.Mutex

	mu     sync.Mutex
	client *agentbridge.Client
	kept   bridgeKept
	// gone is set once the agent has ended, and says how.
	gone error
	// sending holds back an idle status while a turn is being started: it
	// is the one from before.
	sending int
	// noted is the last ended turn whose error was recorded.
	noted string
	// usage is the plan usage recorded last.
	usage string
	// status and asked are what was last reported to the orchestrator.
	status, asked string
}

func (o *Orchestrator) newBridgeSession(run model.Run) *bridgeSession {
	s := &bridgeSession{
		o: o, drive: o.bridgeAgentOf(run.Transport, run.AgentKind), taskID: run.TaskID, runID: run.ID, name: run.AgentName, paneID: run.PaneID,
		workspaceID: run.WorkspaceID, runnerID: run.RunnerID, poke: make(chan struct{}, 1),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	o.bridgeMu.Lock()
	defer o.bridgeMu.Unlock()
	if o.bridgeSessions == nil {
		o.bridgeSessions = map[string]*bridgeSession{}
	}
	o.bridgeSessions[s.paneID] = s
	o.bridgeSessions[s.name] = s
	return s
}

// bridgeSession is the session whose pane or agent name target is, or nil.
func (o *Orchestrator) bridgeSession(target string) *bridgeSession {
	if target == "" {
		return nil
	}
	o.bridgeMu.Lock()
	defer o.bridgeMu.Unlock()
	return o.bridgeSessions[target]
}

// dropBridgeSessions ends the sessions match picks and removes their files.
// The agents are not touched: closing their pane ends them.
func (o *Orchestrator) dropBridgeSessions(match func(*bridgeSession) bool) {
	for _, s := range o.letGoBridgeSessions(match) {
		s.removeFiles()
	}
}

// letGoBridgeSessions ends the sessions match picks and leaves their bridges
// and files for a later one.
func (o *Orchestrator) letGoBridgeSessions(match func(*bridgeSession) bool) []*bridgeSession {
	o.bridgeMu.Lock()
	var dropped []*bridgeSession
	for key, s := range o.bridgeSessions {
		if match(s) {
			delete(o.bridgeSessions, key)
			if !slices.Contains(dropped, s) {
				dropped = append(dropped, s)
			}
		}
	}
	o.bridgeMu.Unlock()
	for _, s := range dropped {
		s.close()
	}
	return dropped
}

// removeFiles removes what the bridge needed. On a runner that goes on in the
// background; one that is away is cleaned when it connects.
func (s *bridgeSession) removeFiles() {
	h, err := s.o.hostFor(s.runnerID)
	if err != nil {
		return
	}
	remove := func() {
		ctx, cancel := context.WithTimeout(context.Background(), bridgeRunnerTimeout)
		defer cancel()
		for _, path := range bridgeFiles(h, s.runID).All() {
			if err := h.remove(ctx, path, false); err != nil {
				s.o.log.Debug("remove a bridge's file", "run", s.runID, "runner", s.runnerID, "err", err)
				return
			}
		}
	}
	if h.remote() {
		go remove()
		return
	}
	remove()
}

// closeBridgeSessions lets go of every agent at shutdown. They go on, and the
// next server finds them by their files.
func (o *Orchestrator) closeBridgeSessions() {
	o.bridgeMu.Lock()
	sessions := o.bridgeSessions
	o.bridgeSessions = nil
	o.bridgeMu.Unlock()
	for _, s := range sessions {
		s.close()
	}
}

func (s *bridgeSession) close() {
	s.cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != nil {
		s.client.Close()
	}
}

// dial connects to the bridge once. A bridge that is not there is errNoBridge;
// any other error, such as a runner that is away, says nothing about it.
func (s *bridgeSession) dial(ctx context.Context) (*agentbridge.Client, error) {
	ctx, cancel := context.WithTimeout(ctx, bridgeDialTimeout)
	defer cancel()
	if s.runnerID == "" {
		c, err := agentbridge.Dial(ctx, bridgeFiles(s.o.localHost(), s.runID).Socket)
		if agentbridge.Missing(err) {
			err = errNoBridge
		}
		return c, err
	}
	rc, err := s.o.runnerFor(s.runnerID)
	if err != nil {
		return nil, err
	}
	conn, err := rc.peer.Stream(ctx, runnerapi.CodexBridgePath(fsSafe(s.runID)))
	if err != nil {
		var refused *tunnel.StreamError
		if errors.As(err, &refused) && refused.Status == http.StatusGone {
			err = errNoBridge
		}
		return nil, err
	}
	return agentbridge.Connect(ctx, conn)
}

// exit reads how the agent ended, from what its bridge left: fs.ErrNotExist
// when it left nothing.
func (s *bridgeSession) exit(ctx context.Context) (string, error) {
	h, err := s.o.hostFor(s.runnerID)
	if err != nil {
		return "", err
	}
	how, err := h.readFile(ctx, bridgeFiles(h, s.runID).Exit, maxBridgeExit)
	return string(how), err
}

// connect dials the bridge until it answers ready, ctx ends or the agent
// turns out to have ended. starting allows for a bridge that is not there yet.
// It waits for as long as the run's runner is away.
func (s *bridgeSession) connect(ctx context.Context, starting bool) error {
	for {
		c, err := s.dial(ctx)
		if err == nil {
			if err = awaitBridgeReady(ctx, c); err == nil {
				s.mu.Lock()
				defer s.mu.Unlock()
				if s.ctx.Err() != nil {
					c.Close()
					return s.ctx.Err()
				}
				s.client = c
				// The bridge may have taken what this end never heard back of.
				var kept bridgeKept
				if json.Unmarshal(c.State().Kept, &kept) == nil && kept.opened() {
					s.kept = kept
				}
				return nil
			}
			c.Close()
		}
		how, xerr := s.exit(ctx)
		if xerr == nil {
			return s.ended(how)
		}
		if errors.Is(err, errNoBridge) && !starting && (s.runnerID == "" || errors.Is(xerr, fs.ErrNotExist)) {
			return s.ended("its bridge is gone")
		}
		wait := bridgeDialPoll
		if s.runnerID != "" && s.o.runnerConn(s.runnerID) == nil {
			wait = bridgeAwayPoll
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("%w: %w", errBridgeUnreached, err)
		case <-s.poke:
			t.Stop()
		case <-t.C:
		}
	}
}

func awaitBridgeReady(ctx context.Context, c *agentbridge.Client) error {
	for {
		switch st := c.State(); {
		case st.Exited:
			return errors.New(st.Exit)
		case st.Ready:
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.Done():
			if st := c.State(); st.Exited {
				return errors.New(st.Exit)
			}
			return agentbridge.ErrClosed
		case <-c.Changed():
		}
	}
}

// ended records that the agent is gone, and how. Its last words can hold
// anything, so secrets are masked in them here, once.
func (s *bridgeSession) ended(how string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	how = s.o.maskerForTask(ctx, s.taskID).Mask(how)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone == nil {
		s.gone = errors.New(strings.TrimSpace(how))
	}
	return s.gone
}

// state is where the agent is, or an error once it has ended.
func (s *bridgeSession) state() (agentbridge.State, error) {
	s.mu.Lock()
	c, gone := s.client, s.gone
	s.mu.Unlock()
	if gone != nil {
		return agentbridge.State{}, gone
	}
	if c == nil {
		return agentbridge.State{}, nil
	}
	st := c.State()
	if st.Exited {
		return st, s.ended(st.Exit)
	}
	return st, nil
}

// last is the connection made last, which may have ended since.
func (s *bridgeSession) last() (*agentbridge.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone != nil {
		return nil, s.gone
	}
	if s.client == nil {
		return nil, errNoBridged
	}
	return s.client, nil
}

// conn is the connection for something that has to reach the agent now.
func (s *bridgeSession) conn() (*agentbridge.Client, error) {
	c, err := s.last()
	if err != nil {
		return nil, err
	}
	if err := s.away(); err != nil {
		return nil, err
	}
	return c, nil
}

// away is nil unless the run is on a runner whose bridge cannot be reached
// now, and then says why. Its agent goes on meanwhile.
func (s *bridgeSession) away() error {
	if s.runnerID == "" {
		return nil
	}
	s.mu.Lock()
	c := s.client
	s.mu.Unlock()
	if c == nil {
		return nil // it still starts
	}
	select {
	case <-c.Done():
	default:
		return nil
	}
	if s.o.runnerConn(s.runnerID) == nil {
		return s.o.runnerOfflineError(s.runnerID)
	}
	return errBridgeRejoin
}

// bridgeLost turns a connection that broke under a call into an error for the
// person who made it: whether the agent got it is not known.
func bridgeLost(err error) error {
	if errors.Is(err, agentbridge.ErrClosed) {
		return fmt.Errorf("%w: the connection to the agent broke; see where the task is before you try again", ErrUnavailable)
	}
	return err
}

// asks is the oldest request a person has to answer, nil for none.
func (s *bridgeSession) asks(st agentbridge.State) *agentAsk {
	s.mu.Lock()
	pages := s.kept.Pages
	s.mu.Unlock()
	for _, req := range st.Requests {
		if ask := s.drive.ask(req, pages); ask != nil {
			return ask
		}
	}
	return nil
}

func bridgeStatus(st agentbridge.State, ask *agentAsk) string {
	switch {
	case st.Thread == "":
		return "unknown"
	case ask != nil:
		return "blocked"
	case st.Turn != "" || st.Active:
		return "working"
	}
	return "idle"
}

// agent is the run's agent as the runtime would report it.
func (s *bridgeSession) agent() (*herdr.Agent, error) {
	st, err := s.state()
	if err != nil {
		return nil, &herdr.APIError{Code: "agent_not_found", Message: err.Error()}
	}
	if err := s.away(); err != nil {
		return nil, err
	}
	a := &herdr.Agent{
		Agent: s.drive.kind(), AgentStatus: bridgeStatus(st, s.asks(st)),
		PaneID: s.paneID, WorkspaceID: s.workspaceID,
	}
	if st.Thread != "" {
		a.Session = &herdr.AgentSession{Source: "bridge", Agent: s.drive.kind(), Kind: "id", Value: st.Thread}
	}
	return a, nil
}

// found is the agent as a start or a reconcile finds it. They take its status
// from here, so the watch reports only what changes after.
func (s *bridgeSession) found() (*herdr.Agent, error) {
	st, err := s.state()
	if err != nil {
		return nil, err
	}
	ask := s.asks(st)
	s.mu.Lock()
	if s.status, s.asked = bridgeStatus(st, ask), ""; ask != nil {
		s.asked = ask.dialog.ID
	}
	s.mu.Unlock()
	return s.agent()
}

// startWatch follows the agent from now on. The run is registered by then.
func (s *bridgeSession) startWatch() {
	s.watch.Do(func() { go s.follow() })
}

// follow reports what the agent does until the session or the agent ends. An
// agent that ended by itself is the sweep's to fail, at once.
func (s *bridgeSession) follow() {
	for {
		c, err := s.last()
		if err != nil {
			break
		}
		select {
		case <-s.ctx.Done():
			return
		case <-c.Changed():
			s.observe(c)
		case <-s.poke:
			s.observe(c)
		case <-c.Done():
			if _, err := s.state(); err != nil {
				break
			}
			// The connection broke, not the agent, unless its bridge is gone.
			if s.away() != nil {
				s.o.log.Info("agent bridge: connection lost, the agent goes on", "task", s.taskID, "run", s.runID, "runner", s.runnerID)
			}
			if err := s.connect(s.ctx, false); err != nil && s.ctx.Err() == nil {
				_ = s.ended("the connection was lost")
			}
		}
	}
	if s.ctx.Err() == nil {
		_, err := s.state()
		s.o.log.Warn("agent bridge: the agent ended", "task", s.taskID, "run", s.runID, "err", err)
		s.o.kickSweep()
	}
}

// observe reports what changed: the agent's status, a new question, and a
// turn that failed.
func (s *bridgeSession) observe(c *agentbridge.Client) {
	ctx, cancel := context.WithTimeout(s.ctx, bridgeCallTimeout)
	defer cancel()
	st, err := s.state()
	if err != nil {
		return
	}
	for _, req := range st.Requests {
		if s.drive.ask(req, nil) == nil {
			// Left open it would hold the turn for ever.
			s.o.log.Warn("agent bridge: refused a request this version cannot show", "task", s.taskID, "method", req.Method)
			if err := c.Refuse(ctx, req.ID, "Delta Agent cannot answer "+req.Method); err != nil {
				s.o.log.Debug("agent bridge: refuse", "task", s.taskID, "err", err)
			}
		}
	}
	s.noteFailedTurn(ctx, st)
	// Last: it may read a file on the runner, and the status must not wait.
	defer s.drive.noted(ctx, s, st)

	ask := s.asks(st)
	status, asked := bridgeStatus(st, ask), ""
	if ask != nil {
		asked = ask.dialog.ID
	}
	s.mu.Lock()
	if (s.sending > 0 && status == "idle") || (status == s.status && asked == s.asked) {
		s.mu.Unlock()
		return
	}
	s.status, s.asked = status, asked
	s.mu.Unlock()
	s.o.onAgentStatus(ctx, herdr.AgentStatusEvent{
		PaneID: s.paneID, WorkspaceID: s.workspaceID, Agent: s.drive.kind(), AgentStatus: status,
	})
}

func (s *bridgeSession) noteFailedTurn(ctx context.Context, st agentbridge.State) {
	last := st.Last
	if last == nil {
		return
	}
	s.mu.Lock()
	known := s.noted == last.ID
	s.noted = last.ID
	s.mu.Unlock()
	if known || last.Status != "failed" {
		return
	}
	text := s.o.maskerForTask(ctx, s.taskID).Mask(last.Error)
	if s.drive.limited(st) {
		s.o.markUsageLimitedRun(ctx, s.taskID, s.runID, "app_server", clipText(text, turnErrorBytes))
	}
	s.o.timeline(ctx, s.taskID, s.runID, "turn.error", map[string]any{
		"error": clipText(text, turnErrorBytes), "kind": last.ErrorKind,
	})
}

// bridgeTurnError is the error the last turn of a structured run ended with,
// "" for none.
func (o *Orchestrator) bridgeTurnError(ctx context.Context, run model.Run, projectID string) string {
	s := o.bridgeSession(run.PaneID)
	if s == nil {
		return ""
	}
	st, err := s.state()
	if err != nil || st.Last == nil || st.Last.Status != "failed" {
		return ""
	}
	return o.maskedTurnError(ctx, projectID, st.Last.Error)
}

// bridgeRoute drives an agent behind a bridge. Its session is made by start, or
// by attachBridgeSession after a restart.
type bridgeRoute struct{ o *Orchestrator }

func (r bridgeRoute) session(target string) (*bridgeSession, error) {
	if s := r.o.bridgeSession(target); s != nil {
		return s, nil
	}
	return nil, errNoBridged
}

func (r bridgeRoute) start(ctx context.Context, l agentLaunch) (*herdr.Agent, error) {
	if l.run.RunnerID != "" && !runnerBridges(r.o.runnerConn(l.run.RunnerID), l.run.Transport) {
		return nil, errRunnerBridge(r.o.bridgeAgentOf(l.run.Transport, l.run.AgentKind).name())
	}
	s := r.o.newBridgeSession(l.run)
	spec, err := s.drive.spec(l.params.Args)
	if err != nil {
		r.o.dropBridgeSessions(func(other *bridgeSession) bool { return other == s })
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, agentReadyTimeout)
	defer cancel()
	if err := s.launch(ctx, l, spec); err != nil {
		return nil, err
	}
	c, err := s.conn()
	if err != nil {
		return nil, err
	}
	if err := s.drive.open(ctx, s, c, l); err != nil {
		return nil, err
	}
	return s.found()
}

// errRunnerBridge refuses a run on a runner that cannot drive the agent.
func errRunnerBridge(agent string) error {
	return runnerUnsupported(agent + " over structured messages on a runner of an older build: update the runner")
}

// bridgeBinary is the delta-agent binary on h, which runs the bridge.
func bridgeBinary(h *host) (string, error) {
	if h.remote() {
		if h.rc.facts.Executable == "" {
			return "", errors.New("the runner did not say where its own binary is")
		}
		return h.rc.facts.Executable, nil
	}
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	return self, nil
}

// launch types the bridge into the pane and connects to it.
func (s *bridgeSession) launch(ctx context.Context, l agentLaunch, spec agentbridge.Spec) error {
	files := bridgeFiles(l.host, s.runID)
	if err := agentbridge.CheckSocketPath(files.Socket); err != nil {
		return err
	}
	self, err := bridgeBinary(l.host)
	if err != nil {
		return fmt.Errorf("locate the delta-agent binary for the agent's bridge: %w", err)
	}
	command := s.o.agentStartBinary(l.run.AgentKind, l.scope)
	if l.scope != nil {
		// By its full path: what the pane's shell makes of the name decides
		// nothing, and without the wrapper the start fails.
		command = filepath.Join(l.scope.Dir, filepath.Base(command))
	}
	spec.Version, spec.Socket, spec.Exit, spec.Command = agentbridge.Version, files.Socket, files.Exit, command
	spec.LogDir = acpLogDir(l.host, l.run)
	spec.ClientName, spec.ClientTitle = "delta_agent", "Delta Agent"
	if spec.ClientVersion = s.o.build.Version; spec.ClientVersion == "" {
		spec.ClientVersion = "dev"
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	if err := l.host.writeFile(ctx, files.Spec, raw, 0o600); err != nil {
		return fmt.Errorf("write the bridge's description: %w", err)
	}
	// A line typed before the shell reads its terminal can be lost.
	s.o.paneShell(ctx, s.paneID)
	line := shellQuote(self) + " " + agentbridge.Subcommand + " --spec " + shellQuote(files.Spec)
	if err := s.o.client().PaneRun(ctx, s.paneID, line); err != nil {
		return fmt.Errorf("start the bridge: %w", err)
	}
	return s.connect(ctx, true)
}

func (s *bridgeSession) keep(ctx context.Context, c *agentbridge.Client, k bridgeKept) error {
	if err := c.Keep(ctx, k); err != nil {
		return err
	}
	s.mu.Lock()
	s.kept = k
	s.mu.Unlock()
	return nil
}

// attachBridgeSession connects to the agent of a run another server started.
// It fails when that agent is gone or never got as far as a conversation, and
// with errBridgeUnreached when neither is known.
func (o *Orchestrator) attachBridgeSession(ctx context.Context, run model.Run) (herdr.Agent, error) {
	s := o.bridgeSession(run.PaneID)
	if s == nil || s.runID != run.ID {
		s = o.newBridgeSession(run)
		timeout := bridgeAttachTimeout
		if run.RunnerID != "" {
			timeout = bridgeRunnerTimeout
		}
		dialCtx, cancel := context.WithTimeout(ctx, timeout)
		err := s.connect(dialCtx, false)
		cancel()
		if err == nil {
			st, _ := s.state()
			s.mu.Lock()
			if uerr := json.Unmarshal(st.Kept, &s.kept); uerr != nil || st.Thread == "" || !s.kept.opened() {
				err = errors.New("the agent had not started its conversation yet")
			}
			if st.Last != nil {
				s.noted = st.Last.ID
			}
			s.mu.Unlock()
		}
		if err != nil {
			return herdr.Agent{}, o.attachFailed(s, err)
		}
	}
	a, err := s.found()
	if err != nil {
		if _, gone := s.state(); gone == nil {
			err = fmt.Errorf("%w: %w", errBridgeUnreached, err)
		}
		return herdr.Agent{}, o.attachFailed(s, err)
	}
	return *a, nil
}

func (o *Orchestrator) attachFailed(s *bridgeSession, err error) error {
	o.log.Warn("reconcile: agent bridge", "task", s.taskID, "run", s.runID, "runner", s.runnerID, "err", err)
	this := func(other *bridgeSession) bool { return other == s }
	if s.runnerID != "" && errors.Is(err, errBridgeUnreached) {
		// Without its files a live bridge could not be found again.
		o.letGoBridgeSessions(this)
	} else {
		o.dropBridgeSessions(this)
	}
	return err
}

// listBridgeAgents puts the agents of structured runs in live by pane, in
// place of whatever the runtime makes of their panes. away holds the panes of
// those that cannot be asked now: they are neither live nor gone.
func (o *Orchestrator) listBridgeAgents(live map[string]herdr.Agent) (away map[string]bool) {
	o.mu.Lock()
	var panes []string
	for _, ar := range o.active {
		if ar.run.Transport != "" && ar.run.PaneID != "" {
			panes = append(panes, ar.run.PaneID)
		}
	}
	o.mu.Unlock()
	away = map[string]bool{}
	for _, pane := range panes {
		delete(live, pane)
		if s := o.bridgeSession(pane); s != nil {
			if a, err := s.agent(); err == nil {
				live[pane] = *a
			} else if !agentGone(err) {
				away[pane] = true
			}
		}
	}
	return away
}

// rejoinBridgeSessions has the sessions on a runner that connected again reach
// their bridges, and waits for that.
func (o *Orchestrator) rejoinBridgeSessions(ctx context.Context, runnerID string) {
	ctx, cancel := context.WithTimeout(ctx, bridgeRunnerTimeout)
	defer cancel()
	o.bridgeMu.Lock()
	var sessions []*bridgeSession
	for _, s := range o.bridgeSessions {
		if s.runnerID == runnerID && !slices.Contains(sessions, s) {
			sessions = append(sessions, s)
		}
	}
	o.bridgeMu.Unlock()
	for _, s := range sessions {
		s.look()
	}
	for _, s := range sessions {
		for s.ctx.Err() == nil && s.away() != nil {
			if _, err := s.state(); err != nil || sleepCtx(ctx, bridgeDialPoll) != nil {
				break
			}
		}
	}
}

func (r bridgeRoute) status(_ context.Context, target string) (*herdr.Agent, error) {
	s, err := r.session(target)
	if err != nil {
		return nil, err
	}
	return s.agent()
}

func (r bridgeRoute) send(ctx context.Context, target, text string) error {
	s, err := r.session(target)
	if err != nil {
		return err
	}
	c, err := s.conn()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.sending++
	s.mu.Unlock()
	before := c.State()
	callCtx, cancel := context.WithTimeout(ctx, bridgeCallTimeout)
	err = s.drive.send(callCtx, s, c, text)
	cancel()
	if errors.Is(err, agentbridge.ErrClosed) {
		err = s.turnTaken(ctx, c, before)
	}
	s.mu.Lock()
	s.sending--
	s.mu.Unlock()
	s.look()
	if err != nil {
		return fmt.Errorf("start the turn: %w", err)
	}

	// Until the turn ends or asks something. The watch reports it as well;
	// this only tells the delivery that its turn is over.
	ctx, cancel = context.WithTimeout(ctx, turnTimeout)
	defer cancel()
	tick := time.NewTicker(s.o.timing.dialogPoll)
	defer tick.Stop()
	for {
		st, err := s.state()
		if err != nil {
			return &herdr.APIError{Code: "agent_not_found", Message: err.Error()}
		}
		if bridgeStatus(st, s.asks(st)) != "working" {
			return nil
		}
		select {
		case <-ctx.Done():
			return &herdr.APIError{Code: "timeout", Message: "the turn still runs"}
		case <-s.ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// turnTaken finds out whether the agent got a turn whose start was cut off
// with the connection broken. It waits until the agent can be asked again: a
// message reported as lost would be sent twice, one reported as sent would be
// waited on for ever.
func (s *bridgeSession) turnTaken(ctx context.Context, broken *agentbridge.Client, before agentbridge.State) error {
	ctx, cancel := context.WithTimeout(ctx, turnTimeout)
	defer cancel()
	ended := func(st agentbridge.State) string {
		if st.Last == nil {
			return ""
		}
		return st.Last.ID
	}
	var back time.Time
	for {
		st, err := s.state()
		if err != nil {
			return err
		}
		if (st.Turn != "" && st.Turn != before.Turn) || ended(st) != ended(before) {
			return nil
		}
		if c, err := s.conn(); err == nil && c != broken {
			if back.IsZero() {
				back = time.Now()
			} else if time.Since(back) > bridgeTurnGrace {
				return errors.New("the connection broke before the agent got the message; send it again")
			}
		}
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		if err := sleepCtx(ctx, bridgeDialPoll); err != nil {
			return err
		}
	}
}

// look has the watch report the current status.
func (s *bridgeSession) look() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

func (r bridgeRoute) dialog(_ context.Context, la liveAgent) (*model.Dialog, string, error) {
	s, err := r.session(la.target)
	if err != nil {
		return nil, "", err
	}
	st, err := s.state()
	if err != nil {
		return nil, "", err
	}
	ask := s.asks(st)
	if ask == nil {
		return nil, "", nil
	}
	return &ask.dialog, ask.text(), nil
}

func (r bridgeRoute) answer(ctx context.Context, la liveAgent, d *model.Dialog, ans DialogAnswer) (string, *model.Dialog, error) {
	s, err := r.session(la.target)
	if err != nil {
		return "", nil, err
	}
	s.answerMu.Lock()
	defer s.answerMu.Unlock()
	c, err := s.conn()
	if err != nil {
		return "", nil, err
	}
	ask := s.asks(c.State())
	if ask == nil || ask.dialog.ID != d.ID {
		return "", nil, fmt.Errorf("%w: the agent asks something else now; pick again", ErrDialogChanged)
	}
	ctx, cancel := context.WithTimeout(ctx, bridgeCallTimeout)
	defer cancel()
	act := func(choice askReply) error {
		if choice.interrupt {
			return bridgeLost(s.drive.interrupt(ctx, c, c.State()))
		}
		return bridgeAnswerError(bridgeLost(c.Answer(ctx, ask.id, choice.result)))
	}
	if ans.Cancel {
		return "Dismissed", nil, act(ask.cancel)
	}
	picked, err := ask.pick(ans)
	if err != nil {
		return "", nil, err
	}
	summary := ask.summary(picked, ans.Text)
	if ask.question == nil {
		return summary, nil, act(ask.choices[picked[0]].with(ans.Text))
	}

	s.mu.Lock()
	kept := s.kept
	s.mu.Unlock()
	pages := ask.answerPage(kept.Pages, picked, ans.Text)
	if !ask.last {
		// The next question is another dialog, which the watch reports.
		kept.Pages = pages
		err := s.keep(ctx, c, kept)
		s.look()
		return summary, nil, bridgeLost(err)
	}
	if err := bridgeAnswerError(bridgeLost(c.Answer(ctx, ask.id, ask.question.reply(pages.Answers)))); err != nil {
		return "", nil, err
	}
	kept.Pages = nil
	if err := s.keep(ctx, c, kept); err != nil {
		s.o.log.Debug("agent bridge: forget answers", "task", s.taskID, "err", err)
	}
	return summary, nil, nil
}

func bridgeAnswerError(err error) error {
	var rpc *agentbridge.RPCError
	if errors.As(err, &rpc) && rpc.Code == agentbridge.CodeNotPending {
		return fmt.Errorf("%w: the agent no longer waits for this answer", ErrDialogChanged)
	}
	return err
}

func (r bridgeRoute) interrupt(ctx context.Context, target, _ string) error {
	s, err := r.session(target)
	if err != nil {
		return err
	}
	c, err := s.conn()
	if err != nil {
		return err
	}
	return bridgeLost(s.drive.interrupt(ctx, c, c.State()))
}
