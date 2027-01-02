package orchestrator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Plans: in a conversation an agent drafts a parent issue with ordered
// sub-issues (draft_plan, revise_plan). The person edits it as an outline and
// approves it once (thread_plan_approval.go); its work can then start by
// itself (thread_plan_starts.go).
//
//   - A draft changes nothing in Work, so writing one never waits, and
//     approving it always does: approvalFor and the agent's level have no say.
//   - It has a revision, and a change made from an older one is refused. The
//     agent sends only what changes (revisePlanInput), so what the person
//     edited stays unless the request is about it.
//   - Each item keeps its id: blockers name it, and the task that starts its
//     work follows from it (planStartID).
//   - A round of items that wait for each other is refused whenever one could
//     arise (checkPlanIssues): in a draft, an edit and an approval.
//   - The plan is private to the thread's owner. What became of it is read from
//     Work each time (describePlans), and nothing of it is told to an owner who
//     lost the project.
//   - The text of an open plan is sent to later turns, which then rest on what
//     it rests on (threadPlansPart). Of a created one they get no text.

const (
	maxPlanItems = 30
	// maxPlanText bounds all of a plan as it is stored.
	maxPlanText = 64 << 10
	// maxPlanDescription is one text, which get_plan can give whole.
	maxPlanDescription = 10 << 10
	// maxToldPlans is how many created plans a turn hears of.
	maxToldPlans = 3

	draftPlanName  = "draft_plan"
	revisePlanName = "revise_plan"
)

var planItemIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ThreadPlanError is a step a plan refuses as it is now. Code is plan_stale
// (it changed since the caller read it) or plan_state (it is not in the state
// for this).
type ThreadPlanError struct{ Code, Message string }

func (e *ThreadPlanError) Error() string { return e.Message }
func (e *ThreadPlanError) Unwrap() error { return ErrConflict }

func planErr(err error) error {
	switch {
	case errors.Is(err, store.ErrPlanStale):
		return &ThreadPlanError{"plan_stale", "the plan has changed since: look at it again"}
	case errors.Is(err, store.ErrPlanState):
		return &ThreadPlanError{"plan_state", "the plan is approved already or being created: that is not possible any more"}
	}
	return err
}

// --- the tools --------------------------------------------------------------------

var (
	planIDField     = toolText("The plan's id.")
	planItemIDField = toolText("A short name for the item within the plan: lowercase letters, digits and dashes. It never changes, and blocked_by uses it.")
	planTextField   = toolText("Markdown: the context somebody needs who did not read this conversation, and a part that begins with \"Done when\" and says how to tell that it is finished.")
	planLabelsField = toolTexts("Labels, only where they help.")
	planBlockers    = toolTexts("Ids of the items of this plan that must be finished first. Name only what the work really needs.")
	planReasonField = toolText("Why it is that hard, in a few words. It decides which subscription and model do the work, and everyone in the project can read it.")

	planParentField = toolInput([]string{"title", "description"}, map[string]any{
		"title": issueTitleField, "description": planTextField, "priority": priorityField, "labels": planLabelsField,
	})
	newProjectFields = createProjectAction.input["properties"].(map[string]any)
)

func planItemFields(more map[string]any) map[string]any {
	fields := map[string]any{
		"id": planItemIDField, "title": issueTitleField, "description": planTextField, "priority": priorityField, "labels": planLabelsField,
		"blocked_by": planBlockers, "difficulty": difficultyField, "reason": planReasonField,
	}
	for name, field := range more {
		fields[name] = field
	}
	return fields
}

var planItemRequired = []string{"id", "title", "description", "difficulty", "reason"}

var draftPlanAction = agentAction{
	name: draftPlanName,
	area: areaPlans,
	description: fmt.Sprintf("Drafts a plan: a parent issue with ordered sub-issues, which the person sees as an outline below your reply, edits and approves. Use it when a conversation comes to work of several steps, or of more than a few issues; use create_issue for one issue or a small set the person asked for as such. "+
		"Nothing exists in Work until the person approves it, whatever your level, and only they can. Make each item one piece of work that a coding agent can finish and somebody can check, at most %d. "+
		"Give the project it goes in, or new_project to have the approval create that first. A conversation has one plan at a time that is not approved: change that with revise_plan.", maxPlanItems),
	input: toolInput([]string{"parent", "items"}, map[string]any{
		"project_id":  projectField,
		"new_project": map[string]any{"type": "object", "description": "Instead of project_id: the project to create with the plan, as create_project takes it. The person chooses as they approve the plan whether its tasks run in the sandbox or on the host. Do not call create_project for it.", "properties": newProjectFields, "required": []string{"start"}, "additionalProperties": false},
		"parent":      planParentField,
		"items": map[string]any{"type": "array", "minItems": 1, "maxItems": maxPlanItems, "description": "The sub-issues in the order they should be done.",
			"items": toolInput(planItemRequired, planItemFields(nil))},
	}),
	draft: draftPlan,
}

