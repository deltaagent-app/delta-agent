package orchestrator

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Marking a task done because a person merged its request on the Git host.
//
// The person took the decision by merging; Delta Agent only follows it. This is
// a rule of its own beside those for automations (automation_done.go),
// questions (question_done.go) and agents on Autopilot
// (thread_finish_action.go), and as narrow. All of it has to hold:
//
//   - a person switched it on for the project (Project.CloseMergedTasks), and
//     the merge is not from before that unless they included earlier ones;
//   - nobody chose to keep the task open (MergeFollow.KeepOpen);
//   - the Git host reports the request as merged, from the task's own branch
//     in the project's own repository;
//   - the request held the task's last commit when it was merged, whatever
//     the merge made of it (a merge, a squash or a rebase);
//   - the task has a worktree of its own, on that branch, with nothing
//     uncommitted;
//   - its turn has settled, with no background work, check, dialog, secret
//     request or subtask open, and no usage limit cut it off;
//   - a person confirmed every criterion of its rubric since that turn;
//   - the task was not marked done after this merge before: a person who
//     reopens it keeps it.
//
// What cannot be read counts as not met. The task then stays in review with
// the reason on it, in its conversation and on its timeline, once. No agent
// has a part in this, and none can switch it on.

const (
	mergeTick = 30 * time.Second
	// mergeProjectTimeout bounds one pass over a project: a host that does not
	// answer must not hold up the others.
	mergeProjectTimeout = time.Minute
	// mergePatience is how long something that may still come right is waited
	// for before the task says so: a host that does not answer, an agent that
	// is not back yet after a restart.
	mergePatience = 10 * time.Minute
	// mergeSkew is how far the clock of a Git host may be ahead of this one. A
	// task marked done this shortly before its merge counts as done after it,
	// so that a person who reopens it keeps it.
	mergeSkew = 2 * time.Minute
	// mergePreviewTimeout bounds MergedTasks.
	mergePreviewTimeout = 2 * time.Minute

	// doneByMerge is "by" of the task.done event, and mergeSetting the
	// "setting" that allowed it.
	doneByMerge  = "merged_request"
	mergeSetting = "close_merged_tasks"
	// eventMergeHeld is the timeline row of a task left in review.
	eventMergeHeld = "task.merge_held"
	// eventKeepOpen is a person's choice to keep a task open, or not.
	eventKeepOpen = "task.keep_open"
)

var (
	msgMergeDone = i18n.Define("server.status.mergeDone",
		"Marked done by Delta Agent: {provider, select, gitlab {merge request !{number}} other {pull request #{number}}} was merged into {target} with this task's last commit ({commit}). This project marks tasks done after their merge.",
		"Status line in the conversation of a task that was marked done because a person merged its request on the Git host. {target} is a branch and {commit} a short commit id.")
	msgMergeHeld = i18n.Define("server.status.mergeHeld",
		"{reason, select, "+
			"host_unreadable {The Git host does not say whether the request of this task is merged} "+
			"unsupported {Merged, but the Git host does not say which commit was merged} "+
			"other_request {Merged, but the request is of another branch or repository} "+
			"later_commit {Merged, but the task has a commit that is not in the merged request} "+
			"uncommitted {Merged, but the task has changes that are not committed} "+
			"no_worktree {Merged, but the task has no worktree of its own to check} "+
			"working {Merged, but the turn of the agent is not over} "+
			"secret_request {Merged, but a request for a secret waits for an answer} "+
			"subtasks {Merged, but a subtask has not ended} "+
			"rubric {Merged, but the definition of done is not confirmed} "+
			"other {Merged, but Delta Agent could not check that nothing is left}}. The task stays in review.",
		"Status line in the conversation of a task that stays in review although its request may be merged on the Git host.")
)

// mergeLoop is the state of the loop.
type mergeLoop struct {
	once sync.Once
	// mu runs one pass at a time and guards passing: since when a task waits
	// for something that may come right.
	mu      sync.Mutex
	passing map[string]passingHold
	// unread is why requests of a project's started tasks could not be read
	// at the last pass, by project, so that the log says it once. mu guards it.
	unread map[string]string
	// held remembers what requestHolds answered, by request and commit.
	held sync.Map

	// Test hooks: holds replaces worktree.RequestHolds, and beforeDone runs
	// between reading a task's folder and marking it done.
	holds      func(ctx context.Context, url, commit string) (bool, error)
	beforeDone func()
}

type passingHold struct {
	reason string
	since  time.Time
}

