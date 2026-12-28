package orchestrator

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// The options an agent of Agent mode gives a task it starts: what a person
// picks in the New task dialog. They go into the CreateTaskInput of an ordinary
// start, so what is left out gets the project's default there. check runs the
// checks of that start before anything is made, for a refusal the model can act
// on and a card the person can accept. The person can change them on that card
// (withOptions).
//
// There is no permission mode here: it stays the project's, whatever the
// template says (resolveTaskPermission).

const (
	listTaskOptionsName = "list_task_options"

	// runnerServer and runnerAny are what runner takes beside a runner's id:
	// this server's machine, and a pool, with its labels after a colon.
	runnerServer = "server"
	runnerAny    = "any"
)

type taskOptions struct {
	Template    string   `json:"template,omitempty"`
	Rubric      string   `json:"rubric,omitempty"`
	Skills      []string `json:"skills,omitempty"`
	Memories    []string `json:"memories,omitempty"`
	DependsOn   string   `json:"depends_on,omitempty"`
	Worktree    *bool    `json:"worktree,omitempty"`
	StartBranch string   `json:"start_branch,omitempty"`
	Runner      string   `json:"runner,omitempty"`
}

// optionsField is short on purpose: start_issue and start_task both carry it
// on every turn.
var optionsField = map[string]any{
	"type": "object", "additionalProperties": false,
	"description": "Only what the work needs or the person asked for; the rest follows the project. Ids: " + listTaskOptionsName + " (area tasks).",
	"properties": map[string]any{
		"template":     toolText("Id; its text goes before the brief."),
		"rubric":       toolText("Id."),
		"skills":       toolTexts("Ids."),
		"memories":     toolTexts("Ids."),
		"depends_on":   toolText("Task that must be done first."),
		"worktree":     map[string]any{"type": "boolean", "description": "false: work in the project's own folder."},
		"start_branch": toolText("Existing branch to continue."),
		"runner":       toolText("Id, server, any, or any:label,label."),
	},
}

var listTaskOptionsAction = agentAction{
	name:        listTaskOptionsName,
	area:        areaTasks,
	deferred:    true,
	description: fmt.Sprintf("Lists what the options of %s and %s can name in one project, at most %d of a kind: its rubrics, skills, memories, templates, or the runners a task can run on. Choose one only when it fits the work or the person asked for it.", startIssueName, startTaskName, maxToolList),
	input: toolInput([]string{"project_id", "kind"}, map[string]any{
		"project_id": projectField,
		"kind":       toolEnum("What to list.", "rubrics", "skills", "memories", "templates", "runners"),
		"query":      toolText("Only those that contain this text."),
	}),
	read: readTaskOptions,
}

// fill puts the options into the start of a task.
func (w *taskOptions) fill(in *CreateTaskInput) {
	if w == nil {
		return
	}
	in.TemplateID, in.RubricID, in.SkillIDs, in.MemoryIDs = w.Template, w.Rubric, w.Skills, w.Memories
	in.DependsOn, in.Worktree, in.StartBranch = w.DependsOn, w.Worktree, w.StartBranch
	kind, labels, _ := strings.Cut(w.Runner, ":")
	switch kind {
	case "":
	case runnerServer:
		in.RunnerID = new("")
	case runnerAny:
		in.RunnerPool, in.RunnerLabels = new(true), &[]string{}
		if labels != "" {
			*in.RunnerLabels = strings.Split(labels, ",")
		}
	default:
		in.RunnerID = &w.Runner
	}
}