var revisePlanAction = agentAction{
	name: revisePlanName,
	area: areaPlans,
	description: "Changes a plan that is not approved yet. Read it with get_plan first: the person may have edited it, and their edits stay unless they ask otherwise. Send only what changes, and leave out every item and field that the request is not about. " +
		"An item that waited for a removed one waits for what that waited for. Once a plan is approved, change its issues with update_issue.",
	input: toolInput([]string{"plan_id", "revision"}, map[string]any{
		"plan_id":     planIDField,
		"revision":    map[string]any{"type": "integer", "description": "The revision you read. An older one is refused."},
		"project_id":  toolText("Only to move the plan to another project."),
		"new_project": map[string]any{"type": "object", "description": "Only to change the project that is created with the plan: all of it.", "properties": newProjectFields, "required": []string{"start"}, "additionalProperties": false},
		"parent":      map[string]any{"type": "object", "properties": planParentField["properties"], "additionalProperties": false},
		"change": map[string]any{"type": "array", "description": "Items to change, each with its id and only the fields that change. A description, labels and blocked_by replace the whole field.",
			"items": toolInput([]string{"id"}, planItemFields(nil))},
		"add": map[string]any{"type": "array", "description": "New items.",
			"items": toolInput(planItemRequired, planItemFields(map[string]any{"after": toolText("The id of the item it goes behind, or empty to go first. Left out, it goes last.")}))},
		"remove": toolTexts("Ids of the items to remove."),
		"order":  toolTexts("All ids in their new order."),
	}),
	draft: revisePlan,
}

var getPlanAction = agentAction{
	name:        "get_plan",
	area:        areaPlans,
	description: "Reads a plan of this conversation. One that is not approved comes with all its texts and its revision, which revise_plan needs. Of an approved one it gives how each issue stands in Work now, and what its work waits for. In a large plan long descriptions are cut: read such an item by itself before you replace its description.",
	input: toolInput([]string{"plan_id"}, map[string]any{"plan_id": planIDField,
		"item": toolText("Only this item, with its whole description.")}),
	read: readPlan,
}

type planIssueInput struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Priority    string   `json:"priority"`
	Labels      []string `json:"labels"`
}

func (in planIssueInput) issue() (model.PlanIssue, error) {
	priority, err := priorityOf(in.Priority)
	return model.PlanIssue{Title: in.Title, Description: in.Description, Priority: priority, Labels: in.Labels}, err
}

type planItemInput struct {
	ID string `json:"id"`
	planIssueInput
	BlockedBy  []string `json:"blocked_by"`
	Difficulty string   `json:"difficulty"`
	Reason     string   `json:"reason"`
}

func (in planItemInput) item() (model.PlanItem, error) {
	iss, err := in.issue()
	if err == nil && strings.TrimSpace(in.Reason) == "" {
		err = fmt.Errorf("%w: reason is required: say in a few words why the work is that hard", ErrInvalid)
	}
	if err != nil {
		return model.PlanItem{}, fmt.Errorf("item %q: %w", in.ID, err)
	}
	return model.PlanItem{ID: in.ID, PlanIssue: iss, BlockedBy: in.BlockedBy, Difficulty: in.Difficulty, Reason: in.Reason}, nil
}

type draftPlanInput struct {
	ProjectID  string              `json:"project_id"`
	NewProject *createProjectInput `json:"new_project"`
	Parent     planIssueInput      `json:"parent"`
	Items      []planItemInput     `json:"items"`
}

func draftPlan(ctx context.Context, t *TurnTools, p *actionPerson, input json.RawMessage) (any, error) {
	o := t.o
	var in draftPlanInput
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	plan := model.AgentPlan{Turn: t.turn, Untrusted: t.untrusted, TaskOutput: t.taskOutput}
	var err error
	if plan.Parent, err = in.Parent.issue(); err != nil {
		return nil, err
	}
	for _, given := range in.Items {
		item, err := given.item()
		if err != nil {
			return nil, err
		}
		plan.Items = append(plan.Items, item)
	}
	if err := o.setPlanProject(ctx, p, &plan, in.ProjectID, in.NewProject); err != nil {
		return nil, err
	}
	if err := o.checkPlanIssues(ctx, plan.ProjectID, &plan.Parent, plan.Items); err != nil {
		return nil, err
	}
	stored, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	if plan.ProjectID != "" {
		if err := o.refuseSameTitle(ctx, plan.ProjectID, plan.Parent.Title); err != nil {
			return nil, err
		}
	}
	made, added, err := o.st.DraftPlan(ctx, t.owner, t.thread, actionKey(draftPlanName, t.turn, stored), plan)
	if errors.Is(err, store.ErrPlanOpen) {
		return nil, conflict("this conversation has a plan that is not approved yet. Change that one with revise_plan, or ask the person to approve or discard it first")
	}
	if err := o.threadChanged(t.owner, t.thread, added, planErr(err)); err != nil {
		return nil, err
	}
	return planAnswer(made), nil
}