func (o *Orchestrator) startMergeLoop() {
	o.merges.once.Do(func() {
		go func() {
			ticker := time.NewTicker(mergeTick)
			defer ticker.Stop()
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case now := <-ticker.C:
					o.followMerges(o.schedCtx, now)
				}
			}
		}()
	})
}

// followMerges is one round of the loop. Everything it goes by is read again
// each time, so a merge during a restart is noticed after it.
func (o *Orchestrator) followMerges(ctx context.Context, now time.Time) {
	o.merges.mu.Lock()
	defer o.merges.mu.Unlock()
	if o.Offline() {
		return
	}
	projects, err := o.st.MergeFollowed(ctx)
	if err != nil {
		o.log.Warn("merged tasks: read projects", "err", err)
		return
	}
	waiting := map[string]passingHold{}
	for id, since := range projects {
		if ctx.Err() != nil || o.isClosed() {
			return
		}
		o.followProject(ctx, id, since, now, waiting)
	}
	o.merges.passing = waiting
	o.watchMerges(ctx, now)
}

func (o *Orchestrator) followProject(ctx context.Context, projectID string, since, now time.Time, waiting map[string]passingHold) {
	ctx, cancel := context.WithTimeout(ctx, mergeProjectTimeout)
	defer cancel()
	found, err := o.requestsInReview(ctx, projectID, func(t model.Task) bool { return !t.MergeFollow.KeptOpen() }, false)
	if err != nil {
		o.log.Debug("merged tasks: read requests", "project", projectID, "err", err)
		return
	}
	for _, r := range found {
		if ctx.Err() != nil {
			return
		}
		hold := o.followRequest(ctx, r, since, now)
		if hold == nil {
			o.clearMergeHeld(ctx, r.task)
			continue
		}
		if hold.passing {
			was, ok := o.merges.passing[r.task.ID]
			if !ok || was.reason != hold.reason {
				was = passingHold{hold.reason, now}
			}
			waiting[r.task.ID] = was
			if now.Sub(was.since) < mergePatience {
				continue
			}
		}
		o.noteMergeHeld(ctx, r, *hold)
	}
}

// followRequest marks the task of a merged request done, or says what keeps it
// open: nil when it is done or nothing follows from its request.
func (o *Orchestrator) followRequest(ctx context.Context, r reviewRequest, since, now time.Time) *mergeHold {
	if r.status.Error != "" {
		return &mergeHold{reason: model.MergeHeldHost, passing: true}
	}
	m := r.merge()
	if m == nil || m.MergedAt.Before(since) {
		return nil
	}
	if err := o.noteMerge(ctx, r, *m); err != nil {
		o.log.Warn("merged tasks: record a merge", "task", r.task.ID, "err", err)
		return nil
	}
	c, hold := o.judgeMerge(ctx, r, *m)
	if c == nil {
		return hold
	}
	// The last words of a turn, or work it left in the background, can be read
	// a moment after it settled.
	if live, ok := o.autoDoneLive(r.task.ID); !ok || now.Sub(live.quietSince) < autoDoneGrace {
		return &mergeHold{reason: model.MergeHeldWorking, passing: true}
	}
	if o.merges.beforeDone != nil {
		o.merges.beforeDone()
	}
	return o.closeMerged(ctx, r, c)
}

// --- what has to hold ---------------------------------------------------------------

// mergeHold is a condition that is not met. passing is one that may come right
// by itself, so it is not told at once.
type mergeHold struct {
	reason, what string
	passing      bool
}

// mergeCase is a task that a merge may mark done, in the turn it was judged.
type mergeCase struct {
	merge model.TaskMerge
	task  model.Task
	turn  turnRef
}

// judgeMerge reads everything that has to hold for a merged request, except
// the setting and how long the turn has been quiet. Neither a case nor a hold
// means that nothing follows from this merge.
func (o *Orchestrator) judgeMerge(ctx context.Context, r reviewRequest, m model.TaskMerge) (*mergeCase, *mergeHold) {
	c, hold := o.mergeRecords(ctx, r.task.ID, m)
	if c == nil {
		return nil, hold
	}
	if hold := o.mergeTree(ctx, r, c); hold != nil {
		return nil, hold
	}
	return c, nil
}

