package orchestrator

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// An OpenCode run's agent is two processes: the TUI Delta Agent starts in the
// pane (`opencode --standalone --session …`) and the server that TUI starts
// as its own child (`opencode serve --stdio --port 0`), which holds the
// session and runs the tools. When that server dies the TUI shows
// "Connection lost… Reconnecting to the server automatically." for good: it
// never reconnects and never exits, herdr keeps reporting it working, and the
// run stayed running with no error. On 2 Dec 2026 a global OOM kill took two
// servers that way; one of the runs was an automation task whose schedule
// then skipped every occurrence for more than a day.
//
// The sweep therefore watches each OpenCode run's server. It finds the TUI's
// pid through pane.process_info once and the server among the TUI's own
// children (/proc/<pid>/task/*/children) on every pass. A server seen earlier
// and missing for agentServerLostAfter ends the run as agent_server_lost.
// With no server process to go by (no process information, OpenCode without
// --standalone, or a server that was already gone when this process started
// watching, such as after a Delta Agent restart) the TUI's own notice decides:
// shown for agentServerScreenLostAfter, the run ends the same way. A live
// server always wins over the screen. A child the OOM killer takes (a build,
// Whisper, opencode-pty) is not the server and changes nothing.
//
// The check only reads: it never signals a process. Ending the run closes its
// workspace, which ends the TUI and the task scope with it, and the task can
// be retried, which resumes the session in a fresh TUI and server.
//
// A run on a remote runner is watched the same way: its terminal
// host names the pane's processes, and the runner reads its own /proc with
// the same code (agentproc.LookServer, runnerapi.PathAgentServer), one call
// a pass while the TUI is the one seen before. The decision, its timers and
// the run's end stay here. A runner of an older build is judged by the
// screen alone.

var (
	// agentServerLostAfter is how long a server seen earlier may be missing
	// before the run ends. OpenCode never starts a second one; the wait only
	// keeps one pass from deciding alone.
	agentServerLostAfter = 30 * time.Second
	// agentServerScreenLostAfter is how long the TUI may show its
	// "Connection lost" notice, with no server process seen, before the run
	// ends. A TUI whose standalone server is still starting shows it for a
	// few seconds, and one talking to a shared `opencode serve --service`
	// that restarts reconnects on its own.
	agentServerScreenLostAfter = 3 * time.Minute
	// agentProcRoot and agentCgroupRoot are /proc and the cgroup2 mount; a
	// test points them at a fake tree.
	agentProcRoot   = agentproc.Root
	agentCgroupRoot = agentproc.CgroupRoot
)

// agentServerLookTimeout bounds one look at a runner's agent processes.
const agentServerLookTimeout = 5 * time.Second

// agentServerCommand is the subcommand an agent kind starts its own server
// with, as a direct child of the agent: "serve" for OpenCode. Other agents
// have no such server and are not watched.
func agentServerCommand(kind string) string {
	if kind == transcript.AgentOpenCode {
		return "serve"
	}
	return ""
}

// serverWatch is the sweep's view of one run's agent server. Only the sweep
// goroutine touches it.
type serverWatch struct {
	runID string
	// agentPID is the TUI's pid, agentStart its start time (field 22 of
	// /proc/<pid>/stat), which tells a reused pid from the TUI.
	agentPID   int
	agentStart string
	// serverPID is the server last seen, 0 before the first sighting.
	serverPID int
	// missingSince is when the server seen earlier was first missed.
	missingSince time.Time
	// screenSince is when the TUI's "Connection lost" notice was first seen
	// with no server process to say otherwise.
	screenSince time.Time
}

// serverLoss is why a run's agent server counts as gone.
type serverLoss struct {
	// evidence is "process" (the server left the TUI's children) or
	// "screen" (the TUI's notice stayed up).
	evidence  string
	agentPID  int
	serverPID int
	since     time.Time
	// oomKills is the task scope's memory.events oom_kill count, -1 when it
	// could not be read.
	oomKills int
}