// brief is what the task gets as its prompt: the template's text, then parts.
func (w *taskOptions) brief(ctx context.Context, o *Orchestrator, project string, parts ...string) (string, error) {
	if w != nil {
		tpl, err := o.taskTemplate(ctx, w.Template, project)
		if err != nil {
			return "", err
		}
		if tpl != nil {
			parts = append([]string{tpl.Prompt}, parts...)
		}
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(givenRefs(parts...), "\n\n"), nil
}

// clean is w as it is stored and shown, nil when it asks for nothing.
func (w *taskOptions) clean() *taskOptions {
	if w == nil {
		return nil
	}
	out := &taskOptions{Template: strings.TrimSpace(w.Template), Rubric: strings.TrimSpace(w.Rubric), Skills: dedupeIDs(w.Skills), Memories: dedupeIDs(w.Memories),
		DependsOn: strings.TrimSpace(w.DependsOn), Worktree: w.Worktree, StartBranch: strings.TrimSpace(w.StartBranch), Runner: strings.TrimSpace(w.Runner)}
	if b, err := json.Marshal(out); err == nil && string(b) == "{}" {
		return nil
	}
	return out
}

// check says why a task of project cannot have these options, nil when it can.
// iss is the issue it starts, nil for none.
func (w *taskOptions) check(ctx context.Context, o *Orchestrator, p *actionPerson, project *model.Project, iss *model.Issue) error {
	if w == nil {
		return nil
	}
	if kind, labels, more := strings.Cut(w.Runner, ":"); more && (kind == runnerServer || kind == runnerAny && strings.TrimSpace(labels) == "") {
		return fmt.Errorf("%w: runner is a runner's id, %s, %s, or %s: with labels", ErrInvalid, runnerServer, runnerAny, runnerAny)
	}
	if w.Rubric != "" || len(w.Skills) > 0 || len(w.Memories) > 0 {
		if !o.moduleOn(ctx, project.ID, modules.Library) {
			return &ModuleOffError{Module: modules.Library}
		}
	}
	if _, err := o.resolveTaskRubric(ctx, project.ID, w.Rubric, nil); err != nil {
		return err
	}
	if _, err := o.explicitSkills(ctx, project.ID, w.Skills); err != nil {
		return err
	}
	if _, err := o.explicitMemories(ctx, project.ID, w.Memories); err != nil {
		return err
	}
	tpl, err := o.taskTemplate(ctx, w.Template, project.ID)
	if err != nil {
		return err
	}
	if w.DependsOn != "" {
		if err := o.mayWaitFor(ctx, p, w.DependsOn, project, iss); err != nil {
			return err
		}
	}
	if tpl != nil || w.Runner != "" || w.StartBranch != "" || w.Worktree != nil {
		in := CreateTaskInput{caller: p.caller(project)}
		w.fill(&in)
		pl, repo, err := o.taskRepo(ctx, in, project, tpl)
		if err != nil {
			return err
		}
		if err := o.mayRunIn(ctx, w, project, pl, repo); err != nil {
			return err
		}
	}
	return nil
}

// mayRunIn checks the branch and the worktree of a task placed at pl.
func (o *Orchestrator) mayRunIn(ctx context.Context, w *taskOptions, project *model.Project, pl placement, repo string) error {
	if w.StartBranch != "" {
		if w.Worktree != nil && !*w.Worktree {
			return fmt.Errorf("%w: a task goes on with a branch only in a worktree; leave out worktree or start_branch", ErrInvalid)
		}
		if pl.pool {
			return fmt.Errorf("%w: a branch is on one machine; name that runner, or %s, instead of any runner", ErrInvalid, runnerServer)
		}
		_, _, _, err := o.placedStartTarget(ctx, project.ID, pl, repo, w.StartBranch, "")
		return err
	}
	if w.Worktree != nil && *w.Worktree && !o.placedWorktree(ctx, pl, repo) {
		return conflict("a task of this project cannot have its own worktree: worktrees are off, or its folder is no git repository with a commit")
	}
	return nil
}

// mayWaitFor checks the task that a new one waits for. One out of reach reads
// as one that does not exist. A new task cannot be waited for yet, but its
// issue can: work on ABC-1 that waits for work on ABC-2 never starts when ABC-2
// is itself blocked by ABC-1.
func (o *Orchestrator) mayWaitFor(ctx context.Context, p *actionPerson, dep string, project *model.Project, iss *model.Issue) error {
	if _, _, err := p.task(ctx, o, dep); err != nil {
		return err
	}
	if err := o.checkDependency(ctx, "", dep, project.ID); err != nil {
		return err
	}
	if iss == nil {
		return nil
	}
	for i := 0; dep != "" && i < maxDependencyWalk; i++ {
		task, err := o.st.GetTask(ctx, dep)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if task.Status == model.TaskDone {
			return nil // nothing waits for it, or for what it waited for
		}
		if task.IssueID != "" && task.IssueID != iss.ID {
			blocked, err := o.waitsForIssue(ctx, task.IssueID, iss.ID)
			if err != nil {
				return err
			}
			if blocked != "" {
				return fmt.Errorf("%w: task %s is work on %s, which waits for %s itself: they would wait for each other", ErrInvalid, task.ID, blocked, iss.Identifier)
			}
		}
		dep = task.DependsOn
	}
	return nil
}

// waitsForIssue is the identifier of the issue from when an open issue that
// blocks it, or one that blocks that, is the issue on; else "".
func (o *Orchestrator) waitsForIssue(ctx context.Context, from, on string) (string, error) {
	first := ""
	seen, next := map[string]bool{from: true}, []string{from}
	for i := 0; len(next) > 0 && i < maxDependencyWalk; i++ {
		iss, err := o.st.GetIssue(ctx, next[0])
		next = next[1:]
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", err
		}
		first = cmp.Or(first, iss.Identifier)
		if iss.Status.Closed() {
			continue
		}
		for _, id := range iss.BlockedBy {
			if id == on {
				return first, nil
			}
			if !seen[id] {
				seen[id] = true
				next = append(next, id)
			}
		}
	}
	return "", nil
}