type planIssuePatch struct {
	Title       *string   `json:"title"`
	Description *string   `json:"description"`
	Priority    *string   `json:"priority"`
	Labels      *[]string `json:"labels"`
}

func (in planIssuePatch) apply(iss *model.PlanIssue) error {
	setIf(&iss.Title, in.Title)
	setIf(&iss.Description, in.Description)
	setIf(&iss.Labels, in.Labels)
	if in.Priority == nil {
		return nil
	}
	var err error
	iss.Priority, err = priorityOf(*in.Priority)
	return err
}

func setIf[T any](to, from *T) {
	if from != nil {
		*to = *from
	}
}

type planItemPatch struct {
	ID string `json:"id"`
	planIssuePatch
	BlockedBy  *[]string `json:"blocked_by"`
	Difficulty *string   `json:"difficulty"`
	Reason     *string   `json:"reason"`
}

type planItemAdded struct {
	planItemInput
	After *string `json:"after"`
}

type revisePlanInput struct {
	PlanID     string              `json:"plan_id"`
	Revision   int                 `json:"revision"`
	ProjectID  string              `json:"project_id"`
	NewProject *createProjectInput `json:"new_project"`
	Parent     *planIssuePatch     `json:"parent"`
	Change     []planItemPatch     `json:"change"`
	Add        []planItemAdded     `json:"add"`
	Remove     []string            `json:"remove"`
	Order      []string            `json:"order"`
}

func revisePlan(ctx context.Context, t *TurnTools, p *actionPerson, input json.RawMessage) (any, error) {
	o := t.o
	var in revisePlanInput
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	plan, err := o.st.GetAgentPlan(ctx, t.owner, t.thread, in.PlanID)
	switch {
	case err != nil:
		return nil, err
	case plan.State != model.PlanDraft:
		return nil, conflict("the plan is approved: its issues exist. Change those with update_issue")
	case plan.Revision != in.Revision:
		return nil, conflict("the plan has changed since you read it: read it again with get_plan and make the change from there")
	}
	if in.Parent != nil {
		if err := in.Parent.apply(&plan.Parent); err != nil {
			return nil, err
		}
	}
	if plan.Items, err = in.items(plan.Items); err != nil {
		return nil, err
	}
	if in.ProjectID != "" || in.NewProject != nil {
		plan.ProjectID, plan.NewProject = "", nil
		err = o.setPlanProject(ctx, p, plan, in.ProjectID, in.NewProject)
	} else if plan.ProjectID != "" {
		_, err = p.planProject(ctx, o, plan.ID, plan.ProjectID)
	}
	if err != nil {
		return nil, err
	}
	if err := o.checkPlanIssues(ctx, plan.ProjectID, &plan.Parent, plan.Items); err != nil {
		return nil, err
	}
	plan.Turn, plan.Untrusted, plan.TaskOutput = t.turn, t.untrusted, t.taskOutput
	made, changed, err := o.st.RevisePlan(ctx, t.owner, t.thread, *plan, false)
	if errors.Is(err, store.ErrPlanStale) {
		err = conflict("the person changed the plan at this moment: read it again with get_plan and make the change from there")
	}
	if err := o.threadChanged(t.owner, t.thread, changed, planErr(err)); err != nil {
		return nil, err
	}
	return planAnswer(made), nil
}

// items is what the revision makes of the items.
func (in revisePlanInput) items(items []model.PlanItem) ([]model.PlanItem, error) {
	at := func(id string) int { return slices.IndexFunc(items, func(i model.PlanItem) bool { return i.ID == id }) }
	for _, c := range in.Change {
		i := at(c.ID)
		if i < 0 {
			return nil, noPlanItem(c.ID)
		}
		if err := c.apply(&items[i].PlanIssue); err != nil {
			return nil, fmt.Errorf("item %q: %w", c.ID, err)
		}
		setIf(&items[i].BlockedBy, c.BlockedBy)
		setIf(&items[i].Difficulty, c.Difficulty)
		setIf(&items[i].Reason, c.Reason)
	}
	for _, id := range in.Remove {
		if at(id) < 0 {
			return nil, noPlanItem(id)
		}
		items = withoutPlanItem(items, id)
	}
	for _, a := range in.Add {
		item, err := a.item()
		if err != nil {
			return nil, err
		}
		to := len(items)
		if a.After != nil && *a.After == "" {
			to = 0
		} else if a.After != nil {
			if to = at(*a.After) + 1; to == 0 {
				return nil, noPlanItem(*a.After)
			}
		}
		items = slices.Insert(items, to, item)
	}
	if in.Order == nil {
		return items, nil
	}
	ordered := make([]model.PlanItem, 0, len(items))
	for _, id := range in.Order {
		i := at(id)
		if i < 0 {
			return nil, noPlanItem(id)
		}
		ordered = append(ordered, items[i])
	}
	if len(ordered) != len(items) {
		return nil, fmt.Errorf("%w: order must name all %d items, each once", ErrInvalid, len(items))
	}
	return ordered, nil // one named twice is refused as an id that is used twice
}

