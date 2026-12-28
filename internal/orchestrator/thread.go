package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// The API derives owner from the authenticated caller, never the request
// body or project.
func (o *Orchestrator) GetThread(ctx context.Context, owner, id string) (*model.AgentThreadView, error) {
	v, err := o.st.GetThread(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	if err := o.describeThread(ctx, owner, &v.AgentThread); err != nil {
		return nil, err
	}
	if len(v.Messages) > 0 {
		scheduled, err := o.st.TurnSchedules(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		for i := range v.Messages {
			if m := &v.Messages[i]; m.Role == "user" {
				m.Schedule = scheduled[m.Seq]
			}
		}
		last := &v.Messages[len(v.Messages)-1]
		o.turns.mu.Lock()
		if a := o.turns.live[id]; a != nil && a.owner == owner && last.State == model.TurnPending && a.seq == last.Seq {
			last.Draft, last.Research = a.draft, a.research
		}
		o.turns.mu.Unlock()
	}
	return v, nil
}

func (o *Orchestrator) threadChanged(owner, id string, changed bool, err error) error {
	if errors.Is(err, store.ErrThreadConflict) {
		return conflict("%s", err)
	}
	if err == nil && changed {
		o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadID: id, ThreadOwner: owner})
	}
	return err
}

func threadTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" || len(title) > 512 {
		return "", fmt.Errorf("%w: title must be 1 to 512 bytes", ErrInvalid)
	}
	return title, nil
}

// CreateThread opens a thread with the built-in Agent.
func (o *Orchestrator) CreateThread(ctx context.Context, owner, title string) (*model.AgentThread, error) {
	return o.CreateThreadFor(ctx, owner, title, "", SourceReader{})
}

type ThreadPatch = store.ThreadPatch

func (o *Orchestrator) UpdateThread(ctx context.Context, owner, id string, in ThreadPatch) (*model.AgentThread, error) {
	if in.Title != nil {
		title, err := threadTitle(*in.Title)
		if err != nil {
			return nil, err
		}
		in.Title = &title
	}
	if in.Title == nil && in.Archived == nil && in.Research == nil && in.Choice == nil {
		return nil, fmt.Errorf("%w: specify title, archived, research or choice", ErrInvalid)
	}
	if in.Research != nil || in.Choice != nil {
		if err := o.checkThreadOpen(ctx, owner, id); err != nil {
			return nil, err
		}
	}
	if in.Choice != nil {
		t, err := o.st.GetThreadSummary(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		choice, err := o.checkChatChoice(ctx, owner, t.AgentID, *in.Choice)
		if err != nil {
			return nil, err
		}
		in.Choice = &choice
	}
	t, changed, err := o.st.UpdateThread(ctx, owner, id, in)
	if err := o.threadChanged(owner, id, changed, err); err != nil {
		return nil, err
	}
	return t, o.describeThread(ctx, owner, t)
}

// DeleteThread erases the owner's thread, with the notes made in it when notes
// is set; else those stay with the agent.
func (o *Orchestrator) DeleteThread(ctx context.Context, owner, id string, notes bool) error {
	remove := o.st.DeleteThread
	if notes {
		remove = o.st.DeleteThreadAndNotes
	}
	err := remove(ctx, owner, id)
	if err == nil {
		o.cancelThreadTurns(owner, id)
		o.cancelActionClones(owner, id)
	}
	return o.threadChanged(owner, id, true, err)
}
