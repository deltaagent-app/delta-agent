package runnerapi

import "deltaagent.app/delta-agent/internal/worktree"

// The operations behind a task that an agent of Agent mode finishes by
// itself: where the task's work stands against the branch it goes into, and
// the merge of exactly the commit that was checked. A check's answer says
// which commit that was (CheckRunResponse.Commit and Tree).

// FeatureExactMerge is announced by a runner that serves the operations below.
// No agent finishes a task on a runner without it.
const FeatureExactMerge = "exact-merge-1"

// Paths of the exact merge operations.
const (
	// PathGitExactState is worktree.ReadExact; the answer is its ExactState.
	PathGitExactState = "/v1/git/exact-state"
	// PathGitExactMerge is worktree.MergeExact; the answer is MergeResponse.
	PathGitExactMerge = "/v1/git/exact-merge"
)

// ExactStateRequest reads the checkout at Dir, on Branch, against Base.
type ExactStateRequest struct {
	Dir    string `json:"dir"`
	Branch string `json:"branch"`
	Base   string `json:"base"`
}

// ExactMergeRequest merges one commit in Repo's repository. Busy is
// MergeRequest's.
type ExactMergeRequest struct {
	Repo string `json:"repo"`
	worktree.ExactMerge
	Busy []LiveDir `json:"busy,omitempty"`
}
