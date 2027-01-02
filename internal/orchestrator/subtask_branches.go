package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The branches of a task's subtasks, for an agent with a Git folder of its own
// (gitguard.OfferSubtasks). It gets them when the folder is made and before
// each follow-up, which is how an outcome reaches it; the outcome says which
// branch to look at, or why the folder does not have it.

const (
	// subtaskOfferTimeout bounds how long a start or a follow-up waits for the
	// subtasks' commits. What is late is there the next time.
	subtaskOfferTimeout = 30 * time.Second
	// maxLeftOutNamed bounds the subtasks a message names as left out.
	maxLeftOutNamed = 20
)

// Why a parent's Git folder lacks a subtask's branch.
const (
	branchOtherMachine = "machine"
	branchOtherRepo    = "repository"
	branchOverLimit    = "limit"
	branchOldRunner    = "old_runner"
)

// subtaskBranch is the branch of a subtask's own worktree. Left says why the
// parent's folder does not get it, "" when it does.
type subtaskBranch struct {
	task   model.Task
	branch string
	left   string
}

// subtaskBranches are the branches of parent's own subtasks: first those that
// are not done, then the ones that changed last. A subtask without a worktree
// of its own has no branch of its own either.
func (o *Orchestrator) subtaskBranches(ctx context.Context, parent model.Task) ([]subtaskBranch, error) {
	subs, err := o.st.ListSubtasks(ctx, parent.ID)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(subs, func(a, b model.Task) int {
		if done := a.Status == model.TaskDone; done != (b.Status == model.TaskDone) {
			if done {
				return 1
			}
			return -1
		}
		return b.UpdatedAt.Compare(a.UpdatedAt)
	})
	old := false
	if parent.RunnerID != "" {
		rc, err := o.runnerFor(parent.RunnerID)
		old = err == nil && !rc.hello.Has(runnerapi.FeatureGitSubtasks)
	}
	var out []subtaskBranch
	offered := 0
	for _, t := range subs {
		if t.ProjectID != parent.ProjectID {
			continue
		}
		runs, err := o.st.ListRuns(ctx, t.ID)
		if err != nil {
			return nil, err
		}
		ref := workBranch(runs)
		if ref == nil || !ref.Isolated {
			continue
		}
		b := subtaskBranch{task: t, branch: ref.Branch}
		switch {
		case t.RunnerID != parent.RunnerID:
			b.left = branchOtherMachine
		case t.RepoPath != parent.RepoPath:
			b.left = branchOtherRepo
		case old:
			b.left = branchOldRunner
		case offered == gitguard.MaxSubtaskBranches:
			b.left = branchOverLimit
		default:
			offered++
		}
		out = append(out, b)
	}
	return out, nil
}

// offerSubtaskBranches brings the subtasks' branches in task's Git folder up
// to date, with the commits of their agents. The agent can do without them, so
// this stops nothing.
func (o *Orchestrator) offerSubtaskBranches(ctx context.Context, task model.Task) {
	ctx, cancel := context.WithTimeout(ctx, subtaskOfferTimeout)
	defer cancel()
	if err := o.tryOfferSubtasks(ctx, task); err != nil {
		o.log.Warn("subtask branches: update the agent's Git folder", "task", task.ID, "err", err)
	}
}

func (o *Orchestrator) tryOfferSubtasks(ctx context.Context, task model.Task) error {
	if task.RunnerID != "" {
		rc, err := o.runnerFor(task.RunnerID)
		if err != nil || !rc.hello.Has(runnerapi.FeatureGitSubtasks) {
			return err
		}
	}
	list, err := o.subtaskBranches(ctx, task)
	if err != nil {
		return err
	}
	var branches []string
	for _, b := range list {
		if b.left != "" {
			continue
		}
		branches = append(branches, b.branch)
		if b.task.Status == model.TaskDone {
			continue // its commits came in with that
		}
		// A commit that waits for a person is not on the branch; the outcome
		// says so.
		if err := o.settledCommits(ctx, b.task); err != nil && !errors.Is(err, ErrConflict) {
			o.log.Warn("subtask branches: the subtask's commits", "task", b.task.ID, "err", err)
		}
	}
	out, err := o.gitTask(ctx, task.RunnerID, runnerapi.GitTaskRequest{Do: runnerapi.GitTaskSubtasks, Task: task.ID, Branches: branches})
	if err == nil && len(out.Left) > 0 {
		o.log.Info("subtask branches: the agent uses these names itself", "task", task.ID, "branches", out.Left)
	}
	return err
}