// detail is the reason's text after "agent_server_lost: ".
func (l serverLoss) detail() string {
	var b strings.Builder
	switch l.evidence {
	case "process":
		fmt.Fprintf(&b, "opencode serve (pid %d) is gone and its TUI (pid %d) waits for it", l.serverPID, l.agentPID)
	default:
		fmt.Fprintf(&b, "OpenCode has shown \"Connection lost\" since %s UTC", l.since.UTC().Format("15:04:05"))
		if l.agentPID > 0 {
			fmt.Fprintf(&b, " and its TUI (pid %d) has no server", l.agentPID)
		}
	}
	switch {
	case l.oomKills == 1:
		b.WriteString("; the task scope recorded 1 OOM kill")
	case l.oomKills > 1:
		fmt.Fprintf(&b, "; the task scope recorded %d OOM kills", l.oomKills)
	}
	return b.String()
}

// serverProbe is how the watch looks at a pane: herdr's process information
// and the visible screen. A test supplies its own.
type serverProbe struct {
	processInfo func(ctx context.Context, paneID string) (herdr.ProcessInfo, error)
	screen      func(ctx context.Context, paneID string) (string, error)
}

// defaultServerProbe asks herdr.
func (o *Orchestrator) defaultServerProbe() serverProbe {
	return serverProbe{
		processInfo: func(ctx context.Context, paneID string) (herdr.ProcessInfo, error) {
			ctx, cancel := context.WithTimeout(ctx, agentStatusReadTimeout)
			defer cancel()
			info, err := o.client().PaneProcessInfo(ctx, paneID)
			if err != nil || info == nil {
				return herdr.ProcessInfo{}, err
			}
			return *info, nil
		},
		screen: o.readVisible,
	}
}

// paneProbe is the probe the sweep's watches use: the test's, or the
// runtime's. false when there is neither.
func (o *Orchestrator) paneProbe() (serverProbe, bool) {
	if o.serverProbe.processInfo != nil && o.serverProbe.screen != nil {
		return o.serverProbe, true
	}
	if o.client() == nil {
		return serverProbe{}, false
	}
	return o.defaultServerProbe(), true
}

// watchAgentServers checks the agent server of every live run that has one
// and ends the runs whose server is gone. runs is the sweep's snapshot.
func (o *Orchestrator) watchAgentServers(ctx context.Context, runs []sweepRun, now time.Time) {
	probe, ok := o.paneProbe()
	if !ok {
		return
	}
	if o.serverWatches == nil {
		o.serverWatches = make(map[string]*serverWatch)
	}
	watched := make(map[string]bool, len(runs))
	for _, r := range runs {
		cmd := agentServerCommand(r.agentKind)
		if cmd == "" {
			continue
		}
		if _, custom := o.conf().CustomAgent(r.agentKind); custom {
			continue
		}
		watched[r.taskID] = true
		w := o.serverWatches[r.taskID]
		if w == nil || w.runID != r.runID {
			w = &serverWatch{runID: r.runID}
			o.serverWatches[r.taskID] = w
		}
		if r.runnerID == "" && w.agentPID == 0 {
			// The agent tracker (agent_oom.go) already asked the runtime for
			// this local run's TUI: start from its answer instead of asking
			// again.
			if a := o.agentProcs[r.taskID]; a != nil && a.runID == r.runID && a.pid > 0 {
				w.agentPID, w.agentStart = a.pid, a.start
			}
		}
		binary := filepath.Base(o.agentBinary(r.agentKind))
		var look agentproc.ServerLook
		if r.runnerID == "" {
			look = lookAgentServer(ctx, probe, r.paneID, binary, cmd, w)
		} else {
			rc := o.runnerConn(r.runnerID)
			if rc == nil {
				// Away since the snapshot: its runs wait for it.
				continue
			}
			look = lookRunnerAgentServer(ctx, rc, probe, r.paneID, binary, cmd, w)
		}
		if loss, lost := judgeAgentServer(ctx, probe, r.paneID, look, w, now); lost {
			delete(o.serverWatches, r.taskID)
			o.failServerLost(ctx, r, loss)
		}
	}
	for id := range o.serverWatches {
		if !watched[id] {
			delete(o.serverWatches, id)
		}
	}
}

