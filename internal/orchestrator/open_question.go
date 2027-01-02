package orchestrator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A turn that settles must have ended. The runtime's idle does not prove it:
// herdr, or a terminal host started before Delta Agent knew an agent's newest
// screens, reads a question it has no rule for as idle, and a task moved to
// review then hides a question nobody answers. So every path that would settle
// a turn on an idle agent asks parkIfAsking first. It looks in two places:
//
//   - The screen. A dialog with a key hint under it (prompt.Asking) counts by
//     itself when it is a question in the exact form its agent draws them, or
//     any dialog of Antigravity CLI, its subagents' requests among them
//     (dialog_subagent.go). A reply that only looks like one must not hold a
//     finished turn, so anything else needs the log to agree.
//   - The agent's own log (transcript.OpenCalls). A call without a result
//     means the turn is not over, and an open question call that the agent
//     waits for the person, also when a new version draws the question in a
//     way the parser does not know. The task then waits with the screen's text
//     and no options, as it does for a blocked agent's unknown dialog.
//
// A log that cannot be read, or a kind whose log does not tell, leaves the
// decision to the screen.

// questionDrawDelay is how long after a question call shows in the log the
// screen is read for it: the agent draws it just after, and the runtime
// reports its status by then. A variable so tests can shorten it.
var questionDrawDelay = time.Second

// idleQuestion is what an agent the runtime reads idle waits on.
type idleQuestion struct {
	// dialog is nil when the log holds an open question the parser cannot
	// find on the screen.
	dialog *model.Dialog
	// text is the plain screen text kept for the dashboard.
	text string
	// logged is set when only the agent's log proves that it asks.
	logged bool
}

// askingOn returns what runID's agent waits on when the runtime reads it idle
// and its screen shows raw, nil when its turn is over.
func (o *Orchestrator) askingOn(ctx context.Context, taskID, runID, raw string) *idleQuestion {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		o.mu.Unlock()
		return nil
	}
	run, answered, answeredAt := ar.run, ar.answeredDialog, ar.answeredAt
	// A dialog the runtime reported blocked and now reads idle has closed and
	// is still drawn, unless it is a question (unreportedOn).
	reported := ""
	if !ar.unreported {
		reported = dialogID(ar.dialog)
	}
	// A subagent at work in the background asks on the same screen, and its
	// calls are not in the main log.
	subagents := slices.ContainsFunc(ar.background, func(j model.BackgroundJob) bool {
		return j.Kind == model.BackgroundAgent
	})
	o.mu.Unlock()

	kind := run.AgentKind
	text := strings.TrimSpace(tail(prompt.Plain(raw), pendingPromptChars))
	seen := prompt.Asking(kind, raw)
	if seen != nil && seen.ID == answered && !seen.Subagent {
		// Not so for a subagent's request: answering it waits until it is
		// gone, so this is the same one asked again.
		seen = nil
	}
	if seen == nil && prompt.SubagentWaiting(kind, raw) {
		// Too much of the request is off screen to answer it from here.
		return &idleQuestion{text: text}
	}
	if seen != nil && prompt.Question(kind, seen) != nil {
		return &idleQuestion{dialog: seen, text: text}
	}
	if seen != nil && seen.ID == reported {
		seen = nil
	}
	if seen != nil && kind == transcript.AgentAgy {
		return &idleQuestion{dialog: seen, text: text}
	}

	calls, err := o.openCalls(ctx, o.runLogOf(run))
	if err != nil && !errors.Is(err, transcript.ErrNoTranscript) && !errors.Is(err, transcript.ErrUnsupportedAgent) {
		o.log.Debug("open question: read log", "task", taskID, "err", err)
	}
	// A resumed session's log holds what the attempt before it left open.
	calls = slices.DeleteFunc(calls, func(c transcript.OpenCall) bool {
		return !c.At.IsZero() && c.At.Before(run.StartedAt)
	})
	if seen != nil && (len(calls) > 0 || subagents) {
		return &idleQuestion{dialog: seen, text: text}
	}
	i := slices.IndexFunc(calls, func(c transcript.OpenCall) bool { return c.Question })
	if i < 0 {
		return nil
	}
	d := prompt.Parse(kind, raw)
	switch {
	case d != nil && d.ID == answered && !calls[i].At.After(answeredAt):
		// The dialog just answered, still drawn before the log has the
		// result. Asked again later, word for word, it is a new question.
		return nil
	case d == nil && (kind == transcript.AgentAgy || text == ""):
		return nil
	}
	return &idleQuestion{dialog: d, text: text, logged: true}
}

