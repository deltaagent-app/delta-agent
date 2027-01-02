package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Timeline event types for edits, deletes and reorders.
const (
	eventTaskEdited     = "task.edited"
	eventTaskRenamed    = "task.renamed"
	eventTaskDeleted    = "task.deleted"
	eventQueueReordered = "queue.reordered"
	eventIssueTaskGone  = "issue.task_deleted"
	// maxQueueOrderIDs bounds one reorder request.
	maxQueueOrderIDs = 500
	// maxDependencyWalk bounds the cycle check over depends_on links.
	maxDependencyWalk = 256
)

// TaskInUseError refuses a delete that would strand other work: a queued task
// that depends on it, or a subtask or follow-up that is not finished. It
// unwraps to ErrConflict; the API answers 409 task_in_use.
type TaskInUseError struct {
	Message string
	TaskIDs []string
}

func (e *TaskInUseError) Error() string { return e.Message }
func (e *TaskInUseError) Unwrap() error { return ErrConflict }

// WorktreeExistsError refuses to delete a task whose worktree is still, or may
// still be, on disk: it may hold work that was never merged, and nothing would be
// left to clean it up from. Err records an inspection failure when the path could
// not be proven absent. It unwraps to ErrConflict; the API answers 409
// worktree_exists.
type WorktreeExistsError struct {
	TaskID string
	Path   string
	Branch string
	Err    error
}

func (e *WorktreeExistsError) Error() string {
	branch := ""
	if e.Branch != "" {
		branch = " (branch " + e.Branch + ")"
	}
	state := "still has its worktree"
	if e.Err != nil {
		state = "may still have its worktree"
	}
	msg := fmt.Sprintf("task %s %s at %s%s, which may hold unmerged work. ",
		e.TaskID, state, e.Path, branch)
	if e.Err != nil {
		msg += fmt.Sprintf("The path could not be inspected: %v. Restore access to the path. ", e.Err)
	}
	return msg + fmt.Sprintf("Merge the branch first if you want to keep the work, then remove the worktree with "+
		"Clean up on the task page (POST /api/tasks/%s/cleanup; the branch is kept), and delete the task again",
		e.TaskID)
}
func (e *WorktreeExistsError) Unwrap() error { return ErrConflict }

// EditTaskInput is the PATCH /api/tasks/{id} payload. Absent fields keep
// their value. A queued task accepts every field; a task in any other status
// accepts only title.
type EditTaskInput struct {
	Title  *string `json:"title"`
	Prompt *string `json:"prompt"`
	// ProfileID "" takes an archived named agent's settings off the task, and
	// the agent the task has changes nothing. Any other is refused.
	ProfileID *string `json:"profile_id"`
	// AgentKind "" picks the kept settings' kind, else the configured default.
	AgentKind *string `json:"agent_kind"`
	// AgentModel and AgentEffort: absent keeps the current choice while the
	// kind is unchanged, and otherwise inherits the original template's or
	// kept settings' choice for the new kind, then the agent account's default; ""
	// is the CLI's own default.
	AgentModel  *string `json:"agent_model"`
	AgentEffort *string `json:"agent_effort"`
	// AgentAccount names a Claude account; "" or "default" is the default
	// account. On a kind change, or a model change that moves an OpenCode
	// task onto or off Claude Agent, absent AgentAccount resolves as at
	// creation: the same-kind template, kept settings, then parent.
	AgentAccount *string `json:"agent_account"`
	// PermissionMode changes the task's permission mode; absent or "" keeps
	// it. An agent caller cannot raise it above its own task's mode.
	PermissionMode *string `json:"permission_mode"`
	// Sandbox changes the task's own hosts and limits, as at creation.
	Sandbox *SandboxInput `json:"sandbox"`
	// DependsOn "" removes the dependency.
	DependsOn *string `json:"depends_on"`
	// Autostart is the POST /api/tasks spelling; AutoStart the task field's.
	Autostart *bool `json:"autostart"`
	AutoStart *bool `json:"auto_start"`
	Worktree  *bool `json:"worktree"`
	// SkillIDs and MemoryIDs replace the explicit picks; RubricID "" means
	// the kept settings' default rubric, if any.
	SkillIDs  *[]string `json:"skill_ids"`
	MemoryIDs *[]string `json:"memory_ids"`
	RubricID  *string   `json:"rubric_id"`
	// caller is who edits; set by EditTaskAs, never decoded.
	caller Caller
	// modeWas is the permission mode the task has to have still, for a change
	// that was shown to somebody with it. nil takes any.
	modeWas *string
}

