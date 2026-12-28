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
)

// ProjectRequestLimit bounds the number of open requests discovered in one
// repository. Ask for one extra so a shortened list is distinguishable.
const ProjectRequestLimit = 50

var (
	ErrRequestAccess = errors.New("the Git host refused access; check the Git connection and repository permissions")
	ErrRequestRate   = errors.New("the Git host is rate limiting request reads")
	ErrRequestHost   = errors.New("the Git host could not be reached or did not return usable request data")
)

// ProjectRequestError reduces provider diagnostics to safe error categories.
// CLI errors can contain credentials and never belong in the tool result.
func ProjectRequestError(diagnostic string) error {
	s := strings.ToLower(diagnostic)
	switch {
	case strings.Contains(s, "429"), strings.Contains(s, "rate limit"), strings.Contains(s, "too many requests"):
		return ErrRequestRate
	case strings.Contains(s, "401"), strings.Contains(s, "403"), strings.Contains(s, "404"),
		strings.Contains(s, "unauthorized"), strings.Contains(s, "forbidden"), strings.Contains(s, "not found"),
		strings.Contains(s, "permission"), strings.Contains(s, "access denied"), strings.Contains(s, "authenticate"),
		strings.Contains(s, "auth login"), strings.Contains(s, "az login"), strings.Contains(s, "not logged"), strings.Contains(s, "could not resolve to a repository"):
		return ErrRequestAccess
	default:
		return ErrRequestHost
	}
}

// ProjectRequestURLs lists open request addresses for an explicit repository.
// Every address is built from the configured destination and a request number.
func ProjectRequestURLs(ctx context.Context, d RequestDestination, p Provider, dir string) ([]string, error) {
	cli, err := exec.LookPath(p.CLI())
	if err != nil {
		return nil, ErrNoRequestLookup
	}
	limit := strconv.Itoa(ProjectRequestLimit + 1)
	var args []string
	var web, suffix string
	if p == ProviderAzureDevOps {
		repo, ok := parseAzureRemote(d.TargetURL)
		if !ok || repo.nameProblem() != "" {
			return nil, ErrNoRequestLookup
		}
		args = append([]string{"repos", "pr", "list"}, repo.args()...)
		args = append(args, "--status=active", "--top="+limit, "--output=json")
		web, suffix = repo.webURL(), "/pullrequest/"
	} else {
		repos, err := (RequestDestination{RemoteURL: d.TargetURL, TargetURL: d.TargetURL}).Repos(p)
		if err != nil {
			return nil, ErrNoRequestLookup
		}
		web = "https://" + repos.Host + "/" + repos.Target
		switch p {
		case ProviderGitHub:
			args = []string{"pr", "list", "--repo=" + repos.Host + "/" + repos.Target,
				"--state=open", "--limit=" + limit, "--json=number"}
			suffix = "/pull/"
		case ProviderGitLab:
			args = []string{"api", "--hostname=" + repos.Host,
				"projects/" + url.PathEscape(repos.Target) + "/merge_requests?state=opened&per_page=" + limit}
			suffix = "/-/merge_requests/"
		default:
			return nil, ErrNoRequestLookup
		}
	}
	stdout, stderr, err := runCLISplit(ctx, p, cli, dir, args...)
	if err != nil {
		return nil, ProjectRequestError(stderr + "\n" + stdout)
	}
	var requests []struct {
		Number int `json:"number"`
		IID    int `json:"iid"`
		Azure  int `json:"pullRequestId"`
	}
	if err := json.Unmarshal([]byte(jsonPart(stdout, '[', ']')), &requests); err != nil || requests == nil {
		return nil, ErrRequestHost
	}
	out := make([]string, 0, len(requests))
	for _, pr := range requests {
		n := max(pr.Number, pr.IID, pr.Azure)
		if n <= 0 {
			return nil, ErrRequestHost
		}
		out = append(out, fmt.Sprintf("%s%s%d", web, suffix, n))
	}
	return out, nil
}
