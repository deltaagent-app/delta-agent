package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Errors for reading a request's status. A missing or signed-out CLI is
// reported with the same errors as opening a request (ErrGHMissing,
// ErrAzAuth, …).
var (
	// ErrRequestURL means the address is not a GitHub pull request, GitLab
	// merge request or Azure DevOps pull request URL this package can read.
	ErrRequestURL = errors.New("worktree: not a pull or merge request address")
	// ErrRequestStatus means the provider's CLI ran but could not report the
	// request: it does not exist, the identity cannot see it, or the reply
	// was not understood.
	ErrRequestStatus = errors.New("worktree: reading the request failed")
)

// RequestRef is a pull or merge request named by its web address.
type RequestRef struct {
	URL      string
	Provider Provider
	Number   int
	// Host is the web address's host, without a port.
	Host string
	// Owner and Repo name a GitHub repository.
	Owner string
	Repo  string
	// Path is a GitLab project's full path (group/subgroup/project).
	Path  string
	azure azureRepo
}

// ParseRequestURL reads a request's provider, repository and number from its
// web address:
//
//	https://{host}/{owner}/{repo}/pull/{n}                    GitHub
//	https://{host}/{group}/{project}/-/merge_requests/{n}     GitLab
//	https://dev.azure.com/{org}/{project}/_git/{repo}/pullrequest/{n}
//	                                                          Azure DevOps
//
// The path decides the provider, so a self-hosted forge on its own domain is
// read too. Anything else is ErrRequestURL.
func ParseRequestURL(raw string) (RequestRef, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return RequestRef{}, fmt.Errorf("%w: %s", ErrRequestURL, RedactURL(raw))
	}
	var segs []string
	for _, s := range strings.Split(u.EscapedPath(), "/") {
		if s == "" {
			continue
		}
		name, err := url.PathUnescape(s)
		if err != nil {
			return RequestRef{}, fmt.Errorf("%w: %s", ErrRequestURL, RedactURL(raw))
		}
		segs = append(segs, name)
	}
	ref := RequestRef{URL: raw, Host: strings.ToLower(u.Hostname())}
	for i := 1; i+2 < len(segs); i++ {
		if segs[i] == "-" && segs[i+1] == "merge_requests" {
			if n := requestNumber(segs[i+2]); n > 0 {
				ref.Provider, ref.Number, ref.Path = ProviderGitLab, n, strings.Join(segs[:i], "/")
				return ref, nil
			}
		}
	}
	if at := strings.Index(u.EscapedPath(), "/pullrequest/"); at > 0 {
		rest := strings.Split(strings.TrimPrefix(u.EscapedPath()[at:], "/pullrequest/"), "/")[0]
		repo, ok := parseAzureRemote(u.Scheme + "://" + u.Host + u.EscapedPath()[:at])
		if n := requestNumber(rest); ok && n > 0 {
			if problem := repo.nameProblem(); problem != "" {
				return RequestRef{}, fmt.Errorf("%w: %s: %s", ErrRequestURL, RedactURL(raw), problem)
			}
			ref.Provider, ref.Number, ref.azure = ProviderAzureDevOps, n, repo
			return ref, nil
		}
	}
	if len(segs) == 4 && (segs[2] == "pulls" || (segs[2] == "pull-requests" && ref.Host == "bitbucket.org")) {
		if n := requestNumber(segs[3]); n > 0 {
			ref.Provider, ref.Number, ref.Path = ProviderGitea, n, strings.Join(segs[:2], "/")
			if segs[2] == "pull-requests" {
				ref.Provider = ProviderBitbucket
			}
			return ref, nil
		}
	}
	if len(segs) >= 4 && segs[2] == "pull" {
		if n := requestNumber(segs[3]); n > 0 {
			ref.Provider, ref.Number, ref.Owner, ref.Repo = ProviderGitHub, n, segs[0], segs[1]
			return ref, nil
		}
	}
	return RequestRef{}, fmt.Errorf("%w: %s", ErrRequestURL, RedactURL(raw))
}

