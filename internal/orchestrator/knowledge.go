package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	artifactspkg "deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	// maxTaskContextBytes caps the rendered profile/skills/memories preamble
	// (fitTaskContext). The user brief is never truncated: it stays in
	// task.prompt.
	maxTaskContextBytes = 16 * 1024
	// taskPromptSeparator joins the rendered context to the user brief exactly
	// as documented in docs/contracts/api.md.
	taskPromptSeparator = "\n\n---\n\n## Task\n"
)

// taskDeliveryPrompt is the deterministic text sent to the agent for the
// initial turn: the stored context snapshot followed by the user brief. A task
// without context keeps its one-field prompt. Retries and restarts rebuild the
// same text from the durable task row, so context is never composed twice.
//
// Referenced artifacts and then attached images are listed after the brief.
// The lists are rendered from the snapshots on the task row, so every delivery
// of the same task is identical; the files they name are written when a run
// starts.
func taskDeliveryPrompt(t model.Task) string {
	prompt := withImageRefs(withArtifactRefs(t.Prompt, t.ArtifactRefs), t.ImageRefs)
	if strings.TrimSpace(t.Context) == "" {
		return prompt
	}
	return t.Context + taskPromptSeparator + prompt
}

// composeDelivery joins an arbitrary context body to a prompt using the same
// separator as taskDeliveryPrompt. It is exposed for tests and previews.
func composeDelivery(contextText, prompt string) string {
	if strings.TrimSpace(contextText) == "" {
		return prompt
	}
	return contextText + taskPromptSeparator + prompt
}

// resolveTaskContext renders the context snapshot for a task using repo as the
// effective checkout, with the settings kept from a named agent where the task
// has them (in.kept). Explicit records win, the kept skills follow, and
// memories are grouped explicit > high-importance global > kept > repo. Unknown
// or archived explicit ids are ErrInvalid; archived kept/auto rows are silently
// skipped.
func (o *Orchestrator) resolveTaskContext(ctx context.Context, in CreateTaskInput, repo, kind string) (*model.AgentProfile, string, error) {
	profile, text, _, err := o.resolveTaskContextAndRubric(ctx, in, repo, kind)
	return profile, text, err
}

// resolveTaskContextAndRubric is resolveTaskContext plus the definition of done
// the task will snapshot. CreateTask needs the rubric object for the task row;
// tests and previews use the shorter wrapper. kind is the task's resolved
// agent kind, which its subtasks run on.
func (o *Orchestrator) resolveTaskContextAndRubric(ctx context.Context, in CreateTaskInput, repo, kind string) (*model.AgentProfile, string, *model.Rubric, error) {
	profile, parts, rubric, err := o.resolveTaskContextParts(ctx, in, repo, kind, false)
	return profile, parts.context, rubric, err
}

// resolveTaskContextParts is resolveTaskContextAndRubric with the context
// rendered for the Delta Agent core when core is set: the core is then returned
// beside the context instead of inside it.
func (o *Orchestrator) resolveTaskContextParts(ctx context.Context, in CreateTaskInput, repo, kind string, core bool) (*model.AgentProfile, taskContextParts, *model.Rubric, error) {
	profile := keptProfile(in.kept)
	mods := o.projectModules(ctx, in.ProjectID)
	// With the Library off only an explicit rubric applies: a kept
	// default rubric is library knowledge the project switched off.
	rubricProfile := profile
	if profile != nil && !mods.On(modules.Library) {
		withoutRubric := *profile
		withoutRubric.RubricID = ""
		rubricProfile = &withoutRubric
	}
	rubric, err := o.resolveTaskRubric(ctx, in.ProjectID, in.RubricID, rubricProfile)
	if err != nil {
		return nil, taskContextParts{}, nil, err
	}
	parts, err := o.composeTaskContextParts(ctx, in, profile, repo, kind, rubric, mods, core)
	if err != nil {
		return nil, taskContextParts{}, nil, err
	}
	return profile, parts, rubric, nil
}