// onlyTitle reports whether the input sets nothing but the title.
func (in EditTaskInput) onlyTitle() bool {
	return in.Prompt == nil && in.ProfileID == nil && in.AgentKind == nil &&
		in.AgentModel == nil && in.AgentEffort == nil && in.AgentAccount == nil &&
		in.PermissionMode == nil && in.Sandbox == nil && in.DependsOn == nil && in.Autostart == nil &&
		in.AutoStart == nil && in.Worktree == nil && in.SkillIDs == nil &&
		in.MemoryIDs == nil && in.RubricID == nil
}

// EditTask changes a task. A queued task that the scheduler has not admitted
// and that is not starting can change its brief, title, agent, model,
// account, dependency, autostart and worktree, validated as at
// creation; its context snapshot is rendered again when the skills, memories
// or rubric change, or the settings of its named agent are taken off, because
// it has not been delivered yet. Any other status allows a rename only. Every
// change is a timeline row and a
// task.updated notification.
func (o *Orchestrator) EditTask(ctx context.Context, id string, in EditTaskInput) (*model.TaskView, error) {
	return o.EditTaskAs(ctx, Human, id, in)
}

// EditTaskAs is EditTask on behalf of c. An agent cannot give the task a
// permission mode above its own task's, nor one that its task did not create a
// higher one than it has: that is the person's (change_task_permission).
func (o *Orchestrator) EditTaskAs(ctx context.Context, c Caller, id string, in EditTaskInput) (*model.TaskView, error) {
	in.caller = c
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, id)
	}
	var title *string
	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			return nil, fmt.Errorf("%w: title cannot be empty", ErrInvalid)
		}
		title = &t
	}
	if task.BakeOffID != "" {
		// Contenders share one brief, or the comparison is not fair, and
		// never share a checkout.
		if in.Prompt != nil && strings.TrimSpace(*in.Prompt) != task.Prompt {
			return nil, conflict("task %s is a contender of bake-off %s, and contenders share one brief; delete the queued contenders and start a new bake-off to change it", id, task.BakeOffID)
		}
		if in.Worktree != nil && !*in.Worktree {
			return nil, fmt.Errorf("%w: a bake-off contender always runs in its own worktree", ErrInvalid)
		}
	}
	if task.IsQuestion() {
		if err := o.questionEditRefusal(*task, in); err != nil {
			return nil, err
		}
	}
	if task.Status != model.TaskQueued {
		if !in.onlyTitle() {
			return nil, conflict("task %s is %s; once a task has left the queue only its title can change", id, task.Status)
		}
		return o.renameTask(ctx, *task, title)
	}
	// Rewriting a queued task that runs with more autonomy than the agent's
	// own would hand the agent that autonomy; a rename changes nothing it runs.
	if !in.onlyTitle() {
		if err := o.authorizePermissionEdit(ctx, c, "task", task.PermissionMode); err != nil {
			return nil, err
		}
		if err := o.authorizeSandboxReach(ctx, c, *task, nil); err != nil {
			return nil, err
		}
	}
	edit, changed, prevContext, err := o.planQueuedEdit(ctx, *task, in, title)
	if err != nil {
		return nil, err
	}
	if len(changed) == 0 {
		return o.GetTask(ctx, id)
	}

	// The write happens under o.mu, the lock the scheduler admits under and a
	// start registers under, so an edit never lands on a task that has been
	// admitted or is starting, and a start that registers afterwards reads the
	// edited row. holdMu keeps a queue-hold transition from interleaving.
	o.usage.holdMu.Lock()
	o.mu.Lock()
	if err := o.queuedTaskBusyLocked(id, "edit"); err != nil {
		o.mu.Unlock()
		o.usage.holdMu.Unlock()
		return nil, err
	}
	applied, prevHold, err := o.st.EditQueuedTask(ctx, id, edit)
	if err == nil && applied {
		o.bumpQueueEpochLocked()
	}
	o.mu.Unlock()
	o.usage.holdMu.Unlock()
	if err != nil {
		return nil, err
	}
	if !applied {
		return nil, conflict("task %s left the queue before the edit landed; only its title can change now", id)
	}
	if edit.ClearHold && task.UsageLimited {
		o.timeline(ctx, id, "", eventTaskUsageLimited, map[string]any{"limited": false, "source": "edited"})
	}

	if edit.Prompt != nil && !c.Agent {
		o.takeOverQuestion(ctx, *task)
	}

	payload := map[string]any{"fields": changed}
	if edit.Context != nil {
		payload["context_rendered"] = true
		if prevContext != *edit.Context {
			payload["context_changed"] = true
		}
	}
	o.timeline(ctx, id, "", eventTaskEdited, payload)
	if edit.Context != nil && prevContext != *edit.Context {
		o.recordContextTrim(ctx, id, *edit.Context)
	}
	if prevHold != nil {
		o.timeline(ctx, id, "", eventQueueReleased,
			holdPayload(prevHold, map[string]any{"reason": "edited"}))
	}
	o.publish(events.TaskUpdated, id, "", 0)
	o.kickQueue()
	return o.GetTask(ctx, id)
}

