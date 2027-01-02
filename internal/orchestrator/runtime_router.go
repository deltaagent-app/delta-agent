package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/herdr"
)

// A remote runner's terminal runtime numbers its workspaces and panes as any
// herdr session does ("w1:p1"), so ids from two machines collide. The
// orchestrator keeps them apart by prefixing a runner's ids with the runner's
// id ("rnr_…/w1:p1") everywhere it stores or compares them; herdr ids never
// contain a slash. The router below strips the prefix on the way to the
// runner and puts it back on what comes back.

// runnerIDPrefix starts every runner id (store.newID("rnr")).
const runnerIDPrefix = "rnr_"

// runnerScoped prefixes a runner's own id with the runner id. This machine's
// ids (runnerID "") are left as they are.
func runnerScoped(runnerID, id string) string {
	if runnerID == "" || id == "" {
		return id
	}
	return runnerID + "/" + id
}

// splitRunnerScoped splits a scoped id into the runner id and the id the
// runner's runtime knows. An id of this machine has no runner.
func splitRunnerScoped(id string) (runnerID, local string) {
	if !strings.HasPrefix(id, runnerIDPrefix) {
		return "", id
	}
	r, rest, ok := strings.Cut(id, "/")
	if !ok || rest == "" {
		return "", id
	}
	return r, rest
}

// runtimeRouter is the orchestrator's terminal runtime: this machine's herdr
// session or built-in host, plus every connected runner's host. A call that
// names a workspace, pane or agent goes to the runtime that id belongs to;
// the calls that name none (Ready, Ping, notifications) are this machine's.
type runtimeRouter struct {
	o *Orchestrator
}

// local is this machine's runtime client.
func (o *Orchestrator) local() *herdr.Client { return o.h.Load() }

// client is the runtime router while this machine's runtime is configured
// (nil otherwise). Callers that need this machine's own client, its events
// or its snapshot, use local.
func (o *Orchestrator) client() *runtimeRouter {
	if o.h.Load() == nil {
		return nil
	}
	return &o.router
}

// route returns the client of the runtime id belongs to and the id that
// runtime knows. A runner that is not connected is ErrRunnerOffline.
func (r *runtimeRouter) route(id string) (*herdr.Client, string, string, error) {
	runnerID, local := splitRunnerScoped(id)
	if runnerID == "" {
		h := r.o.h.Load()
		if h == nil {
			return nil, "", "", ErrUnavailable
		}
		return h, "", local, nil
	}
	rc := r.o.runnerConn(runnerID)
	if rc == nil {
		return nil, "", "", r.o.runnerOfflineError(runnerID)
	}
	return rc.h, runnerID, local, nil
}

// runtimeFor returns the client of a runner's runtime, or this machine's for
// runnerID "".
func (r *runtimeRouter) runtimeFor(runnerID string) (*herdr.Client, error) {
	if runnerID == "" {
		h := r.o.h.Load()
		if h == nil {
			return nil, ErrUnavailable
		}
		return h, nil
	}
	rc := r.o.runnerConn(runnerID)
	if rc == nil {
		return nil, r.o.runnerOfflineError(runnerID)
	}
	return rc.h, nil
}

func scopeAgent(runnerID string, a *herdr.Agent) *herdr.Agent {
	if a == nil || runnerID == "" {
		return a
	}
	a.PaneID = runnerScoped(runnerID, a.PaneID)
	a.WorkspaceID = runnerScoped(runnerID, a.WorkspaceID)
	a.TabID = runnerScoped(runnerID, a.TabID)
	return a
}

func scopePane(runnerID string, p *herdr.Pane) *herdr.Pane {
	if p == nil || runnerID == "" {
		return p
	}
	p.PaneID = runnerScoped(runnerID, p.PaneID)
	p.WorkspaceID = runnerScoped(runnerID, p.WorkspaceID)
	p.TabID = runnerScoped(runnerID, p.TabID)
	return p
}

func scopeWorkspace(runnerID string, w *herdr.Workspace) *herdr.Workspace {
	if w == nil || runnerID == "" {
		return w
	}
	w.WorkspaceID = runnerScoped(runnerID, w.WorkspaceID)
	w.ActiveTabID = runnerScoped(runnerID, w.ActiveTabID)
	return w
}

// Ready reports whether this machine's runtime answers; false without one.
func (r *runtimeRouter) Ready() bool {
	if r == nil {
		return false
	}
	h := r.o.h.Load()
	return h != nil && h.Ready()
}

// Ping pings this machine's runtime.
func (r *runtimeRouter) Ping(ctx context.Context) (*herdr.Pong, error) {
	h := r.o.h.Load()
	if h == nil {
		return nil, ErrUnavailable
	}
	return h.Ping(ctx)
}

