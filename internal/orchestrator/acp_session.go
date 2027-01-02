package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// acpBridged is a custom agent over the Agent Client Protocol
// (model.TransportACP). Such an agent has no terminal app to fall back to:
// its command speaks the protocol and nothing else.
//
// What the agent may do is up to its own configuration, as for every custom
// agent: it decides what it asks about, and Delta Agent offers it no files and
// no terminal of its own, which would be outside the run's isolation.
type acpBridged struct{ agentKind, label string }

func (a acpBridged) name() string { return a.label }
func (a acpBridged) kind() string { return a.agentKind }

// isACP reports whether kind is a custom agent that speaks ACP.
func (o *Orchestrator) isACP(kind string) bool {
	ca, ok := o.conf().CustomAgent(kind)
	return ok && ca.AdapterSpec().IsACP()
}

// canResume reports whether a later run of kind can go on with the session of
// run. A session of one protocol is not one of the other.
func (o *Orchestrator) canResume(kind string, run model.Run) bool {
	if o.isACP(kind) || run.Transport == model.TransportACP {
		return o.isACP(kind) && run.Transport == model.TransportACP && run.AgentSessionID != ""
	}
	return len(o.resumeArgsFor(kind, run.AgentSessionID)) > 0
}

// acpLogDir is where the bridge of a task's run keeps the log of its session
// on h: beside the task's wrapper, so that it goes when the task goes. "" for
// a run that does not use ACP.
func acpLogDir(h *host, run model.Run) string {
	if run.Transport != model.TransportACP {
		return ""
	}
	return filepath.Join(h.dataDir(), taskScopeRootName, fsSafe(run.TaskID), "acp")
}

func (a acpBridged) spec(args []string) (agentbridge.Spec, error) {
	return agentbridge.Spec{Agent: agentbridge.AgentACP, Name: a.label, Args: slices.Clone(args)}, nil
}

func (a acpBridged) open(ctx context.Context, s *bridgeSession, c *agentbridge.Client, l agentLaunch) error {
	err := a.openSession(ctx, s, c, l)
	if err == nil {
		return nil
	}
	// An agent may quote what it was given, and that holds the values of the
	// connections. The error is stored and sent on as it is.
	text := err.Error()
	if masked := s.o.maskerForTask(context.WithoutCancel(ctx), s.taskID).Mask(text); masked != text {
		return errors.New(masked)
	}
	return err
}

