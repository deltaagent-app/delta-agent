package runnerapi

import (
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
)

// PathGitKept is about the commits of a task that were kept apart from its
// branch (gitguard.Aside): what they are, and a person's choice about one.
const PathGitKept = "/v1/git/kept"

// FeatureGitKept is announced by a runner that serves PathGitKept.
const FeatureGitKept = "git-kept-1"

// What PathGitKept does.
const (
	// GitKeptList describes them, GitKeptDiff compares one with the branch.
	GitKeptList = "list"
	GitKeptDiff = "diff"
	// GitKeptSettle puts the branch on one, or drops it.
	GitKeptSettle = "settle"
)

// GitKeptRequest names the task, and for one commit that and what the person
// saw.
type GitKeptRequest struct {
	Do string `json:"do"`
	gitguard.KeptChoice
}

// GitKeptResponse answers GitKeptList and GitKeptDiff.
type GitKeptResponse struct {
	Kept *gitguard.Kept    `json:"kept,omitempty"`
	Diff *model.DiffResult `json:"diff,omitempty"`
}