// --- on the card -------------------------------------------------------------------

// withOptions is the input of a start with the options that the person chose on
// its card instead of the agent's. Null or {} takes them all off.
func withOptions(act model.AgentAction, chosen json.RawMessage) (json.RawMessage, error) {
	if act.Name != startIssueName && act.Name != startTaskName {
		return nil, fmt.Errorf("%w: this action has no options to change", ErrInvalid)
	}
	var options *taskOptions
	if err := decodeAction(chosen, &options); err != nil {
		return nil, err
	}
	var in map[string]any
	if err := json.Unmarshal(act.Input, &in); err != nil {
		return nil, err
	}
	in["options"] = options
	return json.Marshal(in)
}

// optionsOf are the options in the input of a start, nil when it has none.
func optionsOf(act model.AgentAction) *taskOptions {
	if act.Name != startIssueName && act.Name != startTaskName {
		return nil
	}
	var in struct {
		Options *taskOptions `json:"options"`
	}
	if json.Unmarshal(act.Input, &in) != nil {
		return nil
	}
	return in.Options
}

// sameOptions reports whether two starts ask for the same options.
func sameOptions(a, b *taskOptions) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}

// optionNames says what the ids in the options of a start are called now. One
// that is gone, or of another project, has no name.
func (o *Orchestrator) optionNames(ctx context.Context, act model.AgentAction) map[string]string {
	w := optionsOf(act)
	if w == nil {
		return nil
	}
	names := map[string]string{}
	add := func(id, project, name string) {
		if project == act.ProjectID {
			names[id] = name
		}
	}
	if w.Template != "" {
		if tpl, err := o.st.GetTemplate(ctx, w.Template); err == nil {
			add(tpl.ID, tpl.ProjectID, tpl.Name)
		}
	}
	if w.Rubric != "" {
		if rubric, err := o.st.GetRubric(ctx, w.Rubric); err == nil {
			add(rubric.ID, rubric.ProjectID, rubric.Name)
		}
	}
	for _, id := range w.Skills {
		if skill, err := o.st.GetSkill(ctx, id); err == nil {
			add(id, skill.ProjectID, skill.Name)
		}
	}
	for _, id := range w.Memories {
		if memory, err := o.st.GetMemory(ctx, id); err == nil {
			add(id, memory.ProjectID, truncate(strings.Join(strings.Fields(memory.Content), " "), 120))
		}
	}
	if w.DependsOn != "" {
		if task, err := o.st.GetTask(ctx, w.DependsOn); err == nil && task != nil {
			add(task.ID, task.ProjectID, task.Title)
		}
	}
	if kind, _, _ := strings.Cut(w.Runner, ":"); kind != "" && kind != runnerServer && kind != runnerAny {
		if runner, err := o.st.GetRunner(ctx, w.Runner); err == nil {
			names[w.Runner] = runner.Name
		}
	}
	return names
}

// --- looking them up ---------------------------------------------------------------

type toolOption struct {
	ID          string   `json:"id"`
	Name        string   `json:"name,omitempty"`
	Description string   `json:"description,omitempty"`
	Text        string   `json:"text,omitempty"`
	Criteria    []string `json:"criteria,omitempty"`
	// Worktree is what a template says; a task without one gets a worktree.
	Worktree *bool `json:"worktree,omitempty"`
	// Of a runner.
	Labels    []string `json:"labels,omitempty"`
	Agents    []string `json:"agents,omitempty"`
	Connected *bool    `json:"connected,omitempty"`
}

