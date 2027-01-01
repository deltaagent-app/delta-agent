// Package worktree wraps the git CLI to give each platform task its own
// checkout: create a worktree and branch from the repository HEAD, review the
// resulting diff, merge the branch back into the base checkout, and remove the
// worktree when it is clean.
//
// The package deliberately uses the git binary (no new module dependency) and
// never force-writes user work implicitly: merges and ordinary removals are
// refused on a dirty checkout. RemoveForce is explicit. Create force-cleans only
// the directory it atomically reserved for a failed add, after proving the path
// still names that same directory; an unregistered partial may then be removed
// through a filesystem root confined to the manager root. The branch is kept.
package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/gitguard"
)

// Sentinel errors the API maps to 409 Conflict.
var (
	// ErrDirty means a checkout has uncommitted changes.
	ErrDirty = errors.New("worktree: checkout has uncommitted changes")
	// ErrConflict means a merge would conflict or is otherwise unsafe.
	ErrConflict = errors.New("worktree: merge conflict")
	// ErrSameBranch means the branch being merged is the checked-out branch.
	ErrSameBranch = errors.New("worktree: cannot merge a branch into itself")
	// ErrBranchMissing means the source branch does not exist.
	ErrBranchMissing = errors.New("worktree: branch does not exist")
	// ErrNoCommit means the repository has no commit to branch from.
	ErrNoCommit = errors.New("worktree: repository has no commit")
	// ErrNotRepository means the path is not inside a git worktree.
	ErrNotRepository = errors.New("worktree: not a git repository")
	// ErrExists means the target worktree path is already present.
	ErrExists = errors.New("worktree: worktree path already exists")
	// ErrInspection means a path could not be proven absent. Callers must fail
	// closed rather than treat a possibly existing checkout as gone.
	ErrInspection = errors.New("worktree: path could not be inspected")
	// ErrRepositoryChanged means the folder's Git repository is not the one
	// its task started with, or was given configuration that would run a
	// program. No git command ran there.
	ErrRepositoryChanged = gitguard.ErrChanged
)

// Manager creates and inspects task worktrees under Root.
type Manager struct {
	Root string
	// Guard records the repository of each worktree the manager makes; nil
	// records nothing.
	Guard *gitguard.Store
}

const worktreeAddCleanupTimeout = 10 * time.Second

// Worktree is one created checkout.
type Worktree struct {
	Path       string
	Branch     string
	BaseCommit string
	BaseBranch string
	RepoRoot   string
}

// New returns a manager rooted at root. The root directory is created lazily by
// Create.
func New(root string) *Manager { return &Manager{Root: root} }

