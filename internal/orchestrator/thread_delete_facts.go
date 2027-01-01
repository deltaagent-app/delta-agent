package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// What the card of a deletion says (thread_delete_actions.go), as the server
// finds it. Deleting in Delta Agent removes no file, worktree, branch or
// commit: the branches are listed because their only record here goes, or
// loses its issue. What Git cannot tell is "unknown" and counts as unmerged,
// never as safe.

const (
	// deleteReadTimeout bounds reading the branches of one card. What was not
	// read by then is unknown.
	deleteReadTimeout = time.Minute
	// maxDeleteBranches is how many branches of a project its card names, and
	// maxDeleteTaskReads of how many tasks of an issue the branches are read.
	maxDeleteBranches  = 10
	maxDeleteTaskReads = 20
)

// States of a deletedBranch.
const (
	branchMerged   = "merged"
	branchUnmerged = "unmerged"
	// branchGone: the repository no longer has it.
	branchGone    = "gone"
	branchUnknown = "unknown"
)

// deletedBranch is a branch that a deleted thing worked on. It stays in Git.
type deletedBranch struct {
	// Name is "" for work on no branch, whose state is unknown.
	Name  string `json:"name"`
	Base  string `json:"base,omitempty"`
	State string `json:"state"`
	// Commit is its head and Commits how many Base lacks, while unmerged.
	Commit  string `json:"commit,omitempty"`
	Commits int    `json:"commits,omitempty"`
	// Worktree is a folder of it that stays on disk, Dirty with changes that
	// were never committed (or that could not be ruled out).
	Worktree string `json:"worktree,omitempty"`
	Dirty    bool   `json:"dirty,omitempty"`
}

func (b deletedBranch) unsafe() bool {
	return b.State == branchUnmerged || b.State == branchUnknown || b.Dirty
}

type deleteRef struct {
	ID string `json:"id"`
	// Name is the identifier of an issue.
	Name  string `json:"name,omitempty"`
	Title string `json:"title"`
	// Open: a task that is not finished.
	Open bool `json:"open,omitempty"`
}

func refIDs(refs []deleteRef) []string {
	var ids []string
	for _, ref := range refs {
		ids = append(ids, ref.ID)
	}
	return ids
}

// deleteItem is a task or an issue on a card.
type deleteItem struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// Of an issue: its comments go, its sub-issues become top-level, its tasks
	// stay without an issue, and its copy in the external tracker stays.
	Comments  int         `json:"comments,omitempty"`
	SubIssues []deleteRef `json:"sub_issues,omitempty"`
	Tasks     []deleteRef `json:"tasks,omitempty"`
	External  string      `json:"external,omitempty"`
	// Branches are those of the task, or of the issue's tasks. Unread is how many
	// tasks of the issue were too many to read.
	Branches []deletedBranch `json:"branches,omitempty"`
	Unread   int             `json:"unread_tasks,omitempty"`
	// Unsafe: it has work that is not merged, or may have.
	Unsafe bool `json:"unsafe"`
}

// label is what a person calls it.
func (i deleteItem) label() string { return firstNonEmpty(i.Name, i.Title, i.ID) }

// itemChanged says what is different now, "" when nothing is.
func itemChanged(was, now deleteItem) string {
	switch {
	case was.Status != now.Status:
		return fmt.Sprintf("it is %s now", now.Status)
	case !slices.Equal(was.SubIssues, now.SubIssues):
		return "its sub-issues changed"
	case !slices.Equal(was.Tasks, now.Tasks):
		return "its tasks changed"
	case !slices.Equal(was.Branches, now.Branches) || was.Unread != now.Unread:
		return "its branches or commits changed, or Git answers differently"
	case !sameJSON(was, now):
		return "it was edited"
	}
	return ""
}

// deleteFacts reads the facts of one card, each branch once.
type deleteFacts struct {
	o     *Orchestrator
	mask  *secretMasker
	until time.Time
	known map[string]deletedBranch
}

func (o *Orchestrator) newDeleteFacts(mask *secretMasker) *deleteFacts {
	return &deleteFacts{o: o, mask: mask, until: time.Now().Add(deleteReadTimeout), known: map[string]deletedBranch{}}
}