// queuedTaskBusyLocked refuses to change a queued task the scheduler has
// admitted or that is starting or running. Callers hold o.mu.
func (o *Orchestrator) queuedTaskBusyLocked(id, action string) error {
	if o.closed {
		return conflict("orchestrator is shutting down")
	}
	if _, ok := o.admitted[id]; ok {
		return conflict("task %s was just admitted by the queue and is starting; it can no longer %s", id, action)
	}
	if _, ok := o.starting[id]; ok {
		return conflict("task %s is starting; stop it first", id)
	}
	if _, ok := o.active[id]; ok {
		return conflict("task %s is running; stop it first", id)
	}
	if _, ok := o.switching[id]; ok {
		return conflict("task %s is being switched to another subscription; try again in a moment", id)
	}
	if o.scratchpadCleaning[id] {
		return conflict("task %s is being finalized; try again in a moment", id)
	}
	return nil
}

// renameTask changes the title of a task in any status.
func (o *Orchestrator) renameTask(ctx context.Context, task model.Task, title *string) (*model.TaskView, error) {
	if title == nil || *title == task.Title {
		return o.GetTask(ctx, task.ID)
	}
	if err := o.st.RenameTask(ctx, task.ID, *title); err != nil {
		return nil, err
	}
	o.timeline(ctx, task.ID, "", eventTaskRenamed, map[string]any{"from": task.Title, "to": *title})
	o.publish(events.TaskUpdated, task.ID, "", 0)
	return o.GetTask(ctx, task.ID)
}

