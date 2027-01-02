package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/store"
)

// The sandbox recipe of a run: one answer to "what may this agent reach",
// made from the permission mode, the project and the task before the start
// (sandboxRecipe), stored with the run, and carried out by internal/sandbox.
// Only a project with the switch on has one (model.Project.Sandbox); every
// other start goes as if this file were not there.

// sandboxTask is what a task puts into its runs' recipes, besides the hosts
// and limits it is combined with (sandboxValues).
type sandboxTask struct {
	AgentKind string
	// OwnModel are the addresses the server's configuration gives the
	// agent's model (config.ContainerConfig.ModelHosts).
	OwnModel []string
	// Question is a question about the code: nothing is written where it
	// reads, so it has no artifact folder.
	Question bool
	// Home says whose home the run has and what goes with it.
	Home sandboxHome
}

// sandboxMode is the column of the table of modes a stored mode follows.
// Auto-edit is Ask first: with the edits inside the sandbox there is nothing
// left to tell them apart. The agent's own settings are Ask first too: they
// say nothing Delta Agent can hold an agent to.
func sandboxMode(mode model.PermissionMode) (model.PermissionMode, error) {
	switch mode {
	case model.PermissionReadOnly, model.PermissionAsk, model.PermissionSandbox, model.PermissionFull:
		return mode, nil
	case model.PermissionEdit, model.PermissionCLI, "":
		return model.PermissionAsk, nil
	}
	return "", fmt.Errorf("the sandbox has no permission mode %q", mode)
}

// sandboxRecipe combines a permission mode with the hosts and limits of the
// server, the project and the task (combineSandbox). It reads nothing else:
// the same three give the same recipe.
//
// Each rule says what the mode asks for and what holds today. A change that
// enforces a rule sets Now to Want here and teaches internal/sandbox the word.
func sandboxRecipe(mode model.PermissionMode, values sandboxValues, task sandboxTask) (*model.SandboxRecipe, error) {
	column, err := sandboxMode(mode)
	if err != nil {
		return nil, err
	}
	if mode == "" {
		mode = model.PermissionCLI
	}
	held := func(rule string) model.SandboxRule { return model.SandboxRule{Want: rule, Now: rule} }
	r := &model.SandboxRecipe{
		Version: model.SandboxRecipeVersion,
		Mode:    column,
		Hosts: model.SandboxHosts{
			Model:    append(egress.AgentHosts(task.AgentKind), task.OwnModel...),
			List:     append([]string{}, values.Hosts...),
			OwnModel: task.OwnModel,
			Other:    held(model.SandboxRefuse),
		},
		API: held(model.SandboxTask),
		// A person answers for a secret set to "always ask" in every mode.
		AskSecrets: held(model.SandboxAsk),
		Credentials: []model.SandboxCredential{
			{Kind: model.SandboxSignIn, Name: task.AgentKind},
			{Kind: model.SandboxRunToken},
		},
		Limits:  values.Limits,
		Network: values.Network,
		From:    values.From,
	}
	if r.Hosts.Model == nil {
		r.Hosts.Model = []string{}
	}
	if mode != column {
		r.TaskMode = mode
	}
	tree := model.SandboxWrite
	switch column {
	case model.PermissionReadOnly:
		tree = model.SandboxRead
		r.Hosts.List = []string{}
		// The model and nothing else, whatever the project chose.
		r.Network = ""
		if r.From != nil {
			from := *r.From
			from.Hosts, r.From = nil, &from
		}
		r.Commits = held(model.SandboxNone)
		// The model's hosts take no push, and there is nothing to push.
		r.Push = held(model.SandboxNone)
		r.API = held(model.SandboxReading)
		r.AskSecrets = held(model.SandboxNone)
		r.Tools = model.SandboxRule{Want: model.SandboxReading, Now: model.SandboxAgent}
	case model.PermissionAsk:
		r.Hosts.Other = held(model.SandboxAsk)
		r.Commits = held(model.SandboxOwnBranch)
		r.Push = held(model.SandboxAsk)
		r.Tools = model.SandboxRule{Want: model.SandboxAllowedAsk, Now: model.SandboxAgent}
	case model.PermissionSandbox:
		r.Commits = held(model.SandboxOwnBranch)
		r.Push = held(model.SandboxNone)
		r.AskSecrets = held(model.SandboxRefuse)
		r.Tools = model.SandboxRule{Want: model.SandboxAllowed, Now: model.SandboxAgent}
	case model.PermissionFull:
		r.Hosts.Other = held(model.SandboxPublic)
		r.Commits = held(model.SandboxOwnBranch)
		r.Push = held(model.SandboxOwnBranch)
		r.Tools = model.SandboxRule{Want: model.SandboxAllButAsk, Now: model.SandboxAgent}
	}
	r.WebSearch = sandboxWebSearch(task.AgentKind, column)
	if r.Network == model.SandboxDirect {
		// Nothing stands between the container and the network.
		r.Hosts.Other.Now = model.SandboxAnyHost
	}
	r.Mounts = []model.SandboxMount{
		{Part: model.SandboxWorkspace, Access: tree},
		{Part: model.SandboxGit, Access: tree},
	}
	if !task.Question {
		r.Mounts = append(r.Mounts, model.SandboxMount{Part: model.SandboxArtifacts, Access: model.SandboxWrite})
	}
	r.Mounts = append(r.Mounts,
		model.SandboxMount{Part: model.SandboxTemp, Access: model.SandboxWrite},
	)
	r.Mounts = append(r.Mounts, task.Home.mounts()...)
	return r, nil
}

