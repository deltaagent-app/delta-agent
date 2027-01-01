package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// What lets a merge hold exactly what was checked: which commit a folder is
// on with nothing uncommitted (TreeState, WatchTree), where a task's work
// stands against the branch it goes into (ReadExact), and a merge of one
// commit into a branch that has not moved (MergeExact).

var (
	// ErrMoved is a branch that is no longer on the commit it was read at.
	ErrMoved = errors.New("worktree: the branch moved")
	// ErrBaseAhead is a base branch with commits the checked commit does not
	// hold: merging would give something nobody checked.
	ErrBaseAhead = errors.New("worktree: the base branch has commits that were not checked")
)

// treeTimeout bounds reading the state of one folder.
const treeTimeout = 30 * time.Second

// TreeState reads the commit the checkout that holds dir is on, and whether
// it is clean: no staged, changed or untracked file, no submodule that is
// checked out and no file Git was told not to look at (assume-unchanged,
// skip-worktree). What a checked-out submodule holds cannot be read without
// running git under its own configuration, so it is never called clean.
// Ignored files do not count: installed packages and build results are there
// in every checkout that can run a test.
func TreeState(ctx context.Context, dir string) (commit string, clean bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, treeTimeout)
	defer cancel()
	root, err := Toplevel(ctx, dir)
	if err != nil {
		return "", false, err
	}
	if commit, err = HeadCommit(ctx, root); err != nil {
		return "", false, err
	}
	out, err := git(ctx, root, "--no-optional-locks", "-c", "core.fsmonitor=false", "status",
		"--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return "", false, fmt.Errorf("worktree: status: %w", err)
	}
	if out != "" {
		return commit, false, nil
	}
	files, err := git(ctx, root, "--no-optional-locks", "-c", "core.fsmonitor=false", "ls-files", "-v", "-z")
	if err != nil {
		return "", false, fmt.Errorf("worktree: list files: %w", err)
	}
	for _, f := range strings.Split(files, "\x00") {
		// "H path" is an ordinary file; a lower-case letter is assume-unchanged
		// and S skip-worktree.
		if f != "" && f[0] != 'H' {
			return commit, false, nil
		}
	}
	nested, err := nestedEntries(ctx, root, nil, []string{"--no-optional-locks"})
	if err != nil {
		return "", false, fmt.Errorf("worktree: list files: %w", err)
	}
	for _, n := range nested {
		if left, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(n.path))); err == nil && len(left) > 0 {
			return commit, false, nil
		}
	}
	return commit, true, nil
}

// WatchTree reads the folder of a check before it starts. The function it
// returns reads it again once the check has ended, and answers with the
// commit it started on and one of model's Tree states, "" when either moment
// could not be read.
func WatchTree(ctx context.Context, dir string) func(context.Context) (commit, tree string) {
	before, cleanBefore, err := TreeState(ctx, dir)
	return func(ctx context.Context) (string, string) {
		if err != nil {
			return "", ""
		}
		after, cleanAfter, err := TreeState(ctx, dir)
		switch {
		case err != nil:
			return before, ""
		case after != before:
			return before, model.TreeMoved
		case !cleanBefore || !cleanAfter:
			return before, model.TreeDirty
		}
		return before, model.TreeClean
	}
}

// ExactState is where the work in a task's own folder stands against the
// branch it goes into.
type ExactState struct {
	// Checkout is the branch checked out in the folder, "" for none, Head the
	// commit it is on, and Clean TreeState's.
	Checkout string `json:"checkout"`
	Head     string `json:"head"`
	Clean    bool   `json:"clean"`
	// BranchHead and BaseHead are the tips of the two branches.
	BranchHead string `json:"branch_head"`
	BaseHead   string `json:"base_head"`
	// Contained says that the branch holds every commit of the base, and
	// Merged that the base holds every commit of the branch. SameFiles says
	// that both tips have exactly the same files.
	Contained bool `json:"contained"`
	Merged    bool `json:"merged"`
	SameFiles bool `json:"same_files"`
}

// ReadExact reads the ExactState of the checkout at dir, on branch, against
// base. It changes nothing.
func ReadExact(ctx context.Context, dir, branch, base string) (*ExactState, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*treeTimeout)
	defer cancel()
	var s ExactState
	var err error
	if s.Head, s.Clean, err = TreeState(ctx, dir); err != nil {
		return nil, err
	}
	s.Checkout = CheckedOutBranch(ctx, dir)
	if s.BranchHead, err = refHead(ctx, dir, branch); err != nil {
		return nil, err
	}
	if s.BaseHead, err = refHead(ctx, dir, base); err != nil {
		return nil, fmt.Errorf("%w: base branch %s", ErrBranchMissing, base)
	}
	if s.Contained, err = isAncestor(ctx, dir, s.BaseHead, s.BranchHead); err != nil {
		return nil, err
	}
	if s.Merged, err = isAncestor(ctx, dir, s.BranchHead, s.BaseHead); err != nil {
		return nil, err
	}
	ours, err := treeOf(ctx, dir, s.BranchHead)
	if err != nil {
		return nil, err
	}
	theirs, err := treeOf(ctx, dir, s.BaseHead)
	if err != nil {
		return nil, err
	}
	s.SameFiles = ours == theirs
	return &s, nil
}

func treeOf(ctx context.Context, dir, commit string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--verify", "--quiet", commit+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("worktree: read the files of %s: %w", shortSHA(commit), err)
	}
	return strings.TrimSpace(out), nil
}

