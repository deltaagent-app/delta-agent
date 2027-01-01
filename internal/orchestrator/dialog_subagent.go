package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A subagent of Antigravity CLI asks on a card above the main agent's input
// box, which can only be approved there. Delta Agent answers it in the
// subagent's own view, where both options are: it opens the view, checks that
// it shows the request the person saw, chooses, waits until the request is
// gone and goes back to the main agent.
//
// The card always holds the oldest request. One that expired (the CLI waits a
// minute) makes room for the next, so approving on the card itself could
// approve something else than the person saw.
//
// Esc goes back from the view, but it interrupts the main agent or rewinds its
// conversation once the view is gone. It is only ever sent to a screen that
// was just read as the view, and not again until that screen changed.

// leaveSubagentTimeout bounds the way back to the main agent, which is taken
// also when the answer's own context has ended.
const leaveSubagentTimeout = 10 * time.Second

// answerSubagent chooses option idx of d, a request of a subagent. It returns
// nil only once the request is gone from the subagent's view.
func (o *Orchestrator) answerSubagent(ctx context.Context, la liveAgent, d *model.Dialog, idx int) error {
	defer o.leaveSubagent(ctx, la)
	label := d.Options[idx].Label
	view := d
	if d.OpenKey != "" {
		if err := o.client().AgentSendKeys(ctx, la.target, []string{d.OpenKey}); err != nil {
			return err
		}
		var err error
		if view, err = o.openedSubagent(ctx, la, d); err != nil {
			return err
		}
	}
	if idx >= len(view.Options) || view.Options[idx].Label != label {
		return fmt.Errorf("%w: the subagent offers other options now; pick again", ErrDialogChanged)
	}
	view, err := o.focusOption(ctx, la, view, idx)
	if err != nil {
		return err
	}
	if err := o.client().AgentSendKeys(ctx, la.target, []string{"enter"}); err != nil {
		return err
	}
	deadline := time.Now().Add(o.timing.answerConfirm)
	gone := 0
	for {
		if err := sleepCtx(ctx, o.timing.dialogPoll); err != nil {
			return err
		}
		late := time.Now().After(deadline)
		raw, err := o.readVisible(ctx, la.target)
		if err == nil {
			shown := prompt.Parse(la.kind, raw)
			if shown != nil && !prompt.SameSubagentRequest(view, shown) || shown == nil && !prompt.SubagentWaiting(la.kind, raw) {
				// Twice: one read can catch a screen half drawn.
				if gone++; gone == 2 {
					return nil
				}
				continue
			}
			gone = 0
		}
		if late {
			return conflict("the answer was sent but the subagent still shows the same request; check the terminal")
		}
	}
}

// openedSubagent waits until the subagent's view shows the options of d.
func (o *Orchestrator) openedSubagent(ctx context.Context, la liveAgent, d *model.Dialog) (*model.Dialog, error) {
	deadline := time.Now().Add(dialogSettleTimeout)
	for {
		if err := sleepCtx(ctx, o.timing.dialogPoll); err != nil {
			return nil, err
		}
		late := time.Now().After(deadline)
		raw, err := o.readVisible(ctx, la.target)
		if err == nil {
			switch view := prompt.Parse(la.kind, raw); {
			case view == nil && prompt.SubagentView(la.kind, raw) == prompt.SubagentAsking:
				return nil, conflict("the request does not fit on the agent's screen; answer in the terminal")
			case view != nil && !prompt.SameSubagentRequest(d, view):
				return nil, fmt.Errorf("%w: the agent is showing a different request now; pick again", ErrDialogChanged)
			case view != nil && view.OpenKey == "":
				return view, nil
			}
		}
		if late {
			return nil, conflict("the subagent's request did not open; answer in the terminal")
		}
	}
}

// leaveSubagent goes back from a subagent's view to the main agent. With the
// options of a request open, the first Esc only puts those away.
func (o *Orchestrator) leaveSubagent(ctx context.Context, la liveAgent) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), leaveSubagentTimeout)
	defer cancel()
	sent := prompt.SubagentNone
	for {
		raw, err := o.readVisible(ctx, la.target)
		if err == nil {
			view := prompt.SubagentView(la.kind, raw)
			if view == prompt.SubagentNone {
				return
			}
			// A request that comes up after the Esc that leaves the view
			// gets none: that Esc may still be on its way.
			if sent == prompt.SubagentNone || sent == prompt.SubagentAsking && view == prompt.SubagentOpen {
				if err := o.client().AgentSendKeys(ctx, la.target, []string{"esc"}); err != nil {
					o.log.Warn("dialog: leave the subagent's view", "task", la.taskID, "err", err)
					return
				}
				sent = view
			}
		}
		if sleepCtx(ctx, o.timing.dialogPoll) != nil {
			o.log.Info("dialog: the subagent's view stayed open", "task", la.taskID)
			return
		}
	}
}

// subagentLook is how often the screen of an agent with subagents is read for
// their requests. Nothing else tells in time: the next request takes the place
// of an answered or expired one while the agent stays blocked, and herdr has no
// rule for the card. A variable so tests can shorten it.
var subagentLook = 2 * time.Second

// watchSubagents keeps the request shown for runID the one on screen while
// Antigravity CLI runs subagents. The transcript tailer calls it on every tick;
// last is when it looked before.
func (o *Orchestrator) watchSubagents(ctx context.Context, taskID, runID string, last *time.Time) {
	if time.Since(*last) < subagentLook || o.client() == nil {
		return
	}
	o.mu.Lock()
	cur, ok := o.active[taskID]
	if !ok || cur.run.ID != runID || cur.run.AgentKind != transcript.AgentAgy || cur.answering ||
		!slices.ContainsFunc(cur.background, func(j model.BackgroundJob) bool { return j.Kind == model.BackgroundAgent }) {
		o.mu.Unlock()
		return
	}
	status, unreported := cur.lastStatus, cur.unreported
	target := cur.run.AgentName
	if target == "" {
		target = cur.run.PaneID
	}
	o.mu.Unlock()
	*last = time.Now()

	switch {
	case status == "blocked":
		o.refreshDialog(ctx, taskID, runID, target, false)
	case status != "idle" && status != "done":
	case unreported:
		if !o.stillUnreported(ctx, taskID, runID, target) {
			o.replayStatus(taskID, runID)
		}
	default:
		o.parkIfStillAsking(ctx, taskID, runID)
	}
}
