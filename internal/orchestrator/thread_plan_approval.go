package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Approving a plan (thread_plans.go) creates its issues, once.
//
//   - For a project that exists all issues are made in the transaction that
//     marks the plan created (store.FilePlan): either all of them are there or
//     none is, and a second approval, also after a lost answer or a restart,
//     finds the plan created.
//   - A new project comes first, with what create_project does and its checks
//     (checkNewProject, beginNewProject): the plan is creating until its
//     folder is made or its repository cloned. The project's id follows from
//     the plan's, so it is made once.
//   - When that fails there are no issues and the plan is a draft again, with
//     the reason. When only the issues fail, the plan keeps the project, says
//     so, and the next approval goes on from there (settlePlanProject).
//   - A server that stopped in between settles it at boot (recoverThreadPlans).
//   - The checks are those of accepting a card (acceptAction): the reader of
//     this request and the owner as they are now, the agent and its link, and
//     the pauses.

// PlanApproval is what the owner approves.
type PlanApproval struct {
	Revision int `json:"revision"`
	// Start has the work of the plan start by itself, as each issue's
	// blockers are finished.
	Start bool `json:"start"`
	// Tracker is the external tracker the outline named. An approval that
	// would reach one it did not name is refused.
	Tracker string `json:"tracker"`
	// RunsIn is where the project that is made with the plan runs its tasks
	// (ProjectInput.RunsIn): required for a plan that makes one, and for no
	// other.
	RunsIn string `json:"runs_in"`
}

var errPlanUnlinked = fmt.Errorf("%w: this agent is not linked to the plan's project, so it cannot start its work; approve the plan without starting it", ErrInvalid)

// ApproveThreadPlan creates the issues of a draft. A repeat for the same
// revision returns the plan as it is by now. A plan that comes back as a draft
// says in Error why its project or its issues were not made.
func (o *Orchestrator) ApproveThreadPlan(ctx context.Context, owner, thread, id string, in PlanApproval, reader SourceReader) (*model.AgentPlan, error) {
	plan, err := o.st.GetAgentPlan(ctx, owner, thread, id)
	if err != nil {
		return nil, err
	}
	if plan.Revision != in.Revision {
		return nil, planErr(store.ErrPlanStale)
	}
	if plan.State == model.PlanDraft {
		p, err := o.actionPerson(ctx, owner, thread)
		if err != nil {
			return nil, err
		}
		if p.paused {
			return nil, ErrAgentPaused
		}
		// A closed tab does not cut it off half-way.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(p.acting(ctx)), actionTimeout)
		defer cancel()
		if plan.NewProject != nil {
			plan, err = o.approveWithProject(ctx, p, plan, in, reader)
		} else {
			plan, err = o.approveInProject(ctx, p, plan, in, reader)
		}
		if err != nil {
			return nil, planErr(err)
		}
	}
	return o.describedPlan(ctx, owner, thread, plan, reader)
}

func (o *Orchestrator) approveInProject(ctx context.Context, p *actionPerson, plan *model.AgentPlan, in PlanApproval, reader SourceReader) (*model.AgentPlan, error) {
	if in.RunsIn != "" {
		return nil, fmt.Errorf("%w: runs_in is for a plan that creates a project", ErrInvalid)
	}
	if !reader.reaches(plan.ProjectID) || !p.reader.reaches(plan.ProjectID) {
		return nil, errProjectClosed
	}
	if err := o.pauseRefusal(ctx, plan.ProjectID); err != nil {
		return nil, err
	}
	if in.Start && !p.agent.Allows(plan.ProjectID) {
		return nil, errPlanUnlinked
	}
	tracker, err := o.planTracker(ctx, plan.ProjectID)
	if err != nil {
		return nil, err
	}
	if tracker != "" && tracker != in.Tracker {
		return nil, &ThreadPlanError{"plan_stale", "these issues would now be created in " + tracker + " too: look at the plan again"}
	}
	return o.filePlan(ctx, p, plan, plan.ProjectID, store.PlanStart{On: in.Start, Level: p.level})
}