// composeTaskContext builds the markdown preamble in a stable order: the
// agent's own text first (role, delegation note, rubric, unattended note,
// skills, memories, learning capture), then Delta Agent's (project agents, work
// tracking, network, connections, secrets, the API and artifact guides), so
// fitTaskContext trims Delta Agent's text before the agent's. kind is the task's
// agent kind: the subtask protocol says its subtasks run on it. mods are the
// project's modules: a module that is off contributes nothing. Explicit skill,
// memory and rubric picks always apply.
func (o *Orchestrator) composeTaskContext(ctx context.Context, in CreateTaskInput, profile *model.AgentProfile, repo, kind string, rubric *model.Rubric, mods modules.Set) (string, error) {
	parts, err := o.composeTaskContextParts(ctx, in, profile, repo, kind, rubric, mods, false)
	return parts.context, err
}

// taskContextParts is a rendered context and, when it was rendered for the
// Delta Agent core, the core beside it ("" when there is none).
type taskContextParts struct {
	context string
	core    string
}

// composeTaskContextParts is composeTaskContext. With core set, the static
// protocol text (subtask, issue, learning and artifact blocks, the API
// pointer) goes to the core (platform_core.go) and the context keeps the
// task's own text: its roster and model menu, its issue, its skill groups.
// Either way the agent's own sections come first and Delta Agent's after them;
// the replies guide is in the core when it is on and in the context when off.
func (o *Orchestrator) composeTaskContextParts(ctx context.Context, in CreateTaskInput, profile *model.AgentProfile, repo, kind string, rubric *model.Rubric, mods modules.Set, core bool) (taskContextParts, error) {
	if in.question != nil {
		return o.questionContext(ctx, in, repo, mods)
	}
	var cp coreParts
	explicitSkills, err := o.explicitSkills(ctx, in.ProjectID, in.SkillIDs)
	if err != nil {
		return taskContextParts{}, err
	}
	skills := explicitSkills
	library := mods.On(modules.Library)
	if profile != nil && library {
		attached, err := o.st.SkillsByID(ctx, profile.SkillIDs)
		if err != nil {
			return taskContextParts{}, err
		}
		for _, skill := range attached {
			if !sameProject(skill.ProjectID, in.ProjectID) {
				continue
			}
			skills = mergeSkills(skills, []model.Skill{skill})
		}
	}
	// Every task in a project carries the artifacts guide: how to publish a
	// deliverable and how to update a referenced one. The core carries it
	// whole; a classic context points at its file. A task that picked the
	// skill, or whose agent has it, lists it with its skills.
	var artifactsGuide *model.Skill
	if mods.On(modules.Artifacts) {
		def, err := o.defaultArtifactsSkill(ctx, in.ProjectID)
		if err != nil {
			return taskContextParts{}, err
		}
		if def != nil && !skillPicked(skills, def.ID) {
			if core {
				cp.artifacts = def
			} else {
				artifactsGuide = def
			}
		}
	}

	explicitMemories, err := o.explicitMemories(ctx, in.ProjectID, in.MemoryIDs)
	if err != nil {
		return taskContextParts{}, err
	}
	memories := explicitMemories
	if library {
		memories, err = o.automaticMemories(ctx, memories, in.ProjectID, profile, repo)
		if err != nil {
			return taskContextParts{}, err
		}
	}
	// A built-in skill whose guide every run of the project writes to disk is
	// listed as a pointer to that file.
	guides := guideFileKeys(strings.TrimSpace(in.ProjectID) != "", mods)

	sections := make([]contextSection, 0, 14)
	add := func(name, text string, drop int) {
		if text != "" {
			sections = append(sections, contextSection{name: name, text: text, drop: drop})
		}
	}
	// The agent's own text.
	add("Agent role", renderProfileSection(profile), 0)
	depth, parent := o.newTaskSubtaskDepth(ctx, in)
	add("Delegated task", o.renderDelegatedSection(ctx, parent, in.IssueID), 0)
	// Not a subtask of one: a follow-up has a parent and is one of these.
	if actingAgent(ctx) != "" && in.SubtaskKey == "" {
		add("Started from a chat", chatTaskSection, 0)
	}
	add("Definition of done", renderRubricSection(rubric), 0)
	// A task an automation started runs unattended: it is told so whatever
	// the cap trims.
	add("Unattended run", renderUnattendedSection(o.automationOriginForInput(ctx, in), rubric, mods.On(modules.Issues)), 0)
	add(skillsSectionName, renderSkillsSection(skills, guides), 0)
	add("Memories", renderMemoriesSection(memories), 0)
	if profile != nil && library && o.conf().Agents.LearningsEnabled() {
		groups, err := o.projectSkillGroups(ctx, in.ProjectID, false)
		if err != nil {
			return taskContextParts{}, err
		}
		if core {
			cp.learnings = true
			add("Learning capture", learningsCore(groups), 0)
		} else {
			add("Learning capture", renderLearningsSection(groups), 0)
		}
	}

	// Delta Agent's text. How to hand work to a subtask, for a project's task
	// while delegation is allowed. The Subtasks module (key fleet) owns it.
	if mods.On(modules.Fleet) && strings.TrimSpace(in.ProjectID) != "" {
		delegate := o.subtasksAllowed(depth)
		var runner subtaskRunner
		if delegate {
			runner = o.subtaskRunner(ctx, kind)
		}
		section := ""
		if core {
			section, cp.subtasks = o.renderSubtasksCore(runner, delegate, depth >= maxSubtaskDepth)
		} else {
			section = o.renderSubtasksSection(runner, delegate, depth >= maxSubtaskDepth)
		}
		add("Subtasks", section, dropSubtasks)
	}
	if mods.On(modules.Issues) {
		var section string
		if core {
			section, cp.issues, err = o.workTrackingCore(ctx, in.ProjectID, in.IssueID)
		} else {
			section, err = o.workTrackingSection(ctx, in.ProjectID, in.IssueID)
		}
		if err != nil {
			return taskContextParts{}, err
		}
		add("Work tracking", section, dropWorkTracking)
		if strings.TrimSpace(in.ProjectID) != "" && mods.On(modules.Fleet) && o.subtasksAllowed(depth) {
			section, err := o.renderSubIssuesSection(ctx, in, kind)
			if err != nil {
				return taskContextParts{}, err
			}
			add("Sub-issues", section, dropWorkTracking)
		}
	}
	if !core {
		add("Replies", renderRepliesGuide(), dropReplies)
	}
	// On the allowlist network the agent is told what it can reach, so a
	// refused host reads as policy rather than an outage.
	sandboxed, err := o.projectSandboxed(ctx, in.ProjectID)
	if err != nil {
		return taskContextParts{}, err
	}
	if sandboxed {
		section, err := o.sandboxNetworkSection(ctx, in.ProjectID, in.sandbox)
		if err != nil {
			return taskContextParts{}, err
		}
		add("Network", section, dropReach)
	} else {
		add("Network", o.containerNetworkSection(kind), dropReach)
	}
	// Connections and secrets name what the agent can reach; secret values
	// never enter the context.
	if mods.On(modules.Connections) {
		var section string
		if sandboxed {
			section, err = o.sandboxConnectionsSection(ctx, in.ProjectID)
		} else {
			section, err = o.connectionsSection(ctx, in.ProjectID, kind)
		}
		if err != nil {
			return taskContextParts{}, err
		}
		add("Connections", section, dropReach)
		section, err = o.secretsSection(ctx, in.ProjectID, in.owner)
		if err != nil {
			return taskContextParts{}, err
		}
		add("Secrets", section, dropReach)
	}
	section, err := o.platformAPISection(ctx, in.ProjectID)
	if err != nil {
		return taskContextParts{}, err
	}
	if section != "" && core {
		cp.api = true
	} else {
		add("Delta Agent API", section, dropPlatformAPI)
	}
	if artifactsGuide != nil {
		add("Delta Agent artifacts", renderGuideSection(*artifactsGuide), dropArtifacts)
	}
	coreText := ""
	if core {
		coreText = renderPlatformCore(cp)
	}
	return taskContextParts{
		context: fitTaskContext(sections),
		core:    coreText,
	}, nil
}

