package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/agentsetup"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/subtasks"
	"deltaagent.app/delta-agent/internal/transcript"
)

const (
	// maxSubtaskDepth bounds delegation chains. A task a human created is
	// depth 0; its subtasks are depth 1 and may delegate once more; a task at
	// this depth cannot start subtasks of its own. How many subtasks a task
	// starts is not bounded: they run through the queue, which holds them back
	// at its concurrency limit and, for agents billed by the token, at the
	// spend limits.
	maxSubtaskDepth = 2
	// subtaskReportTimeout bounds the store work of one parent notification.
	subtaskReportTimeout = 5 * time.Second
	// maxSubtaskMenuModels bounds the models listed in the subtask protocol.
	maxSubtaskMenuModels = 12
)

// subtaskReports remembers which subtask transitions were already posted to
// the parent conversation, so converging lifecycle paths post once.
type subtaskReports struct {
	mu   sync.Mutex
	seen map[string]struct{}
}

// first reports whether key is new and records it. The set is reset when it
// grows large; a repeat after a reset only costs one extra status line.
func (r *subtaskReports) first(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil || len(r.seen) > 1024 {
		r.seen = make(map[string]struct{})
	}
	if _, ok := r.seen[key]; ok {
		return false
	}
	r.seen[key] = struct{}{}
	return true
}

// subtaskRunner is what a task's subtasks run on. A subtask always runs on
// its delegating task's agent kind and, for claude, the same account. For
// claude and codex the delegating agent decides each subtask's model and effort, from the menu
// listed in its context; an opencode subtask takes the delegating task's
// model and effort as they are.
type subtaskRunner struct {
	kind   string
	models []string
	// families are the choices that mean a family's newest version.
	families []string
	efforts  []string
}

// subtaskChoosesModel reports whether a delegating agent of kind picks the
// model and effort of its subtasks.
func subtaskChoosesModel(kind string) bool {
	return kind == transcript.AgentClaude || kind == transcript.AgentCodex
}

// subtaskRunner is the runner for subtasks of a task of kind, with the model
// menu its agent chooses from. Discovery is best effort: without a menu the
// agent is still asked to choose and may name any model of its CLI.
func (o *Orchestrator) subtaskRunner(ctx context.Context, kind string) subtaskRunner {
	r := subtaskRunner{kind: strings.TrimSpace(kind)}
	if !subtaskChoosesModel(r.kind) {
		return r
	}
	var menu AgentModels
	switch r.kind {
	case transcript.AgentClaude:
		// The catalogue, not one account's allowed models: the task keeps
		// this text when it moves to another account.
		menu.Efforts = claudeEfforts
		for _, m := range o.catalog().Claude() {
			menu.Models = append(menu.Models, AgentModelOption{ID: m.ID, Family: m.Family, Version: m.Version})
		}
		menu.Families = modelFamilies(menu.Models)
	case transcript.AgentCodex:
		if found, err := o.AgentModels(ctx, r.kind, "", ""); err == nil && found != nil {
			menu = *found
		}
	}
	for _, f := range menu.Families {
		if len(r.families) == maxSubtaskMenuModels {
			break
		}
		r.families = append(r.families, f.Choice)
	}
	for _, m := range menu.Models {
		if len(r.models) == maxSubtaskMenuModels {
			break
		}
		r.models = append(r.models, m.ID)
	}
	r.efforts = append([]string(nil), menu.Efforts...)
	return r
}

// agentHandle is the slug a named agent was addressed by in a subtask block.
func agentHandle(name string) string {
	return agentsetup.Slug(name)
}

// subtaskDepth counts the delegations above a task: 0 for a task a human
// created, 1 for its subtask, and so on. Follow-ups do not count. The walk is
// bounded so a corrupt parent cycle cannot loop.
func (o *Orchestrator) subtaskDepth(ctx context.Context, task model.Task) int {
	depth := 0
	cur := task
	for cur.SubtaskKey != "" && cur.ParentID != "" && depth <= maxSubtaskDepth {
		depth++
		parent, err := o.st.GetTask(ctx, cur.ParentID)
		if err != nil || parent == nil {
			break
		}
		cur = *parent
	}
	return depth
}

// newTaskSubtaskDepth is the depth a task being created will have.
func (o *Orchestrator) newTaskSubtaskDepth(ctx context.Context, in CreateTaskInput) (int, *model.Task) {
	if strings.TrimSpace(in.SubtaskKey) == "" || strings.TrimSpace(in.ParentID) == "" {
		return 0, nil
	}
	parent, err := o.st.GetTask(ctx, strings.TrimSpace(in.ParentID))
	if err != nil || parent == nil {
		return 1, nil
	}
	return o.subtaskDepth(ctx, *parent) + 1, parent
}