// ExactMerge is one commit to merge: Commit, which has to be the tip of
// Branch still, into Base, which has to be on BaseHead still.
type ExactMerge struct {
	Branch   string `json:"branch"`
	Commit   string `json:"commit"`
	Base     string `json:"base"`
	BaseHead string `json:"base_head"`
}

// MergeExact merges m.Commit into m.Base in the repository that holds dir. As
// the commit has to hold everything the base has (ErrBaseAhead), the result
// is a merge commit with exactly the files of m.Commit, and there is nothing
// to resolve. It is written first and the base is then moved to it only from
// m.BaseHead: ErrMoved, with nothing changed, when either branch is somewhere
// else by then.
//
// Where the base is checked out, guard and the rules of MergeInto for
// uncommitted changes there apply. A commit the base already holds changes
// nothing (MergeNone). Nothing is forced or pushed, and no commit hook runs,
// as in MergeInto without a checkout.
func MergeExact(ctx context.Context, dir string, m ExactMerge, guard func(Checkout) error) (*MergeOutcome, error) {
	if m.Branch == m.Base {
		return nil, fmt.Errorf("%w: %s", ErrSameBranch, m.Branch)
	}
	ctx, cancel := context.WithTimeout(ctx, mergeTimeout)
	defer cancel()
	checkouts, err := Checkouts(ctx, dir)
	if err != nil {
		return nil, err
	}
	root := checkouts[0].Path
	for _, at := range []struct{ branch, commit string }{{m.Branch, m.Commit}, {m.Base, m.BaseHead}} {
		head, err := refHead(ctx, root, at.branch)
		if err != nil {
			return nil, err
		}
		if at.commit == "" || head != at.commit {
			return nil, fmt.Errorf("%w: %s is on %s, not on %s", ErrMoved, at.branch, shortSHA(head), shortSHA(at.commit))
		}
	}
	merged, err := isAncestor(ctx, root, m.Commit, m.BaseHead)
	if err != nil {
		return nil, err
	}
	if merged {
		return &MergeOutcome{Commit: m.BaseHead, Method: MergeNone, AlreadyMerged: true}, nil
	}
	contained, err := isAncestor(ctx, root, m.BaseHead, m.Commit)
	if err != nil {
		return nil, err
	}
	if !contained {
		return nil, fmt.Errorf("%w: %s", ErrBaseAhead, m.Base)
	}
	c, checkedOut := mergeCheckout(checkouts, m.Base)
	if checkedOut {
		if guard != nil {
			if err := guard(c); err != nil {
				return nil, err
			}
		}
		if err := readyForExact(ctx, c.Path, m); err != nil {
			return nil, err
		}
	}
	tree, err := treeOf(ctx, root, m.Commit)
	if err != nil {
		return nil, err
	}
	out, err := git(ctx, root, "commit-tree", tree, "-p", m.BaseHead, "-p", m.Commit,
		"-m", fmt.Sprintf("Merge branch '%s' into %s", m.Branch, m.Base))
	if err != nil {
		return nil, fmt.Errorf("worktree: write merge commit: %w", err)
	}
	commit := strings.TrimSpace(out)
	if !checkedOut {
		if _, err := git(ctx, root, "update-ref", "-m", "merge "+m.Branch+": Merge made by Delta Agent",
			"refs/heads/"+m.Base, commit, m.BaseHead); err != nil {
			return nil, fmt.Errorf("%w: %s moved while merging %s; nothing was changed", ErrMoved, m.Base, m.Branch)
		}
		return &MergeOutcome{Commit: commit, Method: MergeRef}, nil
	}
	// The commit's first parent is the base's tip, so a checkout that has moved
	// on cannot be fast-forwarded to it.
	if _, err := git(ctx, c.Path, "merge", "--ff-only", "--no-autostash", "--quiet", commit); err != nil {
		if isLocalChangesRefusal(err) {
			return nil, fmt.Errorf("%w: %s; nothing was changed", ErrDirty, c.Path)
		}
		if head, headErr := HeadCommit(ctx, c.Path); headErr == nil && head != m.BaseHead {
			return nil, fmt.Errorf("%w: %s moved while merging %s", ErrMoved, m.Base, m.Branch)
		}
		return nil, fmt.Errorf("worktree: merge %s: %w", m.Branch, err)
	}
	if head, err := refHead(ctx, root, m.Base); err != nil || head != commit {
		return nil, fmt.Errorf("%w: %s is not on the merge of %s", ErrMoved, m.Base, m.Branch)
	}
	return &MergeOutcome{Commit: commit, Method: MergeInCheckout, Checkout: c.Path}, nil
}

// readyForExact refuses a checkout of the base in which the merge would touch
// what somebody has not committed, as mergeInCheckout does.
func readyForExact(ctx context.Context, checkout string, m ExactMerge) error {
	head, err := HeadCommit(ctx, checkout)
	if err != nil {
		return err
	}
	if head != m.BaseHead || CheckedOutBranch(ctx, checkout) != m.Base {
		return fmt.Errorf("%w: %s is no longer on %s at %s", ErrMoved, checkout, m.Base, shortSHA(m.BaseHead))
	}
	out, err := git(ctx, checkout, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("worktree: status: %w", err)
	}
	dirty, staged := parseStatusZ(out)
	if len(staged) > 0 {
		return fmt.Errorf("%w: %s has staged changes (%s)", ErrDirty, checkout, listPaths(staged))
	}
	if len(dirty) == 0 {
		return nil
	}
	return checkDirtyMerge(ctx, checkout, m.Base, m.Commit, dirty)
}
