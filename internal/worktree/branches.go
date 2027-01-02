package worktree

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
)

var (
	// ErrUnmerged means a branch has commits its base lacks, and their
	// changes are not on the base either, so deleting it would discard them.
	// Only an explicit force deletes it.
	ErrUnmerged = errors.New("worktree: branch has commits that are not merged")
	// ErrCheckedOut means a branch is checked out in a worktree, so git would
	// refuse to delete it.
	ErrCheckedOut = errors.New("worktree: branch is checked out")
)

// Merge methods reported by MergeInto.
const (
	// MergeInCheckout merged in the worktree that has the base checked out.
	MergeInCheckout = "checkout"
	// MergeRef wrote the merge commit without a checkout and moved the base
	// branch to it, because the base is not checked out anywhere.
	MergeRef = "ref"
	// MergeNone means the branch was already merged; nothing changed.
	MergeNone = "none"
)

const (
	// MaxBranches caps one repository's branch listing.
	MaxBranches = 500
	// branchesTimeout bounds one listing, including a status per checkout.
	branchesTimeout = 30 * time.Second
	// mergeTimeout bounds one merge.
	mergeTimeout = 2 * time.Minute
)

// Checkout is one registered worktree of a repository.
type Checkout struct {
	Path string
	// Branch is the short branch name, empty when HEAD is detached.
	Branch   string
	Head     string
	Main     bool
	Detached bool
	Bare     bool
	Locked   bool
	// Missing means the directory is gone and only git's registration is
	// left (git reports it as prunable).
	Missing bool
}

// Checkouts lists the worktrees of the repository that holds dir, the main
// checkout first. A directory outside git is ErrNotRepository.
func Checkouts(ctx context.Context, dir string) ([]Checkout, error) {
	if _, err := Toplevel(ctx, dir); err != nil {
		return nil, err
	}
	regs, err := listWorktreeRegistrations(ctx, dir)
	if err != nil {
		return nil, err
	}
	if len(regs) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotRepository, dir)
	}
	out := make([]Checkout, 0, len(regs))
	for i, r := range regs {
		c := Checkout{
			Path: r.Path, Head: r.Head, Main: i == 0, Detached: r.Detached,
			Bare: r.Bare, Locked: r.Locked, Missing: r.Prunable,
		}
		if i > 0 && !c.Missing && !gitguard.Belongs(dir, r.Path) {
			// Listed, but the folder leads to another repository.
			c.Missing = true
		}
		if name, ok := strings.CutPrefix(r.Branch, "refs/heads/"); ok {
			c.Branch = name
		}
		out = append(out, c)
	}
	return out, nil
}

// MainCheckout returns the main checkout of the repository that holds dir: the
// same path for the repository itself and for every one of its worktrees.
func MainCheckout(ctx context.Context, dir string) (string, error) {
	checkouts, err := Checkouts(ctx, dir)
	if err != nil {
		return "", err
	}
	if checkouts[0].Bare {
		return "", fmt.Errorf("%w: %s belongs to a bare repository", ErrNotRepository, dir)
	}
	return checkouts[0].Path, nil
}

