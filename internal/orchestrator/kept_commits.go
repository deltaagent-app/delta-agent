package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The commits of a task's agent that were kept apart from its branch
// (task_commits.go), and what a person does with one: put the branch on it, or
// drop it. Git's side is gitguard/kept.go, on the task's machine.
//
// Nothing cleans them up: each is work that nobody has looked at. They stay
// when the task is done, or even deleted, until a person settles them.

const (
	eventKeptUsed    = "commits.used"
	eventKeptDropped = "commits.dropped"

	// keptTimeout bounds a person's choice, which goes on without their tab.
	keptTimeout = 2 * time.Minute
	// keptWhat names it for a runner that cannot do it.
	keptWhat = "using or dropping a commit that was kept apart"

	// KeptProtected is why the branch cannot be put on a kept commit, next to
	// the words of gitguard: the project protects it.
	KeptProtected = "protected"
)

// What a person does with a kept commit.
const (
	KeptUse  = "use"
	KeptDrop = "drop"
)

// ErrKeptCommitChanged means that the commit or the branch is no longer what
// the person looked at. Nothing was changed.
var ErrKeptCommitChanged = gitguard.ErrKeptMoved

var (
	msgKeptUsed = i18n.Define("server.status.keptUsed",
		"{branch} is now on the agent''s commit {commit}. It was on {from}{count, plural, =0 {} one {, and # commit is no longer on it} other {, and # commits are no longer on it}}.",
		"Status line in a task's conversation, after a person chose to use a commit that was kept apart. {branch} is a branch, {commit} and {from} are short commit ids.")
	msgKeptDropped = i18n.Define("server.status.keptDropped",
		"The agent''s commit {commit} was dropped. {branch} stays on {from}.",
		"Status line in a task's conversation, after a person chose to drop a commit that was kept apart. {branch} is a branch, {commit} and {from} are short commit ids.")
)

// KeptCommits are the commits of a task that are kept apart from its branch.
type KeptCommits struct {
	gitguard.Kept
	// Busy means that the agent is at work: a person chooses after its turn.
	Busy bool `json:"busy,omitempty"`
}

// KeptCommitInput is a person's choice, with the branch and its commit as they
// saw them.
type KeptCommitInput struct {
	Action string `json:"action"`
	Branch string `json:"branch"`
	Tip    string `json:"tip"`
}

// KeptCommits lists what is kept apart of a task. It changes nothing.
func (o *Orchestrator) KeptCommits(ctx context.Context, taskID string) (*KeptCommits, error) {
	task, _, q, err := o.keptTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if q == nil {
		return &KeptCommits{Kept: gitguard.Kept{Commits: []gitguard.KeptCommit{}}}, nil
	}
	out, err := o.gitKept(ctx, task.RunnerID, runnerapi.GitKeptRequest{Do: runnerapi.GitKeptList, KeptChoice: gitguard.KeptChoice{KeptQuery: *q}})
	if err != nil {
		return nil, err
	}
	if out.Kept == nil {
		return nil, fmt.Errorf("the kept commits of task %s: no answer", taskID)
	}
	kept := &KeptCommits{Kept: *out.Kept, Busy: task.Status.Active()}
	kept.Dir = "" // a path of the machine, which nobody needs
	if kept.Refused == "" && len(kept.Commits) > 0 {
		protected, err := o.keptProtected(ctx, *task, kept.Branch)
		if err != nil {
			return nil, err
		}
		if protected {
			kept.Refused = KeptProtected
		}
	}
	return kept, nil
}

// KeptCommitDiff compares a kept commit with the branch, whose commit the
// person sees as tip.
func (o *Orchestrator) KeptCommitDiff(ctx context.Context, taskID, commit, tip string) (*model.DiffResult, error) {
	task, _, q, err := o.keptTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if q == nil {
		return nil, fmt.Errorf("%w: task %s has no kept commits", ErrNotFound, taskID)
	}
	out, err := o.gitKept(ctx, task.RunnerID, runnerapi.GitKeptRequest{
		Do: runnerapi.GitKeptDiff, KeptChoice: gitguard.KeptChoice{KeptQuery: *q, Commit: commit, Tip: tip},
	})
	if err != nil {
		return nil, err
	}
	return out.Diff, nil
}

