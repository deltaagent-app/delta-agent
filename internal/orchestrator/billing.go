package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Billing modes. Delta Agent prices every run at list rates, but work
// on a subscription costs nothing per token. Each plan that pays for work (a
// Claude account, ChatGPT, OpenCode Go, and OpenCode's Mistral and Google
// plans) has a billing mode a person chooses, and spend limits count only the
// work of plans billed by API key. A plan with no mode yet counts like an API
// key, as every run did before. A run records its plan's mode when it starts
// (model.Run.Billing), so a change applies to work from then on; runs from
// before a mode was chosen follow the plan's current one (the store's
// runBillingSQL).

// billingModes is every stored mode, keyed by agent kind and account, read
// once for a queue pass or a start.
type billingModes map[[2]string]string

func (o *Orchestrator) billingModes(ctx context.Context) (billingModes, error) {
	stored, err := o.st.ListAgentBilling(ctx)
	if err != nil {
		return nil, err
	}
	modes := make(billingModes, len(stored))
	for _, b := range stored {
		modes[[2]string{b.Kind, b.Account}] = b.Billing
	}
	return modes, nil
}

// of is the mode of the account task would run on: "" when none is set.
func (m billingModes) of(task model.Task) string {
	return m[billingAccount(task)]
}

// billingAccount is the account a task bills: the plan that pays for its
// model (planAccount). Claude accounts are "default" or an added account id;
// ChatGPT is Codex's account (""), OpenCode Go is OpenCode's (""), and
// Mistral and Google are OpenCode's provider accounts.
func billingAccount(task model.Task) [2]string {
	kind, account := planAccount(task)
	return [2]string{kind, account}
}

// ListAgentBilling lists every plan Delta Agent can start work on, with its
// billing mode: each Claude account while Claude is configured; ChatGPT while
// Codex or OpenCode is configured; OpenCode Go while OpenCode is, or while
// Claude Code or Codex offers its models (Other models) or may still run them
// on the key Delta Agent holds; OpenCode's
// Mistral and Google plans while OpenCode is configured; and Antigravity CLI
// while agy is configured. Custom agents report no cost and are not listed.
// Plan is the subscription the usage reading last reported for the plan, if
// any; it is a hint only.
func (o *Orchestrator) ListAgentBilling(ctx context.Context) ([]model.AgentBilling, error) {
	stored, err := o.st.ListAgentBilling(ctx)
	if err != nil {
		return nil, err
	}
	snap := o.usage.peek()
	cfg := o.conf()
	claudeAllowed := cfg.AllowedAgent(transcript.AgentClaude)
	codexAllowed := cfg.AllowedAgent(transcript.AgentCodex)
	openCodeAllowed := cfg.AllowedAgent(transcript.AgentOpenCode)
	agyAllowed := cfg.AllowedAgent(transcript.AgentAgy)
	out := make([]model.AgentBilling, 0, 7)
	add := func(kind, account, label string) {
		entry := model.AgentBilling{Kind: kind, Account: account, Label: label}
		for _, b := range stored {
			if b.Kind == kind && b.Account == account {
				entry.Billing, entry.UpdatedAt = b.Billing, b.UpdatedAt
			}
		}
		for _, p := range snap.Providers {
			if p.Kind == kind && p.Account == account {
				entry.Plan = p.Plan
			}
		}
		out = append(out, entry)
	}
	if claudeAllowed {
		accounts, err := o.ClaudeAccountConfigs(ctx)
		if err != nil {
			return nil, err
		}
		for _, account := range accounts {
			add(transcript.AgentClaude, account.ID, account.Label)
		}
	}
	if codexAllowed || openCodeAllowed {
		add(transcript.AgentCodex, "", planName(transcript.AgentCodex, ""))
	}
	if openCodeAllowed || cfg.OffersOtherModels(transcript.AgentClaude) || cfg.OffersOtherModels(transcript.AgentCodex) ||
		((claudeAllowed || codexAllowed) && len(o.heldAgentProviders(ctx)) > 0) {
		add(transcript.AgentOpenCode, "", planName(transcript.AgentOpenCode, ""))
	}
	if openCodeAllowed {
		for _, provider := range opencodeProviders {
			add(transcript.AgentOpenCode, provider.ID, provider.Label)
		}
	}
	if agyAllowed {
		add(transcript.AgentAgy, "", planName(transcript.AgentAgy, ""))
	}
	return out, nil
}