// skillPicked reports whether skills holds the skill id.
func skillPicked(skills []model.Skill, id string) bool {
	for _, s := range skills {
		if s.ID == id {
			return true
		}
	}
	return false
}

// automaticMemories appends the memories the Library brings without being
// picked: the project's pinned or important global ones, those kept from a
// named agent and the project's for the checkout. A project is the tenant: another
// project's global and repository memories never reach its tasks (an
// unfiled task, with no projectID, still sees every project's).
func (o *Orchestrator) automaticMemories(ctx context.Context, memories []model.Memory, projectID string, profile *model.AgentProfile, repo string) ([]model.Memory, error) {
	projectID = strings.TrimSpace(projectID)
	globals, err := o.st.ListMemories(ctx, store.MemoryFilter{ProjectID: projectID, Scope: model.MemoryScopeGlobal})
	if err != nil {
		return nil, err
	}
	for _, m := range globals {
		if m.Pinned || m.Importance >= 4 {
			memories = appendUniqueMemory(memories, m)
		}
	}
	if profile != nil {
		scoped, err := o.st.MemoriesByID(ctx, profile.MemoryIDs)
		if err != nil {
			return nil, err
		}
		for _, m := range scoped {
			if projectID == "" || sameProject(m.ProjectID, projectID) {
				memories = appendUniqueMemory(memories, m)
			}
		}
	}
	if repo != "" {
		scoped, err := o.st.ListMemories(ctx, store.MemoryFilter{
			ProjectID: projectID,
			Scope:     model.MemoryScopeRepo,
			RepoPath:  repo,
		})
		if err != nil {
			return nil, err
		}
		for _, m := range scoped {
			memories = appendUniqueMemory(memories, m)
		}
	}
	return memories, nil
}