// WaitReady waits for this machine's runtime.
func (r *runtimeRouter) WaitReady(ctx context.Context) error {
	h := r.o.h.Load()
	if h == nil {
		return ErrUnavailable
	}
	return h.WaitReady(ctx)
}

// NotificationShow shows a desktop notification on this machine. Every popup
// passes here, so a server another Delta Agent's task started shows none.
func (r *runtimeRouter) NotificationShow(ctx context.Context, title, body, sound string) error {
	if r.o.desktopMuted {
		return nil
	}
	h := r.o.h.Load()
	if h == nil {
		return ErrUnavailable
	}
	return h.NotificationShow(ctx, title, body, sound)
}

// AgentList lists this machine's agents. The sweep lists each runner's
// itself (runnerAgents).
func (r *runtimeRouter) AgentList(ctx context.Context) ([]herdr.Agent, error) {
	h := r.o.h.Load()
	if h == nil {
		return nil, ErrUnavailable
	}
	return h.AgentList(ctx)
}

// WorkspaceCreateOn creates a workspace on a runner, or on this machine for
// runnerID "". The ids it returns are scoped.
func (r *runtimeRouter) WorkspaceCreateOn(ctx context.Context, runnerID string, p herdr.WorkspaceCreateParams) (*herdr.Workspace, *herdr.Pane, error) {
	h, err := r.runtimeFor(runnerID)
	if err != nil {
		return nil, nil, err
	}
	ws, pane, err := h.WorkspaceCreate(ctx, p)
	if err != nil {
		return nil, nil, err
	}
	return scopeWorkspace(runnerID, ws), scopePane(runnerID, pane), nil
}

// WorkspaceCreate creates a workspace on this machine.
func (r *runtimeRouter) WorkspaceCreate(ctx context.Context, p herdr.WorkspaceCreateParams) (*herdr.Workspace, *herdr.Pane, error) {
	return r.WorkspaceCreateOn(ctx, "", p)
}

func (r *runtimeRouter) WorkspaceClose(ctx context.Context, id string) error {
	h, _, local, err := r.route(id)
	if err != nil {
		return err
	}
	return h.WorkspaceClose(ctx, local)
}

func (r *runtimeRouter) AgentStart(ctx context.Context, p herdr.AgentStartParams) (*herdr.Agent, error) {
	h, runnerID, local, err := r.route(p.PaneID)
	if err != nil {
		return nil, err
	}
	p.PaneID = local
	// The name is scoped like the pane (newStartRun); the runner's runtime
	// knows it without the prefix.
	if nameRunner, name := splitRunnerScoped(p.Name); nameRunner == runnerID {
		p.Name = name
	}
	a, err := h.AgentStart(ctx, p)
	return scopeAgent(runnerID, a), err
}

func (r *runtimeRouter) AgentPrompt(ctx context.Context, p herdr.AgentPromptParams) error {
	if r.o.bridgeSession(p.Target) != nil {
		return errNoScreen
	}
	h, _, local, err := r.route(p.Target)
	if err != nil {
		return err
	}
	p.Target = local
	return h.AgentPrompt(ctx, p)
}

func (r *runtimeRouter) AgentGet(ctx context.Context, target string) (*herdr.Agent, error) {
	if s := r.o.bridgeSession(target); s != nil {
		return s.agent()
	}
	h, runnerID, local, err := r.route(target)
	if err != nil {
		return nil, err
	}
	a, err := h.AgentGet(ctx, local)
	return scopeAgent(runnerID, a), err
}

// AgentRead reads an agent's screen. A structured run has none: what its
// pane shows is for a person only (readPane).
func (r *runtimeRouter) AgentRead(ctx context.Context, p herdr.AgentReadParams) (*herdr.ReadResult, error) {
	if r.o.bridgeSession(p.Target) != nil {
		return nil, errNoScreen
	}
	return r.readPane(ctx, p)
}

// readPane reads a pane to show it to a person.
func (r *runtimeRouter) readPane(ctx context.Context, p herdr.AgentReadParams) (*herdr.ReadResult, error) {
	h, runnerID, local, err := r.route(p.Target)
	if err != nil {
		return nil, err
	}
	structured := r.o.bridgeSession(p.Target) != nil
	p.Target = local
	read := h.AgentRead
	if structured {
		// The runtime sees no agent in that pane.
		read = h.PaneRead
	}
	res, err := read(ctx, p)
	if res != nil && runnerID != "" {
		res.PaneID = runnerScoped(runnerID, res.PaneID)
		res.WorkspaceID = runnerScoped(runnerID, res.WorkspaceID)
		res.TabID = runnerScoped(runnerID, res.TabID)
	}
	return res, err
}

