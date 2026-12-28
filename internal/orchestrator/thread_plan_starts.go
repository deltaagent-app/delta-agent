package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// The work of an approved plan (thread_plans.go) starts by itself when the
// person chose that: each issue once everything it waits for is finished.
//
//   - It is read from Work each time, by one loop: after a change of a task or
//     an issue, and now and then by itself, which finds what a stopped server
//     missed and what was merged outside Delta Agent. Who finished an issue
//     makes no difference.
//   - Finished is done and merged (branchWait): a next task branches off the
//     repository as it is, so it would not have the work of one that is only in
//     review, or done on a branch of its own. Done is the issue: a person closes
//     it, or the agent on Autopilot that finished its task (thread_plan_close.go).
//   - A start is the action start_issue, made without a model turn: as the
//     person, marked with the agent, with the same checks (planStartIssue).
//     planHold checks first what may have changed since they chose it.
//   - Its id follows from the item (planStartID), and the id of the task from
//     that, so an item starts once, also around a crash.
//   - The person said yes to all of the plan, so nothing asks again. What a
//     card would ask about, a limit of the agent, makes the item wait: never
//     more tasks at once than the agent may have open without asking.
//   - What cannot start now is tried again by itself; a start that failed only
//     when the person says so (SetThreadPlanStarts).

const (
	// planBoot is when a server first looks at the plans: what a stopped one
	// left is settled by then.
	planBoot = 10 * time.Second
	// planScan is the time to a look without a change, planRetry when
	// something waits for what tells of no change: a merge outside Delta
	// Agent, a machine that is away, a subscription.
	planScan, planRetry = 5 * time.Minute, time.Minute
	// planBranchTimeout bounds one look at a repository.
	planBranchTimeout = 20 * time.Second
	// planReason is the reason of a start whose item has none.
	planReason = "Part of an approved plan"
)

// planStarts is the state of the loop. mu is a leaf lock: publish takes it
// under o.mu.
type planStarts struct {
	kick chan struct{}
	once sync.Once
	// pass runs one pass at a time.
	pass sync.Mutex

	mu sync.Mutex
	// branches is what a look at the branch of a finished task found, "" for
	// merged.
	branches map[string]seenBranch
	// after holds an item back whose start was just refused, by action id.
	after map[string]time.Time
}

type seenBranch struct {
	why   string
	until time.Time
}

// kickPlanStarts has the loop look at every plan soon. It takes no lock: it is
// called under o.mu.
func (o *Orchestrator) kickPlanStarts() {
	select {
	case o.planStarts.kick <- struct{}{}:
	default:
	}
}

// notePlanTask is kickPlanStarts for a task that changed: its branch may be
// merged by now.
func (o *Orchestrator) notePlanTask(taskID string) {
	s := &o.planStarts
	s.mu.Lock()
	delete(s.branches, taskID)
	s.mu.Unlock()
	o.kickPlanStarts()
}

// planStartsResumed tries what was refused at once: a pause ended, of the
// server or of an agent.
func (o *Orchestrator) planStartsResumed() {
	s := &o.planStarts
	s.mu.Lock()
	s.after = nil
	s.mu.Unlock()
	o.kickPlanStarts()
}

// startPlanLoop runs SyncPlans from construction until Close.
func (o *Orchestrator) startPlanLoop() {
	if o.st == nil {
		return
	}
	o.planStarts.once.Do(func() {
		go func() {
			timer := time.NewTimer(planBoot)
			defer timer.Stop()
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-o.planStarts.kick:
					// Changes come together: finishing a task alone is several.
					select {
					case <-o.schedCtx.Done():
						return
					case <-time.After(o.timing.planQuiet):
					}
				case <-timer.C:
				}
				timer.Reset(o.SyncPlans(o.schedCtx, time.Now()))
			}
		}()
	})
}

