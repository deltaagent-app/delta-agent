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

// UsageBackfillAction is what the Claude usage backfill does with one run.
type UsageBackfillAction string

const (
	// UsageBackfillUpdate rewrites the stored usage with the recount.
	UsageBackfillUpdate UsageBackfillAction = "update"
	// UsageBackfillUnchanged means the stored usage already matches.
	UsageBackfillUnchanged UsageBackfillAction = "unchanged"
	// UsageBackfillSkip leaves the run alone; Reason says why.
	UsageBackfillSkip UsageBackfillAction = "skip"
)

// UsageBackfillItem is the recount of one ended Claude run.
type UsageBackfillItem struct {
	Run    model.Run
	Stored model.Usage
	Next   model.Usage
	Action UsageBackfillAction
	Reason string
	// Context is the recount's context figures, nil when it has none. The
	// usage backfill does not write them (PlanContextBackfill does); boot
	// transcript recovery stores them with the recount.
	Context *model.RunContext

	// below marks a skip whose recount is lower than the stored figures, and
	// ownCost is that recount's cost: the run's own as of its end.
	// PlanClaudeUsageBackfill uses both to repair a row that holds a later
	// attempt's usage.
	below   bool
	ownCost float64
}

// PlanClaudeUsageBackfill recounts the token usage of every ended Claude run
// from its session log. It reads only; ApplyUsageBackfill writes the result.
//
// Before usage was summed over every API call, a Claude run stored the usage
// of its newest call. Live runs recount themselves on the next tail, but an
// ended run keeps the undercount until this recount replaces it.
//
// Each run is counted up to its own ended_at. A resumed attempt shares the
// session log with the attempt before it, so every attempt keeps the session
// total as of its end and Insights' subtraction of the previous attempt
// leaves each one its own share. A run whose log is gone, or whose recount
// falls below what is stored (the log was rewritten), is skipped, unless the
// stored figures are a later attempt's usage (repairLaterUsage). The cost is
// the newest cost-state record Claude Code wrote by the run's end plus the
// list price of the calls made after it, or the list price of every call
// without one, as a live source reports it: a killed run, which wrote no
// record, gets its estimate. A recount that prices nothing keeps the stored
// cost, and the context window, which the log does not report, is kept too.
func PlanClaudeUsageBackfill(ctx context.Context, st *store.Store, prices *pricing.Catalog) ([]UsageBackfillItem, error) {
	runs, err := st.EndedRuns(ctx, transcript.AgentClaude)
	if err != nil {
		return nil, err
	}
	plan := make([]UsageBackfillItem, 0, len(runs))
	for _, run := range runs {
		provider := pricingProviderForRun(ctx, st, run)
		item, err := recountClaudeRun(ctx, run, provider, prices)
		if err != nil {
			return nil, err
		}
		if item.below {
			if item, err = repairLaterUsage(ctx, st, item, provider, prices); err != nil {
				return nil, err
			}
		}
		plan = append(plan, item)
	}
	return plan, nil
}

// repairLaterUsage reconsiders a run whose recount is below what is stored.
// Boot transcript recovery once stored the whole session log's usage on an
// ended Claude run, so an earlier attempt that shares its log with a later,
// resumed one kept the later attempts' usage as well, and Insights gave them
// none. Such a row holds exactly the log as it stood when a later attempt
// started, or the whole log, while that count already includes usage of a
// later attempt. When the stored tokens and cost equal one of those counts,
// the run gets its own recount, lower than what is stored, and its own cost
// as of its end: the stored cost was a later attempt's. Those rows were
// written before Delta Agent priced Claude calls, so their cost is compared with
// the count's cost-state record alone. Any other row stays skipped, because
// its log may have been rewritten.
func repairLaterUsage(ctx context.Context, st *store.Store, item UsageBackfillItem, pricingProvider string, prices *pricing.Catalog) (UsageBackfillItem, error) {
	path := strings.TrimSpace(item.Run.TranscriptPath)
	runs, err := st.ListRuns(ctx, item.Run.TaskID)
	if err != nil {
		return item, err
	}
	var later []model.Run
	for _, r := range runs {
		if r.Attempt > item.Run.Attempt && !r.StartedAt.IsZero() && strings.TrimSpace(r.TranscriptPath) == path {
			later = append(later, r)
		}
	}
	if len(later) == 0 {
		return item, nil
	}
	count := func(until time.Time) (model.Usage, bool, error) {
		u, recorded, err := transcript.ClaudeLogUsageWithProvider(ctx, path, pricingProvider, time.Time{}, until, prices)
		if err != nil {
			// A log that cannot be read now leaves the run skipped.
			return model.Usage{}, false, ctx.Err()
		}
		u.CostUSD = recorded
		return runUsage(u), true, nil
	}
	// The log as the first later attempt started holds none of their usage.
	before, ok, err := count(later[0].StartedAt)
	if !ok {
		return item, err
	}
	type cut struct {
		until time.Time
		label string
	}
	var cuts []cut
	for _, r := range later[1:] {
		cuts = append(cuts, cut{r.StartedAt, fmt.Sprintf("as of attempt %d's start", r.Attempt)})
	}
	cuts = append(cuts, cut{label: "in full"})
	for _, c := range cuts {
		u, ok, err := count(c.until)
		if !ok {
			return item, err
		}
		if sameTokens(u, before) || !sameTokens(u, item.Stored) || u.CostUSD != item.Stored.CostUSD {
			continue
		}
		item.Next.CostUSD = item.ownCost
		item.Action = UsageBackfillUpdate
		item.Reason = "held later attempts' usage: the shared log " + c.label
		return item, nil
	}
	return item, nil
}

