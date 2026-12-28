package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf16"
)

// AzureExtension is the az extension that provides az repos.
const AzureExtension = "azure-devops"

// azureDescriptionLimit is the longest pull request description Azure DevOps
// accepts, in UTF-16 code units.
const azureDescriptionLimit = 4000

// azureRepo is an Azure DevOps repository read from a remote address.
type azureRepo struct {
	// Org is the organization URL (https://dev.azure.com/acme), or the
	// collection URL on Azure DevOps Server.
	Org     string
	Project string
	Repo    string
}

// webURL is the repository's web address, used when az does not report one.
func (r azureRepo) webURL() string {
	return strings.TrimRight(r.Org, "/") + "/" + url.PathEscape(r.Project) + "/_git/" + url.PathEscape(r.Repo)
}

// args are the flags that name the repository to az. Detection is off: az
// would read the remote from the working directory itself and might pick a
// different one than the branch was pushed to.
func (r azureRepo) args() []string {
	return []string{"--organization=" + r.Org, "--project=" + r.Project, "--repository=" + r.Repo,
		"--detect=false", "--only-show-errors"}
}

// isAzureHost reports a host that serves Azure DevOps Services repositories.
func isAzureHost(host string) bool {
	return host == "dev.azure.com" || host == "ssh.dev.azure.com" ||
		host == "visualstudio.com" || strings.HasSuffix(host, ".visualstudio.com")
}

// parseAzureRemote reads the organization, project and repository from an
// Azure DevOps remote address:
//
//	https://[user@]dev.azure.com/{org}/{project}/_git/{repo}
//	https://{org}.visualstudio.com/[DefaultCollection/]{project}/_git/{repo}
//	git@ssh.dev.azure.com:v3/{org}/{project}/{repo}
//	{org}@vs-ssh.visualstudio.com:v3/{org}/{project}/{repo}
//	https://{server}/{collection path}/{project}/_git/{repo} (Azure DevOps Server)
//
// A repository named after its project may leave the project out
// (.../{org}/_git/{repo}). Names are percent-decoded.
func parseAzureRemote(address string) (azureRepo, bool) {
	address = strings.TrimSpace(address)
	scheme, hostPort, path := "https", "", ""
	host := remoteHost(address)
	if host == "" {
		return azureRepo{}, false
	}
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil {
			return azureRepo{}, false
		}
		if u.Scheme == "http" || u.Scheme == "https" {
			scheme, hostPort = u.Scheme, strings.ToLower(u.Host)
		}
		path = u.EscapedPath()
	} else {
		path = address[strings.Index(address, ":")+1:]
	}
	if hostPort == "" {
		hostPort = host
	}
	var segs []string
	for _, s := range strings.Split(path, "/") {
		if s == "" {
			continue
		}
		name, err := url.PathUnescape(s)
		if err != nil || strings.TrimSpace(name) == "" {
			return azureRepo{}, false
		}
		segs = append(segs, name)
	}

	if host == "ssh.dev.azure.com" || host == "vs-ssh.visualstudio.com" {
		if len(segs) != 4 || segs[0] != "v3" {
			return azureRepo{}, false
		}
		org := "https://dev.azure.com/" + url.PathEscape(segs[1])
		if host == "vs-ssh.visualstudio.com" {
			org = "https://" + strings.ToLower(segs[1]) + ".visualstudio.com"
		}
		return azureRepo{Org: org, Project: segs[2], Repo: segs[3]}, true
	}

	// Everything else is HTTP(S), or SSH to Azure DevOps Server: the
	// repository follows a _git segment.
	at := -1
	for i, s := range segs {
		if s == "_git" {
			at = i
			break
		}
	}
	if at < 0 || at != len(segs)-2 {
		return azureRepo{}, false
	}
	repo, before := segs[at+1], segs[:at]
	r := azureRepo{Repo: repo, Project: repo}
	switch {
	case host == "dev.azure.com":
		if len(before) == 0 || len(before) > 2 {
			return azureRepo{}, false
		}
		r.Org = "https://dev.azure.com/" + url.PathEscape(before[0])
		before = before[1:]
	case isAzureHost(host):
		if len(before) > 0 && strings.EqualFold(before[0], "DefaultCollection") {
			before = before[1:]
		}
		if len(before) > 1 {
			return azureRepo{}, false
		}
		r.Org = "https://" + host
	default:
		// Azure DevOps Server: a collection path, then the project.
		if len(before) == 0 {
			return azureRepo{}, false
		}
		collection := before
		if len(before) > 1 {
			collection, before = before[:len(before)-1], before[len(before)-1:]
		} else {
			before = nil
		}
		escaped := make([]string, len(collection))
		for i, s := range collection {
			escaped[i] = url.PathEscape(s)
		}
		r.Org = scheme + "://" + hostPort + "/" + strings.Join(escaped, "/")
	}
	if len(before) == 1 {
		r.Project = before[0]
	}
	return r, true
}

