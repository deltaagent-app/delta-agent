package runnerapi

import "deltaagent.app/delta-agent/internal/worktree"

// The operation behind a push of a task's branch by the server for an agent
// of Agent mode: what the branch would send to its Git host. The push itself is
// PathRequestOpen with a commit.

// FeatureBranchPush is announced by a runner that serves the operation below
// and heeds Draft, Commit and Single of RequestOpenRequest. An older one would
// leave those out in silence, so nothing is pushed there for an agent.
const FeatureBranchPush = "branch-push-1"

// PathGitPushState is worktree.Manager.ReadPush; the request is its PushQuery
// and the answer its PushState.
const PathGitPushState = "/v1/git/push-state"

// PathGitPushExact is worktree.Manager.PushExact, for a task in the sandbox
// that a person allowed to push (FeatureSandboxAsk): one commit, no request.
const PathGitPushExact = "/v1/git/push-exact"

// PushExactRequest pushes one commit.
type PushExactRequest struct {
	worktree.ExactPush
}

// PushStateRequest compares a branch with the Git host.
type PushStateRequest struct {
	worktree.PushQuery
}
