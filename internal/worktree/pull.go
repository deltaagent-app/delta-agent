package worktree

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Sentinel errors for pulling a work tree's branch.
var (
	// ErrNoUpstream means the checked-out branch has no upstream branch
	// Delta Agent can use: HEAD is detached, the repository has no remote, or
	// the branch tracks nothing and its remote has no branch of that name.
	ErrNoUpstream = errors.New("worktree: branch has no upstream")
	// ErrPullFailed means git fetch could not reach the remote or was refused.
	ErrPullFailed = errors.New("worktree: pull failed")
)

// fetchTimeout bounds the network half of a pull.
const fetchTimeout = 2 * time.Minute

// pullEnv keeps git from prompting for credentials or opening an editor: the
// server has no terminal to answer on.
var pullEnv = []string{"GIT_TERMINAL_PROMPT=0", "GIT_MERGE_AUTOEDIT=no", "GCM_INTERACTIVE=never"}

// Upstream is the branch a work tree's checked-out branch tracks.
type Upstream struct {
	// Top is the work tree's top-level folder.
	Top string
	// Branch is the checked-out local branch.
	Branch string
	// Remote is the branch's remote, "." for a local upstream. For a branch
	// without tracking configuration it is the remote Delta Agent looks in for
	// a branch of the same name. FetchTarget can return it with Name empty.
	Remote string
	// Name is the upstream's short name, such as origin/main.
	Name string
	// Inferred reports that the branch has no tracking configuration and
	// Name is Remote's branch of the same name, which Delta Agent uses in its
	// place. Nothing is written to the repository's configuration.
	Inferred bool
}

// rev is the revision that names the upstream for git.
func (u *Upstream) rev() string {
	if u.Inferred {
		return remoteBranchRef(u.Remote, u.Branch)
	}
	return "@{upstream}"
}

// remoteBranchRef is the remote-tracking ref of remote's branch.
func remoteBranchRef(remote, branch string) string {
	return "refs/remotes/" + remote + "/" + branch
}

// BranchUpstream reports the upstream of the branch checked out in the work
// tree that holds dir. A branch without tracking configuration (a repository
// made with git init whose remote was added later) gets its remote's branch
// of the same name when that exists as of the last fetch, so Pull works
// without git branch --set-upstream-to. A detached HEAD, a missing remote or
// a remote without the branch is ErrNoUpstream; a folder outside git
// ErrNotRepository.
func BranchUpstream(ctx context.Context, dir string) (*Upstream, error) {
	up, missing, err := tracking(ctx, dir)
	if err != nil {
		return nil, err
	}
	if up.Name == "" {
		return nil, missing
	}
	return up, nil
}

// FetchTarget reports what a fetch for the branch checked out in the work
// tree that holds dir updates: its upstream as BranchUpstream finds it, or,
// when it has none, the remote its upstream would come from, with Name empty.
// Fetching that remote is how a branch it has just gained, or a remote added
// without a fetch, becomes visible. ErrNoUpstream only when HEAD is detached
// or there is no remote to fetch.
func FetchTarget(ctx context.Context, dir string) (*Upstream, error) {
	up, missing, err := tracking(ctx, dir)
	if err != nil {
		return nil, err
	}
	if up.Name == "" && up.Remote == "" {
		return nil, missing
	}
	return up, nil
}

// tracking resolves what the branch checked out in the work tree holding dir
// tracks. Outside a detached HEAD it always returns an Upstream; when Name is
// empty, missing (an ErrNoUpstream) says why and Remote names the remote a
// fetch could still look in, if there is one.
func tracking(ctx context.Context, dir string) (up *Upstream, missing, err error) {
	top, err := Toplevel(ctx, dir)
	if err != nil {
		return nil, nil, err
	}
	return trackingBranch(ctx, top, CheckedOutBranch(ctx, top))
}

