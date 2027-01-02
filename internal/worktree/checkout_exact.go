package worktree

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Moving a checkout for somebody who is not looking at it: ReadCheckoutPoint
// says where it stands and MoveCheckout goes from exactly there to exactly the
// commit that was agreed on. Unlike FastForward and SwitchBranch, which a
// person runs with their own changes in view, it refuses a checkout with any
// uncommitted change, untracked files included, and it does not overwrite a
// file that Git ignores. Nothing here forces, resets, rebases or stashes.

// maxPointChanges is how many changed paths a CheckoutPoint names.
const maxPointChanges = 10

// CheckoutPoint is where a work tree stands, and where it could go.
type CheckoutPoint struct {
	Top string `json:"top"`
	// Branch is empty when HEAD is detached; Loose then says that no branch or
	// tag has its commit, so that leaving it would lose sight of it.
	Branch string `json:"branch,omitempty"`
	Loose  bool   `json:"loose,omitempty"`
	Head   string `json:"head"`
	// Changes names paths with uncommitted changes, at most maxPointChanges
	// of them, and Changed counts them all.
	Changes []string `json:"changes,omitempty"`
	Changed int      `json:"changed,omitempty"`

	// Upstream is the short name of what Branch tracks and Target its commit
	// as of the last fetch. NoUpstream says why there is none.
	Upstream   string `json:"upstream,omitempty"`
	Target     string `json:"target,omitempty"`
	NoUpstream string `json:"no_upstream,omitempty"`
	// Ahead counts the commits Target lacks, Behind those that Branch lacks,
	// the newest of which Commits names.
	Ahead   int          `json:"ahead,omitempty"`
	Behind  int          `json:"behind,omitempty"`
	Commits []PushCommit `json:"commits,omitempty"`

	// Other is the commit of the branch asked about.
	Other string `json:"other,omitempty"`
}

// CheckoutMove takes the work tree Dir, with Branch at Head, to the commit To:
// by a fast-forward of Branch, or by switching to the branch Into. Branch is
// empty for a detached HEAD.
type CheckoutMove struct {
	Dir    string `json:"dir"`
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head"`
	Into   string `json:"into,omitempty"`
	To     string `json:"to"`
}

// ReadCheckoutPoint reads where the work tree that holds dir stands. It takes
// no lock and never uses the network. A branch other is looked up too:
// ErrBranchMissing when there is none, ErrCheckedOut when another worktree has
// it.
func ReadCheckoutPoint(ctx context.Context, dir, other string) (*CheckoutPoint, error) {
	ctx, cancel := context.WithTimeout(ctx, checkoutTimeout)
	defer cancel()
	top, err := Toplevel(ctx, dir)
	if err != nil {
		return nil, err
	}
	p := &CheckoutPoint{Top: top}
	if p.Branch, p.Head, err = whereIs(ctx, top); err != nil {
		return nil, err
	}
	changes, err := uncommitted(ctx, top)
	if err != nil {
		return nil, err
	}
	p.Changed, p.Changes = len(changes), changes[:min(len(changes), maxPointChanges)]
	if other != "" {
		if p.Other, err = freeBranch(ctx, top, other); err != nil {
			return nil, err
		}
	}
	if p.Branch == "" {
		out, err := git(ctx, top, "for-each-ref", "--count=1", "--contains", p.Head, "--format=%(refname)", "refs/heads", "refs/remotes", "refs/tags")
		if err != nil {
			return nil, fmt.Errorf("worktree: branches with %s: %w", shortSHA(p.Head), err)
		}
		p.Loose = strings.TrimSpace(out) == ""
		return p, nil
	}
	return p, p.readUpstream(ctx)
}

func (p *CheckoutPoint) readUpstream(ctx context.Context) error {
	up, missing, err := trackingBranch(ctx, p.Top, p.Branch)
	if err != nil {
		return err
	}
	if up.Name == "" {
		p.NoUpstream = strings.TrimPrefix(missing.Error(), ErrNoUpstream.Error()+": ")
		return nil
	}
	out, err := git(ctx, p.Top, "rev-parse", "--verify", "--quiet", up.rev()+"^{commit}")
	if err != nil {
		p.NoUpstream = fmt.Sprintf("%s does not exist on its remote, or was not fetched", up.Name)
		return nil
	}
	p.Upstream, p.Target = up.Name, strings.TrimSpace(out)
	if out, err = git(ctx, p.Top, "rev-list", "--left-right", "--count", p.Head+"..."+p.Target, "--"); err != nil {
		return fmt.Errorf("worktree: compare %s with %s: %w", p.Branch, p.Upstream, err)
	}
	counts := strings.Fields(out)
	if len(counts) != 2 {
		return fmt.Errorf("worktree: compare %s with %s: git answered %q", p.Branch, p.Upstream, out)
	}
	var aheadErr, behindErr error
	p.Ahead, aheadErr = strconv.Atoi(counts[0])
	p.Behind, behindErr = strconv.Atoi(counts[1])
	if err := errors.Join(aheadErr, behindErr); err != nil {
		return fmt.Errorf("worktree: compare %s with %s: %w", p.Branch, p.Upstream, err)
	}
	if p.Behind > 0 {
		p.Commits, err = pushCommits(ctx, p.Top, p.Target, []string{p.Head})
	}
	return err
}