// mergeRecords judges a task by what Delta Agent has on record.
func (o *Orchestrator) mergeRecords(ctx context.Context, taskID string, m model.TaskMerge) (*mergeCase, *mergeHold) {
	unread := func(what string, err error) *mergeHold {
		o.log.Warn("a merged task stays in review", "task", taskID, "unread", what, "err", err)
		return &mergeHold{reason: model.MergeHeldUnreadable, passing: true}
	}
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return nil, unread("task", err)
	}
	if task.MergeFollow.KeptOpen() {
		return nil, nil
	}
	ended, err := o.st.TaskEvents(ctx, taskID, "task.done")
	if err != nil {
		return nil, unread("timeline", err)
	}
	for _, e := range ended {
		if e.Payload["url"] == m.URL || e.CreatedAt.After(m.MergedAt.Add(-mergeSkew)) {
			return nil, nil // it was done after this merge, and a person reopened it
		}
	}
	turn, holds := o.reviewHolds(ctx, *task)
	if len(holds) > 0 {
		return nil, &holds[0]
	}
	return &mergeCase{merge: m, task: *task, turn: turn}, nil
}

// reviewHolds is what Delta Agent has on record that keeps a task from being
// marked done without a person's click on it, whatever became of its work,
// with the turn it settled in. That turn is empty while it has not settled.
func (o *Orchestrator) reviewHolds(ctx context.Context, task model.Task) (settled turnRef, holds []mergeHold) {
	unread := func(what string, err error) {
		o.log.Warn("a task stays in review", "task", task.ID, "unread", what, "err", err)
		holds = append(holds, mergeHold{reason: model.MergeHeldUnreadable, passing: true})
	}
	run, turn, ok := o.settledTurn(task.ID)
	switch {
	case !ok || task.Status != model.TaskReview || o.checks.running(task.ID):
		holds = append(holds, mergeHold{reason: model.MergeHeldWorking, passing: true})
	// A usage limit ended the turn, not the agent: the work is not finished.
	case o.limitError(ctx, run.ID) != nil:
		holds = append(holds, mergeHold{reason: model.MergeHeldWorking})
	}
	if ok && task.Status == model.TaskReview {
		settled = turnRef{run.ID, turn}
	}
	asked, err := o.st.ListTaskSecretRequests(ctx, task.ID)
	if err != nil {
		unread("secret requests", err)
	}
	if slices.ContainsFunc(asked, func(r model.SecretRequest) bool { return r.Status == model.SecretRequestPending }) {
		holds = append(holds, mergeHold{reason: model.MergeHeldSecret})
	}
	if waits, err := o.questionWaits(ctx, task.ID); err != nil {
		unread("sandbox questions", err)
	} else if waits {
		holds = append(holds, mergeHold{reason: model.MergeHeldWorking})
	}
	// With the secrets key locked the last reply is not read yet.
	if o.maskBlocked(ctx, task.ProjectID) {
		holds = append(holds, mergeHold{reason: model.MergeHeldUnreadable, passing: true})
	}
	if o.subtasksUnfinished(ctx, task.ID) {
		holds = append(holds, mergeHold{reason: model.MergeHeldSubtasks})
	}
	if err := o.finishRubric(ctx, task); err != nil {
		var refused *finishRefusal
		if errors.As(err, &refused) && refused.reason == model.FinishRubric {
			holds = append(holds, mergeHold{reason: model.MergeHeldRubric, what: refused.what})
		} else {
			unread("definition of done", err)
		}
	}
	return settled, holds
}

// mergeTree judges the merged request of a task with a folder of its own.
func (o *Orchestrator) mergeTree(ctx context.Context, r reviewRequest, c *mergeCase) *mergeHold {
	run := r.ref.Run
	if !r.ref.Isolated || run.ID != c.turn.run || run.WorktreePath == "" {
		return &mergeHold{reason: model.MergeHeldWorktree}
	}
	return o.requestTree(ctx, r, c, run.WorktreePath, true)
}

// requestTree judges a merged request against the task's branch, repository
// and the folder it worked in. own says that the folder is the task's, so its
// branch has to be checked out there.
func (o *Orchestrator) requestTree(ctx context.Context, r reviewRequest, c *mergeCase, dir string, own bool) *mergeHold {
	if hold := o.requestFits(ctx, r, c); hold != nil {
		return hold
	}
	g, err := o.exactGit(c.task)
	if err != nil {
		return o.mergeUnread(c.task.ID, "machine", err)
	}
	// Against itself: where the base is here says nothing about the merge.
	s, err := g.ReadExact(ctx, dir, r.ref.Branch, r.ref.Branch)
	switch {
	case err != nil:
		return o.mergeUnread(c.task.ID, "folder", err)
	case !s.Clean || own && (s.Checkout != r.ref.Branch || s.Head != s.BranchHead):
		return &mergeHold{reason: model.MergeHeldUncommitted}
	}
	return o.requestHasCommit(ctx, r, c.merge, s.BranchHead)
}

