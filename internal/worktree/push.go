package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// What a branch would send to the Git host (ReadPush), and what its open
// request there is. Nothing here writes a ref, here or on the host.

var (
	// ErrRemoteUnread means the Git host did not say which branches it has.
	ErrRemoteUnread = errors.New("worktree: the Git host could not be read")
)

// pushReadTimeout bounds one question to the Git host about its branches. A
// variable only for the tests.
var pushReadTimeout = 20 * time.Second

const (
	// maxPushCommits bounds the commits PushState names; Unpushed counts all.
	maxPushCommits = 30
	// maxPushSubject bounds the first line of one of them, in characters.
	maxPushSubject = 200
)

// PushQuery names the branch to compare with the Git host.
type PushQuery struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	// Base is the branch a request goes into. Empty or HEAD is the default
	// branch on the host.
	Base string `json:"base,omitempty"`
	// Full also brings in the commits of the base, to tell whether the branch
	// conflicts with it, and asks the provider's CLI for the open request.
	Full bool `json:"full,omitempty"`
}

// PushCommit is one commit that is not on the host.
type PushCommit struct {
	Commit  string `json:"commit"`
	Subject string `json:"subject"`
}

// PushState is where a branch stands against the Git host.
type PushState struct {
	Destination RequestDestination `json:"destination"`
	// Host is the host and the path of the repository a request goes into,
	// empty for one that is not on a host.
	Host string `json:"host,omitempty"`
	// Provider is what the target's address names, empty when it names none.
	Provider Provider `json:"provider,omitempty"`
	Head     string   `json:"head"`
	// Base is the branch a request goes into, and Default the host's own
	// default branch.
	Base    string `json:"base"`
	Default string `json:"default,omitempty"`
	// BaseMissing: the host has no such base branch.
	BaseMissing bool `json:"base_missing,omitempty"`
	// Pushed: the host has the branch. Diverged: with commits that are not in
	// the one here, so only a forced push would replace it.
	Pushed   bool `json:"pushed,omitempty"`
	Diverged bool `json:"diverged,omitempty"`
	// Own counts the commits of the branch that the base on the host lacks,
	// and Unpushed those that the host has in neither. Commits names the
	// newest of those.
	Own      int          `json:"own"`
	Unpushed int          `json:"unpushed"`
	Commits  []PushCommit `json:"commits,omitempty"`
	// Conflicts: the base on the host cannot be merged without a conflict.
	Conflicts bool `json:"conflicts,omitempty"`
	// Request is the open request of the branch (Full, for a provider with a
	// CLI).
	Request *OpenRequest `json:"request,omitempty"`
}

// OpenRequest is a request that is open for a branch, into whatever branch.
type OpenRequest struct {
	URL   string `json:"url"`
	Base  string `json:"base,omitempty"`
	Draft bool   `json:"draft,omitempty"`
}

