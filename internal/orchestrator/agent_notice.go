package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// An agent's own one-time warnings. Claude Code asks once per home whether the
// person accepts what skipping its permission checks means, so a task with a
// home of its own would stop there on every Full auto start. An admin accepts
// it once for the server instead; no agent can (the route is a human gate).

// claudeSkipWarning is the setting Claude Code stores the answer in.
const claudeSkipWarning = "skipDangerousModePermissionPrompt"

// agentNotices are the warnings an admin can accept, by id, with the agent
// that shows each.
var agentNotices = []model.AgentNotice{
	{ID: model.NoticeClaudeSkipPermissions, Agent: transcript.AgentClaude},
}

// AgentNotices lists the warnings with who accepted each.
func (o *Orchestrator) AgentNotices(ctx context.Context) ([]model.AgentNotice, error) {
	out := make([]model.AgentNotice, 0, len(agentNotices))
	for _, n := range agentNotices {
		got, err := o.agentNotice(ctx, n)
		if err != nil {
			return nil, err
		}
		out = append(out, *got)
	}
	return out, nil
}

// agentNotice is n with its acceptance, if any.
func (o *Orchestrator) agentNotice(ctx context.Context, n model.AgentNotice) (*model.AgentNotice, error) {
	got, err := o.st.AgentNotice(ctx, n.ID)
	if errors.Is(err, store.ErrNotFound) {
		return &n, nil
	}
	if err != nil {
		return nil, err
	}
	got.Agent = n.Agent
	return got, nil
}

// SetAgentNotice accepts a warning for the server in the name of the person
// who asks, or takes the acceptance back. Accepting it again keeps the first
// answer.
func (o *Orchestrator) SetAgentNotice(ctx context.Context, id string, accepted bool) (*model.AgentNotice, error) {
	for _, n := range agentNotices {
		if n.ID != id {
			continue
		}
		who, _ := model.ActorFrom(ctx)
		who.ID, who.Name = cmp.Or(who.ID, model.ActorOperator), cmp.Or(who.Name, model.OperatorActorName)
		var err error
		if accepted {
			now := time.Now().UTC()
			err = o.st.AcceptAgentNotice(ctx, model.AgentNotice{ID: id, AcceptedByID: who.ID, AcceptedBy: who.Name, AcceptedAt: &now})
		} else {
			err = o.st.WithdrawAgentNotice(ctx, id)
		}
		if err != nil {
			return nil, err
		}
		o.log.Info("agent notice answered for the server", "notice", id, "accepted", accepted, "by", who.ID)
		return o.agentNotice(ctx, n)
	}
	return nil, fmt.Errorf("%w: agent notice %s", ErrNotFound, id)
}

// skipsClaudeWarning reports whether run starts without Claude Code's warning:
// it has a home in the sandbox, where nobody accepted it, and an admin accepted
// it for the server.
func (o *Orchestrator) skipsClaudeWarning(ctx context.Context, run model.Run) bool {
	if run.AgentKind != transcript.AgentClaude || !run.Sandbox.ApartHome() {
		return false
	}
	_, err := o.st.AgentNotice(ctx, model.NoticeClaudeSkipPermissions)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		o.log.Warn("read whether claude's warning was accepted", "run", run.ID, "err", err)
	}
	return err == nil
}
