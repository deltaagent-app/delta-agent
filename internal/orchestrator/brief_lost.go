package orchestrator

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// briefPlace is where an agent's screen shows the run's brief, for afterDialog's
// watch once a startup dialog was answered.
type briefPlace int

const (
	// briefUnknown: no input box is drawn (a redraw, a full-screen view), so
	// the screen tells nothing.
	briefUnknown briefPlace = iota
	// briefWaiting: the brief is in the input box, unsent.
	briefWaiting
	// briefSent: the box is empty and the brief is echoed above it.
	briefSent
	// briefLost: the box is drawn and the brief is in neither place.
	briefLost
)

// losesBrief reports whether an agent of kind can drop a brief typed before a
// startup dialog: see afterDialog.
func losesBrief(kind string) bool {
	return kind == transcript.AgentCodex || kind == transcript.AgentAgy
}

// briefOn reads where screen (plain text) of an agent of kind shows typed.
func briefOn(kind, screen, typed string) briefPlace {
	if kind == transcript.AgentAgy {
		return agyBriefOn(screen, typed)
	}
	waiting, drawn := promptInCodexInput(screen, typed)
	switch {
	case !drawn:
		return briefUnknown
	case waiting:
		return briefWaiting
	case promptOnScreen(screen, typed):
		return briefSent
	}
	return briefLost
}

// agyBanner is the first row Antigravity CLI draws with its input box.
const agyBanner = "Antigravity CLI "

// agyBriefOn is briefOn for Antigravity CLI. Its input box lies between the
// last two rules on the screen. Text typed before it drew anything was echoed
// by the terminal and shows above its banner: it never got that.
func agyBriefOn(screen, typed string) briefPlace {
	lines := strings.Split(screen, "\n")
	bottom, top := -1, -1
	for i := len(lines) - 1; i >= 0 && top < 0; i-- {
		if l := strings.TrimSpace(lines[i]); len(l) < 3*len("─") || strings.Trim(l, "─") != "" {
			continue
		}
		if bottom < 0 {
			bottom = i
		} else {
			top = i
		}
	}
	if top < 0 || top+1 >= bottom || !strings.HasPrefix(strings.TrimSpace(lines[top+1]), ">") {
		return briefUnknown
	}
	if promptOnScreen(strings.Join(lines[top+1:bottom], "\n"), typed) {
		return briefWaiting
	}
	banner := -1
	for i, l := range lines[:top] {
		if strings.Contains(l, agyBanner) {
			banner = i
		}
	}
	switch {
	case promptOnScreen(strings.Join(lines[banner+1:top], "\n"), typed):
		return briefSent
	case banner < 0:
		// The conversation scrolled the banner away.
		return briefUnknown
	}
	return briefLost
}

// retypeLostBrief types the run's brief into the agent again, after afterDialog
// found it gone behind an answered startup dialog (see there), and waits for
// the turn it starts. It reports true when the watch is done: the brief was
// taken, by this turn or by one the agent's session log shows already, or it is
// never to be typed again. False keeps the watch going, for an Enter when the
// typed text still waits in the box.
//
// The brief is typed again at most once per run, and never when the run's
// session log already holds it: Codex and Antigravity CLI write that log when
// they start the brief's turn, so a log means the turn ran, whatever the screen shows.
func (o *Orchestrator) retypeLostBrief(ctx context.Context, taskID string, w screenWatch) bool {
	if !o.claimBriefRetype(taskID, w) {
		return true
	}
	if o.tookBrief(taskID, w.runID) {
		o.promptEchoed(taskID, w.runID)
		return true
	}
	o.timeline(ctx, taskID, w.runID, "prompt.retyped", map[string]any{
		"reason": "the brief was gone from the agent's input box after a startup dialog, and it started no turn",
	})
	err := o.promptWhenNamed(ctx, herdr.AgentPromptParams{
		Target: w.target,
		Text:   w.typed,
		Wait: &herdr.PromptWait{
			Until:     []string{"idle", "done", "blocked"},
			TimeoutMS: int(turnTimeout / time.Millisecond),
		},
	})
	if err == nil && o.promptLeftInInput(taskID, w.runID, w.target, w.typed, w.turn) {
		err = errPromptLeftInInput
	}
	switch {
	case err == nil, herdr.IsCode(err, "timeout"):
		// The runtime saw the turn start (and, on timeout, run for
		// turnTimeout): the agent took the brief.
		o.promptEchoed(taskID, w.runID)
		return true
	case herdr.IsCode(err, "agent_prompt_stalled"):
		// Typed, with its Enter lost: the watch presses Enter.
		return false
	case herdr.IsCode(err, "agent_blocked"), herdr.IsCode(err, "agent_not_ready"):
		// Refused before anything was typed. A dialog's answer starts a
		// new watch; an agent not ready yet is tried again by this one.
		o.releaseBriefRetype(taskID, w.runID)
		return herdr.IsCode(err, "agent_blocked")
	}
	o.log.Warn("retype lost brief", "task", taskID, "run", w.runID, "err", err)
	o.timeline(ctx, taskID, w.runID, "prompt.unconfirmed", map[string]any{"error": err.Error()})
	return true
}

