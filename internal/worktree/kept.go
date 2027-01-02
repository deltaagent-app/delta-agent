package worktree

import (
	"context"
	"fmt"
	"os"
	"slices"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
)

// KeptDiff is what changes on a task's branch when it is put on a commit that
// was kept apart (gitguard.SettleKept): from the branch's commit to that one,
// without what is uncommitted. It refuses a commit or a branch that is no
// longer what the person looks at.
func KeptDiff(ctx context.Context, guard *gitguard.Store, c gitguard.KeptChoice) (*model.DiffResult, error) {
	kept, err := guard.KeptCommits(ctx, c.KeptQuery)
	if err != nil {
		return nil, err
	}
	if kept.Tip != c.Tip || !slices.ContainsFunc(kept.Commits, func(k gitguard.KeptCommit) bool { return k.Commit == c.Commit }) {
		return nil, fmt.Errorf("%w", gitguard.ErrKeptMoved)
	}
	from := kept.Tip
	if from == "" {
		// A branch without commits: everything is new.
		out, err := git(ctx, kept.Dir, "hash-object", "-t", "tree", os.DevNull)
		if err != nil {
			return nil, fmt.Errorf("worktree: %w", err)
		}
		from = trimNL(out)
	}
	diff, err := compareSnapshot(ctx, kept.Dir, from, c.Commit, nil, false)
	if err != nil {
		return nil, err
	}
	diff.Mode, diff.BaseTree, diff.BaseCommit = model.DiffModeCommits, "", kept.Tip
	diff.Branch, diff.WorktreePath = kept.Branch, ""
	return diff, nil
}