func (f *deleteFacts) task(ctx context.Context, task *model.Task, runs []model.Run) deleteItem {
	item := deleteItem{ID: task.ID, Title: f.mask.Mask(task.Title), Status: string(task.Status)}
	item.Branches = f.branches(ctx, *task, runs)
	item.Unsafe = slices.ContainsFunc(item.Branches, deletedBranch.unsafe)
	return item
}

func (f *deleteFacts) issue(ctx context.Context, iss *model.Issue) (deleteItem, error) {
	item := deleteItem{ID: iss.ID, Name: iss.Identifier, Title: f.mask.Mask(iss.Title), Status: string(iss.Status)}
	if iss.External != nil {
		item.External = f.mask.Mask(iss.External.Key)
	}
	links, err := f.o.st.IssueLinks(ctx, iss.ID)
	if err != nil {
		return item, err
	}
	item.Comments = links.Comments
	for _, id := range links.SubIssues {
		sub, err := f.o.st.GetIssue(ctx, id)
		if err != nil {
			return item, err
		}
		item.SubIssues = append(item.SubIssues, deleteRef{ID: sub.ID, Name: sub.Identifier, Title: f.mask.Mask(sub.Title)})
	}
	for i, id := range links.Tasks {
		task, err := f.o.st.GetTask(ctx, id)
		if err != nil {
			return item, err
		}
		item.Tasks = append(item.Tasks, deleteRef{ID: id, Title: f.mask.Mask(task.Title), Open: !task.Status.Terminal()})
		if i >= maxDeleteTaskReads {
			item.Unread++
			continue
		}
		runs, err := f.o.st.ListRuns(ctx, id)
		if err != nil {
			return item, err
		}
		for _, b := range f.branches(ctx, *task, runs) {
			if !slices.Contains(item.Branches, b) {
				item.Branches = append(item.Branches, b)
			}
		}
	}
	item.Unsafe = item.Unread > 0 || slices.ContainsFunc(item.Branches, deletedBranch.unsafe)
	return item, nil
}

