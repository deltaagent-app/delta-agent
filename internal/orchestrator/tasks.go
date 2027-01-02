package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// CreateTaskInput is the validated payload for a new task. TemplateID fills any
// field the caller left empty. ParentID/DependsOn link follow-up work.
type CreateTaskInput struct {
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
	// ProjectID scopes the task to a project. When repo_path is empty the
	// project's working directory is used, which is the normal path: the
	// selected project decides where the agent runs.
	ProjectID string `json:"project_id"`
	RepoPath  string `json:"repo_path"`
	AgentKind string `json:"agent_kind"`
	// AgentModel and AgentEffort choose the model and reasoning effort for
	// the resolved agent kind. Absent inherits a template's
	// choice for that same kind, then the agent account's default; "" is the
	// CLI's own default.
	AgentModel  *string `json:"agent_model"`
	AgentEffort *string `json:"agent_effort"`
	// AgentAccount names a Claude account. A non-empty value is only valid
	// with the claude kind, or opencode on a Claude Agent model
	// (claude-agent/…); nil inherits a same-kind template or parent,
	// while an explicit empty string selects the default account (or stores
	// none on a non-Claude account, overriding any inherited pin).
	AgentAccount *string `json:"agent_account"`
	// Choose has Delta Agent choose the agent, account, model and effort from
	// how hard the work is (task_choice.go). It replaces the four fields
	// above, which must then be absent, and every default they would
	// inherit.
	Choose *ChoiceRequest `json:"choose"`
	// PermissionMode is the task's permission mode (model.PermissionCLI …
	// PermissionFull). Absent or "" inherits: the template's, the parent
	// task's, the creating agent's own, then the project default
	// (its unattended one for a schedule or trigger task). An agent caller
	// cannot ask for more than its own task's mode.
	PermissionMode *string `json:"permission_mode"`
	// PlatformCore renders the task with the Delta Agent core (platform_core.go):
	// its replies guide and protocols go to the agent's system prompt instead
	// of the context. Absent inherits the parent task's, then [agents]
	// platform_core.
	PlatformCore *bool `json:"platform_core"`
	// AutocompactTokens is the task's compaction window (Claude, Codex and
	// OpenCode): its agent compacts before its context reaches it. 100000 to
	// 300000; absent inherits the parent task's, and 0 or none means
	// [agents] autocompact_tokens, applied as each run starts.
	AutocompactTokens *int64 `json:"autocompact_tokens"`
	Autostart         *bool  `json:"autostart"`
	// Worktree asks for (true) or declines (false) the task's own worktree;
	// absent inherits the template, else asks for one. It
	// only holds in a git checkout while [git] worktrees is on.
	Worktree   *bool  `json:"worktree"`
	TemplateID string `json:"template_id"`
	// ProfileID is refused: named agents were archived.
	ProfileID string   `json:"profile_id"`
	SkillIDs  []string `json:"skill_ids"`
	MemoryIDs []string `json:"memory_ids"`
	// RubricID names the definition of done; the criteria are snapshotted
	// onto the task.
	RubricID string `json:"rubric_id"`
	// ScheduleID is set by the scheduler when a schedule creates a task. It is
	// accepted here so the link is written atomically with the task row.
	ScheduleID string `json:"schedule_id"`
	// TriggerID is set by a trigger fire. It is never decoded from a request:
	// only the trigger path may claim a task came from a trigger.
	TriggerID string `json:"-"`
	ParentID  string `json:"parent_id"`
	DependsOn string `json:"depends_on"`
	// ArtifactIDs references existing artifacts of the task's project. They
	// are listed after the brief and exported to the working directory.
	ArtifactIDs []string `json:"artifact_ids"`
	// ImageIDs attaches unclaimed images uploaded with POST /api/images. They
	// must belong to the task's project; they are listed after the brief and
	// written to the working directory.
	ImageIDs []string `json:"image_ids"`
	// SubtaskKey marks a task another task's agent delegated with a
	// delta-agent:subtask block; ParentID is the delegating task. It is set by
	// the subtask capture and never decoded from a request.
	SubtaskKey string `json:"-"`
	// IssueID files the task under an issue of its project, by id or
	// identifier. A follow-up or subtask without one inherits its parent's.
	IssueID string `json:"issue_id"`
	// StartBranch continues an existing local branch of the task's
	// repository instead of branching a new one: the task runs in the
	// worktree that has it checked out, or checks it out into its own.
	// StartWorktree names a worktree on a detached HEAD instead (with
	// StartBranch empty). Either one needs a project and worktrees, forces
	// the task into a worktree, and is refused while a task that is not
	// done still has the branch. On a runner (RunnerID, never a pool) the
	// branch is one of the runner's repository, checked out there.
	StartBranch   string `json:"start_branch"`
	StartWorktree string `json:"start_worktree"`
	// RunnerID runs the task on a remote runner; "" runs it on this server.
	// Absent inherits the parent task's machine, then the project's runner.
	// RepoPath is then a path on the runner; the project's working
	// directory maps onto its runner_path there.
	RunnerID *string `json:"runner_id"`
	// RunnerPool places the task on any connected runner that carries
	// every label in RunnerLabels (any runner when there is none) and has a
	// free slot, when the queue starts it; absent follows the parent, then
	// the project. It and a non-empty RunnerID are exclusive.
	RunnerPool   *bool     `json:"runner_pool"`
	RunnerLabels *[]string `json:"runner_labels"`
	// Sandbox changes the hosts and limits the task gets in a project that
	// runs its tasks in the sandbox. A follow-up or subtask takes over its
	// parent's. An agent can only make them tighter than its own task's.
	Sandbox *SandboxInput `json:"sandbox"`
	// noSubIssues keeps the task from coordinating its issue's sub-issues: a
	// bake-off contender does the whole issue itself, as the others do.
	noSubIssues bool
	// question makes the task one that only answers a question about the code
	// (task_question.go), which fixes most of what is above.
	question *model.TaskQuestion
	// inheritedModel says that AgentModel is the parent task's, passed on: an
	// agent caller did not name it, so it is not held to the person's blocked
	// models (checkAgentPick).
	inheritedModel bool
	// choice is the answer to Choose, once settled, and reservation the room
	// held for it until the task is stored (settleChoice).
	choice      *model.TaskChoice
	reservation int
	// id is the new task's id, when what asks for it has to know that
	// beforehand (thread_task_actions.go).
	id string
	// kept are the settings of an archived named agent the task starts with:
	// those its schedule or trigger keeps, or those of the task it follows up.
	kept *model.KeptSettings
	// issueStart marks a task POST /api/issues/{id}/start created; the issue
	// timeline then records issue.started instead of issue.task_linked.
	issueStart bool
	// sandbox is Sandbox once resolved, for the context's Network section.
	sandbox *model.TaskSandbox
	// caller is who creates the task. An agent caller is stamped on the row
	// (model.Task.CreatedByTaskID) and cannot file it under a triage issue.
	// Set by the …As methods and the subtask path, never decoded.
	caller Caller
	// owner is the account whose personal secrets the context lists: the
	// person the task acts for (taskOwner). Set when the context renders.
	owner string
}

