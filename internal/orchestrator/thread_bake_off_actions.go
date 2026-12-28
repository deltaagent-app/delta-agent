package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Bake-offs for an agent of Agent mode: create one, read its comparison and
// propose what to keep. The engine is bake_off.go.
//
//   - create_bake_off resolves what runs each contender when it is asked, so
//     that the card says how many tasks start and on which subscriptions, and
//     accepting starts exactly those. It follows the ordinary rules, with the
//     agent's limits counting every contender.
//   - keep_bake_off is always a card, on every level and with every setting:
//     it stops the other contenders and deletes their folders. The card shows
//     the contenders as they are; accepting keeps one only while they still
//     are so, else it shows them again.
//   - The thread hears once when every contender has settled
//     (thread_follow_ups.go, noteReadyBakeOffs).

const (
	getBakeOffName    = "get_bake_off"
	createBakeOffName = "create_bake_off"
	keepBakeOffName   = "keep_bake_off"

	maxBakeOffReason = 2000
)

var bakeOffField = toolText("The bake-off's id, from create_bake_off or get_bake_off.")

var getBakeOffAction = agentAction{
	name: getBakeOffName,
	area: areaBakeOffs,
	description: "Reads bake-offs: the same brief given to several agents or models. With bake_off_id it compares the contenders: how each ended, its cost, time, size of its changes and the project's checks. " +
		"Without it, with project_id, it lists the project's bake-offs. Set results when you have to judge the work itself, as for a recommendation: each contender's final reply and changed files come with it. That is text of the tasks' agents, so from then on every change waits for the person.",
	input: toolInput([]string{}, map[string]any{
		"bake_off_id": bakeOffField,
		"project_id":  toolText("List the bake-offs of this project."),
		"results":     map[string]any{"type": "boolean", "description": "Also each contender's final reply and changed files."},
	}),
	read:       readBakeOffs,
	taskOutput: wantsBakeOffResults,
}

var createBakeOffAction = agentAction{
	name: createBakeOffName,
	area: areaBakeOffs,
	description: fmt.Sprintf("Gives one brief to %d or %d agents or models at once, each as a task in a worktree of its own, so that the person can compare the results and keep the best. ", minBakeOffContenders, maxBakeOffContenders) +
		"Only when the person asks for a bake-off or to compare agents or models: it starts several tasks and costs as much as all of them. " +
		"Each contender needs something that sets it apart: name what the person named, and where they left the choice to you, name different subscriptions or models (get_limits lists the subscriptions). What you leave out Delta Agent chooses from the difficulty. " +
		"You hear in this conversation when every contender has finished.",
	input: toolInput([]string{"project_id", "title", "brief", "difficulty", "reason", "contenders"}, map[string]any{
		"project_id": projectField,
		"title":      toolText("One line that says what has to be done."),
		"brief":      toolText("Everything a contender has to know, in Markdown, as for start_task. Every contender gets the same brief and cannot read this conversation."),
		"issue":      toolText("The issue the work is for, such as ABC-12. Its description comes before the brief."),
		"difficulty": difficultyField,
		"reason":     reasonField,
		"contenders": map[string]any{
			"type": "array", "minItems": minBakeOffContenders, "maxItems": maxBakeOffContenders,
			"description": "What runs each contender. No two may come to the same model and effort, unless the person named a different subscription for each.",
			"items": toolInput([]string{}, map[string]any{
				"subscription": toolText("A subscription or Claude account, by its name."),
				"model":        toolText("A model, such as Opus 5.6 or claude-opus."),
				"effort":       toolText("An effort, such as high."),
			}),
		},
	}),
	plan: planCreateBakeOff, made: madeBakeOff, starts: true, many: true, targets: bakeOffIDFor, stands: bakeOffOpen,
}

var keepBakeOffAction = agentAction{
	name: keepBakeOffName,
	area: areaBakeOffs,
	description: "Recommends which contender of a bake-off to keep, or to close it without a winner. The person always gets a card with your reason, whatever your level, and nothing happens before they accept it. " +
		"Keeping one stops the other contenders and deletes their worktree folders, with what was not committed there; their branches stay. Read the comparison with get_bake_off and results first.",
	input: toolInput([]string{"bake_off_id", "reason"}, map[string]any{
		"bake_off_id": bakeOffField,
		"task_id":     toolText("The contender to keep, by its task id. Leave it out with close."),
		"close":       map[string]any{"type": "boolean", "description": "Close without keeping any contender."},
		"merge":       map[string]any{"type": "boolean", "description": "Also merge the kept contender's branch into the project's checkout now. Without it the branch waits for a merge or a pull request."},
		"reason":      toolText("Your recommendation: why this one, and what speaks against the others, in a few sentences. The person reads it on the card."),
	}),
	plan: planKeepBakeOff, made: madeKeepBakeOff, repeats: true,
}