// claimBriefRetype claims the one retype of w's brief. It fails when the
// brief was typed again before, or w no longer applies.
func (o *Orchestrator) claimBriefRetype(taskID string, w screenWatch) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != w.runID || ar.turnID != w.turn || ar.initialTyped == "" || ar.briefRetyped {
		return false
	}
	ar.briefRetyped = true
	return true
}

// releaseBriefRetype gives back a claim whose retype typed nothing.
func (o *Orchestrator) releaseBriefRetype(taskID, runID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID {
		ar.briefRetyped = false
	}
}

// tookBrief reports whether a session log of runID's agent in its checkout,
// begun since the run started, holds the task's brief. It is the same lookup
// the transcript tailer starts from (openTranscript, or the runner's for a run
// on a runner), made here directly so a tailer that has not polled yet cannot
// make a taken brief look lost. A runner that cannot be asked counts as
// having the log: the brief is then never typed twice.
func (o *Orchestrator) tookBrief(taskID, runID string) bool {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		o.mu.Unlock()
		return false
	}
	brief, run := ar.task.Prompt, ar.run
	started, runner, kind := run.StartedAt, run.RunnerID, run.AgentKind
	repo := ar.task.RepoPath
	if ar.run.WorktreePath != "" {
		repo = ar.run.WorktreePath
	}
	o.mu.Unlock()
	if strings.TrimSpace(brief) == "" || repo == "" {
		return false
	}
	if runner != "" {
		return o.runnerHasLog(runner, kind, o.runnerRunHome(run), filepath.Clean(repo), brief, started)
	}
	if o.tr == nil {
		return false
	}
	find := transcript.FindCodexSessionByPrompt
	if kind == transcript.AgentAgy {
		find = transcript.FindAgySessionByPrompt
	}
	session, _, err := find(o.tr.At(o.runHome(run)).Home(), filepath.Clean(repo), brief, started, time.Time{})
	return err == nil && session != ""
}

// runnerHasLog asks runner whether a log of an agent of kind in repo begun
// (and home, when it has one of its own) since started holds brief, and closes the log it opened to say so. A runner that
// is away or does not answer counts as having one.
func (o *Orchestrator) runnerHasLog(runner, kind, home, repo, brief string, started time.Time) bool {
	rc := o.runnerConn(runner)
	if rc == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), agentStatusReadTimeout)
	defer cancel()
	var resp runnerapi.TranscriptOpenResponse
	err := rc.call(ctx, runnerapi.PathTranscriptOpen, runnerapi.TranscriptOpenRequest{
		Ref:       runnerapi.RunRef{AgentKind: kind, Home: home, RepoPath: repo, Cwd: repo},
		Prompt:    brief,
		StartedAt: started,
	}, &resp)
	if err != nil {
		return true
	}
	if resp.Handle != "" {
		_ = rc.call(ctx, runnerapi.PathTranscriptClose, runnerapi.HandleRequest{Handle: resp.Handle}, nil)
	}
	return resp.Found
}