// mergeUnread holds a task for something that could not be read.
func (o *Orchestrator) mergeUnread(taskID, what string, err error) *mergeHold {
	o.log.Info("a merged task stays in review", "task", taskID, "unread", what, "err", err)
	return &mergeHold{reason: model.MergeHeldUnreadable, passing: true}
}

// requestFits wants a merged request to be of the task's branch and repository,
// and to say which commit was merged.
func (o *Orchestrator) requestFits(ctx context.Context, r reviewRequest, c *mergeCase) *mergeHold {
	g, err := o.exactGit(c.task)
	if err != nil {
		return o.mergeUnread(c.task.ID, "machine", err)
	}
	target, err := g.PullRequestTarget(ctx, c.task.RepoPath, r.ref.Branch, r.ref.Base)
	if err != nil {
		return o.mergeUnread(c.task.ID, "remote", err)
	}
	if c.merge.Branch != r.ref.Branch || !requestOfRepo(r.status, target.RequestDestination) {
		return &mergeHold{reason: model.MergeHeldRequest}
	}
	if c.merge.Commit == "" {
		return &mergeHold{reason: model.MergeHeldUnsupported}
	}
	return nil
}

// requestHasCommit wants a merged request to have held commit when it was
// merged, whatever the merge made of it.
func (o *Orchestrator) requestHasCommit(ctx context.Context, r reviewRequest, m model.TaskMerge, commit string) *mergeHold {
	if m.Commit == commit {
		return nil
	}
	key := m.URL + " " + m.Commit + " " + commit
	known, _ := o.merges.held.Load(key)
	holds, ok := known.(bool)
	if !ok {
		var err error
		if holds, err = o.requestHolds(ctx, r, commit); err != nil {
			o.log.Info("a merged task stays in review", "task", r.task.ID, "unread", "commits of the request", "err", err)
			return &mergeHold{reason: model.MergeHeldHost, passing: true}
		}
		o.merges.held.Store(key, holds)
	}
	if !holds {
		return &mergeHold{reason: model.MergeHeldCommit}
	}
	return nil
}

// requestOfRepo reports whether a request goes from the repository a task's
// branch is pushed to into the one its project's checkout names.
func requestOfRepo(st *model.PullRequestStatus, d worktree.RequestDestination) bool {
	ref, err := worktree.ParseRequestURL(st.URL)
	if err != nil {
		return false
	}
	repos, err := d.Repos(ref.Provider)
	if err != nil {
		return false
	}
	host := repos.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h // a request's address is compared without its port
	}
	return strings.EqualFold(host, ref.Host) && strings.EqualFold(repos.Target, ref.RepoPath()) && strings.EqualFold(repos.Source, st.SourceRepo)
}

// --- what follows ---------------------------------------------------------------------

// closeMerged marks the task done as a person's click does, in the very turn
// that was judged. Reading a folder and a host takes a while, so whatever a
// click can change meanwhile is read again first.
func (o *Orchestrator) closeMerged(ctx context.Context, r reviewRequest, c *mergeCase) *mergeHold {
	projects, err := o.st.MergeFollowed(ctx)
	since, on := projects[c.task.ProjectID]
	if err != nil || !on || c.merge.MergedAt.Before(since) {
		return nil
	}
	again, hold := o.mergeRecords(ctx, c.task.ID, c.merge)
	if again == nil {
		return hold
	}
	if again.turn != c.turn {
		return &mergeHold{reason: model.MergeHeldWorking, passing: true}
	}
	event := mergeEvidence(c.merge)
	event["by"], event["setting"] = doneByMerge, mergeSetting
	if n := len(c.task.Rubric); n > 0 {
		event["criteria"] = n
	}
	if _, err := o.MarkDoneWithOptions(ctx, c.task.ID, MarkDoneOptions{expect: model.TaskReview, only: &c.turn, event: event}); err != nil {
		// A message won the race: its turn is judged when it settles.
		o.log.Info("merged tasks: mark done", "task", c.task.ID, "err", err)
		return &mergeHold{reason: model.MergeHeldWorking, passing: true}
	}
	o.appendRunStatus(ctx, c.task.ID, c.turn.run, msgMergeDone, i18n.Args{
		"provider": c.merge.Provider, "number": c.merge.Number, "target": c.merge.Target, "commit": shortCommit(c.merge.Commit)})
	return nil
}

