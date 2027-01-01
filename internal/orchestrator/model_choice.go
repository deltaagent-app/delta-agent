package orchestrator

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A family as a model choice.
//
// agent_model holds what was chosen, wherever it is stored (a task, template,
// named agent, schedule, trigger, account default): an exact id, an alias of
// the CLI, or a family (modelcatalog.Choice, "claude-opus,newest"). A run
// that starts a new agent session turns a family into the newest version the
// account and platform offer on the run's machine, and records that id on
// the run (run.agent_model, beside run.agent_model_choice). Everything past
// that point (the CLI's arguments, sign-in environment, OpenCode session,
// timeline) uses the run's id. A run that resumes a session keeps the id the
// session ran with (newStartRun).
//
// A family with no version there fails the start. It never becomes another
// family, and never the CLI's default.

// catalog is the model catalogue.
func (o *Orchestrator) catalog() *modelcatalog.Catalog {
	if o.modelCatalog != nil {
		return o.modelCatalog
	}
	return shippedModelCatalog
}

var shippedModelCatalog = modelcatalog.Default()

// refuseUnresolvedModel guards every place that hands a model to an agent's
// CLI: a family that was not resolved is Delta Agent's mistake, and running
// the CLI with it, or without a model, would hide that.
func refuseUnresolvedModel(mdl string) error {
	if modelcatalog.Unresolved(mdl) {
		return fmt.Errorf("model choice %q was not resolved to a model id", mdl)
	}
	return nil
}

// checkFamilyChoice checks that kind can take c. Whether the family has a
// version is only known where and when the task starts.
func checkFamilyChoice(kind string, c modelcatalog.Choice) error {
	bad := func(want string) error {
		return fmt.Errorf("%w: agent_model %q: %s", ErrInvalid, c.String(), want)
	}
	switch kind {
	case transcript.AgentClaude, transcript.AgentCodex:
		if c.Provider != "" {
			if _, ok := agentProviderFor(c.Provider); !ok {
				return bad(fmt.Sprintf("%s runs no family of provider %q", kind, c.Provider))
			}
		}
	case transcript.AgentAgy:
		if c.Provider != "" {
			return bad("agy models have no provider prefix")
		}
	case transcript.AgentOpenCode:
		if c.Provider == "" {
			return bad("opencode families are written provider/family,newest")
		}
	default:
		return bad(fmt.Sprintf("agent kind %q takes exact model ids only", kind))
	}
	return nil
}

// modelFamilies lists the families among models with the version each means,
// in the order of the models.
func modelFamilies(models []AgentModelOption) []AgentModelFamily {
	byChoice := map[string][]modelcatalog.Model{}
	var order []modelcatalog.Choice
	plans := map[string]string{}
	for _, m := range models {
		if m.Family == "" {
			continue
		}
		provider, _, ok := strings.Cut(m.ID, "/")
		if !ok {
			provider = ""
		}
		c := modelcatalog.Choice{Provider: provider, Family: m.Family}
		if byChoice[c.String()] == nil {
			order = append(order, c)
			plans[c.String()] = m.Plan
		}
		byChoice[c.String()] = append(byChoice[c.String()], modelcatalog.Model{ID: m.ID, Family: m.Family, Version: m.Version})
	}
	out := make([]AgentModelFamily, 0, len(order))
	for _, c := range order {
		if newest, ok := modelcatalog.Newest(byChoice[c.String()], c.Family); ok {
			out = append(out, AgentModelFamily{
				Choice: c.String(), Label: modelcatalog.FamilyLabel(c.Family), Model: newest.ID, Version: newest.Version,
				Plan: plans[c.String()],
			})
		}
	}
	return out
}

// ModelRequest asks what a stored model choice means at one place now.
type ModelRequest struct {
	// Kind is the agent kind that will run the model.
	Kind string
	// Account is the Claude account; empty is the default one, and other
	// kinds ignore it.
	Account string
	// RunnerID is the machine; empty is this one.
	RunnerID string
	// Dir is the working directory on that machine, whose Claude settings may
	// limit the models. Optional.
	Dir string
	// Model is the stored choice and Effort the effort it would run at.
	Model, Effort string
	// Preferences, when set, limits the answer to what may be chosen without
	// the person: a family means its newest version that is not blocked, and
	// anything Check refuses is a *PreferenceError. Leave it nil for a choice
	// a person made.
	Preferences *EffectivePreferences
}

