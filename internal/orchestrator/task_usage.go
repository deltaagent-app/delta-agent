package orchestrator

import (
	"context"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// loadTaskUsages reads each task's usage over every run, with each part
// labeled like the switch status line names a subscription and model. On a
// read failure it logs and returns nil so callers can fall back to the latest
// run's usage.
func (o *Orchestrator) loadTaskUsages(ctx context.Context, taskIDs []string) map[string]*model.TaskUsage {
	if len(taskIDs) == 0 {
		return map[string]*model.TaskUsage{}
	}
	usages, err := o.st.TaskUsages(ctx, taskIDs)
	if err != nil {
		o.log.Debug("task usages", "err", err)
		return nil
	}
	o.labelTaskUsages(ctx, usages)
	return usages
}

// labelTaskUsages fills each part's display label. Claude account labels are
// read once per call; unknown or unreadable accounts keep their id.
func (o *Orchestrator) labelTaskUsages(ctx context.Context, usages map[string]*model.TaskUsage) {
	accountLabels := map[string]string{}
	needsAccounts := false
	for _, u := range usages {
		for _, p := range u.Breakdown {
			account := strings.TrimSpace(p.AgentAccount)
			if p.AgentKind == transcript.AgentClaude && account != "" && account != DefaultClaudeAccountID {
				needsAccounts = true
				break
			}
		}
		if needsAccounts {
			break
		}
	}
	if needsAccounts {
		if accounts, err := o.ClaudeAccountConfigs(ctx); err == nil {
			for _, acct := range accounts {
				if acct.ID == DefaultClaudeAccountID {
					continue
				}
				if label := strings.TrimSpace(acct.Label); label != "" {
					accountLabels[acct.ID] = label
				}
			}
		} else {
			o.log.Debug("task usage account labels", "err", err)
		}
	}
	for _, u := range usages {
		for i := range u.Breakdown {
			p := &u.Breakdown[i]
			kindLabel := p.AgentKind
			if spec, ok := agentSpecFor(p.AgentKind); ok && strings.TrimSpace(spec.Label) != "" {
				kindLabel = spec.Label
			}
			accountLabel := ""
			if p.AgentKind == transcript.AgentClaude {
				account := strings.TrimSpace(p.AgentAccount)
				if account == "" || account == DefaultClaudeAccountID {
					accountLabel = "Default"
				} else if label, ok := accountLabels[account]; ok {
					accountLabel = label
				} else {
					accountLabel = account
				}
			}
			p.Label = switchDisplayLabel(kindLabel, accountLabel, p.Model)
		}
	}
}

func taskIDsOf(tasks []model.Task) []string {
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	return ids
}

// taskUsageSummaryOf reduces a task's usage to the cost-only summary list rows
// carry, falling back to the latest run's usage when the aggregate is absent.
func taskUsageSummaryOf(usage *model.TaskUsage, run *model.RunSummary) *model.TaskUsageSummary {
	if usage != nil {
		return &model.TaskUsageSummary{CostUSD: usage.CostUSD}
	}
	if run != nil && run.Usage != nil {
		return &model.TaskUsageSummary{CostUSD: run.Usage.CostUSD}
	}
	return nil
}

// taskUsageFromRun is the fallback for a task whose aggregated usage could not
// be read: the latest run's usage, without a breakdown.
func taskUsageFromRun(run *model.Run) *model.TaskUsage {
	if run == nil || run.Usage == nil {
		return nil
	}
	u := run.Usage
	return &model.TaskUsage{
		Input: u.Input, Output: u.Output, Reasoning: u.Reasoning,
		CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, CostUSD: u.CostUSD,
	}
}