// sandboxRank orders the modes by what their recipes let an agent reach.
// Ask first and Unattended reach the same and differ in who answers, so they
// rank the same, and so does all that follows Ask first. Read only is below
// them: its agent cannot hand out work that writes.
var sandboxRank = map[model.PermissionMode]int{
	model.PermissionReadOnly: 0,
	model.PermissionAsk:      1,
	model.PermissionSandbox:  1,
	model.PermissionFull:     2,
}

// modeWithin reports whether mode m gives an agent no more than own does, in
// a project that runs its tasks in the sandbox or in one that does not
// (permissionWithin).
func modeWithin(sandboxed bool, m, own model.PermissionMode) bool {
	if !sandboxed {
		return permissionWithin(m, own)
	}
	cm, err := sandboxMode(m)
	if err != nil {
		return false
	}
	co, err := sandboxMode(own)
	return err == nil && sandboxRank[cm] <= sandboxRank[co]
}

// modeWithinProject is modeWithin for a project by id. One that cannot be read
// needs m to be within own either way.
func (o *Orchestrator) modeWithinProject(ctx context.Context, projectID string, m, own model.PermissionMode) bool {
	sandboxed, err := o.projectSandboxed(ctx, projectID)
	if err != nil {
		return modeWithin(false, m, own) && modeWithin(true, m, own)
	}
	return modeWithin(sandboxed, m, own)
}

// projectModeLabel is modeLabel for a project by id.
func (o *Orchestrator) projectModeLabel(ctx context.Context, projectID, mode string) string {
	sandboxed, err := o.projectSandboxed(ctx, projectID)
	return modeLabel(err == nil && sandboxed, mode)
}

// sandboxLimits are the limits a run gets today: [container] cpus and
// [task_scope]'s memory limits, as containerLimits applies them.
func sandboxLimits(cfg *config.Config) model.SandboxLimits {
	out := model.SandboxLimits{CPUs: cfg.Container.CPUs}
	if ts := cfg.TaskScope; ts.TaskScopeEnabled() && ts.MemoryMax != "" {
		out.MemoryMax, out.MemoryHigh, out.SwapMax = ts.MemoryMax, ts.MemoryHigh, ts.MemorySwapMax
	}
	return out
}

// errSandboxOldRunner refuses a start on a runner that would leave the recipe
// out.
var errSandboxOldRunner = &RunnerUnsupportedError{Message: "this project runs its tasks in the sandbox, " +
	"which a runner of an older build cannot start: update the runner"}

// recipeLimits copies the recipe's limits into spec.
func recipeLimits(spec *container.Spec, r *model.SandboxRecipe) {
	spec.CPUs = r.Limits.CPUs
	containerLimits(spec, config.TaskScopeConfig{
		MemoryMax: r.Limits.MemoryMax, MemoryHigh: r.Limits.MemoryHigh, MemorySwapMax: r.Limits.SwapMax,
	})
}

// projectSandboxed reports whether a project's new runs start from a recipe.
// A project that cannot be read is an error: the start must not go without.
func (o *Orchestrator) projectSandboxed(ctx context.Context, projectID string) (bool, error) {
	if projectID == "" || o.st == nil {
		return false, nil
	}
	p, err := o.st.GetProject(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return p.Sandbox, nil
}

// SetProjectSandboxPersonal switches whether the project's sandboxed tasks get
// the person's own instructions and skills, from their next start on.
func (o *Orchestrator) SetProjectSandboxPersonal(ctx context.Context, id string, on bool) (*model.Project, error) {
	if err := o.st.SetProjectSandboxPersonal(ctx, id, on); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: project %s", ErrNotFound, id)
		}
		return nil, err
	}
	o.log.Info("project sandbox: the person's instructions and skills switched", "project", id, "on", on)
	return o.GetProject(ctx, id)
}