func noPlanItem(id string) error {
	return fmt.Errorf("%w: the plan has no item %q", ErrInvalid, truncate(id, 40))
}

// withoutPlanItem removes an item. The ones that waited for it wait for what
// it waited for, so that their order stays. The outline does the same
// (removeItem in web/src/lib/agentPlans.ts).
func withoutPlanItem(items []model.PlanItem, id string) []model.PlanItem {
	var gone model.PlanItem
	out := make([]model.PlanItem, 0, len(items))
	for _, item := range items {
		if item.ID == id {
			gone = item
		} else {
			out = append(out, item)
		}
	}
	for i := range out {
		n := slices.Index(out[i].BlockedBy, id)
		if n < 0 {
			continue
		}
		blockers := slices.Delete(slices.Clone(out[i].BlockedBy), n, n+1)
		for _, b := range gone.BlockedBy {
			if b != out[i].ID && !slices.Contains(blockers, b) {
				blockers = append(blockers, b)
			}
		}
		out[i].BlockedBy = blockers
	}
	return out
}

// planAnswer tells the model what became of a draft.
func planAnswer(plan *model.AgentPlan) any {
	out := struct {
		Plan     string `json:"plan_id"`
		Revision int    `json:"revision"`
		State    string `json:"state"`
		Items    int    `json:"items"`
		Note     string `json:"note"`
	}{plan.ID, plan.Revision, plan.State, len(plan.Items), "The person sees the plan as an outline below your reply, where they edit and approve it. Nothing exists in Work before that, so say that it waits for them. Do not repeat the whole plan in your reply."}
	if plan.State == model.PlanCreated {
		out.Note = "This plan was approved already: its issues exist."
	}
	var missing []string
	for _, item := range plan.Items {
		if !strings.Contains(strings.ToLower(item.Description), "done when") {
			missing = append(missing, item.ID)
		}
	}
	if len(missing) > 0 && plan.State == model.PlanDraft {
		out.Note += fmt.Sprintf(" These items do not say \"Done when\": %s. Add it with revise_plan, unless they say in other words how to tell that they are finished.", strings.Join(missing, ", "))
	}
	return out
}

// --- the checks -------------------------------------------------------------------

// setPlanProject sets where the issues of a plan go: an open project the
// person can write in, or one to be made.
func (o *Orchestrator) setPlanProject(ctx context.Context, p *actionPerson, plan *model.AgentPlan, id string, create *createProjectInput) error {
	if create == nil {
		project, err := p.planProject(ctx, o, plan.ID, id)
		if err == nil {
			plan.ProjectID = project.ID
		}
		return err
	}
	if strings.TrimSpace(id) != "" {
		return fmt.Errorf("%w: give project_id or new_project, not both", ErrInvalid)
	}
	if !p.reader.CreatesProjects {
		return errNoNewProjects
	}
	in, _, err := o.checkNewProject(ctx, p, *create)
	if err == nil {
		err = o.projectFits(ctx, p, in)
	}
	made := model.PlanProject(in)
	plan.NewProject = &made
	return err
}

// planProject is the open project a plan goes into, where the person may
// write. The one that was made for the plan need not be linked to the agent:
// for a shared agent it is not (leavesUnlinked). A pause is up to the caller:
// a draft can be edited during one.
func (p *actionPerson) planProject(ctx context.Context, o *Orchestrator, plan, id string) (*model.Project, error) {
	if plan != "" && id == projectIDFor(plan) {
		own := *p
		own.agent = nil
		p = &own
	}
	project, err := p.project(ctx, o, id)
	if err != nil {
		return nil, err
	}
	if !p.reader.writes(project.ID) {
		return nil, errViewerOnly
	}
	return o.proposalProject(ctx, project.ID)
}

