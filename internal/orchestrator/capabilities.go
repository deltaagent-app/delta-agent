package orchestrator

import (
	"fmt"
	"os/exec"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

// agentSpec is the built-in descriptor for one supported agent kind: the label
// the UI shows and the resume argument prefix. Dialogs are answered from the
// options the agent draws (package prompt), so there are no key maps here.
//
// Capabilities and native-transcript support deliberately live in
// transcript.Registry: this table must not repeat them, so Agents() reports one
// source of truth for both.
type agentSpec struct {
	Label  string
	Resume []string // static prefix; the session id is appended
}

// agentSpecs is the single source of truth for labels and resume arguments.
var agentSpecs = map[string]agentSpec{
	transcript.AgentClaude: {
		Label:  "Claude Code",
		Resume: []string{"--resume"},
	},
	transcript.AgentCodex: {
		Label:  "Codex",
		Resume: []string{"resume"},
	},
	transcript.AgentOpenCode: {
		Label:  "OpenCode",
		Resume: []string{"--session"},
	},
	transcript.AgentAgy: {
		Label:  "Antigravity CLI",
		Resume: []string{"--conversation"},
	},
}

// agentSpecFor returns the descriptor for a configured kind. Unknown kinds have
// no resume support.
func agentSpecFor(kind string) (agentSpec, bool) {
	if a, ok := builtinAdapters[kind]; ok {
		s := a.Spec()
		return agentSpec{Label: s.Label, Resume: s.Launch.ResumeArgs}, true
	}
	spec, ok := agentSpecs[kind]
	return spec, ok
}

// resumeArgs returns the agent.start arguments that reattach to sessionID, or
// nil when the kind cannot resume or the session id is empty.
func resumeArgs(kind, sessionID string) []string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil
	}
	if a, ok := builtinAdapters[kind]; ok {
		return a.ResumeArgs(sessionID)
	}
	spec, ok := agentSpecFor(kind)
	if !ok || len(spec.Resume) == 0 {
		return nil
	}
	args := make([]string, 0, len(spec.Resume)+1)
	args = append(args, spec.Resume...)
	return append(args, sessionID)
}

func (o *Orchestrator) resumeArgsFor(kind, sessionID string) []string {
	if a, ok := o.adapterFor(kind); ok {
		return a.ResumeArgs(sessionID)
	}
	return resumeArgs(kind, sessionID)
}

// startRunArgs returns the extra agent.start arguments for a run: none for a
// fresh built-in attempt, the resume sequence for a resumed one.
func startRunArgs(run model.Run) []string {
	if !run.Resumed {
		return nil
	}
	return resumeArgs(run.AgentKind, run.AgentSessionID)
}

// agentStartArgs is the orchestrator-aware form of startRunArgs: a fresh custom
// agent receives its configured args (plus resume args when it declares them),
// while built-ins keep their adapter behavior.
func (o *Orchestrator) agentStartArgs(run model.Run) []string {
	if custom, ok := o.conf().CustomAgent(run.AgentKind); ok {
		args := append([]string(nil), custom.Args...)
		if run.Resumed {
			if resume := o.resumeArgsFor(run.AgentKind, run.AgentSessionID); len(resume) > 0 {
				args = append(args, resume...)
			}
		}
		return args
	}
	if run.Resumed {
		return startRunArgs(run)
	}
	return nil
}

// resumeCandidate picks the latest run RetryTask should reattach to. Manual
// start and autostart never resume; only a terminal task whose latest attempt
// has an agent session the kind knows how to resume, and that session holds a
// conversation (sessionHasConversation), qualifies.
func resumeCandidate(task model.Task, runs []model.Run, opts startOptions) *model.Run {
	if !opts.Resume || !task.Status.Terminal() || len(runs) == 0 {
		return nil
	}
	latest := runs[len(runs)-1]
	if len(resumeArgs(task.AgentKind, latest.AgentSessionID)) == 0 {
		return nil
	}
	if latest.RunnerID != task.RunnerID {
		// The session's log is on the machine the task has left.
		return nil
	}
	if !sessionHasConversation(runs) {
		return nil
	}
	return &latest
}