// branches are those the runs of a task worked on, the latest first. A task
// that worked on the base branch itself has none.
func (f *deleteFacts) branches(ctx context.Context, task model.Task, runs []model.Run) []deletedBranch {
	var out []deletedBranch
	add := func(b deletedBranch) {
		if !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	for _, run := range slices.Backward(runs) {
		ref := workBranch([]model.Run{run})
		if ref != nil {
			if b, ok := f.branch(ctx, task, ref); ok {
				add(b)
			}
			continue
		}
		if run.WorktreePath == "" && f.noRepository(ctx, task, run) {
			continue
		}
		// On a detached HEAD, or it ended before its branch was recorded.
		add(deletedBranch{State: branchUnknown})
	}
	return out
}

// git is the Git of the machine a run was on, where the task's repository path
// holds. A task that moved to another machine since cannot be read there.
func (f *deleteFacts) git(task model.Task, run model.Run) (*taskGit, error) {
	if run.RunnerID != task.RunnerID {
		return nil, conflict("task %s moved to another machine", task.ID)
	}
	return f.o.gitFor(task)
}

// noRepository: the task ran in a folder that is not in Git, for sure.
func (f *deleteFacts) noRepository(ctx context.Context, task model.Task, run model.Run) bool {
	g, err := f.git(task, run)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithDeadline(ctx, f.until)
	defer cancel()
	_, err = g.MainCheckout(ctx, task.RepoPath)
	return errors.Is(err, worktree.ErrNotRepository)
}

func (f *deleteFacts) branch(ctx context.Context, task model.Task, ref *taskBranchRef) (deletedBranch, bool) {
	unknown := deletedBranch{Name: f.mask.Mask(ref.Branch), State: branchUnknown}
	g, err := f.git(task, ref.Run)
	if err != nil {
		return unknown, true
	}
	ctx, cancel := context.WithDeadline(ctx, f.until)
	defer cancel()
	if err := f.o.settledCommits(ctx, task); err != nil {
		return unknown, true
	}
	if !ref.Isolated {
		if ref.Base, err = f.o.subtaskBase(ctx, task); err != nil {
			return unknown, true
		}
	}
	base, err := taskMergeBase(ctx, g, task, ref, "")
	if errors.Is(err, ErrNoBranch) {
		return deletedBranch{}, false
	}
	if err != nil {
		return unknown, true
	}
	key := strings.Join([]string{task.RunnerID, task.RepoPath, ref.Branch, base}, "\x00")
	if b, ok := f.known[key]; ok {
		return b, b.State != ""
	}
	listing, found, err := g.BranchStatus(ctx, task.RepoPath, ref.Branch, base)
	var b deletedBranch
	switch {
	case errors.Is(err, worktree.ErrSameBranch):
	case errors.Is(err, worktree.ErrBranchMissing) && listing != nil:
		b = deletedBranch{Name: unknown.Name, State: branchGone}
	case err != nil:
		b = unknown
	default:
		b = f.found(*found, base)
	}
	f.known[key] = b
	return b, b.State != ""
}

// found is a branch that Git reported.
func (f *deleteFacts) found(b model.GitBranch, base string) deletedBranch {
	out := deletedBranch{Name: f.mask.Mask(b.Name), Base: f.mask.Mask(base), State: branchMerged}
	if !b.Merged {
		out.State, out.Commit, out.Commits = branchUnmerged, b.Head, b.Ahead
	}
	if c := b.Checkout; c != nil && !c.Main && !c.Missing {
		out.Worktree, out.Dirty = f.mask.Mask(c.Path), c.Dirty || c.StatusUnknown
	}
	return out
}

// deleteProjectFacts are what goes with a project and what stays on disk.
type deleteProjectFacts struct {
	// Contents counts what goes, by kind (store.ProjectContents).
	Contents map[string]int `json:"contents"`
	// Folder stays, on Runner when that is not this machine. Pool: on each
	// machine of its pool.
	Folder string `json:"folder"`
	Runner string `json:"runner,omitempty"`
	Pool   bool   `json:"pool,omitempty"`
	// Branches are those in its repositories that are not merged, which stay.
	// More counts the ones not listed. Unread: Git could not be read, or not all.
	Branches []deletedBranch `json:"branches,omitempty"`
	More     int             `json:"more_branches,omitempty"`
	Unread   bool            `json:"unread,omitempty"`
}

func (o *Orchestrator) projectFacts(ctx context.Context, project *model.Project, mask *secretMasker) (deleteProjectFacts, error) {
	out := deleteProjectFacts{Folder: mask.Mask(project.Path), Runner: o.runnerName(ctx, project.RunnerID), Pool: project.RunnerPool}
	if project.RunnerID != "" || project.RunnerPool {
		out.Folder = mask.Mask(projectRunnerFolder(project))
	}
	var err error
	if out.Contents, err = o.st.ProjectContents(ctx, project.ID); err != nil || project.Path == "" {
		return out, err
	}
	ctx, cancel := context.WithTimeout(ctx, deleteReadTimeout)
	defer cancel()
	_, scope, err := o.projectRepos(ctx, project.ID)
	if err != nil {
		out.Unread = true
		return out, nil
	}
	f := o.newDeleteFacts(mask)
	report := o.branchReport(ctx, project.ID, "", scope)
	out.Unread = len(report.Repos) == 0
	for _, repo := range report.Repos {
		out.Unread = out.Unread || repo.Error != "" || repo.Truncated
		for _, b := range repo.Branches {
			if b.Merged {
				continue
			}
			if len(out.Branches) == maxDeleteBranches {
				out.More++
				continue
			}
			out.Branches = append(out.Branches, f.found(b, repo.Base))
		}
	}
	return out, nil
}

// projectChanged says what is different on a project's card now.
func projectChanged(was, now deleteProjectAsked) string {
	switch {
	case was.Name != now.Name:
		return "it is called " + now.Name + " now"
	case !sameJSON(was.Contents, now.Contents):
		return "what is in it changed"
	case !slices.Equal(was.Branches, now.Branches) || was.More != now.More || was.Unread != now.Unread:
		return "its branches or commits changed, or Git answers differently"
	}
	return "its folder changed"
}