// MoveCheckout makes the move, or refuses with nothing changed: ErrMoved when
// the work tree no longer stands where m says, ErrDirty when it has uncommitted
// changes, and ErrConflict when To is not ahead of Head. One that was made
// already is done.
func MoveCheckout(ctx context.Context, m CheckoutMove) error {
	ctx, cancel := context.WithTimeout(ctx, switchTimeout)
	defer cancel()
	top, err := Toplevel(ctx, m.Dir)
	if err != nil {
		return err
	}
	branch, head, err := whereIs(ctx, top)
	if err != nil {
		return err
	}
	into := m.Into
	if into == "" {
		into = m.Branch
	}
	if !validBranchName(into) {
		return fmt.Errorf("%w: %q", ErrBranchMissing, into)
	}
	if !validObjectName(m.To) {
		return fmt.Errorf("%w: %q is not a commit", ErrMoved, m.To)
	}
	if branch == into && head == m.To {
		return nil
	}
	if branch != m.Branch || head != m.Head {
		return fmt.Errorf("%w: %s is no longer on %s at %s", ErrMoved, top, pointName(m.Branch), shortSHA(m.Head))
	}
	changes, err := uncommitted(ctx, top)
	if err != nil {
		return err
	}
	if len(changes) > 0 {
		return fmt.Errorf("%w: %s (%s)", ErrDirty, top, listPaths(changes))
	}
	if m.Into == "" {
		err = forwardTo(ctx, top, m)
	} else {
		err = switchTo(ctx, top, m)
	}
	if err != nil {
		return err
	}
	if branch, head, err = whereIs(ctx, top); err != nil || branch != into || head != m.To {
		return fmt.Errorf("%w: %s is not on %s at %s", ErrMoved, top, into, shortSHA(m.To))
	}
	return nil
}

func forwardTo(ctx context.Context, top string, m CheckoutMove) error {
	ahead, err := isAncestor(ctx, top, m.Head, m.To)
	if err != nil {
		return err
	}
	if !ahead {
		return fmt.Errorf("%w: %s has diverged from %s, and only a fast-forward is allowed", ErrConflict, m.Branch, shortSHA(m.To))
	}
	if _, err := gitEnv(ctx, top, pullEnv, "merge", "--ff-only", "--no-autostash", "--no-overwrite-ignore", "--quiet", "--no-stat", m.To); err != nil {
		if held := ignoredInTheWay(err); held != nil {
			return held
		}
		return pullError(&Upstream{Top: top, Branch: m.Branch, Name: shortSHA(m.To)}, err)
	}
	return nil
}

func switchTo(ctx context.Context, top string, m CheckoutMove) error {
	head, err := freeBranch(ctx, top, m.Into)
	if err != nil {
		return err
	}
	if head != m.To {
		return fmt.Errorf("%w: %s is no longer at %s", ErrMoved, m.Into, shortSHA(m.To))
	}
	if _, err := git(ctx, top, "switch", "--no-guess", "--no-overwrite-ignore", "--quiet", m.Into); err != nil {
		if held := ignoredInTheWay(err); held != nil {
			return held
		}
		return switchError(top, m.Into, err)
	}
	return nil
}

// ignoredInTheWay is the refusal of a move that would write over files. The
// checkout has no other change, so those are files that Git ignores.
func ignoredInTheWay(err error) error {
	var cmdErr *CommandError
	if !errors.As(err, &cmdErr) || !strings.Contains(strings.ToLower(cmdErr.Stderr), "would be overwritten") {
		return nil
	}
	names := strings.Join(indentedLines(cmdErr.Stderr, maxPointChanges), ", ")
	return fmt.Errorf("%w: it would write over files that Git ignores (%s)", ErrDirty, names)
}

// whereIs is the branch, empty for a detached HEAD, and the commit of a work
// tree.
func whereIs(ctx context.Context, top string) (branch, head string, err error) {
	if head, err = HeadCommit(ctx, top); err != nil {
		return "", "", err
	}
	return CheckedOutBranch(ctx, top), head, nil
}

func pointName(branch string) string {
	if branch == "" {
		return "a detached HEAD"
	}
	return branch
}

// uncommitted are the paths with changes that no commit has, the untracked
// ones too.
func uncommitted(ctx context.Context, top string) ([]string, error) {
	out, err := git(ctx, top, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, fmt.Errorf("worktree: status: %w", err)
	}
	changes, _ := parseStatusZ(out)
	return changes, nil
}

// freeBranch is the commit of a local branch that no other worktree than top
// has checked out.
func freeBranch(ctx context.Context, top, branch string) (string, error) {
	if !validBranchName(branch) {
		return "", fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	head, err := refHead(ctx, top, branch)
	if err != nil {
		return "", err
	}
	checkouts, err := Checkouts(ctx, top)
	if err != nil {
		return "", err
	}
	for _, c := range checkouts {
		if c.Branch == branch && !c.Missing && !sameExistingPath(c.Path, top) {
			return "", fmt.Errorf("%w: %s is checked out at %s; git keeps a branch in one worktree at a time", ErrCheckedOut, branch, c.Path)
		}
	}
	return head, nil
}