// explicitSkills validates and loads caller-selected skills in request order.
// Every skill must belong to projectID (the same project as the task).
func (o *Orchestrator) explicitSkills(ctx context.Context, projectID string, ids []string) ([]model.Skill, error) {
	out := make([]model.Skill, 0, len(ids))
	for _, id := range dedupeIDs(ids) {
		skill, err := o.st.GetSkill(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: skill %s not found", ErrInvalid, id)
			}
			return nil, err
		}
		if !sameProject(skill.ProjectID, projectID) {
			return nil, fmt.Errorf("%w: skill %s belongs to another project", ErrInvalid, id)
		}
		if skill.Archived {
			return nil, fmt.Errorf("%w: skill %s is archived", ErrInvalid, id)
		}
		out = append(out, *skill)
	}
	return out, nil
}

// explicitMemories validates and loads caller-selected memories in request
// order. Every memory must belong to projectID (the same project as the task).
func (o *Orchestrator) explicitMemories(ctx context.Context, projectID string, ids []string) ([]model.Memory, error) {
	out := make([]model.Memory, 0, len(ids))
	for _, id := range dedupeIDs(ids) {
		m, err := o.st.GetMemory(ctx, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, fmt.Errorf("%w: memory %s not found", ErrInvalid, id)
			}
			return nil, err
		}
		if !sameProject(m.ProjectID, projectID) {
			return nil, fmt.Errorf("%w: memory %s belongs to another project", ErrInvalid, id)
		}
		if m.Archived {
			return nil, fmt.Errorf("%w: memory %s is archived", ErrInvalid, id)
		}
		out = append(out, *m)
	}
	return out, nil
}

func mergeSkills(base, extra []model.Skill) []model.Skill {
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]model.Skill, 0, len(base)+len(extra))
	for _, group := range [][]model.Skill{base, extra} {
		for _, skill := range group {
			if skill.Archived || seen[skill.ID] {
				continue
			}
			seen[skill.ID] = true
			out = append(out, skill)
		}
	}
	return out
}

func appendUniqueMemory(memories []model.Memory, m model.Memory) []model.Memory {
	if m.Archived {
		return memories
	}
	for _, existing := range memories {
		if existing.ID == m.ID {
			return memories
		}
	}
	return append(memories, m)
}