// ReadPush compares a branch with the Git host it would be pushed to. It asks
// the host, since a remote-tracking branch only says what was there once.
func (m *Manager) ReadPush(ctx context.Context, q PushQuery) (*PushState, error) {
	root, err := m.repoRoot(ctx, q.Repo)
	if err != nil {
		return nil, err
	}
	branch := strings.TrimSpace(q.Branch)
	s := &PushState{}
	if s.Head, err = refHead(ctx, root, branch); err != nil {
		return nil, err
	}
	if s.Base = strings.TrimSpace(q.Base); s.Base == "HEAD" {
		s.Base = ""
	}
	if s.Destination, err = requestDestination(ctx, root, branch, s.Base); err != nil {
		return nil, err
	}
	s.Provider = DetectProvider(s.Destination.TargetURL)
	if s.Host = remoteHost(s.Destination.TargetURL); s.Host != "" {
		if _, path := requestRepo(s.Destination.TargetURL); path != "" {
			s.Host += "/" + path
		}
	}
	source, target, err := hostRefs(ctx, root, s.Destination, branch, s.Base)
	if err != nil {
		return nil, err
	}
	s.Default = target.head
	if s.Base == "" {
		if s.Base = s.Default; s.Base == "" {
			return nil, fmt.Errorf("%w: it names no default branch", ErrRemoteUnread)
		}
		if target.refs[s.Base] == "" {
			target.refs[s.Base] = target.commit
		}
	}
	there, base := source.refs[branch], target.refs[s.Base]
	s.Pushed, s.BaseMissing = there != "", base == ""
	if q.Full && base != "" && !hasCommit(ctx, root, base) {
		// Objects only: no branch, remote-tracking branch or FETCH_HEAD moves.
		// Without it the comparison is with what is here.
		_, _ = gitEnv(ctx, root, pullEnv, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
			"--refmap=", "--", s.Destination.TargetRemote, "refs/heads/"+s.Base)
	}
	var known []string
	switch {
	case there == "":
	case !hasCommit(ctx, root, there):
		s.Diverged = true
	default:
		known = append(known, there)
		in, err := isAncestor(ctx, root, there, s.Head)
		if err != nil {
			return nil, err
		}
		s.Diverged = !in
	}
	if base = baseHere(ctx, root, s.Destination.TargetRemote, s.Base, base); base != "" {
		if s.Own, err = countCommits(ctx, root, s.Head, base); err != nil {
			return nil, err
		}
		if s.Conflicts, err = conflicts(ctx, root, base, s.Head); err != nil {
			return nil, err
		}
		known = append(known, base)
	} else if s.Own, err = countCommits(ctx, root, s.Head); err != nil {
		return nil, err
	}
	if s.Unpushed, err = countCommits(ctx, root, s.Head, known...); err != nil {
		return nil, err
	}
	if s.Commits, err = pushCommits(ctx, root, s.Head, known); err != nil {
		return nil, err
	}
	if q.Full && s.Provider != "" && !s.Provider.UsesAPI() {
		tool, err := readyRequestTool(ctx, root, s.Provider, s.Destination)
		if err != nil {
			return nil, err
		}
		if s.Request, err = tool.open(ctx, branch); err != nil {
			return nil, tool.signInError(ctx, err, "")
		}
	}
	return s, nil
}

// remoteRefs is what a host said it has: the branches asked for by name, its
// default branch, and the commit that one is on.
type remoteRefs struct {
	refs         map[string]string
	head, commit string
}

// hostRefs asks the repository that is pushed to about branch, and the one a
// request goes into, usually the same, about its default branch and base.
func hostRefs(ctx context.Context, root string, d RequestDestination, branch, base string) (source, target remoteRefs, err error) {
	name, env, args, err := pinnedRemote(ctx, root, d, "url")
	if err != nil {
		return source, target, err
	}
	ask := []string{"HEAD", "refs/heads/" + branch}
	if base != "" {
		ask = append(ask, "refs/heads/"+base)
	}
	push, err := pushAddress(ctx, root, d.Remote)
	if err != nil {
		return source, target, err
	}
	if source, err = listRemote(ctx, root, env, args, name, push, ask); err != nil || d.TargetRemote == d.Remote {
		return source, source, err
	}
	fetch, _ := git(ctx, root, "remote", "get-url", "--", d.TargetRemote)
	target, err = listRemote(ctx, root, pullEnv, nil, d.TargetRemote, trimNL(fetch), slices.Delete(ask, 1, 2))
	return source, target, err
}

// listRemote asks remote, which is at address.
func listRemote(ctx context.Context, root string, env, args []string, remote, address string, ask []string) (remoteRefs, error) {
	ctx, cancel := context.WithTimeout(ctx, pushReadTimeout)
	defer cancel()
	out := remoteRefs{refs: map[string]string{}}
	args = append(slices.Clone(args), "ls-remote", "--quiet", "--symref", "--", remote)
	text, err := gitEnv(ctx, root, env, append(args, ask...)...)
	if err != nil {
		// git stderr can contain the complete remote URL, including credentials.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return out, gitTimedOut(ctx, root, address, ErrRemoteUnread, "")
		}
		var cmdErr *CommandError
		if errors.As(err, &cmdErr) {
			text = cmdErr.Stderr
		}
		return out, fmt.Errorf("%w: %s", ErrRemoteUnread, refusalWords(text, "check Git access to the remote"))
	}
	for _, line := range strings.Split(text, "\n") {
		value, ref, _ := strings.Cut(line, "\t")
		if to, ok := strings.CutPrefix(value, "ref: refs/heads/"); ok && ref == "HEAD" {
			out.head = to
		} else if ref == "HEAD" {
			out.commit = value
		} else if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok && slices.Contains(ask, ref) {
			out.refs[name] = value
		}
	}
	return out, nil
}

