package worktree

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// checkoutTimeout bounds reading one work tree's checkout state.
	checkoutTimeout = 15 * time.Second
	// switchTimeout bounds one branch switch, which rewrites the work tree.
	switchTimeout = 2 * time.Minute
)

// CheckoutState reports the work tree that holds dir: the branch it has
// checked out, whether tracked files have uncommitted changes, and the
// repository's local branches (the most recent commit first, at most
// MaxBranches) with the other worktree each is checked out in. A folder
// outside git is not an error: it returns Git false.
//
// Every read passes --no-optional-locks or takes no lock, so it never makes
// an agent's own git command in the same checkout fail.
func CheckoutState(ctx context.Context, dir string) (*model.ProjectCheckout, error) {
	ctx, cancel := context.WithTimeout(ctx, checkoutTimeout)
	defer cancel()

	state := &model.ProjectCheckout{Branches: []model.CheckoutBranch{}, Busy: []model.BranchTask{}}
	top, err := Toplevel(ctx, dir)
	if err != nil {
		if errors.Is(err, ErrNotRepository) {
			return state, nil
		}
		return nil, err
	}
	checkouts, err := Checkouts(ctx, top)
	if err != nil {
		return nil, err
	}
	state.Git, state.Path = true, top
	elsewhere := map[string]string{}
	for _, c := range checkouts {
		if sameExistingPath(c.Path, top) {
			state.Branch, state.Head, state.Detached = c.Branch, c.Head, c.Detached
			continue
		}
		if c.Branch != "" && !c.Missing {
			if _, seen := elsewhere[c.Branch]; !seen {
				elsewhere[c.Branch] = c.Path
			}
		}
	}
	if out, err := git(ctx, top, "--no-optional-locks", "status", "--porcelain", "--untracked-files=no"); err == nil {
		state.Dirty = strings.TrimSpace(out) != ""
	}

	const fields = "%(refname)%00%(objectname)%00%(committerdate:unix)%00%(subject)"
	out, err := git(ctx, top, "for-each-ref", "--sort=-committerdate",
		"--count="+strconv.Itoa(MaxBranches+1), "--format="+fields, "refs/heads/")
	if err != nil {
		return nil, fmt.Errorf("worktree: list branches: %w", err)
	}
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) < 4 {
			continue
		}
		name, ok := strings.CutPrefix(parts[0], "refs/heads/")
		if !ok || name == "" {
			continue
		}
		if len(state.Branches) == MaxBranches {
			state.Truncated = true
			break
		}
		b := model.CheckoutBranch{Name: name, Head: parts[1], Subject: parts[3], CheckedOutAt: elsewhere[name]}
		if sec, err := strconv.ParseInt(parts[2], 10, 64); err == nil && sec > 0 {
			at := time.Unix(sec, 0).UTC()
			b.CommittedAt = &at
		}
		state.Branches = append(state.Branches, b)
	}
	return state, nil
}

// SwitchBranch checks out a local branch in the work tree that holds dir, the
// way git switch does: uncommitted changes to files the switch leaves alone
// come along, and when git would have to overwrite a change it refuses and
// nothing moves (ErrDirty). A branch checked out in another worktree is
// ErrCheckedOut, a branch that does not exist locally ErrBranchMissing, and a
// merge, rebase or another git command in progress ErrConflict. Switching to
// the branch already checked out changes nothing.
func SwitchBranch(ctx context.Context, dir, branch string) error {
	branch = strings.TrimSpace(branch)
	if !validBranchName(branch) {
		return fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	ctx, cancel := context.WithTimeout(ctx, switchTimeout)
	defer cancel()
	top, err := Toplevel(ctx, dir)
	if err != nil {
		return err
	}
	checkouts, err := Checkouts(ctx, top)
	if err != nil {
		return err
	}
	if checkouts[0].Bare {
		return fmt.Errorf("%w: %s belongs to a bare repository", ErrNotRepository, dir)
	}
	if _, err := refHead(ctx, checkouts[0].Path, branch); err != nil {
		return err
	}
	for _, c := range checkouts {
		if c.Branch != branch {
			continue
		}
		if sameExistingPath(c.Path, top) {
			return nil
		}
		if !c.Missing {
			return fmt.Errorf("%w: %s is checked out at %s; git keeps a branch in one worktree at a time",
				ErrCheckedOut, branch, c.Path)
		}
	}
	// --no-guess: only a local branch, never a new one made from a remote's.
	if _, err := git(ctx, top, "switch", "--no-guess", "--quiet", branch); err != nil {
		return switchError(top, branch, err)
	}
	return nil
}

// switchError maps a refused git switch onto the package's sentinels, keeping
// what git said that helps (the files it would overwrite, say).
func switchError(top, branch string, err error) error {
	var cmdErr *CommandError
	stderr, detail := "", err.Error()
	if errors.As(err, &cmdErr) && strings.TrimSpace(cmdErr.Stderr) != "" {
		stderr, detail = cmdErr.Stderr, gitMessage(cmdErr.Stderr)
	}
	lower := strings.ToLower(detail)
	switch {
	case strings.Contains(lower, "would be overwritten"):
		msg := fmt.Sprintf("switching to %s would overwrite them; commit or stash them first", branch)
		if files := indentedLines(stderr, 10); len(files) > 0 {
			msg += " (" + strings.Join(files, ", ") + ")"
		}
		return fmt.Errorf("%w: %s", ErrDirty, msg)
	case strings.Contains(lower, "already checked out") || strings.Contains(lower, "already used by worktree"):
		return fmt.Errorf("%w: %s", ErrCheckedOut, detail)
	case strings.Contains(lower, "index.lock"):
		return fmt.Errorf("%w: another git command is running in %s; retry when it finishes", ErrConflict, top)
	case strings.Contains(lower, "cannot switch branch") || strings.Contains(lower, "resolve your current index"):
		return fmt.Errorf("%w: %s has a merge, rebase or unresolved conflict in progress; finish or abort it first (%s)",
			ErrConflict, top, detail)
	default:
		return fmt.Errorf("worktree: switch %s to %s: %w", top, branch, err)
	}
}

// indentedLines are the tab-indented lines of git's stderr, where it lists
// paths, at most limit of them and then an ellipsis.
func indentedLines(stderr string, limit int) []string {
	out := []string{}
	for _, line := range strings.Split(stderr, "\n") {
		if !strings.HasPrefix(line, "\t") || strings.TrimSpace(line) == "" {
			continue
		}
		if len(out) == limit {
			return append(out, "…")
		}
		out = append(out, strings.TrimSpace(line))
	}
	return out
}

// gitMessage folds git's stderr into one line: its lines joined, the "error:"
// and "fatal:" prefixes and the advice lines ("hint:") dropped.
func gitMessage(stderr string) string {
	parts := []string{}
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "hint:") {
			continue
		}
		for _, prefix := range []string{"error: ", "fatal: "} {
			line = strings.TrimPrefix(line, prefix)
		}
		parts = append(parts, line)
	}
	return strings.Join(parts, " ")
}
