package orchestrator

import (
	"context"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Waiting on me: what needs the person asking. The questions of
// blocked tasks and the turns in review that reach them (their tasks, the
// tasks they watch, and what their notification preferences add: the
// unowned tasks or every task), the bake-offs that are ready to compare,
// routed the same way, and the open issues assigned to them. It is
// the list their alerts are about, so a person who missed a notification
// finds it here. Without an account it is the single operator's: every
// blocked task, every task in review, and the issues assigned to "me".

// waitingTaskLimit bounds the blocked and settled tasks read for the view;
// waitingIssueLimit the issues it lists.
const (
	waitingTaskLimit  = 500
	waitingIssueLimit = 200
	// waitingBakeOffLimit bounds the undecided bake-offs read for the view.
	waitingBakeOffLimit = 200
)

// WaitingTask is one task that waits on the person, as a dashboard card.
type WaitingTask struct {
	model.DashboardRun
	ProjectID string `json:"project_id,omitempty"`
	// Why is why it waits on them: briefed, watching, unowned, all, or
	// operator without an account.
	Why string `json:"why"`
}

// WaitingBakeOff is one bake-off that is ready to compare: a person keeps a
// contender or closes it.
type WaitingBakeOff struct {
	model.OpenBakeOff
	// Why is why it waits on them, as for a task: they started it (briefed),
	// watch a contender, or asked for unowned or every task.
	Why string `json:"why"`
}

// WaitingIssue is one open issue assigned to the person.
type WaitingIssue struct {
	ID         string            `json:"id"`
	ProjectID  string            `json:"project_id"`
	Identifier string            `json:"identifier"`
	Title      string            `json:"title"`
	Status     model.IssueStatus `json:"status"`
	Priority   int               `json:"priority"`
	UpdatedAt  time.Time         `json:"updated_at"`
}

// WaitingCounts sums the lists up, for the rail's badge.
type WaitingCounts struct {
	Questions int `json:"questions"`
	Review    int `json:"review"`
	BakeOffs  int `json:"bake_offs"`
	Issues    int `json:"issues"`
	Total     int `json:"total"`
}

// WaitingOnMe is GET /api/waiting.
type WaitingOnMe struct {
	// Personal is false without a signed-in account: the lists then hold
	// everything, as for the single operator.
	Personal bool `json:"personal"`
	// Tasks is the person's choice of whose tasks reach them (mine,
	// unowned or all); empty without an account.
	Tasks     string        `json:"tasks,omitempty"`
	Questions []WaitingTask `json:"questions"`
	Review    []WaitingTask `json:"review"`
	// BakeOffs are ready to compare. Their contenders in review are in
	// Review too.
	BakeOffs    []WaitingBakeOff `json:"bake_offs"`
	Issues      []WaitingIssue   `json:"issues"`
	Counts      WaitingCounts    `json:"counts"`
	GeneratedAt time.Time        `json:"generated_at"`
}

// waitingIssueStatuses are the open statuses an assignee works through:
// triage is the human's to accept first, deferred is put off, done and cancelled are over.
var waitingIssueStatuses = []model.IssueStatus{
	model.IssueBacklog, model.IssueTodo, model.IssueInProgress, model.IssueInReview,
}

// WaitingOn lists what waits on p, in one project or (projectID empty)
// across every project.
func (o *Orchestrator) WaitingOn(ctx context.Context, p Person, projectID string) (*WaitingOnMe, error) {
	projectID = strings.TrimSpace(projectID)
	out := &WaitingOnMe{
		Personal: p.signedIn(), Questions: []WaitingTask{}, Review: []WaitingTask{},
		BakeOffs: []WaitingBakeOff{}, Issues: []WaitingIssue{},
		GeneratedAt: time.Now().UTC(),
	}
	reader, err := o.waitingReader(ctx, p)
	if err != nil {
		return nil, err
	}
	out.Tasks = reader.person.prefs.Tasks

	tasks, err := o.st.ListTasks(ctx, store.TaskFilter{
		ProjectID: projectID,
		Statuses:  []model.TaskStatus{model.TaskNeedsInput, model.TaskReview},
		ToReview:  true,
		Limit:     waitingTaskLimit,
	})
	if err != nil {
		return nil, err
	}
	pendingSecrets, err := o.st.PendingSecretRequestCounts(ctx)
	if err != nil {
		o.dashboardWarn(ctx, "waiting: secret requests", err)
	}
	// A question of the sandbox waits for a person while its task works on.
	questions := o.pendingQuestions(ctx)
	asking, err := o.askingTasks(ctx, projectID, questions, nil)
	if err != nil {
		return nil, err
	}
	tasks = append(tasks, asking...)
	usages := o.loadTaskUsages(ctx, taskIDsOf(tasks))
	for _, t := range tasks {
		why := reader.task(ctx, t)
		if why == "" {
			continue
		}
		run, _ := o.st.LatestRun(ctx, t.ID)
		if run == nil {
			continue
		}
		wt := WaitingTask{DashboardRun: o.dashboardRun(ctx, t, *run, pendingSecrets[t.ID], usages[t.ID]), ProjectID: t.ProjectID, Why: why}
		askedBy(&wt.DashboardRun, questions[t.ID])
		// An agent can end its turn while its question waits.
		if t.Status != model.TaskReview || wt.PendingSandboxQuestions > 0 {
			out.Questions = append(out.Questions, wt)
		} else {
			out.Review = append(out.Review, wt)
		}
	}
	sortWaiting(out.Questions)
	sortWaiting(out.Review)

	open, contenders, err := o.openBakeOffs(ctx, projectID, waitingBakeOffLimit)
	if err != nil {
		return nil, err
	}
	for _, b := range open {
		if b.State != model.BakeOffReady {
			continue
		}
		why := reader.bakeOff(ctx, b, contenders[b.ID])
		if why == "" {
			continue
		}
		out.BakeOffs = append(out.BakeOffs, WaitingBakeOff{OpenBakeOff: b, Why: why})
	}
	slices.SortStableFunc(out.BakeOffs, func(a, b WaitingBakeOff) int {
		return a.LastActivityAt.Compare(b.LastActivityAt)
	})

	assignee := model.AssigneeMe
	if p.signedIn() {
		assignee = p.UserID
	}
	issues, err := o.st.ListIssues(ctx, store.IssueFilter{
		ProjectID: projectID, Statuses: waitingIssueStatuses, Assignees: []string{assignee},
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(issues, func(a, b model.Issue) int {
		if ra, rb := issuePriorityRank(a.Priority), issuePriorityRank(b.Priority); ra != rb {
			return ra - rb
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	for _, iss := range issues {
		if len(out.Issues) == waitingIssueLimit {
			break
		}
		// An issue left assigned to a person in a project they no longer
		// reach stays out of their list.
		if p.signedIn() && !reader.person.reachesProject(iss.ProjectID) {
			continue
		}
		out.Issues = append(out.Issues, WaitingIssue{
			ID: iss.ID, ProjectID: iss.ProjectID, Identifier: iss.Identifier, Title: iss.Title,
			Status: iss.Status, Priority: iss.Priority, UpdatedAt: iss.UpdatedAt,
		})
	}
	out.Counts = WaitingCounts{
		Questions: len(out.Questions), Review: len(out.Review), BakeOffs: len(out.BakeOffs), Issues: len(out.Issues),
		Total: len(out.Questions) + len(out.Review) + len(out.BakeOffs) + len(out.Issues),
	}
	return out, nil
}

// waitingReader tells why tasks and bake-offs wait on one person: what the
// waiting list and the notification tray show.
type waitingReader struct {
	p       Person
	person  personNotify // zero without an account
	watched map[string]bool
	owners  ownerMemo
}

func (o *Orchestrator) waitingReader(ctx context.Context, p Person) (waitingReader, error) {
	r := waitingReader{p: p, watched: map[string]bool{}, owners: ownerMemo{o: o, owners: map[string]string{}}}
	if !p.signedIn() {
		return r, nil
	}
	var err error
	if r.person, err = o.accountPerson(ctx, p); err != nil {
		return r, err
	}
	watches, err := o.st.WatchedTasks(ctx, p.UserID)
	if err != nil {
		return r, err
	}
	for _, w := range watches {
		r.watched[w.TaskID] = true
	}
	return r, nil
}

// task is why t waits on the person, "" when it does not.
func (r waitingReader) task(ctx context.Context, t model.Task) string {
	if !r.p.signedIn() {
		return whyOperator
	}
	a := audience{owner: r.owners.of(ctx, t, 0), watchers: map[string]bool{r.p.UserID: r.watched[t.ID]},
		inProject: true, project: t.ProjectID}
	return a.why(r.person)
}

// bakeOff is why b waits on the person, "" when it does not.
func (r waitingReader) bakeOff(ctx context.Context, b model.OpenBakeOff, contenders []model.Task) string {
	if !r.p.signedIn() {
		return whyOperator
	}
	a := audience{watchers: map[string]bool{}, inProject: true, project: b.ProjectID}
	for _, t := range contenders {
		if a.owner == "" {
			a.owner = r.owners.of(ctx, t, 0)
		}
		if r.watched[t.ID] {
			a.watchers[r.p.UserID] = true
		}
	}
	return a.why(r.person)
}

// sortWaiting puts the task that has waited longest first, as the
// dashboard orders what wants a human.
func sortWaiting(list []WaitingTask) {
	slices.SortStableFunc(list, func(a, b WaitingTask) int {
		return a.LastActivityAt.Compare(b.LastActivityAt)
	})
}

// issuePriorityRank orders urgent first and "no priority" last.
func issuePriorityRank(priority int) int {
	if priority == model.PriorityNone {
		return 99
	}
	return priority
}

// ownerMemo is taskOwner over many tasks: a parent several subtasks share is
// read once.
type ownerMemo struct {
	o      *Orchestrator
	owners map[string]string
}

func (m ownerMemo) of(ctx context.Context, t model.Task, depth int) string {
	if owner, ok := m.owners[t.ID]; ok {
		return owner
	}
	owner := ""
	switch {
	case t.CreatedByUserID != "":
		owner = t.CreatedByUserID
	case t.CreatedByTaskID != "" && depth < maxOwnerDepth:
		if parent, err := m.o.st.GetTask(ctx, t.CreatedByTaskID); err == nil && parent != nil {
			owner = m.of(ctx, *parent, depth+1)
		}
	}
	m.owners[t.ID] = owner
	return owner
}
