package worktree

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Moving a task's checkout to another machine. The machine the task
// leaves writes its branch, and the checkout's uncommitted changes, as one git
// bundle (BundleTask); the machine it moves to fetches them and checks the
// branch out in a new worktree for the task, with the same uncommitted
// changes (ImportTask). Neither side ever moves a branch backwards or
// writes over a checkout that holds work.

var (
	// ErrWrongBranch means a task's checkout is not on the task's branch (a
	// detached HEAD, or another branch the agent switched to).
	ErrWrongBranch = errors.New("worktree: the checkout is not on the task's branch")
	// ErrDiverged means the receiving repository already has the task's
	// branch with commits the moved branch lacks.
	ErrDiverged = errors.New("worktree: the branch here has commits the moved branch lacks")
	// ErrBundle means a bundle cannot be applied here, such as one whose
	// prerequisite commits this repository lacks.
	ErrBundle = errors.New("worktree: the bundle cannot be applied")
)

// moveRefPrefix names the refs a move holds for as long as it runs: the
// uncommitted changes on the machine the task leaves, both refs on the
// machine it moves to.
const moveRefPrefix = "refs/platform/move/"

// moveIdentity commits the uncommitted changes as Delta Agent: a runner's git
// may have no user configured, and the commit is never on a branch.
var moveIdentity = []string{
	"GIT_AUTHOR_NAME=Delta Agent", "GIT_AUTHOR_EMAIL=platform@localhost",
	"GIT_COMMITTER_NAME=Delta Agent", "GIT_COMMITTER_EMAIL=platform@localhost",
}

// BundleRequest names the task checkout to bundle.
type BundleRequest struct {
	// Path is the task's worktree. When it no longer exists the branch is
	// bundled from Repo, without uncommitted changes.
	Path string
	// Repo is the repository's main checkout, used when Path is gone.
	Repo string
	// Branch is the task's branch.
	Branch string
	// Exclude lists commits the receiving repository has; the bundle leaves
	// out what is reachable from them. A commit this repository lacks is
	// ignored.
	Exclude []string
	// Label goes into the changes commit's message (the task id).
	Label string
}

// Bundled describes what BundleTask wrote.
type Bundled struct {
	// Repo is the main checkout of the repository the branch is in.
	Repo string
	// Head is the commit the branch points at.
	Head string
	// Commits is how many commits the bundle carries on the branch (0 when
	// the receiver has its head already).
	Commits int
	// Changes is a commit whose parent is Head and whose tree is the
	// checkout as it was: tracked edits and deletions and the untracked files
	// git does not ignore. Empty when the checkout was clean or gone.
	Changes string
	// ChangesRef is the ref the bundle carries Changes under.
	ChangesRef string
	// Checkout reports that the task's checkout was there; false means the
	// branch was bundled from Repo.
	Checkout bool
	// Empty reports that the receiver has everything: no bundle was written.
	Empty bool
}

// BranchRef is the ref a bundle carries the branch under ("" when it carries
// no new commit of it).
func (b *Bundled) BranchRef(branch string) string {
	if b.Commits == 0 {
		return ""
	}
	return "refs/heads/" + branch
}

