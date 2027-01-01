package orchestrator

import (
	"context"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// turnErrorBytes caps the error of a turn kept on the timeline. The
// conversation has it whole.
const turnErrorBytes = 1 << 10

// turnError is the error the agent's own log gives for turn, which has just
// settled: the runtime sees an agent whose provider refused the request go idle
// like any other. "" when the turn ended well or the log does not tell. Only
// OpenCode's does (transcript.LastTurn). Its end can be written just after the
// screen went idle, so the log is read again for up to timing.turnEndWait.
func (o *Orchestrator) turnError(ctx context.Context, taskID, runID string, turn int64) string {
	ctx, cancel := context.WithTimeout(ctx, o.timing.turnEndWait)
	defer cancel()
	for {
		o.mu.Lock()
		ar, ok := o.active[taskID]
		if ok && ar.run.ID == runID && ar.run.Transport == model.TransportAppServer {
			run, projectID := ar.run, ar.task.ProjectID
			o.mu.Unlock()
			return o.codexTurnError(ctx, run, projectID)
		}
		if !ok || ar.run.ID != runID || ar.turnID != turn || ar.run.AgentKind != transcript.AgentOpenCode {
			o.mu.Unlock()
			return ""
		}
		run, projectID := ar.run, ar.task.ProjectID
		o.mu.Unlock()

		// The tailer records the path once it has found the log.
		if run.TranscriptPath != "" {
			end, err := o.lastTurn(ctx, run)
			switch {
			case err != nil:
				if ctx.Err() == nil {
					o.log.Debug("read the end of a turn", "task", taskID, "run", runID, "err", err)
				}
				return ""
			case end.Ended && end.Error == "":
				return ""
			case end.Ended:
				return o.maskedTurnError(context.WithoutCancel(ctx), projectID, end.Error)
			}
		}
		if sleepCtx(ctx, o.timing.turnEndPoll) != nil {
			return ""
		}
	}
}

// maskedTurnError is text as the timeline may keep it: masked like the
// agent's messages, and nothing while the masker cannot open the project's
// values.
func (o *Orchestrator) maskedTurnError(ctx context.Context, projectID, text string) string {
	if o.maskBlocked(ctx, projectID) {
		return ""
	}
	return clipText(o.maskerFor(ctx, projectID).Mask(text), turnErrorBytes)
}

// lastTurn is transcript.LastTurn for a run's log, read on the machine that
// holds it. A runner from before it knew the read refuses.
func (o *Orchestrator) lastTurn(ctx context.Context, run model.Run) (transcript.TurnEnd, error) {
	src := o.runLogOf(run)
	if src.runner == "" {
		return transcript.LastTurn(ctx, src.kind, src.path, src.session)
	}
	out, err := o.pendingOnRunner(ctx, src, runnerapi.PendingLastTurn)
	return out.Turn, err
}