// SyncPlans starts what may start of every plan whose work starts by itself
// and records what the rest waits for. It returns when to look again without a
// change.
func (o *Orchestrator) SyncPlans(ctx context.Context, now time.Time) time.Duration {
	o.planStarts.pass.Lock()
	defer o.planStarts.pass.Unlock()
	if ctx.Err() != nil || o.isClosed() {
		return time.Minute
	}
	plans, err := o.st.StartingPlans(ctx)
	if err != nil {
		o.planProblem(ctx, "", err)
		return planRetry
	}
	next := planScan
	for _, plan := range plans {
		soon, err := o.syncPlan(ctx, plan, now)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			o.planProblem(ctx, plan.Plan.ID, err)
			soon = true
		}
		if soon {
			next = planRetry
		}
	}
	return next
}

func (o *Orchestrator) planProblem(ctx context.Context, plan string, err error) {
	if ctx.Err() == nil && !o.isClosed() {
		o.log.Warn("start the work of a plan", "plan", plan, "err", err)
	}
}

// syncPlan does one plan. soon asks for a look within planRetry. A thread or
// project that was deleted meanwhile is store.ErrNotFound: its plan is gone.
func (o *Orchestrator) syncPlan(ctx context.Context, s store.OwnedPlan, now time.Time) (soon bool, err error) {
	p, hold, err := o.planHold(ctx, s)
	if err != nil {
		return false, err
	}
	acts, err := o.st.AgentActions(ctx, s.Owner, s.Thread)
	if err != nil {
		return false, err
	}
	started := map[string]string{}
	for _, a := range acts {
		started[a.ID] = a.State
	}
	waits := map[string]*model.PlanWait{}
	left := false
	for _, item := range s.Plan.Items {
		if state := started[planStartID(s.Plan.ID, item.ID)]; state != "" && state != model.ActionFailed {
			continue // once, whatever became of the task
		}
		iss, err := o.st.GetIssue(ctx, item.IssueID)
		if errors.Is(err, store.ErrNotFound) || err == nil && iss.Status.Closed() {
			continue
		}
		if err != nil {
			return false, err
		}
		left = true
		if hold != nil {
			continue
		}
		wait, err := o.planItemWait(ctx, s.Plan, item, iss, now)
		if err == nil && wait == nil && iss.Status == model.IssueTodo {
			wait, err = o.startPlanItem(ctx, p, s.Plan, item, iss, now)
		}
		if err != nil {
			return false, err
		}
		if wait != nil {
			waits[item.ID] = wait
			soon = soon || slices.Contains([]string{model.PlanWaitUnmerged, model.PlanWaitUncommitted, model.PlanWaitUnknown, model.PlanWaitUsage}, wait.Why)
		}
	}
	changed := false
	if left {
		changed, err = o.st.SetPlanWaits(ctx, s.Thread, s.Plan.ID, hold, waits)
	} else {
		changed, err = o.st.EndPlanStarts(ctx, s.Thread, s.Plan.ID)
	}
	return soon, o.threadChanged(s.Owner, s.Thread, changed, err)
}

// planHold is who the work of a plan starts for, or what keeps all of it from
// starting now. This is the one place that asks whether it still may.
func (o *Orchestrator) planHold(ctx context.Context, s store.OwnedPlan) (*actionPerson, *model.PlanWait, error) {
	held := func(why string) (*actionPerson, *model.PlanWait, error) { return nil, &model.PlanWait{Why: why}, nil }
	if s.Archived {
		return held(model.PlanHoldThread)
	}
	if o.pausedFor(s.Plan.ProjectID) != nil {
		return held(model.PlanHoldPaused)
	}
	p, err := o.actionOwner(ctx, s.Owner, s.Thread)
	switch {
	case errors.Is(err, errAccountBarred):
		return held(model.PlanHoldAccount)
	case errors.Is(err, ErrAgentUnavailable):
		return held(model.PlanHoldAgent)
	case err != nil:
		return nil, nil, err
	case p.paused:
		return held(model.PlanHoldAgentPaused)
	case p.level.Below(s.Plan.StartsLevel):
		return held(model.PlanHoldLevel)
	case !p.reader.reaches(s.Plan.ProjectID) || !p.reader.writes(s.Plan.ProjectID):
		return held(model.PlanHoldProject)
	case !p.agent.Allows(s.Plan.ProjectID):
		return held(model.PlanHoldLink)
	}
	var off *ModuleOffError
	switch _, err := o.proposalProject(ctx, s.Plan.ProjectID); {
	case errors.Is(err, ErrProjectArchived):
		return held(model.PlanHoldArchived)
	case errors.As(err, &off):
		return held(model.PlanHoldModule)
	case err != nil:
		return nil, nil, err
	}
	parent, err := o.st.GetIssue(ctx, s.Plan.Parent.IssueID)
	if errors.Is(err, store.ErrNotFound) || err == nil && parent.Status.Closed() {
		return held(model.PlanHoldParent)
	}
	return p, nil, err
}