// BundleTask writes the task's branch, and its checkout's uncommitted
// changes, to file as a git bundle that holds only what the receiver lacks.
// It changes nothing in the checkout: the changes commit is made from a
// temporary index, is never on a branch, and its ref is deleted once the
// bundle is written. No file is written when the receiver has everything
// (Bundled.Empty).
func BundleTask(ctx context.Context, req BundleRequest, file string) (*Bundled, error) {
	branch := strings.TrimSpace(req.Branch)
	if !validBranchName(branch) {
		return nil, fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	// git runs in the repository: a relative file would land there.
	file, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	out := &Bundled{}
	dir := ""
	if p := strings.TrimSpace(req.Path); p != "" {
		exists, err := ExistsChecked(p)
		if err != nil {
			return nil, err
		}
		if exists {
			dir, out.Checkout = p, true
		}
	}
	if dir == "" {
		if strings.TrimSpace(req.Repo) == "" {
			return nil, fmt.Errorf("%w: the task's checkout %s is gone and no repository was named", ErrBranchMissing, req.Path)
		}
		dir = req.Repo
	}
	root, err := Toplevel(ctx, dir)
	if err != nil {
		return nil, err
	}
	branchRef := "refs/heads/" + branch
	if out.Checkout {
		got, err := git(ctx, root, "symbolic-ref", "--quiet", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("%w: %s has a detached HEAD, not %s", ErrWrongBranch, root, branch)
		}
		if got = trimNL(strings.TrimSpace(got)); got != branchRef {
			return nil, fmt.Errorf("%w: %s is on %s, not %s", ErrWrongBranch, root, strings.TrimPrefix(got, "refs/heads/"), branch)
		}
	}
	head, err := git(ctx, root, "rev-parse", "--verify", "--quiet", branchRef+"^{commit}")
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrBranchMissing, branch)
	}
	out.Head = trimNL(strings.TrimSpace(head))
	if out.Repo, err = mainCheckout(ctx, root); err != nil {
		return nil, err
	}
	if out.Checkout {
		if out.Changes, err = changesCommit(ctx, root, out.Head, req.Label); err != nil {
			return nil, err
		}
	}

	exclude := []string{}
	for _, c := range req.Exclude {
		c = strings.TrimSpace(c)
		if c != "" && validObjectName(c) && hasCommit(ctx, root, c) {
			exclude = append(exclude, "^"+c)
		}
	}
	count, err := git(ctx, root, append([]string{"rev-list", "--count", out.Head}, exclude...)...)
	if err != nil {
		return nil, fmt.Errorf("worktree: count the commits to move: %w", err)
	}
	if out.Commits, err = strconv.Atoi(strings.TrimSpace(count)); err != nil {
		return nil, fmt.Errorf("worktree: count the commits to move: %w", err)
	}
	if out.Commits == 0 && out.Changes == "" {
		out.Empty = true
		return out, nil
	}

	args := []string{"bundle", "create", "--quiet", file}
	if out.Commits > 0 {
		args = append(args, branchRef)
	}
	if out.Changes != "" {
		suffix, err := randomSuffix()
		if err != nil {
			return nil, err
		}
		out.ChangesRef = moveRefPrefix + "changes-" + suffix
		if _, err := git(ctx, root, "update-ref", out.ChangesRef, out.Changes, ""); err != nil {
			return nil, fmt.Errorf("worktree: hold the uncommitted changes: %w", err)
		}
		defer func() { _, _ = git(context.WithoutCancel(ctx), root, "update-ref", "-d", out.ChangesRef) }()
		args = append(args, out.ChangesRef)
	}
	args = append(args, exclude...)
	if _, err := git(ctx, root, args...); err != nil {
		_ = os.Remove(file)
		return nil, fmt.Errorf("worktree: write the bundle: %w", err)
	}
	return out, nil
}

// changesCommit records the checkout at root as a commit on head when it
// differs from head, and returns "" when it does not.
func changesCommit(ctx context.Context, root, head, label string) (string, error) {
	tree, err := snapshotRoot(ctx, root)
	if err != nil {
		return "", err
	}
	headTree, err := git(ctx, root, "rev-parse", "--verify", head+"^{tree}")
	if err != nil {
		return "", fmt.Errorf("worktree: read the branch's tree: %w", err)
	}
	if strings.TrimSpace(headTree) == tree {
		return "", nil
	}
	msg := "Uncommitted changes moved with a Delta Agent task"
	if label = strings.TrimSpace(label); label != "" {
		msg += " (" + label + ")"
	}
	commit, err := gitEnv(ctx, root, moveIdentity, "commit-tree", tree, "-p", head, "-m", msg)
	if err != nil {
		return "", fmt.Errorf("worktree: record the uncommitted changes: %w", err)
	}
	return trimNL(strings.TrimSpace(commit)), nil
}

// Incoming is what ImportTask applies: the moved branch and the commit its
// head is at, and the uncommitted changes the checkout had.
type Incoming struct {
	// Branch is the task's branch, created or fast-forwarded here.
	Branch string
	// Head is the commit the moved branch points at.
	Head string
	// BranchRef is the ref the bundle carries the branch under; empty when
	// this repository has Head already.
	BranchRef string
	// Base is the base commit the task's worktree was recorded with; it is
	// kept when it is an ancestor of the branch here.
	Base string
	// Changes and ChangesRef are the uncommitted changes and the ref the
	// bundle carries them under; empty when there were none.
	Changes    string
	ChangesRef string
}

