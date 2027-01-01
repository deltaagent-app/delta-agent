package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// A push by a task in the sandbox. Its agent has no Git sign-in: it asks, and
// the server pushes from the repository, with the sign-in of the machine, one
// commit of the task's own branch. In Ask first a person allows each push; in
// Full auto it goes at once; the other modes push nothing. It is never forced,
// never goes to a protected branch, the host's default one or the one the work
// goes into, takes no tag along and opens no request.
//
// The agent is in the middle of a turn when it asks, so its commits are not in
// the repository yet (settledCommits leaves an active task alone). They are
// taken here, twice: when it asks, to name the commit in the question, and
// after the yes, to see that the branch still holds it. What the agent commits
// in between is not part of the yes and does not go.

const (
	// pushAskTimeout bounds looking at a push, and pushTimeout carrying out
	// one that is allowed.
	pushAskTimeout   = 2 * time.Minute
	pushCarryTimeout = 5 * time.Minute
	// pushUnfinished is the outcome of an allowed push until it is done: what
	// is left when the server stops halfway.
	pushUnfinished = "Delta Agent stopped before it was done; ask again"
)

// What became of a request to push (SandboxPush.Status).
const (
	PushAsked = "asked"
	PushDone  = "pushed"
)

// SandboxPush answers an agent that asked for a push.
type SandboxPush struct {
	Status  string `json:"status"`
	Branch  string `json:"branch"`
	Commit  string `json:"commit"`
	Message string `json:"message"`
	// Question waits for a person.
	Question *model.SandboxQuestion `json:"question,omitempty"`
}

var (
	msgSandboxPushed = i18n.Define("server.status.sandboxPushed",
		"Pushed {branch} at {commit}.",
		"Status line in a task's conversation. {branch} is a Git branch, {commit} a short commit id.")
	msgSandboxNotPushed = i18n.Define("server.status.sandboxNotPushed",
		"{branch} was not pushed: {reason}.",
		"Status line in a task's conversation. {branch} is a Git branch, {reason} a clause in lower case.")
	msgSandboxPushRefused = i18n.Define("server.status.sandboxPushRefused",
		"A person did not allow the push of {branch}.",
		"Status line in a task's conversation. {branch} is a Git branch.")
)