// checkPlanIssues brings the issues of a plan to the form they are stored in,
// and refuses what could not be created in the project, "" for a new one.
func (o *Orchestrator) checkPlanIssues(ctx context.Context, project string, parent *model.PlanIssue, items []model.PlanItem) error {
	if len(items) == 0 || len(items) > maxPlanItems {
		return fmt.Errorf("%w: a plan has 1 to %d items", ErrInvalid, maxPlanItems)
	}
	mask, err := o.maskerForWrite(ctx, project)
	if err != nil {
		return err
	}
	if err := o.checkPlanIssue(ctx, project, parent); err != nil {
		return err
	}
	at := make(map[string]int, len(items))
	for i := range items {
		item := &items[i]
		if !planItemIDRE.MatchString(item.ID) {
			return fmt.Errorf("%w: item id %q: use 1 to 32 lowercase letters, digits and dashes", ErrInvalid, truncate(item.ID, 40))
		}
		if _, twice := at[item.ID]; twice {
			return fmt.Errorf("%w: two items have the id %q", ErrInvalid, item.ID)
		}
		at[item.ID] = i
		if err := o.checkPlanIssue(ctx, project, &item.PlanIssue); err != nil {
			return fmt.Errorf("item %q: %w", item.ID, err)
		}
		if !slices.Contains(model.Difficulties(), item.Difficulty) {
			return fmt.Errorf("%w: item %q: difficulty must be one of %s", ErrInvalid, item.ID, strings.Join(model.Difficulties(), ", "))
		}
		item.Reason = strings.Join(strings.Fields(mask.Mask(item.Reason)), " ")
		if n := len([]rune(item.Reason)); n > maxChoiceReason {
			return fmt.Errorf("%w: item %q: the reason has %d characters; at most %d", ErrInvalid, item.ID, n, maxChoiceReason)
		}
		if err := noThreadLink(item.Reason); err != nil {
			return err
		}
		item.Wait, item.Start = nil, nil
	}
	for i := range items {
		blockers := slices.Clone(items[i].BlockedBy)
		for _, id := range blockers {
			if _, ok := at[id]; !ok {
				return fmt.Errorf("%w: item %q waits for %q, which is not in the plan", ErrInvalid, items[i].ID, truncate(id, 40))
			}
		}
		slices.SortFunc(blockers, func(a, b string) int { return at[a] - at[b] })
		items[i].BlockedBy = slices.Compact(blockers)
	}
	if _, circle := model.PlanOrder(items); circle != nil {
		return planCircle(items, circle)
	}
	b, err := json.Marshal(struct {
		Parent *model.PlanIssue
		Items  []model.PlanItem
	}{parent, items})
	if err == nil && len(b) > maxPlanText {
		err = fmt.Errorf("%w: a plan holds at most %d KiB of text; this is %d", ErrInvalid, maxPlanText>>10, len(b)>>10+1)
	}
	return err
}

func (o *Orchestrator) checkPlanIssue(ctx context.Context, project string, iss *model.PlanIssue) error {
	if iss.Priority < 0 || iss.Priority >= len(priorityWords) {
		return fmt.Errorf("%w: priority must be 0 to %d", ErrInvalid, len(priorityWords)-1)
	}
	made, _, err := o.issueDraft(ctx, project, priorityWords[iss.Priority], IssueInput{Title: &iss.Title, Description: &iss.Description, Labels: &iss.Labels})
	if err != nil {
		return err
	}
	if len(made.Description) > maxPlanDescription {
		return fmt.Errorf("%w: a description in a plan holds at most %d KiB", ErrInvalid, maxPlanDescription>>10)
	}
	*iss = model.PlanIssue{Title: made.Title, Description: made.Description, Priority: made.Priority, Labels: made.Labels}
	return nil
}

// planCircle says in plain words which items wait for each other.
func planCircle(items []model.PlanItem, circle []string) error {
	name := func(id string) string {
		i := slices.IndexFunc(items, func(i model.PlanItem) bool { return i.ID == id })
		return fmt.Sprintf("%q", truncate(items[i].Title, 80))
	}
	if len(circle) == 1 {
		return fmt.Errorf("%w: %s waits for itself, so it could never start", ErrInvalid, name(circle[0]))
	}
	steps := make([]string, len(circle))
	for i, id := range circle {
		steps[i] = name(id) + " waits for " + name(circle[(i+1)%len(circle)])
	}
	return fmt.Errorf("%w: these items wait for each other, so none of them could ever start: %s and %s. Take one of these away",
		ErrInvalid, strings.Join(steps[:len(steps)-1], ", "), steps[len(steps)-1])
}

// --- the person's edits -----------------------------------------------------------

// PlanEdit is the whole outline as the person wants it, made from Revision.
type PlanEdit struct {
	Revision int           `json:"revision"`
	Parent   PlanIssueEdit `json:"parent"`
	// Items are in outline order. A new one comes with an id of its own.
	Items []PlanItemEdit `json:"items"`
	// NewProject changes the project that is made with the plan; absent keeps
	// it. A plan for an existing project has none.
	NewProject *model.PlanProject `json:"new_project"`
}

// PlanIssueEdit is what an issue of the outline says.
type PlanIssueEdit struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Priority    int      `json:"priority"`
	Labels      []string `json:"labels"`
}

func (e PlanIssueEdit) issue() model.PlanIssue {
	return model.PlanIssue{Title: e.Title, Description: e.Description, Priority: e.Priority, Labels: e.Labels}
}

// PlanItemEdit is one item of the outline.
type PlanItemEdit struct {
	ID string `json:"id"`
	PlanIssueEdit
	BlockedBy  []string `json:"blocked_by"`
	Difficulty string   `json:"difficulty"`
	Reason     string   `json:"reason"`
}