// sameTokens reports whether every token counter of a equals b's.
func sameTokens(a, b model.Usage) bool {
	return a.Input == b.Input && a.Output == b.Output && a.Reasoning == b.Reasoning &&
		a.CacheRead == b.CacheRead && a.CacheWrite == b.CacheWrite
}

// claudeLogCount counts a Claude log's usage up to until, and its context
// from since, as transcript.ClaudeLogUsage does: this machine's file, or a
// runner's.
type claudeLogCount func(ctx context.Context, path string, since, until time.Time) (transcript.Usage, float64, error)

// recountClaudeRun recounts an ended Claude run whose log is on this
// machine. `delta-agent doctor --fix-usage` opens only the database, so a
// runner's run is skipped: the server recounts one through its runner
// (storeClaudeRecount).
func recountClaudeRun(ctx context.Context, run model.Run, pricingProvider string, prices *pricing.Catalog) (UsageBackfillItem, error) {
	if run.RunnerID != "" {
		item := UsageBackfillItem{Run: run, Action: UsageBackfillSkip, Reason: "the log is on a remote runner"}
		if run.Usage != nil {
			item.Stored = *run.Usage
		}
		return item, nil
	}
	return recountClaudeRunWith(ctx, run, func(ctx context.Context, path string, since, until time.Time) (transcript.Usage, float64, error) {
		return transcript.ClaudeLogUsageWithProvider(ctx, path, pricingProvider, since, until, prices)
	})
}

// recountClaudeRunWith recounts an ended Claude run's log with count, up to
// the run's end, and says what the stored usage would become.
func recountClaudeRunWith(ctx context.Context, run model.Run, count claudeLogCount) (UsageBackfillItem, error) {
	item := UsageBackfillItem{Run: run}
	if run.Usage != nil {
		item.Stored = *run.Usage
	}
	skip := func(reason string) (UsageBackfillItem, error) {
		item.Action, item.Reason = UsageBackfillSkip, reason
		return item, nil
	}
	path := strings.TrimSpace(run.TranscriptPath)
	if path == "" {
		return skip("no transcript path recorded")
	}
	var until time.Time
	if run.EndedAt != nil {
		until = *run.EndedAt
	}
	u, _, err := count(ctx, path, contextSince(run), until)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return item, ctx.Err()
	case errors.Is(err, transcript.ErrNoTranscript):
		return skip("log is gone: " + path)
	default:
		return skip(fmt.Sprintf("cannot read log: %v", err))
	}

	next := item.Stored
	next.Input, next.Output, next.Reasoning = u.Input, u.Output, u.Reasoning
	next.CacheRead, next.CacheWrite = u.CacheRead, u.CacheWrite
	if u.Model != "" {
		next.Model = u.Model
	}
	if u.CostUSD > 0 {
		next.CostUSD = u.CostUSD
	}
	item.Next = next
	item.Context = u.Context
	switch {
	case next == item.Stored:
		item.Action = UsageBackfillUnchanged
	case tokensBelow(next, item.Stored):
		item.below, item.ownCost = true, u.CostUSD
		return skip("recount is below the stored figures; the log may have been rewritten")
	default:
		item.Action = UsageBackfillUpdate
	}
	return item, nil
}

// tokensBelow reports whether any token counter of a is lower than b's. A
// sum over every call can never be below the one call a run used to store.
func tokensBelow(a, b model.Usage) bool {
	return a.Input < b.Input || a.Output < b.Output || a.Reasoning < b.Reasoning ||
		a.CacheRead < b.CacheRead || a.CacheWrite < b.CacheWrite
}

// ApplyUsageBackfill writes the recount of every update item with
// SetRunUsage and returns how many runs it rewrote. It stops at the first
// error; take a backup before calling it.
func ApplyUsageBackfill(ctx context.Context, st *store.Store, plan []UsageBackfillItem) (int, error) {
	written := 0
	for _, item := range plan {
		if item.Action != UsageBackfillUpdate {
			continue
		}
		if err := st.SetRunUsage(ctx, item.Run.ID, item.Next); err != nil {
			return written, err
		}
		written++
	}
	return written, nil
}