// planQueuedEdit validates an edit of a queued task the way CreateTask
// validates a new one and returns the narrow store update, the names of the
// fields that change and the context the task had before. It reads the
// library but writes nothing.
func (o *Orchestrator) planQueuedEdit(ctx context.Context, task model.Task, in EditTaskInput, title *string) (store.TaskEdit, []string, string, error) {
	var edit store.TaskEdit
	var changed []string
	mark := func(field string) { changed = append(changed, field) }

	if title != nil && *title != task.Title {
		edit.Title = title
		mark("title")
	}
	if in.Prompt != nil {
		prompt := strings.TrimSpace(*in.Prompt)
		if prompt == "" {
			return edit, nil, "", fmt.Errorf("%w: prompt is required", ErrInvalid)
		}
		if prompt != task.Prompt {
			edit.Prompt = &prompt
			mark("prompt")
		}
	}

	// The settings of an archived named agent the task was started with. It
	// keeps them through every other edit; profile_id "" takes them off, and
	// naming an agent the task does not have is refused.
	agentRemoved := false
	if in.ProfileID != nil {
		profileID := strings.TrimSpace(*in.ProfileID)
		if profileID != task.ProfileID || profileID == "" && contextInputsOf(task).Kept != nil {
			if err := refuseProfile(profileID); err != nil {
				return edit, nil, "", err
			}
			agentRemoved = true
			edit.ProfileID = &profileID
			mark("profile_id")
		}
	}
	var kept *model.KeptSettings
	if !agentRemoved {
		k, err := o.taskKept(ctx, task)
		if err != nil {
			return edit, nil, "", err
		}
		kept = k
	}
	profile := keptProfile(kept)

	// Agent kind, as at creation: explicit, then the kept settings, then the
	// configured default.
	kind := task.AgentKind
	if in.AgentKind != nil {
		kind = strings.TrimSpace(*in.AgentKind)
		if kind == "" && profile != nil {
			kind = strings.TrimSpace(profile.AgentKind)
		}
		if kind == "" {
			kind = o.conf().DefaultAgentKind()
		}
	}
	kindChanged := kind != task.AgentKind
	var tpl *model.Template
	if kindChanged {
		if !o.conf().AllowedAgent(kind) {
			return edit, nil, "", errAgentNotEnabled(kind)
		}
		if !o.agentInstalled(kind) {
			return edit, nil, "", fmt.Errorf("%w: agent kind %q is not installed (binary %q not found in PATH)", ErrInvalid, kind, o.agentBinary(kind))
		}
		// The template link is provenance, not a foreign key: deleting a
		// template must not make unrelated edits fail. A kind switch simply
		// defers to the kept settings and the parent when that template is gone.
		if task.TemplateID != "" {
			found, err := o.st.GetTemplate(ctx, task.TemplateID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return edit, nil, "", err
			}
			if found != nil && sameProject(found.ProjectID, task.ProjectID) {
				tpl = found
			}
		}
		edit.AgentKind = &kind
		mark("agent_kind")
	}

	// The sources a kind or model change resolves the Claude account from, the
	// same as prepareTask's: the original template, then the kept settings, then a
	// same-kind parent.
	inheritedAccount := func() (string, error) {
		var layers []agentAccountLayer
		if tpl != nil {
			layers = append(layers, agentAccountLayer{kind: tpl.AgentKind, account: tpl.AgentAccount})
		}
		if profile != nil {
			layers = append(layers, agentAccountLayer{kind: profile.AgentKind, account: profile.AgentAccount})
		}
		var parent *model.Task
		if in.AgentAccount == nil && task.ParentID != "" {
			p, err := o.st.GetTask(ctx, task.ParentID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return "", err
			}
			parent = p
		}
		return resolveAgentAccount(kind, in.AgentAccount, parent, layers...), nil
	}

	// Model and effort: the task's own choice while the kind is unchanged,
	// otherwise the original template's, then the kept settings', then the
	// account's default for the new kind.
	if kindChanged || in.AgentModel != nil || in.AgentEffort != nil {
		layers := []agentModelLayer{{kind: task.AgentKind, model: task.AgentModel, effort: task.AgentEffort}}
		if tpl != nil {
			layers = append(layers, agentModelLayer{kind: tpl.AgentKind, model: tpl.AgentModel, effort: tpl.AgentEffort})
		}
		if profile != nil {
			layers = append(layers, agentModelLayer{kind: profile.AgentKind, model: profile.AgentModel, effort: profile.AgentEffort})
		}
		mdl, effort := resolveAgentModel(kind, in.AgentModel, in.AgentEffort, layers...)
		if kindChanged {
			accountID, err := inheritedAccount()
			if err != nil {
				return edit, nil, "", err
			}
			def, err := o.accountModelDefault(ctx, kind, accountID)
			if err != nil {
				return edit, nil, "", err
			}
			mdl, effort = applyAccountModelDefault(def, in.AgentModel, in.AgentEffort, mdl, effort)
		}
		mdl, effort, err := o.normalizeAgentModelFor(kind, mdl, effort)
		if err != nil {
			return edit, nil, "", err
		}
		if mdl != task.AgentModel || effort != task.AgentEffort || kindChanged {
			edit.AgentModel, edit.AgentEffort = &mdl, &effort
		}
		if mdl != task.AgentModel {
			mark("agent_model")
		}
		if effort != task.AgentEffort {
			mark("agent_effort")
		}
	}

	// A kind change, or a model change that moves an OpenCode task onto or
	// off Claude Agent, resolves the Claude account afresh.
	newModel := task.AgentModel
	if edit.AgentModel != nil {
		newModel = *edit.AgentModel
	}
	onClaude := runsOnClaudeAccount(kind, newModel)
	accountMoved := kindChanged || onClaude != runsOnClaudeAccount(task.AgentKind, task.AgentModel)

	// Claude account. Only an explicit, kind- or model-driven change is
	// written. A kind or model change inherits like creation; an explicit
	// value wins.
	if in.AgentAccount != nil || accountMoved {
		accountID, err := inheritedAccount()
		if err != nil {
			return edit, nil, "", err
		}
		account, configDir := "", ""
		if onClaude {
			acct, err := o.claudeAccount(ctx, accountID)
			if err != nil {
				return edit, nil, "", err
			}
			if !acct.Default {
				account = acct.ID
			}
			configDir = acct.ConfigDir
		} else if in.AgentAccount != nil && normalizeAgentAccountID(*in.AgentAccount) != "" {
			return edit, nil, "", errAccountNeedsClaude()
		}
		if account != task.AgentAccount || configDir != task.AgentConfigDir {
			edit.AgentAccount, edit.AgentConfigDir = &account, &configDir
			if account != task.AgentAccount {
				mark("agent_account")
			}
		}
	}
	if in.caller.Agent && (edit.AgentKind != nil || edit.AgentModel != nil || edit.AgentAccount != nil) {
		// What the agent names is held to the person's blocks, as at creation.
		pick := agentPick{AgentCandidate: AgentCandidate{Kind: kind, Account: task.AgentAccount, Model: newModel},
			namesModel: in.AgentModel != nil && strings.TrimSpace(*in.AgentModel) != "",
			runnerID:   task.RunnerID, keepFamily: task.RunnerPool, effort: task.AgentEffort}
		if edit.AgentEffort != nil {
			pick.effort = *edit.AgentEffort
		}
		if edit.AgentAccount != nil {
			pick.Account = *edit.AgentAccount
		}
		picked, err := o.checkAgentPick(ctx, in.caller, task.ProjectID, pick)
		if err != nil {
			return edit, nil, "", err
		}
		if picked != newModel {
			edit.AgentModel = &picked
		}
	}
	// A hold names the account it was taken for; a new account is assessed
	// afresh on the next pass. A usage-limit marker is cleared too, since the
	// edit moves the task to another agent or account.
	if accountMoved || (edit.AgentAccount != nil && *edit.AgentAccount != task.AgentAccount) {
		edit.ClearHold = task.QueueHold != nil || task.UsageLimited
	}

	// Permission mode: an explicit change, validated as at creation. A move
	// to a custom agent drops to the CLI's own settings, the only mode it has
	// outside the sandbox.
	if in.PermissionMode != nil || kindChanged {
		mode, explicit := permissionModeOf(task), false
		if in.PermissionMode != nil {
			m, err := normalizePermissionMode(*in.PermissionMode, true)
			if err != nil {
				return edit, nil, "", err
			}
			if m != "" {
				mode, explicit = m, true
			}
		}
		if err := o.checkPermissionForKind(ctx, task.ProjectID, kind, mode); errors.Is(err, ErrInvalid) && !explicit {
			mode = model.PermissionCLI
		} else if err != nil {
			return edit, nil, "", err
		}
		mode, err := o.limitAgentPermission(ctx, in.caller, mode, explicit)
		if err != nil {
			return edit, nil, "", err
		}
		if c := in.caller; c.Agent && !c.thread && (c.TaskID == "" || task.CreatedByTaskID != c.TaskID) && !o.modeWithinProject(ctx, task.ProjectID, mode, permissionModeOf(task)) {
			return edit, nil, "", humanGate("an agent can give more permission only to a task its own task created; another waiting task goes from %s to %s only by the human's decision",
				o.projectModeLabel(ctx, task.ProjectID, permissionModeOf(task)), o.projectModeLabel(ctx, task.ProjectID, mode))
		}
		if mode != task.PermissionMode {
			edit.PermissionMode, edit.PermissionWas = &mode, in.modeWas
			mark("permission_mode")
		}
	}

	if in.Sandbox != nil {
		project, err := o.projectFor(ctx, task.ProjectID)
		if err != nil {
			return edit, nil, "", err
		}
		next, err := o.taskSandbox(ctx, in.caller, project, task.Sandbox, in.Sandbox)
		if err != nil {
			return edit, nil, "", err
		}
		if !reflect.DeepEqual(next.Clone(), task.Sandbox.Clone()) {
			edit.Sandbox = next.Clone()
			mark("sandbox")
		}
	}

	if in.DependsOn != nil {
		dep := strings.TrimSpace(*in.DependsOn)
		if dep != task.DependsOn {
			if dep != "" {
				if err := o.checkDependency(ctx, task.ID, dep, task.ProjectID); err != nil {
					return edit, nil, "", err
				}
			}
			edit.DependsOn = &dep
			mark("depends_on")
		}
	}

	if in.Autostart != nil && in.AutoStart != nil && *in.Autostart != *in.AutoStart {
		return edit, nil, "", fmt.Errorf("%w: autostart and auto_start disagree", ErrInvalid)
	}
	if auto := in.Autostart; auto != nil || in.AutoStart != nil {
		if auto == nil {
			auto = in.AutoStart
		}
		if *auto != task.AutoStart {
			edit.AutoStart = auto
			mark("autostart")
		}
	}
	if in.Worktree != nil {
		wt := *in.Worktree && o.canWorktree(ctx, task.RepoPath)
		if onRunner(task) {
			// Whether its folder is a git checkout is known on the
			// runner, as when the task was created.
			wt = *in.Worktree && o.worktreesEnabled()
		}
		if wt != task.Worktree {
			edit.Worktree = &wt
			mark("worktree")
		}
	}

	// The context snapshot has not been delivered, so it is rendered again
	// when what it is rendered from changes. The kind is among those inputs:
	// the subtask protocol names the kind subtasks run on.
	if agentRemoved || kindChanged || edit.Sandbox != nil || in.SkillIDs != nil || in.MemoryIDs != nil || in.RubricID != nil {
		inputs := model.TaskContextInputs{SkillIDs: []string{}, MemoryIDs: []string{}}
		if task.ContextInputs != nil {
			inputs = *task.ContextInputs
		}
		if in.SkillIDs != nil {
			inputs.SkillIDs = dedupeIDs(*in.SkillIDs)
		}
		if in.MemoryIDs != nil {
			inputs.MemoryIDs = dedupeIDs(*in.MemoryIDs)
		}
		if agentRemoved {
			inputs.Kept = nil
		}
		rubric, rubricChanged, err := o.editedRubric(ctx, task, in.RubricID, agentRemoved, profile)
		if err != nil {
			return edit, nil, "", err
		}
		contextIn := CreateTaskInput{
			ProjectID:   task.ProjectID,
			SkillIDs:    inputs.SkillIDs,
			MemoryIDs:   inputs.MemoryIDs,
			ParentID:    task.ParentID,
			SubtaskKey:  task.SubtaskKey,
			IssueID:     task.IssueID,
			kept:        kept,
			noSubIssues: task.BakeOffID != "",
			// Who started the task decides its unattended section.
			ScheduleID: task.ScheduleID,
			TriggerID:  task.TriggerID,
			question:   task.Question,
			sandbox:    task.Sandbox,
		}
		if edit.Sandbox != nil {
			contextIn.sandbox = edit.Sandbox
		}
		if task.CreatedByTaskID != "" {
			contextIn.caller = AgentCaller(task.CreatedByTaskID)
		}
		contextIn.owner = o.taskOwner(ctx, task)
		// A task rendered with the Delta Agent core is rendered with it again.
		parts, err := o.composeTaskContextParts(ctx, contextIn, profile, task.RepoPath, kind, rubric,
			o.projectModules(ctx, task.ProjectID), strings.TrimSpace(task.PlatformCore) != "")
		if err != nil {
			return edit, nil, "", err
		}
		text := parts.context
		edit.Context, edit.ContextInputs = &text, &inputs
		if task.PlatformCore != "" {
			edit.PlatformCore = &parts.core
		}
		if in.SkillIDs != nil && !equalStrings(inputs.SkillIDs, contextInputsOf(task).SkillIDs) {
			mark("skill_ids")
		}
		if in.MemoryIDs != nil && !equalStrings(inputs.MemoryIDs, contextInputsOf(task).MemoryIDs) {
			mark("memory_ids")
		}
		if rubricChanged {
			snap := &store.TaskRubricSnapshot{}
			if rubric != nil {
				snap.ID = rubric.ID
				snap.Criteria = append([]string(nil), rubric.Criteria...)
				snap.CheckIDs = append([]string(nil), rubric.CheckIDs...)
			}
			edit.Rubric = snap
			mark("rubric")
		}
		if text != task.Context && len(changed) == 0 {
			// Only the library moved since the snapshot; still worth a write.
			mark("context")
		}
	}
	edit.UpdatedAt = time.Now().UTC()
	return edit, changed, task.Context, nil
}

