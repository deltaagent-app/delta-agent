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

// PlanCostBackfill prices the ended Codex, OpenCode and Antigravity CLI runs
// that were stored without a cost. It reads only; ApplyUsageBackfill writes
// the result.
//
// Codex and Antigravity CLI report no cost and OpenCode reports none on a
// subscription, so those runs kept their tokens at a cost of zero until
// Delta Agent priced them itself. Each run is priced the way a live source prices
// it, from its log up to its ended_at, so every attempt of a resumed session
// keeps the session's cost as of its end and Insights' subtraction of the
// previous attempt leaves each one its share. A Codex or Antigravity CLI run
// also gets the model its log names. A run that has a cost keeps it, and its
// tokens never change.
func PlanCostBackfill(ctx context.Context, st *store.Store, prices *pricing.Catalog) ([]UsageBackfillItem, error) {
	var plan []UsageBackfillItem
	for _, kind := range []string{transcript.AgentCodex, transcript.AgentOpenCode, transcript.AgentAgy} {
		runs, err := st.EndedRuns(ctx, kind)
		if err != nil {
			return nil, err
		}
		for _, run := range runs {
			provider := pricingProviderForRun(ctx, st, run)
			item, err := priceEndedRun(ctx, run, provider, prices)
			if err != nil {
				return nil, err
			}
			plan = append(plan, item)
		}
	}
	return plan, nil
}

func priceEndedRun(ctx context.Context, run model.Run, pricingProvider string, prices *pricing.Catalog) (UsageBackfillItem, error) {
	item := UsageBackfillItem{Run: run, Action: UsageBackfillUnchanged}
	if run.Usage != nil {
		item.Stored = *run.Usage
	}
	item.Next = item.Stored
	if item.Stored.CostUSD > 0 || !hasTokens(item.Stored) {
		return item, nil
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

	var err error
	switch run.AgentKind {
	case transcript.AgentCodex:
		var u transcript.Usage
		if u, err = transcript.CodexLogUsageWithProvider(ctx, path, pricingProvider, time.Time{}, until, prices); err == nil {
			item.Next.CostUSD = u.CostUSD
			if item.Next.Model == "" {
				item.Next.Model = u.Model
			}
		}
	case transcript.AgentOpenCode:
		item.Next.CostUSD, err = transcript.OpenCodeLogCost(ctx, path, run.AgentSessionID, until, transcriptUsage(item.Stored), prices)
	case transcript.AgentAgy:
		var u transcript.Usage
		if u, err = transcript.AgyLogUsage(ctx, path, time.Time{}, until, prices); err == nil {
			item.Next.CostUSD = u.CostUSD
			if item.Next.Model == "" {
				item.Next.Model = u.Model
			}
		}
	default:
		return item, nil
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

	item.Next.CostUSD = max(item.Next.CostUSD, 0)
	if item.Next == item.Stored {
		if modelListed(run.AgentKind, pricingProvider, item.Next.Model, prices) {
			// A free model: zero is its price.
			return item, nil
		}
		model := item.Next.Model
		if model == "" {
			model = "unknown"
		}
		return skip(fmt.Sprintf("no list price for model %q", model))
	}
	item.Action = UsageBackfillUpdate
	return item, nil
}

// modelListed reports whether a run's stored model has a list price: Codex
// models are priced at its task's provider (opencode-go for Go models), else
// OpenAI's unless the log says otherwise; Antigravity CLI models are priced
// through AgyPrice; OpenCode stores "<provider>/<model>".
func modelListed(kind, provider, model string, prices *pricing.Catalog) bool {
	if kind == transcript.AgentCodex {
		_, ok := transcript.CodexPrice(prices, provider, model)
		return ok
	}
	if kind == transcript.AgentAgy {
		_, ok := transcript.AgyPrice(prices, model)
		return ok
	}
	provider, id, ok := strings.Cut(model, "/")
	if !ok {
		provider, id = "", model
	}
	_, ok = prices.Lookup(provider, id)
	return ok
}

func hasTokens(u model.Usage) bool {
	return u.Input > 0 || u.Output > 0 || u.Reasoning > 0 || u.CacheRead > 0 || u.CacheWrite > 0
}

// transcriptUsage is runUsage's inverse: the stored form as a transcript
// report.
func transcriptUsage(u model.Usage) transcript.Usage {
	return transcript.Usage{
		Input:         u.Input,
		Output:        u.Output,
		Reasoning:     u.Reasoning,
		CacheRead:     u.CacheRead,
		CacheWrite:    u.CacheWrite,
		CostUSD:       u.CostUSD,
		Model:         u.Model,
		ContextWindow: u.ContextWindow,
	}
}
