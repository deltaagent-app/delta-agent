package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Agent writes to library text that later tasks read.
//
// Some skills and memories go into a task's context without the task naming
// them: Delta Agent's guides (written into every run), a pinned or important
// global memory, every repo-scoped memory, and the skills and memories of an
// archived named agent, which the schedules and triggers that keep its settings
// read, as do the follow-ups of its tasks. A task snapshots its context when it
// is created, which protects the tasks that exist, not the ones a schedule,
// trigger, agent or the human starts later. Those tasks take whatever mode
// their project configures, so the row cannot be tied to one mode: every mode
// the project configures can read it. A Sandboxed agent that rewrote such a row
// would have a Full auto task act on its words.
//
// An agent below Full auto therefore writes such a row only while nothing
// configured in the project runs above its own task's mode
// (projectPermissionTargets). The human writes freely, and a learning the
// human accepts is the reviewed path for an agent's own facts and methods.
// Rows a task names explicitly (skill_ids, memory_ids, /name in a message)
// are the creator's pick and are not checked; neither is a mode the human
// gives one task explicitly.

// permissionTarget is one place the project sets the mode of tasks it will
// start, and that mode.
type permissionTarget struct {
	what string
	mode string
}

// projectPermissionTargets lists every mode projectID configures for the
// tasks it will start: its two defaults and the stored mode of each
// template, schedule and trigger (paused and disabled ones included: the human
// resumes them without looking at the library). An inheriting template is
// covered by the defaults. An empty
// projectID lists every project's rows.
func (o *Orchestrator) projectPermissionTargets(ctx context.Context, projectID string) ([]permissionTarget, error) {
	project, err := o.projectFor(ctx, projectID)
	if err != nil {
		return nil, err
	}
	targets := []permissionTarget{
		{"the project's default for new tasks", projectPermissionDefault(project, false)},
		{"the project's default for schedules and triggers", projectPermissionDefault(project, true)},
	}
	templates, err := o.st.ListTemplates(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, t := range templates {
		if t.PermissionMode != "" {
			targets = append(targets, permissionTarget{fmt.Sprintf("template %q", t.Name), t.PermissionMode})
		}
	}
	schedules, err := o.st.ListSchedules(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, s := range schedules {
		targets = append(targets, permissionTarget{fmt.Sprintf("schedule %q", s.Name), firstPermission(s.PermissionMode, model.PermissionCLI)})
	}
	triggers, err := o.st.ListTriggers(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, t := range triggers {
		targets = append(targets, permissionTarget{fmt.Sprintf("trigger %q", t.Name), firstPermission(t.PermissionMode, model.PermissionCLI)})
	}
	return targets, nil
}

// authorizeLibraryReach refuses an agent's write to a row of projectID whose
// text reaches later tasks while anything configured there runs above the
// agent's own task's mode. reach completes "this <what> …" with how the text
// reaches them; "" means it reaches none and the write passes. The human, and
// an agent in Full auto (which every mode is within), pass unchecked.
func (o *Orchestrator) authorizeLibraryReach(ctx context.Context, c Caller, projectID, what, reach string) error {
	if reach == "" {
		return nil
	}
	own, ok, err := o.agentOwnPermission(ctx, c)
	if err != nil || !ok || own == model.PermissionFull {
		return err
	}
	targets, err := o.projectPermissionTargets(ctx, projectID)
	if err != nil {
		return err
	}
	for _, t := range targets {
		if permissionWithin(t.mode, own) {
			continue
		}
		return humanGate("this %s %s, and %s runs in %s, more than this task's own permission mode (%s); "+
			"only the human can make this change. %s",
			what, reach, t.what, permissionLabel(t.mode), permissionLabel(own), libraryAlternative(what))
	}
	return nil
}

// libraryAlternative is what a refused agent does instead: a fact or method
// goes through a learning the human accepts; a template has no such path.
func libraryAlternative(what string) string {
	if what == templateWhat {
		return "Tell the human what to change"
	}
	return "Propose a new memory or skill in a delta-agent:learnings block, or tell the human what to change"
}

// everyRunGuideKey reports whether a built-in skill is written into every
// run in its project (writeArtifactGuides) or composed into every task's
// context (defaultArtifactsSkill).
func everyRunGuideKey(key string) bool {
	switch key {
	case "":
		return false
	case automationSkillKey, workTrackingSkillKey, artifactsSkillKey, taskProtocolSkillKey, workspaceProtocolSkillKey:
		return true
	}
	return slices.Contains(artifactGuideKeys, key)
}

// skillReach says how a skill's text reaches later tasks without their naming
// it, or "" when it reaches none. readers are those of archived named agents'
// settings (keptReaders); groups are the project's listed skill groups before
// the write (projectSkillGroups), nil when the group need not be checked.
func skillReach(skill model.Skill, readers []string, groups []string) string {
	if skill.Archived {
		return ""
	}
	if everyRunGuideKey(skill.BuiltinKey) {
		return "is one of Delta Agent's guides, which every run in the project reads"
	}
	if len(readers) > 0 {
		return "is read by " + strings.Join(readers, ", ")
	}
	// A new group name is listed in the learning capture section of the tasks
	// that keep a named agent's settings, so it is text too.
	if group := store.NormalizeSkillGroup(skill.Group); groups != nil && group != "" && skill.BuiltinKey == "" &&
		!slices.ContainsFunc(groups, func(g string) bool { return strings.EqualFold(g, group) }) {
		return fmt.Sprintf("would add the group %q, which the context of tasks with an agent's settings lists", group)
	}
	return ""
}

// memoryReach says how a memory's text reaches later tasks without their
// naming it (automaticMemories), or "" when it reaches none. readers are as in
// skillReach: a memory a person moved from an agent to the project still
// reaches the schedules that keep it.
func memoryReach(m model.Memory, readers []string) string {
	if m.Archived {
		return ""
	}
	switch m.Scope {
	case model.MemoryScopeGlobal:
		if m.Pinned || m.Importance >= 4 {
			return "is pinned or important, so every task in the project reads it"
		}
	case model.MemoryScopeProfile:
		return "belongs to an archived named agent, whose settings schedules, triggers and follow-ups keep"
	case model.MemoryScopeRepo:
		return "belongs to a repository, whose tasks read it"
	}
	if len(readers) > 0 {
		return "is read by " + strings.Join(readers, ", ")
	}
	return ""
}

// keptReaders names what reads a skill or memory through the settings of an
// archived named agent: the schedules and triggers that keep them, the tasks
// they started, whose follow-ups keep them too, and, for a skill, the agents
// it is attached to.
func (o *Orchestrator) keptReaders(ctx context.Context, id string) ([]string, error) {
	readers, err := o.st.KeptReaders(ctx, id)
	if err != nil {
		return nil, err
	}
	agents, err := o.st.SkillProfileNames(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, name := range agents {
		readers = append(readers, fmt.Sprintf("the follow-ups of agent %q", name))
	}
	return readers, nil
}

// authorizeSkillWrite applies authorizeLibraryReach to an agent's write of a
// skill: before is the stored row (nil on create), after the row it would
// become (nil on delete). The write is checked when either reaches later
// tasks: changing or removing text they read is as much steering as adding
// it.
func (o *Orchestrator) authorizeSkillWrite(ctx context.Context, c Caller, projectID string, before, after *model.Skill) error {
	if !c.Agent {
		return nil
	}
	var readers []string
	reach := ""
	if before != nil {
		var err error
		if readers, err = o.keptReaders(ctx, before.ID); err != nil {
			return err
		}
		reach = skillReach(*before, readers, nil)
	}
	if reach == "" && after != nil {
		var groups []string
		if !after.Archived && after.BuiltinKey == "" && store.NormalizeSkillGroup(after.Group) != "" {
			listed, err := o.projectSkillGroups(ctx, projectID, false)
			if err != nil {
				return err
			}
			groups = append([]string{}, listed...)
		}
		reach = skillReach(*after, readers, groups)
	}
	return o.authorizeLibraryReach(ctx, c, projectID, "skill", reach)
}

// authorizeMemoryWrite is authorizeSkillWrite for a memory.
func (o *Orchestrator) authorizeMemoryWrite(ctx context.Context, c Caller, projectID string, before, after *model.Memory) error {
	if !c.Agent {
		return nil
	}
	var readers []string
	reach := ""
	if before != nil {
		var err error
		if readers, err = o.keptReaders(ctx, before.ID); err != nil {
			return err
		}
		reach = memoryReach(*before, readers)
	}
	if reach == "" && after != nil {
		reach = memoryReach(*after, readers)
	}
	return o.authorizeLibraryReach(ctx, c, projectID, "memory", reach)
}

// Templates are text and settings later tasks take too: an edit is held to
// every mode they reach, not only the row's own, because a template's prompt is
// the brief of the tasks started from it, at a mode its own beats. They are
// held like the skills and memories above.

const templateWhat = "template"

// templateReach is how a template reaches later tasks: the ones started from
// it take its prompt and settings. A new template reaches none until someone
// names it, which is their pick.
const templateReach = "gives its prompt and settings to the tasks started from it"

// authorizeTemplateWrite applies authorizeLibraryReach to an agent's change
// (after set) or delete (after nil) of a template. A new template is not
// checked: no task takes it until someone names it.
func (o *Orchestrator) authorizeTemplateWrite(ctx context.Context, c Caller, before model.Template, after *model.Template) error {
	if !c.Agent || (after != nil && sameTemplate(before, *after)) {
		return nil
	}
	return o.authorizeLibraryReach(ctx, c, before.ProjectID, templateWhat, templateReach)
}

// sameTemplate reports whether two versions of a template give later tasks the
// same text and settings: every field but its timestamps does.
func sameTemplate(a, b model.Template) bool {
	a.CreatedAt, a.UpdatedAt = time.Time{}, time.Time{}
	b.CreatedAt, b.UpdatedAt = time.Time{}, time.Time{}
	return a == b
}