// ResolvedModel is the exact model a choice stands for.
type ResolvedModel struct {
	// ID is what the agent's CLI is given, with its provider prefix as in
	// agent_model. Empty means the CLI's own default.
	ID string
	// Choice is the family the id was resolved from, empty when the choice
	// was an id already.
	Choice string
	// Family, Version and Label describe the resolved version, and Efforts
	// are the levels it takes when its source says so. Empty for an exact id.
	Family, Version, Label string
	Efforts                []string
}

// ResolveModel turns a stored model choice into the exact model to run. An
// exact id, an alias and an empty choice come back as they are, without
// asking anything. A family becomes the newest version Kind offers on that
// account and machine; when it offers none, or the version does not take
// Effort, the error says so. Nothing is stored: a caller that keeps a session
// (a run, a chat) records ID and passes that again while the session lives.
func (o *Orchestrator) ResolveModel(ctx context.Context, req ModelRequest) (ResolvedModel, error) {
	mdl, effort, err := o.normalizeAgentModelFor(strings.TrimSpace(req.Kind), req.Model, req.Effort)
	if err != nil {
		return ResolvedModel{}, err
	}
	pick := AgentCandidate{Kind: strings.TrimSpace(req.Kind), Account: req.Account, Model: mdl}
	family := modelcatalog.IsFamily(mdl)
	if req.Preferences != nil {
		// Which version a family runs is settled below.
		if r := req.Preferences.Check(pick); r != nil && !(family && r.Reason == RefusedUnknownModel) {
			return ResolvedModel{}, refusedBy(*r)
		}
	}
	if !family {
		return ResolvedModel{ID: mdl}, nil
	}
	menu, p, err := o.familyMenu(ctx, req, mdl)
	if err != nil {
		return ResolvedModel{}, err
	}
	return o.pickVersion(ctx, p, menu, pick, effort, req.Preferences)
}

// familyMenu is the menu family choice mdl is resolved from at req's place.
func (o *Orchestrator) familyMenu(ctx context.Context, req ModelRequest, mdl string) (AgentModels, modelPlace, error) {
	h, err := o.hostFor(strings.TrimSpace(req.RunnerID))
	if err != nil {
		return AgentModels{}, modelPlace{}, err
	}
	p := modelPlace{h: h, kind: strings.TrimSpace(req.Kind)}
	if p.kind == transcript.AgentClaude {
		acct, err := o.claudeAccount(ctx, req.Account)
		if err != nil {
			return AgentModels{}, modelPlace{}, err
		}
		p.claudeDir, p.dir = o.claudeSettingsDirOn(ctx, h, acct.ID, acct.ConfigDir), req.Dir
	}
	menu, err := o.familyMenuAt(ctx, p, mdl)
	return menu, p, err
}

func (o *Orchestrator) familyMenuAt(ctx context.Context, p modelPlace, mdl string) (AgentModels, error) {
	choice, ok := modelcatalog.ParseChoice(mdl)
	if !ok {
		return AgentModels{}, fmt.Errorf("%w: %q is not a model family", ErrInvalid, mdl)
	}
	var menu AgentModels
	if provider, onProvider := agentProviderFor(choice.Provider); onProvider && runsProviderModels(p.kind) {
		// The provider's own list decides, whatever the CLI's says.
		models, err := o.providerModels(ctx, provider)
		if err != nil {
			menu.Error = err.Error()
		}
		menu.Models = o.providerModelOptions(p.kind, provider, models)
		menu.Families = modelFamilies(menu.Models)
	} else {
		menu = o.modelMenu(ctx, p, true)
	}
	return menu, nil
}

// resolveFamily is ResolveModel for the family choice mdl at p, as a person
// chose it: blocks do not count.
func (o *Orchestrator) resolveFamily(ctx context.Context, p modelPlace, mdl, effort string) (ResolvedModel, error) {
	menu, err := o.familyMenuAt(ctx, p, mdl)
	if err != nil {
		return ResolvedModel{}, err
	}
	return o.pickVersion(ctx, p, menu, AgentCandidate{Kind: p.kind, Model: mdl}, effort, nil)
}

