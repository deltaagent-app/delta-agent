package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// usageReport is what a run stores of its source's usage: the session's
// totals and the run's own context figures (nil until the log shows a call
// of the run, and for sources that cannot tell).
type usageReport struct {
	usage   model.Usage
	context *model.RunContext
}

// reportOf converts a transcript usage report to the stored form.
func reportOf(u transcript.Usage) usageReport {
	return usageReport{usage: runUsage(u), context: u.Context}
}

// same reports whether r and o would store the same figures.
func (r usageReport) same(o usageReport) bool {
	if r.usage != o.usage || (r.context == nil) != (o.context == nil) {
		return false
	}
	return r.context == nil || r.context.Equal(*o.context)
}

// contextSince is when a run's context figures start: a resumed run shares
// its agent's log with the attempts before it and counts from its own start;
// any other run has the log to itself and counts all of it, whatever the
// clock of the machine that wrote it.
func contextSince(run model.Run) time.Time {
	if run.Resumed {
		return run.StartedAt
	}
	return time.Time{}
}

// ContextBackfillItem is the context count of one ended run.
type ContextBackfillItem struct {
	Run    model.Run
	Next   *model.RunContext
	Action UsageBackfillAction
	Reason string
}

// PlanContextBackfill counts missing context figures for ended Claude, Codex,
// OpenCode and Agy runs. It reads each local log up to the run's end,
// counting from its start when it resumed a session. It skips remote runs,
// missing logs and runs with no calls. ApplyContextBackfill writes the result.
func PlanContextBackfill(ctx context.Context, st *store.Store, prices *pricing.Catalog) ([]ContextBackfillItem, error) {
	var plan []ContextBackfillItem
	for _, kind := range []string{transcript.AgentClaude, transcript.AgentCodex, transcript.AgentOpenCode, transcript.AgentAgy} {
		runs, err := st.EndedRuns(ctx, kind)
		if err != nil {
			return nil, err
		}
		for _, run := range runs {
			if run.Context != nil {
				continue
			}
			provider := pricingProviderForRun(ctx, st, run)
			item, err := countEndedRunContext(ctx, run, provider, prices)
			if err != nil {
				return nil, err
			}
			plan = append(plan, item)
		}
	}
	return plan, nil
}

func countEndedRunContext(ctx context.Context, run model.Run, pricingProvider string, prices *pricing.Catalog) (ContextBackfillItem, error) {
	item := ContextBackfillItem{Run: run, Action: UsageBackfillSkip}
	skip := func(reason string) (ContextBackfillItem, error) {
		item.Reason = reason
		return item, nil
	}
	if run.RunnerID != "" {
		return skip("the log is on a remote runner")
	}
	path := strings.TrimSpace(run.TranscriptPath)
	if path == "" {
		return skip("no transcript path recorded")
	}
	var until time.Time
	if run.EndedAt != nil {
		until = *run.EndedAt
	}
	var (
		u   transcript.Usage
		err error
	)
	switch run.AgentKind {
	case transcript.AgentClaude:
		u, _, err = transcript.ClaudeLogUsageWithProvider(ctx, path, pricingProvider, contextSince(run), until, prices)
	case transcript.AgentCodex:
		u, err = transcript.CodexLogUsageWithProvider(ctx, path, pricingProvider, contextSince(run), until, prices)
	case transcript.AgentOpenCode:
		if strings.TrimSpace(run.AgentSessionID) == "" {
			return skip("no session id recorded")
		}
		u.Context, err = transcript.OpenCodeLogContext(ctx, path, run.AgentSessionID, contextSince(run), until)
	case transcript.AgentAgy:
		u, err = transcript.AgyLogUsage(ctx, path, contextSince(run), until, prices)
	default:
		return skip("the agent's log does not report its context")
	}
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return item, ctx.Err()
	case errors.Is(err, transcript.ErrNoTranscript):
		return skip("log is gone: " + path)
	default:
		return skip(fmt.Sprintf("cannot read log: %v", err))
	}
	if u.Context == nil {
		return skip("the log shows no call of this run")
	}
	item.Next, item.Action = u.Context, UsageBackfillUpdate
	return item, nil
}

// ApplyContextBackfill writes the count of every update item with
// SetRunContext and returns how many runs it wrote. It stops at the first
// error.
func ApplyContextBackfill(ctx context.Context, st *store.Store, plan []ContextBackfillItem) (int, error) {
	written := 0
	for _, item := range plan {
		if item.Action != UsageBackfillUpdate || item.Next == nil {
			continue
		}
		if err := st.SetRunContext(ctx, item.Run.ID, *item.Next); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}
