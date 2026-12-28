package model

import "time"

// Pull or merge request states, as PullRequestStatus.State reports them for
// every provider. A draft is still open; Draft says so.
const (
	PullRequestOpen   = "open"
	PullRequestMerged = "merged"
	PullRequestClosed = "closed"
)

// Review outcomes, as PullRequestStatus.Review reports them.
const (
	// ReviewApproved: the provider counts the request as approved.
	ReviewApproved = "approved"
	// ReviewChangesRequested: a reviewer asked for changes or rejected it.
	ReviewChangesRequested = "changes_requested"
	// ReviewRequired: reviewers are assigned, or an approval is required,
	// and no decision has been made yet. The request waits on a reviewer.
	ReviewRequired = "review_required"
	// ReviewNone: no reviewer is assigned and none is required.
	ReviewNone = "none"
)

// CI outcomes, as PullRequestStatus.CI reports them.
const (
	CISuccess = "success"
	CIFailure = "failure"
	CIPending = "pending"
	// CINone: the request has no checks, pipeline or build policy.
	CINone = "none"
)

// Reviewer states, as PullRequestReviewer.State reports them.
const (
	ReviewerApproved         = "approved"
	ReviewerChangesRequested = "changes_requested"
	ReviewerCommented        = "commented"
	ReviewerPending          = "pending"
	ReviewerDeclined         = "declined"
)

// PullRequestReport is GET /api/pull-requests: every pull or merge request a
// project's tasks opened, newest first, with the live status last read from
// its provider when there is one.
type PullRequestReport struct {
	ProjectID    string             `json:"project_id"`
	PullRequests []PullRequestEntry `json:"pull_requests"`
}

// PullRequestEntry is one request Delta Agent recorded on a run, with the tasks
// whose runs recorded it.
type PullRequestEntry struct {
	URL string `json:"url"`
	// Provider is github, gitlab or azure-devops, read from the URL; empty
	// when the URL names none, and then no status can be read.
	Provider string `json:"provider,omitempty"`
	Number   int    `json:"number,omitempty"`
	// Repo is the checkout the task ran in, on the remote runner RunnerID
	// names when set.
	Repo     string `json:"repo"`
	RunnerID string `json:"runner_id,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Base     string `json:"base_branch,omitempty"`
	// RecordedAt is when the newest run that recorded the request started.
	RecordedAt time.Time    `json:"recorded_at"`
	Tasks      []BranchTask `json:"tasks"`
	// Status is the last status read from the provider, nil when none was
	// read yet. StatusStale marks one older than the refresh interval; the
	// status endpoint reads it again.
	Status      *PullRequestStatus `json:"status,omitempty"`
	StatusStale bool               `json:"status_stale,omitempty"`
}

// PullRequestStatusReport is GET /api/pull-requests/statuses: the status of
// each request asked for that a task of the project recorded.
type PullRequestStatusReport struct {
	ProjectID string              `json:"project_id"`
	Statuses  []PullRequestStatus `json:"statuses"`
}

// PullRequestStatus is the live state of one request, read through gh, glab
// or az and normalised across providers. When the provider could not be
// asked, Error says why and only URL, Provider, Number and CheckedAt are set.
type PullRequestStatus struct {
	URL      string `json:"url"`
	Provider string `json:"provider"`
	Number   int    `json:"number,omitempty"`
	Title    string `json:"title,omitempty"`
	// State is open, merged or closed.
	State  string `json:"state,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
	Author string `json:"author,omitempty"`
	// SourceBranch and TargetBranch are the request's branches as the
	// provider names them, without refs/heads/.
	SourceBranch string `json:"source_branch,omitempty"`
	TargetBranch string `json:"target_branch,omitempty"`
	// SourceRepo is the full path of the repository SourceBranch is in, and
	// HeadCommit the last commit of the request: once it is merged, the one it
	// had at the merge. Azure DevOps reports neither, nor MergedAt.
	SourceRepo string     `json:"source_repo,omitempty"`
	HeadCommit string     `json:"head_commit,omitempty"`
	MergedAt   *time.Time `json:"merged_at,omitempty"`
	// Review is approved, changes_requested, review_required or none.
	Review    string                `json:"review,omitempty"`
	Reviewers []PullRequestReviewer `json:"reviewers,omitempty"`
	// Comments counts what people wrote on the request: comments and review
	// threads, never system notes.
	Comments int `json:"comments"`
	// Unresolved counts review threads still open, nil when the provider
	// does not report it.
	Unresolved *int `json:"unresolved,omitempty"`
	// CI is success, failure, pending or none; CIURL links to the pipeline
	// when the provider names one.
	CI    string `json:"ci,omitempty"`
	CIURL string `json:"ci_url,omitempty"`
	// Conflicts reports that the request cannot merge cleanly into its target.
	Conflicts bool `json:"conflicts,omitempty"`
	// Blocked reports that GitLab refuses to merge an open request until
	// somebody does something about it: a conflict, or a rule of the project
	// that is not met. A pipeline that still runs is none. Other providers say
	// Conflicts only.
	Blocked   bool       `json:"blocked,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	CheckedAt time.Time  `json:"checked_at"`
	Error     string     `json:"error,omitempty"`
	// ErrorCode names a fix the UI can show: gh_missing, gh_unauthenticated,
	// glab_missing, glab_unauthenticated, az_missing, az_unauthenticated,
	// sign_in_no_answer, unsupported or failed.
	ErrorCode string `json:"error_code,omitempty"`
	// Runner names the remote runner whose gh, glab or az read the status
	// (or failed to); empty when this server's CLI read it.
	Runner string `json:"runner,omitempty"`
}

// PullRequestReviewer is one reviewer and where their review stands.
type PullRequestReviewer struct {
	Name string `json:"name"`
	// State is approved, changes_requested, commented, pending or declined.
	State    string `json:"state"`
	Required bool   `json:"required,omitempty"`
}
