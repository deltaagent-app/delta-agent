package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The MCP servers an OpenCode run has configured. OpenCode logs a
// call of a server set to "codemode": false under the name its approval
// shows, "<server>_<tool>", so neither the screen nor the log says where the
// server ends. OpenCode's own server knows: its /api/mcp (mcp.list) lists
// every server configured for a directory, whatever its state, whether the
// config, a plugin or an integration added it, and only such a server can
// expose a tool directly (one a client attaches is always reached from an
// execute script). transcript.SplitOpenCodeTool splits the name by them.
// Verified against OpenCode 2.3.0.
//
// The list has to be the run's own. Delta Agent starts OpenCode with a private
// server (`opencode --standalone`, for the task scope and for a permission
// mode's OPENCODE_CONFIG_CONTENT), which `opencode api` never reaches: that
// asks the background service, whose environment and runtime changes may
// differ from the run's. So the server the run's TUI started is asked:
// `opencode serve --stdio --port 0`, its child, found as the lost-server
// sweep finds it (findAgentPID, findServer). It listens on one loopback
// port of Delta Agent's own network namespace, and the TUI hands it the
// password it accepts in its environment (OPENCODE_PASSWORD). Delta Agent
// reads both from /proc for this one request; the password is never kept,
// logged or put in argv.
//
// Anything else leaves the call unsplit and its dialog to a person: a run
// in a container or as the agent user (whose server Delta Agent cannot read),
// a TUI on the background service or a --server of its own, a server
// without exactly one loopback listener, an answer for another directory.

// opencodeMCPTimeout bounds one look-up of a run's MCP servers: finding its
// server through the terminal backend and asking it.
const opencodeMCPTimeout = agentproc.MCPTimeout

// opencodeMCPServersFunc lists the MCP servers OpenCode has configured for
// dir in the run whose log is src, named as OpenCode's server lists them.
type opencodeMCPServersFunc func(ctx context.Context, src runLog, dir string) ([]string, error)

// opencodeMCPServers lists the MCP servers OpenCode has configured for dir,
// asking the run's own OpenCode server.
func (o *Orchestrator) opencodeMCPServers(ctx context.Context, src runLog, dir string) ([]string, error) {
	if o.opencodeMCPList != nil {
		return o.opencodeMCPList(ctx, src, dir)
	}
	if src.runner != "" {
		return o.opencodeMCPServersOnRunner(ctx, src, dir)
	}
	pid, err := o.opencodeRunServer(ctx, src)
	if err != nil {
		return nil, err
	}
	ep, err := opencodeServerEndpoint(pid)
	if err != nil {
		return nil, err
	}
	return agentproc.ListOpenCodeMCP(ctx, ep, dir)
}

// opencodeServerReadable fails for a run whose private OpenCode server
// Delta Agent cannot read, on this machine or a runner: another agent, a run
// without a pane, a container's, a custom agent's.
func (o *Orchestrator) opencodeServerReadable(src runLog) error {
	switch {
	case src.kind != transcript.AgentOpenCode:
		return fmt.Errorf("a %s run has no OpenCode server", src.kind)
	case src.pane == "":
		return errors.New("the run has no pane")
	case src.boxed:
		return errors.New("the run's OpenCode server runs in the sandbox")
	case o.containerEnabled():
		return errors.New("the run's OpenCode server runs in a container")
	}
	if _, custom := o.conf().CustomAgent(src.kind); custom {
		return errors.New("a custom agent's server is not known")
	}
	return nil
}

// runProbe is how the processes in a run's pane are found: the test's, or
// the terminal backend's (which reaches a runner's through the router).
func (o *Orchestrator) runProbe() (serverProbe, error) {
	probe := o.serverProbe
	if probe.processInfo == nil {
		if o.client() == nil {
			return probe, errors.New("no terminal backend to find the agent in")
		}
		probe = o.defaultServerProbe()
	}
	return probe, nil
}

// opencodeMCPServersOnRunner is opencodeMCPServers for a run on a runner:
// the runner's terminal host names the processes in the run's pane, and the
// runner reads the server among them and asks it.
func (o *Orchestrator) opencodeMCPServersOnRunner(ctx context.Context, src runLog, dir string) ([]string, error) {
	if err := o.opencodeServerReadable(src); err != nil {
		return nil, err
	}
	if strings.TrimSpace(o.conf().AgentUser.Name) != "" {
		return nil, errors.New("the run's OpenCode server runs as the agent user")
	}
	rc, err := o.runnerFor(src.runner)
	if err != nil {
		return nil, err
	}
	if rc.facts == nil {
		return nil, errors.New("the runner is of an older build")
	}
	probe, err := o.runProbe()
	if err != nil {
		return nil, err
	}
	info, err := probe.processInfo(ctx, src.pane)
	if err != nil {
		return nil, fmt.Errorf("read the processes of the run's pane: %w", err)
	}
	req := runnerapi.OpenCodeMCPRequest{
		PGID:   info.ForegroundPGID,
		Binary: filepath.Base(o.agentBinary(src.kind)),
		Cmd:    agentServerCommand(src.kind),
		Dir:    dir,
	}
	for _, p := range info.ForegroundProcesses {
		req.Processes = append(req.Processes, runnerapi.PaneProcess{PID: p.PID, Argv: p.Argv})
	}
	var out runnerapi.OpenCodeMCPResponse
	if err := rc.callWithin(ctx, opencodeMCPTimeout, runnerapi.PathOpenCodeMCP, req, &out); err != nil {
		return nil, err
	}
	return out.Servers, nil
}

// opencodeRunServer is the pid of the private server the run's OpenCode TUI
// started as its child.
func (o *Orchestrator) opencodeRunServer(ctx context.Context, src runLog) (int, error) {
	if err := o.opencodeServerReadable(src); err != nil {
		return 0, err
	}
	if id, err := o.agentUser(); err != nil || id != nil {
		return 0, errors.New("the run's OpenCode server runs as the agent user")
	}
	probe, err := o.runProbe()
	if err != nil {
		return 0, err
	}
	binary := filepath.Base(o.agentBinary(src.kind))
	cmd := agentServerCommand(src.kind)
	tui := findAgentPID(ctx, probe, src.pane, binary, cmd, &serverWatch{})
	if tui == 0 {
		return 0, errors.New("no OpenCode TUI found in the run's pane")
	}
	children, err := procChildren(tui)
	if err != nil {
		return 0, fmt.Errorf("read the children of the OpenCode TUI (pid %d): %w", tui, err)
	}
	server := findServer(children, binary, cmd)
	if server == 0 {
		return 0, fmt.Errorf("the OpenCode TUI (pid %d) runs no server of its own", tui)
	}
	return server, nil
}

// opencodeServerEndpoint reads how the OpenCode server pid on this machine
// is reached (agentproc.ServerEndpoint).
func opencodeServerEndpoint(pid int) (agentproc.Endpoint, error) {
	return agentproc.ServerEndpoint(agentProcRoot, pid)
}