// SandboxReadsOnly reports whether the run a task's token belongs to, its
// latest, only reads Delta Agent's API.
func (o *Orchestrator) SandboxReadsOnly(ctx context.Context, taskID string) (bool, error) {
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil || run == nil {
		return false, err
	}
	return run.Sandbox != nil && run.Sandbox.ReadsAPI(), nil
}

// runSandbox is the recipe run starts with, or the exception that leaves it
// outside the sandbox; both nil in a project that has not moved. It is an error
// when the recipe cannot be made or carried out here.
func (o *Orchestrator) runSandbox(ctx context.Context, task model.Task, run model.Run) (*model.SandboxRecipe, *model.SandboxException, error) {
	// Read once: the project can move while a task starts.
	var project *model.Project
	if task.ProjectID != "" && o.st != nil {
		p, err := o.st.GetProject(ctx, task.ProjectID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("sandbox: read the project: %w", err)
		}
		if err == nil {
			project = p
		}
	}
	if project == nil || !project.Sandbox {
		// The project was switched back after the task got its mode.
		if o.modeNeedsSandbox(run.AgentKind, run.PermissionMode) {
			return nil, nil, customModeError(run.AgentKind, run.PermissionMode)
		}
		if project == nil {
			return nil, nil, nil
		}
		return nil, project.SandboxException, nil
	}
	r, err := o.projectRecipe(ctx, project, task, run)
	return r, nil, err
}

// projectRecipe is the recipe of a run in a project that runs its tasks in the
// sandbox.
func (o *Orchestrator) projectRecipe(ctx context.Context, project *model.Project, task model.Task, run model.Run) (*model.SandboxRecipe, error) {
	cfg := o.conf()
	bwrap, err := o.sandboxBubblewrap(ctx, task.RunnerID)
	if err != nil {
		return nil, err
	}
	home, err := o.taskSandboxHome(ctx, task, run.AgentKind)
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	r, err := sandboxRecipe(run.PermissionMode,
		combineSandbox(cfg, project.SandboxSettings, task.Sandbox),
		sandboxTask{AgentKind: run.AgentKind, OwnModel: cfg.Container.ModelHosts(run.AgentKind), Question: task.IsQuestion(), Home: home})
	if err != nil {
		return nil, err
	}
	if err := o.holdAsking(ctx, task, r); err != nil {
		return nil, err
	}
	if err := sandbox.Check(r); err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	if bwrap != "" {
		if sandbox.Direct(r) {
			return nil, errSandboxDirectBox
		}
		o.holdRecipe(ctx, task.ID, r)
	}
	return r, nil
}

// holdAsking leaves in r what can be held for a run of task about questions and
// pushes: a runner of an older build asks nothing, and an agent that reads a
// secret without asking may hold a Git sign-in of its own.
func (o *Orchestrator) holdAsking(ctx context.Context, task model.Task, r *model.SandboxRecipe) error {
	if r.Hosts.Other.Now == model.SandboxAsk && task.RunnerID != "" {
		if rc := o.runnerConn(task.RunnerID); rc == nil || !rc.hello.Has(runnerapi.FeatureSandboxAsk) {
			r.Hosts.Other.Now = model.SandboxRefuse
		}
	}
	secrets, err := o.effectiveSecrets(ctx, task.ProjectID, o.taskOwner(ctx, task))
	if err != nil {
		return fmt.Errorf("sandbox: read the secrets: %w", err)
	}
	if slices.ContainsFunc(secrets, func(s store.SecretRecord) bool { return !s.AlwaysAsk }) {
		pushByAgent(r)
	}
	return nil
}

// pushByAgent says that nothing holds the agent to its push rule: it was given
// a secret or a connection, which may be a Git sign-in. In Read only it has
// neither, and no host that takes a push.
func pushByAgent(r *model.SandboxRecipe) {
	if r.Mode != model.PermissionReadOnly {
		r.Push.Now = model.SandboxAgent
	}
}