// planItemWait is what an open issue of a plan waits for in Work, nil for
// nothing. One that somebody works on already waits for nothing either.
func (o *Orchestrator) planItemWait(ctx context.Context, plan *model.AgentPlan, item model.PlanItem, iss *model.Issue, now time.Time) (*model.PlanWait, error) {
	switch iss.Status {
	case model.IssueInProgress, model.IssueInReview:
		return nil, nil
	case model.IssueTodo:
	default:
		return &model.PlanWait{Why: model.PlanWaitParked}, nil
	}
	tasks, err := o.st.IssueTaskRows(ctx, iss.ProjectID, iss.ID)
	if err != nil {
		return nil, err
	}
	if len(tasks) > 0 {
		return &model.PlanWait{Why: model.PlanWaitTask}, nil
	}
	waits := map[string][]model.IssueRef{}
	note := func(why, issue string) { waits[why] = append(waits[why], model.IssueRef{ID: issue}) }
	for _, id := range iss.BlockedBy {
		why, err := o.blockerWait(ctx, id, now)
		if err != nil {
			return nil, err
		}
		if why != "" {
			note(why, id)
		}
	}
	// Deleting an issue takes it off the blockers in Work, but nobody has said
	// that its work is not needed.
	for _, other := range plan.Items {
		if !slices.Contains(item.BlockedBy, other.ID) || slices.Contains(iss.BlockedBy, other.IssueID) {
			continue
		}
		_, err := o.st.GetIssue(ctx, other.IssueID)
		if errors.Is(err, store.ErrNotFound) {
			note(model.PlanWaitGone, other.IssueID)
		} else if err != nil {
			return nil, err
		}
	}
	// What the person has to decide first, then what is furthest off.
	for _, why := range []string{model.PlanWaitCancelled, model.PlanWaitGone, model.PlanWaitIssueOpen, model.PlanWaitBlocked,
		model.PlanWaitUnmerged, model.PlanWaitUncommitted, model.PlanWaitUnknown} {
		if issues := waits[why]; issues != nil {
			return &model.PlanWait{Why: why, Issues: issues}, nil
		}
	}
	if item.Wait != nil && item.Wait.Why == model.PlanWaitFailed {
		return item.Wait, nil // until the person has it tried again
	}
	return nil, nil
}

