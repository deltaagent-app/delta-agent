package orchestrator

import (
	"context"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// sweepInterval is how often live runs are compared with herdr's agent list.
// It is a safety net for exits herdr does not announce (a denied startup
// dialog, a crashed TUI, a pane killed outside the platform) and for status
// events lost while a subscription connection was re-established.
const sweepInterval = 20 * time.Second

// sweepPassTimeout bounds one pass across every live run.
const sweepPassTimeout = 30 * time.Second

// sweepRun is the in-memory state one sweep iteration compares against herdr.
// It is a snapshot: o.mu is not held while herdr calls and transitions run.
type sweepRun struct {
	taskID         string
	runID          string
	paneID         string
	workspaceID    string
	lastStatus     string
	taskStatus     model.TaskStatus
	pendingInitial bool
	// agentKind decides whether the run has an agent server to watch
	// (agent_server.go) and which binary its agent runs (agent_oom.go).
	agentKind string
	// startedAt bounds the kernel log read for an OOM kill of the agent.
	startedAt time.Time
	// runnerID is the remote runner the run is on, "" for this machine.
	runnerID string
	// dir is the folder the run works in, and sandboxed whether it does so in
	// its project's sandbox (git_look.go).
	dir       string
	sandboxed bool
}

// needsStatusPath reports whether the observed agent state should be fed
// through the same path as a live status event. It is deliberately conservative
// so an unchanged steady state does not rewrite task/run rows every 20s.
func (r sweepRun) needsStatusPath(agent herdr.Agent) bool {
	if agent.AgentStatus != r.lastStatus {
		return true
	}
	if _, ts := mapAgentStatus(agent.AgentStatus); ts != r.taskStatus {
		// An idle agent maps to review; waiting is the same settled turn
		// with background work, which the transcript tailer owns.
		if !(ts == model.TaskReview && r.taskStatus == model.TaskWaiting) {
			return true
		}
	}
	// A parked initial prompt can only be delivered while the agent is idle or
	// done; for any other observation the existing event/dialog path owns it.
	return r.pendingInitial && (agent.AgentStatus == "idle" || agent.AgentStatus == "done")
}

func (o *Orchestrator) sweepLoop(ctx context.Context) {
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-o.sweepKick:
			o.sweep(ctx)
		case <-t.C:
			o.sweep(ctx)
			o.replaceStaleHost(ctx)
			o.sweepContainerGateways(ctx)
			o.startContainerSweep(ctx)
			o.startLeftoverSweep(ctx)
			o.sweepToolCalls(ctx)
			o.startTaskGitSweep(ctx)
			o.tellUntold(ctx)
		}
	}
}

// kickSweep has the sweep look for lost agents now.
func (o *Orchestrator) kickSweep() {
	select {
	case o.sweepKick <- struct{}{}:
	default:
	}
}

