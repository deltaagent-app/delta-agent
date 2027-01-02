package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/agentadapter"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/transcript"
)

// AgentAdapter is the single unified adapter interface in the orchestrator
// combining an agent's descriptor, launch/resume/model argument construction,
// session id extraction, and capability reporting. Transcript I/O, session
// discovery and usage accounting are registered alongside it in
// transcript.Registry; status and dialog rules register in agentadapter for
// termhost and prompt.
type AgentAdapter interface {
	Spec() agentadapter.Spec
	ResumeArgs(sessionID string) []string
	ModelArgs(mdl, effort string) []string
	SupportsModelSelection() bool
	NormalizeModel(mdl, effort string) (string, string, error)
	SessionFromArgs(args []string) string
	LaunchArgs(ctx context.Context, o *Orchestrator, task model.Task, run *model.Run) ([]string, error)
	Capabilities(tr *transcript.Registry) (transcripts string, caps []string)
}

// builtinAdapters holds the adapters for the four built-in agent platforms.
var builtinAdapters = buildBuiltinAdapters()

func buildBuiltinAdapters() map[string]AgentAdapter {
	specs := agentadapter.BuiltinSpecs()
	m := make(map[string]AgentAdapter, len(specs))
	for _, s := range specs {
		m[s.Kind] = &builtinAdapter{spec: s}
	}
	return m
}

// adapterFor returns the AgentAdapter for kind: a built-in adapter, or a
// custom declarative adapter declared in config.
func (o *Orchestrator) adapterFor(kind string) (AgentAdapter, bool) {
	if a, ok := builtinAdapters[kind]; ok {
		return a, true
	}
	if o == nil {
		return nil, false
	}
	return customAdapterIn(o.conf(), kind)
}

func customAdapterIn(cfg *config.Config, kind string) (AgentAdapter, bool) {
	if ca, ok := cfg.CustomAgent(kind); ok {
		return newCustomAdapter(ca), true
	}
	return nil, false
}

// registerCustomAdapters registers every configured custom agent that declares
// a native transcript, status regexes, launch/resume flags, or
// dialog rules into transcript.Registry and agentadapter's runtime registry.
func (o *Orchestrator) registerCustomAdapters() {
	if o == nil {
		return
	}
	cfg := o.conf()
	for _, ca := range cfg.Agents.Custom {
		spec := ca.AdapterSpec()
		if err := agentadapter.RegisterRuntime(spec); err != nil {
			o.log.Warn("custom agent runtime rules skipped", "kind", ca.Kind, "err", err)
		}
		if o.tr != nil && spec.HasNativeTranscript() {
			if err := o.tr.RegisterSpec(spec); err != nil {
				o.log.Warn("custom agent transcript adapter skipped", "kind", ca.Kind, "err", err)
			}
		}
	}
}

// normalizeAgentModelFor validates model and effort through the kind's
// AgentAdapter (including custom adapters that take them).
func (o *Orchestrator) normalizeAgentModelFor(kind, mdl, effort string) (string, string, error) {
	return normalizeAgentModelIn(o.conf(), kind, mdl, effort)
}

func normalizeAgentModelIn(cfg *config.Config, kind, mdl, effort string) (string, string, error) {
	mdl = strings.TrimSpace(mdl)
	effort = strings.ToLower(strings.TrimSpace(effort))
	if mdl == "" && effort == "" {
		return "", "", nil
	}
	if a, ok := customAdapterIn(cfg, kind); ok {
		return a.NormalizeModel(mdl, effort)
	}
	return normalizeBuiltinModel(kind, mdl, effort)
}

// resumeCandidateFor selects the latest resumable run using the kind's
// AgentAdapter (including custom adapters with resume_args or ACP).
func (o *Orchestrator) resumeCandidateFor(task model.Task, runs []model.Run, opts startOptions) *model.Run {
	if !opts.Resume || !task.Status.Terminal() || len(runs) == 0 {
		return nil
	}
	latest := runs[len(runs)-1]
	if !o.canResume(task.AgentKind, latest) {
		return nil
	}
	if latest.RunnerID != task.RunnerID {
		return nil
	}
	if sessionNotTaken(latest) {
		// The person did not let it go on under this account, or it could
		// not: its Handoff is for a fresh agent.
		return nil
	}
	if !opts.keepSession && ranElsewhere(task, latest) {
		return nil
	}
	if !sessionHasConversation(runs) {
		return nil
	}
	return &latest
}

// builtinAdapter wraps one of the built-in CLI platforms behind AgentAdapter.
type builtinAdapter struct {
	spec agentadapter.Spec
}

func (a *builtinAdapter) Spec() agentadapter.Spec { return a.spec }

func (a *builtinAdapter) ResumeArgs(sessionID string) []string {
	return a.spec.ResumeArgsFor(sessionID)
}

func (a *builtinAdapter) SupportsModelSelection() bool { return true }

func (a *builtinAdapter) NormalizeModel(mdl, effort string) (string, string, error) {
	return normalizeBuiltinModel(a.spec.Kind, mdl, effort)
}

func (a *builtinAdapter) ModelArgs(mdl, effort string) []string {
	return builtinModelArgs(a.spec.Kind, mdl, effort)
}

func (a *builtinAdapter) SessionFromArgs(args []string) string {
	return agentadapter.SessionIDFromArgs(a.spec.Launch, args)
}

func (a *builtinAdapter) LaunchArgs(ctx context.Context, o *Orchestrator, task model.Task, run *model.Run) ([]string, error) {
	return o.builtinLaunchArgs(ctx, task, run)
}