func (o *Orchestrator) clearMergeHeld(ctx context.Context, task model.Task) {
	if task.MergeFollow == nil || task.MergeFollow.Held == "" {
		return
	}
	if err := o.st.SetMergeHeld(ctx, task.ID, "", ""); err != nil {
		o.log.Warn("merged tasks: clear a reason", "task", task.ID, "err", err)
		return
	}
	o.publish(events.TaskUpdated, task.ID, "", 0)
}

// noteMergeHeld says on the task why it stays in review, and in its
// conversation and on its timeline once for each review of it.
func (o *Orchestrator) noteMergeHeld(ctx context.Context, r reviewRequest, hold mergeHold) {
	if f := r.task.MergeFollow; f != nil && f.Held == hold.reason && f.What == hold.what {
		return
	}
	if err := o.st.SetMergeHeld(ctx, r.task.ID, hold.reason, hold.what); err != nil {
		o.log.Warn("merged tasks: record a reason", "task", r.task.ID, "err", err)
		return
	}
	runID := r.ref.Run.ID
	defer o.publish(events.TaskUpdated, r.task.ID, runID, 0)
	said, err := o.st.TaskEvents(ctx, r.task.ID, "task.status", eventMergeHeld)
	if err != nil {
		o.log.Warn("merged tasks: read the timeline", "task", r.task.ID, "err", err)
		return
	}
	for i := len(said) - 1; i >= 0 && said[i].Type == eventMergeHeld; i-- {
		if said[i].Payload["reason"] == hold.reason && said[i].Payload["url"] == r.status.URL {
			return
		}
	}
	event := map[string]any{"reason": hold.reason, "url": r.status.URL}
	if hold.what != "" {
		event["what"] = hold.what
	}
	o.timeline(ctx, r.task.ID, runID, eventMergeHeld, event)
	o.appendRunStatus(ctx, r.task.ID, runID, msgMergeHeld, i18n.Args{"reason": hold.reason})
}

// --- what a person asks ------------------------------------------------------------

// MergedTasks says what switching the setting on would do to the tasks in
// review now, when the person includes them. It marks nothing done.
func (o *Orchestrator) MergedTasks(ctx context.Context, projectID string) (*model.MergedTasks, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	if _, err := o.getProject(ctx, projectID); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, mergePreviewTimeout)
	defer cancel()
	found, err := o.requestsInReview(ctx, projectID, func(t model.Task) bool { return !t.MergeFollow.KeptOpen() }, true)
	if err != nil {
		return nil, err
	}
	out := &model.MergedTasks{Tasks: []model.MergedTask{}}
	for _, r := range found {
		m := r.merge()
		switch {
		case r.status.Error != "":
			out.Unread++
			continue
		case m == nil:
			continue
		}
		if c, hold := o.judgeMerge(ctx, r, *m); c != nil {
			out.Tasks = append(out.Tasks, model.MergedTask{ID: r.task.ID, Title: r.task.Title, Merge: *m})
		} else if hold != nil {
			out.Held++
		}
	}
	return out, ctx.Err()
}

// KeepTaskOpen records a person's choice to keep a task open after its merge,
// for something they still want to check, or takes it back.
func (o *Orchestrator) KeepTaskOpen(ctx context.Context, taskID string, keep bool) (*model.TaskView, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if keep && task.Status == model.TaskDone {
		return nil, conflict("task %s is done already", taskID)
	}
	if task.MergeFollow.KeptOpen() != keep {
		if err := o.st.SetKeepOpen(ctx, taskID, keep); err != nil {
			return nil, err
		}
		if err := o.st.SetMergeHeld(ctx, taskID, "", ""); err != nil {
			return nil, err
		}
		runID := ""
		if run, err := o.st.LatestRun(ctx, taskID); err == nil && run != nil {
			runID = run.ID
		}
		o.timeline(ctx, taskID, runID, eventKeepOpen, map[string]any{"keep_open": keep})
		o.publish(events.TaskUpdated, taskID, runID, 0)
	}
	return o.GetTask(ctx, taskID)
}

// shownMergeFollow is what a task shows: a reason only while it stays in
// review for it, in a project that still has the setting on.
func (o *Orchestrator) shownMergeFollow(ctx context.Context, task model.Task) *model.MergeFollow {
	f := task.MergeFollow
	if f == nil || f.Held == "" {
		return f
	}
	if task.Status == model.TaskReview {
		if projects, err := o.st.MergeFollowed(ctx); err == nil {
			if _, on := projects[task.ProjectID]; on {
				return f
			}
		}
	}
	shown := *f
	shown.Held, shown.What = "", ""
	return &shown
}