// subtasksAllowed reports whether a task at depth may start subtasks.
func (o *Orchestrator) subtasksAllowed(depth int) bool {
	return o.conf().Agents.SubtasksEnabled() && depth < maxSubtaskDepth
}

// plainAgentKinds are the enabled, installed agent kinds, in configuration
// order. A subtask block may only name its own task's kind; the others are
// recognised to explain why another kind is refused.
func (o *Orchestrator) plainAgentKinds() []string {
	seen := make(map[string]bool)
	var out []string
	add := func(kind string) {
		kind = strings.TrimSpace(kind)
		if kind == "" || seen[kind] || !o.conf().AllowedAgent(kind) || !o.agentInstalled(kind) {
			return
		}
		seen[kind] = true
		out = append(out, kind)
	}
	for _, kind := range o.conf().Agents.Allowed {
		add(kind)
	}
	for _, custom := range o.conf().Agents.Custom {
		add(custom.Kind)
	}
	return out
}

// subtaskBase is the branch a subtask starts from and merges back into: the
// one its delegating task works on. "" means the usual base: the task is not a
// subtask, it works in another repository or on another machine than its
// parent, or the parent has no branch. A failed read is an error, so a subtask
// never silently falls back to the default branch.
func (o *Orchestrator) subtaskBase(ctx context.Context, task model.Task) (string, error) {
	if task.SubtaskKey == "" || task.ParentID == "" {
		return "", nil
	}
	parent, err := o.st.GetTask(ctx, task.ParentID)
	if err != nil {
		return "", fmt.Errorf("read the delegating task: %w", err)
	}
	if parent == nil || parent.RunnerID != task.RunnerID || parent.RepoPath != task.RepoPath {
		return "", nil
	}
	runs, err := o.st.ListRuns(ctx, parent.ID)
	if err != nil {
		return "", fmt.Errorf("read the delegating task's branch: %w", err)
	}
	if ref := workBranch(runs); ref != nil {
		return ref.Branch, nil
	}
	return "", nil
}