// ImportTask applies a moved task's bundle (file, "" when the receiver had
// everything) to repo and checks the branch out in the task's worktree,
// with the moved uncommitted changes in its working tree.
//
// The branch is created at Head, or fast-forwarded to it; a branch here with
// commits the moved one lacks is ErrDiverged. A clean, earlier checkout of
// the task at its worktree path (it worked here before) is removed first;
// one with uncommitted changes is ErrExists. A failure removes the worktree
// this call made; the fetched objects stay until git gc.
func (m *Manager) ImportTask(ctx context.Context, repo, taskID string, in Incoming, file string) (*Worktree, error) {
	branch := strings.TrimSpace(in.Branch)
	if !validBranchName(branch) {
		return nil, fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	if !validObjectName(in.Head) {
		return nil, fmt.Errorf("%w: the moved head %q is not a commit id", ErrBundle, in.Head)
	}
	path, err := m.taskPath(taskID)
	if err != nil {
		return nil, err
	}
	if file != "" {
		// git runs in the repository: a relative file would be read there.
		if file, err = filepath.Abs(file); err != nil {
			return nil, err
		}
	}
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	if err := m.clearEarlierCheckout(ctx, root, path); err != nil {
		return nil, err
	}

	suffix, err := randomSuffix()
	if err != nil {
		return nil, err
	}
	headRef, changesRef := moveRefPrefix+"head-"+suffix, moveRefPrefix+"changes-"+suffix
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		_, _ = git(cleanup, root, "update-ref", "-d", headRef)
		_, _ = git(cleanup, root, "update-ref", "-d", changesRef)
	}()
	if file != "" {
		if _, err := git(ctx, root, "bundle", "verify", "--quiet", file); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBundle, err)
		}
		var specs []string
		if in.BranchRef != "" {
			specs = append(specs, "+"+in.BranchRef+":"+headRef)
		}
		if in.ChangesRef != "" {
			specs = append(specs, "+"+in.ChangesRef+":"+changesRef)
		}
		if len(specs) > 0 {
			args := append([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", file}, specs...)
			if _, err := git(ctx, root, args...); err != nil {
				return nil, fmt.Errorf("%w: fetch: %v", ErrBundle, err)
			}
		}
	}
	if !hasCommit(ctx, root, in.Head) {
		return nil, fmt.Errorf("%w: commit %s did not arrive", ErrBundle, in.Head)
	}
	if in.Changes != "" && (!validObjectName(in.Changes) || !hasCommit(ctx, root, in.Changes)) {
		return nil, fmt.Errorf("%w: the uncommitted changes (%s) did not arrive", ErrBundle, in.Changes)
	}
	if err := setMovedBranch(ctx, root, branch, in.Head); err != nil {
		return nil, err
	}
	wt, err := m.create(ctx, root, taskID, branch, "", strings.TrimSpace(in.Base), "")
	if err != nil {
		return nil, err
	}
	if in.Changes != "" {
		if _, err := git(ctx, wt.Path, "restore", "--source="+in.Changes, "--worktree", "--", "."); err != nil {
			restoreErr := fmt.Errorf("worktree: restore the uncommitted changes in %s: %w", wt.Path, err)
			// The checkout is the one this call made from committed work:
			// nothing in it is lost.
			if _, rmErr := m.remove(context.WithoutCancel(ctx), root, wt.Path, true); rmErr != nil {
				return nil, errors.Join(restoreErr, rmErr)
			}
			return nil, restoreErr
		}
	}
	return wt, nil
}

// clearEarlierCheckout removes a clean checkout of the task left at path by
// an earlier stay on this machine, so the moved branch can be checked out
// there. One with uncommitted changes, or anything else at path, is
// refused.
func (m *Manager) clearEarlierCheckout(ctx context.Context, root, path string) error {
	info, err := lstatExisting(path)
	if err != nil {
		return err
	}
	if info == nil {
		return nil
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is not a checkout", ErrExists, path)
	}
	registrations, err := listWorktreeRegistrations(ctx, root)
	if err != nil {
		return err
	}
	registered := false
	for _, reg := range registrations {
		if sameExistingPath(reg.Path, path) {
			registered = true
			break
		}
	}
	if !registered {
		return fmt.Errorf("%w: %s is not a checkout of this repository", ErrExists, path)
	}
	clean, err := m.Clean(ctx, path)
	if err != nil {
		return err
	}
	if !clean {
		return fmt.Errorf("%w: %s, an earlier checkout of this task, has uncommitted changes; remove it first", ErrExists, path)
	}
	if _, err := m.remove(ctx, root, path, false); err != nil {
		return err
	}
	return nil
}

