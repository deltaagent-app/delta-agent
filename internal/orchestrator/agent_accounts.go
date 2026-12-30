package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Agent accounts are the subscriptions and logins a person chooses for a task:
// a Claude account, ChatGPT, OpenCode Go, OpenCode's Mistral and Google plans,
// Antigravity CLI, and configured custom agents. Each account can run on one
// or more agent platforms (for example, a Claude account runs in Claude Code
// or in OpenCode on Claude Agent models), and has a default platform chosen
// in Settings that a task may override.
//
// ListAgentAccounts lists the accounts enabled by configuration, in account
// order, with the enabled platforms each one can run on and its effective
// default platform, model and effort. SetAgentAccountDefault stores one
// account's defaults; accountModelDefault is what a new task takes from them.

// AgentAccountInput chooses one account's default agent platform and, on that
// platform, the model and effort new tasks start with.
type AgentAccountInput struct {
	// Kind is the account's kind: claude, codex, opencode, agy or a custom
	// agent kind.
	Kind string `json:"kind"`
	// Account is "default" or a Claude account id for Claude, a provider id
	// for OpenCode's plans, and "" for the accounts that have one. The empty
	// Claude account is stored as "default".
	Account          string `json:"account"`
	DefaultAgentKind string `json:"default_agent_kind"`
	// DefaultModel and DefaultEffort belong to DefaultAgentKind. Absent keeps
	// the stored choice, or clears it when the platform changes; "" clears it.
	DefaultModel  *string `json:"default_model"`
	DefaultEffort *string `json:"default_effort"`
}

// ListAgentAccounts lists every agent account tasks can use, with the enabled
// platforms it can run on. Accounts with no enabled platform are omitted.
// A stored default that is no longer one of the account's enabled platforms
// falls back to the first enabled platform, without its model and effort.
func (o *Orchestrator) ListAgentAccounts(ctx context.Context) ([]model.AgentAccount, error) {
	stored, err := o.st.ListAgentAccountDefaults(ctx)
	if err != nil {
		return nil, err
	}
	defaults := make(map[[2]string]model.AgentAccount, len(stored))
	for _, a := range stored {
		defaults[[2]string{a.Kind, a.Account}] = a
	}
	cfg := o.conf()
	claudeAllowed := cfg.AllowedAgent(transcript.AgentClaude)
	codexAllowed := cfg.AllowedAgent(transcript.AgentCodex)
	openCodeAllowed := cfg.AllowedAgent(transcript.AgentOpenCode)
	agyAllowed := cfg.AllowedAgent(transcript.AgentAgy)
	out := make([]model.AgentAccount, 0, 8)
	add := func(kind, account, label string, kinds ...string) {
		if len(kinds) == 0 {
			return
		}
		entry := model.AgentAccount{
			Kind:       kind,
			Account:    account,
			Label:      label,
			AgentKinds: append([]string(nil), kinds...),
		}
		if d, ok := defaults[[2]string{kind, account}]; ok {
			entry.UpdatedAt = d.UpdatedAt
			if slices.Contains(kinds, d.DefaultAgentKind) {
				entry.DefaultAgentKind = d.DefaultAgentKind
				entry.DefaultModel, entry.DefaultEffort = d.DefaultModel, d.DefaultEffort
			}
		}
		if entry.DefaultAgentKind == "" {
			entry.DefaultAgentKind = kinds[0]
		}
		out = append(out, entry)
	}
	if claudeAllowed || openCodeAllowed {
		accounts, err := o.ClaudeAccountConfigs(ctx)
		if err != nil {
			return nil, err
		}
		var kinds []string
		if claudeAllowed {
			kinds = append(kinds, transcript.AgentClaude)
		}
		if openCodeAllowed {
			kinds = append(kinds, transcript.AgentOpenCode)
		}
		for _, account := range accounts {
			add(transcript.AgentClaude, account.ID, account.Label, kinds...)
		}
	}
	if codexAllowed || openCodeAllowed {
		var kinds []string
		if codexAllowed {
			kinds = append(kinds, transcript.AgentCodex)
		}
		if openCodeAllowed {
			kinds = append(kinds, transcript.AgentOpenCode)
		}
		add(transcript.AgentCodex, "", planName(transcript.AgentCodex, ""), kinds...)
	}
	if openCodeAllowed || cfg.OffersOtherModels(transcript.AgentClaude) || cfg.OffersOtherModels(transcript.AgentCodex) {
		var kinds []string
		if openCodeAllowed {
			kinds = append(kinds, transcript.AgentOpenCode)
		}
		if cfg.OffersOtherModels(transcript.AgentClaude) {
			kinds = append(kinds, transcript.AgentClaude)
		}
		if cfg.OffersOtherModels(transcript.AgentCodex) {
			kinds = append(kinds, transcript.AgentCodex)
		}
		add(transcript.AgentOpenCode, "", planName(transcript.AgentOpenCode, ""), kinds...)
	}
	if openCodeAllowed {
		for _, provider := range opencodeProviders {
			add(transcript.AgentOpenCode, provider.ID, provider.Label, transcript.AgentOpenCode)
		}
	}
	if agyAllowed {
		add(transcript.AgentAgy, "", planName(transcript.AgentAgy, ""), transcript.AgentAgy)
	}
	for _, ca := range cfg.Agents.Custom {
		kind := strings.TrimSpace(ca.Kind)
		if kind == "" {
			continue
		}
		label := strings.TrimSpace(ca.Label)
		if label == "" {
			label = kind
		}
		add(kind, "", label, kind)
	}
	return out, nil
}

