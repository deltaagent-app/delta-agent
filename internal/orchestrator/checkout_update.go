package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/worktree"
)

// Updating or switching a project's main checkout by the server, when no
// person does it on the Work screen (checkout.go).
//
// pullFacts and switchFacts say where the checkout would go and everything
// that is in the way, and moveCheckout goes exactly there. None of them knows
// about Agent mode: who may, and on whose word, is up to the caller
// (thread_checkout_actions.go for an agent). Anything else that pulls by
// itself, such as a rule of a project after a merge, belongs on pullFacts and
// moveCheckout with the branch it wants up to date, so that the same limits
// hold for it: it never switches a branch to get there.
//
// It only fast-forwards. It never forces, resets, rebases or stashes, and it
// refuses a checkout with any uncommitted change, one whose branch has
// diverged and one that a task works in.

// checkoutReadTimeout bounds pullFacts and switchFacts, with a fetch.
const checkoutReadTimeout = 3 * time.Minute

// checkoutCase is the main checkout of a repository as it stands, and where it
// would go.
type checkoutCase struct {
	projectID string
	ref       branchRepo
	g         *taskGit
	// base is the default branch, "" when it is not known.
	base string
	// into is the branch to switch to, "" for a pull.
	into string
	// point is nil while the checkout could not be read.
	point *worktree.CheckoutPoint
	// holds is each reason not to go there, in words for a person.
	holds []string
}

func (c *checkoutCase) hold(words string) {
	if !slices.Contains(c.holds, words) {
		c.holds = append(c.holds, words)
	}
}

// nothing: the checkout has what it was to get.
func (c *checkoutCase) nothing() bool {
	switch {
	case c.point == nil:
		return false
	case c.into != "":
		return c.point.Branch == c.into
	}
	return len(c.holds) == 0 && c.point.Upstream != "" && c.point.Behind == 0
}

// refusal is every reason not to make the move, nil when there is none.
func (c *checkoutCase) refusal() error {
	if len(c.holds) == 0 || c.nothing() {
		return nil
	}
	what := "nothing was pulled"
	if c.into != "" {
		what = "the branch was not switched"
	}
	return conflict("%s in %s: %s", what, c.ref.Path, strings.Join(c.holds, "; "))
}

// move is what moveCheckout does for c.
func (c *checkoutCase) move() worktree.CheckoutMove {
	m := worktree.CheckoutMove{Dir: c.point.Top, Branch: c.point.Branch, Head: c.point.Head, Into: c.into, To: c.point.Target}
	if c.into != "" {
		m.To = c.point.Other
	}
	return m
}

// checkoutCaseOf finds a repository of the project. An error is about what was
// asked for; what cannot be read is held against the move instead.
func (o *Orchestrator) checkoutCaseOf(ctx context.Context, projectID, runnerID, repo string) (*checkoutCase, error) {
	ref, _, g, err := o.projectRepo(ctx, projectID, runnerID, repo)
	if errors.Is(err, worktree.ErrNotRepository) {
		return nil, conflict("the folder of this project is not a Git checkout")
	}
	if err != nil {
		return nil, err
	}
	c := &checkoutCase{projectID: projectID, ref: ref, g: g}
	if exact, err := o.checkoutGit(ref.RunnerID); err != nil {
		o.checkoutUnread(c, "machine", err)
	} else {
		c.g = exact
		c.base, _ = exact.DefaultBranch(ctx, ref.Path)
	}
	return c, nil
}

// pullFacts fetches and reads what a fast-forward of the main checkout would
// do. branch has to be the one that is checked out; "" takes whichever is.
func (o *Orchestrator) pullFacts(ctx context.Context, projectID, runnerID, repo, branch string) (*checkoutCase, error) {
	ctx, cancel := context.WithTimeout(ctx, checkoutReadTimeout)
	defer cancel()
	c, err := o.checkoutCaseOf(ctx, projectID, runnerID, repo)
	if err != nil || len(c.holds) > 0 || !o.readPoint(ctx, c) {
		return c, err
	}
	switch at := c.point.Branch; {
	case at == "":
		c.hold("it is on a detached HEAD, not on a branch")
	case branch != "" && at != branch:
		c.hold(fmt.Sprintf("%s is checked out there, not %s", at, branch))
	}
	if len(c.holds) > 0 {
		return c, nil
	}
	up, err := c.g.BranchUpstream(ctx, c.ref.Path, true)
	if err == nil {
		err = o.fetchUpstream(ctx, c.g, up)
	}
	if err != nil {
		o.checkoutUnread(c, "remote", err)
		return c, nil
	}
	if !o.readPoint(ctx, c) || c.nothing() {
		return c, nil
	}
	p := c.point
	if p.NoUpstream != "" {
		c.hold(p.NoUpstream)
		return c, nil
	}
	if p.Ahead > 0 {
		c.hold(fmt.Sprintf("%s has diverged from %s: it has %d commit(s) that are not there, and only a fast-forward is allowed", p.Branch, p.Upstream, p.Ahead))
	}
	return c, o.holdInUse(ctx, c)
}