func (o *Orchestrator) sweep(ctx context.Context) {
	if o.client() == nil {
		return
	}
	// A runner that connects sweeps beside the loop, and the watches below
	// belong to one pass at a time.
	o.sweepMu.Lock()
	defer o.sweepMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, sweepPassTimeout)
	defer cancel()

	live := make(map[string]herdr.Agent)
	// listed holds the runtimes whose agents were read: "" for this
	// machine, a runner id for each connected runner. A run on any other
	// runtime is left alone this pass. A reconnecting client can be
	// mid-outage, and a runner can be away: neither may misclassify its
	// runs as gone.
	listed := make(map[string]bool)
	if agents, err := o.local().AgentList(ctx); err != nil {
		o.log.Debug("sweep: list agents", "err", err)
	} else {
		listed[""] = true
		for _, a := range agents {
			if a.PaneID != "" {
				live[a.PaneID] = a
			}
		}
	}
	remote, runners := o.runnerAgents(ctx)
	for id := range runners {
		listed[id] = true
	}
	for _, a := range remote {
		if a.PaneID != "" {
			live[a.PaneID] = a
		}
	}
	if len(listed) == 0 {
		return
	}
	away := o.listBridgeAgents(live)

	runs, missing := o.sweepSnapshotOn(ctx, live, listed)
	missing = slices.DeleteFunc(missing, func(r sweepRun) bool { return away[r.paneID] })
	for _, r := range runs {
		o.correctLiveRun(ctx, r, live[r.paneID])
	}
	for _, r := range missing {
		o.failMissingPane(ctx, r)
	}
	// Know each live local agent's pid before it can go, so an OOM kill of
	// it can be told from any other exit (agent_oom.go).
	o.trackAgents(ctx, runs)
	// An agent can also stay in its pane after the process it needs is
	// gone: an OpenCode TUI whose server was killed (agent_server.go). A
	// runner reads its own runs' processes.
	o.watchAgentServers(ctx, runs, time.Now())
	// Or be held at its memory_high, where the kernel only slows it down
	// (memory_held.go).
	o.watchMemory(ctx, runs, time.Now())
	// All of them together can be held at the task slice's memory.high
	// (taskslice.go).
	o.watchSlices(ctx, runs, time.Now())
	// An isolated agent can leave something in the repository that the Git
	// a person runs there would start (git_look.go).
	o.watchGit(ctx, runs)
}

// sweepSnapshot compares the in-memory active runs with herdr's live agents.
// Runs whose task has an in-flight start attempt are omitted from both the
// drift and missing-pane paths: the start goroutine owns attach/status and its
// run row can legitimately have no pane yet. If the attempt ends without
// attaching, the next sweep sees the run again and cleans it up.
//
// o.mu is taken here instead of calling startingFor (which locks) so the
// in-flight check and the active-run snapshot are atomic. Session-id writes
// stay under the lock so a full-row UpdateRun cannot race a transition and
// resurrect an ended run; churn is rare (once per attach).
func (o *Orchestrator) sweepSnapshot(ctx context.Context, live map[string]herdr.Agent) (runs, missing []sweepRun) {
	return o.sweepSnapshotOn(ctx, live, map[string]bool{"": true})
}

// sweepSnapshotOn is sweepSnapshot for the runtimes in listed ("" for this
// machine, else a runner id): a run on a runtime whose agents were not read
// is in neither list.
func (o *Orchestrator) sweepSnapshotOn(ctx context.Context, live map[string]herdr.Agent, listed map[string]bool) (runs, missing []sweepRun) {
	o.mu.Lock()
	defer o.mu.Unlock()

	var updates []model.Run
	for _, ar := range o.active {
		if _, starting := o.starting[ar.task.ID]; starting {
			continue
		}
		if ar.run.PaneID == "" {
			continue
		}
		if !listed[ar.run.RunnerID] {
			continue
		}
		agent, ok := live[ar.run.PaneID]
		if !ok {
			missing = append(missing, sweepRun{
				taskID:      ar.task.ID,
				runID:       ar.run.ID,
				paneID:      ar.run.PaneID,
				workspaceID: ar.run.WorkspaceID,
				agentKind:   ar.run.AgentKind,
				startedAt:   ar.run.StartedAt,
				runnerID:    ar.run.RunnerID,
			})
			continue
		}
		if sid := sessionID(agent); sid != "" && ar.run.AgentSessionID != sid {
			ar.run.AgentSessionID = sid
			updates = append(updates, ar.run)
		}
		runs = append(runs, sweepRun{
			taskID:         ar.task.ID,
			runID:          ar.run.ID,
			paneID:         ar.run.PaneID,
			workspaceID:    ar.run.WorkspaceID,
			lastStatus:     ar.lastStatus,
			taskStatus:     ar.task.Status,
			pendingInitial: ar.run.PromptDeliveryID == "" && ar.initialPrompt != "",
			agentKind:      ar.run.AgentKind,
			startedAt:      ar.run.StartedAt,
			runnerID:       ar.run.RunnerID,
			dir:            workspaceCwd(ar.task, ar.run),
			sandboxed:      ar.run.Sandbox != nil,
		})
	}
	for _, run := range updates {
		if err := o.st.UpdateRun(ctx, run); err != nil {
			o.log.Warn("sweep: update run", "run", run.ID, "err", err)
		}
	}
	return runs, missing
}

