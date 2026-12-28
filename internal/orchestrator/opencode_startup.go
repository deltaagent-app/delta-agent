package orchestrator

import (
	"context"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/prompt"
)

// OpenCode 2 opens a --session in steps that herdr's status does not follow.
// The TUI draws its prompt box first and only reads input once it has synced
// the session's directory from its server, which shows as the agent and
// model row ("Build · <model>") under the input. herdr reports the agent idle
// as soon as it sees the process, seconds before that (4 to 25 s in the smoke
// runs of 30 Nov and 1 Dec 2026), and a brief typed then is lost.
//
// The directory sync can also fail. With --standalone every run starts its
// own OpenCode server, whose per-directory plugins took 2.5 to 20 s to
// activate on this machine, and the TUI's first request waits 5 s for them
// before the server answers 503. OpenCode 2.0.32 then replaces the composer
// with "Session location unavailable … Choose directory" (2.4.3 draws the same
// screen when the session's directory is gone), which both herdr
// and the built-in host report idle. A brief typed into it is thrown away and
// its Enter opens the worktree picker, where the next Enter moves the session.
//
// So a fresh or resumed OpenCode run waits for the composer before its brief.
// The location screen is recovered the way a human would: Enter opens the
// picker, and Enter on its first entry, the session's own directory under
// "Current", moves the session onto the directory it already has, which syncs
// it again. The picker is only confirmed on that entry; anything else would
// move the session out of its worktree.

var (
	// opencodeComposerTimeout bounds the wait for a fresh TUI's composer. Past
	// it the brief is typed anyway, as before this check, and the stalled
	// prompt recovery takes over; an OpenCode release that draws its composer
	// differently only costs this wait.
	opencodeComposerTimeout = 60 * time.Second
	// opencodePickerTimeout bounds the wait for the worktree picker to list
	// the session's directory after Enter on the location screen.
	opencodePickerTimeout = 10 * time.Second
	// opencodeKeyGap is how long a screen may still show what a key was sent
	// to before the same key is sent again.
	opencodeKeyGap = 2 * time.Second
	// opencodeLocationAttempts is how often the location screen is recovered
	// before the start fails. Each recovery syncs again, which can meet the
	// same 503 while the server's plugins are still activating.
	opencodeLocationAttempts = 5
)

// errOpenCodeLocation reports that OpenCode kept showing "Session location
// unavailable", or its picker never offered the session's own directory.
var errOpenCodeLocation = errors.New("opencode could not open the session's directory (Session location unavailable)")

// awaitOpenCodeComposer waits until target's OpenCode TUI shows its composer
// ready for input, recovering the location screen on the way. stopped reports
// that the start was cancelled. It returns nil once the composer has shown for
// screenSettleQuiet, errStartCancelled when stopped, errOpenCodeLocation when
// the location screen cannot be recovered, and context.DeadlineExceeded when
// neither the composer nor that screen shows within opencodeComposerTimeout.
func (o *Orchestrator) awaitOpenCodeComposer(ctx context.Context, taskID, runID, target string, stopped func() bool) error {
	deadline := time.Now().Add(opencodeComposerTimeout)
	var (
		readySince, pickerSince, pressedAt time.Time
		pressedOn                          prompt.OpenCodeStartup
		attempts                           int
	)
	// pressed reports that a key went to a screen in state within
	// opencodeKeyGap, so the TUI may not have redrawn since.
	pressed := func(state prompt.OpenCodeStartup) bool {
		return state == pressedOn && time.Since(pressedAt) < opencodeKeyGap
	}
	press := func(state prompt.OpenCodeStartup, key string) {
		pressedOn, pressedAt = state, time.Now()
		keyCtx, cancel := context.WithTimeout(ctx, agentStatusReadTimeout)
		defer cancel()
		if err := o.client().AgentSendKeys(keyCtx, target, []string{key}); err != nil {
			o.log.Warn("opencode location recovery", "task", taskID, "key", key, "err", err)
		}
	}
	for {
		if stopped() {
			return errStartCancelled
		}
		now := time.Now()
		raw, err := o.readVisible(ctx, target)
		state := prompt.OpenCodeLoading
		if err == nil {
			state = prompt.OpenCodeStartupScreen(raw)
		}
		if state != prompt.OpenCodeReady {
			readySince = time.Time{}
		}
		if state != prompt.OpenCodePicker {
			pickerSince = time.Time{}
		}
		switch state {
		case prompt.OpenCodeReady:
			if readySince.IsZero() {
				readySince = now
			} else if now.Sub(readySince) >= o.timing.screenSettleQuiet {
				return nil
			}
		case prompt.OpenCodeLocationLost:
			if pressed(state) {
				break
			}
			if attempts >= opencodeLocationAttempts {
				return errOpenCodeLocation
			}
			attempts++
			o.timeline(ctx, taskID, runID, "agent.recovering", map[string]any{
				"screen": "opencode_location_unavailable", "attempt": attempts,
			})
			press(state, "enter")
			// A recovery in progress gets its own time: the sync it starts
			// can wait out the server's plugins again.
			deadline = later(deadline, now.Add(opencodePickerTimeout+opencodeComposerTimeout/2))
		case prompt.OpenCodePickerCurrent:
			if !pressed(state) {
				press(state, "enter")
			}
		case prompt.OpenCodePicker:
			// Still listing, or the session's directory is not among the
			// worktrees. Enter would move the session elsewhere, so close the
			// picker once it has had its time; the location screen behind it
			// counts against the attempts.
			if pickerSince.IsZero() {
				pickerSince = now
			} else if now.Sub(pickerSince) >= opencodePickerTimeout && !pressed(state) {
				press(state, "esc")
				if attempts >= opencodeLocationAttempts {
					return errOpenCodeLocation
				}
				pickerSince = time.Time{}
			}
		}
		if now.After(deadline) {
			if state == prompt.OpenCodeLocationLost || state == prompt.OpenCodePicker || state == prompt.OpenCodePickerCurrent {
				return errOpenCodeLocation
			}
			return context.DeadlineExceeded
		}
		if err := sleepCtx(ctx, o.timing.promptRecoveryPoll); err != nil {
			return err
		}
	}
}

// later returns the later of a and b.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