// nameProblem says why az cannot be given the repository's project or name,
// or "" when it can: az replaces any argument value that starts with @ by the
// contents of the file it names.
func (r azureRepo) nameProblem() string {
	for _, v := range [][2]string{{"project", r.Project}, {"repository", r.Repo}} {
		if strings.HasPrefix(v[1], "@") {
			return fmt.Sprintf("the %s %q starts with @, which az reads as a file name", v[0], v[1])
		}
	}
	return ""
}

// azureRef names a branch to az by its full ref, which az takes as is. A
// branch name alone could start with @ and be read as a file name.
func azureRef(branch string) string {
	return "refs/heads/" + branch
}

// azureText keeps free text from being read as a file name. A leading space
// is enough: az only loads a value whose first character is @.
func azureText(s string) string {
	if strings.HasPrefix(s, "@") {
		return " " + s
	}
	return s
}

// azureDescription fits a description into Azure DevOps' limit, cutting it at
// a character boundary and saying so.
func azureDescription(body string) string {
	if utf16Len(body) <= azureDescriptionLimit {
		return body
	}
	const note = "\n\n(Description shortened to fit Azure DevOps' 4000-character limit.)"
	budget := azureDescriptionLimit - utf16Len(note)
	var b strings.Builder
	used := 0
	for _, r := range body {
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		if used+n > budget {
			break
		}
		used += n
		b.WriteRune(r)
	}
	return strings.TrimRight(b.String(), " \t\r\n") + note
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if l := utf16.RuneLen(r); l > 0 {
			n += l
		} else {
			n++
		}
	}
	return n
}

// azureReady checks that az can open the request: the azure-devops extension
// is installed (missing is reported as ErrAzMissing) and the signed-in
// identity can read the repository (ErrAzAuth otherwise). It returns the
// repository's web address.
func azureReady(ctx context.Context, az, root string, r azureRepo) (string, error) {
	if _, stderr, err := runCLISplit(ctx, ProviderAzureDevOps, az, root,
		"extension", "show", "--name="+AzureExtension, "--output=none", "--only-show-errors"); err != nil {
		if errors.Is(err, errTimedOut) {
			return "", cliFailed(ErrRemoteUnread, "az extension show", "", err)
		}
		return "", fmt.Errorf("%w: the %s extension is missing; run az extension add --name %s (%s)",
			ErrAzMissing, AzureExtension, AzureExtension, azureError(stderr, err))
	}
	args := append([]string{"repos", "show"}, r.args()...)
	stdout, stderr, err := runCLISplit(ctx, ProviderAzureDevOps, az, root,
		append(args, "--query=webUrl", "--output=tsv")...)
	if errors.Is(err, errTimedOut) {
		return "", cliFailed(ErrRemoteUnread, "az repos show", "", err)
	}
	if err != nil {
		return "", fmt.Errorf("%w: run az login, or az devops login with a personal access token, "+
			"with access to %s (%s)", ErrAzAuth, r.webURL(), azureError(stderr, err))
	}
	for _, line := range strings.Split(stdout, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "http") {
			return line, nil
		}
	}
	return r.webURL(), nil
}

