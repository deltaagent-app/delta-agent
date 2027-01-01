package orchestrator

import (
	"context"
	"errors"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// An unreported dialog is a question the agent shows while herdr reports it
// idle, because herdr's detection has no rule for it. Claude Code 2.1 asks
// "Allow external CLAUDE.md file imports?" at startup when a CLAUDE.md it loads
// imports a file outside the working directory, and herdr 0.9.5 reports that
// idle (verified 26 Nov 2026). An initial prompt typed into it is thrown away
// and its Enter picks the default "No, disable external imports"; a prompt
// typed before the UI started waits behind it, and the Enter of a stalled
// prompt recovery answers it the same way.
//
// So before any prompt is typed, and before a stalled prompt gets an Enter,
// the screen is read for a question with a key hint under its options
// (prompt.Asking). A follow-up meeting one is refused rather than kept. One that is found parks the task in needs_input with the
// dialog, as a blocked agent does, and marks it unreported so it can be
// answered without herdr's blocked. It leaves the screen when it is answered
// through Delta Agent (AnswerDialog), with keys, or in the terminal: herdr sends
// no event for that, so the stalled-prompt recovery and the sweep's retry of a
// parked initial prompt notice it by reading the screen again.
//
// A question asked later, in the middle of a turn, parks the same way; what
// counts as one there is decided in open_question.go, with the agent's log.
//
// A request of an Antigravity CLI subagent can also be up while herdr reports
// the main agent working (dialog_subagent.go).

// errUnreportedDialog reports that the initial prompt was not typed because the
// agent shows a question herdr does not report. The task is parked on it.
var errUnreportedDialog = errors.New("the agent is waiting for an answer herdr does not report")

// unreportedPoll is how often a stalled prompt held behind an unreported dialog
// reads the screen again. A variable so tests can shorten it.
var unreportedPoll = time.Second

// readVisible returns the agent's visible screen with ANSI styling, which
// prompt.Asking uses to read the dialog the way the answer flow will.
func (o *Orchestrator) readVisible(ctx context.Context, target string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, agentStatusReadTimeout)
	defer cancel()
	r, err := o.client().AgentRead(ctx, herdr.AgentReadParams{Target: target, Source: "visible", Format: "ansi"})
	if err != nil {
		return "", err
	}
	return r.Text, nil
}

// unreportedOn returns the question raw shows while herdr reports runID's
// agent idle, and the plain screen text kept for the dashboard. A dialog
// Delta Agent already knows is left out: the one herdr reported, or the one last
// answered. Drawn while herdr reads idle, it is the closed dialog still on an
// inline screen or not yet redrawn, not a new question.
func (o *Orchestrator) unreportedOn(taskID, runID, raw string) (*model.Dialog, string) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		o.mu.Unlock()
		return nil, ""
	}
	kind, answered := ar.run.AgentKind, ar.answeredDialog
	reported := ""
	if ar.dialog != nil && !ar.unreported {
		reported = ar.dialog.ID
	}
	o.mu.Unlock()

	d := prompt.Asking(kind, raw)
	if d == nil || d.ID == answered && !d.Subagent || d.ID == reported {
		return nil, ""
	}
	return d, strings.TrimSpace(tail(prompt.Plain(raw), pendingPromptChars))
}

// unreportedNext returns the question la's agent shows after an answer to one
// of the dialogs in same while herdr reads it idle, nil without one.
func (o *Orchestrator) unreportedNext(ctx context.Context, la liveAgent, same map[string]bool) *idleQuestion {
	raw, err := o.readVisible(ctx, la.target)
	if err != nil {
		return nil
	}
	if d, pending := o.unreportedOn(la.taskID, la.runID, raw); d != nil && !same[d.ID] {
		return &idleQuestion{dialog: d, text: pending}
	}
	if q := o.askingOn(ctx, la.taskID, la.runID, raw); q != nil && q.dialog != nil && !same[q.dialog.ID] {
		return q
	}
	return nil
}

// parkUnreported records d as the dialog of runID, marks it unreported and
// parks the task in needs_input. Seeing the same dialog again changes nothing
// but the status, so callers may repeat it while they wait.
func (o *Orchestrator) parkUnreported(ctx context.Context, taskID, runID string, d *model.Dialog, text string) {
	o.parkOn(ctx, taskID, runID, &idleQuestion{dialog: d, text: text})
}