// blockerWait is why an issue is not finished for the ones that wait for it,
// "" when it is.
func (o *Orchestrator) blockerWait(ctx context.Context, id string, now time.Time) (string, error) {
	iss, err := o.st.GetIssue(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return model.PlanWaitGone, nil
	case err != nil:
		return "", err
	case iss.Status == model.IssueCancelled:
		return model.PlanWaitCancelled, nil
	}
	rows, err := o.st.IssueTaskRows(ctx, iss.ProjectID, iss.ID)
	if err != nil {
		return "", err
	}
	// A task merges what its subtasks made. One that was given up counts only
	// when nothing else was made for the issue.
	on, finished := map[string]bool{}, false
	for _, r := range rows {
		on[r.Summary.ID] = true
		finished = finished || !gaveUp(r.Summary.Status)
	}
	if !iss.Status.Closed() {
		// What closePlanIssue did not close is the person's to close.
		if tasksOver(rows) {
			return model.PlanWaitIssueOpen, nil
		}
		return model.PlanWaitBlocked, nil
	}
	worst := ""
	for _, r := range rows {
		if on[r.Summary.ParentID] || finished && gaveUp(r.Summary.Status) {
			continue
		}
		switch why := o.branchWait(ctx, r.Summary, now); why {
		case "":
		case model.PlanWaitUnmerged:
			return why, nil
		default:
			worst = why
		}
	}
	return worst, nil
}

