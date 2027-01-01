package worktree

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"deltaagent.app/delta-agent/internal/gitguard"
)

// UninstallWorktree is one registered worktree under the configured worktree
// root that `delta-agent uninstall` removes.
type UninstallWorktree struct {
	Path string
	// Branch is the short branch name checked out there, empty for a
	// detached HEAD.
	Branch  string
	Locked  bool
	Missing bool
}

// UninstallRepo is the Delta Agent cleanup of one repository: its task worktrees
// and the local task branches that no remaining checkout has checked out.
type UninstallRepo struct {
	// Root is the repository's main checkout.
	Root      string
	Worktrees []UninstallWorktree
	Branches  []string
}

// UninstallPlan is what uninstall removes from the repositories it knows.
type UninstallPlan struct {
	Repos []UninstallRepo
}

// Empty reports whether the plan has no worktrees or branches to remove.
func (p *UninstallPlan) Empty() bool {
	return p == nil || len(p.Repos) == 0
}

// PlanUninstall inspects the repositories at projectPaths for Delta Agent task
// worktrees under worktreeRoot and local task branches. A branch counts as a
// task's when it ends in the short id of one of taskIDs or of a task worktree
// found here, or sits under a legacy prefix; a retained branch of a task that
// is in neither is left alone, since nothing proves whose it is. Missing paths
// and directories outside git are skipped; any other git failure aborts the
// plan so uninstall does not delete state after an incomplete inventory.
func PlanUninstall(ctx context.Context, projectPaths, taskIDs []string, worktreeRoot string) (*UninstallPlan, error) {
	plan := &UninstallPlan{}
	seen := make(map[string]bool)
	for _, projectPath := range projectPaths {
		if strings.TrimSpace(projectPath) == "" {
			continue
		}
		checkouts, err := Checkouts(ctx, projectPath)
		if err != nil {
			if errors.Is(err, ErrNotRepository) {
				continue
			}
			return nil, fmt.Errorf("worktree: inspect %s: %w", projectPath, err)
		}
		if len(checkouts) == 0 {
			continue
		}
		root := checkouts[0].Path
		key := pathIdentity(root)
		if seen[key] {
			continue
		}
		seen[key] = true

		removed := make(map[string]bool)
		var wts []UninstallWorktree
		ids := append([]string(nil), taskIDs...)
		for _, c := range checkouts[1:] {
			if !strictlyWithin(worktreeRoot, c.Path) {
				continue
			}
			missing := c.Missing
			if !missing {
				exists, err := ExistsChecked(c.Path)
				if err != nil {
					return nil, fmt.Errorf("worktree: inspect %s: %w", c.Path, err)
				}
				missing = !exists
			}
			wts = append(wts, UninstallWorktree{
				Path: c.Path, Branch: c.Branch, Locked: c.Locked, Missing: missing,
			})
			removed[pathIdentity(c.Path)] = true
			// A task worktree's folder is named after its task.
			ids = append(ids, filepath.Base(c.Path))
		}

		remaining := make(map[string]bool)
		for _, c := range checkouts {
			if removed[pathIdentity(c.Path)] {
				continue
			}
			if c.Branch != "" {
				remaining[c.Branch] = true
			}
		}
		branches, err := planTaskBranches(ctx, root, ids, remaining)
		if err != nil {
			return nil, err
		}
		if len(wts) > 0 || len(branches) > 0 {
			plan.Repos = append(plan.Repos, UninstallRepo{
				Root: root, Worktrees: wts, Branches: branches,
			})
		}
	}
	return plan, nil
}

// planTaskBranches lists the local branches Delta Agent made for taskIDs.
// Branches checked out in a worktree
// that remains are left out.
func planTaskBranches(ctx context.Context, root string, taskIDs []string, checkedOut map[string]bool) ([]string, error) {
	out, err := git(ctx, root, "for-each-ref", "--format=%(refname)", "refs/heads/")
	if err != nil {
		return nil, fmt.Errorf("worktree: list branches in %s: %w", root, err)
	}
	// Keyed by short id, so many branches and tasks stay a lookup each.
	byShort := make(map[string]string, len(taskIDs))
	for _, id := range taskIDs {
		// Only a real task id: anything else could match a user's branch.
		if strings.HasPrefix(id, "tsk_") {
			byShort[shortID(id)] = id
		}
	}
	var branches []string
	for _, line := range strings.Split(out, "\n") {
		ref := strings.TrimSpace(line)
		name := strings.TrimPrefix(ref, "refs/heads/")
		if name == "" || checkedOut[name] || !validBranchName(name) {
			continue
		}
		if id, known := byShort[name[strings.LastIndexByte(name, '-')+1:]]; known {
			if _, owned := taskBranch(ref, id); owned {
				branches = append(branches, name)
			}
		}
	}
	return branches, nil
}

