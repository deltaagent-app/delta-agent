package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Delta Agent used to store a token from `claude setup-token` for a Claude
// account. It takes no new one (docs/notes/claude-sign-in-policy.md). A token
// stored before keeps its runs going for claudeTokenGrace from the first boot
// of a version that says so, so nobody is cut off in the middle of work, and
// is then deleted. Settings, `delta-agent doctor` and Settings › Health name
// the accounts and what to do meanwhile.
//
// Deleting the value touches neither the account nor its tasks: the next run
// signs in from the account's folder, or fails with the steps to sign in.
const claudeTokenGrace = 30 * 24 * time.Hour

// claudeTokenPass gives the held tokens an end and deletes those that reached
// theirs. It runs at boot and daily with the retention loop.
func (o *Orchestrator) claudeTokenPass(ctx context.Context, now time.Time) {
	if err := o.st.RetireClaudeTokens(ctx, now.Add(claudeTokenGrace)); err != nil {
		if ctx.Err() == nil {
			o.log.Warn("set the end of stored Claude tokens", "err", err)
		}
		return
	}
	accounts, err := o.st.DeleteRetiredClaudeTokens(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("delete stored Claude tokens", "err", err)
		}
		return
	}
	for _, account := range accounts {
		o.log.Info("deleted the stored Claude token of an account; sign Claude Code in for it or store an API key", "account", account)
		o.agentLoginChanged(context.WithoutCancel(ctx), "expired", transcript.AgentClaude, account, model.LoginOAuthToken)
	}
}

// claudeTokenRemoved reports whether Delta Agent deleted the token it held for
// account and nothing was stored since. Where several accounts share one home,
// such an account must not fall back to whoever is signed in there.
func (o *Orchestrator) claudeTokenRemoved(ctx context.Context, account string) (bool, error) {
	ends, err := o.st.ListClaudeTokenRetirements(ctx)
	if err != nil {
		return false, err
	}
	return !ends[account].RemovedAt.IsZero(), nil
}

// claudeTokenOnRunner refuses a stored token for a run on a runner that is not
// marked as the person's own machine. An API key has no such limit.
func (o *Orchestrator) claudeTokenOnRunner(ctx context.Context, runnerID, account string) error {
	if runnerID == "" {
		return nil
	}
	r, err := o.st.GetRunner(ctx, runnerID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("read the runner's settings: %w", err)
	}
	if err == nil && r.OwnMachine {
		return nil
	}
	return fmt.Errorf("the stored token of Claude account %s goes only to your own machines, and runner %s is not marked as one: "+
		"sign Claude Code in on that runner and remove the token, store an API key under Settings › Subscriptions › Advanced, "+
		"or mark the runner as your own machine under Settings › Remote runners", account, o.runnerName(ctx, runnerID))
}