// bakeOffIDFor is the id of the bake-off that a create_bake_off action makes.
func bakeOffIDFor(action string) string { return idFor("bko", action) }

// bakeOffAsked is what a later turn is told of a bake-off it asked for.
func bakeOffAsked(a model.AgentAction) any {
	if a.Name == createBakeOffName {
		return struct {
			BakeOff string `json:"bake_off_id,omitempty"`
		}{a.TargetID}
	}
	var in keepBakeOffInput
	if json.Unmarshal(a.Input, &in) != nil {
		return nil
	}
	return struct {
		BakeOff string `json:"bake_off_id"`
		Keep    string `json:"task_id,omitempty"`
		Close   bool   `json:"close,omitempty"`
		Merge   bool   `json:"merge,omitempty"`
	}{in.BakeOffID, in.TaskID, in.Close, in.Merge}
}

// --- reading ---------------------------------------------------------------------

type getBakeOffInput struct {
	BakeOffID string `json:"bake_off_id"`
	ProjectID string `json:"project_id"`
	Results   bool   `json:"results"`
}

func wantsBakeOffResults(input json.RawMessage) bool {
	var in getBakeOffInput
	return json.Unmarshal(input, &in) == nil && in.Results && strings.TrimSpace(in.BakeOffID) != ""
}