// EditThreadPlan replaces a draft with what its owner made of it.
func (o *Orchestrator) EditThreadPlan(ctx context.Context, owner, thread, id string, in PlanEdit, reader SourceReader) (*model.AgentPlan, error) {
	plan, err := o.st.GetAgentPlan(ctx, owner, thread, id)
	if err != nil {
		return nil, err
	}
	if plan.State != model.PlanDraft {
		return nil, planErr(store.ErrPlanState)
	}
	p, err := o.actionOwner(ctx, owner, thread)
	if err != nil {
		return nil, err
	}
	switch {
	case plan.NewProject == nil:
		if in.NewProject != nil {
			return nil, fmt.Errorf("%w: this plan is for a project that exists", ErrInvalid)
		}
		if !reader.reaches(plan.ProjectID) {
			return nil, errProjectClosed
		}
		_, err = p.planProject(ctx, o, plan.ID, plan.ProjectID)
	case in.NewProject != nil && !reflect.DeepEqual(in.NewProject, plan.NewProject):
		if !reader.CreatesProjects {
			return nil, errNoNewProjects
		}
		create := createProjectInput(*in.NewProject)
		err = o.setPlanProject(ctx, p, plan, "", &create)
	}
	if err != nil {
		return nil, err
	}
	plan.Revision, plan.Parent, plan.Items = in.Revision, in.Parent.issue(), make([]model.PlanItem, len(in.Items))
	for i, e := range in.Items {
		plan.Items[i] = model.PlanItem{ID: e.ID, PlanIssue: e.issue(), BlockedBy: e.BlockedBy, Difficulty: e.Difficulty, Reason: e.Reason}
	}
	if err := o.checkPlanIssues(ctx, plan.ProjectID, &plan.Parent, plan.Items); err != nil {
		return nil, err
	}
	made, changed, err := o.st.RevisePlan(ctx, owner, thread, *plan, true)
	if err := o.threadChanged(owner, thread, changed, planErr(err)); err != nil {
		return nil, err
	}
	return o.describedPlan(ctx, owner, thread, made, reader)
}

// DiscardThreadPlan erases a draft.
func (o *Orchestrator) DiscardThreadPlan(ctx context.Context, owner, thread, id string) error {
	err := planErr(o.st.DeletePlanDraft(ctx, owner, thread, id))
	return o.threadChanged(owner, thread, err == nil, err)
}

// --- what the owner and later turns see -------------------------------------------

// planStartID is the id of the action that starts the work of an item. The id
// of its task follows from that (taskIDFor), so an item starts once.
func planStartID(plan, item string) string {
	sum := sha256.Sum256([]byte("plan\n" + plan + "\n" + item))
	return "act_" + hex.EncodeToString(sum[:12])
}

// DescribeThreadPlans puts each plan on the opener of the turn that last wrote
// it, as the reader may see it now, with the starts of its work. It goes after
// DescribeThreadActions, which described those.
func (o *Orchestrator) DescribeThreadPlans(ctx context.Context, owner string, view *model.AgentThreadView, reader SourceReader) error {
	plans, err := o.st.AgentPlans(ctx, owner, view.ID)
	if err != nil || len(plans) == 0 {
		return err
	}
	if err := o.describePlans(ctx, owner, view.ID, plans, reader); err != nil {
		return err
	}
	starts := map[string]**model.AgentAction{}
	byTurn := map[int64][]*model.AgentPlan{}
	for _, plan := range plans {
		byTurn[plan.Turn] = append(byTurn[plan.Turn], plan)
		for i := range plan.Items {
			starts[planStartID(plan.ID, plan.Items[i].ID)] = &plan.Items[i].Start
		}
	}
	for i := range view.Messages {
		m := &view.Messages[i]
		m.Actions = slices.DeleteFunc(m.Actions, func(a model.AgentAction) bool {
			at := starts[a.ID]
			if at != nil {
				*at = &a
			}
			return at != nil
		})
	}
	for i := range view.Messages {
		if m := &view.Messages[i]; m.Role == "user" {
			for _, plan := range byTurn[m.Seq] {
				m.Plans = append(m.Plans, *plan)
			}
		}
	}
	return nil
}

func (o *Orchestrator) describedPlan(ctx context.Context, owner, thread string, plan *model.AgentPlan, reader SourceReader) (*model.AgentPlan, error) {
	return plan, o.describePlans(ctx, owner, thread, []*model.AgentPlan{plan}, reader)
}