// withConnections is r with the connections the run was given, by name.
func withConnections(r *model.SandboxRecipe, names []string) *model.SandboxRecipe {
	out := *r
	out.Credentials = slices.Clone(r.Credentials)
	for _, name := range names {
		out.Credentials = append(out.Credentials, model.SandboxCredential{Kind: model.SandboxConnection, Name: name})
	}
	if len(names) > 0 {
		pushByAgent(&out)
	}
	return &out
}

// sandboxNetworkSection is the "## Network" block of a task in a project with
// the sandbox on. The context is written once and a queued task's mode can
// still change, so it says what every mode reaches.
func (o *Orchestrator) sandboxNetworkSection(ctx context.Context, projectID string, task *model.TaskSandbox) (string, error) {
	p, err := o.st.GetProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	values := combineSandbox(o.conf(), p.SandboxSettings, task)
	readOnly := "- Read only: nothing more. The workspace is read-only too, apart from\n" +
		"  " + artifacts.WorkDir + "; write other files to the temporary folder.\n"
	refused := "Any other host is refused with HTTP 403, and there is no DNS or direct\n" +
		"connection, so git over SSH does not work (use https remotes) and a tool that\n" +
		"ignores the proxy variables cannot connect. When the work needs another host,\n" +
		"say which one, with its port, and ask the human to add it to the project's\n" +
		"sandbox settings or to a new task. An agent cannot add one.\n"
	asks := "In Ask first another host is asked about: the connection waits up to 30 seconds\n" +
		"while the human is asked, and goes on after a yes. Without an answer by then it\n" +
		"fails with HTTP 403, and you get a message when the human answers: go on with\n" +
		"other work or end your turn, and do not keep trying. An agent cannot answer.\n"
	if values.Network == model.SandboxDirect {
		return "## Network\n" +
			"This task's agent runs in a sandbox. In Ask first, Unattended and Full auto it\n" +
			"has a direct network: no host is held back. In Read only Delta Agent's proxy\n" +
			"(HTTP_PROXY and HTTPS_PROXY are then set) is the only way out:\n" +
			readOnly + refused + sandboxPushSection + sandboxSubmoduleSection, nil
	}
	list := "nothing more (no hosts are listed)"
	if len(values.Hosts) > 0 {
		list = strings.Join(values.Hosts, ", ")
	}
	return "## Network\n" +
		"This task's agent runs in a sandbox with no network of its own. Delta Agent's\n" +
		"proxy (HTTP_PROXY and HTTPS_PROXY are set) lets it reach its model and, by\n" +
		"permission mode:\n" +
		readOnly +
		"- Ask first and Unattended: " + list + ".\n" +
		"- Full auto: any public host, and of private addresses only those above.\n" +
		refused + asks + sandboxPushSection + sandboxSubmoduleSection, nil
}

// sandboxPushSection is how the agent of a sandboxed task has its branch
// pushed. It holds for every mode, as sandboxNetworkSection does.
const sandboxPushSection = "\n## Pushing\n" +
	"This task has no Git sign-in. Delta Agent pushes for it: this task's own branch,\n" +
	"never forced, never a protected branch. In Ask first the human is asked about each\n" +
	"push, in Full auto it goes at once, and in Read only and Unattended nothing is\n" +
	"pushed: a person does that from the review. Ask only when the work needs the branch\n" +
	"on the Git host now. Commit first, then:\n\n" +
	`    curl -s -X POST -H "Authorization: Bearer ${DELTA_AGENT_TOKEN:-}" -H "Content-Type: application/json" \` + "\n" +
	`      "$DELTA_AGENT_URL/api/tasks/$DELTA_AGENT_TASK_ID/push-request" -d '{"reason":"why it has to be pushed now"}'` + "\n\n" +
	"The answer says whether it is pushed, asked or refused, and why. When it is asked,\n" +
	"only the commits so far are part of it, and you get a message when the human answers."

// sandboxSubmoduleSection is what the agent of a sandboxed task cannot do in a
// submodule (gitguard/submodules.go), and what to do instead.
const sandboxSubmoduleSection = "\n\n## Submodules\n" +
	"Git here cannot change a submodule: `git submodule update` and a commit inside one\n" +
	"fail with \"Read-only file system\". When the work needs the files of an empty one and\n" +
	"its host can be reached, clone it into its folder (`git clone <url> <path>`) and check\n" +
	"out the commit that `git ls-tree HEAD <path>` names. Do not commit there: nobody brings\n" +
	"that commit in. When a submodule has to change, say which one and how in your reply; it\n" +
	"takes a task in a project for the submodule's own repository."