// filePlan creates the issues of a plan in the project.
func (o *Orchestrator) filePlan(ctx context.Context, p *actionPerson, plan *model.AgentPlan, project string, start store.PlanStart) (*model.AgentPlan, error) {
	into, err := p.planProject(ctx, o, plan.ID, project)
	if err != nil {
		return nil, err
	}
	parent, items := plan.Parent, slices.Clone(plan.Items)
	if err := o.checkPlanIssues(ctx, into.ID, &parent, items); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	issue := func(in model.PlanIssue) model.Issue {
		return model.Issue{ProjectID: into.ID, Title: in.Title, Description: in.Description, Priority: in.Priority, Labels: in.Labels,
			Status: model.IssueTodo, Source: model.IssueSourceAgentThread, CreatedAt: now, UpdatedAt: now}
	}
	filing := store.PlanFiling{Owner: p.owner, ThreadID: p.thread, PlanID: plan.ID, Revision: plan.Revision, From: plan.State,
		ProjectID: into.ID, Parent: issue(parent), Items: map[string]model.Issue{}, Start: start}
	for _, item := range items {
		filing.Items[item.ID] = issue(item.PlanIssue)
	}
	o.issueMu.Lock()
	made, filed, err := o.st.FilePlan(ctx, filing, deriveIssuePrefix(into.Name))
	o.issueMu.Unlock()
	if err != nil {
		return nil, err
	}
	for _, id := range filed {
		iss, err := o.st.GetIssue(ctx, id)
		if err != nil {
			o.log.Warn("read an issue of a plan", "issue", id, "err", err)
			continue
		}
		o.issueCreated(ctx, iss)
		// The person accepted it, so it goes where their own issues go.
		o.noteIssueTracker(id, true)
	}
	o.kickPlanStarts()
	return made, o.threadChanged(p.owner, p.thread, len(filed) > 0, nil)
}

func (o *Orchestrator) approveWithProject(ctx context.Context, p *actionPerson, plan *model.AgentPlan, in PlanApproval, reader SourceReader) (*model.AgentPlan, error) {
	if !reader.CreatesProjects || !p.reader.CreatesProjects {
		return nil, errNoNewProjects
	}
	if _, err := checkRunsIn(in.RunsIn); err != nil {
		return nil, err
	}
	create, clone, err := o.checkNewProject(ctx, p, createProjectInput(*plan.NewProject))
	if err == nil {
		err = o.projectFits(ctx, p, create)
	}
	if err != nil {
		return nil, err
	}
	if in.Start && create.Unlinked {
		return nil, errPlanUnlinked
	}
	// What would refuse the issues does so before the project is made.
	parent, items := plan.Parent, slices.Clone(plan.Items)
	if err := o.checkPlanIssues(ctx, "", &parent, items); err != nil {
		return nil, err
	}
	runsIn, err := o.canRunIn(ctx, in.RunsIn, sandboxPlace{}, "the project was not created")
	if err != nil {
		return nil, err
	}
	begun, mine, err := o.st.BeginPlanProject(ctx, p.owner, p.thread, plan.ID, plan.Revision, store.PlanStart{On: in.Start, Level: p.level})
	if err != nil || !mine {
		return begun, err // another approval is making it
	}
	if err := o.threadChanged(p.owner, p.thread, true, nil); err != nil {
		return nil, err
	}
	project, err := o.beginNewProject(ctx, p, plan.ID, create, runsIn, clone, func(ctx context.Context, work *folderWork, cause error) (func(), error) {
		return o.endPlanClone(ctx, p.owner, p.thread, plan.ID, create, runsIn, work, cause)
	})
	if errors.Is(err, errGoesOn) {
		return begun, nil
	}
	return o.settlePlanProject(ctx, p.owner, p.thread, plan.ID, project, err)
}

