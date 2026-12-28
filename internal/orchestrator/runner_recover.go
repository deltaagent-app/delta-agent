package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// The boot-time recovery of ended runs' conversations (recover.go) reads
// each agent's own log, which for a run on a remote runner is on the runner.
// The server cannot reach a runner at boot, so a runner's ended
// runs are recovered when it connects, after its live runs are reconciled,
// once per runner for each start of this process, as this machine's are
// once per boot. The runner finds the log the way it finds a live run's (by
// session id, or by the brief up to the run's end) and serves it through
// the same open-log handle; the import, the masking and the usage are this
// side's, as for a local run. An ended Claude run's usage is recounted by
// the runner, which holds the log (transcript.ClaudeLogUsageWithProvider
// with the task's pricing provider and the runner's prices, as its live runs
// are priced there).

// runnerRecountTimeout bounds one recount of a Claude log on a runner, as
// the runner bounds it.
const runnerRecountTimeout = 2 * time.Minute

// recoverRunnerTranscripts is recoverEndedTranscripts for the ended runs of
// a runner that just connected. A pass the runner left before its end runs
// again on its next connection.
func (o *Orchestrator) recoverRunnerTranscripts(rc *runnerConn) {
	if o.tr == nil || !rc.hello.Has(runnerapi.FeatureUpkeep) || rc.facts == nil {
		return
	}
	o.runnersMu.RLock()
	done := o.runnersRecovered[rc.id]
	o.runnersMu.RUnlock()
	if done {
		return
	}
	ctx := rc.ctx
	runs, err := o.recoverableEndedRuns(ctx)
	if err != nil {
		o.log.Warn("runner recovery: list runs to recover", "runner", rc.id, "err", err)
		return
	}
	for _, run := range runs {
		if ctx.Err() != nil || o.runnerConn(rc.id) != rc {
			return
		}
		if run.RunnerID != rc.id {
			continue
		}
		o.recoverEndedRun(ctx, run)
	}
	o.runnersMu.Lock()
	o.runnersRecovered[rc.id] = true
	o.runnersMu.Unlock()
}

// openRunnerRecovery finds and opens an ended run's log on its runner: by
// its session id, or by the brief it starts with between its start and
// until.
func (o *Orchestrator) openRunnerRecovery(ctx context.Context, task model.Task, run model.Run, until time.Time) (transcript.Source, string, string, error) {
	rc := o.runnerConn(run.RunnerID)
	switch {
	case rc == nil:
		return nil, "", "", fmt.Errorf("runner %s is not connected", run.RunnerID)
	case !rc.hello.Has(runnerapi.FeatureUpkeep):
		return nil, "", "", errors.New("the runner is of an older build")
	}
	repo := task.RepoPath
	if run.WorktreePath != "" {
		repo = run.WorktreePath
	}
	req := runnerapi.TranscriptOpenRequest{
		Ref: runnerapi.RunRef{
			AgentKind: run.AgentKind, AgentSessionID: run.AgentSessionID, RepoPath: repo, Cwd: repo,
			PricingProvider: pricingProviderForTaskRun(task, run),
		},
		Prompt: task.Prompt, StartedAt: run.StartedAt, Until: until, Since: contextSince(run), ContextUntil: run.EndedAt,
	}
	// The run's logs are where its agent wrote them on that runner, whichever
	// machine the task is on now.
	on := task
	on.RunnerID = run.RunnerID
	if !o.locateRunnerLogs(ctx, on, run, &req.Ref) {
		return nil, "", "", errors.New("could not ask the runner where the run's logs are")
	}
	var resp runnerapi.TranscriptOpenResponse
	if err := rc.call(ctx, runnerapi.PathTranscriptOpen, req, &resp); err != nil {
		return nil, "", "", err
	}
	if !resp.Found {
		return nil, "", "", fmt.Errorf("%w: not found on the runner", transcript.ErrNoTranscript)
	}
	session := resp.Session
	if session == "" {
		session = run.AgentSessionID
	}
	src := &remoteSource{o: o, runnerID: run.RunnerID, open: req, handle: resp.Handle}
	src.open.Ref.AgentSessionID = session
	return src, session, resp.Path, nil
}

// runnerClaudeLogCount counts a Claude log on runner runnerID; false when
// the runner is away or cannot.
func (o *Orchestrator) runnerClaudeLogCount(runnerID, pricingProvider string) (claudeLogCount, bool) {
	rc := o.runnerConn(runnerID)
	if rc == nil || !rc.hello.Has(runnerapi.FeatureUpkeep) {
		return nil, false
	}
	return func(ctx context.Context, path string, since, until time.Time) (transcript.Usage, float64, error) {
		var out runnerapi.ClaudeLogRecountResponse
		err := rc.callWithin(ctx, runnerRecountTimeout, runnerapi.PathClaudeLogRecount,
			runnerapi.ClaudeLogRecountRequest{Path: path, Since: since, Until: until, PricingProvider: pricingProvider}, &out)
		if runnerapi.IsCode(err, runnerapi.CodeNoTranscript) {
			return transcript.Usage{}, 0, fmt.Errorf("%w: %v", transcript.ErrNoTranscript, err)
		}
		if err != nil {
			return transcript.Usage{}, 0, err
		}
		return out.Usage.Transcript(), out.Recorded, nil
	}, true
}