// describePlans fills in the project of each plan as the reader reaches it now,
// and its issues as they are in Work. Without the project nothing else is left
// of it.
func (o *Orchestrator) describePlans(ctx context.Context, owner, thread string, plans []*model.AgentPlan, reader SourceReader) error {
	check, err := o.sourceAccess(ctx, reader)
	if err != nil {
		return err
	}
	atOnce := 0
	if p, err := o.actionOwner(ctx, owner, thread); err == nil {
		atOnce = p.limits.TasksBeforeAsking
	}
	var projects, issues []string
	for _, plan := range plans {
		if plan.ProjectID != "" {
			ref := &model.SourceProjectRef{ID: plan.ProjectID}
			if ref.Access, ref.Name = check.access(plan.ProjectID); ref.Name == "" {
				*plan = model.AgentPlan{ID: plan.ID, Turn: plan.Turn, State: plan.State, Revision: plan.Revision, Project: ref,
					Items: []model.PlanItem{}, Starts: plan.Starts, CreatedAt: plan.CreatedAt, UpdatedAt: plan.UpdatedAt}
				continue
			}
			plan.Project = ref
			if !slices.Contains(projects, plan.ProjectID) {
				projects = append(projects, plan.ProjectID)
			}
		}
		plan.AtOnce = atOnce
		switch plan.State {
		case model.PlanDraft:
			if plan.Tracker, err = o.planTracker(ctx, plan.ProjectID); err != nil {
				return err
			}
		case model.PlanCreating:
			plan.CloneJob = o.actionCloneJob(plan.ID)
		case model.PlanCreated:
			issues = append(issues, planIssueIDs(plan)...)
		}
	}
	if len(issues) == 0 {
		return nil
	}
	_, found, err := o.st.ProposalTargets(ctx, projects, issues)
	if err != nil {
		return err
	}
	for _, plan := range plans {
		describePlanIssues(plan, func(id string) *model.IssueRef {
			if target, ok := found[id]; ok {
				return &target.IssueRef
			}
			return nil
		})
	}
	return nil
}

func planIssueIDs(plan *model.AgentPlan) []string {
	ids := givenRefs(plan.Parent.IssueID)
	for _, item := range plan.Items {
		ids = append(ids, item.IssueID)
		if item.Wait != nil {
			for _, ref := range item.Wait.Issues {
				ids = append(ids, ref.ID)
			}
		}
	}
	return ids
}

// describePlanIssues puts the issues on a created plan. One an item waits for
// that was deleted since keeps the title it has in the plan.
func describePlanIssues(plan *model.AgentPlan, find func(id string) *model.IssueRef) {
	titles := map[string]string{}
	plan.Parent.Issue = find(plan.Parent.IssueID)
	for i := range plan.Items {
		plan.Items[i].Issue = find(plan.Items[i].IssueID)
		titles[plan.Items[i].IssueID] = plan.Items[i].Title
	}
	for _, item := range plan.Items {
		if item.Wait == nil {
			continue
		}
		for i, ref := range item.Wait.Issues {
			if now := find(ref.ID); now != nil {
				item.Wait.Issues[i] = *now
			} else {
				item.Wait.Issues[i] = model.IssueRef{ID: ref.ID, Title: titles[ref.ID]}
			}
		}
	}
}

// planTracker is the external tracker that approving a plan would create its
// issues in too, "" for none: the approval accepts them, as accepting them in
// triage does.
func (o *Orchestrator) planTracker(ctx context.Context, project string) (string, error) {
	if project == "" {
		return "", nil
	}
	t, err := o.st.GetIssueTracker(ctx, project)
	if errors.Is(err, store.ErrNotFound) || err == nil && !(t.Enabled && t.Export) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return t.Provider, nil
}

type toldPlanIssue struct {
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Priority    string   `json:"priority,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	// Issue and Status are those of the issue it became.
	Issue  string `json:"issue,omitempty"`
	Status string `json:"status,omitempty"`
}

type toldPlanItem struct {
	ID string `json:"id"`
	toldPlanIssue
	BlockedBy  []string `json:"blocked_by,omitempty"`
	Difficulty string   `json:"difficulty,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	Waits      string   `json:"waits_because,omitempty"`
	WaitsFor   []string `json:"waits_for,omitempty"`
	Task       string   `json:"task_id,omitempty"`
}

type toldPlan struct {
	Plan     string `json:"plan_id"`
	State    string `json:"state"`
	Revision int    `json:"revision,omitempty"`
	// Edited: by the person, since the agent last wrote it.
	Edited     bool               `json:"edited_by_the_person,omitempty"`
	Project    string             `json:"project,omitempty"`
	ProjectID  string             `json:"project_id,omitempty"`
	NewProject *model.PlanProject `json:"new_project,omitempty"`
	Error      string             `json:"error,omitempty"`
	Starts     string             `json:"starts_by_itself,omitempty"`
	Held       string             `json:"held_because,omitempty"`
	Issue      string             `json:"issue,omitempty"`
	Parent     *toldPlanIssue     `json:"parent,omitempty"`
	Items      []toldPlanItem     `json:"items,omitempty"`
}

func toldPlanOf(plan *model.AgentPlan) toldPlan {
	out := toldPlan{Plan: plan.ID, State: plan.State, Edited: plan.Edited, NewProject: plan.NewProject, Error: plan.Error, Starts: plan.Starts}
	if plan.State == model.PlanDraft {
		out.Revision = plan.Revision
	}
	if plan.Project != nil {
		out.Project, out.ProjectID = plan.Project.Name, plan.Project.ID
	}
	if plan.Hold != nil {
		out.Held = plan.Hold.Why
	}
	if plan.Parent.Issue != nil {
		out.Issue = plan.Parent.Issue.Identifier
	}
	return out
}

