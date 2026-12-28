package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// startAgent retries transient pane-busy errors. A freshly created workspace
// runs the user's shell init (prompt frameworks, fastfetch, …) before it is an
// "available shell", so the first agent.start can legitimately race.
func (o *Orchestrator) startAgent(ctx context.Context, p herdr.AgentStartParams) (*herdr.Agent, error) {
	deadline := time.Now().Add(20 * time.Second)
	var lastErr error
	for {
		agent, err := o.client().AgentStart(ctx, p)
		if err == nil {
			return agent, nil
		}
		if !herdr.IsCode(err, "agent_pane_busy") {
			return nil, err
		}
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// promptNotReadyWindow bounds how long a prompt that herdr refuses with
// agent_not_ready is tried again, and promptNotReadyPoll is the wait between
// tries. herdr refuses agent.prompt while the named agent is still
// launch_pending, even when its pane already reads idle: waitAgentReady polls
// the pane, the prompt goes to the agent name. OpenCode reopened on an existing
// session (--session, when a model is chosen) draws its screen in about 1.6 s,
// and every scheduled "Hours desk" run on 16 Nov 2026 failed on this. The
// refusal comes before any byte is typed, so trying again cannot double the
// prompt. Variables so tests can shorten them.
var (
	promptNotReadyWindow = 20 * time.Second
	promptNotReadyPoll   = 500 * time.Millisecond
)

// promptWhenNamed sends p, trying again while herdr answers agent_not_ready.
func (o *Orchestrator) promptWhenNamed(ctx context.Context, p herdr.AgentPromptParams) error {
	deadline := time.Now().Add(promptNotReadyWindow)
	for {
		err := o.client().AgentPrompt(ctx, p)
		if !herdr.IsCode(err, "agent_not_ready") || time.Now().After(deadline) {
			return err
		}
		if sleepCtx(ctx, promptNotReadyPoll) != nil {
			return err
		}
	}
}

// errAgentExitedAtStart reports an agent whose process ended before it was
// ready: an unknown flag, a session it could not resume ("No conversation
// found with session ID"), a crash on launch.
var errAgentExitedAtStart = errors.New("the agent exited before it was ready")

// agentGoneConfirm is how long agent.get must keep answering that the agent is
// gone before a start believes it. herdr and the terminal host stop listing an
// agent once the shell has the terminal back, and list it from agent.start on
// (launch_pending), so one answer is already telling; the window only rides
// out a transient one. A variable so tests can shorten it.
var agentGoneConfirm = time.Second

// agentGone reports an agent.get answer that the agent, or its pane, is gone.
func agentGone(err error) bool {
	return herdr.IsCode(err, "agent_not_found") || herdr.IsCode(err, "pane_not_found")
}

// waitAgentReady blocks until herdr has classified the agent as idle, done or
// blocked. Right after launch the status is "unknown" with launch_pending set;
// prompting during that window fails with agent_not_ready. An agent that is
// no longer listed for agentGoneConfirm has exited: the wait ends at once with
// errAgentExitedAtStart instead of running into the timeout (a resume of a
// session the CLI does not have used to read as agent_start_timeout after 90
// seconds and never fell back to a fresh run).
func (o *Orchestrator) waitAgentReady(ctx context.Context, target string, timeout time.Duration) (*herdr.Agent, error) {
	deadline := time.Now().Add(timeout)
	var last *herdr.Agent
	var goneSince time.Time
	for {
		a, err := o.client().AgentGet(ctx, target)
		switch {
		case err == nil:
			goneSince = time.Time{}
			last = a
			switch a.AgentStatus {
			case "idle", "done", "blocked":
				return a, nil
			}
		case agentGone(err):
			now := time.Now()
			if goneSince.IsZero() {
				goneSince = now
			} else if now.Sub(goneSince) >= agentGoneConfirm {
				return last, errAgentExitedAtStart
			}
		default:
			goneSince = time.Time{}
		}
		if time.Now().After(deadline) {
			return last, context.DeadlineExceeded
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(agentReadyPoll):
		}
	}
}

// agentReadyPoll is the wait between agent.get reads while a start waits for
// the agent. A variable so tests can shorten it.
var agentReadyPoll = 500 * time.Millisecond

// exitScreenLines is how much of a pane an agent that exited at start leaves
// on the timeline: enough for the CLI's own error and the prompt after it.
const exitScreenLines = 12

// exitScreen reads the last lines of a pane whose agent exited while it
// started, so the human sees what the CLI printed. Best effort: a read error
// gives "". The text is masked like any other terminal text Delta Agent keeps.
func (o *Orchestrator) exitScreen(ctx context.Context, taskID, paneID string) string {
	if o.client() == nil || paneID == "" {
		return ""
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentStatusReadTimeout)
	defer cancel()
	r, err := o.client().AgentRead(readCtx, herdr.AgentReadParams{
		Target: paneID, Source: "recent_unwrapped", Lines: 4 * exitScreenLines,
	})
	if err != nil || r == nil {
		return ""
	}
	return o.maskerForTask(ctx, taskID).Mask(screenTail(r.Text, exitScreenLines))
}

// screenTail is the last n non-blank lines of text, right-trimmed.
func screenTail(text string, n int) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	kept := make([]string, 0, n)
	for i := len(lines) - 1; i >= 0 && len(kept) < n; i-- {
		line := strings.TrimRight(lines[i], " \t\r")
		if line == "" {
			continue
		}
		kept = append(kept, line)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return strings.Join(kept, "\n")
}

// awaitScreenSettled waits until the agent's visible screen has stopped
// changing for screenSettleQuiet, giving up after screenSettleMax.
//
// herdr reports a Claude agent idle about 0.3 s after its folder-trust dialog
// closes, but Claude Code then reinitialises and redraws the whole screen
// around 0.8 s. A prompt typed into that window lands as a split paste and its
// Enter is swallowed, leaving the text unsent in the input box. Read errors
// end the wait early: delivery still has the stalled-prompt recovery.
func (o *Orchestrator) awaitScreenSettled(ctx context.Context, target string) {
	if o.client() == nil {
		return
	}
	deadline := time.Now().Add(o.timing.screenSettleMax)
	last, stableSince := "", time.Time{}
	for {
		readCtx, cancel := context.WithTimeout(ctx, agentStatusReadTimeout)
		r, err := o.client().AgentRead(readCtx, herdr.AgentReadParams{Target: target, Source: "visible"})
		cancel()
		if err != nil {
			return
		}
		now := time.Now()
		if stableSince.IsZero() || r.Text != last {
			last, stableSince = r.Text, now
		} else if now.Sub(stableSince) >= o.timing.screenSettleQuiet {
			return
		}
		if now.After(deadline) {
			return
		}
		if sleepCtx(ctx, o.timing.screenSettlePoll) != nil {
			return
		}
	}
}

// agentStatus reads the current herdr status for target with a short timeout.
func (o *Orchestrator) agentStatus(ctx context.Context, target string) (string, error) {
	if o.client() == nil {
		return "", ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, agentStatusReadTimeout)
	defer cancel()
	a, err := o.client().AgentGet(ctx, target)
	if err != nil {
		return "", err
	}
	return o.statusOf(ctx, a.Agent, target, a.AgentStatus), nil
}

// inPassingReread is how long after a blocked status without a dialog on the
// screen statusOf looks again: Codex sets its window title, which the runtime
// goes by, just before it draws.
const inPassingReread = 300 * time.Millisecond

// statusOf is status as the runtime reports it for the agent at target, except
// that a Codex blocked only by questions it asked in passing works
// (prompt.InPassing): its turn runs on without an answer. The status does not
// change when an approval comes up meanwhile. The sweep then feeds blocked in
// again, since the run is recorded as working.
func (o *Orchestrator) statusOf(ctx context.Context, kind, target, status string) string {
	if status != "blocked" || kind != transcript.AgentCodex || o.client() == nil {
		return status
	}
	for again := true; ; again = false {
		raw, err := o.readVisible(ctx, target)
		if err != nil {
			return status
		}
		if prompt.InPassing(kind, prompt.Plain(raw)) {
			return "working"
		}
		if !again || prompt.Parse(kind, raw) != nil || sleepCtx(ctx, inPassingReread) != nil {
			return status
		}
	}
}

// initialDeliveryMarker is the run.prompt_delivery_id value recorded when the
// initial prompt is appended for seq. The prefix leaves room for future
// delivery kinds while keeping the marker human-readable in the database.
func initialDeliveryMarker(seq int64) string {
	return fmt.Sprintf("initial:%d", seq)
}

// initialPromptPending reports whether an attached run still needs its task's
// initial prompt. A delivery marker or any durable user text means it was
// already handled; legacy runs without a marker must not be seeded again.
func initialPromptPending(run model.Run, hasUserText bool, prompt string) bool {
	return run.PromptDeliveryID == "" && !hasUserText && strings.TrimSpace(prompt) != ""
}

// pendingInitial returns the initial prompt awaiting delivery for a live run.
// A run with a delivery marker never reports pending, which makes the marker
// authoritative across races with idle events and across restarts.
func (o *Orchestrator) pendingInitial(taskID string) (prompt, target string, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.PromptDeliveryID != "" || ar.initialPrompt == "" {
		return "", "", false
	}
	target = ar.run.AgentName
	if target == "" {
		target = ar.run.PaneID
	}
	return ar.initialPrompt, target, true
}

// hasPendingInitial reports whether an initial prompt is still waiting to be
// delivered. It never performs I/O.
func (o *Orchestrator) hasPendingInitial(taskID string) bool {
	_, _, ok := o.pendingInitial(taskID)
	return ok
}

// maybeDeliverInitial submits a pending initial prompt once the agent is
// ready. It returns true when the delivery is handled (submitted, or already
// owned by a racing delivery) so callers do not settle the turn as review.
//
// Workstream G: the sweep/drift path should call this when it observes an
// idle/done agent, mirroring onAgentStatus.
//
// The prompt is deliberately kept pending when the agent is blocked (a second
// dialog) or working: typing into either would interleave with UI the agent
// owns, and the next idle event will retry.
//
// Every caller runs after a first-run dialog closed or after a restart, when
// the agent may still be redrawing, so the screen must settle before typing.
func (o *Orchestrator) maybeDeliverInitial(ctx context.Context, taskID string) bool {
	_, target, ok := o.pendingInitial(taskID)
	if !ok {
		return false
	}
	o.awaitScreenSettled(ctx, target)
	// Another caller may have delivered while the screen settled.
	prompt, target, ok := o.pendingInitial(taskID)
	if !ok {
		return false
	}
	status, err := o.agentStatus(ctx, target)
	if err != nil {
		o.log.Warn("initial prompt: read agent status", "task", taskID, "err", err)
		return false
	}
	if status != "idle" && status != "done" {
		return false
	}
	if _, err := o.deliverInitialPrompt(ctx, taskID, prompt); err != nil {
		if !errors.Is(err, errUnreportedDialog) {
			o.log.Warn("deliver initial prompt", "task", taskID, "err", err)
		}
		return false
	}
	return true
}