// parkOn is parkUnreported for a question that may have no recognised options
// (open_question.go).
func (o *Orchestrator) parkOn(ctx context.Context, taskID, runID string, q *idleQuestion) {
	d := q.dialog
	o.mu.Lock()
	cur, ok := o.active[taskID]
	if !ok || cur.run.ID != runID {
		o.mu.Unlock()
		return
	}
	seen := cur.unreported && dialogID(cur.dialog) == dialogID(d)
	// Parked from running, the transition below notifies; parked on the
	// next question after an answer, the task is blocked already.
	fresh := newDialogLocked(cur, d)
	title := cur.task.Title
	cur.pending, cur.dialog, cur.unreported = q.text, d, true
	cur.loggedQuestion = q.logged
	unread := noteUnreadLocked(cur, q.text, d)
	o.mu.Unlock()

	o.keepNeedsInput(taskID, "unreported dialog")
	if unread != nil {
		o.recordUnread(taskID, runID, unread)
	}
	if fresh {
		o.notifyNewDialog(taskID, runID, title, d)
	}
	if seen {
		return
	}
	ev := map[string]any{}
	if d != nil {
		ev["dialog"], ev["question"] = d.ID, o.maskerForTask(ctx, taskID).Mask(dialogHeading(d))
	}
	o.timeline(ctx, taskID, runID, "dialog.unreported", ev)
	o.publish(events.TaskNeedsInput, taskID, runID, 0)
}

// unreportedGone clears an unreported dialog that left the screen without an
// answer through AnswerDialog, which settles its own answers, and puts the
// task back to running for the prompt that waited behind it.
func (o *Orchestrator) unreportedGone(ctx context.Context, taskID, runID string) {
	if !o.dropUnreported(ctx, taskID, runID) {
		return
	}
	if err := o.transition(taskID, model.TaskRunning, model.RunRunning, ""); err != nil {
		o.log.Debug("unreported dialog closed: mark running", "task", taskID, "err", err)
	}
}

// dropUnreported clears the unreported dialog of runID and records that it
// closed. It reports false when there was none to clear, or an answer through
// AnswerDialog is in flight.
func (o *Orchestrator) dropUnreported(ctx context.Context, taskID, runID string) bool {
	o.mu.Lock()
	cur, ok := o.active[taskID]
	if !ok || cur.run.ID != runID || !cur.unreported || cur.answering {
		o.mu.Unlock()
		return false
	}
	d := cur.dialog
	cur.unreported, cur.dialog, cur.pending = false, nil, ""
	cur.askedLocked()
	o.mu.Unlock()
	o.forgetDialogNotices(taskID, runID, false)

	ev := map[string]any{"reason": "answered outside Delta Agent"}
	if d != nil {
		ev["dialog"], ev["question"] = d.ID, o.maskerForTask(ctx, taskID).Mask(dialogHeading(d))
	}
	o.timeline(ctx, taskID, runID, "dialog.closed", ev)
	return true
}

// stillUnreported reads the screen of a task parked on an unreported dialog,
// for a status observation that would otherwise settle it. It reports true
// while a question is still up, or the screen cannot be read, so the task
// stays parked; once the question is gone it is dropped.
func (o *Orchestrator) stillUnreported(ctx context.Context, taskID, runID, target string) bool {
	raw, err := o.readVisible(ctx, target)
	if err != nil {
		return true
	}
	if d, pending := o.unreportedOn(taskID, runID, raw); d != nil {
		o.parkUnreported(ctx, taskID, runID, d, pending)
		return true
	}
	if q := o.askingOn(ctx, taskID, runID, raw); q != nil {
		o.parkAsked(ctx, taskID, runID, target, q)
		return true
	}
	o.dropUnreported(ctx, taskID, runID)
	return false
}