// setMovedBranch points branch at head: a new branch, or a fast-forward of
// one that is not checked out anywhere.
func setMovedBranch(ctx context.Context, root, branch, head string) error {
	ref := "refs/heads/" + branch
	cur, err := git(ctx, root, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		if _, err := git(ctx, root, "update-ref", "-m", "platform: moved here", ref, head, ""); err != nil {
			return fmt.Errorf("worktree: create %s: %w", branch, err)
		}
		return nil
	}
	cur = trimNL(strings.TrimSpace(cur))
	if cur == head {
		return nil
	}
	if !contains(ctx, root, cur, head) {
		return fmt.Errorf("%w: %s is at %s, which the moved head %s does not contain", ErrDiverged, branch, shortSHA(cur), shortSHA(head))
	}
	registrations, err := listWorktreeRegistrations(ctx, root)
	if err != nil {
		return err
	}
	for _, reg := range registrations {
		if reg.Branch == ref {
			return fmt.Errorf("%w: %s is checked out at %s", ErrCheckedOut, branch, reg.Path)
		}
	}
	if _, err := git(ctx, root, "update-ref", "-m", "platform: moved here", ref, head, cur); err != nil {
		return fmt.Errorf("worktree: fast-forward %s: %w", branch, err)
	}
	return nil
}

// HaveCommits returns which of commits the repository at repo has.
func HaveCommits(ctx context.Context, repo string, commits []string) ([]string, error) {
	root, err := Toplevel(ctx, repo)
	if err != nil {
		return nil, err
	}
	have := []string{}
	for _, c := range commits {
		c = strings.TrimSpace(c)
		if c != "" && validObjectName(c) && hasCommit(ctx, root, c) {
			have = append(have, c)
		}
	}
	return have, nil
}

// mainCheckout is the main checkout of the repository root belongs to (the
// repository itself when it is bare).
func mainCheckout(ctx context.Context, root string) (string, error) {
	common, err := gitCommonDir(ctx, root)
	if err != nil {
		return "", err
	}
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common), nil
	}
	return common, nil
}

func hasCommit(ctx context.Context, root, commit string) bool {
	_, err := git(ctx, root, "cat-file", "-e", commit+"^{commit}")
	return err == nil
}

// contains reports whether commit is reachable from tip; an error counts as
// no.
func contains(ctx context.Context, root, commit, tip string) bool {
	ok, err := isAncestor(ctx, root, commit, tip)
	return err == nil && ok
}

// validObjectName accepts a full or abbreviated hex object id only, so a
// value from the wire is never read as an option or a revision expression.
func validObjectName(s string) bool {
	if len(s) < 4 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

func randomSuffix() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// RemoveMoved removes a task checkout whose branch and changes were moved to
// another machine, once the move is recorded. The checkout must still be on
// head with exactly the moved uncommitted changes (changes "" for a clean
// one): only then is everything in it, but what git ignores, on the other
// machine, so it is removed even with those changes. A checkout that
// changed since it was bundled is ErrDirty and stays. The branch is kept.
func (m *Manager) RemoveMoved(ctx context.Context, repo, path, head, changes string) (bool, error) {
	exists, err := ExistsChecked(path)
	if err != nil {
		return false, err
	}
	if !exists {
		return m.remove(ctx, repo, path, false)
	}
	root, err := Toplevel(ctx, path)
	if err != nil {
		return false, err
	}
	cur, err := git(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil || trimNL(strings.TrimSpace(cur)) != head {
		return false, fmt.Errorf("%w: %s moved on from %s since it was moved", ErrDirty, path, shortSHA(head))
	}
	if changes == "" {
		return m.RemoveWithResult(ctx, repo, path, false)
	}
	want, err := git(ctx, root, "rev-parse", "--verify", changes+"^{tree}")
	if err != nil {
		return false, fmt.Errorf("worktree: read the moved changes %s: %w", shortSHA(changes), err)
	}
	tree, err := snapshotRoot(ctx, root)
	if err != nil {
		return false, err
	}
	if tree != trimNL(strings.TrimSpace(want)) {
		return false, fmt.Errorf("%w: %s changed since it was moved", ErrDirty, path)
	}
	return m.remove(ctx, repo, path, true)
}