// branchNotes say, for each of the subtasks subs of one parent, how its agent
// finds the branch, and at the end which ones were left out of its folder.
// Empty for a parent that works in the repository itself.
func (o *Orchestrator) branchNotes(ctx context.Context, subs []model.Task) (notes map[string]string, end string) {
	if len(subs) == 0 {
		return nil, ""
	}
	parent, err := o.st.GetTask(ctx, subs[0].ParentID)
	if err != nil || parent == nil {
		return nil, ""
	}
	run, err := o.st.LatestRun(ctx, parent.ID)
	if err != nil || run == nil || !run.Sandbox.OwnGit() {
		return nil, ""
	}
	list, err := o.subtaskBranches(ctx, *parent)
	if err != nil {
		o.log.Debug("handback: subtask branches", "task", parent.ID, "err", err)
		return nil, ""
	}
	notes = map[string]string{}
	var over []string
	for _, b := range list {
		if b.left == branchOverLimit {
			over = append(over, b.task.SubtaskKey)
		}
		if slices.ContainsFunc(subs, func(t model.Task) bool { return t.ID == b.task.ID }) {
			notes[b.task.ID] = "\n\n### Branch\n" + o.branchNote(ctx, b)
		}
	}
	if len(over) == 0 {
		return notes, ""
	}
	more := ""
	if n := len(over) - maxLeftOutNamed; n > 0 {
		over, more = over[:maxLeftOutNamed], fmt.Sprintf(" and %d more", n)
	}
	return notes, fmt.Sprintf("\n\n### Branches left out\nYour Git folder has the branches of at most %d subtasks. It lacks those of: %s%s.",
		gitguard.MaxSubtaskBranches, strings.Join(over, ", "), more)
}

// branchNote is what the parent's agent is told about one branch.
func (o *Orchestrator) branchNote(ctx context.Context, b subtaskBranch) string {
	name := "`" + b.branch + "`"
	switch b.left {
	case branchOtherMachine:
		return name + " is on another machine, so your Git folder does not have it."
	case branchOtherRepo:
		return name + " is in another repository, so your Git folder does not have it."
	}
	// First, so that the commit below is the newest.
	waits := ""
	if err := o.settledCommits(ctx, b.task); errors.Is(err, ErrConflict) {
		waits = " The subtask also has a commit that is not on this branch and waits for the human."
	}
	commit := ""
	if g, err := o.gitFor(b.task); err == nil {
		ref := "refs/heads/" + b.branch
		if commit, err = g.MergeBase(ctx, b.task.RepoPath, ref, ref); err != nil {
			o.log.Debug("handback: subtask branch", "task", b.task.ID, "err", err)
		}
	}
	if b.left == "" {
		if commit == "" {
			return name + " could not be read in the repository; your Git folder has it only if it is still there." + waits
		}
		return fmt.Sprintf("%s is in your Git folder, at %s: `git diff %s` and `git merge %s` work. "+
			"If you have a branch or tag of that name yourself, write `remotes/%s`. What you do to that name stays in your folder.%s",
			name, shortCommit(commit), b.branch, b.branch, b.branch, waits)
	}
	why := fmt.Sprintf("which has the branches of at most %d subtasks", gitguard.MaxSubtaskBranches)
	if b.left == branchOldRunner {
		why = "because the runner has an older version of Delta Agent"
	}
	use := ""
	if commit != "" {
		use = " Use its last commit instead: " + commit + "."
	}
	return name + " is not in your Git folder, " + why + "." + use + waits
}