// renderProfileSection is the "## Agent role" block; empty without a profile.
func renderProfileSection(profile *model.AgentProfile) string {
	if profile == nil {
		return ""
	}
	name := strings.TrimSpace(profile.Name)
	if name == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Agent role\n")
	b.WriteString("You are ")
	b.WriteString(name)
	if role := strings.TrimSpace(profile.Role); role != "" {
		b.WriteString(", ")
		b.WriteString(role)
	}
	b.WriteString(".")
	if instructions := strings.TrimSpace(profile.Instructions); instructions != "" {
		b.WriteString("\n\n")
		b.WriteString(instructions)
	}
	return b.String()
}

// platformAPISection is the "## Delta Agent API" pointer every project task
// carries: the run environment names the API, and the automation guide written
// next to the artifact guides says how to use it and what stays a human gate.
// Archiving the automation skill opts the project out.
func (o *Orchestrator) platformAPISection(ctx context.Context, projectID string) (string, error) {
	if strings.TrimSpace(projectID) == "" {
		return "", nil
	}
	skill, err := o.st.GetSkillByBuiltinKey(ctx, projectID, automationSkillKey)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	if skill.Archived {
		return "", nil
	}
	return "## Delta Agent API\n" +
		"Delta Agent's HTTP API is open to this task: DELTA_AGENT_URL, DELTA_AGENT_PROJECT_ID,\n" +
		"DELTA_AGENT_TASK_ID and DELTA_AGENT_TOKEN (this task's own credential) are in your\n" +
		"shell. To create, change or inspect anything in Delta Agent the human asks for (an\n" +
		"automation, schedule, template, task, agent, skill, memory or rubric), follow\n" +
		artifactspkg.GuidePath(automationSkillKey) + ".", nil
}

// renderSkillsSection is the "## Skills" block; empty without skills. A
// built-in skill whose guide is in guides is listed as a pointer to the file.
func renderSkillsSection(skills []model.Skill, guides map[string]bool) string {
	if len(skills) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Skills")
	for _, skill := range skills {
		b.WriteString("\n\n### ")
		b.WriteString(strings.TrimSpace(skill.Name))
		if guides[skill.BuiltinKey] {
			b.WriteString(guidePointer(skill))
			continue
		}
		if description := strings.TrimSpace(skill.Description); description != "" {
			b.WriteString("\n")
			b.WriteString(description)
		}
		if when := strings.TrimSpace(skill.WhenToUse); when != "" {
			b.WriteString("\nWhen to use: ")
			b.WriteString(when)
		}
		if len(skill.Tags) > 0 {
			b.WriteString("\nTags: ")
			b.WriteString(strings.Join(skill.Tags, ", "))
		}
		if note := skillFilesNote(skill); note != "" {
			b.WriteString("\n")
			b.WriteString(note)
		}
		if instructions := strings.TrimSpace(skill.Instructions); instructions != "" {
			b.WriteString("\n")
			b.WriteString(instructions)
		}
	}
	return b.String()
}

// renderGuideSection is a "## <name>" block pointing at a built-in skill's
// guide file: when to use it (its description when it has no when-to-use)
// and the file.
func renderGuideSection(skill model.Skill) string {
	when := strings.TrimSpace(skill.WhenToUse)
	if when == "" {
		when = strings.TrimSpace(skill.Description)
	}
	text := "## " + strings.TrimSpace(skill.Name)
	if when != "" {
		text += "\n" + when
	}
	return text + "\nGuide: " + artifactspkg.GuidePath(skill.BuiltinKey) + " (read it first)"
}

// guidePointer is what a context lists of a built-in skill whose guide every
// run writes to disk: its description and when to use it, and the file that
// holds the rest. Each line starts with a newline.
func guidePointer(skill model.Skill) string {
	var b strings.Builder
	if description := strings.TrimSpace(skill.Description); description != "" {
		b.WriteString("\n")
		b.WriteString(description)
	}
	if when := strings.TrimSpace(skill.WhenToUse); when != "" {
		b.WriteString("\nWhen to use: ")
		b.WriteString(when)
	}
	b.WriteString("\nGuide: ")
	b.WriteString(artifactspkg.GuidePath(skill.BuiltinKey))
	b.WriteString(" (read it first)")
	return b.String()
}