// switchFacts reads what checking out the local branch into would do.
func (o *Orchestrator) switchFacts(ctx context.Context, projectID, runnerID, repo, into string) (*checkoutCase, error) {
	ctx, cancel := context.WithTimeout(ctx, checkoutReadTimeout)
	defer cancel()
	c, err := o.checkoutCaseOf(ctx, projectID, runnerID, repo)
	if err != nil {
		return nil, err
	}
	c.into = into
	if len(c.holds) > 0 || !o.readPoint(ctx, c) || c.nothing() {
		return c, nil
	}
	if c.point.Loose {
		c.hold("it is on a detached HEAD whose commits are on no branch, so switching would lose sight of them")
	}
	return c, o.holdInUse(ctx, c)
}

// readPoint reads where the checkout stands, and reports whether it could.
func (o *Orchestrator) readPoint(ctx context.Context, c *checkoutCase) bool {
	point, err := c.g.ReadCheckoutPoint(ctx, c.ref.Path, c.into)
	if err != nil {
		o.checkoutUnread(c, "checkout", err)
	}
	c.point = point
	return err == nil
}

// holdInUse holds what is not committed there, and the tasks working there,
// against a move.
func (o *Orchestrator) holdInUse(ctx context.Context, c *checkoutCase) error {
	if p := c.point; p.Changed > 0 {
		names := o.maskerFor(ctx, c.projectID).Mask(strings.Join(p.Changes, ", "))
		if p.Changed > len(p.Changes) {
			names += ", …"
		}
		c.hold(fmt.Sprintf("it has uncommitted changes in %d file(s): %s", p.Changed, names))
	}
	words, err := o.checkoutInUse(ctx, c)
	if words != "" {
		c.hold(words)
	}
	return err
}

// checkoutInUse says which tasks work in the checkout, "" for none. One of
// another project counts and is not named.
func (o *Orchestrator) checkoutInUse(ctx context.Context, c *checkoutCase) (string, error) {
	busy, err := o.checkoutUsers(ctx, c.ref.RunnerID, c.point.Top)
	if err != nil || len(busy) == 0 {
		return "", err
	}
	mask, names, others := o.maskerFor(ctx, c.projectID), []string{}, 0
	for _, b := range busy {
		task, err := o.st.GetTask(ctx, b.ID)
		if err != nil {
			return "", err
		}
		if task != nil && task.ProjectID == c.projectID {
			names = append(names, fmt.Sprintf("%q", truncate(mask.Mask(b.Title), 80)))
		} else {
			others++
		}
	}
	if others > 0 {
		names = append(names, fmt.Sprintf("%d of another project", others))
	}
	return fmt.Sprintf("%d task(s) work in it now: %s", len(busy), strings.Join(names, ", ")), nil
}

// moveCheckout makes the move that c was read for, exactly: from the commit it
// was at to the commit it was to get. The caller has checked c.refusal. It is
// safe to repeat after a failure or a restart.
func (o *Orchestrator) moveCheckout(ctx context.Context, c *checkoutCase) error {
	// As in PullProjectBranch: a start in this checkout waits for the lock, so
	// what is checked under it holds until the move is made.
	o.switchMu.Lock()
	defer o.switchMu.Unlock()
	words, err := o.checkoutInUse(ctx, c)
	if err != nil {
		return err
	}
	m := c.move()
	if words == "" {
		if err = c.g.MoveCheckout(ctx, m); err != nil {
			words = o.checkoutProblem(c.ref, "move", err)
		}
	}
	if words != "" {
		c.hold(words)
		return c.refusal()
	}
	o.log.Info("checkout: moved", "project", c.projectID, "runner", c.ref.RunnerID, "path", c.ref.Path,
		"branch", m.Branch, "from", m.Head, "into", m.Into, "to", m.To)
	return nil
}

// checkoutUnread holds what could not be read against the move.
func (o *Orchestrator) checkoutUnread(c *checkoutCase, what string, err error) {
	c.hold(o.checkoutProblem(c.ref, what, err))
}

// checkoutProblem words an error of Git or a runner for a person. What a Git
// host said is left out, since it can hold a credential.
func (o *Orchestrator) checkoutProblem(ref branchRepo, what string, err error) string {
	var old *RunnerUnsupportedError
	var away *RunnerOfflineError
	switch {
	case errors.As(err, &old):
		return old.Message
	case errors.As(err, &away):
		return away.Message
	case errors.Is(err, ErrOffline):
		return "Delta Agent is offline"
	case errors.Is(err, context.DeadlineExceeded):
		return "reading it took too long"
	}
	for _, known := range []error{worktree.ErrNoUpstream, worktree.ErrDirty, worktree.ErrMoved, worktree.ErrConflict, worktree.ErrCheckedOut} {
		if errors.Is(err, known) {
			_, detail, _ := strings.Cut(err.Error(), known.Error()+": ")
			return nonEmpty(detail, strings.TrimPrefix(known.Error(), "worktree: "))
		}
	}
	switch {
	case errors.Is(err, worktree.ErrBranchMissing):
		return "there is no local branch of that name"
	case errors.Is(err, worktree.ErrNoCommit):
		return "it has no commit yet"
	case errors.Is(err, worktree.ErrNotRepository):
		return "it is not a Git checkout"
	}
	o.log.Warn("checkout: not moved", "runner", ref.RunnerID, "path", ref.Path, "what", what, "err", urlUser.ReplaceAllString(err.Error(), "$1"))
	if errors.Is(err, worktree.ErrPullFailed) {
		if strings.Contains(err.Error(), "timed out") {
			return "its Git host did not answer in time"
		}
		return "its Git host could not be reached or refused the fetch; the server log says why"
	}
	return "Git could not do it; the server log says why"
}