// namesAgentPick reports whether an agent created the request and named the
// agent, account or model to run it with. What Delta Agent chose is not the
// agent's pick, and was held to the person's settings already.
func (in CreateTaskInput) namesAgentPick() bool {
	return in.caller.Agent && !in.inheritedModel && in.choice == nil &&
		(strings.TrimSpace(in.AgentKind) != "" || in.AgentAccount != nil || in.AgentModel != nil)
}

// CreateTask persists a queued task and, when autostart is requested, enqueues
// it for the scheduler. It never starts the agent inline: admission is the
// scheduler's job and honours the global/per-repo limits.
func (o *Orchestrator) CreateTask(ctx context.Context, in CreateTaskInput) (*model.TaskView, error) {
	return o.CreateTaskAs(ctx, Human, in)
}

// CreateTaskAs is CreateTask on behalf of c. A task an agent creates records
// the agent's task, which may later stop, retry or delete it.
func (o *Orchestrator) CreateTaskAs(ctx context.Context, c Caller, in CreateTaskInput) (*model.TaskView, error) {
	if c.Agent || c.projects != nil {
		in.caller = c
	}
	create := o.st.CreateTask
	if in.Choose != nil {
		// Before the lock below: a choice may wait for a usage source.
		chosen, release, err := o.settleChoice(ctx, c, in)
		if err != nil {
			return nil, err
		}
		defer release()
		in = chosen
		create = func(ctx context.Context, t model.Task) error { return o.storeChosen(ctx, t, in.reservation) }
	}
	if in.hasStartTarget() {
		startTargetMu.Lock()
		defer startTargetMu.Unlock()
	}
	p, err := o.prepareTask(ctx, in)
	if err != nil {
		return nil, err
	}
	if err := create(ctx, p.task); err != nil {
		return nil, err
	}
	o.announceTask(ctx, p, in.issueStart)
	return o.GetTask(ctx, p.task.ID)
}

// preparedTask is a validated task row plus what its creation announces.
type preparedTask struct {
	task   model.Task
	rubric *model.Rubric
	refs   []model.Artifact
	images []model.Image
	caller Caller
}

// taskProject resolves the project and parent of a new task. A follow-up
// inherits the project of the task it extends.
func (o *Orchestrator) taskProject(ctx context.Context, in CreateTaskInput) (*model.Project, *model.Task, error) {
	project, err := o.projectFor(ctx, in.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	parentID := strings.TrimSpace(in.ParentID)
	if parentID == "" {
		return project, nil, nil
	}
	parent, err := o.st.GetTask(ctx, parentID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, nil, err
	}
	if err != nil || parent == nil {
		return nil, nil, fmt.Errorf("%w: parent task %s not found", ErrInvalid, parentID)
	}
	if project == nil && parent.ProjectID != "" {
		if project, err = o.projectFor(ctx, parent.ProjectID); err != nil {
			return nil, nil, err
		}
	}
	projectID := ""
	if project != nil {
		projectID = project.ID
	}
	if !sameProject(parent.ProjectID, projectID) {
		return nil, nil, fmt.Errorf("%w: parent task %s belongs to another project", ErrInvalid, parentID)
	}
	return project, parent, nil
}

// taskTemplate is the template a new task of a project names, nil for none.
func (o *Orchestrator) taskTemplate(ctx context.Context, id, projectID string) (*model.Template, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, nil
	}
	tpl, err := o.st.GetTemplate(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: template %s not found", ErrInvalid, id)
	}
	if err != nil {
		return nil, err
	}
	if !sameProject(tpl.ProjectID, projectID) {
		return nil, fmt.Errorf("%w: template %s belongs to another project", ErrInvalid, id)
	}
	return tpl, nil
}

// taskRepo resolves the machine a new task runs on and its folder there, and
// refuses a folder that is not there or that the caller may not name.
func (o *Orchestrator) taskRepo(ctx context.Context, in CreateTaskInput, project *model.Project, tpl *model.Template) (placement, string, error) {
	// Settings kept from a named agent stand where the agent did: explicit
	// request > template > kept settings > the project's working directory.
	profile := keptProfile(in.kept)
	rawRepo := strings.TrimSpace(in.RepoPath)
	if rawRepo == "" && tpl != nil {
		rawRepo = strings.TrimSpace(tpl.RepoPath)
	}
	if rawRepo == "" && profile != nil {
		rawRepo = strings.TrimSpace(profile.RepoPath)
	}
	if rawRepo == "" && project != nil {
		rawRepo = project.Path
	}
	if rawRepo == "" {
		return placement{}, "", fmt.Errorf("%w: repo_path is required", ErrInvalid)
	}
	pl, parentRepo, err := o.taskPlacement(ctx, in, project)
	if err != nil {
		return pl, "", err
	}
	allowed := func(repo string) error {
		// A child task may stay where its parent works, also after a person gave
		// the project another folder.
		if ok, err := o.isParentRepo(ctx, in, project, pl, repo); err != nil || ok {
			return err
		}
		return o.checkCallerRepoPath(ctx, in.caller, project, rawRepo, repo)
	}
	var repo string
	switch {
	case pl.runnerID != "":
		if repo, err = o.runnerRepo(ctx, pl.runnerID, rawRepo, parentRepo, project, allowed); err != nil {
			return pl, "", err
		}
	case pl.pool:
		if repo, err = poolRepo(rawRepo, parentRepo, project); err != nil {
			return pl, "", err
		}
		if err := allowed(repo); err != nil {
			return pl, "", err
		}
	default:
		repo = config.Expand(rawRepo)
		if err := allowed(repo); err != nil {
			return pl, "", err
		}
		st, err := os.Stat(repo)
		if err != nil {
			return pl, "", fmt.Errorf("%w: repo_path %s: %v", ErrInvalid, repo, err)
		}
		if !st.IsDir() {
			return pl, "", fmt.Errorf("%w: repo_path %s is not a directory", ErrInvalid, repo)
		}
	}
	return pl, repo, nil
}

// placedWorktree reports whether a task placed at pl can get a worktree of its
// own. Whether a runner's folder is a git checkout is known there: a start
// without one runs in the folder itself.
func (o *Orchestrator) placedWorktree(ctx context.Context, pl placement, repo string) bool {
	if pl.runnerID != "" || pl.pool {
		return o.conf().Git.Worktrees
	}
	return o.canWorktree(ctx, repo)
}

// placedStartTarget is resolveStartTarget for a task placed at pl.
func (o *Orchestrator) placedStartTarget(ctx context.Context, projectID string, pl placement, repo, branch, path string) (string, string, string, error) {
	if pl.pool {
		// A branch or worktree is one machine's: the task goes where it is.
		return "", "", "", fmt.Errorf("%w: a branch or worktree is one runner's; give that runner's runner_id instead of a pool", ErrInvalid)
	}
	return o.resolveStartTarget(ctx, projectID, pl.runnerID, repo, branch, path)
}

