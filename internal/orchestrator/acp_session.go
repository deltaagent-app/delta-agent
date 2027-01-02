package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"deltaagent.app/delta-agent/internal/acp"
	"deltaagent.app/delta-agent/internal/agentbridge"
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
	ctx, cancel := context.WithTimeout(ctx, bridgeCallTimeout)
	defer cancel()
	params := acp.SessionParams{Cwd: workspaceCwd(l.task, l.run), MCPServers: []json.RawMessage{}}
	method := acp.MethodSessionNew
	if l.run.Resumed {
		var info acp.InitializeResult
		_ = json.Unmarshal(c.State().Info, &info)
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
	if err := c.Call(ctx, method, params, nil); err != nil {
		var rpc *agentbridge.RPCError
		if errors.As(err, &rpc) && rpc.Code == acp.ErrCodeAuthRequired {
			return fmt.Errorf("%s is not signed in. Sign in with its own command where it runs, then retry (%s)", a.label, rpc.Message)
		}
		return fmt.Errorf("%s: %w", method, err)
	}
	return nil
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