// endPlanClone finishes the project or cleanup for a plan's clone and returns
// what settles the plan once the clone job is no longer running.
func (o *Orchestrator) endPlanClone(ctx context.Context, owner, thread, id string, in createProjectInput, runsIn string, work *folderWork, cause error) (func(), error) {
	project, stopped, err := o.endNewProjectClone(ctx, owner, thread, id, in, runsIn, work, cause)
	jobErr := err
	if stopped {
		jobErr = cause
	}
	if stopped && o.schedCtx.Err() != nil {
		return nil, jobErr // nobody stopped it but the server: the next one settles it
	}
	return func() {
		if _, settleErr := o.settlePlanProject(ctx, owner, thread, id, project, err); settleErr != nil && !errors.Is(settleErr, store.ErrNotFound) {
			o.log.Error("settle a plan after its clone", "plan", id, "err", settleErr)
		}
	}, jobErr
}

// settlePlanProject creates the issues of a plan whose project was made, or
// takes it back to a draft that says what is there and what is not.
func (o *Orchestrator) settlePlanProject(ctx context.Context, owner, thread, id, project string, cause error) (*model.AgentPlan, error) {
	plan, err := o.st.GetAgentPlan(ctx, owner, thread, id)
	if err != nil {
		return nil, err
	}
	if errors.Is(cause, errProjectUnsure) {
		// It stays as it is: the next boot looks up what became of it.
		o.log.Error("the project of a plan may have been created", "plan", id, "err", cause)
		return plan, nil
	}
	if cause == nil {
		// Read again: the agent is linked to the project by now.
		p, err := o.actionOwner(ctx, owner, thread)
		if err == nil {
			plan, err = o.filePlan(p.acting(ctx), p, plan, project, store.PlanStart{})
		}
		if err == nil {
			return plan, nil
		}
		cause = err
	}
	plan, changed, err := o.st.FailPlan(ctx, owner, thread, id, project, o.actionProblem(ctx, "approve a plan", cause))
	return plan, o.threadChanged(owner, thread, changed, err)
}

// recoverThreadPlans settles the plans a stopped server was making the project
// of.
func (o *Orchestrator) recoverThreadPlans(ctx context.Context) {
	plans, err := o.st.CreatingPlans(ctx)
	if err != nil {
		o.log.Error("read interrupted plans", "err", err)
		return
	}
	for _, p := range plans {
		made, err := o.st.GetProject(ctx, projectIDFor(p.Plan.ID))
		switch {
		case err == nil:
			_, err = o.settlePlanProject(ctx, p.Owner, p.Thread, p.Plan.ID, made.ID, nil)
		case errors.Is(err, store.ErrNotFound):
			if p.Plan.NewProject != nil {
				o.removeUnfinished(createProjectInput(*p.Plan.NewProject), p.Plan.ID)
			}
			_, err = o.settlePlanProject(ctx, p.Owner, p.Thread, p.Plan.ID, "", conflict("Delta Agent stopped before the project was made"))
		}
		if err != nil {
			o.log.Error("settle an interrupted plan", "plan", p.Plan.ID, "err", err)
		}
	}
}

// SetThreadPlanStarts lets the work of a created plan start by itself from now
// on, or stops further starts. What has started goes on.
func (o *Orchestrator) SetThreadPlanStarts(ctx context.Context, owner, thread, id string, on bool, reader SourceReader) (*model.AgentPlan, error) {
	start := store.PlanStart{On: on}
	if on {
		p, err := o.actionOwner(ctx, owner, thread)
		if err != nil {
			return nil, err
		}
		start.Level = p.level
	}
	plan, changed, err := o.st.SetPlanStarts(ctx, owner, thread, id, start)
	if err := o.threadChanged(owner, thread, changed, planErr(err)); err != nil {
		return nil, err
	}
	if on {
		o.kickPlanStarts()
	}
	return o.describedPlan(ctx, owner, thread, plan, reader)
}