func (m *Manager) taskPath(taskID string) (string, error) {
	if m == nil || strings.TrimSpace(m.Root) == "" {
		return "", errors.New("worktree: root is not configured")
	}
	if strings.TrimSpace(taskID) == "" {
		return "", errors.New("worktree: task id is required")
	}
	if taskID == "." || taskID == ".." || strings.ContainsAny(taskID, `/\`) {
		return "", fmt.Errorf("worktree: invalid task id %q", taskID)
	}
	return filepath.Join(m.Root, taskID), nil
}

// CommandError records a failed git invocation with its diagnostic output.
type CommandError struct {
	Args   []string
	Err    error
	Stderr string
}

func (e *CommandError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = e.Err.Error()
	}
	return fmt.Sprintf("git %s: %s", strings.Join(e.Args, " "), msg)
}

func (e *CommandError) Unwrap() error { return e.Err }

// git runs git -C dir args... and returns stdout. Failures include stderr in a
// *CommandError. The end of ctx ends git and every helper it started. The
// repository is the one recorded for a task's folder (package gitguard):
// ErrRepositoryChanged when the folder no longer leads there.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	return gitEnv(ctx, dir, nil, args...)
}

func trimNL(s string) string { return strings.TrimRight(s, "\r\n") }

// repoRoot resolves the top-level checkout for repo.
func (m *Manager) repoRoot(ctx context.Context, repo string) (string, error) {
	if strings.TrimSpace(repo) == "" {
		return "", errors.New("worktree: repo path is required")
	}
	out, err := git(ctx, repo, "rev-parse", "--show-toplevel")
	if errors.Is(err, ErrRepositoryChanged) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNotRepository, err)
	}
	root := trimNL(strings.TrimSpace(out))
	if root == "" {
		return "", ErrNotRepository
	}
	return root, nil
}

// gitCommonDir returns an absolute common Git directory. Git may print a path
// relative to dir (notably for a linked worktree), so resolve it before callers
// compare repositories.
func gitCommonDir(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	common := trimNL(out)
	if common == "" {
		return "", errors.New("worktree: git common directory is empty")
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(dir, common)
	}
	abs, err := filepath.Abs(common)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

// Create adds a worktree for taskID from the repository's current HEAD. A dirty
// main checkout is allowed: the worktree is created from the committed HEAD,
// which is exactly the isolation this package provides.
//
// When the derived branch already exists (for example after the worktree was
// cleaned up but the branch was deliberately kept), the new checkout reattaches
// to that branch and recovers its original base commit instead of treating the
// repository's now-current HEAD as the base.
func (m *Manager) Create(ctx context.Context, repo, taskID, title string) (*Worktree, error) {
	return m.CreateFrom(ctx, repo, taskID, title, "")
}

// CreateFrom is Create with the new branch starting at the local branch from
// instead of the repository's HEAD; from is then the base the task is compared
// with and merged into. An empty from, or a branch that no longer exists, is
// Create.
func (m *Manager) CreateFrom(ctx context.Context, repo, taskID, title, from string) (*Worktree, error) {
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	from = strings.TrimSpace(from)
	if from != "" && (!validBranchName(from) || !branchExists(ctx, root, from)) {
		from = ""
	}
	return m.create(ctx, repo, taskID, branchName(title, taskID), "", "", from)
}

// AdoptOrCreateFrom adopts the clean checkout an earlier attempt left for
// taskID (Adopt), or makes one with CreateFrom. An adopted checkout gets from
// as its base branch too, when that branch exists.
func (m *Manager) AdoptOrCreateFrom(ctx context.Context, repo, taskID, title, from string) (*Worktree, error) {
	wt, err := m.Adopt(ctx, repo, taskID)
	if err != nil {
		return nil, err
	}
	if wt == nil {
		return m.CreateFrom(ctx, repo, taskID, title, from)
	}
	from = strings.TrimSpace(from)
	if from != "" && validBranchName(from) && branchExists(ctx, wt.RepoRoot, from) {
		wt.BaseBranch = from
	}
	return wt, nil
}

// CreateOnBranch adds a worktree for taskID that checks out branch, an
// existing local branch that no worktree has checked out, so a new task can
// continue work already on it. base names the branch it is compared with and
// merged into; the recorded base commit is the branch's merge base with it,
// so the task's diff covers all of the branch's unmerged work. The branch is
// never created or moved.
func (m *Manager) CreateOnBranch(ctx context.Context, repo, taskID, branch, base string) (*Worktree, error) {
	branch = strings.TrimSpace(branch)
	if !validBranchName(branch) {
		return nil, fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	if !branchExists(ctx, root, branch) {
		return nil, fmt.Errorf("%w: %s", ErrBranchMissing, branch)
	}
	base = strings.TrimSpace(base)
	if base == "" {
		base = "HEAD"
	}
	return m.create(ctx, repo, taskID, branch, base, "", "")
}

// create adds the worktree for taskID on branch. existingBase is empty for a
// task branch Create derives (a new branch from HEAD, or a reattach to a kept
// one); otherwise the branch must exist and existingBase is its base.
// knownBase, when set, is the base commit a reattached task branch was
// recorded with on another machine (ImportTask): it is kept when it is an
// ancestor of the branch here, instead of being recovered from the reflog.
// from, when set, is the existing local branch a new task branch starts at.
func (m *Manager) create(ctx context.Context, repo, taskID, branch, existingBase, knownBase, from string) (*Worktree, error) {
	path, err := m.taskPath(taskID)
	if err != nil {
		return nil, err
	}
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	headCommit, err := git(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, ErrNoCommit
	}
	baseBranch, err := git(ctx, root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve base branch: %w", err)
	}
	if from != "" {
		headCommit, err = git(ctx, root, "rev-parse", "--verify", "refs/heads/"+from+"^{commit}")
		if err != nil {
			return nil, fmt.Errorf("worktree: resolve %s: %w", from, err)
		}
		baseBranch = from
	}
	info, err := lstatExisting(path)
	if err != nil {
		return nil, err
	}
	if info != nil {
		return nil, fmt.Errorf("%w: %s", ErrExists, path)
	}

	registrations, err := listWorktreeRegistrations(ctx, root)
	if err != nil {
		return nil, err
	}
	// A repo-wide prune can unregister a different task's worktree when git
	// cannot stat it (for example a mode-000 directory). Replace only a stale
	// registration for this exact, now-confirmed-missing path.
	var target *worktreeRegistration
	branchRef := "refs/heads/" + branch
	for i := range registrations {
		reg := &registrations[i]
		sameTarget := samePathViaParents(reg.Path, path)
		if sameTarget {
			target = reg
		}
		if reg.Branch == branchRef && !sameTarget {
			return nil, fmt.Errorf("worktree: branch %s is checked out at %s", branch, reg.Path)
		}
	}
	reattaching := branchExists(ctx, root, branch)
	baseCommit := trimNL(headCommit)
	switch {
	case existingBase != "":
		if !reattaching {
			return nil, fmt.Errorf("%w: %s", ErrBranchMissing, branch)
		}
		out, err := git(ctx, root, "merge-base", "--", existingBase, "refs/heads/"+branch)
		if err != nil || strings.TrimSpace(out) == "" {
			// Unrelated histories: the diff starts at the branch's own head.
			out, err = git(ctx, root, "rev-parse", "--verify", "refs/heads/"+branch+"^{commit}")
			if err != nil {
				return nil, fmt.Errorf("worktree: resolve %s: %w", branch, err)
			}
		}
		baseCommit = trimNL(strings.TrimSpace(out))
		if existingBase != "HEAD" {
			baseBranch = existingBase
		}
	case reattaching && knownBase != "" && validObjectName(knownBase) && contains(ctx, root, knownBase, "refs/heads/"+branch):
		baseCommit = knownBase
	case reattaching:
		baseCommit, err = recoverBaseCommit(ctx, root, branch)
		if err != nil {
			return nil, err
		}
	}

	// All validation is complete. Reserve the target before invoking git so a
	// failed add can only clean the directory this attempt created. Git accepts
	// an existing empty directory, and Mkdir fails atomically if another entry
	// won the race after the inspection above.
	if err := os.MkdirAll(m.Root, 0o755); err != nil {
		return nil, fmt.Errorf("worktree: create root %s: %w", m.Root, err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("%w: %s", ErrExists, path)
		}
		return nil, fmt.Errorf("worktree: reserve %s: %w", path, err)
	}
	reservedInfo, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: record identity of reserved directory %s: %w", ErrInspection, path, err)
	}
	if !reservedInfo.IsDir() || reservedInfo.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s changed while being reserved", ErrExists, path)
	}

	args := []string{"worktree", "add"}
	if target != nil {
		// --force overrides a missing path's stale registration. A locked
		// missing path needs it twice; no other worktree is touched.
		args = append(args, "--force")
		if target.Locked {
			args = append(args, "--force")
		}
	}
	if reattaching {
		args = append(args, path, branch)
	} else {
		args = append(args, "-b", branch, path, baseCommit)
	}
	if _, err := git(ctx, root, args...); err != nil {
		addErr := fmt.Errorf("worktree: add %s: %w", path, err)
		// git can leave a checkout (and its registration) behind before an add
		// reports failure. Cleanup must survive cancellation of the failed start,
		// but remains bounded so a broken git cannot hang recovery forever.
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeAddCleanupTimeout)
		defer cancel()
		if cleanupErr := m.cleanupFailedAdd(cleanupCtx, root, path, taskID, reservedInfo); cleanupErr != nil {
			return nil, errors.Join(addErr, fmt.Errorf("worktree: clean up failed add %s: %w", path, cleanupErr))
		}
		return nil, addErr
	}
	// Nothing has worked in the checkout yet, so what .git says is git's own.
	err = m.Guard.Created(path)
	if err == nil {
		err = gitguard.InheritConfig(ctx, root, path)
	}
	if err != nil {
		if _, rmErr := git(ctx, root, "worktree", "remove", "--force", path); rmErr != nil {
			return nil, errors.Join(err, rmErr)
		}
		return nil, err
	}
	return &Worktree{
		Path:       path,
		Branch:     branch,
		BaseCommit: baseCommit,
		BaseBranch: trimNL(strings.TrimSpace(baseBranch)),
		RepoRoot:   root,
	}, nil
}

// cleanupFailedAdd removes only the directory reserved by this Create attempt.
// The inode check is the ownership boundary: a path that disappeared, changed,
// or was replaced by another checkout is never deleted. Git removes registered
// partial worktrees first; only a proven-unregistered partial falls back to a
// filesystem root confined to the manager root.
func (m *Manager) cleanupFailedAdd(ctx context.Context, repo, path, taskID string, reserved os.FileInfo) error {
	managerRoot, err := os.OpenRoot(m.Root)
	if err != nil {
		return failedAddOwnershipError(path, err)
	}
	defer managerRoot.Close()
	if err := proveReservedDirectory(managerRoot, taskID, path, reserved); err != nil {
		return err
	}

	if _, err := git(ctx, repo, "worktree", "remove", "--force", path); err == nil {
		return nil
	} else {
		removeErr := fmt.Errorf("worktree: remove %s: %w", path, err)
		registrations, listErr := listWorktreeRegistrations(ctx, repo)
		if listErr != nil {
			return errors.Join(removeErr, fmt.Errorf("worktree: inspect registrations for failed add %s: %w", path, listErr))
		}
		for _, reg := range registrations {
			if sameExistingPath(reg.Path, path) {
				// A registered checkout is git's responsibility. Do not bypass a
				// remove failure by deleting its administrative state on disk.
				return removeErr
			}
		}
		// Re-prove ownership immediately before the destructive fallback in
		// case git's failed remove observed a concurrently replaced path.
		if err := proveReservedDirectory(managerRoot, taskID, path, reserved); err != nil {
			return errors.Join(removeErr, err)
		}
		if err := managerRoot.RemoveAll(taskID); err != nil {
			return errors.Join(removeErr, fmt.Errorf("worktree: remove unregistered partial %s: %w", path, err))
		}
		// The partial is gone, but retain git's diagnostic so callers can see
		// every cleanup failure that occurred during recovery.
		return removeErr
	}
}

func proveReservedDirectory(root *os.Root, name, path string, reserved os.FileInfo) error {
	current, err := root.Lstat(name)
	if err != nil {
		return failedAddOwnershipError(path, err)
	}
	if !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(reserved, current) {
		return failedAddOwnershipError(path, nil)
	}
	return nil
}

func failedAddOwnershipError(path string, err error) error {
	if err != nil {
		return fmt.Errorf("worktree: ownership of reserved directory %s could not be proven; refusing cleanup: %w", path, err)
	}
	return fmt.Errorf("worktree: ownership of reserved directory %s could not be proven; refusing cleanup", path)
}

// Adopt reclaims a clean worktree left behind when creation succeeded but its
// result was not persisted. It never repairs or removes an existing path: only
// an unlocked, non-prunable registration for this repository, on a Delta Agent task
// branch whose immutable short-id suffix matches taskID, is safe to adopt. The
// title is deliberately not part of this identity, so a task renamed after a
// crash still adopts its old checkout. A missing deterministic path is ordinary
// absence.
func (m *Manager) Adopt(ctx context.Context, repo, taskID string) (*Worktree, error) {
	path, err := m.taskPath(taskID)
	if err != nil {
		return nil, err
	}
	info, err := lstatExisting(path)
	if err != nil {
		return nil, err
	}
	if info == nil {
		return nil, nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s is a symlink", ErrExists, path)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrExists, path)
	}

	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	registrations, err := listWorktreeRegistrations(ctx, root)
	if err != nil {
		return nil, err
	}
	var target *worktreeRegistration
	for i := range registrations {
		reg := &registrations[i]
		if !sameExistingPath(reg.Path, path) {
			continue
		}
		if target != nil {
			return nil, fmt.Errorf("%w: %s has multiple worktree registrations", ErrExists, path)
		}
		target = reg
	}
	if target == nil {
		return nil, fmt.Errorf("%w: %s is not a registered worktree", ErrExists, path)
	}
	if target.Locked {
		return nil, fmt.Errorf("%w: %s is locked", ErrExists, path)
	}
	if target.Prunable {
		return nil, fmt.Errorf("%w: %s is prunable", ErrExists, path)
	}
	branch, ok := taskBranch(target.Branch, taskID)
	if !ok {
		return nil, fmt.Errorf("%w: %s is on %q, want a task branch ending in %q", ErrExists, path, target.Branch, shortID(taskID))
	}
	branchRef := "refs/heads/" + branch
	if err := m.Guard.Adopt(path, root); err != nil {
		return nil, err
	}
	worktreeCommon, err := gitCommonDir(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("worktree: adopt %s: resolve git repository: %w", path, err)
	}
	repoCommon, err := gitCommonDir(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve repository %s: %w", root, err)
	}
	if !sameExistingPath(worktreeCommon, repoCommon) {
		return nil, fmt.Errorf("%w: %s belongs to a different git repository", ErrExists, path)
	}
	clean, err := m.Clean(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("worktree: adopt %s: inspect checkout: %w", path, err)
	}
	if !clean {
		return nil, fmt.Errorf("%w: %s is dirty", ErrExists, path)
	}

	baseCommit, err := recoverBaseCommit(ctx, root, branch)
	if err != nil {
		return nil, err
	}
	baseBranch, err := git(ctx, root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve base branch: %w", err)
	}
	checkedOut, err := git(ctx, path, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not checked out on %s: %v", ErrExists, path, branch, err)
	}
	if got := trimNL(strings.TrimSpace(checkedOut)); got != branchRef {
		return nil, fmt.Errorf("%w: %s is on %q, want %q", ErrExists, path, got, branchRef)
	}
	finalInfo, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s changed during adoption: %w", ErrExists, path, err)
	}
	if !finalInfo.IsDir() || finalInfo.Mode()&os.ModeSymlink != 0 || !os.SameFile(info, finalInfo) {
		return nil, fmt.Errorf("%w: %s changed during adoption", ErrExists, path)
	}
	return &Worktree{
		Path:       path,
		Branch:     branch,
		BaseCommit: baseCommit,
		BaseBranch: trimNL(strings.TrimSpace(baseBranch)),
		RepoRoot:   root,
	}, nil
}

// taskBranch validates a registered branch without depending on the mutable
// task title. A task branch is <slug>-<shortid>; only the immutable short-id suffix
// ties a crashed checkout to a task that may since have been renamed.
func taskBranch(branchRef, taskID string) (string, bool) {
	branch, ok := strings.CutPrefix(branchRef, "refs/heads/")
	if !ok {
		return "", false
	}
	slug, ok := strings.CutSuffix(branch, "-"+shortID(taskID))
	if !ok || slug == "" || len(slug) > 32 || slug != slugify(slug) {
		return "", false
	}
	return branch, true
}

// recoverBaseCommit prefers the oldest branch-creation reflog entry so task
// history keeps its original base even after commits land on the branch. The
// reflog is newest-first and cannot be reversed, so each match replaces the
// previous candidate. Reflogs are optional; a merge base is the safe fallback.
func recoverBaseCommit(ctx context.Context, root, branch string) (string, error) {
	branchRef := "refs/heads/" + branch
	var baseCommit string
	if out, err := git(ctx, root, "reflog", "show", "--no-color", "--format=%H%x00%gs", branchRef); err == nil {
		for _, line := range strings.Split(out, "\n") {
			hash, message, ok := strings.Cut(line, "\x00")
			if !ok || !strings.HasPrefix(message, "branch: Created from ") {
				continue
			}
			hash = strings.TrimSpace(hash)
			if hash == "" {
				continue
			}
			if commit, err := git(ctx, root, "rev-parse", "--verify", hash+"^{commit}"); err == nil {
				baseCommit = trimNL(strings.TrimSpace(commit))
			}
		}
	}
	if baseCommit != "" {
		return baseCommit, nil
	}
	out, err := git(ctx, root, "merge-base", "HEAD", branchRef)
	if err != nil {
		return "", fmt.Errorf("worktree: recover base commit for %s: %w", branch, err)
	}
	baseCommit = trimNL(strings.TrimSpace(out))
	if baseCommit == "" {
		return "", fmt.Errorf("worktree: recover base commit for %s: no merge base with HEAD", branch)
	}
	return baseCommit, nil
}

func branchExists(ctx context.Context, repo, branch string) bool {
	_, err := git(ctx, repo, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// worktreeRegistration is the subset of git worktree list --porcelain -z used
// to repair one missing path and to adopt an existing checkout safely.
type worktreeRegistration struct {
	Path     string
	Head     string
	Branch   string
	Detached bool
	Bare     bool
	Locked   bool
	Prunable bool
}

func listWorktreeRegistrations(ctx context.Context, repo string) ([]worktreeRegistration, error) {
	out, err := git(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, fmt.Errorf("worktree: list: %w", err)
	}
	var regs []worktreeRegistration
	var current worktreeRegistration
	flush := func() {
		if current.Path != "" {
			regs = append(regs, current)
		}
		current = worktreeRegistration{}
	}
	for _, field := range strings.Split(out, "\x00") {
		if field == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(field, "worktree "):
			current.Path = strings.TrimPrefix(field, "worktree ")
		case strings.HasPrefix(field, "HEAD "):
			current.Head = strings.TrimPrefix(field, "HEAD ")
		case strings.HasPrefix(field, "branch "):
			current.Branch = strings.TrimPrefix(field, "branch ")
		case field == "detached":
			current.Detached = true
		case field == "bare":
			current.Bare = true
		case field == "locked" || strings.HasPrefix(field, "locked "):
			current.Locked = true
		case field == "prunable" || strings.HasPrefix(field, "prunable "):
			current.Prunable = true
		}
	}
	flush()
	return regs, nil
}

func samePath(a, b string) bool {
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	return errA == nil && errB == nil && filepath.Clean(aa) == filepath.Clean(bb)
}

// sameExistingPath also recognises two spellings of the same directory, such as
// a worktree reached through a symlinked manager root. Adopt calls it only after
// proving its deterministic path itself is a real directory.
func sameExistingPath(a, b string) bool {
	if samePath(a, b) {
		return true
	}
	ai, errA := os.Stat(a)
	bi, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ai, bi)
}

// samePathViaParents compares paths after resolving symlinks in their existing
// parents. Create uses it only for a confirmed-missing target, so a manager root
// reached through a symlink still matches Git's canonical stale registration.
func samePathViaParents(a, b string) bool {
	if samePath(a, b) {
		return true
	}
	aa, errA := pathWithResolvedParent(a)
	bb, errB := pathWithResolvedParent(b)
	return errA == nil && errB == nil && samePath(aa, bb)
}

func pathWithResolvedParent(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(abs)), nil
}

// branchName builds <slug>-<shortid>. The slug is lowercase [a-z0-9-], at most
// 32 characters, and "task" when the title has no usable character. The short
// id is immutable across title changes and is also Adopt's identity check.
func branchName(title, taskID string) string {
	slug := slugify(title)
	if slug == "" {
		slug = "task"
	}
	return slug + "-" + shortID(taskID)
}

func slugify(title string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		default:
			if unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' || r == '.' ||
				r == ':' || r == ',' {
				if !lastDash && b.Len() > 0 {
					b.WriteByte('-')
					lastDash = true
				}
			}
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

var nonRefChars = regexp.MustCompile(`[^a-z0-9]+`)

func shortID(taskID string) string {
	s := nonRefChars.ReplaceAllString(strings.ToLower(taskID), "")
	if len(s) > 6 {
		s = s[len(s)-6:]
	}
	if s == "" {
		return "task"
	}
	return s
}

// CurrentBranch returns the branch checked out at repo.
func (m *Manager) CurrentBranch(ctx context.Context, repo string) (string, error) {
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return "", err
	}
	out, err := git(ctx, root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", fmt.Errorf("worktree: resolve branch: %w", err)
	}
	return trimNL(strings.TrimSpace(out)), nil
}

// Dirty reports whether repo has uncommitted (including untracked) changes.
func (m *Manager) Dirty(ctx context.Context, repo string) (bool, error) {
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return false, err
	}
	out, err := git(ctx, root, "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("worktree: status: %w", err)
	}
	return strings.TrimSpace(out) != "", nil
}

// Exists reports whether path is an existing directory. Inspection errors count
// as absence; callers that must preserve a possibly existing checkout should use
// ExistsChecked instead.
func Exists(path string) bool {
	exists, _ := ExistsChecked(path)
	return exists
}

// lstatExisting reports any existing directory entry, including a symlink or a
// regular file. A missing path (or ENOTDIR below a file ancestor) is absence;
// every other inspection error fails closed.
func lstatExisting(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrInspection, path, err)
	}
	return info, nil
}

// ExistsChecked reports whether path is an existing directory. A missing path,
// including ENOTDIR when an ancestor is a regular file, is ordinary absence.
// Every other stat error wraps ErrInspection so destructive callers can fail
// closed when they cannot prove the checkout is gone.
func ExistsChecked(path string) (bool, error) {
	if strings.TrimSpace(path) == "" {
		return false, nil
	}
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: %s: %w", ErrInspection, path, err)
	}
	return st.IsDir(), nil
}

// Clean reports whether the worktree has no uncommitted changes. A worktree
// that no longer exists counts as clean (there is nothing left to preserve).
// An uninspectable path is an error, never clean.
func (m *Manager) Clean(ctx context.Context, worktreePath string) (bool, error) {
	if strings.TrimSpace(worktreePath) == "" {
		return false, errors.New("worktree: path is required")
	}
	exists, err := ExistsChecked(worktreePath)
	if err != nil {
		return false, err
	}
	if !exists {
		return true, nil
	}
	out, err := git(ctx, worktreePath, "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("worktree: status: %w", err)
	}
	return strings.TrimSpace(out) == "", nil
}

// Remove deletes the worktree checkout when it is clean. The branch is kept on
// purpose so committed work remains recoverable.
func (m *Manager) Remove(ctx context.Context, repo, worktreePath string) error {
	_, err := m.RemoveWithResult(ctx, repo, worktreePath, false)
	return err
}

// RemoveForce deletes the worktree checkout even when it has uncommitted
// changes. Only call this when the user explicitly asked for a forced cleanup.
func (m *Manager) RemoveForce(ctx context.Context, repo, worktreePath string) error {
	_, err := m.RemoveWithResult(ctx, repo, worktreePath, true)
	return err
}

// RemoveWithResult is Remove or RemoveForce and also reports whether a checkout
// or its stale registration was removed. An absent path with no matching
// registration is an idempotent no-op. Force is only for an explicit cleanup.
func (m *Manager) RemoveWithResult(ctx context.Context, repo, worktreePath string, force bool) (bool, error) {
	if !force {
		clean, err := m.Clean(ctx, worktreePath)
		if err != nil {
			return false, err
		}
		if !clean {
			return false, fmt.Errorf("%w: %s", ErrDirty, worktreePath)
		}
	}
	return m.remove(ctx, repo, worktreePath, force)
}

func (m *Manager) remove(ctx context.Context, repo, worktreePath string, force bool) (bool, error) {
	if strings.TrimSpace(worktreePath) == "" {
		return false, errors.New("worktree: path is required")
	}
	exists, err := ExistsChecked(worktreePath)
	if err != nil {
		return false, err
	}
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		// Preserve the idempotent missing-path behavior when there is no
		// repository left in which to inspect or clear a registration.
		if !exists && errors.Is(err, ErrNotRepository) {
			m.Guard.Forget(worktreePath)
			return false, nil
		}
		return false, err
	}
	args := []string{"worktree", "remove"}
	if !exists {
		// Never run a repo-wide prune: git can treat another task's mode-000
		// checkout as missing and unregister its index/HEAD. Remove only this
		// exact registration after Delta Agent has proven its directory absent.
		registrations, err := listWorktreeRegistrations(ctx, root)
		if err != nil {
			return false, err
		}
		var target *worktreeRegistration
		for i := range registrations {
			if samePathViaParents(registrations[i].Path, worktreePath) {
				target = &registrations[i]
				break
			}
		}
		if target == nil {
			m.Guard.Forget(worktreePath)
			return false, nil
		}
		// Git accepts --force for a missing directory. A locked registration
		// needs the explicit force a second time; no other worktree is touched.
		args = append(args, "--force")
		if target.Locked {
			args = append(args, "--force")
		}
	} else if force {
		args = append(args, "--force")
	}
	args = append(args, worktreePath)
	if _, err := git(ctx, root, args...); err != nil {
		return false, fmt.Errorf("worktree: remove %s: %w", worktreePath, err)
	}
	m.Guard.Forget(worktreePath)
	return true, nil
}