// baseHere is the commit to compare with for a base branch: the host's when
// its commits are here, else the last one that was seen there, else the
// branch as it is here. It is empty when there is none of these.
func baseHere(ctx context.Context, root, remote, base, there string) string {
	if there != "" && hasCommit(ctx, root, there) {
		return there
	}
	for _, ref := range []string{"refs/remotes/" + remote + "/" + base, "refs/heads/" + base} {
		if out, err := git(ctx, root, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return strings.TrimSpace(out)
		}
	}
	return ""
}

// countCommits counts the commits of tip that none of known holds.
func countCommits(ctx context.Context, root, tip string, known ...string) (int, error) {
	out, err := git(ctx, root, append([]string{"rev-list", "--count", tip, "--not"}, known...)...)
	if err != nil {
		return 0, fmt.Errorf("worktree: count commits: %w", err)
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

func pushCommits(ctx context.Context, root, tip string, known []string) ([]PushCommit, error) {
	out, err := git(ctx, root, append([]string{"log", "-z", "--no-show-signature", "--no-color", "--format=%h%x09%s",
		"--max-count=" + strconv.Itoa(maxPushCommits), tip, "--not"}, known...)...)
	if err != nil {
		return nil, fmt.Errorf("worktree: list commits: %w", err)
	}
	var list []PushCommit
	for _, line := range strings.Split(out, "\x00") {
		id, subject, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if r := []rune(subject); len(r) > maxPushSubject {
			subject = string(r[:maxPushSubject]) + "…"
		}
		list = append(list, PushCommit{strings.TrimSpace(id), subject})
	}
	return list, nil
}

// conflicts reports whether tip cannot be merged into base by itself. It
// writes no ref and touches no checkout.
func conflicts(ctx context.Context, root, base, tip string) (bool, error) {
	_, err := git(ctx, root, "merge-tree", "--write-tree", "--name-only", "--no-messages", base, tip)
	switch {
	case err == nil:
		return false, nil
	case exitCode(err) == 1:
		return true, nil
	}
	return false, fmt.Errorf("worktree: compare with the base branch: %w", err)
}

// refusalWords says why Git could not talk to a host or was refused by it, in
// words of its own: what Git printed can hold an address with credentials.
func refusalWords(said, otherwise string) string {
	said = strings.ToLower(said)
	has := func(any ...string) bool {
		return slices.ContainsFunc(any, func(s string) bool { return strings.Contains(said, s) })
	}
	switch {
	case has("non-fast-forward", "fetch first", "stale info"):
		return "the branch on the host has commits that are not here"
	case has("protected branch", "gh006", "gh013"):
		return "the host protects this branch"
	case has("[remote rejected]", "hook declined"):
		return "a rule of the host refused it"
	case has("could not resolve host", "could not resolve hostname", "connection refused", "connection timed out",
		"operation timed out", "network is unreachable", "no route to host", "failed to connect"):
		return "the host could not be reached"
	case has("permission denied", "permission to", "authentication failed", "access denied", "could not read username",
		"could not read password", "not allowed to", "returned error: 401", "returned error: 403", "repository not found",
		"could not read from remote repository"):
		return "the host refused access; check the Git sign-in of this machine"
	}
	return otherwise
}

// --- the provider's CLI ---------------------------------------------------------

// requestTool is a provider's CLI that is installed and signed in, for one
// repository.
type requestTool struct {
	provider  Provider
	cli, root string
	// repos is empty for Azure DevOps, which has azure instead, with the
	// repository's web address.
	repos    RequestRepos
	azure    azureRepo
	azureWeb string
}

// readyRequestTool finds the CLI and checks its sign-in.
func readyRequestTool(ctx context.Context, root string, provider Provider, dest RequestDestination) (*requestTool, error) {
	t := &requestTool{provider: provider, root: root}
	if provider == ProviderAzureDevOps {
		var ok bool
		if t.azure, ok = parseAzureRemote(dest.RemoteURL); !ok {
			return nil, fmt.Errorf("%w: remote %s (%s) is not an Azure DevOps repository address "+
				"(https://dev.azure.com/{organization}/{project}/_git/{repository})",
				ErrProviderUnknown, dest.Remote, RedactURL(dest.RemoteURL))
		}
		if problem := t.azure.nameProblem(); problem != "" {
			return nil, fmt.Errorf("%w: remote %s (%s): %s", ErrProviderUnknown, dest.Remote, RedactURL(dest.RemoteURL), problem)
		}
	}
	missing, unauth := providerErrors(provider)
	var err error
	if t.cli, err = exec.LookPath(provider.CLI()); err != nil {
		if provider == ProviderAzureDevOps {
			return nil, fmt.Errorf("%w: install the Azure CLI and its %s extension, then run az login",
				missing, AzureExtension)
		}
		return nil, fmt.Errorf("%w: install the %s CLI and run %s auth login",
			missing, provider.Label(), provider.CLI())
	}
	if provider == ProviderAzureDevOps {
		t.azureWeb, err = azureReady(ctx, t.cli, root, t.azure)
		return t, t.signInError(ctx, err, "")
	}
	if out, err := authStatus(ctx, provider, t.cli, root, remoteHost(dest.RemoteURL)); err != nil {
		if errors.Is(err, errTimedOut) {
			return nil, signInNoAnswer(remoteHost(dest.RemoteURL), "")
		}
		return nil, fmt.Errorf("%w: run %s auth login (%s)", unauth, provider.CLI(), firstLine(out, err))
	}
	t.repos, err = dest.Repos(provider)
	return t, err
}

// signInError is err, or ErrSignInNoAnswer when err is a call that ran out of
// time and the CLI's sign-in does not answer. tail says what was done already.
func (t *requestTool) signInError(ctx context.Context, err error, tail string) error {
	host := t.repos.Host
	if t.provider == ProviderAzureDevOps {
		host = remoteHost(t.azure.webURL())
	}
	if cliSignInHung(ctx, t.provider, t.cli, t.root, host, err) {
		return signInNoAnswer(host, tail)
	}
	return err
}

// create opens a request for a branch that is on the host, or returns the
// open one the provider refuses a second beside.
func (t *requestTool) create(ctx context.Context, in PullRequestInput, branch, base, title string) (string, bool, error) {
	switch t.provider {
	case ProviderGitLab:
		return createMergeRequest(ctx, t.cli, t.repos, t.root, branch, base, title, in.Body, in.Draft)
	case ProviderAzureDevOps:
		return createAzurePullRequest(ctx, t.cli, t.root, t.azure, t.azureWeb, branch, base, title, in.Body, in.Draft)
	}
	return createPullRequest(ctx, t.cli, t.repos, t.root, branch, base, title, in.Body, in.Draft)
}

// open is the request that is open for a branch, whatever branch it goes
// into, nil when there is none. Unlike FindRequest it asks for exactly this
// repository, passes over a branch of the same name in another fork, and
// tells "none" from "not known".
func (t *requestTool) open(ctx context.Context, branch string) (*OpenRequest, error) {
	switch t.provider {
	case ProviderGitLab:
		found, err := openMergeRequests(ctx, t.cli, t.root, t.repos, branch, "")
		if err != nil || len(found) == 0 {
			return nil, err
		}
		return &found[0], nil
	case ProviderAzureDevOps:
		args := append([]string{"repos", "pr", "list"}, t.azure.args()...)
		args = append(args, "--source-branch="+azureRef(branch), "--status=active", "--output=json")
		stdout, stderr, err := runCLISplit(ctx, t.provider, t.cli, t.root, args...)
		if err != nil {
			return nil, cliFailed(ErrRequestStatus, "az repos pr list", azureError(stderr, err), err)
		}
		var prs []struct {
			ID     int    `json:"pullRequestId"`
			Target string `json:"targetRefName"`
			Draft  bool   `json:"isDraft"`
		}
		if err := json.Unmarshal([]byte(jsonPart(stdout, '[', ']')), &prs); err != nil {
			return nil, fmt.Errorf("%w: az repos pr list printed no list", ErrRequestStatus)
		}
		for _, pr := range prs {
			if pr.ID > 0 {
				return &OpenRequest{azurePullRequestURL(t.azureWeb, pr.ID), strings.TrimPrefix(pr.Target, "refs/heads/"), pr.Draft}, nil
			}
		}
		return nil, nil
	}
	stdout, stderr, err := runCLISplit(ctx, t.provider, t.cli, t.root, "pr", "list", "--repo="+t.repos.Host+"/"+t.repos.Target,
		"--head="+branch, "--state=open", "--limit=30", "--json=url,baseRefName,headRefName,isDraft,headRepositoryOwner")
	if err != nil {
		return nil, cliFailed(ErrRequestStatus, "gh pr list", firstLine(stderr, err), err)
	}
	var prs []struct {
		URL   string `json:"url"`
		Base  string `json:"baseRefName"`
		Head  string `json:"headRefName"`
		Draft bool   `json:"isDraft"`
		Owner struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
	}
	if err := json.Unmarshal([]byte(jsonPart(stdout, '[', ']')), &prs); err != nil {
		return nil, fmt.Errorf("%w: gh pr list printed no list", ErrRequestStatus)
	}
	owner, _, _ := strings.Cut(t.repos.Source, "/")
	for _, pr := range prs {
		if u := t.repos.cliURL(pr.URL, ProviderGitHub); u != "" && pr.Head == branch && strings.EqualFold(pr.Owner.Login, owner) {
			return &OpenRequest{u, pr.Base, pr.Draft}, nil
		}
	}
	return nil, nil
}

// openMergeRequests lists the open merge requests of a branch of exactly this
// project: a same-named branch in the upstream or another fork is not ours.
// An empty base stands for any.
func openMergeRequests(ctx context.Context, glab, root string, repos RequestRepos, branch, base string) ([]OpenRequest, error) {
	api := func(path string, dst any) error {
		out, _, err := runCLISplit(ctx, ProviderGitLab, glab, root, "api", "--hostname="+repos.Host, "projects/"+path)
		if errors.Is(err, errTimedOut) {
			return cliFailed(ErrRequestStatus, "glab api", "", err)
		}
		if err != nil || json.Unmarshal([]byte(out), dst) != nil {
			return fmt.Errorf("%w: GitLab did not list its merge requests", ErrRequestStatus)
		}
		return nil
	}
	var source struct{ ID int }
	if err := api(url.PathEscape(repos.Source), &source); err != nil {
		return nil, err
	}
	if source.ID <= 0 {
		return nil, fmt.Errorf("%w: GitLab did not name the project", ErrRequestStatus)
	}
	var mrs []struct {
		Source int    `json:"source_project_id"`
		URL    string `json:"web_url"`
		Target string `json:"target_branch"`
		Draft  bool   `json:"draft"`
	}
	q := url.Values{"state": {"opened"}, "source_branch": {branch}}
	if base != "" {
		q.Set("target_branch", base)
	}
	if err := api(url.PathEscape(repos.Target)+"/merge_requests?"+q.Encode(), &mrs); err != nil {
		return nil, err
	}
	var found []OpenRequest
	for _, mr := range mrs {
		if u := repos.cliURL(mr.URL, ProviderGitLab); mr.Source == source.ID && u != "" {
			found = append(found, OpenRequest{u, mr.Target, mr.Draft})
		}
	}
	return found, nil
}
