package orchestrator

import (
	"context"
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Agent chat and the spend limits.
//
// A message, a report job and a scheduled run cost money like a task's run
// when no subscription pays for them. What they cost counts towards the
// limits for all projects, on the day they started, and what a schedule
// started by itself towards the automation limit too. No project's limit
// counts them: a thread has no project.
//
// A reached limit refuses the next one before anything is asked. A message
// stays in its thread as a failed turn that says when the limit resets, and a
// report job fails the same way, as with a full plan; a due scheduled run is
// skipped, which does not count as a failure; running a schedule by hand is
// refused with a 409. What already runs carries on.
//
// The cost is kept apart from the thread (store.ChatSpend): deleting a chat
// does not lower what was spent, and an alert has nothing private to show.

// chatBilling is the mode a turn on an account is billed under: an API
// key that signs it in pays whatever the account is marked as. Empty is no
// mode yet, which counts like an API key.
func (o *Orchestrator) chatBilling(ctx context.Context, kind, account string) (string, error) {
	pays, err := o.paysPerTurn(ctx, kind, account)
	if err != nil {
		return "", err
	}
	if pays {
		return model.BillingAPIKey, nil
	}
	return o.st.AgentBilling(ctx, kind, account)
}

// checkChatBudget settles how run is billed and refuses it while a spend
// limit is reached. automated is set for a run a schedule started by itself,
// which the automation limit bounds too.
func (o *Orchestrator) checkChatBudget(ctx context.Context, run *chatRun, automated bool) error {
	var hold *model.QueueHold
	billing, err := o.chatBilling(ctx, run.kind(), run.account.ID)
	if err == nil {
		run.billing = billing
		if !model.BillingCounted(billing) {
			return nil
		}
		now := time.Now()
		var status model.SpendStatus
		if status, err = o.platformSpend(ctx, now, false); err == nil {
			if o.codexUnpriced(run, status) {
				return errCodexUnpriced(run.model)
			}
			hold = platformCostHold(status, run.task(), func() bool { return automated }, now)
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			o.log.Error("check an Agent chat against the spend limits", "err", err)
		}
		return err
	}
	if hold == nil {
		return nil
	}
	run.ran.ResetsAt = hold.ResetsAt
	return &ProjectCostError{Hold: *hold}
}

// budgetReached is the reason a spend limit refused a chat with err, or empty
// for another error.
func budgetReached(err error) string {
	var refused *ProjectCostError
	if errors.As(err, &refused) {
		return refused.Hold.Reason
	}
	return ""
}

// recordChatSpend counts what a turn or report job cost, however it ended.
func (o *Orchestrator) recordChatSpend(run *chatRun, started time.Time, usage *model.Usage, automated bool) {
	if usage == nil || usage.CostUSD <= 0 || !model.BillingCounted(run.billing) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := o.st.AddChatSpend(ctx, store.ChatSpend{
		StartedAt: started, Kind: run.ran.Kind, Account: run.ran.Account, Billing: run.billing,
		CostUSD: usage.CostUSD, Automated: automated,
	}); err != nil {
		o.log.Error("record what an Agent chat cost", "err", err)
		return
	}
	o.kickSpendAlerts()
}