func readTaskOptions(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
		Kind      string `json:"kind"`
		Query     string `json:"query"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	project, err := p.project(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	if slices.Contains([]string{"rubrics", "skills", "memories"}, in.Kind) && !o.moduleOn(ctx, project.ID, modules.Library) {
		return nil, &ModuleOffError{Module: modules.Library}
	}
	var items []toolOption
	switch in.Kind {
	case "rubrics":
		rubrics, err := o.ListRubrics(ctx, project.ID, false, in.Query)
		if err != nil {
			return nil, err
		}
		for _, r := range rubrics {
			items = append(items, toolOption{ID: r.ID, Name: r.Name, Description: r.Description, Criteria: r.Criteria})
		}
	case "skills":
		skills, err := o.ListSkills(ctx, project.ID, false, in.Query)
		if err != nil {
			return nil, err
		}
		for _, s := range skills {
			items = append(items, toolOption{ID: s.ID, Name: s.Name, Description: s.Description, Text: s.WhenToUse})
		}
	case "memories":
		memories, err := o.ListMemories(ctx, store.MemoryFilter{ProjectID: project.ID, Query: in.Query})
		if err != nil {
			return nil, err
		}
		for _, m := range memories {
			items = append(items, toolOption{ID: m.ID, Text: m.Content, Description: m.WhenToUse})
		}
	case "templates":
		templates, err := o.ListTemplates(ctx, project.ID)
		if err != nil {
			return nil, err
		}
		for _, tpl := range templates {
			items = append(items, toolOption{ID: tpl.ID, Name: tpl.Name, Text: tpl.Prompt, Worktree: new(tpl.Worktree)})
		}
		items = matching(items, in.Query)
	case "runners":
		runners, err := o.ListRunners(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range runners {
			items = append(items, runnerOption(r, mask))
		}
		items = matching(items, in.Query)
	default:
		return nil, fmt.Errorf("%w: kind must be rubrics, skills, memories, templates or runners", ErrInvalid)
	}
	type answer struct {
		sourceList[toolOption]
		// Default is where a task of the project runs when runner is left out.
		Default string `json:"default_runner,omitempty"`
	}
	return fitted(func(text int) any {
		shown := slices.Clone(items[:min(len(items), maxToolList)])
		for i := range shown {
			item := &shown[i]
			item.Name, item.Description = truncate(mask.Mask(item.Name), 200), clipText(mask.Mask(item.Description), min(text/10, 300))
			item.Text = clipText(mask.Mask(item.Text), text/10)
			criteria := make([]string, len(item.Criteria))
			for j, c := range item.Criteria {
				criteria[j] = clipText(mask.Mask(c), text/50)
			}
			item.Criteria = criteria
			if text == 0 {
				item.Description, item.Text, item.Criteria = "", "", nil
			}
		}
		out := answer{sourceList: listOf(shown, len(items), maxToolList)}
		if in.Kind == "runners" {
			out.Default = defaultRunner(project)
		}
		return out
	})
}

// runnerOption is what list_task_options and list_runners both say of a runner:
// not its host name, its folders or its address.
func runnerOption(r model.Runner, mask *secretMasker) toolOption {
	out := toolOption{ID: r.ID, Name: mask.Mask(r.Name), Agents: r.Agents, Connected: new(r.Connected)}
	for _, label := range r.Labels {
		out.Labels = append(out.Labels, mask.Mask(label))
	}
	return out
}

// matching keeps the items whose name or text contains query, for the kinds
// that have no search of their own.
func matching(items []toolOption, query string) []toolOption {
	query = strings.ToLower(strings.TrimSpace(query))
	return slices.DeleteFunc(items, func(it toolOption) bool {
		return !strings.Contains(strings.ToLower(it.Name+"\n"+it.Text+"\n"+strings.Join(it.Labels, "\n")), query)
	})
}

// defaultRunner is where a project's tasks run, as the runner option says it.
func defaultRunner(project *model.Project) string {
	switch {
	case project.RunnerPool && len(project.RunnerLabels) > 0:
		return runnerAny + ":" + strings.Join(project.RunnerLabels, ",")
	case project.RunnerPool:
		return runnerAny
	}
	return cmp.Or(project.RunnerID, runnerServer)
}
