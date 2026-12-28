package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ErrNoRequestLookup means a branch's requests cannot be looked up: the
// repository has no remote, its address names no known provider, or the
// provider's CLI is not installed. It is not worth asking again soon.
var ErrNoRequestLookup = errors.New("worktree: cannot look up requests for this branch")

// FoundRequest is a pull or merge request found for a branch on its provider,
// one that may have been opened outside Delta Agent.
type FoundRequest struct {
	URL      string
	Provider Provider
	Remote   string
	Branch   string
	// State is open, merged or closed.
	State     string
	CreatedAt time.Time
}

// foundCandidate is one request a CLI listed for the branch.
type foundCandidate struct {
	url     string
	state   string
	created time.Time
}

// FindRequest looks up the request opened from branch in the repository that
// holds dir, on the provider the branch's remote names, through gh pr list,
// glab mr list or az repos pr list. It is read-only: no push, no sign-in
// check, one CLI call. An open request wins; otherwise the newest merged or
// closed one created at or after since, so a request opened and merged by hand
// is still found while one left over from an older use of the branch name is
// not. (nil, nil) when there is none. ErrNoRequestLookup when the branch has
// no remote, provider or CLI to ask.
func FindRequest(ctx context.Context, dir, branch string, since time.Time) (*FoundRequest, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return nil, fmt.Errorf("%w: branch is required", ErrBranchMissing)
	}
	root, err := (&Manager{}).repoRoot(ctx, dir)
	if err != nil {
		return nil, err
	}
	remote, err := pushRemote(ctx, root, branch, "")
	if err != nil {
		if errors.Is(err, ErrNoRemote) {
			return nil, fmt.Errorf("%w: %v", ErrNoRequestLookup, err)
		}
		return nil, err
	}
	address := remoteAddress(ctx, root, remote)
	provider := DetectProvider(address)
	if provider == "" || provider.UsesAPI() {
		return nil, fmt.Errorf("%w: remote %s (%s) names no known provider", ErrNoRequestLookup, remote, RedactURL(address))
	}
	cli, err := exec.LookPath(provider.CLI())
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not installed", ErrNoRequestLookup, provider.CLI())
	}
	var found []foundCandidate
	switch provider {
	case ProviderGitLab:
		found, err = gitlabRequests(ctx, cli, root, branch)
	case ProviderAzureDevOps:
		azure, ok := parseAzureRemote(address)
		if !ok || azure.nameProblem() != "" {
			return nil, fmt.Errorf("%w: remote %s (%s) is not a usable Azure DevOps address",
				ErrNoRequestLookup, remote, RedactURL(address))
		}
		found, err = azureRequests(ctx, cli, root, azure, branch)
	default:
		found, err = githubRequests(ctx, cli, root, branch)
	}
	if err != nil {
		return nil, err
	}
	best := pickRequest(found, since)
	if best == nil {
		return nil, nil
	}
	return &FoundRequest{
		URL: best.url, Provider: provider, Remote: remote, Branch: branch,
		State: best.state, CreatedAt: best.created,
	}, nil
}

// pickRequest is the open request with the newest creation, else the newest
// merged or closed one created at or after since.
func pickRequest(found []foundCandidate, since time.Time) *foundCandidate {
	var open, done *foundCandidate
	for i := range found {
		c := &found[i]
		if !strings.HasPrefix(c.url, "http") {
			continue
		}
		if c.state == "open" {
			if open == nil || c.created.After(open.created) {
				open = c
			}
			continue
		}
		if !since.IsZero() && c.created.Before(since) {
			continue
		}
		if done == nil || c.created.After(done.created) {
			done = c
		}
	}
	if open != nil {
		return open
	}
	return done
}

// requestListLimit caps how many requests one lookup reads.
const requestListLimit = "10"

