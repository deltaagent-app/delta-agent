package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// A connected runner. The API accepts the runner's upgraded
// connection and hands it to ConnectRunner; from then on the orchestrator is
// the HTTP/2 client of that connection. Its terminal host is a herdr client
// whose every connection is a stream of the tunnel, its other operations are
// JSON calls (runnerapi). Losing the connection leaves the runner's runs as
// they are: its agents keep running in its host, and the next connection
// picks them up again.

const (
	// runnerInfoTimeout bounds the first call on a new connection.
	runnerInfoTimeout = 20 * time.Second
	// runnerTouchInterval is how often a connected runner's last_seen_at
	// moves.
	runnerTouchInterval = time.Minute
	// runnerReconcileTimeout bounds a runner's reconcile after it connects.
	runnerReconcileTimeout = 2 * time.Minute
	// runnerCallTimeout bounds an ordinary operation on a runner.
	runnerCallTimeout = 30 * time.Second
	// runnerGitTimeout bounds a git operation on a runner (a worktree, a
	// diff), which on a large checkout takes longer; the runner gives git
	// the same time.
	runnerGitTimeout = 5 * time.Minute
)

// runnerConn is one connected runner.
type runnerConn struct {
	id    string
	hello tunnel.Hello
	// facts describe the runner's machine; nil for a runner without the
	// machine operations (an older build), whose runs go without a
	// wrapper, connections or anything else the server prepares there.
	facts       *runnerapi.Facts
	peer        *tunnel.Peer
	h           *herdr.Client
	api         runnerapi.Client
	connectedAt time.Time
	ctx         context.Context
	cancel      context.CancelFunc
	// sandbox is what it last said it can start (runner_sandbox.go).
	sandbox runnerSandboxState
}

func (rc *runnerConn) close() {
	rc.cancel()
	_ = rc.h.Close()
	_ = rc.peer.Close()
}

// call runs one operation on the runner, bounded by runnerCallTimeout unless
// ctx is shorter, and ended if the runner goes away.
func (rc *runnerConn) call(ctx context.Context, path string, req, resp any) error {
	return rc.callWithin(ctx, runnerCallTimeout, path, req, resp)
}

// callWithin is call with its own bound.
func (rc *runnerConn) callWithin(ctx context.Context, limit time.Duration, path string, req, resp any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	stop := context.AfterFunc(rc.ctx, cancel)
	defer stop()
	return rc.api.Call(ctx, path, req, resp)
}

// runnerConn returns the connection of a connected runner, or nil.
func (o *Orchestrator) runnerConn(id string) *runnerConn {
	if id == "" {
		return nil
	}
	o.runnersMu.RLock()
	defer o.runnersMu.RUnlock()
	return o.runnerConns[id]
}

// connectedRunners returns every connected runner.
func (o *Orchestrator) connectedRunners() []*runnerConn {
	o.runnersMu.RLock()
	defer o.runnersMu.RUnlock()
	out := make([]*runnerConn, 0, len(o.runnerConns))
	for _, rc := range o.runnerConns {
		out = append(out, rc)
	}
	return out
}

// runnerOS is the platform a runner reports, as "os/arch".
func runnerOS(h tunnel.Hello) string {
	return strings.Trim(h.OS+"/"+h.Arch, "/")
}