// CheckedOutBranch is the branch checked out in the work tree that holds dir.
// It is empty for a detached HEAD, a folder outside git, or any git error.
func CheckedOutBranch(ctx context.Context, dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	out, err := git(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// DefaultBranch picks the branch a repository's work is merged into: the
// remote's default (origin/HEAD) when it exists locally, then main, then
// master, then init.defaultBranch, then whatever the main checkout has checked
// out.
func DefaultBranch(ctx context.Context, dir string) (string, error) {
	if out, err := git(ctx, dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if name, ok := strings.CutPrefix(strings.TrimSpace(out), "origin/"); ok && name != "" && branchExists(ctx, dir, name) {
			return name, nil
		}
	}
	for _, name := range []string{"main", "master"} {
		if branchExists(ctx, dir, name) {
			return name, nil
		}
	}
	if out, err := git(ctx, dir, "config", "--get", "init.defaultBranch"); err == nil {
		if name := strings.TrimSpace(out); name != "" && branchExists(ctx, dir, name) {
			return name, nil
		}
	}
	if main, err := MainCheckout(ctx, dir); err == nil {
		if name := CheckedOutBranch(ctx, main); name != "" {
			return name, nil
		}
	}
	return "", fmt.Errorf("%w: the repository has no main, master or checked-out branch to compare with", ErrBranchMissing)
}

// ListBranches reports every local branch of the repository that holds dir,
// and every worktree on a detached HEAD, compared with base (the default
// branch when empty). platformRoot marks Delta Agent's own worktrees. The base
// itself is not listed. A branch is merged when every commit is on the base,
// or when the base has their changes (a squash or rebase merge; see
// patchIndex).
func ListBranches(ctx context.Context, dir, base, platformRoot string) (*model.RepoBranches, error) {
	return listBranches(ctx, dir, base, platformRoot, "")
}

// BranchStatus is ListBranches for one branch. The branch is ErrBranchMissing
// when it no longer exists.
func BranchStatus(ctx context.Context, dir, branch, base, platformRoot string) (*model.RepoBranches, *model.GitBranch, error) {
	branch = strings.TrimSpace(branch)
	if !validBranchName(branch) {
		return nil, nil, fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	rb, err := listBranches(ctx, dir, base, platformRoot, branch)
	if err != nil {
		return nil, nil, err
	}
	for i := range rb.Branches {
		if rb.Branches[i].Name == branch {
			return rb, &rb.Branches[i], nil
		}
	}
	if branch == rb.Base {
		return rb, nil, fmt.Errorf("%w: %s is the base branch", ErrSameBranch, branch)
	}
	return rb, nil, fmt.Errorf("%w: %s", ErrBranchMissing, branch)
}

func listBranches(ctx context.Context, dir, base, platformRoot, only string) (*model.RepoBranches, error) {
	ctx, cancel := context.WithTimeout(ctx, branchesTimeout)
	defer cancel()
	checkouts, err := Checkouts(ctx, dir)
	if err != nil {
		return nil, err
	}
	main := checkouts[0]
	if main.Bare {
		return nil, fmt.Errorf("%w: %s belongs to a bare repository", ErrNotRepository, dir)
	}
	root := main.Path
	defaultBase, err := DefaultBranch(ctx, root)
	if err != nil {
		return nil, err
	}
	base = strings.TrimSpace(base)
	if base == "" {
		base = defaultBase
	}
	baseHead, err := refHead(ctx, root, base)
	if err != nil {
		return nil, fmt.Errorf("%w: base %s", ErrBranchMissing, base)
	}
	rb := &model.RepoBranches{
		Path: root, Base: base, DefaultBase: defaultBase, BaseHead: baseHead,
		Current: main.Branch, LocalBranches: []string{}, Branches: []model.GitBranch{},
	}
	if c, ok := mergeCheckout(checkouts, base); ok {
		rb.BaseCheckout = checkoutInfo(ctx, c, platformRoot)
	}
	byBranch := make(map[string]Checkout, len(checkouts))
	for _, c := range checkouts {
		if c.Branch == "" {
			continue
		}
		if _, seen := byBranch[c.Branch]; !seen {
			byBranch[c.Branch] = c
		}
	}
	refs, err := forEachBranch(ctx, root, baseHead, only)
	if err != nil {
		return nil, err
	}
	var remoteHeads map[string]string
	var pushRemotes map[string]string
	var pushDefault, fallback string
	if only == "" {
		remoteHeads, _ = remoteTrackingHeads(ctx, root)
		pushRemotes = branchPushRemotes(ctx, root)
		pushDefault = configuredRemote(ctx, root, "remote.pushDefault")
		fallback, _, _ = fallbackRemote(ctx, root)
	}
	for _, ref := range refs {
		if only != "" && ref.name != only {
			continue
		}
		rb.LocalBranches = append(rb.LocalBranches, ref.name)
		if ref.name == base {
			continue
		}
		if len(rb.Branches) == MaxBranches {
			rb.Truncated = true
			continue
		}
		b := model.GitBranch{
			Name: ref.name, Head: ref.head, Subject: ref.subject, CommittedAt: ref.committed,
			Ahead: ref.ahead, Behind: ref.behind,
			Upstream: ref.upstream, Tasks: []model.BranchTask{},
		}
		if only == "" {
			remote := firstPushRemote(ref.name, pushRemotes, pushDefault, fallback)
			b.PushState, b.PushRef = localPushState(ctx, root, ref, remoteHeads, remote)
		}
		if c, ok := byBranch[ref.name]; ok {
			b.Checkout = checkoutInfo(ctx, c, platformRoot)
		}
		rb.Branches = append(rb.Branches, b)
	}
	if only == "" {
		for _, c := range checkouts {
			if !c.Detached || c.Bare || c.Head == "" {
				continue
			}
			if len(rb.Branches) == MaxBranches {
				rb.Truncated = true
				break
			}
			b := model.GitBranch{Head: c.Head, Tasks: []model.BranchTask{}}
			b.Ahead, b.Behind = countAheadBehind(ctx, root, baseHead, c.Head)
			b.Subject, b.CommittedAt = commitSummary(ctx, root, c.Head)
			b.Checkout = checkoutInfo(ctx, c, platformRoot)
			rb.Branches = append(rb.Branches, b)
		}
	}
	sort.SliceStable(rb.Branches, func(i, j int) bool {
		a, b := rb.Branches[i].CommittedAt, rb.Branches[j].CommittedAt
		switch {
		case a == nil:
			return false
		case b == nil:
			return true
		default:
			return a.After(*b)
		}
	})
	// Newest first, so a patch budget that runs out leaves only old branches
	// judged by ancestry alone.
	patches := newPatchIndex(root, baseHead)
	for i := range rb.Branches {
		judgeMerged(ctx, &rb.Branches[i], patches)
	}
	return rb, nil
}

// judgeMerged sets a listed branch's Merged and MergedBy: by ancestry when no
// commit is ahead of the base, else by patch when the base has the commits'
// changes (patchIndex).
func judgeMerged(ctx context.Context, b *model.GitBranch, patches *patchIndex) {
	switch {
	case b.Ahead == 0:
		b.Merged, b.MergedBy = true, model.MergedByAncestry
	case patches.applied(ctx, b.Head, b.Ahead, b.Behind):
		b.Merged, b.MergedBy = true, model.MergedByPatch
	default:
		b.Merged, b.MergedBy = false, ""
	}
}

// unmergedCommits counts the commits of head that baseHead lacks when they
// would be lost without head. Zero means nothing is lost: every commit is on
// the base, or the base has their changes (a squash or rebase merge).
func unmergedCommits(ctx context.Context, root, head, baseHead string) (int, error) {
	merged, err := isAncestor(ctx, root, head, baseHead)
	if err != nil || merged {
		return 0, err
	}
	ahead, behind := countAheadBehind(ctx, root, baseHead, head)
	if newPatchIndex(root, baseHead).applied(ctx, head, ahead, behind) {
		return 0, nil
	}
	return max(ahead, 1), nil
}

// branchRef is one line of for-each-ref.
type branchRef struct {
	name, head, subject, upstream, push string
	committed                           *time.Time
	ahead, behind                       int
}

// forEachBranch reads every local branch with its tip, last commit, upstream
// and the ahead/behind counts against baseHead. Git 2.41+ counts in the same
// call; older git falls back to one rev-list per branch.
func forEachBranch(ctx context.Context, root, baseHead, only string) ([]branchRef, error) {
	pattern := "refs/heads/"
	if only != "" {
		pattern += only
	}
	const fields = "%(refname)%00%(objectname)%00%(committerdate:unix)%00%(upstream:short)%00%(subject)%00%(push)"
	out, err := git(ctx, root, "for-each-ref", "--format="+fields+"%00%(ahead-behind:"+baseHead+")", pattern)
	counted := err == nil
	if !counted {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if out, err = git(ctx, root, "for-each-ref", "--format="+fields, pattern); err != nil {
			return nil, fmt.Errorf("worktree: list branches: %w", err)
		}
	}
	refs := []branchRef{}
	for _, line := range strings.Split(out, "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\x00")
		if len(parts) < 6 {
			continue
		}
		name, ok := strings.CutPrefix(parts[0], "refs/heads/")
		if !ok || name == "" {
			continue
		}
		ref := branchRef{name: name, head: parts[1], upstream: parts[3], subject: parts[4], push: parts[5]}
		if sec, err := strconv.ParseInt(parts[2], 10, 64); err == nil && sec > 0 {
			at := time.Unix(sec, 0).UTC()
			ref.committed = &at
		}
		if counted && len(parts) >= 7 {
			if n, _ := fmt.Sscanf(parts[6], "%d %d", &ref.ahead, &ref.behind); n != 2 {
				ref.ahead, ref.behind = countAheadBehind(ctx, root, baseHead, ref.head)
			}
		} else {
			ref.ahead, ref.behind = countAheadBehind(ctx, root, baseHead, ref.head)
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

// remoteTrackingHeads reads the cached tips in one call. None of these refs
// say what is on the host now.
func remoteTrackingHeads(ctx context.Context, root string) (map[string]string, error) {
	out, err := git(ctx, root, "for-each-ref", "--format=%(refname) %(objectname)", "refs/remotes/")
	if err != nil {
		return nil, err
	}
	heads := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if ref, head, ok := strings.Cut(line, " "); ok {
			heads[ref] = head
		}
	}
	return heads, nil
}

// branchPushRemotes reads branch-specific remote choices in one config call.
func branchPushRemotes(ctx context.Context, root string) map[string]string {
	out, _ := git(ctx, root, "config", "--null", "--get-regexp", `^branch\..*\.(pushremote|remote)$`)
	remotes := map[string]string{}
	for _, entry := range splitNUL(out) {
		key, value, _ := strings.Cut(entry, "\n")
		if value != "" && value != "." {
			remotes[key] = value
		}
	}
	return remotes
}

func firstPushRemote(branch string, remotes map[string]string, pushDefault, fallback string) string {
	for _, name := range []string{remotes["branch."+branch+".pushremote"], pushDefault, remotes["branch."+branch+".remote"]} {
		if name != "" {
			return name
		}
	}
	return fallback
}

func localPushState(ctx context.Context, root string, ref branchRef, heads map[string]string, remote string) (state, tracking string) {
	tracking = ref.push
	if tracking == "" && remote != "" {
		tracking = remoteBranchRef(remote, ref.name)
	}
	name, ok := strings.CutPrefix(tracking, "refs/remotes/")
	if !ok {
		return "unknown", ""
	}
	head := heads[tracking]
	if head == "" {
		return "unknown", name
	}
	if ref.head == head {
		return "pushed", name
	}
	merged, err := isAncestor(ctx, root, ref.head, head)
	if err != nil {
		return "unknown", name
	}
	if merged {
		return "pushed", name
	}
	return "not_pushed", name
}

// countAheadBehind counts the commits head has that base lacks (ahead) and the
// reverse (behind). A failed count reads as one commit ahead, so an
// unreadable branch is never reported as merged.
func countAheadBehind(ctx context.Context, root, base, head string) (ahead, behind int) {
	out, err := git(ctx, root, "rev-list", "--left-right", "--count", base+"..."+head)
	if err != nil {
		return 1, 0
	}
	if n, _ := fmt.Sscanf(strings.TrimSpace(out), "%d %d", &behind, &ahead); n != 2 {
		return 1, 0
	}
	return ahead, behind
}

// commitSummary is the subject and committer date of one commit.
func commitSummary(ctx context.Context, root, commit string) (string, *time.Time) {
	out, err := git(ctx, root, "log", "-1", "--format=%ct%x00%s", commit)
	if err != nil {
		return "", nil
	}
	sec, subject, _ := strings.Cut(strings.TrimRight(out, "\n"), "\x00")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || n <= 0 {
		return subject, nil
	}
	at := time.Unix(n, 0).UTC()
	return subject, &at
}

// checkoutInfo describes one worktree for the branch listing, with its dirty
// state read without taking index.lock.
func checkoutInfo(ctx context.Context, c Checkout, platformRoot string) *model.BranchCheckout {
	info := &model.BranchCheckout{
		Path: c.Path, Main: c.Main, Missing: c.Missing, Locked: c.Locked,
		Platform: !c.Main && within(platformRoot, c.Path),
	}
	if !c.Missing {
		if out, err := git(ctx, c.Path, "--no-optional-locks", "status", "--porcelain"); err == nil {
			info.Dirty = strings.TrimSpace(out) != ""
		} else {
			info.StatusUnknown = true
		}
	}
	return info
}

// within reports whether path is root or below it.
func within(root, path string) bool {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	for _, r := range uniquePaths(root) {
		for _, p := range uniquePaths(path) {
			rel, err := filepath.Rel(r, p)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

// Within is within for callers outside the package: path is root or below it,
// symlinks in either resolved.
func Within(root, path string) bool { return within(root, path) }

func uniquePaths(p string) []string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil
	}
	out := []string{filepath.Clean(abs)}
	if real, err := filepath.EvalSymlinks(abs); err == nil && real != out[0] {
		out = append(out, real)
	}
	return out
}

// refHead resolves a local branch to its commit.
func refHead(ctx context.Context, root, branch string) (string, error) {
	if !validBranchName(branch) {
		return "", fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	out, err := git(ctx, root, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("%w: %s", ErrBranchMissing, branch)
	}
	return strings.TrimSpace(out), nil
}

// isAncestor reports whether commit is reachable from tip.
func isAncestor(ctx context.Context, root, commit, tip string) (bool, error) {
	_, err := git(ctx, root, "merge-base", "--is-ancestor", commit, tip)
	if err == nil {
		return true, nil
	}
	if exitCode(err) == 1 {
		return false, nil
	}
	return false, fmt.Errorf("worktree: compare %s with %s: %w", shortSHA(commit), shortSHA(tip), err)
}

// validBranchName rejects names git could read as an option or that cannot be
// a branch. Existence is checked separately.
func validBranchName(name string) bool {
	if name == "" || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "refs/") {
		return false
	}
	for _, r := range name {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

func exitCode(err error) int {
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		var exitErr *exec.ExitError
		if errors.As(cmdErr.Err, &exitErr) {
			return exitErr.ExitCode()
		}
	}
	return -1
}

func shortSHA(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// MergeOutcome is what MergeInto did.
type MergeOutcome struct {
	// Commit is the base branch's tip afterwards.
	Commit string
	// Method is MergeInCheckout, MergeRef or MergeNone.
	Method string
	// Checkout is the worktree merged in (MergeInCheckout only).
	Checkout      string
	AlreadyMerged bool
}

// MergeInto merges branch into base in the repository that holds dir, with a
// real merge commit (--no-ff). Nothing is forced and nothing is left half
// done:
//
//   - A branch already merged changes nothing (MergeNone).
//   - When base is checked out in a worktree (usually the main checkout), the
//     merge runs there, as git merge would. Uncommitted changes there are
//     kept when the merge leaves their files alone; one that touches them, or
//     staged changes, is ErrDirty, and a conflict is ErrConflict. guard runs first and
//     can refuse the merge, for example while an agent works in that
//     checkout.
//   - When base is checked out nowhere, the merge commit is written without a
//     checkout (git merge-tree) and base is moved to it only if it still
//     points where it did; a conflict changes nothing. This is how a branch
//     that is itself checked out in the shared checkout is merged without
//     switching that checkout away from it.
func MergeInto(ctx context.Context, dir, branch, base string, guard func(Checkout) error) (*MergeOutcome, error) {
	branch, base = strings.TrimSpace(branch), strings.TrimSpace(base)
	if branch == "" {
		return nil, fmt.Errorf("%w: branch is required", ErrBranchMissing)
	}
	if base == "" {
		return nil, fmt.Errorf("%w: base branch is required", ErrBranchMissing)
	}
	if branch == base {
		return nil, fmt.Errorf("%w: %s", ErrSameBranch, branch)
	}
	ctx, cancel := context.WithTimeout(ctx, mergeTimeout)
	defer cancel()
	checkouts, err := Checkouts(ctx, dir)
	if err != nil {
		return nil, err
	}
	root := checkouts[0].Path
	branchHead, err := refHead(ctx, root, branch)
	if err != nil {
		return nil, err
	}
	baseHead, err := refHead(ctx, root, base)
	if err != nil {
		return nil, fmt.Errorf("%w: base branch %s", ErrBranchMissing, base)
	}
	merged, err := isAncestor(ctx, root, branchHead, baseHead)
	if err != nil {
		return nil, err
	}
	if merged {
		return &MergeOutcome{Commit: baseHead, Method: MergeNone, AlreadyMerged: true}, nil
	}
	if c, ok := mergeCheckout(checkouts, base); ok {
		if guard != nil {
			if err := guard(c); err != nil {
				return nil, err
			}
		}
		if err := mergeInCheckout(ctx, c.Path, base, branch); err != nil {
			return nil, err
		}
		out, err := git(ctx, c.Path, "rev-parse", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("worktree: read merge commit: %w", err)
		}
		return &MergeOutcome{Commit: strings.TrimSpace(out), Method: MergeInCheckout, Checkout: c.Path}, nil
	}
	commit, err := mergeRef(ctx, root, branch, base, branchHead, baseHead)
	if err != nil {
		return nil, err
	}
	return &MergeOutcome{Commit: commit, Method: MergeRef}, nil
}

// mergeCheckout is the checkout MergeInto merges base in: the first one (the
// main checkout first) that has base checked out and still exists. None means
// MergeInto moves only the ref.
func mergeCheckout(checkouts []Checkout, base string) (Checkout, bool) {
	for _, c := range checkouts {
		if c.Branch == base && !c.Missing && !c.Bare {
			return c, true
		}
	}
	return Checkout{}, false
}

// mergeInCheckout runs git merge --no-ff in a checkout that has base checked
// out. Uncommitted changes there are kept when the merge leaves them alone:
// the merge is worked out first without touching the checkout (git
// merge-tree), and it is refused, with nothing changed, when it conflicts or
// changes a file that has uncommitted (or untracked) changes. Staged changes
// are refused outright, since git merge would record them in the merge commit.
// It refuses a checkout that moved off base and aborts a conflicted merge
// before reporting it.
func mergeInCheckout(ctx context.Context, checkout, base, branch string) error {
	if current := CheckedOutBranch(ctx, checkout); current != base {
		if current == "" {
			return fmt.Errorf("%w: %s is in detached HEAD state", ErrConflict, checkout)
		}
		return fmt.Errorf("%w: %s moved from %s to %s; retry the merge", ErrConflict, checkout, base, current)
	}
	out, err := git(ctx, checkout, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("worktree: status: %w", err)
	}
	dirty, staged := parseStatusZ(out)
	if len(staged) > 0 {
		return fmt.Errorf("%w: %s has staged changes (%s); commit them or unstage them before merging into %s",
			ErrDirty, checkout, listPaths(staged), base)
	}
	if len(dirty) > 0 {
		if err := checkDirtyMerge(ctx, checkout, base, branch, dirty); err != nil {
			return err
		}
	}
	mergeOut, mergeErr := git(ctx, checkout, "merge", "--no-ff", "--no-edit", branch)
	if mergeErr == nil {
		return nil
	}
	// git refuses some merges before it starts one (local changes it would
	// overwrite, changed meanwhile): then there is nothing to abort, and an
	// abort would only reset what the checkout holds.
	if _, headErr := git(ctx, checkout, "rev-parse", "-q", "--verify", "MERGE_HEAD"); headErr == nil {
		if _, abortErr := git(ctx, checkout, "merge", "--abort"); abortErr != nil {
			return fmt.Errorf("worktree: merge failed and could not abort: %v (abort: %v)", mergeErr, abortErr)
		}
	}
	if isConflict(mergeErr) || strings.Contains(mergeOut, "CONFLICT") {
		return fmt.Errorf("%w: %v", ErrConflict, mergeErr)
	}
	if isLocalChangesRefusal(mergeErr) {
		return fmt.Errorf("%w: %s: %v; nothing was changed", ErrDirty, checkout, mergeErr)
	}
	return fmt.Errorf("worktree: merge %s: %w", branch, mergeErr)
}

// checkDirtyMerge works out the merge of branch into the checkout's HEAD
// without touching it and refuses it when it conflicts or would change a path
// that has uncommitted changes (a file, or a file where the merge puts a
// directory and the other way round).
func checkDirtyMerge(ctx context.Context, checkout, base, branch string, dirty []string) error {
	out, err := git(ctx, checkout, "merge-tree", "--write-tree", "--name-only", "--no-messages", "HEAD", branch)
	if err != nil {
		if exitCode(err) == 1 {
			return fmt.Errorf("%w: merging %s into %s conflicts%s; nothing was changed",
				ErrConflict, branch, base, conflictDetail(out))
		}
		return fmt.Errorf("worktree: merge %s into %s: %w", branch, base, err)
	}
	tree := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if tree == "" {
		return fmt.Errorf("worktree: merge %s into %s: git wrote no tree", branch, base)
	}
	diff, err := git(ctx, checkout, "diff", "--name-only", "-z", "--no-renames", "HEAD", tree)
	if err != nil {
		return fmt.Errorf("worktree: diff merge of %s: %w", branch, err)
	}
	changed := map[string]bool{}
	dirs := map[string]bool{}
	for _, p := range strings.Split(diff, "\x00") {
		if p == "" {
			continue
		}
		changed[p] = true
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	var hit []string
	for _, d := range dirty {
		collides := changed[d] || dirs[d]
		for parent := path.Dir(d); !collides && parent != "." && parent != "/"; parent = path.Dir(parent) {
			collides = changed[parent]
		}
		if collides {
			hit = append(hit, d)
		}
	}
	if len(hit) > 0 {
		return fmt.Errorf("%w: %s has uncommitted changes to files the merge changes (%s); commit or stash them before merging %s into %s",
			ErrDirty, checkout, listPaths(hit), branch, base)
	}
	return nil
}

// parseStatusZ reads git status --porcelain=v1 -z: every path with
// uncommitted or untracked changes (both sides of a rename), and the ones
// among them with staged changes.
func parseStatusZ(out string) (dirty, staged []string) {
	fields := strings.Split(out, "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		x, y, p := f[0], f[1], f[3:]
		dirty = append(dirty, p)
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			if i+1 < len(fields) && fields[i+1] != "" {
				i++
				dirty = append(dirty, fields[i])
			}
		}
		if x != ' ' && x != '?' && x != '!' {
			staged = append(staged, p)
		}
	}
	return dirty, staged
}

// listPaths names at most ten paths.
func listPaths(paths []string) string {
	if len(paths) > 10 {
		return strings.Join(paths[:10], ", ") + ", …"
	}
	return strings.Join(paths, ", ")
}

// isLocalChangesRefusal reports whether git refused a merge because it would
// overwrite uncommitted or untracked files.
func isLocalChangesRefusal(err error) bool {
	msg := err.Error()
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		msg += cmdErr.Stderr
	}
	return strings.Contains(msg, "would be overwritten by merge") || strings.Contains(msg, "would be overwritten by checkout")
}

// conflictDetail names the conflicted files git merge-tree --name-only
// printed after the tree id, at most ten.
func conflictDetail(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	files := []string{}
	for _, l := range lines[min(1, len(lines)):] {
		if l = strings.TrimSpace(l); l == "" {
			break
		}
		if len(files) == 10 {
			files = append(files, "…")
			break
		}
		files = append(files, l)
	}
	if len(files) == 0 {
		return ""
	}
	return " in " + strings.Join(files, ", ")
}

// mergeRef writes the merge of branch into base without a checkout and moves
// base to it with a compare-and-swap, so a base that moved meanwhile is never
// overwritten.
func mergeRef(ctx context.Context, root, branch, base, branchHead, baseHead string) (string, error) {
	out, err := git(ctx, root, "merge-tree", "--write-tree", "--name-only", "--no-messages", baseHead, branchHead)
	if err != nil {
		if exitCode(err) == 1 {
			return "", fmt.Errorf("%w: merging %s into %s conflicts%s; nothing was changed", ErrConflict, branch, base, conflictDetail(out))
		}
		return "", fmt.Errorf("worktree: merge %s into %s: %w", branch, base, err)
	}
	tree := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if tree == "" {
		return "", fmt.Errorf("worktree: merge %s into %s: git wrote no tree", branch, base)
	}
	msg := fmt.Sprintf("Merge branch '%s' into %s", branch, base)
	commitOut, err := git(ctx, root, "commit-tree", tree, "-p", baseHead, "-p", branchHead, "-m", msg)
	if err != nil {
		return "", fmt.Errorf("worktree: write merge commit: %w", err)
	}
	commit := strings.TrimSpace(commitOut)
	if _, err := git(ctx, root, "update-ref", "-m", "merge "+branch+": Merge made by Delta Agent",
		"refs/heads/"+base, commit, baseHead); err != nil {
		return "", fmt.Errorf("%w: %s moved while merging %s; nothing was changed, retry the merge", ErrConflict, base, branch)
	}
	return commit, nil
}

// UnmergedCommits counts the commits branch has that base lacks when deleting
// branch would discard work. Zero means it loses nothing: every commit is on
// base, or base has their changes (a squash or rebase merge).
func UnmergedCommits(ctx context.Context, dir, branch, base string) (int, error) {
	root, err := Toplevel(ctx, dir)
	if err != nil {
		return 0, err
	}
	head, err := refHead(ctx, root, strings.TrimSpace(branch))
	if err != nil {
		return 0, err
	}
	baseHead, err := refHead(ctx, root, strings.TrimSpace(base))
	if err != nil {
		return 0, fmt.Errorf("%w: base branch %s", ErrBranchMissing, base)
	}
	return unmergedCommits(ctx, root, head, baseHead)
}

// DeleteBranch deletes a local branch and returns the commit it pointed at, so
// the caller can say how to restore it (git branch <name> <commit>). It
// refuses the base branch and a branch checked out in any worktree, and,
// unless force is set, a branch with commits base lacks whose changes base
// does not have either (see unmergedCommits).
func DeleteBranch(ctx context.Context, dir, branch, base string, force bool) (string, error) {
	branch, base = strings.TrimSpace(branch), strings.TrimSpace(base)
	if !validBranchName(branch) {
		return "", fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	if branch == base {
		return "", fmt.Errorf("%w: %s is the base branch and is never deleted", ErrSameBranch, branch)
	}
	checkouts, err := Checkouts(ctx, dir)
	if err != nil {
		return "", err
	}
	root := checkouts[0].Path
	head, err := refHead(ctx, root, branch)
	if err != nil {
		return "", err
	}
	for _, c := range checkouts {
		if c.Branch == branch {
			return "", fmt.Errorf("%w: %s is checked out at %s; remove that worktree or switch it to another branch first",
				ErrCheckedOut, branch, c.Path)
		}
	}
	if !force {
		baseHead, err := refHead(ctx, root, base)
		if err != nil {
			return "", fmt.Errorf("%w: base branch %s", ErrBranchMissing, base)
		}
		unmerged, err := unmergedCommits(ctx, root, head, baseHead)
		if err != nil {
			return "", err
		}
		if unmerged > 0 {
			return "", fmt.Errorf("%w: %s has %d commit(s) that %s lacks; deleting it discards them", ErrUnmerged, branch, unmerged, base)
		}
	}
	if _, err := git(ctx, root, "branch", "-D", branch); err != nil {
		return "", fmt.Errorf("worktree: delete branch %s: %w", branch, err)
	}
	// What stays of its configuration, should this fail, does no harm.
	_ = gitguard.DropBranchConfig(ctx, root, branch)
	return head, nil
}
