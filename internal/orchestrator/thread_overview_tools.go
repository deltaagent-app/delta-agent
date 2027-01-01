package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

// What an Agent turn reads beyond one project's issues and tasks: what waits
// on the person, what is left of the subscriptions, a search, insights and,
// by name only, members, connections and runners. Each calls the function
// behind the Work screen for it and then narrows the answer to the projects
// that the person and the agent both reach. An answer is built field by
// field, so that a field a model gains does not reach a turn by itself.

// The pages of the app an answer points to.
const (
	screenWaiting     = "/waiting-on-me"
	screenInsights    = "/insights"
	screenAllProjects = "/insights/projects"
	screenConnections = "/connections"
	screenMembers     = "/settings#users"
	screenRunners     = "/settings#runners"
)

const (
	// maxToolRunners bounds how many runners' subscriptions one answer reads.
	maxToolRunners = 8
	// maxToolAgents, maxToolModels, maxToolSchedules and maxToolRuns bound
	// the rows of a project's insights.
	maxToolAgents    = 15
	maxToolModels    = 10
	maxToolSchedules = 10
	maxToolRuns      = 5
	// defaultToolWeeks is how far insights look back unasked.
	defaultToolWeeks = 4
)

var optionalProjectField = toolText("Only this project, by its id from list_projects. Left out, every project you can use here.")

var waitingAction = agentAction{
	name:        "get_waiting",
	area:        areaControl,
	description: "Lists what waits on the person, as their Waiting on me page does: tasks that ask something, tasks to review, bake-offs ready to compare and open issues assigned to them. Only projects you can use here are in it. Use it for \"what is waiting for me?\". get_task with result reads what a task asks.",
	input:       toolInput([]string{}, map[string]any{"project_id": optionalProjectField}),
	read:        readWaiting,
}

var limitsAction = agentAction{
	name:        "get_limits",
	area:        areaControl,
	description: "Reads how much of each agent subscription is used and left, and when each limit resets, on this machine and on connected runners. Use it for \"how much of my subscription is left?\". It reads only; it cannot use a limit reset.",
	input:       toolInput([]string{}, map[string]any{}),
	read:        readLimits,
	noWorkText:  true,
}

var searchAction = agentAction{
	name:        "search_work",
	area:        areaControl,
	description: "Searches tasks, by the words of their title and brief, and issues, by title and description, in one project or all you can use here. It gives titles and ids; read one with get_task or get_issue.",
	input: toolInput([]string{"query"}, map[string]any{
		"query":      toolText("Words that must all appear."),
		"project_id": optionalProjectField,
	}),
	read: readSearch,
}

var insightsAction = agentAction{
	name: "get_insights",
	area: areaProjects,
	description: "Reads the insights of a project over whole weeks: cost and tokens per week, agent and model, how long work waited on the person, how tasks ended, context use and schedules. Without project_id it compares the spend of all projects you can use here. " +
		"For plain cost over an exact range of days use get_usage.",
	input: toolInput([]string{}, map[string]any{
		"project_id": optionalProjectField,
		"weeks":      map[string]any{"type": "integer", "description": fmt.Sprintf("How many weeks back, this one included: 1 to %d, %d when left out.", model.InsightsMaxWeeks, defaultToolWeeks)},
	}),
	read: readInsights,
}

var membersAction = agentAction{
	name:        "list_members",
	area:        areaAccess,
	description: "Lists the accounts of this Delta Agent by name, with their role. For an admin also which projects each one reaches. It changes nothing.",
	input:       toolInput([]string{}, map[string]any{}),
	read:        readMembers,
}

var connectionsAction = agentAction{
	name:        "list_connections",
	area:        areaAccess,
	description: "Lists the connections by name: what kind each is, whether it is on and which projects it reaches. No addresses, commands or credentials. For an admin also the id and the names of its values, for " + saveConnectionName + ". It changes nothing.",
	input:       toolInput([]string{}, map[string]any{}),
	read:        readConnections,
}