func requestNumber(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// RequestStatus reads one request's status: RequestStatuses for a single URL.
func RequestStatus(ctx context.Context, rawURL, dir string) (*model.PullRequestStatus, error) {
	res := RequestStatuses(ctx, []string{rawURL}, dir)[0]
	return res.Status, res.Err
}

// RequestStatusCode is the code the UI shows a fix for, for an error from
// RequestStatus.
func RequestStatusCode(err error) string {
	for _, c := range []struct {
		err  error
		code string
	}{
		{ErrSignInNoAnswer, "sign_in_no_answer"},
		{ErrGHMissing, "gh_missing"}, {ErrGHAuth, "gh_unauthenticated"},
		{ErrGLabMissing, "glab_missing"}, {ErrGLabAuth, "glab_unauthenticated"},
		{ErrAzMissing, "az_missing"}, {ErrAzAuth, "az_unauthenticated"},
		{ErrRequestURL, "unsupported"},
	} {
		if errors.Is(err, c.err) {
			return c.code
		}
	}
	return "failed"
}

// statusFailure names why a status call failed: the CLI is missing an
// extension, is signed out, or the call itself failed.
func statusFailure(p Provider, call, stderr string, err error) error {
	if errors.Is(err, errTimedOut) {
		return cliFailed(ErrRequestStatus, call, "", err)
	}
	missing, unauth := providerErrors(p)
	msg := strings.ToLower(stderr + " " + err.Error())
	line := firstLine(stderr, err)
	if p == ProviderAzureDevOps {
		line = azureError(stderr, err)
		if strings.Contains(msg, "misspelled or not recognized") || strings.Contains(msg, "is not in the 'az' command group") {
			return fmt.Errorf("%w: run az extension add --name %s (%s)", missing, AzureExtension, line)
		}
	}
	var exit *exec.ExitError
	signedOut := p == ProviderGitHub && errors.As(err, &exit) && exit.ExitCode() == 4
	for _, s := range []string{"auth login", "az login", "devops login", "401", "unauthorized",
		"not logged in", "no token", "tf400813", "authentication failed"} {
		if strings.Contains(msg, s) {
			signedOut = true
		}
	}
	if signedOut {
		fix := "run " + p.CLI() + " auth login"
		if p == ProviderAzureDevOps {
			fix = "run az login, or az devops login with a personal access token"
		}
		return fmt.Errorf("%w: %s (%s)", unauth, fix, line)
	}
	return fmt.Errorf("%w: %s: %s", ErrRequestStatus, call, line)
}

// statusJSON runs one CLI call and decodes its JSON reply into v.
func statusJSON(ctx context.Context, p Provider, cli, dir, call string, v any, args ...string) error {
	stdout, stderr, err := runCLISplit(ctx, p, cli, dir, args...)
	if err != nil {
		if ctx.Err() != nil && !errors.Is(err, errTimedOut) {
			return fmt.Errorf("%w: %s: %v", ErrRequestStatus, call, ctx.Err())
		}
		return statusFailure(p, call, stderr, err)
	}
	// An array or an object, whichever starts first: Windows az under WSL
	// can print a warning line ahead of the JSON.
	open, close := byte('{'), byte('}')
	if i := strings.IndexAny(stdout, "[{"); i >= 0 && stdout[i] == '[' {
		open, close = '[', ']'
	}
	if err := json.Unmarshal([]byte(jsonPart(stdout, open, close)), v); err != nil {
		return fmt.Errorf("%w: %s printed no readable JSON (%v)", ErrRequestStatus, call, err)
	}
	return nil
}

// looseTime decodes an RFC 3339 timestamp and leaves anything else (null, an
// empty string, a zone-less placeholder) as the zero time instead of failing
// the whole reply.
type looseTime struct{ time.Time }

func (t *looseTime) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) != nil || s == "" {
		return nil
	}
	if v, err := time.Parse(time.RFC3339Nano, s); err == nil && v.Year() > 1 {
		t.Time = v
	}
	return nil
}

// ptr is t, or nil when t is zero.
func (t looseTime) ptr() *time.Time {
	if t.IsZero() {
		return nil
	}
	v := t.UTC()
	return &v
}

// latest is the latest of the times.
func latest(times ...looseTime) looseTime {
	var out looseTime
	for _, t := range times {
		if t.After(out.Time) {
			out = t
		}
	}
	return out
}

func intPtr(n int) *int { return &n }

// --- GitHub ------------------------------------------------------------------