// pickVersion takes the newest version of the family pick names from menu,
// passing over those prefs block.
func (o *Orchestrator) pickVersion(ctx context.Context, p modelPlace, menu AgentModels, pick AgentCandidate, effort string, prefs *EffectivePreferences) (ResolvedModel, error) {
	mdl := pick.Model
	choice, _ := modelcatalog.ParseChoice(mdl)
	var refused []PreferenceRefusal
	if prefs != nil {
		menu.Models, refused = prefs.withoutBlocked(pick, menu.Models)
		menu.Families = modelFamilies(menu.Models)
	}
	label := modelcatalog.FamilyLabel(choice.Family)
	i := slices.IndexFunc(menu.Families, func(f AgentModelFamily) bool { return f.Choice == mdl })
	if i < 0 && len(refused) > 0 {
		return ResolvedModel{}, &PreferenceError{Refusals: refused}
	}
	if i < 0 {
		reason := ""
		if menu.Error != "" {
			reason = " (" + menu.Error + ")"
		}
		return ResolvedModel{}, conflict("no version of %s is available to %s on %s%s: choose another model, or one version by its id",
			label, p.kind, o.machineName(ctx, p.h.runnerID()), reason)
	}
	family := menu.Families[i]
	out := ResolvedModel{ID: family.Model, Choice: mdl, Family: choice.Family, Version: family.Version, Label: label + " " + family.Version}
	if err := refuseUnresolvedModel(out.ID); err != nil {
		return ResolvedModel{}, err
	}
	for _, m := range menu.Models {
		if m.ID == out.ID {
			out.Efforts = append([]string(nil), m.Efforts...)
		}
	}
	if effort != "" && len(out.Efforts) > 0 && !slices.Contains(out.Efforts, effort) {
		return ResolvedModel{}, conflict("%s, the newest version of %s, does not take effort %q: choose one of %s",
			out.ID, label, effort, strings.Join(out.Efforts, ", "))
	}
	return out, nil
}

// claudeSettingsDirOn is the config directory Claude Code reads its settings
// from in a run on account at h, as the run's environment sets it
// (runAgentEnvOn): an agent user's or container's own, the account's folder,
// or the default ~/.claude for an account that has none there.
func (o *Orchestrator) claudeSettingsDirOn(ctx context.Context, h *host, account, configDir string) string {
	if h.box != nil {
		return filepath.Join(h.readHome(), ".claude")
	}
	if !h.remote() {
		return o.claudeReadConfigDir(configDir)
	}
	if home := o.agentReadHome(); home != "" {
		return filepath.Join(h.rebase(home), ".claude")
	}
	if account != DefaultClaudeAccountID {
		if dir := h.claudeAccountDir(configDir); dir != "" && h.isDir(ctx, dir) {
			return dir
		}
	}
	home, err := h.homeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// resolveRunModel settles the exact model of a run that is about to start on
// h: a family becomes a version unless the run already has one, from the
// session it resumes. The id is stored on the run before anything uses it.
func (o *Orchestrator) resolveRunModel(ctx context.Context, h *host, legacy bool, task model.Task, att *startAttempt, run *model.Run) error {
	if run.AgentModelChoice == "" || run.AgentModel != "" {
		return nil
	}
	if legacy {
		return conflict("the runner is of an older build and cannot say which models it offers: update it, or choose one version by its id")
	}
	p := modelPlace{h: h, kind: run.AgentKind}
	if p.kind == transcript.AgentClaude {
		p.claudeDir = o.claudeSettingsDirOn(ctx, h, claudeAccountID(task), task.AgentConfigDir)
		p.dir = workspaceCwd(task, *run)
	}
	resolved, err := o.resolveFamily(ctx, p, run.AgentModelChoice, task.AgentEffort)
	if err != nil {
		return err
	}
	run.AgentModel = resolved.ID
	return o.startSetModel(ctx, task.ID, att, run.ID, resolved.ID)
}

// runModelChoice splits a task's model for a new run: the exact id, and the
// family it still has to be resolved from. A run that resumes a session under
// the same family choice keeps the version that session ran with; one whose
// choice was changed since resolves again.
func runModelChoice(task model.Task, resumeFrom *model.Run) (id, choice string) {
	if !modelcatalog.IsFamily(task.AgentModel) {
		return task.AgentModel, ""
	}
	if resumeFrom != nil && resumeFrom.AgentModelChoice == task.AgentModel {
		id = resumeFrom.AgentModel
	}
	return id, task.AgentModel
}

// exactModel is mdl, or empty for a family.
func exactModel(mdl string) string {
	if modelcatalog.IsFamily(mdl) {
		return ""
	}
	return mdl
}

// modelEvent adds a model choice to a timeline payload: "model" is always an
// exact id (or a CLI's alias), and a family goes under "model_choice".
func modelEvent(event map[string]any, mdl string) {
	switch {
	case mdl == "":
	case modelcatalog.IsFamily(mdl):
		event["model_choice"] = mdl
	default:
		event["model"] = mdl
	}
}
