package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// A task in a project with the sandbox on has a home of its own
// (internal/taskhome) when its agent can sign in there: with a sign-in Delta
// Agent holds, which goes in as a variable, or from a folder that holds nothing
// but that agent's sign-in. Any other task has the home of its agent
// (taskhome.AgentDir), which that agent's tasks share and no other agent's see,
// and its recipe says so. None has the home every container shares, which
// holds the sign-ins of all agents. host.forRun and runHome lead everything
// that reads the agent's files to the right one.

// errTaskHomeOldRunner refuses a start on a runner that would give the task
// the home every container shares.
var errTaskHomeOldRunner = &RunnerUnsupportedError{Message: "this project keeps each task's home apart from other agents' sign-ins, " +
	"which a runner of an older build cannot do: update the runner"}

// runnerMakesHome reports whether a runner can give a run the home that its
// recipe shares with shared (SandboxRecipe.HomeShared).
func runnerMakesHome(hello tunnel.Hello, shared string) bool {
	switch shared {
	case "":
		return hello.Has(runnerapi.FeatureTaskHome)
	case model.SandboxSharedAgent:
		return hello.Has(runnerapi.FeatureAgentHome)
	}
	return true
}

// sandboxHome is whose home a run has and what is mounted with it.
type sandboxHome struct {
	// Own is a home of the task's own, and false the one its agent's tasks
	// share. The other fields go only with one of its own.
	Own bool
	// SignIn is the access to the folder with the agent's sign-in, "" for a
	// run that needs none.
	SignIn string
	// Personal brings the person's own instructions and skills.
	Personal bool
}

// mounts are the recipe's folders for h.
func (h sandboxHome) mounts() []model.SandboxMount {
	if !h.Own {
		return []model.SandboxMount{{Part: model.SandboxHome, Access: model.SandboxWrite, Shared: model.SandboxSharedAgent}}
	}
	out := []model.SandboxMount{{Part: model.SandboxHome, Access: model.SandboxWrite}}
	if h.SignIn != "" {
		out = append(out, model.SandboxMount{Part: model.SandboxSignInFolder, Access: h.SignIn, Shared: model.SandboxSharedAgent})
	}
	if h.Personal {
		out = append(out, model.SandboxMount{Part: model.SandboxPersonal, Access: model.SandboxRead})
	}
	return out
}

// taskSandboxHome decides the home of a sandboxed run of task with agent kind.
// It opens no sign-in: whether Delta Agent holds one is enough.
func (o *Orchestrator) taskSandboxHome(ctx context.Context, task model.Task, kind string) (sandboxHome, error) {
	var h sandboxHome
	if _, custom := o.conf().CustomAgent(kind); custom {
		// Where it keeps its sign-in is not known.
		return h, nil
	}
	_, _, onProvider := agentProviderModel(kind, task.AgentModel)
	switch kind {
	case transcript.AgentClaude:
		held, err := o.holdsLogin(ctx, kind, claudeAccountID(task))
		if err != nil {
			return h, err
		}
		h.Own = onProvider || held
	case transcript.AgentOpenCode:
		// Its own sign-ins are rows in the database that also holds its
		// sessions: only a key Delta Agent holds works in another home.
		provider, _, ok := splitOpenCodeModel(task.AgentModel)
		if !ok {
			break
		}
		if _, ok := opencodeProviderFor(provider); !ok {
			break
		}
		held, err := o.holdsLogin(ctx, kind, provider)
		if err != nil {
			return h, err
		}
		h.Own = held
	default:
		h.Own = taskhome.SignInAccess(kind) != ""
		if !onProvider {
			h.SignIn = taskhome.SignInAccess(kind)
		}
	}
	if !h.Own || task.ProjectID == "" || !taskhome.TakesPersonal(kind) {
		return h, nil
	}
	p, err := o.st.GetProject(ctx, task.ProjectID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return h, err
	}
	h.Personal = p != nil && p.SandboxPersonal
	return h, nil
}

// holdsLogin reports whether Delta Agent holds a sign-in for an account.
func (o *Orchestrator) holdsLogin(ctx context.Context, kind, account string) (bool, error) {
	_, err := o.st.GetAgentLogin(ctx, kind, account)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the sign-ins Delta Agent holds: %w", err)
	}
	return true, nil
}

// runHomeChanges reports whether a new run of task gets another home than the
// run from had, whose conversation it then cannot resume: the project's
// sandbox was switched, the sign-in is held since, or the run is from before
// agents had homes of their own. What cannot be read counts as no change; the
// start then fails on it.
func (o *Orchestrator) runHomeChanges(ctx context.Context, task model.Task, from model.Run) bool {
	on, err := o.projectSandboxed(ctx, task.ProjectID)
	if err != nil {
		return false
	}
	next := model.Run{TaskID: task.ID, RunnerID: task.RunnerID, AgentKind: task.AgentKind}
	if on {
		h, err := o.taskSandboxHome(ctx, task, task.AgentKind)
		if err != nil {
			return false
		}
		next.Sandbox = &model.SandboxRecipe{Mounts: h.mounts()}
	}
	// Without containers, a sandboxed run from before agents had homes of their
	// own and a run outside the sandbox have different homes too.
	return next.Sandbox.HomeShared() != from.Sandbox.HomeShared() || o.runHome(next) != o.runHome(from)
}