// ApplyUninstall removes every worktree and deletes every branch in plan. It
// is idempotent: on a second run absent worktrees and branches are no-ops.
func ApplyUninstall(ctx context.Context, plan *UninstallPlan) error {
	if plan == nil {
		return nil
	}
	for _, repo := range plan.Repos {
		if strings.TrimSpace(repo.Root) == "" {
			return errors.New("worktree: uninstall repository has no root")
		}
		for _, wt := range repo.Worktrees {
			if err := removeUninstallWorktree(ctx, repo.Root, wt.Path); err != nil {
				return err
			}
		}
		for _, branch := range repo.Branches {
			if err := deleteUninstallBranch(ctx, repo.Root, branch); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeUninstallWorktree removes the registration for path if it still
// exists, re-reading the registrations and the directory just before acting.
func removeUninstallWorktree(ctx context.Context, root, path string) error {
	registrations, err := listWorktreeRegistrations(ctx, root)
	if err != nil {
		return fmt.Errorf("worktree: inspect registrations in %s: %w", root, err)
	}
	var target *worktreeRegistration
	for i := range registrations {
		reg := &registrations[i]
		if samePathViaParents(reg.Path, path) || sameExistingPath(reg.Path, path) {
			target = reg
			break
		}
	}
	if target == nil {
		return nil
	}
	exists, err := ExistsChecked(path)
	if err != nil {
		return fmt.Errorf("worktree: inspect %s: %w", path, err)
	}
	if !exists {
		if !target.Locked {
			if _, err := git(ctx, root, "worktree", "prune", "--expire", "now"); err != nil {
				return fmt.Errorf("worktree: prune %s: %w", path, err)
			}
			return nil
		}
		if _, err := git(ctx, root, "worktree", "remove", "--force", "--force", path); err != nil {
			return fmt.Errorf("worktree: remove missing locked worktree %s: %w", path, err)
		}
		return nil
	}
	args := []string{"worktree", "remove", "--force"}
	if target.Locked {
		args = append(args, "--force")
	}
	args = append(args, path)
	if _, err := git(ctx, root, args...); err != nil {
		return fmt.Errorf("worktree: remove %s: %w", path, err)
	}
	return nil
}

// deleteUninstallBranch deletes a local branch. A branch that is already gone
// is a no-op.
func deleteUninstallBranch(ctx context.Context, root, branch string) error {
	if !validBranchName(branch) {
		return fmt.Errorf("worktree: invalid branch %q", branch)
	}
	present, err := branchPresent(ctx, root, branch)
	if err != nil {
		return fmt.Errorf("worktree: inspect branch %s in %s: %w", branch, root, err)
	}
	if !present {
		return nil
	}
	if _, err := git(ctx, root, "branch", "-D", "--", branch); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Tolerate a branch that disappeared between the check and delete.
		if still, checkErr := branchPresent(ctx, root, branch); checkErr == nil && !still {
			return nil
		}
		return fmt.Errorf("worktree: delete branch %s in %s: %w", branch, root, err)
	}
	// What stays of its configuration, should this fail, does no harm.
	_ = gitguard.DropBranchConfig(ctx, root, branch)
	return nil
}

func branchPresent(ctx context.Context, root, branch string) (bool, error) {
	out, err := git(ctx, root, "for-each-ref", "--format=%(refname)", "refs/heads/"+branch)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

// strictlyWithin reports whether path is below root and not root itself.
func strictlyWithin(root, path string) bool {
	if strings.TrimSpace(root) == "" || strings.TrimSpace(path) == "" {
		return false
	}
	if !within(root, path) {
		return false
	}
	return pathIdentity(root) != pathIdentity(path)
}

// pathIdentity is a stable key for a path: absolute with symlinks resolved
// when the path's parent exists, else just absolute.
func pathIdentity(path string) string {
	if resolved, err := pathWithResolvedParent(path); err == nil {
		return resolved
	}
	if abs, err := filepath.Abs(path); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(path)
}