// parkIfAsking keeps a turn from settling while its agent waits on a question
// the runtime reports idle: it parks the task in needs_input and reports
// parked. It fails open when the screen cannot be read. stale reports that a
// newer status observation than seq arrived while it read, so nothing was done
// and the caller's own observation no longer counts.
func (o *Orchestrator) parkIfAsking(ctx context.Context, taskID, runID, target string, seq uint64) (parked, stale bool) {
	if o.client() == nil {
		return false, false
	}
	raw, err := o.readVisible(ctx, target)
	if err != nil {
		return false, false
	}
	q := o.askingOn(ctx, taskID, runID, raw)
	if q == nil {
		return false, false
	}
	o.mu.Lock()
	cur, ok := o.active[taskID]
	stale = !ok || cur.run.ID != runID || cur.statusSeq != seq || cur.answering
	o.mu.Unlock()
	if stale {
		return false, true
	}
	o.parkAsked(ctx, taskID, runID, target, q)
	return true, false
}

// parkAsked parks the task on q. A question whose options were not found yet
// may still be being drawn: the screen is read again shortly after, as it is
// for a blocked agent (capturePending).
func (o *Orchestrator) parkAsked(ctx context.Context, taskID, runID, target string, q *idleQuestion) {
	o.parkOn(ctx, taskID, runID, q)
	o.mu.Lock()
	reread := false
	if cur, ok := o.active[taskID]; ok && cur.run.ID == runID && cur.unreported {
		reread = q.dialog == nil && !cur.rereading
		cur.rereading = cur.rereading || reread
	}
	o.mu.Unlock()
	if !reread {
		return
	}
	go func() {
		defer func() {
			o.mu.Lock()
			if cur, ok := o.active[taskID]; ok && cur.run.ID == runID {
				cur.rereading = false
			}
			o.mu.Unlock()
		}()
		for _, wait := range []time.Duration{600 * time.Millisecond, 1500 * time.Millisecond} {
			time.Sleep(wait)
			if o.isClosed() || !o.undrawnQuestion(taskID, runID) {
				return
			}
			rctx, cancel := context.WithTimeout(context.Background(), dialogReadTimeout)
			raw, err := o.readVisible(rctx, target)
			if err == nil {
				if next := o.askingOn(rctx, taskID, runID, raw); next != nil && next.dialog != nil && o.undrawnQuestion(taskID, runID) {
					o.parkAsked(rctx, taskID, runID, target, next)
				}
			}
			cancel()
		}
	}()
}

// undrawnQuestion reports whether runID is parked on a question whose options
// were not found on the screen.
func (o *Orchestrator) undrawnQuestion(taskID, runID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	cur, ok := o.active[taskID]
	return ok && cur.run.ID == runID && cur.unreported && cur.dialog == nil && !cur.answering
}

// questionLogged is called by the transcript tailer when the log shows a call
// that asks the person something. An idle read before the call was logged, or
// before the question was drawn, may have settled the task already: it is
// looked at once more and parked if the agent asks.
func (o *Orchestrator) questionLogged(taskID, runID string) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || ar.questionCheck {
		o.mu.Unlock()
		return
	}
	ar.questionCheck = true
	o.mu.Unlock()
	go func() {
		time.Sleep(questionDrawDelay)
		o.mu.Lock()
		cur, ok := o.active[taskID]
		if !ok || cur.run.ID != runID {
			o.mu.Unlock()
			return
		}
		cur.questionCheck = false
		o.mu.Unlock()
		if o.isClosed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), pendingReadTimeout+dialogReadTimeout)
		defer cancel()
		o.parkIfStillAsking(ctx, taskID, runID)
	}()
}

// parkIfStillAsking looks once at a task that is settled with an idle agent,
// and parks it if the agent waits on a question after all.
func (o *Orchestrator) parkIfStillAsking(ctx context.Context, taskID, runID string) {
	o.mu.Lock()
	cur, ok := o.active[taskID]
	if !ok || cur.run.ID != runID || cur.lastStatus != "idle" && cur.lastStatus != "done" ||
		cur.task.Status != model.TaskReview && cur.task.Status != model.TaskWaiting {
		o.mu.Unlock()
		return
	}
	target, seq := cur.run.AgentName, cur.statusSeq
	if target == "" {
		target = cur.run.PaneID
	}
	o.mu.Unlock()
	o.parkIfAsking(ctx, taskID, runID, target, seq)
}