func (a acpBridged) openSession(ctx context.Context, s *bridgeSession, c *agentbridge.Client, l agentLaunch) error {
	ctx, cancel := context.WithTimeout(ctx, bridgeCallTimeout)
	defer cancel()
	var info acp.InitializeResult
	_ = json.Unmarshal(c.State().Info, &info)
	params := acp.SessionParams{Cwd: workspaceCwd(l.task, l.run)}
	method := acp.MethodSessionNew
	if l.run.Resumed {
		params.SessionID = l.run.AgentSessionID
		switch caps := info.AgentCapabilities; {
		case caps.SessionCapabilities.Resume != nil:
			method = acp.MethodSessionResume
		case caps.LoadSession:
			method = acp.MethodSessionLoad
		default:
			return fmt.Errorf("%s cannot open an earlier session", a.label)
		}
	}
	// Kept first: a server that takes over goes by the session, which the
	// bridge only has once it is open.
	if err := s.keep(ctx, c, bridgeKept{ACP: true}); err != nil {
		return err
	}
	params.MCPServers = a.connect(ctx, s.o, info.AgentCapabilities.MCPCapabilities, l)
	var opened acp.SessionResult
	if err := c.Call(ctx, method, params, &opened); err != nil {
		var rpc *agentbridge.RPCError
		if errors.As(err, &rpc) && rpc.Code == acp.ErrCodeAuthRequired {
			return fmt.Errorf("%s is not signed in. Sign in with its own command where it runs, then retry (%s)", a.label, rpc.Message)
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	return a.chooseModel(ctx, s, c, l, opened.ConfigOptions)
}

var (
	msgACPConnectionsSkipped = i18n.Define("server.status.acpConnectionsSkipped",
		"{agent} runs without the MCP {count, plural, one {connection} other {connections}} {names}: "+
			"it does not support {count, plural, one {its} other {their}} transport.",
		"Status line in a task's conversation when a custom agent starts. {agent} is the agent's name, {names} lists the connections' names, separated by commas. The transport is how an MCP server is reached: http or sse.")
	msgACPModelUnsupported = i18n.Define("server.status.acpModelUnsupported",
		"{agent} does not let Delta Agent choose its model, so it does not run on {model} but on the model of its own configuration.",
		"Status line in a task's conversation when a custom agent starts. {agent} is the agent's name, {model} the model id chosen for the task.")
	msgACPModelKept = i18n.Define("server.status.acpModelKept",
		"{agent} did not take the model {model}: the session goes on with {current}.",
		"Status line in a task's conversation when a custom agent resumes its session. {agent} is the agent's name, {model} the model id chosen for the task and {current} the model id the session had.")
)

// connect is the run's MCP connections as the agent takes them, without those
// whose transport it lacks. It records both. The values travel in the message
// that opens the session and nowhere else: over the bridge's private socket
// and the agent's stdin, which also reach into a container. The agent starts
// or calls the servers itself, so they are inside its isolation.
func (a acpBridged) connect(ctx context.Context, o *Orchestrator, caps acp.MCPCapabilities, l agentLaunch) []any {
	servers := []any{}
	rc := l.conns
	if len(rc.acp) == 0 {
		return servers
	}
	var without []string
	for _, c := range rc.acp {
		if (c.Transport == model.TransportHTTP && !caps.HTTP) || (c.Transport == model.TransportSSE && !caps.SSE) {
			rc.skip(c.Name, a.label+" has no "+c.Transport+" transport")
			without = append(without, c.Name)
			continue
		}
		if c.Transport == model.TransportStdio {
			servers = append(servers, acp.StdioServer{Name: c.Name, Command: c.Command, Args: nonNilArgs(c.Args), Env: acpValues(c.Env)})
		} else {
			servers = append(servers, acp.RemoteServer{Type: c.Transport, Name: c.Name, URL: c.URL, Headers: acpValues(c.Headers)})
		}
		rc.loaded = append(rc.loaded, c.Name)
		if c.AutoApproveTools {
			rc.skip(c.Name, "loaded without auto-approved tools: the agent's own configuration says when it asks")
		}
	}
	o.recordConnections(ctx, l.task, l.run, rc)
	if len(without) > 0 {
		o.appendRunStatus(ctx, l.task.ID, l.run.ID, msgACPConnectionsSkipped, i18n.Args{
			"agent": a.label, "count": len(without), "names": strings.Join(without, ", "),
		})
	}
	return servers
}

func acpValues(m map[string]string) []acp.NameValue {
	out := make([]acp.NameValue, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, acp.NameValue{Name: k, Value: m[k]})
	}
	return out
}

// chooseModel has the session that just opened use the task's model. An agent
// that lists no models keeps its own, and the conversation says so. One that
// does not take this model fails a new session, as nothing is lost yet; a
// resumed one goes on with the model it had.
func (a acpBridged) chooseModel(ctx context.Context, s *bridgeSession, c *agentbridge.Client, l agentLaunch, options []acp.ConfigOption) error {
	want := l.task.AgentModel
	if want == "" {
		return nil
	}
	ca, _ := s.o.conf().CustomAgent(a.agentKind)
	// The command line named the model already, maybe in other words than the
	// protocol's.
	byFlag := ca.AdapterSpec().Launch.ModelFlag != ""
	opt := acp.ModelOption(options)
	if opt == nil {
		if !byFlag {
			s.o.appendRunStatus(ctx, l.task.ID, l.run.ID, msgACPModelUnsupported, i18n.Args{"agent": a.label, "model": want})
		}
		return nil
	}
	current := opt.Current()
	if current == want {
		return nil
	}
	values := opt.Values()
	var refused error
	if len(values) > 0 && !slices.Contains(values, want) {
		if byFlag {
			return nil
		}
		refused = fmt.Errorf("%s does not offer the model %s. It offers %s", a.label, want, acpModelList(values))
	} else {
		err := c.Call(ctx, acp.MethodSessionSetOption, acp.SetOptionParams{SessionID: c.State().Thread, ConfigID: opt.ID, Value: want}, nil)
		var rpc *agentbridge.RPCError
		if err == nil {
			return nil
		}
		if !errors.As(err, &rpc) || rpc.Code == agentbridge.CodeExited {
			return fmt.Errorf("%s: %w", acp.MethodSessionSetOption, err)
		}
		refused = fmt.Errorf("%s refused the model %s: %w", a.label, want, err)
	}
	if !l.run.Resumed {
		return refused
	}
	s.o.appendRunStatus(ctx, l.task.ID, l.run.ID, msgACPModelKept, i18n.Args{"agent": a.label, "model": want, "current": current})
	return nil
}

// maxACPModelsNamed is how many models an error lists.
const maxACPModelsNamed = 20

func acpModelList(values []string) string {
	more := ""
	if n := len(values) - maxACPModelsNamed; n > 0 {
		values, more = values[:maxACPModelsNamed], fmt.Sprintf(" and %d more", n)
	}
	return strings.Join(values, ", ") + more
}

func (a acpBridged) ask(req agentbridge.Request, _ *askPages) *agentAsk {
	var p acp.PermissionParams
	if req.Method != acp.MethodRequestPermission || json.Unmarshal(req.Params, &p) != nil {
		return nil
	}
	call := p.ToolCall
	if len(req.Call) > 0 && json.Unmarshal(req.Call, &call) != nil {
		return nil
	}
	d := prompt.FromACPPermission(call, p.Options)
	if d == nil {
		return nil
	}
	ask := &agentAsk{id: req.ID, dialog: *d, cancel: askReply{interrupt: true}}
	for i := range p.Options {
		ask.choices = append(ask.choices, askReply{result: acp.PermissionResult{Outcome: prompt.ResolveACPPermissionOutcome(p.Options, i)}})
	}
	ask.dialog.ID = ask.fingerprint(req)
	return ask
}

func (acpBridged) send(ctx context.Context, _ *bridgeSession, c *agentbridge.Client, text string) error {
	return c.Call(ctx, agentbridge.MethodUser, agentbridge.UserMessage{ID: newSessionUUID(), Text: text}, nil)
}

func (acpBridged) interrupt(ctx context.Context, c *agentbridge.Client, st agentbridge.State) error {
	if st.Turn == "" {
		return nil
	}
	return c.Call(ctx, acp.MethodSessionCancel, nil, nil)
}

func (acpBridged) limited(st agentbridge.State) bool {
	return st.Last != nil && isUsageLimitText(st.Last.Error)
}

func (acpBridged) noted(context.Context, *bridgeSession, agentbridge.State) {}