// branchWait is what is missing before the work of a task is in the branch it
// was meant for, "" for nothing. It asks the repository only now and then.
func (o *Orchestrator) branchWait(ctx context.Context, task model.IssueTaskSummary, now time.Time) string {
	if !task.Status.Terminal() && task.Status != model.TaskReview {
		return model.PlanWaitUnmerged // it is still at it
	}
	s := &o.planStarts
	s.mu.Lock()
	seen, ok := s.branches[task.ID]
	s.mu.Unlock()
	if ok && now.Before(seen.until) {
		return seen.why
	}
	ctx, cancel := context.WithTimeout(ctx, planBranchTimeout)
	defer cancel()
	branch, err := o.TaskBranch(ctx, task.ID)
	seen = seenBranch{until: now.Add(planRetry / 2)}
	switch {
	case errors.Is(err, ErrNoBranch) || errors.Is(err, ErrNotFound):
		// It made none, or it was removed, which is done after a merge.
	case err != nil:
		seen.why = model.PlanWaitUnknown
	case !branch.Branch.Merged:
		seen.why = model.PlanWaitUnmerged
	case branch.Isolated && branch.Branch.Checkout != nil && branch.Branch.Checkout.Dirty:
		seen.why = model.PlanWaitUncommitted
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.branches == nil || len(s.branches) > 1000 {
		s.branches = map[string]seenBranch{}
	}
	s.branches[task.ID] = seen
	return seen.why
}

// startPlanItem starts the work of an item whose issue waits for nothing, or
// returns what it waits for all the same.
func (o *Orchestrator) startPlanItem(ctx context.Context, p *actionPerson, plan *model.AgentPlan, item model.PlanItem, iss *model.Issue, now time.Time) (*model.PlanWait, error) {
	id := planStartID(plan.ID, item.ID)
	o.planStarts.mu.Lock()
	until := o.planStarts.after[id]
	o.planStarts.mu.Unlock()
	if now.Before(until) && item.Wait != nil {
		return item.Wait, nil
	}
	ctx = p.acting(ctx)
	if limit, err := p.limitReached(ctx, o, ""); err != nil || limit != "" {
		return &model.PlanWait{Why: limit}, err
	}
	in := startIssueInput{ProjectID: iss.ProjectID, Issue: iss.Identifier,
		startChoice: startChoice{Difficulty: item.Difficulty, Reason: nonEmpty(item.Reason, planReason)}}
	// Asked first without starting: a refusal of this kind can stand for hours
	// and would leave a failed start each time.
	if err := o.mayChoose(ctx, p, in, iss); err != nil {
		return o.planStartRefused(ctx, id, err, now), nil
	}
	act, run, wait, err := o.beginPlanStart(ctx, p, plan, id, in)
	if wait != nil || err != nil {
		if err == nil {
			return wait, nil
		}
		return o.planStartRefused(ctx, id, err, now), nil
	}
	if run.run == nil {
		return nil, nil // stopped meanwhile
	}
	if act, err := o.carryOut(ctx, p, act, run, model.ActionFailed); err != nil {
		return o.planStartWaits(id, err, act.Error, now), nil
	}
	return nil, nil
}

// mayChoose says whether a subscription and model can take the work now.
func (o *Orchestrator) mayChoose(ctx context.Context, p *actionPerson, in startIssueInput, iss *model.Issue) error {
	project, err := o.getProject(ctx, in.ProjectID)
	if err != nil {
		return err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return err
	}
	_, choose, err := in.request(ctx, o, p, project, in.Options, false, mask)
	if err != nil {
		return err
	}
	_, release, err := o.settleChoice(ctx, p.caller(project), CreateTaskInput{ProjectID: project.ID, IssueID: iss.ID, Title: iss.Title, Prompt: nonEmpty(iss.Description, iss.Title), Choose: &choose})
	if err == nil {
		release()
	}
	return err
}

// beginPlanStart checks a start and marks it running, as propose does. run is
// empty when somebody else has it or the person stopped the plan.
func (o *Orchestrator) beginPlanStart(ctx context.Context, p *actionPerson, plan *model.AgentPlan, id string, in startIssueInput) (act model.AgentAction, run actionPlan, wait *model.PlanWait, err error) {
	input, err := json.Marshal(in)
	if err != nil {
		return act, run, nil, err
	}
	o.agentStarts.Lock()
	defer o.agentStarts.Unlock()
	start, err := planStartIssue(ctx, o, p, input)
	if err != nil {
		return act, run, nil, err
	}
	if start.limit != "" {
		return act, run, &model.PlanWait{Why: start.limit}, nil
	}
	if input, err = json.Marshal(start.input); err != nil {
		return act, run, nil, err
	}
	act, begun, err := o.st.BeginPlanStart(ctx, p.owner, p.thread, plan.ID, model.AgentAction{ID: id, Name: startIssueName, Title: start.title,
		Input: input, ProjectID: start.project, TargetID: start.target, TaskID: taskIDFor(id)})
	if err != nil || !begun {
		return act, run, nil, err
	}
	// Nobody is asked here, so what they keep free makes it wait instead of
	// leaving a card.
	do := start.run
	start.run = func(ctx context.Context, id string) (string, error) {
		made, err := do(ctx, id)
		if errors.Is(err, errKeptFree) {
			err = &planKeptFree{err.Error()}
		}
		return made, err
	}
	return act, start, nil, nil
}

type planKeptFree struct{ msg string }

func (e *planKeptFree) Error() string { return e.msg }
func (e *planKeptFree) Unwrap() error { return ErrConflict }

func (o *Orchestrator) planStartRefused(ctx context.Context, id string, err error, now time.Time) *model.PlanWait {
	return o.planStartWaits(id, err, o.actionProblem(ctx, startIssueName, err), now)
}

// planStartWaits is what an item waits for after its start was refused:
// something that passes, which is tried again after planRetry, or the person.
func (o *Orchestrator) planStartWaits(id string, err error, says string, now time.Time) *model.PlanWait {
	wait := &model.PlanWait{Why: model.PlanWaitFailed, Text: says}
	if !passes(err) {
		return wait
	}
	wait.Why = model.PlanWaitUsage
	s := &o.planStarts
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.after == nil {
		s.after = map[string]time.Time{}
	}
	s.after[id] = now.Add(planRetry - time.Second)
	return wait
}

// passes says whether a refusal goes away by itself: a limit of a subscription,
// of the project or of the queue, a machine that is away, a pause.
func passes(err error) bool {
	var (
		full    *QueueFullError
		usage   *UsageExhaustedError
		cost    *ProjectCostError
		choice  *ChoiceError
		prefers *PreferenceError
		paused  *PausedError
		away    *RunnerOfflineError
		kept    *planKeptFree
	)
	return errors.Is(err, errKeptFree) || errors.Is(err, ErrAgentPaused) || errors.As(err, &full) || errors.As(err, &usage) || errors.As(err, &cost) ||
		errors.As(err, &choice) || errors.As(err, &prefers) || errors.As(err, &paused) || errors.As(err, &away) || errors.As(err, &kept)
}