func toldIssueOf(iss model.PlanIssue, mask *secretMasker, text int) *toldPlanIssue {
	out := &toldPlanIssue{Title: iss.Title, Priority: priorityWord(iss.Priority), Labels: iss.Labels}
	if iss.IssueID == "" {
		out.Description = clipText(iss.Description, text)
		return out
	}
	// What the plan said is over: Work is what counts.
	if iss.Issue == nil {
		return &toldPlanIssue{Title: iss.Title, Status: "deleted"}
	}
	return &toldPlanIssue{Title: mask.Mask(iss.Issue.Title), Priority: priorityWord(iss.Issue.Priority), Issue: iss.Issue.Identifier, Status: string(iss.Issue.Status)}
}

// toldWithItems is a plan with its items, each text cut to text characters.
func (o *Orchestrator) toldWithItems(plan *model.AgentPlan, mask *secretMasker, tasks map[string]string, text int) toldPlan {
	out := toldPlanOf(plan)
	out.Parent = toldIssueOf(plan.Parent, mask, text)
	for _, item := range plan.Items {
		told := toldPlanItem{ID: item.ID, toldPlanIssue: *toldIssueOf(item.PlanIssue, mask, text), Task: tasks[planStartID(plan.ID, item.ID)]}
		if item.IssueID == "" {
			told.BlockedBy, told.Difficulty, told.Reason = item.BlockedBy, item.Difficulty, item.Reason
		}
		if item.Wait != nil {
			told.Waits = item.Wait.Why
			for _, ref := range item.Wait.Issues {
				told.WaitsFor = append(told.WaitsFor, nonEmpty(ref.Identifier, ref.Title))
			}
		}
		out.Items = append(out.Items, told)
	}
	return out
}

func readPlan(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		PlanID string `json:"plan_id"`
		Item   string `json:"item"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	plan, err := o.st.GetAgentPlan(ctx, p.owner, p.thread, in.PlanID)
	if err != nil {
		return nil, err
	}
	if plan.State == model.PlanCreated && !p.agent.Allows(plan.ProjectID) {
		return nil, ErrAgentBound
	}
	if err := o.describePlans(ctx, p.owner, p.thread, []*model.AgentPlan{plan}, p.reader); err != nil {
		return nil, err
	}
	if plan.Project != nil && plan.Project.Name == "" {
		return nil, fmt.Errorf("%w: project %s", ErrNotFound, plan.Project.ID)
	}
	if in.Item != "" {
		if plan.Items = slices.DeleteFunc(plan.Items, func(i model.PlanItem) bool { return i.ID != in.Item }); len(plan.Items) == 0 {
			return nil, noPlanItem(in.Item)
		}
		plan.Parent.Description = ""
	}
	mask, err := o.maskerForWrite(ctx, plan.ProjectID)
	if err != nil {
		return nil, err
	}
	tasks := map[string]string{}
	if plan.State == model.PlanCreated {
		acts, err := o.st.AgentActions(ctx, p.owner, p.thread)
		if err != nil {
			return nil, err
		}
		for _, a := range acts {
			if a.State == model.ActionDone {
				tasks[a.ID] = a.TaskID
			}
		}
	}
	return fitted(func(text int) any { return o.toldWithItems(plan, mask, tasks, text) })
}

// threadPlansPart tells a turn of the thread's plans, "" when it has none: of
// an open one the outline, without the descriptions, and of the latest created
// ones only that they are there. rests is what the open one rests on: its text
// can repeat an instruction planted in a page, an issue or by the agent of a
// task. workText are the turns marked for issues, which a plan does not store.
func (o *Orchestrator) threadPlansPart(ctx context.Context, owner, thread string, workText map[int64]bool) (part string, rests turnTaint, err error) {
	plans, err := o.st.AgentPlans(ctx, owner, thread)
	if err != nil || len(plans) == 0 {
		return "", rests, err
	}
	created := 0
	for i := len(plans) - 1; i >= 0; i-- {
		if plans[i].State != model.PlanCreated {
			continue
		}
		if created++; created > maxToldPlans {
			plans = slices.Delete(plans, i, i+1)
		}
	}
	if err := o.describePlans(ctx, owner, thread, plans, sourceReaderFrom(ctx)); err != nil {
		return "", rests, err
	}
	told := make([]toldPlan, 0, len(plans))
	for _, plan := range plans {
		if plan.State == model.PlanCreated || len(plan.Items) == 0 {
			told = append(told, toldPlanOf(plan))
			continue
		}
		rests = rests.and(turnTaint{plan.Untrusted, plan.TaskOutput, workText[plan.Turn]})
		told = append(told, o.toldWithItems(plan, nil, nil, 0))
	}
	b, err := json.Marshal(told)
	return string(b), rests, err
}