func trackingBranch(ctx context.Context, top, branch string) (up *Upstream, missing, err error) {
	if !validBranchName(branch) {
		return nil, nil, fmt.Errorf("%w: %s has a detached HEAD; switch to a branch first", ErrNoUpstream, top)
	}
	up = &Upstream{Top: top, Branch: branch}
	remote, _ := git(ctx, top, "config", "--get", "branch."+branch+".remote")
	up.Remote = strings.TrimSpace(remote)
	out, err := git(ctx, top, "rev-parse", "--abbrev-ref", "--symbolic-full-name", branch+"@{upstream}")
	if name := strings.TrimSpace(out); err == nil && name != "" {
		up.Name = name
		return up, nil, nil
	}
	if merge, _ := git(ctx, top, "config", "--get", "branch."+branch+".merge"); strings.TrimSpace(merge) != "" {
		// Configured, but its remote-tracking branch is not here: never
		// fetched, or deleted on the remote and pruned. A fetch may bring it
		// back; no other branch is guessed in its place.
		tracked := strings.TrimPrefix(strings.TrimSpace(merge), "refs/heads/")
		if up.Remote == "." {
			up.Remote = ""
		} else if up.Remote != "" {
			tracked = up.Remote + "/" + tracked
		}
		return up, fmt.Errorf("%w: %s tracks %s, which does not exist locally; fetch it, or set another upstream with git branch --set-upstream-to",
			ErrNoUpstream, branch, tracked), nil
	}
	remote, remotes, ok, err := sameNameUpstream(ctx, top, branch, up.Remote)
	if err != nil {
		return nil, nil, err
	}
	up.Remote = remote
	switch {
	case ok:
		up.Name, up.Inferred = remote+"/"+branch, true
		return up, nil, nil
	case remote != "":
		return up, fmt.Errorf("%w: %s tracks no upstream branch and %s has no branch %s as of the last fetch; fetch to look again, or push it",
			ErrNoUpstream, branch, remote, branch), nil
	case len(remotes) == 0:
		return up, fmt.Errorf("%w: the repository has no remote, so %s has no upstream branch; add one with git remote add",
			ErrNoUpstream, branch), nil
	default:
		return up, fmt.Errorf("%w: %s tracks no upstream branch and none of the remotes (%s) is origin; set one with git branch --set-upstream-to",
			ErrNoUpstream, branch, strings.Join(remotes, ", ")), nil
	}
}

// sameNameUpstream infers the upstream of a branch that has no tracking
// configuration: its remote's branch of the same name. The remote is
// configured (the branch's own branch.<name>.remote, when set), else origin,
// else the only remote; it is empty when there is none, or several and none
// of them is origin, and remotes then lists them. ok reports that the
// remote-tracking branch exists, as of the last fetch. It reads refs and
// configuration only, never the network.
func sameNameUpstream(ctx context.Context, top, branch, configured string) (remote string, remotes []string, ok bool, err error) {
	remote = configured
	if remote == "." {
		remote = ""
	}
	if remote == "" {
		if remote, remotes, err = fallbackRemote(ctx, top); err != nil || remote == "" {
			return "", remotes, false, err
		}
	}
	_, err = git(ctx, top, "rev-parse", "--verify", "--quiet", remoteBranchRef(remote, branch)+"^{commit}")
	return remote, remotes, err == nil, nil
}

// fallbackRemote is the remote to use when no branch configuration names
// one: origin, else the only remote there is. It is empty when there is no
// remote, or several and none of them is origin; remotes lists them all.
func fallbackRemote(ctx context.Context, top string) (remote string, remotes []string, err error) {
	out, err := git(ctx, top, "remote")
	if err != nil {
		return "", nil, fmt.Errorf("worktree: list remotes: %w", err)
	}
	remotes = strings.Fields(out)
	switch {
	case slices.Contains(remotes, "origin"):
		return "origin", remotes, nil
	case len(remotes) == 1:
		return remotes[0], remotes, nil
	default:
		return "", remotes, nil
	}
}