// createAzurePullRequest runs az repos pr create. Azure DevOps refuses a
// second active request for the same source and target branch (TF401179);
// the open one is then looked up by its branches.
func createAzurePullRequest(ctx context.Context, az, root string, r azureRepo, web, branch, base, title, body string, draft bool) (string, bool, error) {
	args := append([]string{"repos", "pr", "create"}, r.args()...)
	args = append(args, "--source-branch="+azureRef(branch), "--title="+azureText(title))
	if base != "" {
		args = append(args, "--target-branch="+azureRef(base))
	}
	if body = azureDescription(body); strings.TrimSpace(body) != "" {
		args = append(args, "--description="+azureText(body))
	}
	if draft {
		args = append(args, "--draft=true")
	}
	args = append(args, "--output=json")
	stdout, stderr, err := runCLISplit(ctx, ProviderAzureDevOps, az, root, args...)
	if err != nil {
		if msg := strings.ToLower(stderr + " " + err.Error()); strings.Contains(msg, "tf401179") ||
			strings.Contains(msg, "already exists") {
			if id := existingAzurePullRequest(ctx, az, root, r, branch, base); id > 0 {
				return azurePullRequestURL(web, id), true, nil
			}
		}
		return "", false, cliFailed(ErrPRFailed, "az repos pr create", azureError(stderr, err), err)
	}
	var pr struct {
		ID         int `json:"pullRequestId"`
		Repository struct {
			WebURL string `json:"webUrl"`
		} `json:"repository"`
	}
	if err := json.Unmarshal([]byte(jsonPart(stdout, '{', '}')), &pr); err != nil || pr.ID <= 0 {
		return "", false, fmt.Errorf("%w: az printed no pull request id", ErrPRFailed)
	}
	if strings.HasPrefix(pr.Repository.WebURL, "http") {
		web = pr.Repository.WebURL
	}
	return azurePullRequestURL(web, pr.ID), false, nil
}

// existingAzurePullRequest is the id of the active request from branch (into
// base, when one is named), or 0 when az finds none.
func existingAzurePullRequest(ctx context.Context, az, root string, r azureRepo, branch, base string) int {
	args := append([]string{"repos", "pr", "list"}, r.args()...)
	args = append(args, "--source-branch="+azureRef(branch), "--status=active", "--output=json")
	if base != "" {
		args = append(args, "--target-branch="+azureRef(base))
	}
	stdout, _, err := runCLISplit(ctx, ProviderAzureDevOps, az, root, args...)
	if err != nil {
		return 0
	}
	var prs []struct {
		ID int `json:"pullRequestId"`
	}
	if json.Unmarshal([]byte(jsonPart(stdout, '[', ']')), &prs) != nil || len(prs) == 0 {
		return 0
	}
	return prs[0].ID
}

// azureError is the line of az's standard error that says what failed: the
// first ERROR line, since warnings (an available update, a preview command)
// can come before it, else the first line.
func azureError(stderr string, err error) string {
	for _, line := range strings.Split(ansiPattern.ReplaceAllString(stderr, ""), "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "ERROR") {
			return line
		}
	}
	return firstLine(stderr, err)
}

func azurePullRequestURL(web string, id int) string {
	return strings.TrimRight(web, "/") + "/pullrequest/" + strconv.Itoa(id)
}

// jsonPart is the text from the first open to the last close character, so
// a stray line before or after the JSON does not break decoding.
func jsonPart(s string, open, close byte) string {
	start, end := strings.IndexByte(s, open), strings.LastIndexByte(s, close)
	if start < 0 || end < start {
		return ""
	}
	return s[start : end+1]
}