// githubStatusFields is everything the list shows of one pull request.
const githubStatusFields = `fragment Status on PullRequest {
  title state isDraft updatedAt mergedAt mergeable headRefName headRefOid baseRefName reviewDecision
  headRepository { nameWithOwner }
  author { login }
  reviewRequests(first: 50) { nodes { requestedReviewer { ... on User { login } ... on Team { name } } } }
  latestReviews(first: 50) { nodes { state author { login } } }
  comments { totalCount }
  reviewThreads(first: 100) { nodes { isResolved comments { totalCount } } }
  commits(last: 1) { nodes { commit { statusCheckRollup { state } } } }
}`

type ghLogin struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

type ghPullRequest struct {
	Title          string    `json:"title"`
	State          string    `json:"state"`
	IsDraft        bool      `json:"isDraft"`
	UpdatedAt      looseTime `json:"updatedAt"`
	Mergeable      string    `json:"mergeable"`
	HeadRefName    string    `json:"headRefName"`
	HeadRefOid     string    `json:"headRefOid"`
	MergedAt       looseTime `json:"mergedAt"`
	HeadRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"`
	BaseRefName    string   `json:"baseRefName"`
	ReviewDecision string   `json:"reviewDecision"`
	Author         *ghLogin `json:"author"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer *ghLogin `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	LatestReviews struct {
		Nodes []struct {
			State  string   `json:"state"`
			Author *ghLogin `json:"author"`
		} `json:"nodes"`
	} `json:"latestReviews"`
	Comments struct {
		TotalCount int `json:"totalCount"`
	} `json:"comments"`
	ReviewThreads struct {
		Nodes []struct {
			IsResolved bool `json:"isResolved"`
			Comments   struct {
				TotalCount int `json:"totalCount"`
			} `json:"comments"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State string `json:"state"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

func githubSummary(pr *ghPullRequest) *model.PullRequestStatus {
	st := &model.PullRequestStatus{
		Title: pr.Title, Draft: pr.IsDraft, SourceBranch: pr.HeadRefName, TargetBranch: pr.BaseRefName,
		Conflicts: pr.Mergeable == "CONFLICTING", UpdatedAt: pr.UpdatedAt.ptr(),
		HeadCommit: pr.HeadRefOid, MergedAt: pr.MergedAt.ptr(),
	}
	if pr.HeadRepository != nil {
		st.SourceRepo = pr.HeadRepository.NameWithOwner
	}
	if pr.Author != nil {
		st.Author = pr.Author.Login
	}
	switch pr.State {
	case "MERGED":
		st.State = model.PullRequestMerged
	case "CLOSED":
		st.State = model.PullRequestClosed
	default:
		st.State = model.PullRequestOpen
	}

	pending := map[string]bool{}
	for _, n := range pr.ReviewRequests.Nodes {
		if r := n.RequestedReviewer; r != nil {
			name := r.Login
			if name == "" {
				name = r.Name
			}
			if name != "" && !pending[name] {
				pending[name] = true
				st.Reviewers = append(st.Reviewers, model.PullRequestReviewer{Name: name, State: model.ReviewerPending})
			}
		}
	}
	var approved, changes bool
	for _, n := range pr.LatestReviews.Nodes {
		state := ""
		switch n.State {
		case "APPROVED":
			state, approved = model.ReviewerApproved, true
		case "CHANGES_REQUESTED":
			state, changes = model.ReviewerChangesRequested, true
		case "COMMENTED", "DISMISSED":
			state = model.ReviewerCommented
		}
		// A re-requested reviewer is waiting to review again; the request
		// already lists them as pending.
		if state == "" || n.Author == nil || n.Author.Login == "" || pending[n.Author.Login] {
			continue
		}
		st.Reviewers = append(st.Reviewers, model.PullRequestReviewer{Name: n.Author.Login, State: state})
	}
	switch {
	case pr.ReviewDecision == "CHANGES_REQUESTED" || (pr.ReviewDecision == "" && changes):
		st.Review = model.ReviewChangesRequested
	case pr.ReviewDecision == "REVIEW_REQUIRED" || len(pending) > 0:
		st.Review = model.ReviewRequired
	case pr.ReviewDecision == "APPROVED" || approved:
		st.Review = model.ReviewApproved
	default:
		st.Review = model.ReviewNone
	}

	st.Comments = pr.Comments.TotalCount
	unresolved := 0
	for _, t := range pr.ReviewThreads.Nodes {
		st.Comments += t.Comments.TotalCount
		if !t.IsResolved {
			unresolved++
		}
	}
	st.Unresolved = intPtr(unresolved)

	st.CI = model.CINone
	if n := len(pr.Commits.Nodes); n > 0 {
		if roll := pr.Commits.Nodes[n-1].Commit.StatusCheckRollup; roll != nil {
			switch roll.State {
			case "SUCCESS":
				st.CI = model.CISuccess
			case "FAILURE", "ERROR":
				st.CI = model.CIFailure
			case "PENDING", "EXPECTED":
				st.CI = model.CIPending
			}
		}
	}
	return st
}

// --- GitLab ------------------------------------------------------------------

type glPipeline struct {
	Status string `json:"status"`
	WebURL string `json:"web_url"`
}

type glMergeRequest struct {
	Title          string `json:"title"`
	State          string `json:"state"`
	Draft          bool   `json:"draft"`
	WorkInProgress bool   `json:"work_in_progress"`
	Author         *struct {
		Username string `json:"username"`
	} `json:"author"`
	SourceBranch   string      `json:"source_branch"`
	TargetBranch   string      `json:"target_branch"`
	UserNotesCount int         `json:"user_notes_count"`
	HeadPipeline   *glPipeline `json:"head_pipeline"`
	Pipeline       *glPipeline `json:"pipeline"`
	Reviewers      []struct {
		Username string `json:"username"`
	} `json:"reviewers"`
	DetailedMergeStatus string    `json:"detailed_merge_status"`
	HasConflicts        bool      `json:"has_conflicts"`
	UpdatedAt           looseTime `json:"updated_at"`
	MergedAt            looseTime `json:"merged_at"`
	// SHA is the head of the last version of the merge request, which a push
	// after the merge no longer changes.
	SHA             string `json:"sha"`
	SourceProjectID int    `json:"source_project_id"`
	TargetProjectID int    `json:"target_project_id"`
	// sourceRepo is the path of the source project, where it is known.
	sourceRepo string
}

type glApprovals struct {
	ApprovalsLeft int `json:"approvals_left"`
	ApprovedBy    []struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
	} `json:"approved_by"`
}

func newGLApprovals(left int, approvers []string) *glApprovals {
	a := &glApprovals{ApprovalsLeft: left}
	a.ApprovedBy = make([]struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
	}, len(approvers))
	for i, name := range approvers {
		a.ApprovedBy[i].User.Username = name
	}
	return a
}

// glReviewer is one entry of the merge request's /reviewers list, which
// carries each reviewer's own state: unreviewed, review_started, reviewed,
// requested_changes, approved or unapproved. The merge request itself lists
// reviewers without one.
type glReviewer struct {
	User struct {
		Username string `json:"username"`
	} `json:"user"`
	State string `json:"state"`
}

type glDiscussion struct {
	Notes []struct {
		System     bool `json:"system"`
		Resolvable bool `json:"resolvable"`
		Resolved   bool `json:"resolved"`
	} `json:"notes"`
}

// gitlabDiscussionPages caps how many pages of 100 discussions are read.
const gitlabDiscussionPages = 10

// gitlabRESTStatus reads one merge request with four or more REST calls, for
// a server whose GraphQL API cannot answer gitlabStatuses.
func gitlabRESTStatus(ctx context.Context, glab, dir string, ref RequestRef) (*model.PullRequestStatus, error) {
	base := "projects/" + url.PathEscape(ref.Path) + "/merge_requests/" + strconv.Itoa(ref.Number)
	host := "--hostname=" + ref.Host
	var mr glMergeRequest
	if err := statusJSON(ctx, ProviderGitLab, glab, dir, "glab api merge request", &mr, "api", host, base); err != nil {
		return nil, err
	}
	var approvals glApprovals
	if err := statusJSON(ctx, ProviderGitLab, glab, dir, "glab api approvals", &approvals,
		"api", host, base+"/approvals"); err != nil {
		return nil, err
	}
	// detailed_merge_status is often "unchecked" (GitLab recomputes it in the
	// background), so a reviewer's requested changes are read from their own
	// state. A server too old for the list falls back to the merge request's
	// reviewers, without states.
	var reviewers []glReviewer
	if err := statusJSON(ctx, ProviderGitLab, glab, dir, "glab api reviewers", &reviewers,
		"api", host, base+"/reviewers"); err != nil {
		if !errors.Is(err, ErrRequestStatus) {
			return nil, err
		}
		reviewers = nil
	}
	// Discussions come 100 to a page; a short page is the last.
	var discussions []glDiscussion
	for page := 1; page <= gitlabDiscussionPages; page++ {
		var batch []glDiscussion
		if err := statusJSON(ctx, ProviderGitLab, glab, dir, "glab api discussions", &batch,
			"api", host, base+"/discussions?per_page=100&page="+strconv.Itoa(page)); err != nil {
			return nil, err
		}
		discussions = append(discussions, batch...)
		if len(batch) < 100 {
			break
		}
	}
	// REST names a fork by its number only.
	if mr.SourceProjectID != 0 && mr.SourceProjectID == mr.TargetProjectID {
		mr.sourceRepo = ref.Path
	}
	return gitlabSummary(&mr, &approvals, reviewers, gitlabUnresolved(discussions)), nil
}

// gitlabUnresolved counts the discussions with an open thread.
func gitlabUnresolved(discussions []glDiscussion) int {
	unresolved := 0
	for _, d := range discussions {
		for _, n := range d.Notes {
			if !n.System && n.Resolvable && !n.Resolved {
				unresolved++
				break
			}
		}
	}
	return unresolved
}

// gitlabBlocks are the values of detailed_merge_status that somebody has to do
// something about, as REST and GraphQL name them. Left out are the ones that
// pass by themselves (checking, unchecked, preparing, approvals_syncing,
// ci_still_running) and a draft, which is a state of its own.
var gitlabBlocks = map[string]bool{
	"blocked_status": true, "merge_request_blocked": true, "broken_status": true, "conflict": true, "need_rebase": true,
	"ci_must_pass": true, "discussions_not_resolved": true, "not_approved": true, "requested_changes": true,
	"external_status_checks": true, "status_checks_must_pass": true, "commits_status": true,
	"policies_denied": true, "security_policy_violations": true, "security_policies_violations": true,
	"jira_association": true, "jira_association_missing": true, "locked_paths": true, "locked_lfs_files": true,
	"title_not_matching": true, "title_regex": true, "merge_time": true,
}

func gitlabSummary(mr *glMergeRequest, approvals *glApprovals, reviewers []glReviewer, unresolved int) *model.PullRequestStatus {
	st := &model.PullRequestStatus{
		Title: mr.Title, Draft: mr.Draft || mr.WorkInProgress, SourceBranch: mr.SourceBranch,
		TargetBranch: mr.TargetBranch, Comments: mr.UserNotesCount, Conflicts: mr.HasConflicts,
		UpdatedAt: mr.UpdatedAt.ptr(), MergedAt: mr.MergedAt.ptr(), HeadCommit: mr.SHA, SourceRepo: mr.sourceRepo,
	}
	if mr.Author != nil {
		st.Author = mr.Author.Username
	}
	switch mr.State {
	case "merged":
		st.State = model.PullRequestMerged
	case "closed":
		st.State = model.PullRequestClosed
	default:
		st.State = model.PullRequestOpen
	}

	approvers := map[string]bool{}
	for _, a := range approvals.ApprovedBy {
		if a.User.Username != "" {
			approvers[a.User.Username] = true
		}
	}
	if reviewers == nil {
		for _, r := range mr.Reviewers {
			var g glReviewer
			g.User.Username = r.Username
			reviewers = append(reviewers, g)
		}
	}
	listed := map[string]bool{}
	changes, waiting := false, false
	for _, r := range reviewers {
		name := r.User.Username
		if name == "" || listed[name] {
			continue
		}
		listed[name] = true
		state := model.ReviewerPending
		switch {
		case r.State == "requested_changes":
			state, changes = model.ReviewerChangesRequested, true
		case approvers[name] || r.State == "approved":
			state = model.ReviewerApproved
		case r.State == "reviewed":
			state = model.ReviewerCommented
		default:
			waiting = true
		}
		st.Reviewers = append(st.Reviewers, model.PullRequestReviewer{Name: name, State: state})
	}
	for _, a := range approvals.ApprovedBy {
		if name := a.User.Username; name != "" && !listed[name] {
			listed[name] = true
			st.Reviewers = append(st.Reviewers, model.PullRequestReviewer{Name: name, State: model.ReviewerApproved})
		}
	}
	switch {
	case changes || mr.DetailedMergeStatus == "requested_changes":
		st.Review = model.ReviewChangesRequested
	case mr.DetailedMergeStatus == "not_approved" || approvals.ApprovalsLeft > 0:
		st.Review = model.ReviewRequired
	case len(approvers) > 0:
		st.Review = model.ReviewApproved
	case waiting:
		st.Review = model.ReviewRequired
	default:
		st.Review = model.ReviewNone
	}

	st.Unresolved = intPtr(unresolved)
	st.Blocked = st.State == model.PullRequestOpen && (mr.HasConflicts || gitlabBlocks[mr.DetailedMergeStatus])

	pipeline := mr.HeadPipeline
	if pipeline == nil {
		pipeline = mr.Pipeline
	}
	st.CI = model.CINone
	if pipeline != nil {
		st.CIURL = pipeline.WebURL
		switch pipeline.Status {
		case "success":
			st.CI = model.CISuccess
		case "failed", "canceled":
			st.CI = model.CIFailure
		case "skipped", "":
		default:
			st.CI = model.CIPending
		}
	}
	return st
}

// --- Azure DevOps ------------------------------------------------------------

// Azure DevOps policy types the status reads, by their fixed ids. Their
// display names are matched too, for a server that names them differently.
const (
	azPolicyBuild        = "0609b952-1397-4640-95ec-e00a01b2c241"
	azPolicyStatus       = "cbdc66da-9728-4af8-aada-9a5a32e4a226"
	azPolicyMinReviewers = "fa6e1d17-7a75-4f1f-a1ee-7feb27b1ec5a"
	azPolicyReviewers    = "fd2167ab-b0be-447a-8ec8-39368250530e"
)

type azPullRequest struct {
	Title     string `json:"title"`
	Status    string `json:"status"`
	IsDraft   bool   `json:"isDraft"`
	CreatedBy struct {
		DisplayName string `json:"displayName"`
	} `json:"createdBy"`
	SourceRefName string `json:"sourceRefName"`
	TargetRefName string `json:"targetRefName"`
	Reviewers     []struct {
		DisplayName string `json:"displayName"`
		Vote        int    `json:"vote"`
		IsRequired  bool   `json:"isRequired"`
		HasDeclined bool   `json:"hasDeclined"`
	} `json:"reviewers"`
	MergeStatus  string    `json:"mergeStatus"`
	CreationDate looseTime `json:"creationDate"`
	ClosedDate   looseTime `json:"closedDate"`
}

type azPolicyEvaluation struct {
	Status        string `json:"status"`
	Configuration struct {
		IsEnabled bool `json:"isEnabled"`
		Type      struct {
			ID          string `json:"id"`
			DisplayName string `json:"displayName"`
		} `json:"type"`
	} `json:"configuration"`
	Context *struct {
		BuildID int `json:"buildId"`
	} `json:"context"`
}

type azThreads struct {
	Value []struct {
		Status          string    `json:"status"`
		IsDeleted       bool      `json:"isDeleted"`
		LastUpdatedDate looseTime `json:"lastUpdatedDate"`
		Comments        []struct {
			CommentType string `json:"commentType"`
			IsDeleted   bool   `json:"isDeleted"`
		} `json:"comments"`
	} `json:"value"`
}

func azureStatus(ctx context.Context, az, dir string, ref RequestRef) (*model.PullRequestStatus, error) {
	r := ref.azure
	id := strconv.Itoa(ref.Number)
	org := "--organization=" + r.Org
	var (
		pr       azPullRequest
		policies []azPolicyEvaluation
		threads  azThreads
		errs     [3]error
		wg       sync.WaitGroup
	)
	// az starts slowly (seconds per call under WSL), so the three calls run
	// side by side.
	wg.Add(3)
	go func() {
		defer wg.Done()
		errs[0] = statusJSON(ctx, ProviderAzureDevOps, az, dir, "az repos pr show", &pr,
			"repos", "pr", "show", "--id="+id, org, "--detect=false", "--only-show-errors", "--output=json")
	}()
	go func() {
		defer wg.Done()
		errs[1] = statusJSON(ctx, ProviderAzureDevOps, az, dir, "az repos pr policy list", &policies,
			"repos", "pr", "policy", "list", "--id="+id, org, "--detect=false", "--only-show-errors", "--output=json")
	}()
	go func() {
		defer wg.Done()
		// The route values start with their names, so az never reads one as
		// an @file reference.
		errs[2] = statusJSON(ctx, ProviderAzureDevOps, az, dir, "az devops invoke pullRequestThreads", &threads,
			"devops", "invoke", "--area=git", "--resource=pullRequestThreads",
			"--route-parameters", "project="+r.Project, "repositoryId="+r.Repo, "pullRequestId="+id,
			org, "--api-version=7.1", "--only-show-errors", "--output=json")
	}()
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return azureSummary(&pr, policies, &threads, r), nil
}

func azureSummary(pr *azPullRequest, policies []azPolicyEvaluation, threads *azThreads, repo azureRepo) *model.PullRequestStatus {
	st := &model.PullRequestStatus{
		Title: pr.Title, Draft: pr.IsDraft, Author: pr.CreatedBy.DisplayName,
		SourceBranch: strings.TrimPrefix(pr.SourceRefName, "refs/heads/"),
		TargetBranch: strings.TrimPrefix(pr.TargetRefName, "refs/heads/"),
		Conflicts:    pr.MergeStatus == "conflicts",
	}
	switch pr.Status {
	case "completed":
		st.State = model.PullRequestMerged
	case "abandoned":
		st.State = model.PullRequestClosed
	default:
		st.State = model.PullRequestOpen
	}

	// Votes: 10 approved, 5 approved with suggestions, 0 no vote,
	// -5 waiting for the author, -10 rejected.
	var approved, changes, waiting, requiredWaiting bool
	for _, r := range pr.Reviewers {
		state := model.ReviewerPending
		switch {
		case r.HasDeclined:
			state = model.ReviewerDeclined
		case r.Vote > 0:
			state, approved = model.ReviewerApproved, true
		case r.Vote < 0:
			state, changes = model.ReviewerChangesRequested, true
		default:
			waiting = true
			requiredWaiting = requiredWaiting || r.IsRequired
		}
		st.Reviewers = append(st.Reviewers, model.PullRequestReviewer{
			Name: r.DisplayName, State: state, Required: r.IsRequired,
		})
	}

	var ciFailed, ciPending, ciPassed, reviewPolicyOpen bool
	buildID := 0
	for _, p := range policies {
		if !p.Configuration.IsEnabled || p.Status == "notApplicable" {
			continue
		}
		kind, name := p.Configuration.Type.ID, p.Configuration.Type.DisplayName
		switch {
		case kind == azPolicyBuild || kind == azPolicyStatus || name == "Build" || name == "Status":
			switch p.Status {
			case "approved":
				ciPassed = true
			case "rejected", "broken":
				ciFailed = true
			default:
				ciPending = true
			}
			if p.Context != nil && p.Context.BuildID > 0 && (buildID == 0 || p.Status != "approved") {
				buildID = p.Context.BuildID
			}
		case kind == azPolicyMinReviewers || kind == azPolicyReviewers ||
			name == "Minimum number of reviewers" || name == "Required reviewers":
			if p.Status != "approved" {
				reviewPolicyOpen = true
			}
		}
	}
	switch {
	case changes:
		st.Review = model.ReviewChangesRequested
	case requiredWaiting || reviewPolicyOpen:
		st.Review = model.ReviewRequired
	case approved:
		st.Review = model.ReviewApproved
	case waiting:
		st.Review = model.ReviewRequired
	default:
		st.Review = model.ReviewNone
	}
	switch {
	case ciFailed:
		st.CI = model.CIFailure
	case ciPending:
		st.CI = model.CIPending
	case ciPassed:
		st.CI = model.CISuccess
	default:
		st.CI = model.CINone
	}
	if buildID > 0 {
		st.CIURL = strings.TrimRight(repo.Org, "/") + "/" + url.PathEscape(repo.Project) +
			"/_build/results?buildId=" + strconv.Itoa(buildID)
	}

	// A thread whose comments are all system notes (a vote, a push, a
	// reviewer added) is not a comment.
	unresolved := 0
	updated := latest(pr.CreationDate, pr.ClosedDate)
	for _, t := range threads.Value {
		if t.IsDeleted {
			continue
		}
		written := 0
		for _, c := range t.Comments {
			if c.CommentType == "text" && !c.IsDeleted {
				written++
			}
		}
		updated = latest(updated, t.LastUpdatedDate)
		if written == 0 {
			continue
		}
		st.Comments += written
		if t.Status == "active" || t.Status == "pending" {
			unresolved++
		}
	}
	st.Unresolved = intPtr(unresolved)
	st.UpdatedAt = updated.ptr()
	return st
}
