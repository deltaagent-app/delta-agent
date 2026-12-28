package runnerapi

// The start target operations: what a task that continues an
// existing branch or worktree of a runner's repository needs of the runner
// when it starts. Creating such a task resolves the target with the branch
// operations (FeatureBranches); its first run reuses the worktree that has
// the branch checked out, found with PathGitCheckouts and measured with
// PathGitMergeBase, or checks the branch out into a new task worktree with
// PathWorktreeOnBranch. Each runs the worktree function the server runs for
// a repository on its own machine; the server decides which checkout a run
// gets and records it.

// FeatureStartTarget is announced by a runner that serves the operations
// below. A task on a runner without it cannot start from a branch or
// worktree there: it is refused with runner_unsupported that says to
// update the runner.
const FeatureStartTarget = "start-target-1"

// Paths of the start target operations.
const (
	// PathWorktreeOnBranch adds the task's worktree, under the runner's
	// worktree folder, on an existing branch no worktree has checked out
	// (worktree.Manager.CreateOnBranch). The branch is never created or
	// moved. The answer is WorktreePrepareResponse; a branch the repository
	// lacks is refused as worktree.ErrBranchMissing.
	PathWorktreeOnBranch = "/v1/worktree/on-branch"
	// PathGitMergeBase names the merge base of two commits
	// (worktree.MergeBase).
	PathGitMergeBase = "/v1/git/merge-base"
)

// WorktreeOnBranchRequest checks Branch out into TaskID's new worktree of
// Repo's repository. Base is the branch it is compared with and merged
// into ("" for the repository's HEAD); the answer's base commit is the
// branch's merge base with it.
type WorktreeOnBranchRequest struct {
	Repo   string `json:"repo"`
	TaskID string `json:"task_id"`
	Branch string `json:"branch"`
	Base   string `json:"base,omitempty"`
}

// MergeBaseRequest asks for the merge base of A and B in Repo's
// repository.
type MergeBaseRequest struct {
	Repo string `json:"repo"`
	A    string `json:"a"`
	B    string `json:"b"`
}

// MergeBaseResponse is the merge base commit.
type MergeBaseResponse struct {
	Commit string `json:"commit"`
}