// contextInputsOf returns a task's recorded picks, empty when unknown.
func contextInputsOf(task model.Task) model.TaskContextInputs {
	if task.ContextInputs != nil {
		return *task.ContextInputs
	}
	return model.TaskContextInputs{SkillIDs: []string{}, MemoryIDs: []string{}}
}

// editedRubric resolves the rubric an edited queued task is judged against.
// An explicit rubric_id wins ("" is the default of the task's kept settings).
// Without one, taking the kept settings off drops a rubric that came with them
// and keeps one that was picked explicitly; otherwise the snapshot stays as it
// is. changed reports whether the snapshot has to be rewritten.
func (o *Orchestrator) editedRubric(ctx context.Context, task model.Task, rubricID *string, agentRemoved bool, profile *model.AgentProfile) (*model.Rubric, bool, error) {
	snapshot := &model.Rubric{ID: task.RubricID, Criteria: task.Rubric}
	if len(task.Rubric) == 0 {
		snapshot = nil
	}
	if rubricID == nil && !agentRemoved {
		return snapshot, false, nil
	}
	explicit := ""
	if rubricID != nil {
		explicit = strings.TrimSpace(*rubricID)
	} else if task.RubricID != "" {
		old, err := o.taskKept(ctx, task)
		if err != nil {
			return nil, false, err
		}
		if old == nil || task.RubricID != old.RubricID {
			explicit = task.RubricID
		}
	}
	if rubricID == nil && explicit != "" && explicit == task.RubricID {
		// An explicit pick survives untouched.
		return snapshot, false, nil
	}
	rubric, err := o.resolveTaskRubric(ctx, task.ProjectID, explicit, profile)
	if err != nil {
		return nil, false, err
	}
	newID := ""
	var criteria []string
	if rubric != nil {
		newID, criteria = rubric.ID, rubric.Criteria
	}
	return rubric, newID != task.RubricID || !equalStrings(criteria, task.Rubric), nil
}