// ConnectRunner takes over a runner's accepted connection. A runner that was
// already connected is replaced. It returns once the runner has answered and
// its terminal runtime is being reached; reconciling its runs goes on in the
// background.
func (o *Orchestrator) ConnectRunner(id string, hello tunnel.Hello, conn net.Conn) error {
	if o.Offline() {
		_ = conn.Close()
		return ErrOffline
	}
	if o.isClosed() || o.startsRefused() {
		_ = conn.Close()
		return conflict("the server is shutting down")
	}
	peer := tunnel.NewPeer(conn)
	api := runnerapi.Client{HTTP: peer.Client()}
	ictx, icancel := context.WithTimeout(context.Background(), runnerInfoTimeout)
	var info runnerapi.Info
	err := api.Call(ictx, runnerapi.PathInfo, nil, &info)
	icancel()
	if err != nil {
		_ = peer.Close()
		return fmt.Errorf("runner did not answer: %w", err)
	}
	// What the runner says now wins over its upgrade request, except the
	// address it dialed, which only the request knows.
	if info.ServerURL == "" {
		info.ServerURL = hello.ServerURL
	}
	// The machine a run's launch is prepared on (host.go).
	var facts *runnerapi.Facts
	if info.Has(runnerapi.FeatureMachine) {
		fctx, fcancel := context.WithTimeout(context.Background(), runnerInfoTimeout)
		var f runnerapi.Facts
		if err := api.Call(fctx, runnerapi.PathSysFacts, nil, &f); err != nil {
			o.log.Warn("runner facts", "runner", id, "err", err)
		} else {
			facts = &f
		}
		fcancel()
	}
	h, err := herdr.NewReconnecting(herdr.Config{
		Session: "runner",
		Socket:  "runner " + id,
		// A runner on herdr takes a newer herdr, as this server does.
		AcceptNewer: info.Backend == config.BackendHerdr,
		Dial: func(ctx context.Context) (net.Conn, error) {
			return peer.Stream(ctx, runnerapi.PathHerdr)
		},
	})
	if err != nil {
		_ = peer.Close()
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	rc := &runnerConn{
		id: id, hello: info, facts: facts, peer: peer, h: h, api: api,
		connectedAt: time.Now().UTC(), ctx: ctx, cancel: cancel,
	}
	o.runnersMu.Lock()
	if o.runnersClosed || o.Offline() {
		o.runnersMu.Unlock()
		rc.close()
		return conflict("the server is shutting down")
	}
	old := o.runnerConns[id]
	o.runnerConns[id] = rc
	o.runnersMu.Unlock()
	if old != nil {
		old.close()
	}
	// The runner may have signed in or cloned something while it was away.
	o.forgetRunnerProbes(id)
	// Its sandbox is known before the first task is placed on it.
	o.lastRunnerSandbox(rc)
	if err := o.st.RecordRunnerSeen(context.Background(), id, info.Hostname, runnerOS(info),
		info.Version, info.Backend, info.Agents, rc.connectedAt); err != nil {
		o.log.Warn("record runner", "runner", id, "err", err)
	}
	o.log.Info("runner connected", "runner", id, "name", info.Name, "host", info.Hostname,
		"version", info.Version, "backend", info.Backend, "server_url", info.ServerURL)
	if info.Version != "" && o.build.Version != "" && info.Version != o.build.Version {
		o.log.Warn("runner runs another version than the server", "runner", id, "runner_version", info.Version, "server_version", o.build.Version)
	}
	go o.runnerEvents(rc)
	go o.runnerEventStream(rc)
	go o.watchRunner(rc)
	go func() {
		o.reconcileRunner(rc)
		// What boot recovery does for this machine's ended runs, once the
		// runner holding their logs is here.
		o.recoverRunnerTranscripts(rc)
	}()
	// Tasks deleted while it was away left their wrapper folders there.
	go o.sweepConnectedRunnerTaskScope(rc)
	o.bus.Publish(events.Event{Type: events.RunnerUpdated})
	o.kickQueue()
	return nil
}

// disconnectRunner ends a runner's connection, if it has one.
func (o *Orchestrator) disconnectRunner(id, reason string) {
	if rc := o.runnerConn(id); rc != nil {
		o.log.Info("disconnecting runner", "runner", id, "reason", reason)
		rc.cancel()
	}
}

// closeRunners ends every runner connection as the server shuts down.
func (o *Orchestrator) closeRunners() {
	o.runnersMu.Lock()
	o.runnersClosed = true
	conns := make([]*runnerConn, 0, len(o.runnerConns))
	for id, rc := range o.runnerConns {
		conns = append(conns, rc)
		delete(o.runnerConns, id)
	}
	o.runnersMu.Unlock()
	for _, rc := range conns {
		rc.close()
	}
}

// watchRunner keeps a connected runner's last_seen_at moving and forgets the
// connection once it ends.
func (o *Orchestrator) watchRunner(rc *runnerConn) {
	t := time.NewTicker(runnerTouchInterval)
	defer t.Stop()
	for {
		select {
		case <-rc.peer.Done():
		case <-rc.ctx.Done():
		case <-t.C:
			if err := o.st.TouchRunner(context.Background(), rc.id, time.Now().UTC()); err != nil {
				o.log.Debug("touch runner", "runner", rc.id, "err", err)
			}
			continue
		}
		break
	}
	o.runnersMu.Lock()
	current := o.runnerConns[rc.id] == rc
	if current {
		delete(o.runnerConns, rc.id)
	}
	o.runnersMu.Unlock()
	rc.close()
	if !current {
		return
	}
	if !o.isClosed() {
		_ = o.st.TouchRunner(context.Background(), rc.id, time.Now().UTC())
	}
	o.log.Info("runner disconnected", "runner", rc.id, "name", rc.hello.Name)
	o.bus.Publish(events.Event{Type: events.RunnerUpdated})
	// Its tasks show the runner as offline; nothing else changes.
	o.publishRunnerTasks(rc.id)
}

// publishRunnerTasks tells clients that the live tasks of a runner changed:
// their runner came or went.
func (o *Orchestrator) publishRunnerTasks(runnerID string) {
	o.mu.Lock()
	var ids []string
	for id, ar := range o.active {
		if ar.run.RunnerID == runnerID {
			ids = append(ids, id)
		}
	}
	o.mu.Unlock()
	for _, id := range ids {
		o.publish(events.TaskUpdated, id, "", 0)
	}
}

// runnerEvents feeds a runner's agent status events into the same path as
// this machine's, with the runner's ids scoped.
func (o *Orchestrator) runnerEvents(rc *runnerConn) {
	for ev := range rc.h.Events() {
		if ev.Event != paneStatusEvent {
			continue
		}
		var d herdr.AgentStatusEvent
		if err := json.Unmarshal(ev.Data, &d); err != nil {
			o.log.Warn("decode runner status event", "runner", rc.id, "err", err)
			continue
		}
		d.PaneID = runnerScoped(rc.id, d.PaneID)
		d.WorkspaceID = runnerScoped(rc.id, d.WorkspaceID)
		if o.bridgeSession(d.PaneID) != nil {
			// Its session reports for it.
			continue
		}
		o.onAgentStatus(rc.ctx, d)
	}
}

// runnerSnapshot is a runner's agents and workspaces with scoped ids.
func (o *Orchestrator) runnerSnapshot(ctx context.Context, rc *runnerConn) (map[string]herdr.Agent, []herdr.Workspace, error) {
	snap, err := rc.h.Snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	agents := make(map[string]herdr.Agent, len(snap.Agents))
	for _, a := range snap.Agents {
		if a.PaneID == "" {
			continue
		}
		scopeAgent(rc.id, &a)
		agents[a.PaneID] = a
	}
	workspaces := make([]herdr.Workspace, 0, len(snap.Workspaces))
	for _, w := range snap.Workspaces {
		scopeWorkspace(rc.id, &w)
		workspaces = append(workspaces, w)
	}
	return agents, workspaces, nil
}

// reconcileRunner picks a runner's runs up after it connected: a run this
// server is not attached to (it restarted, or the run started before) is
// attached when its agent is still there and ended as lost when it is not;
// runs already attached get their subscription and status back from the
// sweep that follows. Task workspaces of the runner that no run claims are
// closed.
func (o *Orchestrator) reconcileRunner(rc *runnerConn) {
	ctx, cancel := context.WithTimeout(rc.ctx, runnerReconcileTimeout)
	defer cancel()
	if err := rc.h.WaitReady(ctx); err != nil {
		if rc.ctx.Err() == nil {
			o.log.Warn("runner reconcile: terminal runtime not ready", "runner", rc.id, "err", err)
		}
		return
	}
	agents, workspaces, err := o.runnerSnapshot(ctx, rc)
	if err != nil {
		o.log.Warn("runner reconcile: snapshot", "runner", rc.id, "err", err)
		return
	}
	h := &host{o: o, rc: rc}
	var bridges []string
	if runnerBridges(rc, model.TransportAppServer) {
		bridges = bridgeLeftovers(ctx, h)
	}
	active, err := o.st.ActiveRunnerRuns(ctx, rc.id)
	if err != nil {
		o.log.Warn("runner reconcile: active runs", "runner", rc.id, "err", err)
		return
	}
	o.cleanBridges(ctx, h, bridges, active)
	groups, taskIDs := groupActiveRuns(active)
	owned := workspaceOwnership{
		ids:    make(map[string]bool, len(active)),
		labels: make(map[string]bool, len(active)),
		skip:   make(map[string]bool),
	}
	attached := 0
	for _, taskID := range taskIDs {
		if rc.ctx.Err() != nil {
			return
		}
		runs := groups[taskID]
		run := runs[len(runs)-1]
		o.supersedeRuns(ctx, run, runs[:len(runs)-1])
		agent, live := agents[run.PaneID]
		live = live && run.PaneID != ""
		if o.startingFor(run.TaskID) || o.attachedRunID(run.TaskID) == run.ID {
			// A start in flight owns its run; an attached run is corrected
			// by the sweep below.
			owned.own(run)
			continue
		}
		if run.Transport != "" && run.PaneID != "" {
			// The bridge answers for its agent, not the runtime.
			agent, err = o.attachBridgeSession(ctx, run)
			live = err == nil
			if errors.Is(err, errBridgeUnreached) {
				// That says nothing of the agent. The next connection tries
				// again.
				owned.own(run)
				continue
			}
		}
		if !live {
			o.endLostRun(ctx, run, fmt.Sprintf("the agent's pane on runner %s was gone when it connected again",
				o.runnerName(ctx, rc.id)), map[string]any{"runner": rc.id})
			if run.WorkspaceID != "" {
				closeCtx, ccancel := context.WithTimeout(ctx, workspaceCloseTimeout)
				o.closeWorkspace(closeCtx, run.WorkspaceID)
				ccancel()
				owned.skip[run.WorkspaceID] = true
			}
			continue
		}
		task, err := o.st.GetTask(ctx, run.TaskID)
		if err != nil || task == nil {
			continue
		}
		owned.own(run)
		if o.attachLiveRun(ctx, task, run, agent, func() bool { return o.runnerConn(rc.id) == rc }) {
			attached++
		}
	}
	for _, ws := range orphanTaskWorkspaces(workspaces, owned) {
		closeCtx, ccancel := context.WithTimeout(ctx, workspaceCloseTimeout)
		err := o.router.WorkspaceClose(closeCtx, ws.WorkspaceID)
		ccancel()
		if err != nil {
			o.log.Warn("runner reconcile: close orphan workspace", "runner", rc.id, "workspace", ws.WorkspaceID, "err", err)
		}
	}
	o.log.Info("runner reconcile complete", "runner", rc.id, "active_runs", len(active), "attached", attached, "live_agents", len(agents))
	o.rejoinBridgeSessions(ctx, rc.id)
	// Attached runs lost their subscription with the old connection.
	o.sweep(rc.ctx)
	o.kickQueue()
}

// runnerAgents lists the agents of every connected runner with scoped ids.
// listed holds the runners whose list was read; a run on any other runner is
// left alone by the sweep, neither corrected nor lost.
func (o *Orchestrator) runnerAgents(ctx context.Context) (agents []herdr.Agent, listed map[string]bool) {
	listed = make(map[string]bool)
	for _, rc := range o.connectedRunners() {
		list, err := rc.h.AgentList(ctx)
		if err != nil {
			o.log.Debug("sweep: list runner agents", "runner", rc.id, "err", err)
			continue
		}
		listed[rc.id] = true
		for _, a := range list {
			agents = append(agents, *scopeAgent(rc.id, &a))
		}
	}
	return agents, listed
}