func (r *runtimeRouter) AgentSendKeys(ctx context.Context, target string, keys []string) error {
	if r.o.bridgeSession(target) != nil {
		return errNoScreen
	}
	h, _, local, err := r.route(target)
	if err != nil {
		return err
	}
	return h.AgentSendKeys(ctx, local, keys)
}

func (r *runtimeRouter) AgentWait(ctx context.Context, p herdr.AgentWaitParams) (*herdr.Agent, error) {
	if r.o.bridgeSession(p.Target) != nil {
		return nil, errNoScreen
	}
	h, runnerID, local, err := r.route(p.Target)
	if err != nil {
		return nil, err
	}
	p.Target = local
	a, err := h.AgentWait(ctx, p)
	return scopeAgent(runnerID, a), err
}

func (r *runtimeRouter) PaneSendText(ctx context.Context, paneID, text string) error {
	if r.o.bridgeSession(paneID) != nil {
		return errNoScreen
	}
	h, _, local, err := r.route(paneID)
	if err != nil {
		return err
	}
	return h.PaneSendText(ctx, local, text)
}

func (r *runtimeRouter) PaneRun(ctx context.Context, paneID, line string) error {
	h, _, local, err := r.route(paneID)
	if err != nil {
		return err
	}
	return h.PaneRun(ctx, local, line)
}

func (r *runtimeRouter) PaneProcessInfo(ctx context.Context, paneID string) (*herdr.ProcessInfo, error) {
	h, runnerID, local, err := r.route(paneID)
	if err != nil {
		return nil, err
	}
	info, err := h.PaneProcessInfo(ctx, local)
	if info != nil && runnerID != "" {
		info.PaneID = runnerScoped(runnerID, info.PaneID)
	}
	return info, err
}

func (r *runtimeRouter) PaneSetSize(ctx context.Context, paneID string, size herdr.PaneSize) (*herdr.PaneSize, error) {
	h, _, local, err := r.route(paneID)
	if err != nil {
		return nil, err
	}
	return h.PaneSetSize(ctx, local, size)
}

// Subscribe subscribes each pane on the runtime it belongs to. A structured
// run's status comes from its session instead.
func (r *runtimeRouter) Subscribe(ctx context.Context, subs []herdr.Subscription) error {
	subs = slices.DeleteFunc(slices.Clone(subs), func(sub herdr.Subscription) bool {
		s := r.o.bridgeSession(sub.PaneID)
		if s != nil {
			s.startWatch()
		}
		return s != nil
	})
	return r.eachRuntime(subs, func(h *herdr.Client, local []herdr.Subscription) error {
		return h.Subscribe(ctx, local)
	})
}

// Unsubscribe removes subscriptions from the runtime each pane belongs to.
func (r *runtimeRouter) Unsubscribe(ctx context.Context, subs []herdr.Subscription) error {
	subs = slices.DeleteFunc(slices.Clone(subs), func(sub herdr.Subscription) bool {
		if r.o.bridgeSession(sub.PaneID) == nil {
			return false
		}
		r.o.dropBridgeSessions(func(s *bridgeSession) bool { return s.paneID == sub.PaneID })
		return true
	})
	return r.eachRuntime(subs, func(h *herdr.Client, local []herdr.Subscription) error {
		return h.Unsubscribe(ctx, local)
	})
}

func (r *runtimeRouter) eachRuntime(subs []herdr.Subscription, fn func(*herdr.Client, []herdr.Subscription) error) error {
	groups := make(map[string][]herdr.Subscription)
	var order []string
	for _, s := range subs {
		runnerID, local := splitRunnerScoped(s.PaneID)
		if _, seen := groups[runnerID]; !seen {
			order = append(order, runnerID)
		}
		s.PaneID = local
		groups[runnerID] = append(groups[runnerID], s)
	}
	var first error
	for _, runnerID := range order {
		h, err := r.runtimeFor(runnerID)
		if err == nil {
			err = fn(h, groups[runnerID])
		}
		if err != nil && first == nil {
			first = err
		}
	}
	return first
}

// runnerOfflineError explains a runner that is not connected.
func (o *Orchestrator) runnerOfflineError(runnerID string) error {
	name := runnerID
	if rec, err := o.st.GetRunner(context.Background(), runnerID); err == nil && rec != nil {
		name = rec.Name
	}
	return &RunnerOfflineError{RunnerID: runnerID, Message: fmt.Sprintf("runner %s is not connected", name)}
}