// SetAgentAccountDefault stores the default platform, model and effort for one
// agent account. The account must be enabled with at least one platform, the
// platform must be one the account can run on, and the model one this account
// pays for there.
func (o *Orchestrator) SetAgentAccountDefault(ctx context.Context, in AgentAccountInput) (model.AgentAccount, error) {
	kind := strings.TrimSpace(in.Kind)
	account := strings.TrimSpace(in.Account)
	if kind == transcript.AgentClaude && (account == "" || account == DefaultClaudeAccountID) {
		account = DefaultClaudeAccountID
	}
	platform := strings.TrimSpace(in.DefaultAgentKind)
	if kind == "" {
		return model.AgentAccount{}, fmt.Errorf("%w: agent account kind is required", ErrInvalid)
	}
	if platform == "" {
		return model.AgentAccount{}, fmt.Errorf("%w: default agent platform is required", ErrInvalid)
	}
	accounts, err := o.ListAgentAccounts(ctx)
	if err != nil {
		return model.AgentAccount{}, err
	}
	for _, a := range accounts {
		if a.Kind != kind || a.Account != account {
			continue
		}
		if !slices.Contains(a.AgentKinds, platform) {
			return model.AgentAccount{}, fmt.Errorf("%w: %s cannot run on %q; choose one of %s",
				ErrInvalid, a.Label, platform, strings.Join(a.AgentKinds, ", "))
		}
		dropStaleAgentModel(a.DefaultAgentKind, platform, in.DefaultModel, in.DefaultEffort, &a.DefaultModel, &a.DefaultEffort)
		if in.DefaultModel != nil {
			a.DefaultModel = *in.DefaultModel
		}
		if in.DefaultEffort != nil {
			a.DefaultEffort = *in.DefaultEffort
		}
		a.DefaultAgentKind = platform
		a.DefaultModel, a.DefaultEffort, err = o.normalizeAgentModelFor(platform, a.DefaultModel, a.DefaultEffort)
		if err != nil {
			return model.AgentAccount{}, err
		}
		if a.DefaultModel != "" || a.DefaultEffort != "" {
			// The model decides which plan pays, so one of another plan would
			// move this account's tasks off it.
			payKind, payAccount := planAccount(model.Task{
				AgentKind: platform, AgentModel: a.DefaultModel, AgentAccount: normalizeAgentAccountID(account),
			})
			if payKind != kind || payAccount != account {
				if a.DefaultModel == "" {
					return model.AgentAccount{}, fmt.Errorf("%w: %s on %q needs a default model before a default effort",
						ErrInvalid, a.Label, platform)
				}
				return model.AgentAccount{}, fmt.Errorf("%w: model %q on %q does not run on %s",
					ErrInvalid, a.DefaultModel, platform, a.Label)
			}
		}
		now := time.Now().UTC()
		if err := o.st.SetAgentAccountDefault(ctx, a, now); err != nil {
			return model.AgentAccount{}, err
		}
		o.bus.Publish(events.Event{Type: events.SettingsUpdated})
		a.UpdatedAt = &now
		return a, nil
	}
	return model.AgentAccount{}, fmt.Errorf("%w: agent account %q of kind %q is not enabled",
		ErrInvalid, account, kind)
}

// accountModelDefault is the default model and effort of the account a task
// of kind runs on. claudeAccount is the task's resolved Claude account id,
// empty for the default one. An OpenCode task that names a Claude account
// takes that account's; any other takes OpenCode Go's, since without a model
// nothing else says which plan pays. The layer applies only while kind is the
// account's default platform.
func (o *Orchestrator) accountModelDefault(ctx context.Context, kind, claudeAccount string) (agentModelLayer, error) {
	accountKind, account := kind, ""
	switch {
	case kind == transcript.AgentClaude && claudeAccount == "":
		account = DefaultClaudeAccountID
	case kind == transcript.AgentClaude, kind == transcript.AgentOpenCode && claudeAccount != "":
		accountKind, account = transcript.AgentClaude, claudeAccount
	}
	stored, err := o.st.ListAgentAccountDefaults(ctx)
	if err != nil {
		return agentModelLayer{}, err
	}
	for _, a := range stored {
		if a.Kind == accountKind && a.Account == account && a.DefaultAgentKind == kind {
			return agentModelLayer{kind: kind, model: a.DefaultModel, effort: a.DefaultEffort}, nil
		}
	}
	return agentModelLayer{}, nil
}

// applyAccountModelDefault fills a model and effort that neither the request
// nor a template or profile named from the account's default. The effort was
// chosen for the account's model, so a task on another model does not take it.
func applyAccountModelDefault(def agentModelLayer, reqModel, reqEffort *string, mdl, effort string) (string, string) {
	if reqModel == nil && mdl == "" {
		mdl = def.model
	}
	if reqEffort == nil && effort == "" && mdl == def.model {
		effort = def.effort
	}
	return mdl, effort
}