// prepareTask validates a create request and resolves every default into the
// task row, without writing anything.
func (o *Orchestrator) prepareTask(ctx context.Context, in CreateTaskInput) (*preparedTask, error) {
	if in.Choose != nil && in.choice == nil {
		// Only CreateTaskAs settles a choice.
		return nil, fmt.Errorf("%w: choose works for a single new task only", ErrInvalid)
	}
	if err := refuseProfile(in.ProfileID); err != nil {
		return nil, err
	}
	if in.question != nil {
		in = questionInput(in)
	}
	parentID := strings.TrimSpace(in.ParentID)
	subtaskKey := strings.TrimSpace(in.SubtaskKey)
	if subtaskKey != "" && parentID == "" {
		return nil, fmt.Errorf("%w: a subtask needs a parent task", ErrInvalid)
	}
	project, parent, err := o.taskProject(ctx, in)
	if err != nil {
		return nil, err
	}
	projectID := ""
	if project != nil {
		projectID = project.ID
	}
	tpl, err := o.taskTemplate(ctx, in.TemplateID, projectID)
	if err != nil {
		return nil, err
	}
	if id := strings.TrimSpace(in.ScheduleID); id != "" {
		sched, err := o.st.GetSchedule(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if sched != nil && !sameProject(sched.ProjectID, projectID) {
			return nil, fmt.Errorf("%w: schedule %s belongs to another project", ErrInvalid, id)
		}
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" && tpl != nil {
		prompt = strings.TrimSpace(tpl.Prompt)
	}
	if prompt == "" {
		return nil, fmt.Errorf("%w: prompt is required", ErrInvalid)
	}
	pl, repo, err := o.taskRepo(ctx, in, project, tpl)
	if err != nil {
		return nil, err
	}
	runnerID, profile := pl.runnerID, keptProfile(in.kept)
	kind := strings.TrimSpace(in.AgentKind)
	if kind == "" && tpl != nil {
		kind = strings.TrimSpace(tpl.AgentKind)
	}
	if kind == "" && profile != nil {
		kind = strings.TrimSpace(profile.AgentKind)
	}
	if kind == "" {
		kind = o.conf().DefaultAgentKind()
	}
	if !o.conf().AllowedAgent(kind) {
		return nil, errAgentNotEnabled(kind)
	}
	switch {
	case runnerID != "":
		if err := o.runnerHasAgent(ctx, runnerID, kind); err != nil {
			return nil, err
		}
	case pl.pool:
		// The queue places it only on a runner of its pool that has the
		// agent; until one connects that does, the task waits.
	case !o.agentInstalled(kind):
		return nil, fmt.Errorf("%w: agent kind %q is not installed (binary %q not found in PATH)", ErrInvalid, kind, o.agentBinary(kind))
	}
	var layers []agentModelLayer
	if tpl != nil {
		layers = append(layers, agentModelLayer{kind: tpl.AgentKind, model: tpl.AgentModel, effort: tpl.AgentEffort})
	}
	if profile != nil {
		layers = append(layers, agentModelLayer{kind: profile.AgentKind, model: profile.AgentModel, effort: profile.AgentEffort})
	}
	// Resolve the Claude account (if any) once. Precedence is explicit >
	// template > profile > same-kind parent; an explicit empty string pins the
	// default account.
	var accountLayers []agentAccountLayer
	if tpl != nil {
		accountLayers = append(accountLayers, agentAccountLayer{kind: tpl.AgentKind, account: tpl.AgentAccount})
	}
	if profile != nil {
		accountLayers = append(accountLayers, agentAccountLayer{kind: profile.AgentKind, account: profile.AgentAccount})
	}
	accountID := resolveAgentAccount(kind, in.AgentAccount, parent, accountLayers...)
	agentModel, agentEffort := resolveAgentModel(kind, in.AgentModel, in.AgentEffort, layers...)
	accountDefault, err := o.accountModelDefault(ctx, kind, accountID)
	if err != nil {
		return nil, err
	}
	agentModel, agentEffort = applyAccountModelDefault(accountDefault, in.AgentModel, in.AgentEffort, agentModel, agentEffort)
	agentModel, agentEffort, err = o.normalizeAgentModelFor(kind, agentModel, agentEffort)
	if err != nil {
		return nil, err
	}

	// The config directory is stored on the task so it does not depend on the
	// account list staying unchanged.
	agentAccount, agentConfigDir := "", ""
	if runsOnClaudeAccount(kind, agentModel) {
		// A Claude Code task, or an OpenCode one on a Claude Agent model.
		account, err := o.claudeAccount(ctx, accountID)
		if err != nil {
			return nil, err
		}
		if !account.Default {
			agentAccount = account.ID
		}
		agentConfigDir = account.ConfigDir
	} else if in.AgentAccount != nil && normalizeAgentAccountID(*in.AgentAccount) != "" {
		// Only an explicit account is refused. A template's or profile's pin
		// for an OpenCode task whose model this task replaced with one off
		// Claude Agent simply no longer applies.
		return nil, errAccountNeedsClaude()
	}
	if in.namesAgentPick() {
		agentModel, err = o.checkAgentPick(ctx, in.caller, projectID, agentPick{
			AgentCandidate: AgentCandidate{Kind: kind, Account: agentAccount, Model: agentModel},
			namesModel:     in.AgentModel != nil && strings.TrimSpace(*in.AgentModel) != "",
			runnerID:       runnerID, keepFamily: pl.pool, effort: agentEffort,
		})
		if err != nil {
			return nil, err
		}
	}
	permissionMode, err := o.resolveTaskPermission(ctx, in, kind, tpl, profile, parent, project)
	if err != nil {
		return nil, err
	}
	if err := o.questionRefusal(model.Task{Question: in.question, AgentKind: kind, PermissionMode: permissionMode}); err != nil {
		return nil, err
	}
	sandboxed, err := o.taskSandbox(ctx, in.caller, project, inheritedSandbox(in.caller, parent, projectID), in.Sandbox)
	if err != nil {
		return nil, err
	}
	dependsOn := strings.TrimSpace(in.DependsOn)
	if dependsOn != "" {
		if err := o.checkDependency(ctx, in.id, dependsOn, projectID); err != nil {
			return nil, err
		}
	}

	title := strings.TrimSpace(in.Title)
	if title == "" && tpl != nil {
		title = strings.TrimSpace(tpl.Name)
	}
	if title == "" {
		title = deriveTitle(prompt)
	}
	// Worktree intent: explicit input, then template, then kept settings; with none
	// of them, a new task runs in its own worktree. The flag only holds while
	// worktrees are enabled and the folder is a git checkout with a commit.
	worktree := true
	if profile != nil {
		worktree = profile.Worktree
	}
	if tpl != nil {
		worktree = tpl.Worktree
	}
	if in.Worktree != nil {
		worktree = *in.Worktree
	}
	worktree = worktree && o.placedWorktree(ctx, pl, repo)
	startBranch, startWorktree := "", ""
	if in.hasStartTarget() {
		main, branch, checkout, err := o.placedStartTarget(ctx, projectID, pl, repo, in.StartBranch, in.StartWorktree)
		if err != nil {
			return nil, err
		}
		repo, startBranch, startWorktree, worktree = main, branch, checkout, true
	}
	autostart := true
	if in.Autostart != nil {
		autostart = *in.Autostart
	}

	issueID := ""
	if ref := strings.TrimSpace(in.IssueID); ref != "" {
		if projectID == "" {
			return nil, fmt.Errorf("%w: issue_id needs a project", ErrInvalid)
		}
		iss, err := o.resolveIssue(ctx, projectID, ref)
		if err != nil {
			return nil, fmt.Errorf("%w: issue %s is not an issue of this project", ErrInvalid, ref)
		}
		if err := authorizeIssueLink(in.caller, iss); err != nil {
			return nil, err
		}
		issueID = iss.ID
	} else if parent != nil && parent.IssueID != "" && parent.ProjectID == projectID {
		issueID = parent.IssueID
	}
	refs, err := o.resolveArtifactRefs(ctx, projectID, in.ArtifactIDs)
	if err != nil {
		return nil, err
	}
	images, err := o.resolveImageRefs(ctx, projectID, in.ImageIDs)
	if err != nil {
		return nil, err
	}

	// Render the context snapshot once. task.prompt stays the user brief;
	// delivery composes context + prompt from the durable row every time.
	// The context uses the resolved project, which a follow-up inherits.
	contextIn := in
	contextIn.ProjectID = projectID
	contextIn.IssueID = issueID
	contextIn.sandbox = sandboxed
	contextIn.owner = o.creatorOwner(ctx, in.caller)
	core := resolvePlatformCore(in.PlatformCore, profile, parent, o.conf().Agents.PlatformCore)
	autocompact, err := resolveAutocompact(kind, in.AutocompactTokens, profile, parent)
	if err != nil {
		return nil, err
	}
	_, parts, rubric, err := o.resolveTaskContextParts(ctx, contextIn, repo, kind, core)
	if err != nil {
		return nil, err
	}
	contextText := parts.context
	rubricID := ""
	var rubricCriteria []string
	if rubric != nil {
		rubricID = rubric.ID
		rubricCriteria = append([]string(nil), rubric.Criteria...)
	}

	now := time.Now().UTC()
	task := model.Task{
		ID:                cmp.Or(in.id, newID("tsk_")),
		ProjectID:         projectID,
		Title:             title,
		Prompt:            prompt,
		RepoPath:          repo,
		AgentKind:         kind,
		AgentModel:        agentModel,
		AgentEffort:       agentEffort,
		AgentAccount:      agentAccount,
		AgentConfigDir:    agentConfigDir,
		Status:            model.TaskQueued,
		TemplateID:        strings.TrimSpace(in.TemplateID),
		Context:           contextText,
		PlatformCore:      parts.core,
		AutocompactTokens: autocompact,
		Choice:            in.choice,
		Question:          in.question,
		ScheduleID:        strings.TrimSpace(in.ScheduleID),
		TriggerID:         strings.TrimSpace(in.TriggerID),
		IssueID:           issueID,
		RubricID:          rubricID,
		Rubric:            rubricCriteria,
		ParentID:          parentID,
		SubtaskKey:        subtaskKey,
		CreatedByTaskID:   strings.TrimSpace(in.caller.createdBy()),
		CreatedByUserID:   createdByUser(ctx, in.caller),
		StartBranch:       startBranch,
		StartWorktree:     startWorktree,
		DependsOn:         dependsOn,
		ArtifactRefs:      artifactRefsOf(refs),
		ImageRefs:         imageRefsOf(images),
		AutoStart:         autostart,
		Worktree:          worktree,
		PermissionMode:    permissionMode,
		Sandbox:           sandboxed,
		RunnerID:          runnerID,
		RunnerPool:        pl.pool,
		RunnerLabels:      pl.labels,
		// The explicit picks, so an edit of the queued task can render the
		// context again without losing them.
		ContextInputs: &model.TaskContextInputs{
			SkillIDs:  dedupeIDs(in.SkillIDs),
			MemoryIDs: dedupeIDs(in.MemoryIDs),
			Kept:      in.kept.Clone(),
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	return &preparedTask{task: task, rubric: rubric, refs: refs, images: images, caller: in.caller}, nil
}

// announceTask runs after a prepared task row is stored: the rubric's check
// binding, the repository list, the timeline row, the notifications, the
// issue link and the queue nudge.
func (o *Orchestrator) announceTask(ctx context.Context, p *preparedTask, issueStart bool) {
	task, rubric, refs, images := p.task, p.rubric, p.refs, p.images
	rubricCriteria := task.Rubric
	repo, kind := task.RepoPath, task.AgentKind
	agentModel, agentEffort := task.AgentModel, task.AgentEffort
	subtaskKey, parentID := task.SubtaskKey, task.ParentID
	issueID, autostart := task.IssueID, task.AutoStart
	// The criteria's check binding is snapshotted with them. It only drives
	// what the review shows, so a failed write is logged, not fatal.
	if rubric != nil && len(rubric.CheckIDs) == len(rubricCriteria) && len(rubric.CheckIDs) > 0 {
		if err := o.st.SetTaskRubricCheckIDs(ctx, task.ID, rubric.CheckIDs); err != nil {
			o.log.Warn("snapshot rubric check binding", "task", task.ID, "err", err)
		}
	}
	if err := o.st.UpsertRepo(ctx, repo, filepath.Base(repo)); err != nil {
		o.log.Warn("remember repo", "path", repo, "err", err)
	}
	event := map[string]any{"agent": kind, "repo": repo}
	modelEvent(event, agentModel)
	if agentEffort != "" {
		event["effort"] = agentEffort
	}
	if task.TemplateID != "" {
		event["template"] = task.TemplateID
	}
	if len(refs) > 0 {
		event["artifacts"] = artifactIDsOf(refs)
	}
	if len(images) > 0 {
		event["images"] = imageIDsOf(images)
	}
	if task.TriggerID != "" {
		event["trigger"] = task.TriggerID
	}
	if subtaskKey != "" {
		event["delegated_by"] = parentID
		event["subtask_key"] = subtaskKey
	}
	if issueID != "" {
		event["issue"] = issueID
	}
	if task.PermissionMode != "" {
		event["permission"] = task.PermissionMode
	}
	if task.BakeOffID != "" {
		event["bake_off"] = task.BakeOffID
	}
	if task.IsQuestion() {
		event["question"] = true
	}
	o.timeline(ctx, task.ID, "", "task.created", event)
	if task.Choice != nil {
		o.timeline(ctx, task.ID, "", eventTaskChosen, choicePayload(task.Choice))
	}
	o.recordContextTrim(ctx, task.ID, task.Context)
	o.publish("task.created", task.ID, "", 0)
	if issueID != "" {
		typ := "issue.task_linked"
		if issueStart {
			typ = "issue.started"
		}
		o.issueTimeline(ctx, issueID, typ, map[string]any{"task": task.ID, "title": task.Title})
		if !issueStart {
			// Task activity never takes an issue out of triage; the human
			// filing a task under one does, as before. A start sets the
			// status itself.
			o.syncIssueStatusAs(ctx, p.caller, issueID, task.ID)
		}
		o.publishIssue(events.IssueUpdated, issueID)
	}

	if autostart {
		// Enqueue only. The scheduler admits the task when a slot is free and
		// herdr is reachable, so create never blocks on an agent launch.
		o.kickQueue()
	}
}

// GetTaskFor is GetTask for the person who opens the task: it also says which
// agent of theirs started it from which thread. owner is a thread owner, ""
// for an agent, which learns nothing of a thread.
func (o *Orchestrator) GetTaskFor(ctx context.Context, owner, id string) (*model.TaskView, error) {
	view, err := o.GetTask(ctx, id)
	if err != nil || owner == "" {
		return view, err
	}
	view.StartedBy, err = o.st.TaskStarter(ctx, owner, id)
	return view, err
}

// GetTask returns a task with its latest run and aggregates.
func (o *Orchestrator) GetTask(ctx context.Context, id string) (*model.TaskView, error) {
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, id)
	}
	if o.markUsageLimitedFromSnapshot(ctx, *task, o.extraUsage(ctx)) {
		task.UsageLimited = true
	}
	view := &model.TaskView{
		Task:    *task,
		Context: task.Context,
		Profile: o.profileSummary(ctx, task.ProfileID),
		Issue:   o.issueRef(ctx, task.IssueID),
	}
	view.Warning, view.WarningMsgs = o.taskWarnings(ctx, *task)
	if task.Status == model.TaskQueued {
		if pos, err := o.st.QueuePosition(ctx, id); err == nil {
			view.QueuePosition = pos
		} else if !errors.Is(err, store.ErrNotFound) {
			o.log.Debug("queue position", "task", id, "err", err)
		}
	}
	if kids, err := o.st.ChildTaskIDs(ctx, id); err == nil && len(kids) > 0 {
		view.Children = kids
	}
	if subs := o.subtaskSummaries(ctx, id); len(subs) > 0 {
		view.Subtasks = subs
	}
	if task.SubtaskKey != "" {
		if at, ok := o.handedBackAt(ctx, []model.Task{*task})[task.ID]; ok {
			view.HandedBackAt = &at
		}
	}
	run, err := o.st.LatestRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run != nil {
		view.Run = run
		if n, err := o.st.CountMessages(ctx, run.ID); err == nil {
			view.Stats = &model.TaskStats{Messages: n}
			if !run.LastActivityAt.IsZero() {
				t := run.LastActivityAt
				view.Stats.LastActivityAt = &t
			}
		}
	}
	view.SandboxState, view.SandboxException = o.taskSandboxState(ctx, *task, run)
	view.LimitStop = o.limitStop(ctx, *task, run)
	if usages := o.loadTaskUsages(ctx, []string{id}); usages != nil {
		view.Usage = usages[id]
	} else {
		view.Usage = taskUsageFromRun(run)
	}
	if len(task.Rubric) > 0 {
		if checks, err := o.st.ListRubricChecks(ctx, id); err == nil {
			view.RubricChecks = checks
		} else {
			o.log.Debug("task rubric checks", "task", id, "err", err)
		}
		if ids, err := o.st.TaskRubricCheckIDs(ctx, id); err == nil && len(ids) == len(task.Rubric) {
			view.RubricCheckIDs = ids
		} else if err != nil {
			o.log.Debug("task rubric check binding", "task", id, "err", err)
		}
	}
	if results, defined, err := o.taskChecks(ctx, *task); err == nil {
		view.Checks = results
		view.ChecksDefined = defined
	} else {
		o.log.Debug("task checks", "task", id, "err", err)
	}
	if task.Status == model.TaskNeedsInput {
		_, view.Dialog = o.shownPending(ctx, id, task.ProjectID)
	}
	if finish, err := o.agentFinish(ctx, *task); err == nil {
		view.AgentFinish = finish
	} else {
		o.log.Debug("task agent finish", "task", id, "err", err)
	}
	view.MergeFollow = o.shownMergeFollow(ctx, *task)
	view.Background = o.backgroundJobs(id)
	view.Spend = o.taskSpendView(ctx, *task)
	if reqs, err := o.st.ListTaskSecretRequests(ctx, id); err == nil && len(reqs) > 0 {
		view.SecretRequests = reqs
		for _, r := range reqs {
			if r.Status == model.SecretRequestPending {
				view.PendingSecretRequests++
			}
		}
	} else if err != nil {
		o.log.Debug("task secret requests", "task", id, "err", err)
	}
	o.viewQuestions(ctx, view)
	view.KeptCommits = o.mayHaveKept(ctx, id)
	return view, nil
}

// ListTasks returns compact task summaries newest-first with their latest run
// attached. The full task, including context, is GetTask.
func (o *Orchestrator) ListTasks(ctx context.Context, f store.TaskFilter) ([]model.TaskSummary, error) {
	tasks, err := o.st.ListTasks(ctx, f)
	if err != nil {
		return nil, err
	}
	extra := o.extraUsage(ctx)
	for i := range tasks {
		if o.markUsageLimitedFromSnapshot(ctx, tasks[i], extra) {
			tasks[i].UsageLimited = true
		}
	}
	positions, posErr := o.st.QueuePositions(ctx)
	if posErr != nil {
		o.log.Debug("list tasks: queue positions", "err", posErr)
	}
	// Pending consent requests are few; counting them all is one query.
	pendingSecrets, err := o.st.PendingSecretRequestCounts(ctx)
	if err != nil {
		o.log.Debug("list tasks: secret requests", "err", err)
	}
	questions := o.pendingQuestions(ctx)
	out := make([]model.TaskSummary, 0, len(tasks))
	summaries := o.profileSummaries(ctx, tasks)
	issues := o.issueRefs(ctx, tasks)
	usages := o.loadTaskUsages(ctx, taskIDsOf(tasks))
	for _, t := range tasks {
		v := model.TaskSummaryOf(t)
		v.Profile = summaries[t.ProfileID]
		v.QueuePosition = positions[t.ID]
		v.Background = o.backgroundJobs(t.ID)
		v.Issue = issues[t.IssueID]
		v.PendingSecretRequests = pendingSecrets[t.ID]
		v.PendingSandboxQuestions = len(questions[t.ID])
		v.Warning, v.WarningMsgs = o.taskWarnings(ctx, t)
		if run, err := o.st.LatestRun(ctx, t.ID); err == nil {
			v.Run = model.RunSummaryOf(run)
			v.SandboxState, _ = o.taskSandboxState(ctx, t, run)
		}
		v.Usage = taskUsageSummaryOf(usages[t.ID], v.Run)
		out = append(out, v)
	}
	o.nameSubtaskParents(ctx, out)
	o.linkListSubtasks(ctx, out)
	return out, nil
}

// CountTasks counts the tasks matching f's filters, ignoring its paging and
// ordering fields.
func (o *Orchestrator) CountTasks(ctx context.Context, f store.TaskFilter) (model.TaskCounts, error) {
	return o.st.CountTasksByStatusFilter(ctx, f)
}

// TaskTitles returns the title of each of ids that exists, scoped to
// projectID when it is non-empty.
func (o *Orchestrator) TaskTitles(ctx context.Context, projectID string, ids []string) (map[string]string, error) {
	return o.st.TaskTitles(ctx, projectID, ids)
}

// Queue returns queued tasks in admission order (issue priority, then age) with their 1-based
// positions. It is the ordered view behind GET /api/queue. Positions stay
// global because admission is global; projectID only filters which tasks are
// listed.
func (o *Orchestrator) Queue(ctx context.Context, projectID string) ([]model.TaskSummary, error) {
	tasks, err := o.st.QueuedTasksFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	// Positions are global admission positions, the same ones GetTask and
	// ListTasks report: the scheduler admits across projects, so a project's
	// queue can read #2, #5, #6.
	var positions map[string]int
	if projectID != "" {
		if positions, err = o.st.QueuePositions(ctx); err != nil {
			return nil, err
		}
	}
	out := make([]model.TaskSummary, 0, len(tasks))
	summaries := o.profileSummaries(ctx, tasks)
	issues := o.issueRefs(ctx, tasks)
	usages := o.loadTaskUsages(ctx, taskIDsOf(tasks))
	for i, t := range tasks {
		pos := i + 1
		if positions != nil && positions[t.ID] > 0 {
			pos = positions[t.ID]
		}
		v := model.TaskSummaryOf(t)
		v.Profile = summaries[t.ProfileID]
		v.QueuePosition = pos
		v.Issue = issues[t.IssueID]
		v.Warning, v.WarningMsgs = o.taskWarnings(ctx, t)
		if run, err := o.st.LatestRun(ctx, t.ID); err == nil {
			v.Run = model.RunSummaryOf(run)
			v.SandboxState, _ = o.taskSandboxState(ctx, t, run)
		}
		v.Usage = taskUsageSummaryOf(usages[t.ID], v.Run)
		out = append(out, v)
	}
	return out, nil
}

// Dashboard assembles the single overview payload for one project. An empty
// projectID aggregates every project.
func (o *Orchestrator) Dashboard(ctx context.Context, projectID string) (*model.Dashboard, error) {
	counts, err := o.st.CountTasksByStatusFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, s := range []model.TaskStatus{
		model.TaskQueued, model.TaskStarting, model.TaskRunning, model.TaskNeedsInput,
		model.TaskReview, model.TaskWaiting, model.TaskDone, model.TaskFailed, model.TaskStopped,
	} {
		if _, ok := counts[string(s)]; !ok {
			counts[string(s)] = 0
		}
	}
	total := 0
	for _, n := range counts {
		total += n
	}
	counts["total"] = total
	// "Done today" is a rolling local-day counter. counts["done"] stays
	// all-time for compatibility with older clients.
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	doneToday, err := o.st.CountDoneSinceFor(ctx, projectID, midnight)
	if err != nil {
		o.dashboardWarn(ctx, "dashboard: count done today", err)
		doneToday = 0
	}
	counts["done_today"] = doneToday

	updatesStatus := o.UpdateStatus()
	d := &model.Dashboard{
		Counts:           counts,
		NeedsInput:       []model.DashboardRun{},
		Active:           []model.DashboardRun{},
		RecentlyDone:     []model.DashboardRun{},
		Queued:           []model.TaskSummary{},
		RepoWarnings:     []model.RepoWarning{},
		Herdr:            o.Health(ctx),
		BakeOffs:         []model.OpenBakeOff{},
		GeneratedAt:      time.Now().UTC(),
		ExternalDBWrites: o.ExternalDBWrites(),
		Updates:          &updatesStatus,
	}

	// Pending consent requests are few; counting them all is one query.
	pendingSecrets, err := o.st.PendingSecretRequestCounts(ctx)
	if err != nil {
		o.dashboardWarn(ctx, "dashboard: secret requests", err)
	}
	questions := o.pendingQuestions(ctx)

	// Everything that wants a human: blocked first, then finished turns.
	needs, err := o.st.ListTasks(ctx, store.TaskFilter{
		ProjectID: projectID,
		Statuses:  []model.TaskStatus{model.TaskNeedsInput, model.TaskReview},
		ToReview:  true,
		Limit:     50,
	})
	if err != nil {
		return nil, err
	}
	needsUsages := o.loadTaskUsages(ctx, taskIDsOf(needs))
	for _, t := range needs {
		if run, _ := o.st.LatestRun(ctx, t.ID); run != nil {
			dr := o.dashboardRun(ctx, t, *run, pendingSecrets[t.ID], needsUsages[t.ID])
			askedBy(&dr, questions[t.ID])
			d.NeedsInput = append(d.NeedsInput, dr)
		}
	}

	active, err := o.st.ListTasks(ctx, store.TaskFilter{
		ProjectID: projectID,
		Statuses:  []model.TaskStatus{model.TaskStarting, model.TaskRunning, model.TaskWaiting},
		Limit:     50,
	})
	if err != nil {
		return nil, err
	}
	// A working task with a question of its sandbox waits for a person too. It
	// may be older than the tasks listed here.
	asking, err := o.askingTasks(ctx, projectID, questions, active)
	if err != nil {
		return nil, err
	}
	d.SandboxQuestions = len(asking)
	active = append(active, asking...)
	activeUsages := o.loadTaskUsages(ctx, taskIDsOf(active))
	seen := map[string]bool{}
	for _, t := range active {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		if run, _ := o.st.LatestRun(ctx, t.ID); run != nil {
			dr := o.dashboardRun(ctx, t, *run, pendingSecrets[t.ID], activeUsages[t.ID])
			if askedBy(&dr, questions[t.ID]); dr.PendingSandboxQuestions > 0 {
				d.NeedsInput = append(d.NeedsInput, dr)
			} else {
				d.Active = append(d.Active, dr)
			}
		}
	}
	sortNeedsInput(d.NeedsInput)

	done, err := o.st.ListTasks(ctx, store.TaskFilter{
		ProjectID: projectID,
		Statuses:  []model.TaskStatus{model.TaskDone},
		Limit:     5,
	})
	if err != nil {
		return nil, err
	}
	doneUsages := o.loadTaskUsages(ctx, taskIDsOf(done))
	for _, t := range done {
		if run, _ := o.st.LatestRun(ctx, t.ID); run != nil {
			d.RecentlyDone = append(d.RecentlyDone, o.dashboardRun(ctx, t, *run, pendingSecrets[t.ID], doneUsages[t.ID]))
		}
	}

	queued, err := o.Queue(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if len(queued) > 50 {
		queued = queued[:50]
	}
	for i := range queued {
		queued[i].PendingSecretRequests = pendingSecrets[queued[i].ID]
	}
	d.Queued = queued
	o.linkDashboardSubtasks(ctx, d)

	if byRepo, err := o.st.CountActiveRunsByRepo(ctx); err == nil {
		for repo, n := range byRepo {
			if n < o.conf().UI.ConcurrencyWarning {
				continue
			}
			ids := make([]string, 0, n)
			if runs, err := o.st.ActiveRuns(ctx); err == nil {
				for _, r := range runs {
					if task, err := o.st.GetTask(ctx, r.TaskID); err == nil && task != nil && task.RepoPath == repo {
						ids = append(ids, r.TaskID)
					}
				}
			}
			d.RepoWarnings = append(d.RepoWarnings, model.RepoWarning{RepoPath: repo, TaskIDs: ids})
		}
	}
	if count, err := o.st.CountLearnings(ctx, projectID, model.LearningStatusProposed); err == nil {
		d.ProposedLearnings = count
	} else {
		o.dashboardWarn(ctx, "dashboard: count learnings", err)
	}
	if open, _, err := o.openBakeOffs(ctx, projectID, maxDashboardBakeOffs); err == nil {
		d.BakeOffs = open
	} else {
		o.dashboardWarn(ctx, "dashboard: open bake-offs", err)
	}
	return d, nil
}

// dashboardWarn logs a part of the dashboard that could not be read. A read
// whose request the client abandoned is not a failure: every query after the
// abort ends in context.Canceled, and the UI aborts superseded reads.
func (o *Orchestrator) dashboardWarn(ctx context.Context, msg string, err error) {
	if ctx.Err() != nil {
		return
	}
	o.log.Warn(msg, "err", err)
}

func (o *Orchestrator) dashboardRun(ctx context.Context, t model.Task, run model.Run, pendingSecrets int, usage *model.TaskUsage) model.DashboardRun {
	cost := 0.0
	if usage != nil {
		cost = usage.CostUSD
	} else if run.Usage != nil {
		cost = run.Usage.CostUSD
	}
	dr := model.DashboardRun{
		TaskID:                t.ID,
		RunID:                 run.ID,
		Title:                 t.Title,
		RepoPath:              t.RepoPath,
		AgentKind:             t.AgentKind,
		PermissionMode:        run.PermissionMode,
		Status:                t.Status,
		StartedAt:             run.StartedAt,
		LastActivityAt:        run.LastActivityAt,
		CostUSD:               cost,
		DurationSeconds:       runDurationSeconds(run),
		Background:            o.backgroundJobs(t.ID),
		PendingSecretRequests: pendingSecrets,
		Question:              t.IsQuestion(),
	}
	dr.SandboxState, _ = o.taskSandboxState(ctx, t, &run)
	dr.Warning, dr.WarningMsgs = o.liveWarnings(t.ID)
	if dr.PermissionMode == "" {
		dr.PermissionMode = permissionModeOf(t)
	}
	if t.SubtaskKey != "" {
		dr.ParentID, dr.SubtaskKey = t.ParentID, t.SubtaskKey
	}
	if msg, err := o.st.LastMessage(ctx, run.ID); err == nil && msg != nil {
		dr.LastMessageKind = string(msg.Kind)
		limit := 160
		if msg.Kind == model.KindTerminal {
			// A terminal capture is mostly chrome around a short reply. Send
			// enough of it for the client to strip and read, plus the brief so
			// the pane's echoed input can be recognised.
			limit = 1200
			dr.Prompt = truncate(t.Prompt, 2000)
		}
		dr.LastMessage = truncate(strings.TrimSpace(msg.Content), limit)
		dr.LastMessageMsg = msg.ContentMsg
	}
	if tool, err := o.st.LastToolUse(ctx, run.ID); err == nil {
		dr.CurrentTool = tool
	}
	if t.Status == model.TaskNeedsInput {
		dr.PendingPrompt, dr.Dialog = o.shownPending(ctx, t.ID, t.ProjectID)
	}
	return dr
}

// taskSandboxState is where a task works: what its latest run started with, or
// for one that waits to start what its project does now, with the exception
// that leaves it outside the sandbox.
func (o *Orchestrator) taskSandboxState(ctx context.Context, t model.Task, run *model.Run) (string, *model.SandboxException) {
	waits := run == nil || t.Status == model.TaskQueued
	if !waits && (run.Sandbox != nil || run.SandboxException != nil || t.Status != model.TaskStarting) {
		return run.SandboxState(), run.SandboxException
	}
	if t.ProjectID == "" {
		return model.SandboxStateOff, nil
	}
	p, err := o.st.GetProject(ctx, t.ProjectID)
	if err != nil {
		return model.SandboxStateOff, nil
	}
	return p.SandboxState(), p.SandboxException
}

// runDurationSeconds derives a monotonic-enough elapsed time for dashboard
// cards: ended time when present, else last activity, else now. A clock skew or
// missing start clamps to zero instead of rendering a negative duration.
func runDurationSeconds(run model.Run) int64 {
	if run.StartedAt.IsZero() {
		return 0
	}
	end := time.Now().UTC()
	switch {
	case run.EndedAt != nil && !run.EndedAt.IsZero():
		end = *run.EndedAt
	case !run.LastActivityAt.IsZero():
		end = run.LastActivityAt
	}
	seconds := int64(end.Sub(run.StartedAt).Seconds())
	if seconds < 0 {
		return 0
	}
	return seconds
}

func sortNeedsInput(runs []model.DashboardRun) {
	// blocked before review, then oldest activity first: the thing that has
	// been waiting longest is the thing to look at.
	blocked := func(r model.DashboardRun) bool {
		return r.Status == model.TaskNeedsInput || r.PendingSandboxQuestions > 0
	}
	for i := 1; i < len(runs); i++ {
		for j := i; j > 0; j-- {
			a, b := runs[j-1], runs[j]
			swap := false
			if blocked(a) != blocked(b) {
				swap = blocked(b)
			} else if a.LastActivityAt.After(b.LastActivityAt) {
				swap = true
			}
			if !swap {
				break
			}
			runs[j-1], runs[j] = runs[j], runs[j-1]
		}
	}
}

// Advisories a task view carries (TaskView.Warning).
var (
	msgWarnStatusUnknown = i18n.Define("server.task.warning.statusUnknown",
		"agent status unknown; check the terminal",
		"Advisory on a task whose agent's state the runtime cannot read. Lowercase: several advisories are joined with a semicolon.")
	msgWarnRunnerOffline = i18n.Define("server.task.warning.runnerOffline",
		"runner {runner} is not connected; its agent goes on there and is picked up when it connects again",
		"Advisory on a task that runs on a remote runner which is not connected. {runner} is the runner's name. Lowercase: several advisories are joined with a semicolon.")
	msgWarnRunnerOfflineQueued = i18n.Define("server.task.warning.runnerOfflineQueued",
		"runner {runner} is not connected; the task starts when it connects",
		"Advisory on a queued task whose remote runner is not connected. {runner} is the runner's name. Lowercase: several advisories are joined with a semicolon.")
	msgWarnPoolOffline = i18n.Define("server.task.warning.poolOffline",
		"no runner is connected; the task starts on the first one with a free slot",
		"Advisory on a queued task that may run on any remote runner, while none is connected. Lowercase: several advisories are joined with a semicolon.")
	msgWarnPoolOfflineLabels = i18n.Define("server.task.warning.poolOfflineLabels",
		"no runner labelled {labels} is connected; the task starts on the first one with a free slot",
		"Advisory on a queued task that runs on any remote runner with these labels, while none is connected. {labels} lists labels such as “gpu, macos”. Lowercase: several advisories are joined with a semicolon.")
	msgWarnPoolNoFit = i18n.Define("server.task.warning.poolNoFit",
		"no connected runner has {agent} and the folder {path}",
		"Advisory on a queued task that may run on any remote runner: none of the connected ones has the agent CLI or the folder. {agent} is an agent CLI such as claude; {path} is a folder. Lowercase: several advisories are joined with a semicolon.")
	msgWarnPoolNoFitLabels = i18n.Define("server.task.warning.poolNoFitLabels",
		"no connected runner labelled {labels} has {agent} and the folder {path}",
		"Advisory on a queued task that runs on any remote runner with these labels: none of the connected ones has the agent CLI or the folder. {labels} lists labels such as “gpu, macos”; {agent} is an agent CLI such as claude; {path} is a folder. Lowercase: several advisories are joined with a semicolon.")
	msgWarnPoolNoSandbox = i18n.Define("server.task.warning.poolNoSandbox",
		"no connected runner that could take the task can start this project's sandbox (Settings › Remote runners says why)",
		"Advisory on a queued task that may run on any remote runner, in a project whose tasks run in the sandbox. “Settings › Remote runners” is a place in the panel. Lowercase: several advisories are joined with a semicolon.")
	msgWarnDependencyWaiting = i18n.Define("server.task.warning.dependencyWaiting",
		"waiting for dependency {task}",
		"Advisory on a queued task. {task} is the id of the task it waits for. Lowercase: several advisories are joined with a semicolon.")
	msgWarnDependencyFailed = i18n.Define("server.task.warning.dependencyFailed",
		"dependency {task} failed",
		"Advisory on a queued task. {task} is the id of the task it waits for.")
	msgWarnDependencyStopped = i18n.Define("server.task.warning.dependencyStopped",
		"dependency {task} was stopped",
		"Advisory on a queued task. {task} is the id of the task it waits for.")
)

// taskWarnings combines the advisories surfaced on TaskView: a degraded live
// agent status and an unresolved dependency, joined with "; ", and each as
// the panel's catalogue words it. Warnings never change task state.
func (o *Orchestrator) taskWarnings(ctx context.Context, t model.Task) (string, []*i18n.Msg) {
	var w warnings
	if m, ok := o.taskWarningMsg(t.ID); ok {
		w.add(m, nil)
	}
	if t.RunnerID != "" && !t.Status.Terminal() && t.Status != model.TaskReview && o.runnerConn(t.RunnerID) == nil {
		args := i18n.Args{"runner": o.runnerName(ctx, t.RunnerID)}
		if t.Status == model.TaskQueued {
			w.add(msgWarnRunnerOfflineQueued, args)
		} else {
			w.add(msgWarnRunnerOffline, args)
		}
	}
	if t.Status == model.TaskQueued && unplaced(t) {
		if m, args, ok := o.poolWarning(ctx, t); ok {
			w.add(m, args)
		}
	}
	if t.Status == model.TaskQueued && t.DependsOn != "" {
		dep, found, err := o.st.DependencyStatus(ctx, t.DependsOn)
		if err != nil {
			o.log.Debug("dependency status", "task", t.ID, "depends_on", t.DependsOn, "err", err)
		} else {
			args := i18n.Args{"task": t.DependsOn}
			switch {
			case !found:
				w.add(msgWarnDependencyWaiting, args)
			case dep == model.TaskFailed:
				w.add(msgWarnDependencyFailed, args)
			case dep == model.TaskStopped:
				w.add(msgWarnDependencyStopped, args)
			case dep != model.TaskDone:
				w.add(msgWarnDependencyWaiting, args)
			}
		}
	}
	return w.result()
}

// warnings collects advisories in order.
type warnings struct {
	texts []string
	msgs  []*i18n.Msg
}

func (w *warnings) add(m i18n.Message, args i18n.Args) {
	w.texts = append(w.texts, m.Text(args))
	w.msgs = append(w.msgs, m.Msg(args))
}

func (w warnings) result() (string, []*i18n.Msg) {
	return strings.Join(w.texts, "; "), w.msgs
}

// profileSummary loads the compact profile shape for a task view. A missing or
// deleted profile is tolerated: the task keeps its history and simply loses the
// chip.
func (o *Orchestrator) profileSummary(ctx context.Context, profileID string) *model.ProfileSummary {
	if strings.TrimSpace(profileID) == "" {
		return nil
	}
	profile, err := o.st.GetProfile(ctx, profileID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			o.log.Debug("task profile summary", "profile", profileID, "err", err)
		}
		return nil
	}
	return profileSummaryOf(*profile)
}

// profileSummaries loads each referenced profile once for a task list.
func (o *Orchestrator) profileSummaries(ctx context.Context, tasks []model.Task) map[string]*model.ProfileSummary {
	cache := make(map[string]*model.ProfileSummary)
	for _, task := range tasks {
		id := strings.TrimSpace(task.ProfileID)
		if id == "" {
			continue
		}
		if _, ok := cache[id]; ok {
			continue
		}
		cache[id] = o.profileSummary(ctx, id)
	}
	return cache
}

// deriveTitle builds a title from the first non-empty prompt line.
func deriveTitle(prompt string) string {
	for _, raw := range strings.Split(prompt, "\n") {
		line := strings.TrimSpace(raw)
		line = strings.TrimSpace(strings.TrimPrefix(line, "#"))
		if line != "" {
			return truncate(line, 72)
		}
	}
	return "Untitled task"
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n])) + "…"
}
