package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
)

// agentRoute is how the orchestrator drives a run's agent. terminalRoute
// types into the agent's terminal app and reads its screen; bridgeRoute
// exchanges structured messages with it (bridge_session.go). Run.Transport names a run's route
// for as long as it lives, and a run never changes to the other.
//
// A target is the agent's name or its pane id, as everywhere else.
type agentRoute interface {
	// start starts the agent in its pane, on the session of the run it
	// resumes when the arguments name one. waitAgentReady tells when it can
	// take a prompt.
	start(ctx context.Context, l agentLaunch) (*herdr.Agent, error)
	// status is the agent as it is now. agentGone tells from the error that
	// it ended.
	status(ctx context.Context, target string) (*herdr.Agent, error)
	// send gives the agent a prompt and returns once it waits for a person
	// again: its turn ended, or it asks something.
	send(ctx context.Context, target, text string) error
	// dialog is what the agent asks, nil for nothing, with the text shown
	// where the dialog itself cannot be.
	dialog(ctx context.Context, la liveAgent) (*model.Dialog, string, error)
	// answer gives d the answer and returns what was chosen, in words, and d
	// as it was just before, nil when it did not change.
	answer(ctx context.Context, la liveAgent, d *model.Dialog, ans DialogAnswer) (string, *model.Dialog, error)
	// interrupt ends the running turn; the agent stays.
	interrupt(ctx context.Context, target, kind string) error
}

// agentLaunch is what a route starts an agent from.
type agentLaunch struct {
	task   model.Task
	run    model.Run
	host   *host
	scope  *taskScope
	params herdr.AgentStartParams
	// conns is what the run loads. An ACP agent gets its MCP servers from it.
	conns runConnections
	// planUsage has a Claude run report its account's plan usage.
	planUsage bool
	// ownSignIn: the run uses the machine's own sign-in, not a held one.
	ownSignIn bool
}

// routeOf is the route a run uses.
func (o *Orchestrator) routeOf(transport string) agentRoute {
	if transport != "" {
		return bridgeRoute{o}
	}
	return terminalRoute{o}
}

// routeTo is the route of the live agent at target.
func (o *Orchestrator) routeTo(target string) agentRoute {
	if o.bridgeSession(target) != nil {
		return bridgeRoute{o}
	}
	return terminalRoute{o}
}

// terminalRoute drives an agent through its terminal app, on this machine or
// on a runner.
type terminalRoute struct{ o *Orchestrator }

func (r terminalRoute) start(ctx context.Context, l agentLaunch) (*herdr.Agent, error) {
	return r.o.startAgent(ctx, l.params)
}

func (r terminalRoute) status(ctx context.Context, target string) (*herdr.Agent, error) {
	return r.o.client().AgentGet(ctx, target)
}

func (r terminalRoute) send(ctx context.Context, target, text string) error {
	return r.o.promptWhenNamed(ctx, herdr.AgentPromptParams{
		Target: target,
		Text:   text,
		Wait: &herdr.PromptWait{
			Until:     []string{"idle", "done", "blocked"},
			TimeoutMS: int(turnTimeout / time.Millisecond),
		},
	})
}

func (r terminalRoute) dialog(ctx context.Context, la liveAgent) (*model.Dialog, string, error) {
	return r.o.readScreenDialog(ctx, la)
}

func (r terminalRoute) answer(ctx context.Context, la liveAgent, d *model.Dialog, ans DialogAnswer) (string, *model.Dialog, error) {
	return r.o.performAnswer(ctx, la, d, ans)
}

func (r terminalRoute) interrupt(ctx context.Context, target, kind string) error {
	return r.o.client().AgentSendKeys(ctx, target, interruptKeys(kind))
}