// AgentBillingInput chooses one account's billing mode.
type AgentBillingInput struct {
	Kind string `json:"kind"`
	// Account is "default" or a Claude account id for Claude; "" for ChatGPT
	// and OpenCode Go (and the default Claude account); "mistral" or "google"
	// for OpenCode's provider plans.
	Account string `json:"account"`
	Billing string `json:"billing"`
}

// SetAgentBilling stores an account's billing mode. The change applies to
// runs that start from now on, and to runs from before the account had a
// mode. It can lift or set a project budget hold, so the queue looks again.
func (o *Orchestrator) SetAgentBilling(ctx context.Context, in AgentBillingInput) (model.AgentBilling, error) {
	billing := strings.TrimSpace(in.Billing)
	if !model.ValidBilling(billing) {
		return model.AgentBilling{}, fmt.Errorf("%w: billing must be %q or %q",
			ErrInvalid, model.BillingSubscription, model.BillingAPIKey)
	}
	kind, account, label, err := o.payingPlan(ctx, in.Kind, in.Account)
	if err != nil {
		return model.AgentBilling{}, err
	}
	now := time.Now().UTC()
	o.mu.Lock()
	err = o.st.SetAgentBilling(ctx, kind, account, billing, now)
	if err == nil {
		o.bumpQueueEpochLocked()
	}
	o.mu.Unlock()
	if err != nil {
		return model.AgentBilling{}, err
	}
	o.kickQueue()
	o.bus.Publish(events.Event{Type: events.SettingsUpdated})
	return model.AgentBilling{Kind: kind, Account: account, Label: label, Billing: billing, UpdatedAt: &now}, nil
}

// payingPlan checks that kind and account name a plan that pays for work, and
// returns them as planAccount does, with the plan's label.
func (o *Orchestrator) payingPlan(ctx context.Context, rawKind, rawAccount string) (kind, account, label string, err error) {
	kind, account = strings.TrimSpace(rawKind), strings.TrimSpace(rawAccount)
	if !slices.Contains(config.BuiltinAgentKinds(), kind) {
		return "", "", "", fmt.Errorf("%w: agent kind %q has no plan", ErrInvalid, kind)
	}
	switch kind {
	case transcript.AgentClaude:
		claude, err := o.claudeAccount(ctx, account)
		if err != nil {
			return "", "", "", err
		}
		account, label = claude.ID, claude.Label
	case transcript.AgentCodex:
		if account != "" {
			return "", "", "", fmt.Errorf("%w: %s has one account; leave account empty", ErrInvalid, kind)
		}
		label = planName(kind, account)
	case transcript.AgentOpenCode:
		if account == "" {
			label = planName(kind, account)
			break
		}
		provider, ok := opencodeProviderFor(account)
		if !ok {
			return "", "", "", fmt.Errorf("%w: opencode has no plan %q; leave account empty for OpenCode Go or name a provider Delta Agent holds a key for", ErrInvalid, account)
		}
		label = provider.Label
	default:
		if account != "" {
			return "", "", "", fmt.Errorf("%w: %s has one account; leave account empty", ErrInvalid, kind)
		}
		label = kind
		if spec, ok := agentSpecFor(kind); ok {
			label = spec.Label
		}
	}
	return kind, account, label, nil
}

// taskBilling is the stored mode of the account task would run on now, or
// "" when none is set.
func (o *Orchestrator) taskBilling(ctx context.Context, task model.Task) (string, error) {
	a := billingAccount(task)
	return o.st.AgentBilling(ctx, a[0], a[1])
}

// runBilling is the mode a follow-up on run is billed under: the mode the
// run recorded when it started, else its account's current one.
func (o *Orchestrator) runBilling(ctx context.Context, task model.Task, run model.Run) (string, error) {
	if run.Billing != "" {
		return run.Billing, nil
	}
	return o.taskBilling(ctx, task)
}