// SettleKeptCommit carries out a person's choice about one kept commit. It is
// a human gate: no agent settles its own rewritten history.
func (o *Orchestrator) SettleKeptCommit(ctx context.Context, c Caller, taskID, commit string, in KeptCommitInput) (*model.TaskView, error) {
	if c.Agent {
		return nil, humanGate("a commit that was kept apart is used or dropped by a person, never by an agent")
	}
	if in.Action != KeptUse && in.Action != KeptDrop {
		return nil, fmt.Errorf("%w: action must be %s or %s", ErrInvalid, KeptUse, KeptDrop)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keptTimeout)
	defer cancel()
	if err := o.settleKept(ctx, taskID, commit, in); err != nil {
		return nil, err
	}
	return o.GetTask(ctx, taskID)
}

func (o *Orchestrator) settleKept(ctx context.Context, taskID, commit string, in KeptCommitInput) error {
	// No start makes or reads the task's Git folder meanwhile.
	defer o.lockTaskGit(taskID)()
	task, run, q, err := o.keptTask(ctx, taskID)
	if err != nil {
		return err
	}
	if q == nil {
		return fmt.Errorf("%w: task %s has no kept commits", ErrNotFound, taskID)
	}
	if task.Status.Active() {
		return conflict("the agent of task %s is at work; choose when its turn has ended, or stop it first", taskID)
	}
	if in.Action == KeptUse {
		if protected, err := o.keptProtected(ctx, *task, in.Branch); err != nil {
			return err
		} else if protected {
			return conflict("%s is a protected branch of the project, and Delta Agent rewrites none of those", in.Branch)
		}
	}
	// A machine that cannot settle it says so first. Then what the agent did
	// since comes in, which can replace the commit.
	before, err := o.gitKept(ctx, task.RunnerID, runnerapi.GitKeptRequest{Do: runnerapi.GitKeptList, KeptChoice: gitguard.KeptChoice{KeptQuery: *q}})
	if err != nil {
		return err
	}
	if _, err := o.takeCommits(ctx, *task); err != nil {
		return err
	}
	_, err = o.gitKept(ctx, task.RunnerID, runnerapi.GitKeptRequest{Do: runnerapi.GitKeptSettle, KeptChoice: gitguard.KeptChoice{
		KeptQuery: *q, Commit: commit, Use: in.Action == KeptUse, OnBranch: in.Branch, Tip: in.Tip,
	}})
	if err != nil {
		return err
	}
	lost := 0
	if before.Kept != nil {
		for _, k := range before.Kept.Commits {
			if k.Commit == commit {
				lost = k.LoseCount
			}
		}
	}
	event, line := eventKeptDropped, msgKeptDropped
	payload := map[string]any{"branch": in.Branch, "commit": commit, "from": in.Tip}
	if in.Action == KeptUse {
		event, line = eventKeptUsed, msgKeptUsed
		payload["lost"] = lost
	}
	o.timeline(ctx, taskID, run.ID, event, payload)
	o.appendRunStatus(ctx, taskID, run.ID, line, i18n.Args{
		"branch": nonEmpty(in.Branch, "HEAD"), "commit": shortCommit(commit), "from": shortCommit(in.Tip), "count": lost,
	})
	o.publish(events.TaskUpdated, taskID, run.ID, 0)
	return nil
}