// correctLiveRun re-attaches drift correction for a pane herdr still reports.
// Re-subscribing is idempotent, so this repairs a Subscribe that failed in
// attach after herdr recovered. Status observations only take the transition
// path when something actually differs, or when a parked initial prompt can be
// delivered now.
func (o *Orchestrator) correctLiveRun(ctx context.Context, r sweepRun, agent herdr.Agent) {
	o.setLastStatus(r.taskID, r.runID, agent.AgentStatus)

	subCtx, cancel := context.WithTimeout(ctx, paneSubscribeTimeout)
	err := o.subscribePane(subCtx, r.taskID, r.runID, r.paneID)
	cancel()
	if err != nil {
		o.log.Debug("sweep: subscribe pane", "pane", r.paneID, "err", err)
	}

	if !r.needsStatusPath(agent) {
		// A dialog answered or changed in the terminal leaves the agent
		// blocked without a new status event: keep the shown options current.
		if agent.AgentStatus == "blocked" {
			o.refreshDialog(ctx, r.taskID, r.runID, r.paneID, false)
		}
		return
	}
	o.log.Debug("sweep: status drift", "task", r.taskID, "pane", r.paneID,
		"observed", agent.AgentStatus, "recorded", r.lastStatus, "task_status", r.taskStatus)
	o.onAgentStatus(ctx, herdr.AgentStatusEvent{
		PaneID:      r.paneID,
		WorkspaceID: agent.WorkspaceID,
		Agent:       agent.Agent,
		AgentStatus: agent.AgentStatus,
	})
}

// failMissingPane closes the run that owned a vanished pane. The workspace is
// closed before the transition drops the run from memory, and the transition
// itself unsubscribes the pane. canTransition still governs the task move: a
// conflict is logged, not forced.
//
// The reason is agent_exited, unless the kernel's OOM killer took a local
// agent itself: then it is agent_oom_killed with the kill's detail, and the
// kill is on the timeline as agent.oom_killed (agent_oom.go).
func (o *Orchestrator) failMissingPane(ctx context.Context, r sweepRun) {
	o.log.Warn("sweep: agent disappeared", "task", r.taskID, "pane", r.paneID)
	gone := map[string]any{"pane": r.paneID}
	if s := o.bridgeSession(r.paneID); s != nil {
		// It has no screen that would show how it ended.
		if _, err := s.state(); err != nil {
			gone["exit"] = err.Error()
		}
	}
	o.timeline(ctx, r.taskID, r.runID, "agent.disappeared", gone)
	if !o.markUsageLimitedFromScreen(ctx, r.taskID, r.runID, r.paneID, "screen") {
		o.markUsageLimitedFromStoredTranscript(ctx, r.taskID, r.runID, "transcript")
	}
	reason := "agent_exited"
	if r.runnerID == "" {
		if kill, ok := o.agentOOMKilled(ctx, r, time.Now()); ok {
			reason = "agent_oom_killed: " + kill.detail()
			o.log.Warn("sweep: agent OOM-killed", "task", r.taskID, "pane", r.paneID, "detail", kill.detail())
			o.timeline(ctx, r.taskID, r.runID, "agent.oom_killed", kill.payload(r.paneID))
		}
	}
	if r.workspaceID != "" {
		closeCtx, cancel := context.WithTimeout(ctx, workspaceCloseTimeout)
		o.closeWorkspace(closeCtx, r.workspaceID)
		cancel()
	}
	if err := o.transition(r.taskID, model.TaskFailed, model.RunEnded, reason); err != nil {
		o.log.Debug("sweep: transition", "task", r.taskID, "err", err)
	}
}