// renderHomeHandoff words the conversation so far for an agent that starts
// fresh because its task has another home now.
func (o *Orchestrator) renderHomeHandoff(ctx context.Context, task model.Task, runs []model.Run) string {
	turns := o.handoffTurns(ctx, task, runs)
	if len(turns) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## The conversation so far\n\n" +
		"This task has another home folder than before, and the earlier agent's session stayed in the old one, " +
		"so you start a new one here; below is what was said in it, oldest first. Your brief above is the task it began with.\n\n" +
		"Pick the work up where it stopped; do not redo what is already done.\n")
	writeHandoffTurns(&b, turns)
	return strings.TrimRight(b.String(), "\n")
}

// containerRunHome makes the home of a run's container or bubblewrap sandbox
// on this machine and gives its mounts, the home itself first.
func (o *Orchestrator) containerRunHome(ctx context.Context, h *host, task model.Task, run model.Run) (string, []container.Mount, error) {
	if run.Sandbox == nil {
		home := o.conf().Container.Home
		return home, []container.Mount{{Source: home}}, container.EnsureHome(home)
	}
	user, err := os.UserHomeDir()
	if err != nil && run.Sandbox.Access(model.SandboxPersonal) != "" {
		return "", nil, err
	}
	home, err := taskhome.Prepare(taskhome.Request{
		DataDir: h.dataDir(), UserHome: user, TaskID: task.ID, Agent: run.AgentKind, Recipe: run.Sandbox,
	})
	if err != nil {
		return "", nil, err
	}
	o.notePersonalSkipped(ctx, task.ID, run.ID, home.Skipped)
	return home.Dir, home.Mounts, nil
}

// maxSkippedNamed is how many left-out files the timeline names.
const maxSkippedNamed = 20

// maxSkippedSaid is how many of them the conversation names.
const maxSkippedSaid = 5

var (
	msgPersonalSkipped = i18n.Define("server.status.sandboxPersonalSkipped",
		"{count, plural, one {# of your own instruction or skill files stayed out of the sandbox} other {# of your own instruction and skill files stayed out of the sandbox}}: {files}. A file that can hold a sign-in, a link that leads elsewhere and a file that is too large are never copied.",
		"Status line in a task's conversation. {files} lists the first few file names, separated by commas.")
	msgHomeChanged = i18n.Define("server.status.sandboxHomeChanged",
		"This task has another home folder than before, so the agent starts a new session and gets the conversation so far with its brief.",
		"Status line in a task's conversation, after the project's sandbox was switched or Delta Agent got the account's sign-in.")
)

// notePersonalSkipped says on the timeline and in the conversation which of
// the person's files the task did not get.
func (o *Orchestrator) notePersonalSkipped(ctx context.Context, taskID, runID string, skipped []model.SandboxSkipped) {
	if len(skipped) == 0 {
		return
	}
	o.timeline(ctx, taskID, runID, "sandbox.personal_skipped", map[string]any{
		"count": len(skipped), "files": skipped[:min(len(skipped), maxSkippedNamed)],
	})
	names := make([]string, 0, maxSkippedSaid+1)
	for _, s := range skipped[:min(len(skipped), maxSkippedSaid)] {
		names = append(names, s.Path)
	}
	if len(skipped) > maxSkippedSaid {
		names = append(names, "…")
	}
	o.appendRunStatus(ctx, taskID, runID, msgPersonalSkipped, i18n.Args{"count": len(skipped), "files": strings.Join(names, ", ")})
}

// checkHome is the home a check of a task's work runs with on the machine h:
// the one its run had, or "" for the home every container shares when that run
// had no sandbox. A run from before agents had homes of their own had that one
// too; its checks run the agent's code, so they get the agent's home instead.
func (o *Orchestrator) checkHome(ctx context.Context, h *host, row model.CheckRun) (string, error) {
	run, err := o.checkRunOf(ctx, row)
	if errors.Is(err, store.ErrNotFound) || err == nil && (run == nil || run.Sandbox == nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	at := model.Run{TaskID: row.TaskID, AgentKind: run.AgentKind, Sandbox: run.Sandbox}
	if !at.Sandbox.ApartHome() {
		at.Sandbox = &model.SandboxRecipe{Mounts: sandboxHome{}.mounts()}
	}
	if h.remote() && !runnerMakesHome(h.rc.hello, at.Sandbox.HomeShared()) {
		return "", errTaskHomeOldRunner
	}
	home := h.forRun(at).home
	if home == "" {
		return "", fmt.Errorf("the sandbox has no home for agent kind %q", run.AgentKind)
	}
	return home, nil
}