// afterDialog watches the screen once a dialog has been answered and the agent
// reads idle, until the agent's transcript shows that it took the run's
// initial prompt. Until then the answered dialog may have been a startup
// dialog, and two things can come after one without herdr reporting either:
//
//   - The agent's next startup question. Claude asks about external CLAUDE.md
//     imports after its folder-trust dialog. The task is parked on it.
//   - The initial prompt, when it was typed before the agent's UI started. It
//     waited behind the dialogs, shows in the input box once they are done,
//     and needs an Enter. Its own Enter, and the first one of a stalled-prompt
//     recovery, were lost before the UI started, and a recovery stops at the
//     first dialog, which it takes for the prompt's own.
//
// The prompt gets one Enter once the screen showing it has settled; Enter on
// an empty input is a no-op, as for recoverStalled. The watch ends after
// promptRecoveryWindow, when herdr reports a dialog or a turn of its own
// (whose end starts a new watch if need be), or when the run moves on.
//
// Codex can also lose the brief. Delta Agent types it as soon as the
// runtime reads Codex idle, which a built-in terminal host does before the
// folder-trust question is drawn. Codex usually keeps
// the text and sends it by itself once the question is answered, but on a busy
// machine it was seen to drop it: the input box came up empty, no turn
// started and Codex never wrote a session log. Antigravity CLI never gets a
// brief typed before it drew its folder-trust question: the terminal echoes it
// and the input box comes up empty. So on these two the Enter goes only
// to a brief in the input box, a brief echoed above the box means it was sent,
// and a box that stays drawn for briefLostHold with the brief in neither place
// gets the brief typed again (retypeLostBrief), once per run.
//
// The agent reads idle throughout, but its turn has not started: while the
// watch runs, idle and done do not settle the task (onAgentStatus holds
// them), so nobody hears "ready for review" for a brief the agent never got.
// When the watch ends on the same turn, the agent's current status is
// replayed, which settles the turn if it is over by then.
func (o *Orchestrator) afterDialog(taskID string, w screenWatch) {
	for {
		o.watchScreen(taskID, w)
		next, again := o.endScreenCheck(taskID, w)
		if !again {
			break
		}
		w = next
	}
	if o.turnCurrent(taskID, w.runID, w.turn) {
		o.replayStatus(taskID, w.runID)
	}
}

// watchScreen is one afterDialog watch: see there.
func (o *Orchestrator) watchScreen(taskID string, w screenWatch) {
	ctx := context.Background()
	deadline := time.Now().Add(promptRecoveryWindow)
	kind := o.runAgentKind(taskID, w.runID)
	var (
		screen      string
		stableSince time.Time
		// goneSince is when the agent was first read idle with its input box
		// drawn and the brief neither in it nor echoed above it.
		goneSince time.Time
	)
	for time.Now().Before(deadline) {
		if sleepCtx(ctx, o.timing.promptRecoveryPoll) != nil {
			return
		}
		answering, live := o.screenCheckLive(taskID, w)
		if !live {
			return
		}
		if answering {
			stableSince, goneSince = time.Time{}, time.Time{}
			continue
		}
		status, err := o.agentStatus(ctx, w.target)
		if err != nil {
			continue
		}
		if status == "blocked" {
			return
		}
		if status != "idle" && status != "done" {
			// Startup hooks can run after a first-run dialog.
			stableSince, goneSince = time.Time{}, time.Time{}
			continue
		}
		raw, err := o.readVisible(ctx, w.target)
		if err != nil {
			continue
		}
		if d, pending := o.unreportedOn(taskID, w.runID, raw); d != nil {
			o.parkUnreported(ctx, taskID, w.runID, d, pending)
			return
		}
		cur := prompt.Plain(raw)
		now := time.Now()
		if losesBrief(kind) {
			switch briefOn(kind, cur, w.typed) {
			case briefLost:
				if goneSince.IsZero() {
					goneSince = now
				}
				if now.Sub(goneSince) < o.timing.briefLostHold {
					continue
				}
				if o.retypeLostBrief(ctx, taskID, w) {
					return
				}
				// Typed again and still in the box: Enter below sends it
				// once the screen settles.
				goneSince, stableSince = time.Time{}, time.Time{}
				continue
			case briefWaiting:
				goneSince = time.Time{}
			default:
				// Sent (echoed above the box), or no box drawn yet.
				goneSince, stableSince = time.Time{}, time.Time{}
				continue
			}
		}
		if stableSince.IsZero() || cur != screen {
			screen, stableSince = cur, now
			continue
		}
		if now.Sub(stableSince) < o.timing.screenSettleQuiet || !promptOnScreen(cur, w.typed) {
			continue
		}
		if err := o.sendEnter(ctx, w.target); err != nil {
			o.log.Warn("send prompt held behind a dialog", "task", taskID, "err", err)
			return
		}
		o.timeline(ctx, taskID, w.runID, "prompt.resubmitted", map[string]any{
			"reason": "the prompt waited behind a startup dialog",
		})
		// Hold idle until the turn shows: the agent reads idle for a moment
		// after the Enter. A turn that never shows is settled by the replay.
		o.awaitTurnStart(ctx, w.target)
		return
	}
}

// watchAfterDialog keeps an answered dialog's task running when its initial
// prompt was typed but the agent has not taken it yet, and has afterDialog
// watch the screen. It reports false, starting nothing, when the agent took
// the prompt already or a stalled-prompt recovery owns the screen; the caller
// then settles the turn as usual. A watch that is running already carries on,
// or a new one follows it when it ended just before.
func (o *Orchestrator) watchAfterDialog(taskID string) bool {
	w, claimed, ok := o.claimScreenCheck(taskID)
	if !ok {
		return false
	}
	if err := o.transition(taskID, model.TaskRunning, model.RunRunning, ""); err != nil {
		o.log.Debug("answered dialog: keep running", "task", taskID, "err", err)
	}
	if claimed {
		go o.afterDialog(taskID, w)
	}
	return true
}

