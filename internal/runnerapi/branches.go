package runnerapi

import (
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The branch operations: what the Branches page, the project
// checkout's switch, fetch and pull, and the Pull requests page's status
// reads need of a runner whose repositories they act on. Each runs the
// worktree function the server runs for a repository on its own machine;
// the server keeps the decisions (which rows, who may clean up, whether a
// live task works in the checkout) and the records. A runner that serves
// them says so with FeatureBranches.

// FeatureBranches is announced by a runner that serves the branch
// operations below. A runner without it is refused with runner_unsupported
// that says to update it.
const FeatureBranches = "branches-1"

// FeatureRequestStatuses is announced by a runner that reads several
// requests in one call (PathRequestStatuses). A runner without it is asked
// for one at a time.
const FeatureRequestStatuses = "request-statuses-1"

// FeatureProjectGitRead supports project request discovery and metadata-only
// task diffs that do not write objects to the repository.
const FeatureProjectGitRead = "project-git-read-1"

// FeatureCheckoutMove is announced by a runner that says where a main checkout
// stands and moves it from exactly there to exactly one commit
// (PathGitCheckoutPoint, PathGitCheckoutMove). A runner without it is refused
// with runner_unsupported.
const FeatureCheckoutMove = "checkout-move-1"

const (
	// PathGitCheckoutPoint reads where a checkout stands
	// (worktree.ReadCheckoutPoint).
	PathGitCheckoutPoint = "/v1/git/checkout-point"
	// PathGitCheckoutMove moves it (worktree.MoveCheckout); the body is a
	// worktree.CheckoutMove.
	PathGitCheckoutMove = "/v1/git/checkout-move"
)

// CheckoutPointRequest asks where the work tree of Dir stands, and for the
// commit of the branch Other when that is set.
type CheckoutPointRequest struct {
	Dir   string `json:"dir"`
	Other string `json:"other,omitempty"`
}

const (
	PathProjectRequests   = "/v1/request/project"
	PathGitUpstreamStatus = "/v1/git/upstream-status"
)

type ProjectRequestsRequest struct {
	Dir         string                      `json:"dir"`
	Destination worktree.RequestDestination `json:"destination"`
	Provider    worktree.Provider           `json:"provider"`
}

type ProjectRequestsResponse struct {
	URLs []string `json:"urls"`
}

// Paths of the branch operations.
const (
	// PathGitBranches lists a repository's branches and worktrees
	// (worktree.ListBranches, the runner's worktree folder as Delta Agent's).
	PathGitBranches = "/v1/git/branches"
	// PathGitUnmerged counts a branch's commits its base lacks
	// (worktree.UnmergedCommits).
	PathGitUnmerged = "/v1/git/unmerged"
	// PathGitDeleteBranch deletes a branch (worktree.DeleteBranch).
	PathGitDeleteBranch = "/v1/git/delete-branch"
	// PathGitRemoveCheckout removes one of a repository's worktrees, never
	// its main checkout (worktree.Manager.RemoveWithResult).
	PathGitRemoveCheckout = "/v1/git/remove-checkout"
	// PathGitCheckoutState reads the work tree that holds a folder
	// (worktree.CheckoutState).
	PathGitCheckoutState = "/v1/git/checkout-state"
	// PathGitToplevel names the work tree that holds a folder
	// (worktree.Toplevel).
	PathGitToplevel = "/v1/git/toplevel"
	// PathGitSwitch checks out another local branch (worktree.SwitchBranch).
	PathGitSwitch = "/v1/git/switch"
	// PathGitUpstream reads what the checked-out branch tracks
	// (worktree.BranchUpstream, or worktree.FetchTarget with Fetch).
	PathGitUpstream = "/v1/git/upstream"
	// PathGitFetch fetches an upstream's remote (worktree.FetchUpstream).
	PathGitFetch = "/v1/git/fetch"
	// PathGitFastForward fast-forwards the checked-out branch to its
	// upstream (worktree.FastForward).
	PathGitFastForward = "/v1/git/fast-forward"
	// PathRequestStatus reads a request's live status with the runner's gh,
	// glab or az (worktree.RequestStatus).
	PathRequestStatus = "/v1/request/status"
	// PathRequestStatuses reads several, sharing provider calls
	// (worktree.RequestStatuses); see FeatureRequestStatuses.
	PathRequestStatuses = "/v1/request/statuses"
)

// BranchesRequest lists Repo's branches compared with Base (the
// repository's default branch when empty). A Base the repository lacks is
// refused as worktree.ErrBranchMissing.
type BranchesRequest struct {
	Repo string `json:"repo"`
	Base string `json:"base,omitempty"`
}

// BranchRequest names one branch of Repo's repository and its base. Force
// deletes a branch whose commits the base lacks (PathGitDeleteBranch).
type BranchRequest struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Base   string `json:"base"`
	Force  bool   `json:"force,omitempty"`
}

