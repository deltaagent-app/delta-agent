package orchestrator

import (
	"context"
	"fmt"

	"deltaagent.app/delta-agent/internal/model"
)

// Whether an Agent thread is unread is apart from its state (thread_state.go):
// reading one ends no reason to need the person.

// ReadThread records that the owner has the thread open in a visible window and
// saw it up to the message seq. opened says they just opened it, which alone
// takes off a mark they made themselves. Repeating it is safe.
func (o *Orchestrator) ReadThread(ctx context.Context, owner, id string, seq int64, opened bool) (*model.AgentThread, error) {
	if seq < 0 {
		return nil, fmt.Errorf("%w: seq must not be negative", ErrInvalid)
	}
	changed, err := o.st.ReadThread(ctx, owner, id, seq, opened)
	return o.threadAfterRead(ctx, owner, id, changed, err)
}

// UnreadThread marks a thread of the owner as unread again. Repeating it is safe.
func (o *Orchestrator) UnreadThread(ctx context.Context, owner, id string) (*model.AgentThread, error) {
	changed, err := o.st.UnreadThread(ctx, owner, id)
	return o.threadAfterRead(ctx, owner, id, changed, err)
}

func (o *Orchestrator) threadAfterRead(ctx context.Context, owner, id string, changed bool, err error) (*model.AgentThread, error) {
	if err := o.threadChanged(owner, id, changed, err); err != nil {
		return nil, err
	}
	t, err := o.st.GetThreadSummary(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	return &t, o.describeThread(ctx, owner, &t)
}