// replayStatus feeds the agent's current status to onAgentStatus, which
// settles a turn that a watch held back. A status event that arrives between
// the read and the replay is newer and wins: the replay is dropped. Every hold
// that could swallow such an event replays or settles the turn itself.
func (o *Orchestrator) replayStatus(taskID, runID string) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || ar.run.PaneID == "" {
		o.mu.Unlock()
		return
	}
	seq := ar.statusSeq
	paneID, target := ar.run.PaneID, ar.run.AgentName
	if target == "" {
		target = paneID
	}
	o.mu.Unlock()
	if o.isClosed() {
		return
	}
	ctx := context.Background()
	status, err := o.agentStatus(ctx, target)
	if err != nil {
		// The sweep compares the agent with the task again shortly.
		return
	}
	o.onAgentStatusSince(ctx, herdr.AgentStatusEvent{PaneID: paneID, AgentStatus: status}, seq)
}

// screenWatch is what afterDialog claimed: the run, its agent, the initial
// prompt as typed and the turn it was typed in.
type screenWatch struct {
	runID, target, typed string
	turn                 int64
}

// claimScreenCheck claims afterDialog's watch of taskID. ok is false when the
// agent already took the initial prompt or a stalled-prompt recovery owns the
// screen. When another watch holds the claim, ok is true but claimed false:
// that watch carries on, or hands over to a new one if it was ending (see
// endScreenCheck).
func (o *Orchestrator) claimScreenCheck(taskID string) (w screenWatch, claimed, ok bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, found := o.active[taskID]
	if !found || ar.initialTyped == "" || ar.recoveringTurn != 0 {
		return screenWatch{}, false, false
	}
	if ar.screenCheck {
		ar.rewatch = true
		return screenWatch{}, false, true
	}
	ar.screenCheck = true
	return newScreenWatch(ar), true, true
}

func newScreenWatch(ar *activeRun) screenWatch {
	target := ar.run.AgentName
	if target == "" {
		target = ar.run.PaneID
	}
	return screenWatch{runID: ar.run.ID, target: target, typed: ar.initialTyped, turn: ar.turnID}
}

// endScreenCheck ends a watch claimed by claimScreenCheck. When a dialog was
// answered as it ended and the prompt still waits, the claim passes to a new
// watch, returned with again set.
func (o *Orchestrator) endScreenCheck(taskID string, w screenWatch) (next screenWatch, again bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != w.runID {
		return screenWatch{}, false
	}
	if ar.rewatch && ar.initialTyped != "" && ar.recoveringTurn == 0 {
		ar.rewatch = false
		return newScreenWatch(ar), true
	}
	ar.rewatch, ar.screenCheck = false, false
	return screenWatch{}, false
}

// screenCheckLive reports whether afterDialog's watch w still applies: same
// run and turn, prompt not yet taken, no recovery and no unreported dialog
// parked. answering reports an answer being sent, during which the screen is
// the answer flow's. A live watch takes over a new watch requested meanwhile.
func (o *Orchestrator) screenCheckLive(taskID string, w screenWatch) (answering, live bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != w.runID || ar.turnID != w.turn || ar.initialTyped == "" ||
		ar.recoveringTurn != 0 || ar.unreported {
		return false, false
	}
	if !ar.answering {
		ar.rewatch = false
	}
	return ar.answering, true
}

// holdsSettle reports whether afterDialog watches ar's screen for an initial
// prompt the agent has not taken yet, so its idle is not a settled turn.
// Called with o.mu held.
func (ar *activeRun) holdsSettle() bool {
	return ar.screenCheck && ar.initialTyped != ""
}

// promptEchoed records that runID's agent took a prompt: its native
// transcript echoed a user turn, so no startup dialog is left to wait behind.
func (o *Orchestrator) promptEchoed(taskID, runID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID {
		ar.initialTyped = ""
	}
}

// unreportedFor reports whether the live run of taskID is parked on an
// unreported dialog.
func (o *Orchestrator) unreportedFor(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.unreported
}

// answeringFor reports whether an answer is being sent to taskID's dialog.
func (o *Orchestrator) answeringFor(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.answering
}

// recoveringFor reports whether a stalled prompt of taskID is being recovered.
func (o *Orchestrator) recoveringFor(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.recoveringTurn != 0
}