// bakeOff is one in a project that the person and the agent both reach. One
// out of reach reads as one that does not exist.
func (p *actionPerson) bakeOff(ctx context.Context, o *Orchestrator, id string) (*model.BakeOff, *model.Project, error) {
	id = strings.TrimSpace(id)
	missing := fmt.Errorf("%w: bake-off %s", ErrNotFound, truncate(id, 80))
	b, err := o.st.GetBakeOff(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && b.ProjectID == "" {
		return nil, nil, missing
	}
	if err != nil {
		return nil, nil, err
	}
	project, err := p.project(ctx, o, b.ProjectID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, missing
	}
	return b, project, err
}

// bakeOffFacts is one contender as get_bake_off tells of it.
type bakeOffFacts struct {
	Task      string  `json:"task_id,omitempty"`
	Name      string  `json:"name"`
	Status    string  `json:"status,omitempty"`
	Cost      float64 `json:"cost_usd,omitempty"`
	Output    int64   `json:"output_tokens,omitempty"`
	Active    int64   `json:"active_seconds,omitempty"`
	Wall      int64   `json:"wall_seconds,omitempty"`
	Files     *int    `json:"changed_files,omitempty"`
	Additions int     `json:"additions,omitempty"`
	Deletions int     `json:"deletions,omitempty"`
	NoDiff    string  `json:"no_changes_because,omitempty"`
	// Checks counts the project's checks of this task by how they ended.
	Checks *taskNewsChecks `json:"checks,omitempty"`
	// Paths and Reply are the task agent's own, with results only.
	Paths []string `json:"files,omitempty"`
	Reply string   `json:"final_reply,omitempty"`
}

func readBakeOffs(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in getBakeOffInput
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.BakeOffID) == "" {
		return o.listBakeOffsFor(ctx, p, in.ProjectID)
	}
	b, project, err := p.bakeOff(ctx, o, in.BakeOffID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	view, err := o.GetBakeOff(ctx, b.ID)
	if err != nil {
		return nil, err
	}
	progress, _, err := o.bakeOffStanding(ctx, *b)
	if err != nil {
		return nil, err
	}
	contenders := make([]bakeOffFacts, len(view.Contenders))
	for i, c := range view.Contenders {
		f := &contenders[i]
		f.Name = mask.Mask(c.Label)
		if c.Task == nil {
			continue
		}
		f.Task, f.Status = c.TaskID, string(c.Task.Status)
		f.Cost, f.Output = c.Usage.CostUSD, c.Usage.Output
		f.Active, f.Wall = c.Durations.ActiveSeconds, c.Durations.WallSeconds
		f.NoDiff = mask.Mask(c.DiffError)
		if d := c.Diff; d != nil {
			n := len(d.Files)
			f.Files, f.Additions, f.Deletions = &n, d.Additions, d.Deletions
		}
		checks, _, err := o.taskChecks(ctx, c.Task.Task)
		if err != nil {
			return nil, err
		}
		f.Checks = countChecks(checks)
	}
	return fitted(func(text int) any {
		out := slices.Clone(contenders)
		for i, c := range view.Contenders {
			if !in.Results || c.Task == nil {
				continue
			}
			out[i].Reply = clipText(mask.Mask(c.FinalReply), text/len(out))
			if d := c.Diff; d != nil {
				for _, file := range d.Files[:min(len(d.Files), maxToolList)] {
					out[i].Paths = append(out[i].Paths, truncate(mask.Mask(file.Path), 200))
				}
			}
		}
		answer := struct {
			ID         string         `json:"bake_off_id"`
			Title      string         `json:"title"`
			Project    string         `json:"project"`
			State      string         `json:"state"`
			Kept       string         `json:"kept_task_id,omitempty"`
			Screen     string         `json:"screen"`
			Contenders []bakeOffFacts `json:"contenders"`
		}{b.ID, truncate(mask.Mask(b.Title), 200), project.Name, string(progress.State), b.KeptTaskID, bakeOffPath(b.ID), out}
		return answer
	})
}

// bakeOffStanding is where one bake-off stands, with its contender tasks.
func (o *Orchestrator) bakeOffStanding(ctx context.Context, b model.BakeOff) (model.BakeOffProgress, []model.Task, error) {
	tasks, accounts, err := o.bakeOffTasks(ctx, []model.BakeOff{b})
	if err != nil {
		return model.BakeOffProgress{}, nil, err
	}
	return bakeOffProgress(b, tasks[b.ID], accounts), tasks[b.ID], nil
}

func (o *Orchestrator) listBakeOffsFor(ctx context.Context, p *actionPerson, projectID string) (any, error) {
	project, err := p.project(ctx, o, projectID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	list, err := o.ListBakeOffs(ctx, project.ID, maxToolList+1)
	if err != nil {
		return nil, err
	}
	type row struct {
		ID         string   `json:"bake_off_id"`
		Title      string   `json:"title"`
		State      string   `json:"state"`
		Contenders []string `json:"contenders"`
	}
	out := make([]row, 0, len(list))
	for _, b := range list[:min(len(list), maxToolList)] {
		r := row{ID: b.ID, Title: truncate(mask.Mask(b.Title), 200), State: string(b.State)}
		for _, c := range b.Contenders {
			r.Contenders = append(r.Contenders, mask.Mask(c.Label)+": "+nonEmpty(string(c.Status), "deleted"))
		}
		out = append(out, r)
	}
	return listOf(out, len(list), maxToolList), nil
}

func countChecks(checks []model.CheckRun) *taskNewsChecks {
	if len(checks) == 0 {
		return nil
	}
	n := &taskNewsChecks{}
	for _, c := range checks {
		switch {
		case c.Status == model.CheckPassed:
			n.Passed++
		case c.Status.Failing():
			n.Failed++
		default:
			n.Other++
		}
	}
	return n
}

// --- creating --------------------------------------------------------------------

// bakeOffRuns is what runs one contender, as Delta Agent resolved it.
type bakeOffRuns struct {
	AgentKind string `json:"agent_kind"`
	Account   string `json:"agent_account"`
	Model     string `json:"agent_model"`
	Effort    string `json:"agent_effort"`
	// Subscription and ModelName are what the card calls them.
	Subscription string `json:"subscription"`
	ModelName    string `json:"model_name,omitempty"`
}

type createBakeOffInput struct {
	ProjectID  string        `json:"project_id"`
	Title      string        `json:"title"`
	Brief      string        `json:"brief"`
	Issue      string        `json:"issue,omitempty"`
	Difficulty string        `json:"difficulty"`
	Reason     string        `json:"reason"`
	Contenders []startNaming `json:"contenders"`
	// Runs and BakeOffID are Delta Agent's: what each contender runs on, and
	// the bake-off once it was made.
	Runs      []bakeOffRuns `json:"runs,omitempty"`
	BakeOffID string        `json:"bake_off_id,omitempty"`
}

func planCreateBakeOff(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in createBakeOffInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	if !p.accepting {
		in.Runs, in.BakeOffID = nil, ""
	}
	project, err := p.changeProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	if !o.moduleOn(ctx, project.ID, modules.BakeOffs) {
		return plan, &ModuleOffError{Module: modules.BakeOffs}
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	in.ProjectID = project.ID
	in.Title = strings.Join(strings.Fields(mask.Mask(in.Title)), " ")
	if in.Title == "" {
		return plan, fmt.Errorf("%w: title is required", ErrInvalid)
	}
	if n := len([]rune(in.Title)); n > maxTaskTitle {
		return plan, fmt.Errorf("%w: the title has %d characters; at most %d", ErrInvalid, n, maxTaskTitle)
	}
	if in.Brief, err = taskText(mask, in.Brief); err != nil {
		return plan, err
	}
	if in.Brief == "" {
		return plan, fmt.Errorf("%w: brief is required: a contender knows nothing but its brief", ErrInvalid)
	}
	if err := noThreadLink(in.Title); err != nil {
		return plan, err
	}
	if n := len(in.Contenders); n < minBakeOffContenders || n > maxBakeOffContenders {
		return plan, fmt.Errorf("%w: a bake-off needs %d or %d contenders, got %d", ErrInvalid, minBakeOffContenders, maxBakeOffContenders, n)
	}
	if o.wt == nil {
		return plan, conflict("a bake-off runs each contender in its own git worktree, and this server has no worktree root ([git] worktree_root)")
	}
	caller := p.caller(project)
	prompt, issueID := in.Brief, ""
	if in.Issue = strings.TrimSpace(in.Issue); in.Issue != "" {
		if _, err := p.changeIssueProject(ctx, o, project.ID); err != nil {
			return plan, err
		}
		iss, err := o.resolveIssue(ctx, project.ID, in.Issue)
		if err != nil {
			return plan, err
		}
		if err := authorizeIssueStart(caller, iss); err != nil {
			return plan, err
		}
		in.Issue, issueID = iss.Identifier, iss.ID
		prompt = nonEmpty(strings.TrimSpace(iss.Description), iss.Title) + "\n\n" + in.Brief
	}
	switch _, err := worktree.HeadCommit(ctx, project.Path); {
	case errors.Is(err, worktree.ErrNotRepository), errors.Is(err, worktree.ErrNoCommit):
		return plan, conflict("a bake-off runs each contender in its own git worktree, and the folder of %s is not a git repository with a commit", project.Name)
	case err != nil:
		return plan, err
	}

	var spared []string
	if in.Runs == nil {
		var held bool
		if in.Runs, spared, held, err = o.resolveContenders(ctx, p, project, mask, caller, &in, prompt); err != nil {
			return plan, err
		}
		if held {
			plan.limit = model.ApprovalKeptFree
		}
	}
	plan.project, plan.title, plan.input = project.ID, in.Title, in
	plan.spared = &spared
	want := sameBakeOff(in)
	plan.same = func(act model.AgentAction, thisTurn bool) bool {
		var before createBakeOffInput
		return json.Unmarshal(act.Input, &before) == nil && sameBakeOff(before) == want &&
			(thisTurn || act.State != model.ActionDone)
	}
	if limit, err := p.limitReachedFor(ctx, o, "", len(in.Runs)); err != nil {
		return plan, err
	} else if limit != "" {
		plan.limit = limit
	}
	runs := in.Runs
	plan.run = func(ctx context.Context, id string) (string, error) {
		made := bakeOffIDFor(id)
		if _, err := o.st.GetBakeOff(ctx, made); err == nil {
			return made, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		create := CreateBakeOffInput{
			id: made, Title: in.Title, Prompt: prompt, ProjectID: project.ID, IssueID: issueID, Autostart: new(true),
		}
		for _, r := range runs {
			if err := p.keepsFree(ctx, o, model.Task{ProjectID: project.ID, AgentKind: r.AgentKind, AgentAccount: r.Account, AgentModel: r.Model}); err != nil {
				return "", err
			}
			create.Contenders = append(create.Contenders, BakeOffContenderInput{
				AgentKind: r.AgentKind, AgentAccount: &r.Account, AgentModel: &r.Model, AgentEffort: &r.Effort,
			})
		}
		// The card links to the bake-off: its input says which.
		shown := in
		shown.BakeOffID = made
		b, err := json.Marshal(shown)
		if err != nil {
			return "", err
		}
		if err := o.st.SetAgentActionInput(ctx, p.owner, p.thread, id, b); err != nil {
			return "", err
		}
		if _, err := o.CreateBakeOffAs(ctx, caller, create); err != nil {
			// A failure after it was stored is no failure to make it.
			if _, stored := o.st.GetBakeOff(ctx, made); stored != nil {
				return "", err
			}
		}
		return made, nil
	}
	return plan, nil
}

// sameBakeOff is what makes two requests for a bake-off the same one: not the
// accounts Delta Agent chose, which can move between two calls.
func sameBakeOff(in createBakeOffInput) string {
	b, _ := json.Marshal([]any{in.ProjectID, in.Title, in.Brief, in.Issue, in.Contenders})
	return string(b)
}

// resolveContenders chooses what runs each contender, as a start_task does for
// one. Each choice counts the ones before it. held reports that one of them
// needs what the person keeps free of their subscriptions. It normalizes
// in's difficulty, reason and names.
func (o *Orchestrator) resolveContenders(ctx context.Context, p *actionPerson, project *model.Project, mask *secretMasker, caller Caller, in *createBakeOffInput, prompt string) (runs []bakeOffRuns, spared []string, held bool, err error) {
	var releases []func()
	defer func() {
		for _, release := range releases {
			release()
		}
	}()
	prefs, err := o.EffectivePreferences(ctx, p.owner, in.ProjectID, p.agentID())
	if err != nil {
		return nil, nil, false, err
	}
	difficulty, reason := in.Difficulty, in.Reason
	for i, named := range in.Contenders {
		asked := startChoice{Difficulty: difficulty, Reason: reason, Named: &named}
		shown, req, err := asked.request(ctx, o, p, project, nil, false, mask)
		if err != nil {
			return nil, nil, false, fmt.Errorf("contender %d: %w", i+1, err)
		}
		create := CreateTaskInput{ProjectID: in.ProjectID, Prompt: prompt, Choose: &req}
		out, release, err := o.settleChoice(ctx, caller, create)
		if errors.Is(err, errKeptFree) {
			held, req.KeepFree = true, 0
			out, release, err = o.settleChoice(ctx, caller, create)
		}
		if err != nil {
			return nil, nil, false, fmt.Errorf("contender %d: %w", i+1, err)
		}
		releases = append(releases, release)
		c := out.choice
		// Two that differ only in the account Delta Agent picked compare
		// nothing: the accounts count when the person named both.
		for j, r := range runs {
			apart := r.Account != c.AgentAccount && named.Subscription != "" && in.Contenders[j].Subscription != ""
			if r.AgentKind == c.AgentKind && r.Model == c.AgentModel && r.Effort == c.AgentEffort && !apart {
				return nil, nil, false, fmt.Errorf("%w: contenders %d and %d would both run %s with the same effort; name a different model or effort, or for each the subscription the person named",
					ErrInvalid, j+1, i+1, c.ModelLabel)
			}
		}
		runs = append(runs, bakeOffRuns{AgentKind: c.AgentKind, Account: c.AgentAccount, Model: c.AgentModel, Effort: c.AgentEffort,
			Subscription: prefs.planLabel(c.Subscription), ModelName: c.ModelLabel})
		for _, s := range *req.Spared {
			if !slices.Contains(spared, s) {
				spared = append(spared, s)
			}
		}
		in.Difficulty, in.Reason = shown.Difficulty, shown.Reason
		in.Contenders[i] = startNaming{}
		if shown.Named != nil {
			in.Contenders[i] = *shown.Named
		}
	}
	return runs, spared, held, nil
}

func madeBakeOff(ctx context.Context, o *Orchestrator, _, _, action string) (string, error) {
	b, err := o.st.GetBakeOff(ctx, bakeOffIDFor(action))
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return b.ID, nil
}

// bakeOffOpen reports whether what a create_bake_off made is still undecided.
func bakeOffOpen(ctx context.Context, o *Orchestrator, act model.AgentAction) (bool, error) {
	b, err := o.st.GetBakeOff(ctx, act.TargetID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil && b.Decision == nil, err
}

// --- keeping ---------------------------------------------------------------------

// keptContender is one contender as the card of a keep_bake_off shows it:
// accepting keeps one only while all of them are still so.
type keptContender struct {
	Task      string `json:"task_id"`
	Name      string `json:"name"`
	Status    string `json:"status,omitempty"`
	Files     int    `json:"changed_files"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

type keepBakeOffInput struct {
	BakeOffID string `json:"bake_off_id"`
	TaskID    string `json:"task_id,omitempty"`
	Close     bool   `json:"close,omitempty"`
	Merge     bool   `json:"merge,omitempty"`
	Reason    string `json:"reason"`
	// Shown is Delta Agent's.
	Shown []keptContender `json:"shown,omitempty"`
}

func planKeepBakeOff(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in keepBakeOffInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	b, _, err := p.bakeOff(ctx, o, in.BakeOffID)
	if err != nil {
		return plan, err
	}
	project, err := p.changeProject(ctx, o, b.ProjectID)
	if err != nil {
		return plan, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return plan, err
	}
	in.BakeOffID, in.TaskID = b.ID, strings.TrimSpace(in.TaskID)
	in.Reason = strings.TrimSpace(mask.Mask(in.Reason))
	switch {
	case in.Reason == "":
		return plan, fmt.Errorf("%w: reason is required: say why you recommend this", ErrInvalid)
	case len([]rune(in.Reason)) > maxBakeOffReason:
		return plan, fmt.Errorf("%w: reason is at most %d characters", ErrInvalid, maxBakeOffReason)
	case in.Close && (in.TaskID != "" || in.Merge):
		return plan, fmt.Errorf("%w: a close cannot name a contender or merge", ErrInvalid)
	case !in.Close && in.TaskID == "":
		return plan, fmt.Errorf("%w: name the contender to keep with task_id, or set close", ErrInvalid)
	case !in.Close && !slices.Contains(b.TaskIDs, in.TaskID):
		return plan, fmt.Errorf("%w: task %s is not a contender of this bake-off", ErrInvalid, truncate(in.TaskID, 80))
	case b.Decision != nil:
		return plan, conflict("this bake-off is decided already")
	}
	view, err := o.GetBakeOff(ctx, b.ID)
	if err != nil {
		return plan, err
	}
	in.Shown = nil
	for _, c := range view.Contenders {
		s := keptContender{Task: c.TaskID, Name: mask.Mask(c.Label)}
		if c.Task != nil {
			s.Status = string(c.Task.Status)
		}
		if d := c.Diff; d != nil {
			s.Files, s.Additions, s.Deletions = len(d.Files), d.Additions, d.Deletions
		}
		if c.TaskID == in.TaskID {
			switch {
			case c.Task == nil:
				return plan, conflict("that contender was deleted, so there is nothing to keep")
			case c.Task.Status == model.TaskQueued:
				return plan, conflict("that contender has not started, so there is nothing to keep")
			}
		}
		in.Shown = append(in.Shown, s)
	}
	plan.project, plan.title, plan.input = project.ID, truncate(mask.Mask(b.Title), maxTaskTitle), in
	plan.asks = model.ApprovalBakeOffChoice
	plan.run = func(ctx context.Context, id string) (string, error) {
		was, err := acceptedInput[keepBakeOffInput](ctx, o, p, id)
		if err != nil {
			return "", err
		}
		if !reflect.DeepEqual(was.Shown, in.Shown) {
			return "", &cardRenewed{input: in, reason: "the contenders have changed since you were asked: look at them again"}
		}
		if _, err := o.KeepBakeOff(ctx, b.ID, KeepBakeOffInput{TaskID: in.TaskID, Merge: in.Merge, Close: in.Close}); err != nil {
			return "", err
		}
		return b.ID, nil
	}
	return plan, nil
}

func madeKeepBakeOff(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	in, err := storedInput[keepBakeOffInput](ctx, o, owner, thread, id)
	if err != nil {
		return "", err
	}
	b, err := o.st.GetBakeOff(ctx, in.BakeOffID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil || b.Decision == nil || b.Decision.Closed != in.Close || b.Decision.TaskID != in.TaskID {
		return "", err
	}
	return b.ID, nil
}
