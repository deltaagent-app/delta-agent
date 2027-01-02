package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// How an agent CLI starts inside the sandbox of its project. The sandbox
// holds the run to its mode, so the CLI starts one way in every mode: with its
// own checks and its own command sandbox off, as it starts in Full auto
// without the sandbox (permissionLaunchFor). Only a run with a recipe starts
// this way. Every other run keeps the mapping in permissions.go.

// sandboxCLI is what the sandbox needs to know about one agent CLI.
type sandboxCLI struct {
	// searches: the CLI has a web search that runs at its provider, where the
	// gateway cannot see it.
	searches bool
	// noSearch switches that search off on the command line. It is empty for a
	// CLI whose search is switched off in its home (taskhome.SearchOffInHome).
	noSearch []string
}

// sandboxCLIs are the CLIs that run with their own checks off in the sandbox,
// each tried with the versions docs/notes/sandbox-clis.md names. A kind that
// is not here keeps the flags of its mode, inside the sandbox too.
var sandboxCLIs = map[string]sandboxCLI{
	transcript.AgentClaude:   {searches: true, noSearch: []string{"--disallowedTools=WebSearch"}},
	transcript.AgentCodex:    {searches: true, noSearch: []string{"-c", `web_search="disabled"`}},
	transcript.AgentAgy:      {searches: true},
	transcript.AgentOpenCode: {},
}

// startsUnchecked reports whether run starts with its CLI's own checks off
// because the sandbox stands around it.
func startsUnchecked(run model.Run) bool {
	_, ok := sandboxCLIs[run.AgentKind]
	return ok && run.Sandbox != nil
}

// uncheckedLaunch is what a run with a recipe adds to its launch. ok is false
// for a run that keeps the flags of its mode.
func uncheckedLaunch(run model.Run) (pl permissionLaunch, ok bool) {
	if !startsUnchecked(run) {
		return permissionLaunch{}, false
	}
	pl = permissionLaunchFor(run.AgentKind, model.PermissionFull)
	if run.Sandbox.SearchOff() {
		pl.Args = slices.Concat(pl.Args, sandboxCLIs[run.AgentKind].noSearch)
	}
	return pl, true
}

// sandboxWebSearch is the recipe's rule for the search that kind runs at its
// provider, nil for an agent not known to have one. No host list holds such a
// search, so where nobody is there to answer it is switched off in the CLI,
// which is all that holds it.
func sandboxWebSearch(kind string, column model.PermissionMode) *model.SandboxRule {
	if !sandboxCLIs[kind].searches {
		return nil
	}
	if column == model.PermissionReadOnly || column == model.PermissionSandbox {
		return &model.SandboxRule{Want: model.SandboxNone, Now: model.SandboxAgent}
	}
	return &model.SandboxRule{Want: model.SandboxProvider, Now: model.SandboxProvider}
}

// errSandboxSearchOldRunner refuses a start on a runner that would leave the
// agent's web search on.
var errSandboxSearchOldRunner = &RunnerUnsupportedError{Message: "this mode switches the agent's web search off in the task's home, " +
	"which a runner of an older build cannot do: update the runner"}

// runnerHoldsSearch reports whether a runner that announced has carries out the
// recipe's web search rule for kind. What goes on the command line needs
// nothing of the runner.
func runnerHoldsSearch(has func(string) bool, kind string, r *model.SandboxRecipe) bool {
	return !r.SearchOff() || len(sandboxCLIs[kind].noSearch) > 0 || has(runnerapi.FeatureSandboxSearch)
}

// customModeError refuses a mode for an agent a person added in a project
// without the sandbox: nothing there can hold the agent to it.
func customModeError(kind, mode string) error {
	return fmt.Errorf("%w: custom agent %q runs with its own settings outside the sandbox; permission_mode must be %s, not %s, "+
		"unless the project runs its tasks in Delta Agent's sandbox", ErrInvalid, kind, model.PermissionCLI, mode)
}

// modeNeedsSandbox reports whether only a sandbox can hold kind to mode: an
// agent a person added has no flags for one.
func (o *Orchestrator) modeNeedsSandbox(kind, mode string) bool {
	if mode == "" || mode == model.PermissionCLI {
		return false
	}
	_, custom := o.conf().CustomAgent(strings.TrimSpace(kind))
	return custom
}

// checkPermissionForKind rejects a mode nothing would hold kind to in the
// project.
func (o *Orchestrator) checkPermissionForKind(ctx context.Context, projectID, kind, mode string) error {
	if !o.modeNeedsSandbox(kind, mode) {
		return nil
	}
	sandboxed, err := o.projectSandboxed(ctx, projectID)
	if err != nil {
		return err
	}
	if !sandboxed {
		return customModeError(kind, mode)
	}
	return nil
}

// msgSandboxPermissions is the conversation line for a run that starts in the
// sandbox. Each branch is what the mode's column allows.
var msgSandboxPermissions = i18n.Define("server.status.sandboxPermissions",
	"Permissions: {mode, select, "+
		"read_only {Read only. Works in a sandbox where the workspace cannot be changed and only the agent’s model can be reached.} "+
		"ask {Ask first. Works in its sandbox; you are asked about a new host, a push or a secret that asks.} "+
		"sandbox {Unattended. Works in its sandbox; anything outside it is refused, never asked.} "+
		"full {Full auto. Works in its sandbox and reaches the internet without asking.} "+
		"other {{mode}}}",
	"Status line in a task's conversation when a run starts in Delta Agent's sandbox: the permission mode's label and what the sandbox lets the agent do. "+
		"Each branch is a mode; keep the labels as the permission-mode field words them for a project in the sandbox.")

// runPermissionStatus is the conversation line about the mode run starts in.
// ok is false for a run with the CLI's own settings, which needs none.
func runPermissionStatus(run model.Run) (line statusLine, ok bool) {
	if run.Sandbox != nil {
		return sayStatus(msgSandboxPermissions, i18n.Args{"mode": run.Sandbox.Mode}), true
	}
	if run.PermissionMode == "" || run.PermissionMode == model.PermissionCLI {
		return statusLine{}, false
	}
	return permissionStartStatus(run.PermissionMode), true
}
