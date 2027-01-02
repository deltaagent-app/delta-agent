package runnerapi

import (
	"errors"
	"time"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/projectfs"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Phase 2 of remote runners: what a human does with a runner
// task's work once its turn has settled. Branch status, merge, pull and
// merge requests (git and gh, glab or az run on the runner), the project's
// checks (run in the runner's checkout) and the files pane (read there).
// A runner that serves them says so with tunnel.FeatureReview.

// Paths of the review operations.
const (
	PathGitMainCheckout  = "/v1/git/main-checkout"
	PathGitDefaultBranch = "/v1/git/default-branch"
	PathGitCheckouts     = "/v1/git/checkouts"
	PathGitBranchStatus  = "/v1/git/branch-status"
	PathGitMerge         = "/v1/git/merge"
	PathGitStatus        = "/v1/git/status"
	PathRequestTarget    = "/v1/request/target"
	PathRequestOpen      = "/v1/request/open"
	PathRequestFind      = "/v1/request/find"
	PathFSList           = "/v1/fs/list"
	PathFSRead           = "/v1/fs/read"
	PathCheckRun         = "/v1/checks/run"
)

// Codes of the review operations' refusals. Each but CodeBusy stands for an
// error of worktree or projectfs (see sentinels), so the server's API words
// a runner's refusal as it words the same failure on its own machine.
const (
	// CodeBusy is a merge into a checkout a live task works in.
	CodeBusy = "busy"
	// CodeBranchGone is a branch that no longer exists in a repository that
	// was read (worktree.ErrBranchMissing with a listing).
	CodeBranchGone = "branch_gone"
)

// sentinels pairs each refusal code with the error it carries. The runner
// answers with the first one its error matches; on the server the refusal
// unwraps to it.
var sentinels = []struct {
	code string
	err  error
}{
	{"sign_in_no_answer", worktree.ErrSignInNoAnswer},
	{CodeNotRepository, worktree.ErrNotRepository},
	{CodeSnapshotMissing, worktree.ErrSnapshotMissing},
	{"inspection", worktree.ErrInspection},
	{"worktree_dirty", worktree.ErrDirty},
	{"merge_conflict", worktree.ErrConflict},
	{"same_branch", worktree.ErrSameBranch},
	{"branch_unmerged", worktree.ErrUnmerged},
	{"branch_checked_out", worktree.ErrCheckedOut},
	{"branch_missing", worktree.ErrBranchMissing},
	{"no_commit", worktree.ErrNoCommit},
	{"worktree_exists", worktree.ErrExists},
	{"no_remote", worktree.ErrNoRemote},
	{"provider_unknown", worktree.ErrProviderUnknown},
	{"gh_missing", worktree.ErrGHMissing},
	{"gh_unauthenticated", worktree.ErrGHAuth},
	{"glab_missing", worktree.ErrGLabMissing},
	{"glab_unauthenticated", worktree.ErrGLabAuth},
	{"az_missing", worktree.ErrAzMissing},
	{"az_unauthenticated", worktree.ErrAzAuth},
	{"push_failed", worktree.ErrPushFailed},
	{"pr_failed", worktree.ErrPRFailed},
	{"no_request_lookup", worktree.ErrNoRequestLookup},
	{"remote_unread", worktree.ErrRemoteUnread},
	{"wrong_branch", worktree.ErrWrongBranch},
	{"branch_diverged", worktree.ErrDiverged},
	{"branch_moved", worktree.ErrMoved},
	{"base_ahead", worktree.ErrBaseAhead},
	{"bundle_unusable", worktree.ErrBundle},
	{"repository_changed", worktree.ErrRepositoryChanged},
	{"kept_moved", gitguard.ErrKeptMoved},
	{"kept_refused", gitguard.ErrKeptRefused},
	{"no_upstream", worktree.ErrNoUpstream},
	{"pull_failed", worktree.ErrPullFailed},
	{"request_url", worktree.ErrRequestURL},
	{"request_status", worktree.ErrRequestStatus},
	{"request_access_denied", worktree.ErrRequestAccess},
	{"request_rate_limited", worktree.ErrRequestRate},
	{"request_host_unavailable", worktree.ErrRequestHost},
	{"path_invalid", projectfs.ErrInvalidPath},
	{"path_outside", projectfs.ErrOutside},
	{"path_missing", projectfs.ErrNotFound},
	{"not_dir", projectfs.ErrNotDir},
	{"not_file", projectfs.ErrNotFile},
	{"unreadable", projectfs.ErrUnreadable},
}

// CodeFor is the refusal code of err: the code of the first worktree or
// projectfs error it matches, else "".
func CodeFor(err error) string {
	for _, s := range sentinels {
		if errors.Is(err, s.err) {
			return s.code
		}
	}
	return ""
}

// sentinelFor is the error a refusal code carries, or nil.
func sentinelFor(code string) error {
	if code == CodeBranchGone {
		return worktree.ErrBranchMissing
	}
	for _, s := range sentinels {
		if s.code == code {
			return s.err
		}
	}
	return nil
}

// PathResponse names one path on the runner.
type PathResponse struct {
	Path string `json:"path"`
}

// Checkout is worktree.Checkout on the wire.
type Checkout struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty"`
	Head     string `json:"head,omitempty"`
	Main     bool   `json:"main,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Bare     bool   `json:"bare,omitempty"`
	Locked   bool   `json:"locked,omitempty"`
	Missing  bool   `json:"missing,omitempty"`
}

// CheckoutsResponse lists a repository's checkouts, the main one first.
type CheckoutsResponse struct {
	Checkouts []Checkout `json:"checkouts"`
}

// CheckoutsFrom converts worktree checkouts for the wire.
func CheckoutsFrom(in []worktree.Checkout) []Checkout {
	out := make([]Checkout, 0, len(in))
	for _, c := range in {
		out = append(out, Checkout(c))
	}
	return out
}

// Worktree converts the response's checkouts back.
func (r CheckoutsResponse) Worktree() []worktree.Checkout {
	out := make([]worktree.Checkout, 0, len(r.Checkouts))
	for _, c := range r.Checkouts {
		out = append(out, worktree.Checkout(c))
	}
	return out
}

// BranchStatusRequest compares one branch of Repo's repository with Base
// (the default branch when empty), as worktree.BranchStatus with the
// runner's worktree folder as Delta Agent's own.
type BranchStatusRequest struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Base   string `json:"base,omitempty"`
}

// BranchStatusResponse is the repository's listing for the branch, and the
// branch.
type BranchStatusResponse struct {
	Repo   model.RepoBranches `json:"repo"`
	Branch model.GitBranch    `json:"branch"`
}

// LiveDir is a checkout a live task works in: a merge into a checkout that
// holds one is refused (CodeBusy).
type LiveDir struct {
	Task string `json:"task"`
	Dir  string `json:"dir"`
}

// MergeRequest merges Branch into Base in Repo's repository
// (worktree.MergeInto). Busy are the checkouts on the runner that live tasks
// other than the merging one work in.
type MergeRequest struct {
	Repo   string    `json:"repo"`
	Branch string    `json:"branch"`
	Base   string    `json:"base"`
	Busy   []LiveDir `json:"busy,omitempty"`
}

// MergeResponse is worktree.MergeOutcome on the wire.
type MergeResponse struct {
	Commit        string `json:"commit,omitempty"`
	Method        string `json:"method,omitempty"`
	Checkout      string `json:"checkout,omitempty"`
	AlreadyMerged bool   `json:"already_merged,omitempty"`
}

// RequestTargetRequest asks what opening a request for Branch would use
// (worktree.Manager.PullRequestTarget).
type RequestTargetRequest struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Base   string `json:"base,omitempty"`
}

// RequestOpenRequest pushes Branch and opens its request
// (worktree.Manager.OpenPullRequest) with the runner's git and gh, glab or
// az, signed in there.
type RequestOpenRequest struct {
	Expected *worktree.RequestDestination `json:"expected,omitempty"`
	Repo     string                       `json:"repo"`
	Worktree string                       `json:"worktree,omitempty"`
	Branch   string                       `json:"branch"`
	Base     string                       `json:"base,omitempty"`
	Title    string                       `json:"title"`
	Body     string                       `json:"body"`
	Provider string                       `json:"provider,omitempty"`
	// Draft, Commit and Single are worktree.PullRequestInput's
	// (FeatureBranchPush).
	Draft  bool   `json:"draft,omitempty"`
	Commit string `json:"commit,omitempty"`
	Single bool   `json:"single,omitempty"`
}

// RequestFindRequest looks up a request opened for Branch since Since
// (worktree.FindRequest).
type RequestFindRequest struct {
	Repo   string    `json:"repo"`
	Branch string    `json:"branch"`
	Since  time.Time `json:"since"`
}

// RequestFindResponse is the request found, or none.
type RequestFindResponse struct {
	Found *worktree.FoundRequest `json:"found,omitempty"`
}

// FSRequest names a file or folder below Root, the project's checkout on
// the runner; "" is Root itself (projectfs).
type FSRequest struct {
	Root string `json:"root"`
	Path string `json:"path"`
}

// FeatureCheckIsolation is announced by a runner that runs a check where
// the server's isolation puts it: the process the server prepared
// (CheckRunRequest.Argv: the agent user's sudo line, a systemd scope around
// it or around sh -c), stopped as it says (AgentUser, ScopeUnit), or a
// one-shot container like the task's (Container). A runner without it runs
// a check only with sh -c as its own user, so the server refuses an
// isolated check there.
const FeatureCheckIsolation = "checks-isolated-1"

// CodeCheckStart refuses a check that could not be started where it must
// run on the runner (its container could not be prepared): the message
// says why. The check never runs elsewhere instead.
const CodeCheckStart = "check_start"

// CheckRunRequest runs one check in Dir on the runner. The call lasts as
// long as the check; ending it (a cancel, the tunnel dropping) stops the
// check: SIGTERM, then SIGKILL to its process group, its scope's
// cgroup.kill or, as the agent user, kill run through sudo, and its
// container is removed. A timeout stops it the same way.
//
// By default Command runs with sh -c in Dir as the runner's user, with the
// runner's environment without Delta Agent credentials (checkrun.Run). A
// runner with FeatureCheckIsolation also takes the forms below; at most one
// of Argv and Container is set.
type CheckRunRequest struct {
	Dir       string `json:"dir"`
	Command   string `json:"command"`
	TimeoutMS int64  `json:"timeout_ms"`
	MaxOutput int    `json:"max_output"`
	// Argv, when set, is the process the server prepared to run the check
	// instead of sh -c Command: the agent user's sudo line, or systemd-run
	// starting either form in a scope. Cwd is its working directory
	// (empty: Dir).
	Argv []string `json:"argv,omitempty"`
	Cwd  string   `json:"cwd,omitempty"`
	// EnvKeep, when set, are the only variables of the runner's environment
	// Argv gets; otherwise it gets the runner's environment without
	// Delta Agent credentials.
	EnvKeep []string `json:"env_keep,omitempty"`
	// Session starts Argv in a session of its own, without a controlling
	// terminal (checkrun.SetSession), instead of a process group.
	Session bool `json:"session,omitempty"`
	// ScopeUnit names the transient scope Argv starts the check in. Its
	// first process reports the scope's cgroup on fd 3; a SIGKILL, and the
	// kill after a normal exit, go to that cgroup's cgroup.kill.
	ScopeUnit string `json:"scope_unit,omitempty"`
	// ScopeRemove says the scope is a cgroup of Delta Agent's own, made by
	// Argv's first process where no systemd user manager runs: once the
	// check has ended and its processes are killed, the cgroup is removed
	// (checkrun.Process.ScopeRemove). An older runner leaves it for the
	// server's sweep.
	ScopeRemove bool `json:"scope_remove,omitempty"`
	// AgentUser stops Argv, which runs as that account, through sudo
	// (checkrun.AgentStop) instead of signalling its process group.
	AgentUser *CheckAgentUser `json:"agent_user,omitempty"`
	// Container runs Command in a one-shot container like the task's.
	Container *CheckContainer `json:"container,omitempty"`
}

// CheckAgentUser is the account a check runs as and how to reach it: kill
// runs as User through Sudo -n -u, with only the variables of EnvKeep from
// the runner's environment.
type CheckAgentUser struct {
	User    string   `json:"user"`
	Sudo    string   `json:"sudo"`
	EnvKeep []string `json:"env_keep,omitempty"`
}

// CheckRunResponse is how the check ended (checkrun.Result). Commit and Tree
// are what it ran on (worktree.WatchTree), empty from a runner of an older
// build and where the folder could not be read.
type CheckRunResponse struct {
	Status     string `json:"status"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	Output     string `json:"output"`
	Truncated  bool   `json:"truncated,omitempty"`
	Reason     string `json:"reason,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Commit     string `json:"commit,omitempty"`
	Tree       string `json:"tree,omitempty"`
}