func githubRequests(ctx context.Context, gh, root, branch string) ([]foundCandidate, error) {
	stdout, stderr, err := runCLISplit(ctx, ProviderGitHub, gh, root, "pr", "list", "--head="+branch,
		"--state=all", "--limit="+requestListLimit, "--json=url,state,createdAt,headRefName")
	if err != nil {
		return nil, fmt.Errorf("%w: gh pr list: %s", ErrRequestStatus, firstLine(stderr, err))
	}
	var prs []struct {
		URL         string    `json:"url"`
		State       string    `json:"state"`
		CreatedAt   looseTime `json:"createdAt"`
		HeadRefName string    `json:"headRefName"`
	}
	if err := json.Unmarshal([]byte(jsonPart(stdout, '[', ']')), &prs); err != nil {
		return nil, fmt.Errorf("%w: gh pr list printed no list", ErrRequestStatus)
	}
	out := make([]foundCandidate, 0, len(prs))
	for _, pr := range prs {
		if pr.HeadRefName != "" && pr.HeadRefName != branch {
			continue
		}
		out = append(out, foundCandidate{url: pr.URL, state: requestState(pr.State), created: pr.CreatedAt.Time})
	}
	return out, nil
}

func gitlabRequests(ctx context.Context, glab, root, branch string) ([]foundCandidate, error) {
	stdout, stderr, err := runCLISplit(ctx, ProviderGitLab, glab, root, "mr", "list",
		"--source-branch="+branch, "--all", "--per-page="+requestListLimit, "--output=json")
	if err != nil {
		return nil, fmt.Errorf("%w: glab mr list: %s", ErrRequestStatus, firstLine(stderr, err))
	}
	var mrs []struct {
		WebURL       string    `json:"web_url"`
		State        string    `json:"state"`
		CreatedAt    looseTime `json:"created_at"`
		SourceBranch string    `json:"source_branch"`
	}
	if err := json.Unmarshal([]byte(jsonPart(stdout, '[', ']')), &mrs); err != nil {
		return nil, fmt.Errorf("%w: glab mr list printed no list", ErrRequestStatus)
	}
	out := make([]foundCandidate, 0, len(mrs))
	for _, mr := range mrs {
		if mr.SourceBranch != "" && mr.SourceBranch != branch {
			continue
		}
		out = append(out, foundCandidate{url: mr.WebURL, state: requestState(mr.State), created: mr.CreatedAt.Time})
	}
	return out, nil
}

func azureRequests(ctx context.Context, az, root string, r azureRepo, branch string) ([]foundCandidate, error) {
	args := append([]string{"repos", "pr", "list"}, r.args()...)
	args = append(args, "--source-branch="+azureRef(branch), "--status=all", "--top="+requestListLimit, "--output=json")
	stdout, stderr, err := runCLISplit(ctx, ProviderAzureDevOps, az, root, args...)
	if err != nil {
		return nil, fmt.Errorf("%w: az repos pr list: %s", ErrRequestStatus, azureError(stderr, err))
	}
	var prs []struct {
		ID           int       `json:"pullRequestId"`
		Status       string    `json:"status"`
		CreationDate looseTime `json:"creationDate"`
		Repository   struct {
			WebURL string `json:"webUrl"`
		} `json:"repository"`
	}
	if err := json.Unmarshal([]byte(jsonPart(stdout, '[', ']')), &prs); err != nil {
		return nil, fmt.Errorf("%w: az repos pr list printed no list", ErrRequestStatus)
	}
	out := make([]foundCandidate, 0, len(prs))
	for _, pr := range prs {
		if pr.ID <= 0 {
			continue
		}
		web := r.webURL()
		if strings.HasPrefix(pr.Repository.WebURL, "http") {
			web = pr.Repository.WebURL
		}
		out = append(out, foundCandidate{
			url: azurePullRequestURL(web, pr.ID), state: requestState(pr.Status), created: pr.CreationDate.Time,
		})
	}
	return out, nil
}

// requestState maps a provider's state word to open, merged or closed.
func requestState(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "open", "opened", "active", "draft":
		return "open"
	case "merged", "completed":
		return "merged"
	}
	return "closed"
}