// keptTask is a task with its latest run and how its machine finds its kept
// commits, nil when it never ran.
func (o *Orchestrator) keptTask(ctx context.Context, taskID string) (*model.Task, *model.Run, *gitguard.KeptQuery, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, nil, err
	}
	if task == nil {
		return nil, nil, nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(runs) == 0 || strings.TrimSpace(task.RepoPath) == "" {
		return task, nil, nil, nil
	}
	latest := &runs[len(runs)-1]
	q := &gitguard.KeptQuery{Key: taskID, Dir: latest.WorktreePath, Repo: task.RepoPath}
	if ref := workBranch(runs); ref != nil {
		q.Branch = ref.Branch
	}
	if q.Pushed, err = o.pushedCommits(ctx, taskID); err != nil {
		return nil, nil, nil, err
	}
	return task, latest, q, nil
}

// pushedCommits is the last commit of the task that Delta Agent pushed, by its
// timeline. A request that a person opened does not name one: that is what
// the branch had got until then.
func (o *Orchestrator) pushedCommits(ctx context.Context, taskID string) ([]string, error) {
	rows, err := o.st.TaskEvents(ctx, taskID, eventCommitsTaken, eventKeptUsed, "sandbox.pushed", "pr.opened")
	if err != nil {
		return nil, err
	}
	tip, pushed := "", ""
	for _, e := range rows {
		commit, _ := e.Payload["commit"].(string)
		switch e.Type {
		case eventCommitsTaken:
			tip, _ = e.Payload["to"].(string)
		case eventKeptUsed:
			tip = commit
		default:
			pushed = nonEmpty(commit, tip)
		}
	}
	if pushed == "" {
		return nil, nil
	}
	return []string{pushed}, nil
}

func (o *Orchestrator) keptProtected(ctx context.Context, task model.Task, branch string) (bool, error) {
	if branch == "" || task.ProjectID == "" {
		return false, nil
	}
	project, err := o.getProject(ctx, task.ProjectID)
	if err != nil {
		return false, err
	}
	return model.BranchProtected(project.ProtectedBranches, branch), nil
}

// gitKept runs one operation on the kept commits of a task on its machine. A
// runner of an older build is refused by name.
func (o *Orchestrator) gitKept(ctx context.Context, runnerID string, in runnerapi.GitKeptRequest) (*runnerapi.GitKeptResponse, error) {
	out := &runnerapi.GitKeptResponse{}
	var err error
	if runnerID != "" {
		rc, runnerErr := o.runnerWith(runnerID, runnerapi.FeatureGitKept, keptWhat)
		if runnerErr != nil {
			return nil, runnerErr
		}
		err = runnerGitError(rc.callWithin(ctx, runnerGitTimeout, runnerapi.PathGitKept, in, out))
	} else {
		switch in.Do {
		case runnerapi.GitKeptList:
			out.Kept, err = o.guard.KeptCommits(ctx, in.KeptQuery)
		case runnerapi.GitKeptDiff:
			out.Diff, err = worktree.KeptDiff(ctx, o.guard, in.KeptChoice)
		case runnerapi.GitKeptSettle:
			err = o.guard.SettleKept(ctx, in.KeptChoice)
		default:
			err = fmt.Errorf("unknown operation %q on a task's kept commits", in.Do)
		}
	}
	if errors.Is(err, gitguard.ErrKeptRefused) {
		err = conflict("%s", err)
	}
	return out, err
}

// mayHaveKept reports whether a commit of the task was kept apart and nobody
// settled it here. Its machine knows whether it still is: a later commit can
// hold it, and a person can have settled it with git.
func (o *Orchestrator) mayHaveKept(ctx context.Context, taskID string) bool {
	rows, err := o.st.TaskEvents(ctx, taskID, eventCommitsAside, eventKeptUsed, eventKeptDropped)
	if err != nil {
		o.log.Debug("task kept commits", "task", taskID, "err", err)
		return false
	}
	open := map[any]bool{}
	for _, e := range rows {
		if commit := e.Payload["commit"]; e.Type == eventCommitsAside {
			open[commit] = true
		} else {
			delete(open, commit)
		}
	}
	return len(open) > 0
}
