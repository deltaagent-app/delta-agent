package worktree

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Merge merges branch into the branch currently checked out in repo, using a
// real merge commit (--no-ff). It refuses a merge that would touch uncommitted
// changes (see mergeInCheckout), a detached HEAD,
// a missing branch and a merge into the same branch. On conflicts the merge is
// aborted before the typed error is returned; nothing is forced.
func (m *Manager) Merge(ctx context.Context, repo, branch string) error {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return fmt.Errorf("%w: branch is required", ErrBranchMissing)
	}
	if !validBranchName(branch) {
		return fmt.Errorf("%w: %q", ErrBranchMissing, branch)
	}
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return err
	}
	baseOut, err := git(ctx, root, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return fmt.Errorf("worktree: resolve base branch: %w", err)
	}
	base := trimNL(strings.TrimSpace(baseOut))
	if base == "HEAD" {
		return fmt.Errorf("%w: repository is in detached HEAD state", ErrConflict)
	}
	if branch == base {
		return fmt.Errorf("%w: %s", ErrSameBranch, branch)
	}
	if _, err := git(ctx, root, "rev-parse", "--verify", branch+"^{commit}"); err != nil {
		return fmt.Errorf("%w: %s", ErrBranchMissing, branch)
	}
	return mergeInCheckout(ctx, root, base, branch)
}

// isConflict reports whether git's merge diagnostic describes a content
// conflict rather than an unrelated failure.
func isConflict(err error) bool {
	var cmdErr *CommandError
	if errors.As(err, &cmdErr) {
		msg := cmdErr.Stderr
		if strings.Contains(msg, "CONFLICT") || strings.Contains(msg, "Automatic merge failed") {
			return true
		}
	}
	return strings.Contains(err.Error(), "CONFLICT")
}