// RequestTaskPush asks for a push of the task's own branch for its agent.
func (o *Orchestrator) RequestTaskPush(ctx context.Context, taskID, reason string) (*SandboxPush, error) {
	task, err := o.sandboxTaskRow(ctx, taskID)
	if err != nil {
		return nil, err
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if run == nil || run.EndedAt != nil {
		return nil, conflict("the task has no run that is going on")
	}
	if run.Sandbox == nil {
		return nil, fmt.Errorf("%w: this task does not run in the sandbox, so nothing here pushes for it", ErrInvalid)
	}
	want := run.Sandbox.Push.Want
	switch want {
	case model.SandboxAsk, model.SandboxOwnBranch:
	default:
		if run.Sandbox.Mode == model.PermissionReadOnly {
			return nil, humanGate("a task in Read only pushes nothing")
		}
		return nil, humanGate("this task runs without asking anybody, so it pushes nothing: commit the work, and a person pushes it from the review")
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		return nil, fmt.Errorf("%w: reason is required: say why this has to be pushed now", ErrInvalid)
	}
	if utf8.RuneCountInString(reason) > maxSecretReason {
		return nil, fmt.Errorf("%w: reason is longer than %d characters", ErrInvalid, maxSecretReason)
	}
	mask, err := o.maskerForWrite(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	reason = plainLine(mask.Mask(reason), maxSecretReason)
	// One at a time for a task: each one asks the Git host.
	asking := "task " + taskID
	if o.isPushing(asking) {
		return nil, conflict("a push of this task is being looked at already")
	}
	o.markPushing(asking, true)
	defer o.markPushing(asking, false)
	ctx, cancel := context.WithTimeout(ctx, pushAskTimeout)
	defer cancel()
	p, err := o.readSandboxPush(ctx, *task, *run)
	if err != nil {
		return nil, err
	}
	if want == model.SandboxOwnBranch {
		if !p.ref.Isolated {
			return nil, conflict("it was not pushed: this task works in the project's own folder, so %s is not a branch of its own", p.ref.Branch)
		}
		if err := o.carryPush(ctx, *task, *run, p, p.state.Head); err != nil {
			return nil, err
		}
		return &SandboxPush{Status: PushDone, Branch: p.ref.Branch, Commit: p.state.Head,
			Message: fmt.Sprintf("%s is pushed at %s.", p.ref.Branch, shortCommit(p.state.Head))}, nil
	}
	q, err := o.askPush(ctx, *task, *run, p, reason)
	if err != nil {
		return nil, err
	}
	return &SandboxPush{Status: PushAsked, Branch: q.Branch, Commit: q.Commit, Question: q,
		Message: fmt.Sprintf("A person is asked whether %s may be pushed at %s. Later commits are not part of it. "+
			"Go on with other work, or end your turn: you get a message when they answer.", q.Branch, shortCommit(q.Commit))}, nil
}

func (o *Orchestrator) askPush(ctx context.Context, task model.Task, run model.Run, p *sandboxPush, reason string) (*model.SandboxQuestion, error) {
	o.asks.mu.Lock()
	defer o.asks.mu.Unlock()
	asked, err := o.st.ListRunSandboxQuestions(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	for _, q := range asked {
		switch {
		case q.Kind != model.SandboxQuestionPush:
		case q.Status == model.SandboxQuestionPending:
			return &q, nil
		case q.Status == model.SandboxQuestionDenied && q.Commit == p.state.Head:
			return nil, humanGate("a person did not allow the push of %s at %s; go on without it", q.Branch, shortCommit(q.Commit))
		}
	}
	if err := tooManyQuestions(asked); err != nil {
		return nil, conflict("%s", err.Error())
	}
	q, err := o.createQuestion(ctx, task, model.SandboxQuestion{
		RunID: run.ID, Kind: model.SandboxQuestionPush, Reason: reason,
		Branch: p.ref.Branch, Commit: p.state.Head, Commits: p.state.Unpushed,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrUnavailable, err.Error())
	}
	return q, nil
}

// pushAllowed carries out a push that a person allowed, and records how it
// went.
func (o *Orchestrator) pushAllowed(ctx context.Context, q model.SandboxQuestion) {
	defer o.markPushing(q.ID, false)
	ctx, cancel := context.WithTimeout(ctx, pushCarryTimeout)
	defer cancel()
	outcome := ""
	if err := o.pushQuestion(ctx, q); err != nil {
		outcome = strings.TrimPrefix(strings.TrimPrefix(err.Error(), ErrConflict.Error()+": "), "it was not pushed: ")
		o.appendRunStatus(context.WithoutCancel(ctx), q.TaskID, q.RunID, msgSandboxNotPushed, i18n.Args{"branch": q.Branch, "reason": outcome})
	}
	if err := o.st.SetSandboxQuestionOutcome(context.WithoutCancel(ctx), q.ID, outcome); err != nil {
		o.log.Warn("sandbox push: record", "task", q.TaskID, "err", err)
	}
}

func (o *Orchestrator) pushQuestion(ctx context.Context, q model.SandboxQuestion) error {
	task, err := o.sandboxTaskRow(ctx, q.TaskID)
	if err != nil {
		return err
	}
	run, err := o.st.GetRun(ctx, q.RunID)
	if err != nil {
		return err
	}
	p, err := o.readSandboxPush(ctx, *task, *run)
	if err != nil {
		return err
	}
	if p.ref.Branch != q.Branch {
		return conflict("the task is on %s now", p.ref.Branch)
	}
	return o.carryPush(ctx, *task, *run, p, q.Commit)
}

// sandboxPush is the branch of a task as it can be pushed now.
type sandboxPush struct {
	g     *taskGit
	ref   *taskBranchRef
	state *worktree.PushState
}

// readSandboxPush brings in the commits of a task's agent, and refuses a push
// of its branch for anything that is in the way.
func (o *Orchestrator) readSandboxPush(ctx context.Context, task model.Task, run model.Run) (*sandboxPush, error) {
	no := func(format string, args ...any) error {
		return conflict("it was not pushed: %s", fmt.Sprintf(format, args...))
	}
	if !run.Sandbox.OwnGit() {
		return nil, no("this task has no Git folder of its own")
	}
	_, ref, err := o.taskBranch(ctx, task.ID)
	if err != nil {
		return nil, no("it has no branch of its own")
	}
	g, err := o.gitFor(task)
	if err == nil && g.remote() {
		g.rc, err = o.runnerWith(task.RunnerID, runnerapi.FeatureSandboxAsk, "a push for a sandboxed task")
	}
	if err != nil {
		return nil, no("%s", publishProblem(err))
	}
	// Protected by name first: nothing else is looked at then.
	project, err := o.getProject(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	if model.BranchProtected(project.ProtectedBranches, ref.Branch) {
		return nil, no("%s is a protected branch of the project", ref.Branch)
	}
	if ref.Branch == ref.Base {
		return nil, no("%s is the branch its work goes into", ref.Branch)
	}
	runs, err := o.st.ListBranchRuns(ctx, task.ProjectID)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(runs, func(r store.BranchRun) bool {
		return r.TaskID != task.ID && r.Run.RunnerID == run.RunnerID && (r.TaskStatus.Active() || r.TaskStatus == model.TaskQueued) &&
			nonEmpty(r.Run.Branch, r.Run.CheckoutBranch) == ref.Branch
	}) {
		return nil, no("another task is working on the same branch")
	}
	taken, err := o.takeCommits(ctx, task)
	if err != nil {
		o.log.Warn("sandbox push: bring in the commits", "task", task.ID, "err", err)
		return nil, no("its commits could not be brought into the repository")
	}
	switch {
	case taken == nil:
		return nil, no("this task has no Git folder of its own")
	case len(taken.Aside) > 0:
		return nil, no("commit %s is not on its branch (%s), and a person has to look at it first", shortCommit(taken.Aside[0].Commit), taken.Aside[0].Reason)
	case taken.Branch != ref.Branch:
		return nil, no("its Git folder is on %s and not on %s, the branch of this task", nonEmpty(taken.Branch, "no branch"), ref.Branch)
	}
	s, err := g.ReadPush(ctx, worktree.PushQuery{Repo: task.RepoPath, Branch: ref.Branch, Base: ref.Base})
	if err != nil {
		return nil, no("%s", publishProblem(err))
	}
	switch {
	case s.Head != taken.To:
		return nil, no("the branch got other commits at the same moment")
	case ref.Branch == s.Base:
		return nil, no("%s is the branch its work goes into", ref.Branch)
	case ref.Branch == s.Default || s.Default == "" && (ref.Branch == "main" || ref.Branch == "master"):
		return nil, no("%s is the main branch on the Git host", ref.Branch)
	case s.Diverged:
		return nil, no("the branch on the Git host has commits that are not here, and Delta Agent never overwrites those")
	case s.Unpushed == 0:
		return nil, no("it has no commits that the Git host does not have already")
	}
	return &sandboxPush{g: g, ref: ref, state: s}, nil
}

// carryPush pushes commit, which is on the branch of p.
func (o *Orchestrator) carryPush(ctx context.Context, task model.Task, run model.Run, p *sandboxPush, commit string) error {
	err := p.g.PushExact(ctx, worktree.ExactPush{
		Repo: task.RepoPath, Branch: p.ref.Branch, Commit: commit, Expected: p.state.Destination,
	})
	if err != nil {
		return o.publishFailure(ctx, task, err)
	}
	ctx = context.WithoutCancel(ctx)
	o.timeline(ctx, task.ID, run.ID, "sandbox.pushed", map[string]any{
		"branch": p.ref.Branch, "commit": commit, "host": p.state.Host, "remote": p.state.Destination.Remote,
	})
	o.appendRunStatus(ctx, task.ID, run.ID, msgSandboxPushed, i18n.Args{"branch": p.ref.Branch, "commit": shortCommit(commit)})
	o.publish(events.TaskUpdated, task.ID, run.ID, 0)
	return nil
}

// PushExact is worktree.Manager.PushExact on the task's machine.
func (g *taskGit) PushExact(ctx context.Context, in worktree.ExactPush) error {
	if g.o.Offline() {
		return ErrOffline
	}
	if !g.remote() {
		return g.o.prManager().PushExact(ctx, in)
	}
	return g.call(ctx, runnerapi.PathGitPushExact, runnerapi.PushExactRequest{ExactPush: in}, nil)
}

func (o *Orchestrator) sandboxTaskRow(ctx context.Context, id string) (*model.Task, error) {
	task, err := o.st.GetTask(ctx, id)
	if err == nil && task == nil {
		err = fmt.Errorf("%w: task %s", ErrNotFound, id)
	}
	return task, err
}