// formerAgent finds the archived named agent a subtask block still names, by
// id, handle or name, or nil.
func (o *Orchestrator) formerAgent(ctx context.Context, projectID, raw string) (*model.AgentProfile, error) {
	if strings.TrimSpace(projectID) == "" {
		// An empty project id would search every project's agents.
		return nil, nil
	}
	profiles, err := o.st.ListProfiles(ctx, store.ProfileFilter{ProjectID: projectID, IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	handle := agentHandle(raw)
	for i := range profiles {
		p := &profiles[i]
		if p.ID == raw || strings.EqualFold(strings.TrimSpace(p.Name), raw) ||
			(handle != "" && agentHandle(p.Name) == handle) {
			return p, nil
		}
	}
	return nil, nil
}

// renderDelegatedSection tells a subtask where its brief came from. It is
// empty for a task a human created.
func (o *Orchestrator) renderDelegatedSection(ctx context.Context, parent *model.Task, issueID string) string {
	if parent == nil {
		return ""
	}
	who := "The agent"
	if summary := o.profileSummary(ctx, parent.ProfileID); summary != nil && strings.TrimSpace(summary.Name) != "" {
		who = strings.TrimSpace(summary.Name)
	} else if parent.AgentKind != "" {
		who = "The " + parent.AgentKind + " agent"
	}
	var b strings.Builder
	b.WriteString("## Delegated task\n")
	fmt.Fprintf(&b, "%s of task %q (%s) delegated this to you as a subtask.", who, parent.Title, parent.ID)
	b.WriteString(" You do not see that conversation: the brief below is everything you were given.")
	b.WriteString(" End your final reply with a short outcome summary: what you did, what you did not do,")
	b.WriteString(" and how you verified it.")
	if o.coordinatorOf(ctx, model.Task{SubtaskKey: "new", ParentID: parent.ID, IssueID: issueID}) == nil {
		b.WriteString(" That reply is what the human hands back to the delegating agent.")
		b.WriteString(" In a git worktree of your own, commit your work on its branch: it merges into the delegating task's branch.")
		return b.String()
	}
	b.WriteString(" Delta Agent sends that reply to the delegating agent when your turn ends.")
	b.WriteString(" In a git worktree of your own, commit your work on its branch: the delegating agent merges it from there.")
	return b.String()
}

// renderSubtasksSection is the "## Subtasks" section of a task's context: how
// to start one on runner, or, for a subtask at the depth limit, that it
// cannot. Empty for a task without a project, or with subtasks turned off.
func (o *Orchestrator) renderSubtasksSection(runner subtaskRunner, delegate, atDepthLimit bool) string {
	if delegate {
		return renderSubtaskProtocol(runner)
	}
	if atDepthLimit && o.conf().Agents.SubtasksEnabled() {
		return "## Subtasks\nThis task is itself a subtask at the delegation limit and cannot start subtasks." +
			" If more work is needed, say so in your reply."
	}
	return ""
}

// renderSubtaskProtocol is the "## Subtasks" block: the shape of a subtask
// block, its optional lines and, for claude and codex, the models and efforts
// the delegating agent picks from, and where the subtask runs. It is compact:
// few tasks delegate.
func renderSubtaskProtocol(runner subtaskRunner) string {
	agent := "<your agent kind>"
	if runner.kind != "" {
		agent = runner.kind
	}
	optional := "Optional lines before ---: title:, after: <key> (waits until that sibling is marked done)," +
		" worktree: yes (its own git worktree, the default when you have one)"
	var menu string
	if subtaskChoosesModel(runner.kind) {
		optional += ", model: and effort: (lighter for mechanical edits; a stronger model or" +
			" effort only when the work needs it; a line left out takes yours)"
		menu = subtaskMenu(runner)
	}
	where := "your agent kind"
	switch runner.kind {
	case "":
	case transcript.AgentClaude:
		where = "claude under your Claude account"
	case transcript.AgentOpenCode:
		where = "opencode with your model and effort"
	default:
		where = runner.kind + ", like you"
	}
	where = "A subtask runs on " + where + ", fresh in the project"
	lines := []string{
		"## Subtasks",
		"To hand real, separable work to another run (not what you are about to do",
		"yourself), end your reply with one block per subtask, as many as the work needs:",
		"",
		subtasks.Fence,
		"agent: " + agent,
		"key: <short slug>",
		"---",
		"<the complete brief: its role, the goal, files, how to verify, what to report>",
		subtasks.Closing,
		"",
		optional + ".",
	}
	if menu != "" {
		lines = append(lines, menu)
	}
	if subtaskChoosesModel(runner.kind) {
		lines = append(lines,
			"Do not start a subtask on a model more expensive than yours unless the work needs it;",
			"if it does, ask the human first and wait for their answer before starting.",
		)
	}
	lines = append(lines,
		where,
		"checkout, and sees only its brief. In its own worktree it starts from your",
		"branch's last commit and merges back into your branch, so commit what it needs. Its",
		"outcome reaches you only as a \"Subtask outcome: <key>\" message from the",
		"human: do not wait or poll for it.",
	)
	return skillText(lines...)
}

// subtaskRunnerLines tell the delegating agent where its subtasks run and,
// for claude and codex, that it chooses their model and effort. A task
// rendered with the Delta Agent core carries them in its context
// (renderSubtasksCore); the block itself is in the core.
func subtaskRunnerLines(r subtaskRunner) []string {
	role := "  agent: is always " + r.kind + ", and the brief gives the subtask its role."
	switch r.kind {
	case transcript.AgentOpenCode:
		return []string{"- Every subtask runs on opencode with your model and effort;", role}
	case transcript.AgentClaude, transcript.AgentCodex:
		where := "- Every subtask runs on codex, like you;"
		if r.kind == transcript.AgentClaude {
			where = "- Every subtask runs on claude under your Claude account;"
		}
		return []string{
			where,
			role,
			"- model and effort: decide both for each subtask before you write the block, from",
			"  the work it has to do: a lighter model or lower effort for mechanical edits, a",
			"  stronger one only when the work needs it. Do not start a subtask on a model more",
			"  expensive than yours unless the work needs it; if it does, ask the human first and",
			"  wait for their answer before starting. A line you leave out uses your own.",
			subtaskMenuLine(r),
		}
	}
	return []string{fmt.Sprintf("- Every subtask runs on %s, like you;", r.kind), role}
}

// subtaskMenuLine is subtaskMenu as an indented line of a list.
func subtaskMenuLine(r subtaskRunner) string { return "  " + subtaskMenu(r) }

// subtaskMenu lists the models, families and efforts a delegating agent picks
// from.
func subtaskMenu(r subtaskRunner) string {
	var b strings.Builder
	if len(r.models) > 0 {
		fmt.Fprintf(&b, "Models: %s.", strings.Join(r.models, ", "))
	} else {
		fmt.Fprintf(&b, "Models: any %s model id.", r.kind)
	}
	if len(r.families) > 0 {
		fmt.Fprintf(&b, " Or a family, which becomes its newest version when the subtask starts: %s.", strings.Join(r.families, ", "))
	}
	if len(r.efforts) > 0 {
		fmt.Fprintf(&b, " Efforts: %s.", strings.Join(r.efforts, ", "))
	}
	return b.String()
}

var (
	msgSubtaskBlockUnread = i18n.Define("server.status.subtaskBlockUnread",
		"A subtask block was ignored. Use four backticks, an agent: line, then a line with only --- and the brief after it.",
		"Status line in a task's conversation, for the agent's block that could not be read. agent: and --- are what the agent types: keep them.")
	msgSubtasksOff = i18n.Define("server.status.subtasksOff",
		"Subtask blocks are ignored: delegation is turned off in the configuration.",
		"Status line in a task's conversation.")
	msgSubtasksFleetOff = i18n.Define("server.status.subtasksFleetOff",
		"Subtask not started: the Subtasks module is off in this project (Settings > Modules). Nothing was delegated.",
		"Status line in a task's conversation. Subtasks is a module's name as Settings > Modules shows it.")
	msgSubtasksTooDeep = i18n.Define("server.status.subtasksTooDeep",
		"Subtask blocks are ignored: this task is a subtask {depth, plural, one {# level} other {# levels}} deep, the delegation limit.",
		"Status line in a task's conversation.")
	msgSubtasksPaused = i18n.Define("server.status.subtasksPaused",
		"Subtask not started: {scope, select, project {project {project} is paused} other {Delta Agent is paused}}: "+
			"new agent work waits until it is resumed. Nothing was delegated; ask again in a later reply once it is resumed.",
		"Status line in a task's conversation. {project} is a project's name.")
	msgSubtasksStarted = i18n.Define("server.status.subtasksStarted",
		"Started {count, plural, one {# subtask} other {# subtasks}}. {subtasks}. They run through the queue; follow them under Subtasks.",
		"Status line in a task's conversation. {subtasks} lists each subtask as agent: \"title\" (agent CLI, account, model, effort, permission mode), "+
			"separated by semicolons; its words stay in English. Subtasks is the name of a panel.")
	msgSubtaskAfterUnknown = i18n.Define("server.status.subtaskAfterUnknown",
		`Subtask not started: "{name}": after names "{after}", which is not a subtask of this task.`,
		"Status line in a task's conversation. {name} is the subtask's title or key; after is the line of the agent's block that names {after}: keep it.")
	msgSubtaskRefused = i18n.Define("server.status.subtaskRefused",
		`Subtask not started: "{name}": {error}.`,
		"Status line in a task's conversation. {name} is the subtask's title or key; {error} says why, in English.")
	msgSubtaskBlocksDropped = i18n.Define("server.status.subtaskBlocksDropped",
		"Subtask not started: {count, plural, one {# block was} other {# blocks were}} malformed.",
		"Status line in a task's conversation.")
	msgSubtaskSettled = i18n.Define("server.status.subtaskSettled",
		`Subtask "{title}" ({agent}) {status, select, review {is ready for review} failed {failed} done {was marked done} other {was stopped}}.`,
		"Status line in the conversation of a task that delegated work. {title} is the subtask's title; {agent} the name of its agent.")
	msgSubtaskFailed = i18n.Define("server.status.subtaskFailed",
		`Subtask "{title}" ({agent}) failed: {reason}.`,
		"Status line in the conversation of a task that delegated work. {title} is the subtask's title; {agent} the name of its agent; {reason} says why, in English.")
)

// captureSubtasks is captureSubtasksFrom for a message without a source key.
func (o *Orchestrator) captureSubtasks(ctx context.Context, taskID, runID, content string) {
	o.captureSubtasksFrom(ctx, taskID, runID, "", content)
}

// captureSubtasksFrom starts the subtasks one agent message asked for. It is
// idempotent: a subtask is keyed by (parent, key), so re-reading a transcript
// or repeating a block never starts it twice. Problems are reported in the
// conversation, never fatal. source is the message's key in the agent's log:
// a block with an issue: line is also handled once per message, since a
// refusal is answered to the agent (linkedBlocks).
func (o *Orchestrator) captureSubtasksFrom(ctx context.Context, taskID, runID, source, content string) {
	_, res := subtasks.Extract(content)
	if len(res.Proposals) == 0 {
		if res.Dropped > 0 {
			o.appendRunStatus(ctx, taskID, runID, msgSubtaskBlockUnread, nil)
		}
		return
	}
	parent, err := o.st.GetTask(ctx, taskID)
	if err != nil || parent == nil {
		if err != nil {
			o.log.Debug("subtasks: load task", "task", taskID, "err", err)
		}
		return
	}
	if !o.conf().Agents.SubtasksEnabled() {
		o.appendRunStatus(ctx, taskID, runID, msgSubtasksOff, nil)
		return
	}
	if !o.moduleOn(ctx, parent.ProjectID, modules.Fleet) {
		// Subtasks start agent work, and a module that is off starts none.
		o.timeline(ctx, parent.ID, runID, "subtask.refused", map[string]any{
			"reason": "module_off", "module": modules.Fleet, "blocks": len(res.Proposals),
		})
		o.appendRunStatus(ctx, taskID, runID, msgSubtasksFleetOff, nil)
		return
	}
	if depth := o.subtaskDepth(ctx, *parent); depth >= maxSubtaskDepth {
		o.appendRunStatus(ctx, taskID, runID, msgSubtasksTooDeep, i18n.Args{"depth": depth})
		return
	}
	existing, err := o.st.ListSubtasks(ctx, parent.ID)
	if err != nil {
		o.log.Warn("subtasks: list", "task", taskID, "err", err)
		return
	}
	byKey := make(map[string]model.Task, len(existing))
	for _, t := range existing {
		byKey[t.SubtaskKey] = t
	}
	fresh := 0
	for _, p := range res.Proposals {
		if _, ok := byKey[p.Key]; !ok {
			fresh++
		}
	}
	var linked *linkedBlocks
	for _, p := range res.Proposals {
		if p.Issue == "" {
			continue
		}
		if linked, err = o.linkedBlocks(ctx, taskID, source, content); err != nil {
			o.log.Warn("subtasks: read record", "task", taskID, "err", err)
			return
		}
		break
	}
	handled := func(p subtasks.Proposal) bool {
		if linked == nil || p.Issue == "" {
			return false
		}
		reason, refused := linked.refused[p.Key]
		if refused && reason != "" {
			o.addRefusal(taskID, subIssueRefusal{source: linked.source, key: p.Key, reason: reason})
			o.noteSubtaskParent(taskID)
		}
		return refused || linked.created[p.Key]
	}
	if err := o.pauseRefusal(ctx, parent.ProjectID); err != nil && fresh > 0 {
		// The agent learns of a refused sub-issue once work resumes.
		for _, p := range res.Proposals {
			if _, ok := byKey[p.Key]; p.Issue != "" && !ok && !handled(p) {
				o.refuseSubIssue(ctx, taskID, runID, linked.source, p,
					errors.New("agent work was paused; it has resumed, so start the subtask again"))
			}
		}
		// A pause refuses new work rather than queueing it: the blocks are
		// not kept, so a resume starts nothing the agent asked for earlier.
		o.timeline(ctx, parent.ID, runID, "subtask.refused", map[string]any{
			"reason": "paused", "blocks": fresh,
		})
		o.appendStatusLine(ctx, taskID, runID, subtasksPausedStatus(err))
		return
	}

	var started []string
	var problems []statusLine
	for _, p := range res.Proposals {
		_, keyUsed := byKey[p.Key]
		if handled(p) || (keyUsed && p.Issue == "") {
			continue
		}
		name := p.Key
		if p.Title != "" {
			name = p.Title
		}
		refuse := func(err error) {
			problems = append(problems, sayStatus(msgSubtaskRefused, i18n.Args{"name": name, "error": err}))
			if p.Issue != "" {
				o.refuseSubIssue(ctx, taskID, runID, linked.source, p, err)
			}
		}
		var iss *model.Issue
		if p.Issue != "" {
			if iss, err = o.checkSubIssue(ctx, *parent, p, keyUsed); err != nil {
				refuse(err)
				continue
			}
		}
		if err := o.checkSubtaskAgent(ctx, *parent, p.Agent); err != nil {
			refuse(err)
			continue
		}
		dependsOn := ""
		if p.After != "" {
			dep, ok := byKey[p.After]
			if !ok {
				problems = append(problems, sayStatus(msgSubtaskAfterUnknown, i18n.Args{"name": name, "after": p.After}))
				continue
			}
			dependsOn = dep.ID
		}
		in := o.subtaskInput(*parent, p, dependsOn)
		if iss != nil {
			in.IssueID = iss.ID
			if in.Title == "" {
				in.Title = iss.Identifier + " " + iss.Title
			}
		}
		view, err := o.CreateTask(ctx, in)
		if err != nil {
			if isUniqueViolation(err) {
				continue
			}
			o.log.Info("subtasks: create", "task", taskID, "key", p.Key, "err", err)
			refuse(err)
			continue
		}
		byKey[p.Key] = view.Task
		event := map[string]any{"task": view.ID, "key": p.Key, "agent": view.AgentKind, "kind": view.AgentKind}
		if iss != nil {
			event["issue"], event["source"] = iss.Identifier, linked.source
		}
		modelEvent(event, view.AgentModel)
		if view.AgentEffort != "" {
			event["effort"] = view.AgentEffort
		}
		if view.AgentAccount != "" {
			event["account"] = view.AgentAccount
		}
		if view.PermissionMode != "" {
			event["permission"] = view.PermissionMode
		}
		o.timeline(ctx, parent.ID, runID, "subtask.created", event)
		started = append(started, fmt.Sprintf("%s: %q (%s)", view.AgentKind, view.Title, o.describeSubtaskRun(ctx, view.Task)))
	}
	if len(started) > 0 {
		o.appendRunStatus(ctx, taskID, runID, msgSubtasksStarted, i18n.Args{
			"count": len(started), "subtasks": strings.Join(started, "; "),
		})
	}
	if res.Dropped > 0 {
		problems = append(problems, sayStatus(msgSubtaskBlocksDropped, i18n.Args{"count": res.Dropped}))
	}
	// One line per problem, so each is a whole sentence in any language.
	for _, line := range problems {
		o.appendStatusLine(ctx, taskID, runID, line)
	}
}

// subtasksPausedStatus is the line for subtask blocks a pause refused.
func subtasksPausedStatus(err error) statusLine {
	args := i18n.Args{"scope": "all", "project": ""}
	var paused *PausedError
	if errors.As(err, &paused) && paused.Pause.ProjectID != "" {
		args["scope"] = "project"
		args["project"] = nonEmpty(paused.Pause.ProjectName, paused.Pause.ProjectID)
	}
	return sayStatus(msgSubtasksPaused, args)
}

// subtaskInput is the create request for one delegated block. The subtask
// works in the parent's repository, in its own worktree when the parent has
// one and the block does not say, and starts through the queue. It runs on the
// parent's agent kind and, for claude, the parent's account. Its model and
// effort are the block's choice for claude and codex, falling back to the
// parent's; any other subtask always takes the parent's. Every value is
// explicit, so no template or configured default can replace it. The
// permission mode is the parent's and never more than the parent's own (the
// caller is the parent's agent). A model the block names is refused when the
// person the work runs for blocked it; the parent's is passed on whatever they
// blocked. The settings a schedule kept for the parent are the parent's alone.
func (o *Orchestrator) subtaskInput(parent model.Task, p subtasks.Proposal, dependsOn string) CreateTaskInput {
	autostart := true
	kind := strings.TrimSpace(parent.AgentKind)
	in := CreateTaskInput{
		Title:      p.Title,
		Prompt:     p.Brief,
		ProjectID:  parent.ProjectID,
		RepoPath:   parent.RepoPath,
		AgentKind:  kind,
		Autostart:  &autostart,
		Worktree:   p.Worktree,
		ParentID:   parent.ID,
		DependsOn:  dependsOn,
		SubtaskKey: p.Key,
		caller:     AgentCaller(parent.ID),
	}
	if in.Worktree == nil && parent.Worktree && in.RepoPath != "" {
		// The shared checkout is on another branch than the parent's, usually
		// the default one: work there could not merge into the parent's.
		isolated := true
		in.Worktree = &isolated
	}
	if kind == transcript.AgentClaude {
		account := parent.AgentAccount
		in.AgentAccount = &account
	}
	if a, ok := o.adapterFor(kind); ok && a.SupportsModelSelection() {
		mdl, effort := parent.AgentModel, parent.AgentEffort
		if subtaskChoosesModel(kind) {
			if m := strings.TrimSpace(p.Model); m != "" {
				mdl = m
			}
			if e := strings.TrimSpace(p.Effort); e != "" {
				effort = e
			}
		}
		in.AgentModel, in.AgentEffort = &mdl, &effort
		in.inheritedModel = !subtaskChoosesModel(kind) || strings.TrimSpace(p.Model) == ""
	}
	return in
}

// describeSubtaskRun is the agent, account, model and effort a subtask was
// created with, for the parent's status line.
func (o *Orchestrator) describeSubtaskRun(ctx context.Context, t model.Task) string {
	parts := []string{t.AgentKind}
	if runsOnClaudeAccount(t.AgentKind, t.AgentModel) && t.AgentAccount != "" {
		label := t.AgentAccount
		if acct, err := o.claudeAccount(ctx, t.AgentAccount); err == nil && strings.TrimSpace(acct.Label) != "" {
			label = strings.TrimSpace(acct.Label)
		}
		parts = append(parts, "account "+label)
	}
	if t.AgentModel != "" {
		parts = append(parts, modelcatalog.ChoiceLabel(t.AgentModel))
	}
	if t.AgentEffort != "" {
		parts = append(parts, "effort "+t.AgentEffort)
	}
	if t.PermissionMode != "" && t.PermissionMode != model.PermissionCLI {
		parts = append(parts, o.projectModeLabel(ctx, t.ProjectID, t.PermissionMode))
	}
	return strings.Join(parts, ", ")
}

// checkSubtaskAgent accepts a block whose agent line is the delegating task's
// own agent kind. Everything else is refused with what to write instead: a
// subtask runs on its parent's kind, and a block that still names an archived
// agent asked for a role the subtask would not have, so it never starts as
// something else.
func (o *Orchestrator) checkSubtaskAgent(ctx context.Context, parent model.Task, raw string) error {
	raw = strings.TrimSpace(raw)
	kind := strings.TrimSpace(parent.AgentKind)
	if kind != "" && strings.EqualFold(kind, raw) {
		return nil
	}
	former, err := o.formerAgent(ctx, parent.ProjectID, raw)
	if err != nil {
		return err
	}
	if former != nil {
		return fmt.Errorf("%q was a named agent, and named agents were archived; write agent: %s and put the role in the brief",
			strings.TrimSpace(former.Name), kind)
	}
	for _, other := range o.plainAgentKinds() {
		if strings.EqualFold(other, raw) {
			return fmt.Errorf("subtasks run on this task's own agent kind, %s, not %s; write agent: %s", kind, other, kind)
		}
	}
	return fmt.Errorf("unknown agent %q; write agent: %s", raw, kind)
}

// subtaskSummaries is the Subtasks list on a parent's detail view.
func (o *Orchestrator) subtaskSummaries(ctx context.Context, parentID string) []model.SubtaskSummary {
	children, err := o.st.ListSubtasks(ctx, parentID)
	if err != nil {
		o.log.Debug("subtask summaries", "task", parentID, "err", err)
		return nil
	}
	handed := o.handedBackAt(ctx, children)
	issues := o.subIssueRefs(ctx, parentID, children)
	out := make([]model.SubtaskSummary, 0, len(children))
	for _, t := range children {
		s := o.subtaskSummary(ctx, t, handed)
		s.Issue = issues[t.ID]
		out = append(out, s)
	}
	return out
}

// linkDashboardSubtasks draws the delegation links on the board: every
// subtask on it names its parent's title, and every task on it lists the
// subtasks its agent delegated, wherever on the board those are. It reads in
// batches (subtasks, parent titles, handbacks) and leaves the board unlinked
// when a read fails.
func (o *Orchestrator) linkDashboardSubtasks(ctx context.Context, d *model.Dashboard) {
	lists := []*[]model.DashboardRun{&d.NeedsInput, &d.Active, &d.RecentlyDone}
	var ids []string
	titles := make(map[string]string)
	for _, list := range lists {
		for _, r := range *list {
			ids = append(ids, r.TaskID)
			titles[r.TaskID] = r.Title
		}
	}
	for _, t := range d.Queued {
		ids = append(ids, t.ID)
		titles[t.ID] = t.Title
	}
	if len(ids) == 0 {
		return
	}
	subs, err := o.st.ListSubtasksOf(ctx, ids)
	if err != nil {
		o.dashboardWarn(ctx, "dashboard: list subtasks", err)
		return
	}
	var subIDs []string
	for _, children := range subs {
		for _, t := range children {
			subIDs = append(subIDs, t.ID)
		}
	}
	handed, err := o.st.HandedBackAt(ctx, subIDs)
	if err != nil {
		o.dashboardWarn(ctx, "dashboard: subtask handbacks", err)
		handed = nil
	}

	// Parents that are not on the board themselves (done long ago, or in
	// another state the board does not list) are named by one read.
	var missing []string
	seen := make(map[string]bool)
	need := func(parentID string) {
		if parentID == "" || seen[parentID] {
			return
		}
		seen[parentID] = true
		if _, ok := titles[parentID]; !ok {
			missing = append(missing, parentID)
		}
	}
	for _, list := range lists {
		for _, r := range *list {
			need(r.ParentID)
		}
	}
	for _, t := range d.Queued {
		if t.SubtaskKey != "" {
			need(t.ParentID)
		}
	}
	if len(missing) > 0 {
		found, err := o.st.TaskTitles(ctx, "", missing)
		if err != nil {
			o.dashboardWarn(ctx, "dashboard: parent titles", err)
		}
		for id, title := range found {
			titles[id] = title
		}
	}

	for _, list := range lists {
		for i := range *list {
			r := &(*list)[i]
			if r.ParentID != "" {
				r.ParentTitle = titles[r.ParentID]
			}
			for _, t := range subs[r.TaskID] {
				r.Subtasks = append(r.Subtasks, o.subtaskSummaryBrief(t, handed))
			}
		}
	}
	for i := range d.Queued {
		if t := &d.Queued[i]; t.SubtaskKey != "" {
			t.ParentTitle = titles[t.ParentID]
		}
	}
}

// nameSubtaskParents sets ParentTitle on every subtask in views, so a list
// can name the task that delegated it even when a filter left that task out.
// Parents in views are named from it; the rest take one read. A read that
// fails leaves those subtasks unnamed.
func (o *Orchestrator) nameSubtaskParents(ctx context.Context, views []model.TaskSummary) {
	titles := make(map[string]string, len(views))
	for _, v := range views {
		titles[v.ID] = v.Title
	}
	var missing []string
	seen := make(map[string]bool)
	for _, v := range views {
		if v.SubtaskKey == "" || v.ParentID == "" || seen[v.ParentID] {
			continue
		}
		seen[v.ParentID] = true
		if _, ok := titles[v.ParentID]; !ok {
			missing = append(missing, v.ParentID)
		}
	}
	if len(seen) == 0 {
		return
	}
	if len(missing) > 0 {
		found, err := o.st.TaskTitles(ctx, "", missing)
		if err != nil {
			o.log.Debug("list tasks: parent titles", "err", err)
		}
		for id, title := range found {
			titles[id] = title
		}
	}
	for i := range views {
		if v := &views[i]; v.SubtaskKey != "" && v.ParentID != "" {
			v.ParentTitle = titles[v.ParentID]
		}
	}
}

// linkListSubtasks lists on each task of a task list the subtasks its agent
// delegated, in creation order. They are read for the listed parents, so a
// parent's family is whole even when the list's search, filters or limit
// leave some of its subtasks out. It reads in batches (subtasks, handbacks)
// and leaves the list unlinked when the subtask read fails.
func (o *Orchestrator) linkListSubtasks(ctx context.Context, views []model.TaskSummary) {
	if len(views) == 0 {
		return
	}
	ids := make([]string, 0, len(views))
	for i := range views {
		ids = append(ids, views[i].ID)
	}
	subs, err := o.st.ListSubtasksOf(ctx, ids)
	if err != nil {
		o.log.Debug("list tasks: subtasks", "err", err)
		return
	}
	if len(subs) == 0 {
		return
	}
	var subIDs []string
	for _, children := range subs {
		for _, t := range children {
			subIDs = append(subIDs, t.ID)
		}
	}
	handed, err := o.st.HandedBackAt(ctx, subIDs)
	if err != nil {
		o.log.Debug("list tasks: subtask handbacks", "err", err)
		handed = nil
	}
	for i := range views {
		children := subs[views[i].ID]
		if len(children) == 0 {
			continue
		}
		views[i].Subtasks = make([]model.SubtaskSummary, 0, len(children))
		for _, t := range children {
			views[i].Subtasks = append(views[i].Subtasks, o.subtaskSummaryBrief(t, handed))
		}
	}
}

// subtaskSummaryBrief is subtaskSummary without the profile read, for lists
// that show many subtasks at once.
func (o *Orchestrator) subtaskSummaryBrief(t model.Task, handed map[string]time.Time) model.SubtaskSummary {
	s := model.SubtaskSummary{
		ID:        t.ID,
		Key:       t.SubtaskKey,
		Title:     t.Title,
		Status:    t.Status,
		AgentKind: t.AgentKind,
		DependsOn: t.DependsOn,
	}
	if at, ok := handed[t.ID]; ok {
		s.HandedBackAt = &at
	}
	return s
}

// subtaskSummary is one row of the Subtasks list. handed is the handback
// record of the listed subtasks (see handedBackAt).
func (o *Orchestrator) subtaskSummary(ctx context.Context, t model.Task, handed map[string]time.Time) model.SubtaskSummary {
	s := o.subtaskSummaryBrief(t, handed)
	s.Profile = o.profileSummary(ctx, t.ProfileID)
	return s
}

// reportSubtaskStatus posts a subtask's settled state into its parent's
// conversation, so the human watching the delegating task sees it. It is a
// status line for the human, never a prompt to the parent agent. Running and
// needs-input are not posted; the board already surfaces them. Each
// (task, status, run) is posted once.
func (o *Orchestrator) reportSubtaskStatus(taskID, runID string, status model.TaskStatus, reason string) {
	switch status {
	case model.TaskReview, model.TaskFailed, model.TaskDone, model.TaskStopped:
	default:
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), subtaskReportTimeout)
	defer cancel()
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil || task.SubtaskKey == "" || task.ParentID == "" {
		return
	}
	if !o.subtaskReported.first(taskID + "|" + string(status) + "|" + runID) {
		return
	}
	parentRun, err := o.st.LatestRun(ctx, task.ParentID)
	if err != nil || parentRun == nil {
		return
	}
	who := task.AgentKind
	if summary := o.profileSummary(ctx, task.ProfileID); summary != nil && summary.Name != "" {
		who = summary.Name
	}
	line := sayStatus(msgSubtaskSettled, i18n.Args{"title": task.Title, "agent": who, "status": string(status)})
	if status == model.TaskFailed && strings.TrimSpace(reason) != "" {
		line = sayStatus(msgSubtaskFailed, i18n.Args{
			"title": task.Title, "agent": who, "reason": strings.TrimSuffix(strings.TrimSpace(reason), "."),
		})
	}
	o.appendStatusLine(ctx, task.ParentID, parentRun.ID, line)
	o.timeline(ctx, task.ParentID, parentRun.ID, "subtask."+string(status), map[string]any{"task": taskID})
}

// isUniqueViolation reports the store's answer to a second subtask with the
// same (parent, key): another path started it first.
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func oneLineClip(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:max-1])) + "…"
}