// FetchUpstream fetches the remote u tracks, updating its remote-tracking
// branches. It writes refs and objects only, never the work tree or index,
// so it is safe beside an agent working there. A local upstream (remote ".")
// needs no fetch.
func FetchUpstream(ctx context.Context, u *Upstream) error {
	if u.Remote == "" || u.Remote == "." {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	// "--" keeps a remote named like a flag from being read as one.
	if _, err := gitEnv(ctx, u.Top, pullEnv, "fetch", "--quiet", "--no-recurse-submodules", "--", u.Remote); err != nil {
		detail := err.Error()
		var cmdErr *CommandError
		if errors.As(err, &cmdErr) && strings.TrimSpace(cmdErr.Stderr) != "" {
			detail = gitMessage(cmdErr.Stderr)
		}
		if ctx.Err() != nil {
			detail = "timed out after " + fetchTimeout.String()
		}
		return fmt.Errorf("%w: fetch %s: %s", ErrPullFailed, u.Remote, detail)
	}
	return nil
}

// FastForward moves the checked-out branch of u's work tree to its upstream,
// the way git merge --ff-only does: it never makes a merge commit, so a
// branch that has diverged from its upstream is refused (ErrConflict), and a
// change git would have to overwrite is refused (ErrDirty), with nothing
// moved. It returns the commits before and after and how many it brought in.
func FastForward(ctx context.Context, u *Upstream) (from, to string, commits int, err error) {
	ctx, cancel := context.WithTimeout(ctx, switchTimeout)
	defer cancel()
	if branch := CheckedOutBranch(ctx, u.Top); branch != u.Branch {
		return "", "", 0, fmt.Errorf("%w: %s switched from %s to %s meanwhile; pull again",
			ErrConflict, u.Top, u.Branch, branch)
	}
	head, err := git(ctx, u.Top, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return "", "", 0, fmt.Errorf("%w: %s has no commit", ErrNoCommit, u.Top)
	}
	from = strings.TrimSpace(head)
	up, err := git(ctx, u.Top, "rev-parse", "--verify", u.rev()+"^{commit}")
	if err != nil {
		return from, from, 0, fmt.Errorf("%w: %s does not exist locally; fetch it first", ErrNoUpstream, u.Name)
	}
	target := strings.TrimSpace(up)
	if target == from {
		return from, from, 0, nil
	}
	if _, err := git(ctx, u.Top, "merge-base", "--is-ancestor", "HEAD", target); err != nil {
		var cmdErr *CommandError
		if errors.As(err, &cmdErr) && strings.TrimSpace(cmdErr.Stderr) == "" {
			// Exit 1: HEAD is not an ancestor. Either the upstream is behind
			// (nothing to pull) or the two have diverged.
			if _, err := git(ctx, u.Top, "merge-base", "--is-ancestor", target, "HEAD"); err == nil {
				return from, from, 0, nil
			}
			return from, from, 0, fmt.Errorf("%w: %s and %s have diverged; merge or rebase them yourself, a pull only fast-forwards",
				ErrConflict, u.Branch, u.Name)
		}
		return from, from, 0, fmt.Errorf("worktree: compare %s with %s: %w", u.Branch, u.Name, err)
	}
	if out, err := git(ctx, u.Top, "rev-list", "--count", from+".."+target); err == nil {
		commits, _ = strconv.Atoi(strings.TrimSpace(out))
	}
	if _, err := gitEnv(ctx, u.Top, pullEnv, "merge", "--ff-only", "--quiet", "--no-stat", target); err != nil {
		return from, from, 0, pullError(u, err)
	}
	return from, target, commits, nil
}

// pullError maps a refused fast-forward onto the package's sentinels.
func pullError(u *Upstream, err error) error {
	var cmdErr *CommandError
	stderr, detail := "", err.Error()
	if errors.As(err, &cmdErr) && strings.TrimSpace(cmdErr.Stderr) != "" {
		stderr, detail = cmdErr.Stderr, gitMessage(cmdErr.Stderr)
	}
	lower := strings.ToLower(detail)
	switch {
	case strings.Contains(lower, "would be overwritten"):
		msg := fmt.Sprintf("pulling %s would overwrite them; commit or stash them first", u.Name)
		if files := indentedLines(stderr, 10); len(files) > 0 {
			msg += " (" + strings.Join(files, ", ") + ")"
		}
		return fmt.Errorf("%w: %s", ErrDirty, msg)
	case strings.Contains(lower, "index.lock"):
		return fmt.Errorf("%w: another git command is running in %s; retry when it finishes", ErrConflict, u.Top)
	case strings.Contains(lower, "not possible to fast-forward") || strings.Contains(lower, "diverg"):
		return fmt.Errorf("%w: %s and %s have diverged; merge or rebase them yourself, a pull only fast-forwards",
			ErrConflict, u.Branch, u.Name)
	case strings.Contains(lower, "unmerged") || strings.Contains(lower, "merge_head") ||
		strings.Contains(lower, "resolve your current index") || strings.Contains(lower, "in progress"):
		return fmt.Errorf("%w: %s has a merge, rebase or unresolved conflict in progress; finish or abort it first (%s)",
			ErrConflict, u.Top, detail)
	default:
		return fmt.Errorf("worktree: fast-forward %s to %s: %w", u.Branch, u.Name, err)
	}
}