var runnersAction = agentAction{
	name:        "list_runners",
	area:        areaAccess,
	description: "Lists the remote runners, the other machines that run agents, by name: whether each is connected, its labels, agents and how many tasks it runs. It changes nothing. The id to start a task on one comes from " + listTaskOptionsName + ".",
	input:       toolInput([]string{}, map[string]any{}),
	read:        readRunners,
}

// openProjects are the open projects that the person and the agent reach,
// or the one that id names, checked as every read of a project is.
func (p *actionPerson) openProjects(ctx context.Context, o *Orchestrator, id string) ([]model.Project, error) {
	if strings.TrimSpace(id) != "" {
		project, err := p.project(ctx, o, id)
		if err != nil {
			return nil, err
		}
		return []model.Project{*project}, nil
	}
	rows, err := o.st.ListProjects(ctx, store.ProjectFilter{})
	if err != nil {
		return nil, err
	}
	var out []model.Project
	for _, r := range rows {
		if !r.Archived && p.reader.reaches(r.ID) && p.agent.Allows(r.ID) {
			out = append(out, r)
		}
	}
	return out, nil
}

// shownProject is a project an answer may name, with what keeps its secrets
// out of a title. While nothing can be masked (locked) the titles are left
// out.
type shownProject struct {
	name   string
	mask   *secretMasker
	locked bool
}

func (s shownProject) title(text string) string {
	if s.locked {
		return ""
	}
	return truncate(s.mask.Mask(text), 160)
}

func (o *Orchestrator) shownProjects(ctx context.Context, projects []model.Project) map[string]shownProject {
	out := make(map[string]shownProject, len(projects))
	for _, pr := range projects {
		mask, err := o.maskerForWrite(ctx, pr.ID)
		out[pr.ID] = shownProject{name: pr.Name, mask: mask, locked: err != nil}
	}
	return out
}

func (p *actionPerson) isAdmin() bool {
	return !p.reader.Person.signedIn() || p.reader.Person.Admin
}

// when is a time in the person's zone.
func (p *actionPerson) when(t time.Time) string {
	if loc, err := loadScheduleZone(p.reader.Zone); err == nil && p.reader.Zone != "" {
		t = t.In(loc)
	} else {
		t = t.UTC()
	}
	return t.Format(time.RFC3339)
}

// --- waiting on the person -------------------------------------------------------

type toolWaitingTask struct {
	ID      string `json:"task_id"`
	Title   string `json:"title,omitempty"`
	Project string `json:"project"`
	// Why is why it waits on them (WaitingTask.Why).
	Why       string `json:"why"`
	Since     string `json:"waiting_since"`
	WaitsFor  string `json:"waits_for,omitempty"`
	Limit     string `json:"usage_limit,omitempty"`
	SecretAsk int    `json:"secret_requests,omitempty"`
	// SandboxAsk counts questions of its sandbox (a new host, a push), which
	// only the person answers, on the task's page.
	SandboxAsk int `json:"sandbox_questions,omitempty"`
}

type toolWaitingBakeOff struct {
	ID      string `json:"bake_off_id"`
	Title   string `json:"title,omitempty"`
	Project string `json:"project"`
	Since   string `json:"ready_since,omitempty"`
	Screen  string `json:"screen"`
}

type toolWaitingIssue struct {
	toolIssue
	ProjectID string `json:"project_id"`
	Project   string `json:"project"`
}