// checkDependency validates a new depends_on target for task id: it must
// exist, belong to the task's project, and not lead back to the task, which
// would leave both waiting for each other forever. id is "" for a new task
// that has none yet.
func (o *Orchestrator) checkDependency(ctx context.Context, id, dep, projectID string) error {
	if dep == id {
		return fmt.Errorf("%w: a task cannot depend on itself", ErrInvalid)
	}
	next, seen := dep, map[string]bool{}
	for i := 0; next != "" && i < maxDependencyWalk; i++ {
		if seen[next] {
			return fmt.Errorf("%w: %s waits for itself through the tasks it depends on, so this task would never start", ErrInvalid, next)
		}
		seen[next] = true
		t, err := o.st.GetTask(ctx, next)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				if next == dep {
					return fmt.Errorf("%w: dependency %s not found", ErrInvalid, dep)
				}
				return nil
			}
			return err
		}
		if t == nil {
			if next == dep {
				return fmt.Errorf("%w: dependency %s not found", ErrInvalid, dep)
			}
			return nil
		}
		if next == dep && !sameProject(t.ProjectID, projectID) {
			return fmt.Errorf("%w: dependency %s belongs to another project", ErrInvalid, dep)
		}
		if id != "" && t.DependsOn == id {
			return fmt.Errorf("%w: %s already waits for this task, so depending on it would deadlock both", ErrInvalid, t.ID)
		}
		next = t.DependsOn
	}
	return nil
}

