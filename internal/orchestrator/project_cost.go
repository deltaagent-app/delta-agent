package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// ErrProjectCostPolicyChanged reports a policy edit based on an older revision.
var ErrProjectCostPolicyChanged = errors.New("Project cost policy changed. Review the latest values before saving.")

type ProjectCostError struct {
	Hold model.QueueHold
}

func (e *ProjectCostError) Error() string { return e.Hold.Message }
func (e *ProjectCostError) Unwrap() error { return ErrConflict }

func (o *Orchestrator) ProjectCostStatus(ctx context.Context, id string) (model.ProjectCostStatus, error) {
	policy, revision, err := o.st.ProjectCostPolicy(ctx, id)
	if err != nil {
		return model.ProjectCostStatus{}, err
	}
	return o.projectCostStatus(ctx, id, policy, revision, time.Now())
}

func (o *Orchestrator) SetProjectCostPolicy(ctx context.Context, id string, revision int64, policy model.ProjectCostPolicy) error {
	if revision < 1 {
		return fmt.Errorf("%w: a project cost policy revision is required", ErrInvalid)
	}
	if err := validLimit("monthly limit", policy.MonthlyLimitCents); err != nil {
		return err
	}
	if err := validTaskLimit(policy.TaskLimitCents); err != nil {
		return err
	}
	for _, kind := range policy.AllowedAgentKinds {
		if !o.conf().AllowedAgent(kind) {
			return errAgentNotEnabled(kind)
		}
	}
	for _, account := range policy.AllowedClaudeAccounts {
		if account == "" || account != strings.TrimSpace(account) {
			return fmt.Errorf("%w: specify a Claude account ID or %q", ErrInvalid, DefaultClaudeAccountID)
		}
		if _, err := o.claudeAccount(ctx, account); err != nil {
			return err
		}
	}
	var extra []model.UsagePlan
	for _, plan := range policy.ExtraUsage {
		kind, account, _, err := o.payingPlan(ctx, plan.Kind, plan.Account)
		if err != nil {
			return err
		}
		plan = model.UsagePlan{Kind: kind, Account: account}
		if !slices.Contains(extra, plan) {
			extra = append(extra, plan)
		}
	}
	policy.ExtraUsage = extra
	o.mu.Lock()
	err := o.st.SetProjectCostPolicy(ctx, id, revision, policy)
	if err == nil {
		o.bumpQueueEpochLocked()
	}
	o.mu.Unlock()
	if errors.Is(err, store.ErrProjectCostPolicyChanged) {
		return ErrProjectCostPolicyChanged
	}
	if err == nil {
		o.kickQueue()
		o.kickSpendAlerts()
	}
	return err
}

func (o *Orchestrator) projectCostStatus(ctx context.Context, id string, policy model.ProjectCostPolicy, revision int64, now time.Time) (model.ProjectCostStatus, error) {
	year, month, _ := now.UTC().Date()
	start := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	spent, subscription, err := o.st.ProjectSpendBetween(ctx, id, start, end)
	return model.ProjectCostStatus{
		ProjectCostPolicy: policy, Revision: revision, ProjectID: id,
		SpentUSD: spent, SubscriptionUSD: subscription, ResetsAt: end,
	}, err
}

// projectAdmission reads spend only for projects with a cap. Unfiled tasks
// predate projects and have no project policy.
func (o *Orchestrator) projectAdmission(ctx context.Context, id string, now time.Time) (model.ProjectCostStatus, error) {
	if id == "" {
		return model.ProjectCostStatus{}, nil
	}
	policy, revision, err := o.st.ProjectCostPolicy(ctx, id)
	if err != nil || policy.MonthlyLimitCents == nil {
		return model.ProjectCostStatus{ProjectCostPolicy: policy}, err
	}
	return o.projectCostStatus(ctx, id, policy, revision, now)
}

// projectCostHold decides whether a project's policy holds task. billing is
// the mode of the account task would spend (or, for a follow-up, of the run
// it continues): the budget never holds subscription work, which it does not
// count.
func projectCostHold(status model.ProjectCostStatus, task model.Task, billing string, now time.Time) *model.QueueHold {
	kind, account := usageAccount(task)
	hold := model.QueueHold{Kind: kind, Account: account, Since: now.UTC()}
	switch {
	case status.AllowedAgentKinds != nil && !slices.Contains(status.AllowedAgentKinds, kind):
		hold.Reason = model.QueueHoldProjectAgentRestricted
		hold.Message = fmt.Sprintf("Project policy does not allow the %s agent", kind)
	case claudeAccountID(task) != "" && status.AllowedClaudeAccounts != nil && !slices.Contains(status.AllowedClaudeAccounts, claudeAccountID(task)):
		// A Claude task's account, or the one an OpenCode task on Claude
		// Agent signs Claude Code in to.
		hold.Reason = model.QueueHoldProjectAgentRestricted
		hold.Message = fmt.Sprintf("Project policy does not allow Claude account %s", claudeAccountID(task))
	case model.BillingCounted(billing) && reachedLimit(status.SpentUSD, status.MonthlyLimitCents):
		hold.Reason = model.QueueHoldProjectBudgetReached
		hold.Message = "Project has reached its monthly spend limit"
		hold.ResetsAt = &status.ResetsAt
	default:
		return nil
	}
	return &hold
}

// checkProjectCost refuses a start or a reply that a project or platform
// limit holds (spend_limits.go). billing is the mode the work is billed
// under (taskBilling, runBilling).
func (o *Orchestrator) checkProjectCost(ctx context.Context, task model.Task, billing string) error {
	now := time.Now()
	a, err := o.costAdmission(ctx, task.ProjectID, now)
	if err != nil {
		return err
	}
	if hold := o.costHold(ctx, a, task, billing, now); hold != nil {
		return &ProjectCostError{Hold: *hold}
	}
	return nil
}