// checkAgentServer updates w from one look at the pane on this machine and
// reports whether the run's server counts as gone. binary is the agent's
// executable name and cmd the subcommand its server runs with.
func checkAgentServer(ctx context.Context, probe serverProbe, paneID, binary, cmd string, w *serverWatch, now time.Time) (serverLoss, bool) {
	return judgeAgentServer(ctx, probe, paneID, lookAgentServer(ctx, probe, paneID, binary, cmd, w), w, now)
}

// lookAgentServer looks at the agent in paneID on this machine and its
// server: the TUI w watches while that process still runs, otherwise the
// one herdr's process information names. w follows the TUI found.
func lookAgentServer(ctx context.Context, probe serverProbe, paneID, binary, cmd string, w *serverWatch) agentproc.ServerLook {
	l := agentproc.LookServer(agentProcRoot, agentCgroupRoot, w.agentPID, w.agentStart, nil, binary, cmd)
	if l.NeedPane {
		info, err := probe.processInfo(ctx, paneID)
		if err != nil {
			return agentproc.ServerLook{OOMKills: -1}
		}
		l = agentproc.LookServer(agentProcRoot, agentCgroupRoot, 0, "", &info, binary, cmd)
	}
	w.follow(l)
	return l
}

// lookRunnerAgentServer is lookAgentServer for a pane on runner rc: the
// runner reads its own processes. A runner without the operation, or one
// that does not answer, gives no look, so the screen decides.
func lookRunnerAgentServer(ctx context.Context, rc *runnerConn, probe serverProbe, paneID, binary, cmd string, w *serverWatch) agentproc.ServerLook {
	none := agentproc.ServerLook{OOMKills: -1}
	if !rc.hello.Has(runnerapi.FeatureUpkeep) {
		return none
	}
	req := runnerapi.AgentServerRequest{AgentPID: w.agentPID, AgentStart: w.agentStart, Binary: binary, Cmd: cmd}
	var out runnerapi.AgentServerResponse
	if err := rc.callWithin(ctx, agentServerLookTimeout, runnerapi.PathAgentServer, req, &out); err != nil {
		return none
	}
	if out.NeedPane {
		info, err := probe.processInfo(ctx, paneID)
		if err != nil {
			return none
		}
		req.AgentPID, req.AgentStart = 0, ""
		req.Pane = &runnerapi.PaneProcesses{PGID: info.ForegroundPGID, Processes: []runnerapi.PaneProcess{}}
		for _, p := range info.ForegroundProcesses {
			req.Pane.Processes = append(req.Pane.Processes, runnerapi.PaneProcess{PID: p.PID, Argv: p.Argv})
		}
		out = runnerapi.AgentServerResponse{}
		if err := rc.callWithin(ctx, agentServerLookTimeout, runnerapi.PathAgentServer, req, &out); err != nil || out.NeedPane {
			return none
		}
	}
	l := agentproc.ServerLook{
		Agent: out.AgentPID, AgentStart: out.AgentStart, ChildrenRead: out.ChildrenRead,
		Server: out.ServerPID, OOMKills: out.OOMKills,
	}
	w.follow(l)
	return l
}

// follow keeps w on the TUI a look found. Another TUI than the one watched
// before forgets what was seen of the old one's server.
func (w *serverWatch) follow(l agentproc.ServerLook) {
	if l.Agent == 0 {
		return
	}
	if l.Agent != w.agentPID {
		w.serverPID, w.missingSince = 0, time.Time{}
	}
	w.agentPID, w.agentStart = l.Agent, l.AgentStart
}