// sessionHasConversation reports whether the latest run's agent session ever
// got a turn, so resuming it brings the agent back to its work. Delta Agent
// names a fresh Claude session (--session-id) and creates an OpenCode one
// before the agent starts, so a run whose agent failed before the brief was
// delivered still records a session id. Claude never writes such a session:
// `claude --resume` answers "No conversation found with session ID" and
// exits. A resume would also never send the brief (a resumed run does not
// deliver the task prompt), leaving the agent with nothing to do. Retry then
// starts fresh instead.
//
// The runs that carry the session are walked from the latest back: one that
// delivered the brief (a prompt delivery marker) proves the conversation; a
// fresh run that did not, which is where the session began, disproves it. A
// resumed run passes the question to the run it resumed, unless its session
// differs from that run's: the agent reported a new session while it was
// live (a /clear, a fork), which therefore holds the conversation.
func sessionHasConversation(runs []model.Run) bool {
	if len(runs) == 0 {
		return false
	}
	session := runs[len(runs)-1].AgentSessionID
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if r.AgentSessionID != session {
			// runs[i+1] is a resumed run whose session its own agent reported.
			return true
		}
		if r.PromptDeliveryID != "" && r.PromptDeliveryID != resumedDeliveryMarker {
			return true
		}
		if !r.Resumed {
			return false
		}
	}
	return false
}

// agentCapabilities returns the capability list Agents() exposes for a kind,
// delegated to the kind's AgentAdapter.
func (o *Orchestrator) agentCapabilities(kind string) (transcripts string, caps []string) {
	if a, ok := o.adapterFor(kind); ok {
		return a.Capabilities(o.tr)
	}
	return "terminal", []string{}
}

// agentBinary is the configured executable for a kind: custom agents declare
// it explicitly, built-ins use their kind name. It is what CreateTask checks
// and what the run wrapper starts.
func (o *Orchestrator) agentBinary(kind string) string {
	if custom, ok := o.conf().CustomAgent(kind); ok {
		return custom.Binary
	}
	return kind
}

// agentStartBinary is the command the built-in host types for a run: the
// wrapper's name when a wrapper is installed on the run's PATH, else the
// configured binary itself. Herdr ignores it and types the kind's canonical
// executable instead.
func (o *Orchestrator) agentStartBinary(kind string, scope *taskScope) string {
	if scope != nil && scope.Binary != "" {
		return scope.Binary
	}
	return o.agentBinary(kind)
}

// errAgentNotEnabled refuses a kind that is not a configured agent platform.
func errAgentNotEnabled(kind string) error {
	return fmt.Errorf("%w: agent kind %q is not enabled; add it under Settings > Agent platforms", ErrInvalid, kind)
}

// ConfiguredAgentKinds are the agent kinds tasks may use: the configured
// built-in platforms, then custom kinds. The plan-usage collector reports
// only these.
func (o *Orchestrator) ConfiguredAgentKinds() []string {
	return o.conf().AgentKinds()
}

// AgentPlatforms lists every built-in agent platform, configured or not, for
// the settings page to add or remove, with the installed CLI's version
// against the range Delta Agent was tested with once it has been read
// (agentversion.go). Custom agents are not listed: they are defined, and so
// configured, in config.toml.
func (o *Orchestrator) AgentPlatforms() []model.AgentPlatform {
	cfg := o.conf()
	if o.containerEnabled() {
		o.warmContainerVersions(o.schedCtx, false)
	}
	kinds := config.BuiltinAgentKinds()
	out := make([]model.AgentPlatform, 0, len(kinds))
	for _, kind := range kinds {
		label := kind
		if spec, ok := agentSpecFor(kind); ok {
			label = spec.Label
		}
		p := model.AgentPlatform{
			Kind:       kind,
			Label:      label,
			Installed:  o.agentInstalled(kind),
			Container:  o.containerEnabled(),
			Configured: cfg.AllowedAgent(kind),
		}
		o.agentPlatformVersion(&p)
		out = append(out, p)
	}
	return out
}

// agentInstalled reports whether the configured executable exists on PATH.
// With [container] enabled the agent runs from the image, not the host: it
// counts as installed, and an image without it fails in the task's pane.
func (o *Orchestrator) agentInstalled(kind string) bool {
	if o.containerEnabled() {
		return true
	}
	_, err := exec.LookPath(o.agentBinary(kind))
	return err == nil
}