// DeleteTaskResult is the DELETE /api/tasks/{id} response.
type DeleteTaskResult struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"id"`
}

// DeleteTask removes a queued or terminal task (done, failed, stopped) with
// everything that belongs only to it: runs, messages, timeline, search rows,
// rubric checks, learnings, check runs, project-setup sessions, webhook
// deliveries and images. Artifacts it published survive. It refuses while the
// task is starting or live, while its worktree is still or possibly on disk,
// while a queued task depends on it and while a subtask or follow-up of it is not
// finished. A linked issue keeps its own activity and gains an
// issue.task_deleted row; the deletion itself is a timeline row without a
// task id, and a task.deleted notification.
func (o *Orchestrator) DeleteTask(ctx context.Context, id string) (*DeleteTaskResult, error) {
	return o.DeleteTaskAs(ctx, Human, id)
}

// DeleteTaskAs is DeleteTask on behalf of c: an agent deletes only the tasks
// its own task created, never its own.
func (o *Orchestrator) DeleteTaskAs(ctx context.Context, c Caller, id string) (*DeleteTaskResult, error) {
	if err := o.authorizeTaskAction(ctx, c, id, taskActionDelete); err != nil {
		return nil, err
	}
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, id)
	}
	runs, err := o.deletableTask(ctx, task)
	if err != nil {
		return nil, err
	}

	o.mu.Lock()
	if err := o.queuedTaskBusyLocked(id, "be deleted"); err != nil {
		o.mu.Unlock()
		return nil, err
	}
	deleted, err := o.st.DeleteTask(ctx, id)
	if err == nil {
		o.taskDeletedLocked(deleted)
	}
	o.mu.Unlock()
	if err != nil {
		return nil, taskDeleteError(err)
	}
	o.taskDeleted(ctx, deleted, runs, nil)
	return &DeleteTaskResult{Deleted: true, ID: deleted.ID}, nil
}

// deletableTask refuses to delete a task that is starting, live or in review,
// or whose worktree is still or possibly on disk. What else holds it is
// checked with the deletion (store.DeleteTask). It returns the task's runs.
func (o *Orchestrator) deletableTask(ctx context.Context, task *model.Task) ([]model.Run, error) {
	id := task.ID
	if task.Status != model.TaskQueued && !task.Status.Terminal() {
		return nil, conflict("task %s is %s; stop it before deleting it", id, task.Status)
	}
	// The worktree is checked before any lock: a stat per run, never git.
	runs, err := o.st.ListRuns(ctx, id)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for i := len(runs) - 1; i >= 0; i-- {
		path := runs[i].WorktreePath
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		exists, err := worktree.ExistsChecked(path)
		if err != nil {
			// An unreadable path is not evidence that the checkout is gone. Keep
			// the task and run records so cleanup remains possible after access
			// is restored, just as retention does.
			return nil, &WorktreeExistsError{TaskID: id, Path: path, Branch: runs[i].Branch, Err: err}
		}
		if exists {
			return nil, &WorktreeExistsError{TaskID: id, Path: path, Branch: runs[i].Branch}
		}
	}
	return runs, nil
}

// taskDeletedLocked is what follows a deletion before o.mu is released.
func (o *Orchestrator) taskDeletedLocked(deleted *model.Task) {
	o.cancelChecks(deleted.ID, errTaskDeleted)
	if deleted.Status == model.TaskQueued {
		o.bumpQueueEpochLocked()
	}
}

// taskDeleted is what follows a deletion after o.mu is released. failed is
// removeRunnerTaskScopeDirs's.
func (o *Orchestrator) taskDeleted(ctx context.Context, deleted *model.Task, runs []model.Run, failed map[string]bool) {
	o.recordTaskDeleted(ctx, deleted)
	o.removeTaskScopeDir(deleted.ID)
	o.removeRunnerTaskScopeDirs(context.WithoutCancel(ctx), deleted.ID, scopeRunners(*deleted, runs), failed)
	o.releaseTaskGits(ctx, *deleted, runs)
	o.log.Info("task deleted", "task", deleted.ID, "status", deleted.Status)
	if deleted.Status == model.TaskQueued {
		o.kickQueue()
	}
}

// taskDeleteError turns a refusal of the store into the API error.
func taskDeleteError(err error) error {
	var refused *store.DeleteRefusedError
	if errors.As(err, &refused) {
		return deleteRefusal(refused.Task, refused)
	}
	return err
}

// recordTaskDeleted publishes the audit trail and follow-up notifications for a
// task whose row has already been removed. DELETE and retention share this path
// so open clients, linked issues and bake-off rivals see either kind of deletion
// immediately. The write context outlives caller cancellation: the deletion is
// already committed and its audit must still be recorded.
func (o *Orchestrator) recordTaskDeleted(ctx context.Context, deleted *model.Task) {
	ctx = context.WithoutCancel(ctx)
	payload := map[string]any{
		"task": deleted.ID, "title": deleted.Title, "status": string(deleted.Status),
	}
	if deleted.ProjectID != "" {
		payload["project"] = deleted.ProjectID
	}
	if deleted.IssueID != "" {
		payload["issue"] = deleted.IssueID
	}
	o.timeline(ctx, "", "", eventTaskDeleted, payload)
	o.publish(events.TaskDeleted, deleted.ID, "", 0)
	if deleted.SubtaskKey != "" {
		// A deleted queued subtask no longer holds its parent in waiting.
		o.noteSubtaskParent(deleted.ParentID)
	}
	if deleted.BakeOffID != "" {
		// The comparison keeps the column, marked deleted; the bake-off goes
		// with its last contender.
		o.noteContenderDeleted(ctx, *deleted)
	}
	if deleted.IssueID != "" {
		o.issueTimeline(ctx, deleted.IssueID, eventIssueTaskGone, map[string]any{
			"task": deleted.ID, "title": deleted.Title, "status": string(deleted.Status),
		})
		o.syncIssueStatus(ctx, deleted.IssueID, deleted.ID)
		o.publishIssue(events.IssueUpdated, deleted.IssueID)
	}
}

// errTaskDeleted is the cancellation cause of checks whose task was deleted.
var errTaskDeleted = errors.New("the task was deleted")

// deleteRefusal turns the store's refusal into the API error.
func deleteRefusal(id string, r *store.DeleteRefusedError) error {
	switch r.Reason {
	case store.DeleteRefusedDependants:
		return &TaskInUseError{TaskIDs: r.TaskIDs, Message: fmt.Sprintf(
			"queued task %s depends on task %s and would never start; delete it or change its dependency first",
			strings.Join(r.TaskIDs, ", "), id)}
	case store.DeleteRefusedChildren:
		return &TaskInUseError{TaskIDs: r.TaskIDs, Message: fmt.Sprintf(
			"task %s has unfinished subtasks or follow-ups (%s) that report back to it; finish, stop or delete them first",
			id, strings.Join(r.TaskIDs, ", "))}
	}
	return conflict("task %s is %s; stop it before deleting it", id, r.Status)
}

// QueueOrderInput is the POST /api/queue/order payload.
type QueueOrderInput struct {
	TaskIDs []string `json:"task_ids"`
}

// ReorderQueue gives the listed queued tasks the order they are listed in,
// within the slots they already hold (see store.ReorderQueue), and returns
// the project's queue in the new admission order. Admission is by issue
// priority band first, so the order only applies within a band. projectID,
// when set, must own every listed task.
func (o *Orchestrator) ReorderQueue(ctx context.Context, projectID string, in QueueOrderInput) ([]model.TaskSummary, error) {
	ids := make([]string, 0, len(in.TaskIDs))
	seen := make(map[string]bool, len(in.TaskIDs))
	for _, raw := range in.TaskIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, fmt.Errorf("%w: task_ids must not contain empty ids", ErrInvalid)
		}
		if seen[id] {
			return nil, fmt.Errorf("%w: task %s is listed twice", ErrInvalid, id)
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%w: task_ids is required", ErrInvalid)
	}
	if len(ids) > maxQueueOrderIDs {
		return nil, fmt.Errorf("%w: at most %d task ids per reorder", ErrInvalid, maxQueueOrderIDs)
	}
	for _, id := range ids {
		t, err := o.st.GetTask(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: task %s", ErrNotFound, id)
			}
			return nil, err
		}
		if projectID != "" && t.ProjectID != projectID {
			return nil, fmt.Errorf("%w: task %s is not in this project", ErrInvalid, id)
		}
	}

	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil, conflict("orchestrator is shutting down")
	}
	err := o.st.ReorderQueue(ctx, ids)
	if err == nil {
		o.bumpQueueEpochLocked()
	}
	o.mu.Unlock()
	if err != nil {
		if errors.Is(err, store.ErrNotQueued) {
			return nil, &ConflictError{Message: strings.TrimPrefix(err.Error(), store.ErrNotQueued.Error()+": ") + " is not queued"}
		}
		return nil, err
	}
	o.timeline(ctx, "", "", eventQueueReordered, map[string]any{"tasks": ids, "project": projectID})
	o.publish(events.QueueUpdated, "", "", 0)
	o.kickQueue()
	return o.Queue(ctx, projectID)
}