// UnmergedResponse counts the branch's commits the base lacks.
type UnmergedResponse struct {
	Ahead int `json:"ahead"`
}

// DeletedBranchResponse is the commit a deleted branch pointed at.
type DeletedBranchResponse struct {
	Head string `json:"head"`
}

// RemoveCheckoutRequest removes Path, one of Repo's worktrees other than its
// main checkout. Force removes one with uncommitted changes, or a locked
// one. The answer is RemovedResponse.
type RemoveCheckoutRequest struct {
	Repo  string `json:"repo"`
	Path  string `json:"path"`
	Force bool   `json:"force,omitempty"`
}

// SwitchRequest checks out Branch in the work tree that holds Dir.
type SwitchRequest struct {
	Dir    string `json:"dir"`
	Branch string `json:"branch"`
}

// UpstreamRequest asks what the branch checked out in the work tree that
// holds Dir tracks. With Fetch set it is what a fetch updates
// (worktree.FetchTarget): a branch without an upstream answers with the
// remote it would come from and Name empty.
type UpstreamRequest struct {
	Dir   string `json:"dir"`
	Fetch bool   `json:"fetch,omitempty"`
}

// Upstream is worktree.Upstream on the wire: the answer to
// PathGitUpstream, and what PathGitFetch and PathGitFastForward act on.
type Upstream struct {
	Top      string `json:"top"`
	Branch   string `json:"branch"`
	Remote   string `json:"remote,omitempty"`
	Name     string `json:"name,omitempty"`
	Inferred bool   `json:"inferred,omitempty"`
}

// UpstreamFrom converts a worktree upstream for the wire.
func UpstreamFrom(u *worktree.Upstream) Upstream { return Upstream(*u) }

// Worktree converts the wire upstream back.
func (u Upstream) Worktree() *worktree.Upstream {
	w := worktree.Upstream(u)
	return &w
}

// FastForwardResponse is what a fast-forward moved: the commits before and
// after, and how many it brought in.
type FastForwardResponse struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Commits int    `json:"commits"`
}

// RequestStatusRequest reads the request at URL; Dir is where the CLI runs
// (a checkout of the repository, or the runner's own folder when it is gone).
// The answer is model.PullRequestStatus; a CLI that is missing or signed out
// is refused with its code (gh_missing, gh_unauthenticated, …).
//
// With Holds set the answer is RequestHoldsResponse instead: whether the
// request holds that commit. A runner of an older build answers with the
// status, which leaves RequestHoldsResponse.Holds nil.
type RequestStatusRequest struct {
	URL   string `json:"url"`
	Dir   string `json:"dir,omitempty"`
	Holds string `json:"holds,omitempty"`
}

// RequestHoldsResponse says whether a request holds the commit asked about.
type RequestHoldsResponse struct {
	Holds *bool `json:"holds"`
}

// RequestStatusesRequest reads the requests at URLs, as RequestStatusRequest
// does one.
type RequestStatusesRequest struct {
	URLs []string `json:"urls"`
	Dir  string   `json:"dir,omitempty"`
}

// RequestStatusesResponse holds one result per URL asked, in order.
type RequestStatusesResponse struct {
	Results []RequestStatusResult `json:"results"`
}

// RequestStatusResult is one request's status, or the refusal
// PathRequestStatus would have answered.
type RequestStatusResult struct {
	Status *model.PullRequestStatus `json:"status,omitempty"`
	Error  *Error                   `json:"error,omitempty"`
}