// skillFilesNote points the agent at the supporting files of a skill loaded
// from GitHub, which Delta Agent writes into the working directory when a run
// starts (exportSkillFiles finds the skills by this path in the context).
// Empty for a skill without files.
func skillFilesNote(skill model.Skill) string {
	if skill.FileCount == 0 {
		return ""
	}
	noun := "files"
	if skill.FileCount == 1 {
		noun = "file"
	}
	return fmt.Sprintf("Files: this skill's %d supporting %s (scripts, references) are in %s/."+
		" Resolve relative paths in its instructions against that folder.",
		skill.FileCount, noun, artifactspkg.SkillFilesPath(skill.ID))
}

// renderMemoriesSection is the "## Memories" block; empty without memories.
func renderMemoriesSection(memories []model.Memory) string {
	if len(memories) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Memories")
	for _, m := range memories {
		category := strings.TrimSpace(m.Category)
		if category == "" {
			category = "project"
		}
		content := strings.ReplaceAll(strings.TrimSpace(m.Content), "\n", "\n  ")
		b.WriteString("\n\n- [")
		b.WriteString(category)
		b.WriteString("] ")
		b.WriteString(content)
		if when := strings.TrimSpace(m.WhenToUse); when != "" {
			b.WriteString("\n  When to use: ")
			b.WriteString(when)
		}
	}
	return b.String()
}

// renderRubricSection is the "## Definition of done" block; empty without a
// rubric. The criteria are deliberately checkboxes: the human re-uses the same
// list in review, and the agent is asked to answer against it.
func renderRubricSection(rubric *model.Rubric) string {
	if rubric == nil || len(rubric.Criteria) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Definition of done")
	b.WriteString("\nBefore you finish, check the work against every criterion and say how it was met.")
	for _, criterion := range rubric.Criteria {
		b.WriteString("\n- [ ] ")
		b.WriteString(strings.TrimSpace(criterion))
	}
	return b.String()
}

// maxListedSkillGroups bounds the group names the learning section lists, so
// a library with many groups cannot crowd the context budget.
const maxListedSkillGroups = 20

// renderLearningsSection asks a run with kept settings to propose reusable knowledge at
// the end of the run. The block is parsed by internal/learnings; nothing is
// accepted without a human in the library.
func renderLearningsSection(groups []string) string {
	var b strings.Builder
	b.WriteString("## Learning capture")
	b.WriteString("\nIf this task taught you something durable about this project, its conventions,")
	b.WriteString(" or how you should work here, end your final reply with exactly one fenced block:\n\n")
	b.WriteString("```delta-agent:learnings\n")
	b.WriteString(`{"memories":[{"content":"…","category":"organization","importance":4,"when_to_use":"…"}],"skills":[{"name":"…","description":"…","when_to_use":"…","instructions":"…","group":"…","tags":["…"]}]}`)
	b.WriteString("\n```\n\n")
	b.WriteString("A skill's optional group is the library heading it is filed under.")
	if len(groups) > 0 {
		listed := groups
		if len(listed) > maxListedSkillGroups {
			listed = append(append([]string(nil), listed[:maxListedSkillGroups]...), "…")
		}
		b.WriteString(" This project's groups: ")
		b.WriteString(strings.Join(listed, ", "))
		b.WriteString(". Reuse one when it fits, name a new one only when none does, or leave group out.")
	} else {
		b.WriteString(" Name a short one (for example \"Release\") or leave it out.")
	}
	b.WriteString("\n\nOnly propose facts and methods that will help a future task. Do not repeat")
	b.WriteString(" anything already listed above, and omit the block when there is nothing worth keeping.")
	return b.String()
}

// dedupeIDs trims, drops empty ids and keeps first occurrence order.
func dedupeIDs(ids []string) []string {
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}
