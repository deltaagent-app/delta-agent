package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// runFixUsage is `delta-agent doctor --fix-usage`. It recounts the token usage
// of ended Claude runs that were stored before usage was summed over every
// API call, and takes their cost from Claude Code's exit record plus the list
// price of the calls it does not cover, so a killed run gets an estimate. It
// also lowers an earlier attempt that holds the usage of a later attempt
// sharing its log, which boot transcript recovery once stored. Then it prices
// the ended Codex, OpenCode and Antigravity CLI runs stored without a cost,
// and counts the context figures (start, peak, compactions, cache rewrites) of
// the ended Claude, Codex, OpenCode and Antigravity CLI runs stored without
// them. List prices come
// from the cached model price catalog (or the built-in snapshot; it fetches
// nothing). It can
// run beside the server: once a run has ended, the server writes its usage
// only in its boot-time transcript recovery and in the read of the agent's
// exit record in the seconds after the end, which counts the same log.
func runFixUsage(cfg config.Config, dryRun bool) error {
	// A recorded log can be in a task's own home, which its agent writes in.
	taskhome.Confine(cfg.Storage.DataDir)
	st, err := store.Open(cfg.Server.DB, storeOptions(cfg, nil)...)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = st.Close() }()

	prices := pricing.NewCatalog()
	(&pricing.Refresher{Catalog: prices, CachePath: cfg.Pricing.CachePath}).LoadCache()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return fixUsage(ctx, st, prices, cfg.Storage.BackupDir, dryRun, time.Now(), os.Stdout)
}

// fixUsage prints the Claude recount and the Codex/OpenCode/Antigravity CLI
// pricing of every ended run and, unless dryRun is set or nothing changes,
// backs the database up to backupDir before it writes a single row.
func fixUsage(ctx context.Context, st *store.Store, prices *pricing.Catalog, backupDir string, dryRun bool, now time.Time, w io.Writer) error {
	fmt.Fprintln(w, "\nRecounting the token usage and cost of ended Claude runs")
	claude, err := orchestrator.PlanClaudeUsageBackfill(ctx, st, prices)
	if err != nil {
		return err
	}
	updates := printUsagePlan(w, claude, "ended Claude run(s)")

	fmt.Fprintln(w, "\nPricing the ended Codex, OpenCode and Antigravity CLI runs stored without a cost")
	costs, err := orchestrator.PlanCostBackfill(ctx, st, prices)
	if err != nil {
		return err
	}
	updates += printUsagePlan(w, costs, "ended Codex, OpenCode and Antigravity CLI run(s)")

	fmt.Fprintln(w, "\nCounting the context of the ended Claude, Codex, OpenCode and Antigravity CLI runs stored without it")
	contexts, err := orchestrator.PlanContextBackfill(ctx, st, prices)
	if err != nil {
		return err
	}
	updates += printContextPlan(w, contexts)

	switch {
	case updates == 0:
		fmt.Fprintln(w, "OK    nothing to change")
		return nil
	case dryRun:
		fmt.Fprintln(w, "INFO  dry run: no backup taken and nothing written")
		return nil
	}

	backup := filepath.Join(backupDir, store.BackupFileName(now, "before-fix-usage"))
	if err := st.BackupCompressed(ctx, backup); err != nil {
		return fmt.Errorf("backup before rewriting usage (nothing was written): %w", err)
	}
	fmt.Fprintf(w, "OK    backup written to %s\n", backup)

	written, err := orchestrator.ApplyUsageBackfill(ctx, st, append(claude, costs...))
	if err != nil {
		return fmt.Errorf("rewrote %d of %d run(s) before failing; restore %s to undo: %w", written, updates, backup, err)
	}
	counted, err := orchestrator.ApplyContextBackfill(ctx, st, contexts)
	if err != nil {
		return fmt.Errorf("rewrote %d of %d run(s) before failing; restore %s to undo: %w", written+counted, updates, backup, err)
	}
	fmt.Fprintf(w, "OK    rewrote the usage of %d run(s) and counted the context of %d; restore %s to undo\n", written, counted, backup)
	return nil
}

// printContextPlan lists the runs whose context the backfill counts, and
// its skips, then its counts, and returns how many runs it writes.
func printContextPlan(w io.Writer, plan []orchestrator.ContextBackfillItem) int {
	var updates, skipped int
	for _, item := range plan {
		switch item.Action {
		case orchestrator.UsageBackfillUpdate:
			updates++
			c := item.Next
			fmt.Fprintf(w, "FIX   %s (task %s, attempt %d)  context: start %d, peak %d, %d compaction(s), %d cache rewrite(s)\n",
				item.Run.ID, item.Run.TaskID, item.Run.Attempt, c.StartTokens, c.PeakTokens, c.Compactions, c.CacheRewrites)
		case orchestrator.UsageBackfillSkip:
			skipped++
			fmt.Fprintf(w, "SKIP  %s (task %s, attempt %d)  %s\n",
				item.Run.ID, item.Run.TaskID, item.Run.Attempt, item.Reason)
		}
	}
	fmt.Fprintf(w, "      %d ended Claude, Codex, OpenCode and Antigravity CLI run(s) without context figures: %d to count, %d skipped\n",
		len(plan), updates, skipped)
	return updates
}

// printUsagePlan lists a plan's changes and skips, then its counts, and
// returns how many runs it updates.
func printUsagePlan(w io.Writer, plan []orchestrator.UsageBackfillItem, what string) int {
	var updates, unchanged, skipped int
	for _, item := range plan {
		switch item.Action {
		case orchestrator.UsageBackfillUpdate:
			updates++
			change := usageChange(item.Stored, item.Next)
			if item.Reason != "" {
				change += "  (" + item.Reason + ")"
			}
			fmt.Fprintf(w, "FIX   %s (task %s, attempt %d)  %s\n",
				item.Run.ID, item.Run.TaskID, item.Run.Attempt, change)
		case orchestrator.UsageBackfillUnchanged:
			unchanged++
		case orchestrator.UsageBackfillSkip:
			skipped++
			fmt.Fprintf(w, "SKIP  %s (task %s, attempt %d)  %s\n",
				item.Run.ID, item.Run.TaskID, item.Run.Attempt, item.Reason)
		}
	}
	fmt.Fprintf(w, "      %d %s: %d to update, %d already correct, %d skipped\n",
		len(plan), what, updates, unchanged, skipped)
	return updates
}

// usageChange renders the token counters and cost that a recount changes.
func usageChange(from, to model.Usage) string {
	var parts []string
	for _, c := range []struct {
		label string
		a, b  int64
	}{
		{"input", from.Input, to.Input},
		{"output", from.Output, to.Output},
		{"reasoning", from.Reasoning, to.Reasoning},
		{"cache read", from.CacheRead, to.CacheRead},
		{"cache write", from.CacheWrite, to.CacheWrite},
	} {
		if c.a != c.b {
			parts = append(parts, fmt.Sprintf("%s %d -> %d", c.label, c.a, c.b))
		}
	}
	if from.CostUSD != to.CostUSD {
		parts = append(parts, fmt.Sprintf("cost $%.4f -> $%.4f", from.CostUSD, to.CostUSD))
	}
	if from.Model != to.Model {
		parts = append(parts, fmt.Sprintf("model %q -> %q", from.Model, to.Model))
	}
	return strings.Join(parts, ", ")
}