func (a *builtinAdapter) Capabilities(tr *transcript.Registry) (string, []string) {
	caps := []string{}
	transcripts := "terminal"
	if tr != nil && tr.Native(a.spec.Kind) {
		transcripts = "native"
		caps = append(caps, tr.Capabilities(a.spec.Kind)...)
	}
	caps = append(caps, "resume", "approvals", "model", "effort")
	return transcripts, caps
}

// customAdapter wraps a [[agents.custom]] entry behind AgentAdapter.
// Terminal-only entries keep the exact historical behavior (no resume, no
// approvals, no model selection). Entries declaring a native transcript,
// resume_args, model/effort flags, or dialog rules advertise and implement
// those capabilities.
type customAdapter struct {
	custom config.CustomAgent
	spec   agentadapter.Spec
}

func newCustomAdapter(ca config.CustomAgent) AgentAdapter {
	return &customAdapter{custom: ca, spec: ca.AdapterSpec()}
}

func (a *customAdapter) Spec() agentadapter.Spec { return a.spec }

func (a *customAdapter) ResumeArgs(sessionID string) []string {
	return a.spec.ResumeArgsFor(sessionID)
}

func (a *customAdapter) SupportsModelSelection() bool {
	return a.spec.HasModelSelection()
}

func (a *customAdapter) NormalizeModel(mdl, effort string) (string, string, error) {
	if !a.spec.HasModelSelection() {
		return "", "", fmt.Errorf("%w: agent kind %q does not support model or effort selection", ErrInvalid, a.spec.Kind)
	}
	if mdl != "" {
		if !a.spec.TakesModel() {
			return "", "", fmt.Errorf("%w: agent kind %q does not declare model_flag", ErrInvalid, a.spec.Kind)
		}
		if choice, ok := modelcatalog.ParseChoice(mdl); ok {
			return "", "", checkFamilyChoice(a.spec.Kind, choice)
		}
		if !agentModelRE.MatchString(mdl) {
			return "", "", fmt.Errorf("%w: agent_model %q is not a valid model id", ErrInvalid, mdl)
		}
	}
	if effort != "" {
		if a.spec.Launch.EffortFlag == "" {
			return "", "", fmt.Errorf("%w: agent kind %q does not declare effort_flag", ErrInvalid, a.spec.Kind)
		}
		if !agentEffortRE.MatchString(effort) {
			return "", "", fmt.Errorf("%w: agent_effort %q is not a valid effort level", ErrInvalid, effort)
		}
		if len(a.spec.Launch.Efforts) > 0 && !slices.Contains(a.spec.Launch.Efforts, effort) {
			return "", "", fmt.Errorf("%w: %s effort must be one of %s, got %q",
				ErrInvalid, a.spec.Kind, strings.Join(a.spec.Launch.Efforts, ", "), effort)
		}
	}
	return mdl, effort, nil
}

func (a *customAdapter) ModelArgs(mdl, effort string) []string {
	var args []string
	if mdl != "" && a.spec.Launch.ModelFlag != "" {
		args = append(args, a.spec.Launch.ModelFlag, mdl)
	}
	if effort != "" && a.spec.Launch.EffortFlag != "" {
		args = append(args, a.spec.Launch.EffortFlag, effort)
	}
	return args
}

func (a *customAdapter) SessionFromArgs(args []string) string {
	return agentadapter.SessionIDFromArgs(a.spec.Launch, args)
}

func (a *customAdapter) LaunchArgs(_ context.Context, _ *Orchestrator, task model.Task, run *model.Run) ([]string, error) {
	if err := refuseUnresolvedModel(task.AgentModel); err != nil {
		return nil, err
	}
	args := append([]string(nil), a.custom.Args...)
	if run.Resumed {
		if resume := a.ResumeArgs(run.AgentSessionID); len(resume) > 0 {
			args = append(args, resume...)
		}
	} else if a.spec.Launch.SessionIDFlag != "" {
		run.AgentSessionID = newSessionUUID()
		args = append(args, a.spec.Launch.SessionIDFlag, run.AgentSessionID)
	}
	if a.spec.HasModelSelection() {
		args = append(args, a.ModelArgs(task.AgentModel, task.AgentEffort)...)
	}
	return args, nil
}

func (a *customAdapter) Capabilities(tr *transcript.Registry) (string, []string) {
	transcripts := "terminal"
	hasNative := a.spec.HasNativeTranscript() || (tr != nil && tr.Native(a.spec.Kind))
	caps := make([]string, 0, len(a.custom.Capabilities)+6)
	seen := make(map[string]bool)
	add := func(c string) {
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		caps = append(caps, c)
	}

	if hasNative {
		transcripts = "native"
		if tr != nil {
			for _, c := range tr.Capabilities(a.spec.Kind) {
				add(c)
			}
		}
	}
	if a.spec.HasResume() {
		add("resume")
	}
	if a.spec.HasApprovals() {
		add("approvals")
	}
	if a.spec.TakesModel() {
		add("model")
	}
	if a.spec.Launch.EffortFlag != "" {
		add("effort")
	}
	for _, c := range a.custom.Capabilities {
		// What needs more than the name of the capability is advertised only
		// with it.
		if (c == "resume" && !a.spec.HasResume()) || (c == "approvals" && !a.spec.HasApprovals()) ||
			(c == "model" && !a.spec.TakesModel()) || (c == "effort" && a.spec.Launch.EffortFlag == "") {
			continue
		}
		add(c)
	}
	return transcripts, caps
}
