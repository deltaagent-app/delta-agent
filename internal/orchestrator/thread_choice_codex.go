package orchestrator

import (
	"context"
	"fmt"
	"slices"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/transcript"
)

// Codex as what an Agent thread runs on (thread_codex.go writes the reply).
//
// It differs from a Claude account in three ways. Only the person whose
// thread it is chooses it: nothing falls back to it, and the default of an
// agent somebody else shares does not count as their choice. A run always
// names an exact model, so that blocks, plan room and price are settled
// before anything is sent. And Codex reports no cost: a model without a price
// is refused where a spend limit has to hold.

var (
	errCodexNotChosen = &ChatChoiceError{model.AgentSkipCodexNotChosen,
		"this agent starts on Codex: choose Codex yourself, or something else"}
	errCodexNotAllowed = &ChatChoiceError{model.AgentSkipCodexNotAllowed,
		"no project you work in allows Codex: choose something else"}
)

func codexUnavailable(why string) error {
	return &ChatChoiceError{model.AgentSkipCodexUnavailable, "Codex cannot write replies on this server: " + why}
}

// codexPlatform checks that the jail was verified with Codex on this machine.
// A variable, so a test can be another one.
var codexPlatform = jailPlatform

// codexChatOffered reports whether Codex is something to choose here.
func (o *Orchestrator) codexChatOffered() bool {
	if !o.conf().AllowedAgent(transcript.AgentCodex) {
		return false
	}
	_, err := o.jailBinary(transcript.AgentCodex, "Codex")
	return err == nil
}

// codexChatModels are the models Codex lists for its own sign-in, with the
// efforts chat offers. Models of another provider that Codex can run in Work
// are not in it, nor are levels that mean something else than how long to
// think ("ultra" runs as "max" in an isolated thread).
func (o *Orchestrator) codexChatModels(ctx context.Context) AgentModels {
	out := o.codexModelsIn(ctx, o.localHost(), codexHome())
	for i := range out.Models {
		out.Models[i].Efforts = slices.DeleteFunc(slices.Clone(claudeEfforts), func(e string) bool {
			return !slices.Contains(out.Models[i].Efforts, e)
		})
	}
	out.Families = modelFamilies(out.Models)
	return out
}

// codexDefaultModel is what Codex starts with when nobody names a model: the
// one in its settings, else the first it lists.
func codexDefaultModel(menu AgentModels) *AgentModelOption {
	i := slices.IndexFunc(menu.Models, func(m AgentModelOption) bool { return m.ID == menu.DefaultModel })
	if i = max(i, 0); i < len(menu.Models) {
		return &menu.Models[i]
	}
	return nil
}

// resolveCodexChat is resolveChat for Codex.
func (o *Orchestrator) resolveCodexChat(ctx context.Context, place chatPlace, mdl, effort string) (*chatRun, error) {
	switch {
	case codexPlatform() != nil:
		return nil, codexUnavailable("that was only verified on Linux on x86-64")
	case !o.conf().AllowedAgent(transcript.AgentCodex):
		return nil, codexUnavailable("it is turned off")
	case !o.codexChatOffered():
		return nil, codexUnavailable("it is not installed")
	case !place.mayUse(transcript.AgentCodex, ""):
		return nil, errCodexNotAllowed
	}
	menu := o.codexChatModels(ctx)
	first := codexDefaultModel(menu)
	if first == nil {
		return nil, codexUnavailable("it has not listed its models yet. Use Codex once there")
	}
	pick := AgentCandidate{Kind: transcript.AgentCodex, Model: mdl}
	if mdl == "" {
		pick.Model = first.ID
	}
	if choice, ok := modelcatalog.ParseChoice(mdl); ok {
		if !slices.ContainsFunc(menu.Families, func(f AgentModelFamily) bool { return f.Choice == choice.String() }) {
			return nil, o.modelGone("Codex", mdl)
		}
		if r := place.prefs.checkPlan(pick); r != nil {
			return nil, refusedBy(*r)
		}
		kept, refused := place.prefs.withoutBlocked(pick, menu.Models)
		i := slices.IndexFunc(modelFamilies(kept), func(f AgentModelFamily) bool { return f.Choice == choice.String() })
		if i < 0 {
			return nil, &PreferenceError{Refusals: refused}
		}
		pick.Model = modelFamilies(kept)[i].Model
	}
	if r := place.prefs.Check(pick); r != nil {
		return nil, refusedBy(*r)
	}
	i := slices.IndexFunc(menu.Models, func(m AgentModelOption) bool { return m.ID == pick.Model })
	if i < 0 {
		return nil, o.modelGone("Codex", mdl)
	}
	if m := menu.Models[i]; effort != "" && !slices.Contains(m.Efforts, effort) {
		return nil, &ChatChoiceError{model.AgentSkipModelGone, fmt.Sprintf("%s does not take effort %q in a chat: choose another", nonEmpty(m.Label, m.ID), effort)}
	}
	run := newCodexRun(pick.Model, effort)
	billing, err := o.chatBilling(ctx, run.kind(), run.account.ID)
	if err != nil || !model.BillingCounted(billing) {
		return run, err
	}
	policy, _, err := o.st.SpendPolicy(ctx)
	if err != nil {
		return nil, err
	}
	if o.codexUnpriced(run, model.SpendStatus{SpendPolicy: policy}) {
		return nil, errCodexUnpriced(run.model)
	}
	return run, nil
}

// codexUnpriced reports whether what run costs would escape a spend limit of
// spend: Codex reports no cost, and this model has no price.
func (o *Orchestrator) codexUnpriced(run *chatRun, spend model.SpendStatus) bool {
	if run.kind() != transcript.AgentCodex || spend.DailyLimitCents == nil && spend.MonthlyLimitCents == nil && spend.AutomationDailyLimitCents == nil {
		return false
	}
	_, ok := transcript.CodexPrice(o.prices, "", run.model)
	return !ok
}

func errCodexUnpriced(mdl string) error {
	return &ChatChoiceError{model.AgentSkipModelUnpriced,
		fmt.Sprintf("the price of %s is not known, so a spend limit cannot count it: choose another model", mdl)}
}

// codexChatEntry is Codex among what a person can choose, and the models to
// offer: none on a machine it was not verified on, and none a spend limit
// could not count.
func (o *Orchestrator) codexChatEntry(ctx context.Context, spend model.SpendStatus) (ChatAccount, []AgentModelOption, error) {
	entry := ChatAccount{Efforts: []string{}}
	if codexPlatform() != nil {
		entry.Unavailable = "platform"
		return entry, nil, nil
	}
	entry.SignedIn = codexSignedIn(newCodexRun("", ""))
	menu := o.codexChatModels(ctx)
	if m := codexDefaultModel(menu); m != nil {
		entry.Efforts = m.Efforts
	}
	billing, err := o.chatBilling(ctx, transcript.AgentCodex, "")
	if err != nil {
		return entry, nil, err
	}
	models := menu.Models
	if model.BillingCounted(billing) {
		models = slices.DeleteFunc(models, func(m AgentModelOption) bool { return o.codexUnpriced(newCodexRun(m.ID, ""), spend) })
	}
	return entry, models, nil
}