func readWaiting(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	projects, err := p.openProjects(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	shown := o.shownProjects(ctx, projects)
	waiting, err := o.WaitingOn(ctx, p.reader.Person, strings.TrimSpace(in.ProjectID))
	if err != nil {
		return nil, err
	}
	tasks := func(list []WaitingTask) ([]toolWaitingTask, error) {
		var out []toolWaitingTask
		for _, w := range list {
			pr, ok := shown[w.ProjectID]
			if !ok {
				continue
			}
			item := toolWaitingTask{ID: w.TaskID, Title: pr.title(w.Title), Project: pr.name, Why: w.Why,
				Since: p.when(w.LastActivityAt), SecretAsk: w.PendingSecretRequests, SandboxAsk: w.PendingSandboxQuestions}
			if w.Status == model.TaskNeedsInput {
				item.WaitsFor = o.taskWaitsFor(w.TaskID).kind
			}
			// Only the tasks that are shown are worth the read.
			if len(out) < maxToolList {
				task, err := o.st.GetTask(ctx, w.TaskID)
				if err != nil {
					return nil, err
				}
				stop, err := o.latestLimitStop(ctx, *task)
				if err != nil {
					return nil, err
				}
				if stop != nil {
					item.WaitsFor, item.Limit = waitsLimit, limitWords(stop)
				}
			}
			out = append(out, item)
		}
		return out, nil
	}
	questions, err := tasks(waiting.Questions)
	if err != nil {
		return nil, err
	}
	review, err := tasks(waiting.Review)
	if err != nil {
		return nil, err
	}
	var bakeOffs []toolWaitingBakeOff
	for _, b := range waiting.BakeOffs {
		pr, ok := shown[b.ProjectID]
		if !ok {
			continue
		}
		item := toolWaitingBakeOff{ID: b.ID, Title: pr.title(b.Title), Project: pr.name, Screen: "/bake-offs/" + b.ID}
		if b.ReadyAt != nil {
			item.Since = p.when(*b.ReadyAt)
		}
		bakeOffs = append(bakeOffs, item)
	}
	var issues []toolWaitingIssue
	issuesOn := map[string]bool{}
	for id := range shown {
		issuesOn[id] = o.moduleOn(ctx, id, modules.Issues)
	}
	for _, iss := range waiting.Issues {
		pr, ok := shown[iss.ProjectID]
		if !ok || !issuesOn[iss.ProjectID] {
			continue
		}
		issues = append(issues, toolWaitingIssue{ProjectID: iss.ProjectID, Project: pr.name, toolIssue: toolIssue{
			Issue: iss.Identifier, Title: pr.title(iss.Title), Status: string(iss.Status),
			Priority: priorityWord(iss.Priority), Updated: p.when(iss.UpdatedAt),
		}})
	}
	return fitted(func(text int) any {
		limit := maxToolList
		switch {
		case text == 0:
			limit = 5
		case text < 2<<10:
			limit = 10
		case text < 10<<10:
			limit = 18
		}
		return struct {
			Total     int                            `json:"total"`
			Questions sourceList[toolWaitingTask]    `json:"questions"`
			Review    sourceList[toolWaitingTask]    `json:"review"`
			BakeOffs  sourceList[toolWaitingBakeOff] `json:"bake_offs"`
			Issues    sourceList[toolWaitingIssue]   `json:"assigned_issues"`
			Screen    string                         `json:"screen"`
		}{
			len(questions) + len(review) + len(bakeOffs) + len(issues),
			listOf(questions, len(questions), limit), listOf(review, len(review), limit),
			listOf(bakeOffs, len(bakeOffs), limit), listOf(issues, len(issues), limit),
			screenWaiting,
		}
	})
}

// --- subscription limits ---------------------------------------------------------

type toolWindow struct {
	Name string `json:"limit"`
	Used int    `json:"used_percent"`
	Left int    `json:"left_percent"`
	// UsedUp is set while the provider takes no more work.
	UsedUp   bool   `json:"used_up,omitempty"`
	ResetsAt string `json:"resets_at,omitempty"`
	// Reset is set when the reset time has passed since the reading.
	Reset bool `json:"reset_since_reading,omitempty"`
}

type toolSubscription struct {
	Machine string       `json:"machine"`
	Agent   string       `json:"agent"`
	Name    string       `json:"subscription"`
	Plan    string       `json:"plan,omitempty"`
	Status  string       `json:"status"`
	Reason  string       `json:"reason,omitempty"`
	Windows []toolWindow `json:"limits,omitempty"`
	ReadAt  string       `json:"read_at,omitempty"`
	// Old is set for a reading too old to be trusted as now.
	Old    bool `json:"old_reading,omitempty"`
	Resets int  `json:"limit_resets_available,omitempty"`
}

func (p *actionPerson) subscriptions(machine string, snap limits.Snapshot, mask *secretMasker, locked bool, now time.Time) []toolSubscription {
	var out []toolSubscription
	for _, pr := range snap.Providers {
		s := toolSubscription{Machine: machine, Agent: pr.Kind, Name: pr.Label, Plan: pr.Plan, Status: pr.Status}
		if locked {
			s.Reason = ""
		} else {
			s.Name, s.Reason = mask.Mask(pr.Label), mask.Mask(pr.Reason)
		}
		for _, w := range pr.Windows {
			used := int(w.Percent + 0.5)
			item := toolWindow{Name: w.Label, Used: used, Left: max(100-used, 0), UsedUp: w.Limited || w.Percent >= 100}
			if item.UsedUp {
				item.Left = 0
			}
			if w.ResetsAt != nil {
				item.ResetsAt = p.when(*w.ResetsAt)
				item.Reset = !w.ResetsAt.After(now)
			}
			s.Windows = append(s.Windows, item)
		}
		if pr.UpdatedAt != nil {
			s.ReadAt = p.when(*pr.UpdatedAt)
			s.Old = now.Sub(*pr.UpdatedAt) > usageStaleAfter
		}
		if pr.Resets != nil {
			s.Resets = pr.Resets.Available
		}
		out = append(out, s)
	}
	return out
}

func readLimits(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	if err := decodeAction(input, &struct{}{}); err != nil {
		return nil, err
	}
	// While nothing can be masked the providers' own words and the runners'
	// names are left out.
	mask, err := o.maskerForWrite(ctx, "")
	locked := err != nil
	now := time.Now()
	var subs []toolSubscription
	var notes []string
	switch snap, ok := o.usageSnapshotFor(ctx, ""); {
	case o.Offline():
		notes = append(notes, "Delta Agent is in offline mode, so it reads no usage limits.")
	case !ok:
		notes = append(notes, "Delta Agent has no usage reading of this machine now.")
	default:
		subs = p.subscriptions("this server", snap, mask, locked, now)
	}
	runners, err := o.ListRunners(ctx)
	if err != nil {
		return nil, err
	}
	read := 0
	for _, r := range runners {
		if o.Offline() {
			break
		}
		// A name that cannot be masked now is left out; its limits are not.
		name := r.ID
		if !locked {
			name = mask.Mask(r.Name)
		}
		if !r.Connected {
			notes = append(notes, fmt.Sprintf("Runner %s is not connected, so its limits are not known.", name))
			continue
		}
		if read == maxToolRunners {
			notes = append(notes, "Not every runner was read.")
			break
		}
		read++
		if snap, ok := o.usageSnapshotFor(ctx, r.ID); ok {
			subs = append(subs, p.subscriptions("runner "+name, snap, mask, locked, now)...)
		}
	}
	return struct {
		Subscriptions sourceList[toolSubscription] `json:"subscriptions"`
		Notes         []string                     `json:"notes,omitempty"`
	}{listOf(subs, len(subs), maxToolList), notes}, nil
}

// --- search ----------------------------------------------------------------------

type toolTaskHit struct {
	toolTask
	ProjectID string `json:"project_id"`
	Project   string `json:"project"`
}

func readSearch(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		Query     string `json:"query"`
		ProjectID string `json:"project_id"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return nil, fmt.Errorf("%w: query is required", ErrInvalid)
	}
	projects, err := p.openProjects(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	shown := o.shownProjects(ctx, projects)
	var tasks []toolTaskHit
	var issues []toolWaitingIssue
	full := false
	for _, project := range projects {
		pr := shown[project.ID]
		hits, err := o.st.SearchTasks(ctx, project.ID, query, maxToolList)
		if err != nil {
			return nil, err
		}
		full = full || len(hits) == maxToolList
		for _, h := range hits {
			item := toolTaskOf(h.Task, newSecretMasker(nil))
			item.Title = pr.title(h.Task.Title)
			tasks = append(tasks, toolTaskHit{toolTask: item, ProjectID: project.ID, Project: pr.name})
		}
		if !o.moduleOn(ctx, project.ID, modules.Issues) {
			continue
		}
		list, err := o.ListIssues(ctx, store.IssueFilter{ProjectID: project.ID, Query: query})
		if err != nil {
			return nil, err
		}
		for _, iss := range list.Issues {
			issues = append(issues, toolWaitingIssue{ProjectID: project.ID, Project: pr.name, toolIssue: toolIssue{
				Issue: iss.Identifier, Title: pr.title(iss.Title), Status: string(iss.Status),
				Priority: priorityWord(iss.Priority), Updated: toolTime(iss.UpdatedAt),
			}})
		}
	}
	// The last changed first, across projects. Both times are RFC 3339 in UTC.
	slices.SortStableFunc(tasks, func(a, b toolTaskHit) int { return strings.Compare(b.Updated, a.Updated) })
	slices.SortStableFunc(issues, func(a, b toolWaitingIssue) int { return strings.Compare(b.Updated, a.Updated) })
	var notes []string
	if full {
		notes = append(notes, "A project has more matching tasks than were read: the task total is at least this.")
	}
	return fitted(func(text int) any {
		limit := maxToolList
		if text < 10<<10 {
			limit = 10
		}
		return struct {
			Tasks  sourceList[toolTaskHit]      `json:"tasks"`
			Issues sourceList[toolWaitingIssue] `json:"issues"`
			Notes  []string                     `json:"notes,omitempty"`
		}{listOf(tasks, len(tasks), limit), listOf(issues, len(issues), limit), notes}
	})
}

// --- insights --------------------------------------------------------------------

type toolSpend struct {
	Runs         int     `json:"runs"`
	CostUSD      float64 `json:"cost_usd"`
	APIKey       float64 `json:"api_key_usd"`
	Subscription float64 `json:"subscription_usd"`
}

func toolSpendOf(s model.InsightSpend) toolSpend {
	return toolSpend{Runs: s.Runs, CostUSD: cents(s.CostUSD), APIKey: cents(s.APIKeyUSD), Subscription: cents(s.SubscriptionUSD)}
}

func cents(usd float64) float64 { return float64(int64(usd*100+0.5)) / 100 }

type toolWeek struct {
	Week string `json:"week"`
	toolSpend
}

func toolWeeks(weeks []model.InsightWeek, spend []model.InsightSpend) []toolWeek {
	out := []toolWeek{}
	for i, w := range weeks {
		if i < len(spend) {
			out = append(out, toolWeek{w.Label, toolSpendOf(spend[i])})
		}
	}
	return out
}

func readInsights(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	var in struct {
		ProjectID string `json:"project_id"`
		Weeks     int    `json:"weeks"`
	}
	if err := decodeAction(input, &in); err != nil {
		return nil, err
	}
	if in.Weeks <= 0 {
		in.Weeks = defaultToolWeeks
	}
	if strings.TrimSpace(in.ProjectID) == "" {
		return readAllInsights(ctx, o, p, in.Weeks)
	}
	project, err := p.project(ctx, o, in.ProjectID)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	data, err := o.ProjectInsights(ctx, project.ID, in.Weeks, p.reader.Zone)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, a := range data.Agents {
		names[a.Key] = mask.Mask(a.Name)
	}
	type agent struct {
		Agent string `json:"agent"`
		toolSpend
		Outcomes *model.InsightOutcome `json:"tasks,omitempty"`
	}
	outcomes := map[string]model.InsightOutcome{}
	for _, a := range data.Outcomes.Agents {
		outcomes[a.Agent] = a.InsightOutcome
	}
	var agents []agent
	for _, a := range data.Cost.Agents {
		row := agent{Agent: names[a.Agent], toolSpend: toolSpendOf(a.Total)}
		if out, ok := outcomes[a.Agent]; ok {
			row.Outcomes = &out
		}
		agents = append(agents, row)
	}
	type modelRow struct {
		Agent string `json:"agent_kind"`
		Model string `json:"model,omitempty"`
		toolSpend
	}
	var models []modelRow
	for _, m := range data.Cost.Models {
		models = append(models, modelRow{m.Kind, mask.Mask(m.Model), toolSpendOf(m.Total)})
	}
	type schedule struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
		model.InsightOutcome
		Skipped int    `json:"skipped"`
		Failed  int    `json:"create_failed"`
		Last    string `json:"last_outcome,omitempty"`
	}
	var schedules []schedule
	for _, s := range data.Schedules {
		row := schedule{Name: truncate(mask.Mask(s.Name), 120), Enabled: s.Enabled, InsightOutcome: s.InsightOutcome, Skipped: s.Skipped, Failed: s.CreateFailed}
		if s.Last != nil {
			row.Last = s.Last.Outcome
		}
		schedules = append(schedules, row)
	}
	type run struct {
		TaskID string  `json:"task_id"`
		Title  string  `json:"title"`
		Cost   float64 `json:"cost_usd"`
	}
	var runs []run
	c := data.Context
	for _, r := range c.Runs {
		runs = append(runs, run{r.TaskID, truncate(mask.Mask(r.TaskTitle), 120), cents(r.CostUSD)})
	}
	c.Runs = nil
	return struct {
		Project   string               `json:"project"`
		From      string               `json:"from"`
		To        string               `json:"to"`
		Timezone  string               `json:"timezone"`
		Total     toolSpend            `json:"total"`
		Tokens    model.InsightTokens  `json:"tokens"`
		Weeks     []toolWeek           `json:"weeks"`
		Agents    sourceList[agent]    `json:"agents"`
		Models    sourceList[modelRow] `json:"models"`
		Waits     [2]toolWait          `json:"waited_on_the_person"`
		Tasks     model.InsightOutcome `json:"tasks_created"`
		Context   model.InsightContext `json:"context_use"`
		TopRuns   sourceList[run]      `json:"runs_that_stand_out"`
		Schedules sourceList[schedule] `json:"schedules"`
		Screen    string               `json:"screen"`
	}{
		project.Name, p.when(data.From), p.when(data.To), data.TimezoneName,
		toolSpendOf(data.Cost.Total), data.Cost.Total.Tokens, toolWeeks(data.Weeks, data.Cost.Weeks),
		listOf(agents, len(agents), maxToolAgents), listOf(models, len(models), maxToolModels),
		[2]toolWait{{"needs_input", data.Waits.NeedsInput}, {"review", data.Waits.Review}},
		data.Outcomes.Total, c, listOf(runs, len(runs), maxToolRuns),
		listOf(schedules, len(schedules), maxToolSchedules), screenInsights,
	}, nil
}

type toolWait struct {
	State string `json:"state"`
	model.InsightWaitStats
}

// readAllInsights is the All projects page over the projects the turn
// reaches only: its totals are of those, and unfiled tasks are not in them.
func readAllInsights(ctx context.Context, o *Orchestrator, p *actionPerson, weeks int) (any, error) {
	projects, err := p.openProjects(ctx, o, "")
	if err != nil {
		return nil, err
	}
	open := map[string]bool{}
	for _, pr := range projects {
		open[pr.ID] = true
	}
	data, err := o.CrossProjectInsights(ctx, weeks, p.reader.Zone)
	if err != nil {
		return nil, err
	}
	type project struct {
		ID   string `json:"project_id"`
		Name string `json:"project"`
		toolSpend
	}
	var rows []project
	var total model.InsightSpend
	weekly := make([]model.InsightSpend, len(data.Weeks))
	for _, row := range data.Projects {
		if !open[row.ProjectID] {
			continue
		}
		rows = append(rows, project{row.ProjectID, row.Name, toolSpendOf(row.Total)})
		addToolSpend(&total, row.Total)
		for i := range min(len(weekly), len(row.Weeks)) {
			addToolSpend(&weekly[i], row.Weeks[i])
		}
	}
	return struct {
		From     string              `json:"from"`
		To       string              `json:"to"`
		Timezone string              `json:"timezone"`
		Total    toolSpend           `json:"total"`
		Weeks    []toolWeek          `json:"weeks"`
		Projects sourceList[project] `json:"projects"`
		Note     string              `json:"note"`
		Screen   string              `json:"screen"`
	}{
		p.when(data.From), p.when(data.To), data.TimezoneName, toolSpendOf(total), toolWeeks(data.Weeks, weekly),
		listOf(rows, len(rows), maxToolList),
		"The totals are of the projects you can use here only.", screenAllProjects,
	}, nil
}

func addToolSpend(sum *model.InsightSpend, s model.InsightSpend) {
	sum.Runs += s.Runs
	sum.CostUSD += s.CostUSD
	sum.APIKeyUSD += s.APIKeyUSD
	sum.SubscriptionUSD += s.SubscriptionUSD
}

// --- members, connections and runners --------------------------------------------

// accessMask reads the input of a list that takes none and gives the masker
// of the names in it.
func accessMask(ctx context.Context, o *Orchestrator, input json.RawMessage) (*secretMasker, error) {
	if err := decodeAction(input, &struct{}{}); err != nil {
		return nil, err
	}
	return o.maskerForWrite(ctx, "")
}

func readMembers(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	mask, err := accessMask(ctx, o, input)
	if err != nil {
		return nil, err
	}
	type member struct {
		Username string   `json:"username"`
		Name     string   `json:"name,omitempty"`
		Role     string   `json:"role"`
		Disabled bool     `json:"disabled,omitempty"`
		You      bool     `json:"the_person,omitempty"`
		Every    bool     `json:"every_project,omitempty"`
		Projects []string `json:"projects,omitempty"`
	}
	var out []member
	screen := ""
	if p.isAdmin() {
		users, err := o.ListUsers(ctx)
		if err != nil {
			return nil, err
		}
		open, err := p.openProjects(ctx, o, "")
		if err != nil {
			return nil, err
		}
		names := map[string]string{}
		for _, pr := range open {
			names[pr.ID] = pr.Name
		}
		for _, u := range users {
			m := member{Username: mask.Mask(u.Username), Name: mask.Mask(u.DisplayName), Role: u.Role,
				Disabled: u.Disabled(), You: u.ID == p.reader.Person.UserID, Every: !limitedAccount(u)}
			if !m.Every {
				for _, g := range u.Projects {
					if name, ok := names[g.ProjectID]; ok {
						m.Projects = append(m.Projects, name+" ("+g.Role+")")
					}
				}
			}
			out = append(out, m)
		}
		screen = screenMembers
	} else {
		users, err := o.UserDirectory(ctx)
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			out = append(out, member{Username: mask.Mask(u.Username), Name: mask.Mask(u.DisplayName), Role: u.Role,
				Disabled: u.Disabled, You: u.ID == p.reader.Person.UserID})
		}
	}
	note := "Only an admin changes members."
	if len(out) == 0 {
		note, screen = "There are no accounts: one operator uses this Delta Agent.", screenMembers
	}
	return struct {
		Members sourceList[member] `json:"members"`
		Note    string             `json:"note"`
		Screen  string             `json:"screen,omitempty"`
	}{listOf(out, len(out), 100), note, screen}, nil
}

func readConnections(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	mask, err := accessMask(ctx, o, input)
	if err != nil {
		return nil, err
	}
	conns, err := o.ListConnections(ctx)
	if err != nil {
		return nil, err
	}
	open, err := p.openProjects(ctx, o, "")
	if err != nil {
		return nil, err
	}
	named := func(ids []string) (out []string) {
		for _, pr := range open {
			if slices.Contains(ids, pr.ID) {
				out = append(out, pr.Name)
			}
		}
		return out
	}
	type connection struct {
		ID       string   `json:"connection_id,omitempty"`
		Name     string   `json:"name"`
		Kind     string   `json:"kind"`
		Enabled  bool     `json:"enabled"`
		Problem  string   `json:"problem,omitempty"`
		Every    bool     `json:"every_project,omitempty"`
		Projects []string `json:"projects,omitempty"`
		OptedOut []string `json:"switched_off_in,omitempty"`
		Agents   []string `json:"agents,omitempty"`
		Values   []string `json:"value_names,omitempty"`
	}
	var out []connection
	for _, c := range conns {
		item := connection{Name: mask.Mask(c.Name), Kind: string(c.Kind), Enabled: c.Enabled,
			Every: c.Scope != model.ShareProjects, OptedOut: named(c.DisabledProjects), Agents: c.Agents}
		if !item.Every {
			// One of other projects only is not for this turn to name.
			if item.Projects = named(c.Projects); len(item.Projects) == 0 {
				continue
			}
		}
		if p.reader.Administers {
			item.ID, item.Values = c.ID, append(slices.Clone(c.EnvKeys), c.HeaderKeys...)
		}
		switch {
		case c.Locked:
			item.Problem = "locked until the secrets key is opened"
		case c.Unreadable:
			item.Problem = "its credentials cannot be read"
		}
		out = append(out, item)
	}
	note := "Only an admin changes connections."
	if p.reader.Administers {
		note = saveConnectionName + " proposes a new connection or a change, on a card the person accepts."
	}
	return struct {
		Connections sourceList[connection] `json:"connections"`
		Note        string                 `json:"note"`
		Screen      string                 `json:"screen"`
	}{listOf(out, len(out), 60), note, screenConnections}, nil
}

func readRunners(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (any, error) {
	mask, err := accessMask(ctx, o, input)
	if err != nil {
		return nil, err
	}
	runners, err := o.ListRunners(ctx)
	if err != nil {
		return nil, err
	}
	type runner struct {
		Name      string   `json:"name"`
		Connected bool     `json:"connected"`
		LastSeen  string   `json:"last_seen,omitempty"`
		Labels    []string `json:"labels,omitempty"`
		Agents    []string `json:"agents,omitempty"`
		OS        string   `json:"os,omitempty"`
		Mismatch  bool     `json:"version_differs_from_server,omitempty"`
		Active    int      `json:"running_tasks"`
		Max       int      `json:"own_task_limit,omitempty"`
	}
	var out []runner
	for _, r := range runners {
		shared := runnerOption(r, mask)
		item := runner{Name: shared.Name, Connected: r.Connected, Labels: shared.Labels, Agents: shared.Agents, OS: mask.Mask(r.OS),
			Mismatch: r.VersionMismatch, Active: r.Active, Max: r.MaxConcurrent}
		if r.LastSeenAt != nil && !r.Connected {
			item.LastSeen = p.when(*r.LastSeenAt)
		}
		out = append(out, item)
	}
	return struct {
		Runners sourceList[runner] `json:"runners"`
		Note    string             `json:"note"`
		Screen  string             `json:"screen"`
	}{listOf(out, len(out), 60), "Only an admin changes runners.", screenRunners}, nil
}