// judgeAgentServer updates w from a look at the run's processes and reports
// whether its server counts as gone: missing for agentServerLostAfter after
// it was seen, or, with no server process to go by, the TUI's notice on the
// screen for agentServerScreenLostAfter.
func judgeAgentServer(ctx context.Context, probe serverProbe, paneID string, l agentproc.ServerLook, w *serverWatch, now time.Time) (serverLoss, bool) {
	if l.Agent > 0 && l.ChildrenRead {
		if l.Server > 0 {
			w.serverPID, w.missingSince, w.screenSince = l.Server, time.Time{}, time.Time{}
			return serverLoss{}, false
		}
		if w.serverPID > 0 {
			if w.missingSince.IsZero() {
				w.missingSince = now
			}
			if now.Sub(w.missingSince) < agentServerLostAfter {
				return serverLoss{}, false
			}
			return serverLoss{
				evidence: "process", agentPID: l.Agent, serverPID: w.serverPID,
				since: w.missingSince, oomKills: l.OOMKills,
			}, true
		}
	}
	// No server process to go by: the TUI's own notice decides.
	raw, err := probe.screen(ctx, paneID)
	if err != nil {
		return serverLoss{}, false
	}
	if !prompt.OpenCodeServerLost(raw) {
		w.screenSince = time.Time{}
		return serverLoss{}, false
	}
	if w.screenSince.IsZero() {
		w.screenSince = now
	}
	if now.Sub(w.screenSince) < agentServerScreenLostAfter {
		return serverLoss{}, false
	}
	oom := -1
	if l.Agent > 0 {
		oom = l.OOMKills
	}
	return serverLoss{evidence: "screen", agentPID: l.Agent, since: w.screenSince, oomKills: oom}, true
}

// findAgentPID is the pid of the agent's TUI in paneID on this machine, from
// w when that process still runs, otherwise from herdr's process
// information (agentproc.FindAgent). 0 when there is none.
func findAgentPID(ctx context.Context, probe serverProbe, paneID, binary, cmd string, w *serverWatch) int {
	return lookAgentServer(ctx, probe, paneID, binary, cmd, w).Agent
}

// findServer is the child in children that runs binary with cmd as its
// first argument, or 0.
func findServer(children []int, binary, cmd string) int {
	return agentproc.FindServer(agentProcRoot, children, binary, cmd)
}

// procChildren lists pid's direct children (agentproc.Children).
func procChildren(pid int) ([]int, error) {
	return agentproc.Children(agentProcRoot, pid)
}

// failServerLost ends a run whose agent server is gone: a timeline event with
// the evidence, the failure with its notification, then the workspace, which
// ends the waiting TUI and its task scope. The transition is guarded by the
// run id, so a run that a stop or retry replaced since the snapshot is left
// alone.
func (o *Orchestrator) failServerLost(ctx context.Context, r sweepRun, loss serverLoss) {
	if !o.runStillActive(r.taskID, r.runID) {
		return
	}
	detail := loss.detail()
	o.log.Warn("sweep: agent server lost", "task", r.taskID, "pane", r.paneID, "detail", detail)
	payload := map[string]any{
		"pane":     r.paneID,
		"evidence": loss.evidence,
		"since":    loss.since.UTC().Format(time.RFC3339),
	}
	if loss.agentPID > 0 {
		payload["agent_pid"] = loss.agentPID
	}
	if loss.serverPID > 0 {
		payload["server_pid"] = loss.serverPID
	}
	if loss.oomKills >= 0 {
		payload["oom_kills"] = loss.oomKills
	}
	o.timeline(ctx, r.taskID, r.runID, "agent.server_lost", payload)
	err := o.transitionIf(r.taskID, model.TaskFailed, model.RunEnded, "agent_server_lost: "+detail,
		func(ar *activeRun) bool { return ar.run.ID == r.runID })
	if err != nil {
		o.log.Debug("sweep: agent server lost: transition", "task", r.taskID, "err", err)
		return
	}
	if r.workspaceID != "" {
		closeCtx, cancel := context.WithTimeout(ctx, workspaceCloseTimeout)
		o.closeWorkspace(closeCtx, r.workspaceID)
		cancel()
	}
}

// runStillActive reports whether runID is still taskID's live run.
func (o *Orchestrator) runStillActive(taskID, runID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.run.ID == runID
}
