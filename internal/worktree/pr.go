package worktree

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/gitguard"
)

// Provider is the forge a request is opened on.
type Provider string

const (
	ProviderGitea       Provider = "gitea" // also Forgejo
	ProviderBitbucket   Provider = "bitbucket"
	ProviderGitHub      Provider = "github"
	ProviderGitLab      Provider = "gitlab"
	ProviderAzureDevOps Provider = "azure-devops"
)

// CLIProviders are the optional command-line tools checked by doctor.
var CLIProviders = []Provider{ProviderGitHub, ProviderGitLab, ProviderAzureDevOps}

// Providers lists every supported provider in the order the UI offers them.
var Providers = slices.Concat(CLIProviders, []Provider{ProviderGitea, ProviderBitbucket})

// ParseProvider accepts an empty name for automatic detection.
func ParseProvider(s string) (Provider, bool) {
	p := Provider(strings.ToLower(strings.TrimSpace(s)))
	if p == "forgejo" {
		return ProviderGitea, true
	}
	return p, p == "" || slices.Contains(Providers, p)
}

func (p Provider) UsesAPI() bool { return p == ProviderGitea || p == ProviderBitbucket }

// CLI is the command-line tool that opens the provider's requests.
func (p Provider) CLI() string {
	switch p {
	case ProviderGitLab:
		return GLabBinary
	case ProviderAzureDevOps:
		return AzBinary
	case ProviderGitea, ProviderBitbucket:
		return ""
	}
	return GHBinary
}

// Label is the provider's display name.
func (p Provider) Label() string {
	switch p {
	case ProviderGitLab:
		return "GitLab"
	case ProviderAzureDevOps:
		return "Azure DevOps"
	case ProviderGitea:
		return "Gitea / Forgejo"
	case ProviderBitbucket:
		return "Bitbucket Cloud"
	}
	return "GitHub"
}

// Noun is what the provider calls a request.
func (p Provider) Noun() string {
	if p == ProviderGitLab {
		return "merge request"
	}
	return "pull request"
}

// Env is the environment that keeps the provider's CLI from prompting,
// checking for updates, paging or colouring its output. It is appended to the
// server's own environment, so these entries win.
func (p Provider) Env() []string {
	switch p {
	case ProviderGitLab:
		return []string{"GLAB_NO_PROMPT=true", "GLAB_CHECK_UPDATE=false", "GLAB_PAGER=cat",
			"NO_COLOR=1", "GIT_TERMINAL_PROMPT=0"}
	case ProviderAzureDevOps:
		// az never installs a missing extension on its own here: it would
		// prompt, or change the operator's installation unasked.
		env := []string{"AZURE_CORE_NO_COLOR=true", "AZURE_CORE_ONLY_SHOW_ERRORS=true",
			"AZURE_CORE_DISABLE_CONFIRM_PROMPT=true", "AZURE_EXTENSION_USE_DYNAMIC_INSTALL=no",
			"NO_COLOR=1", "GIT_TERMINAL_PROMPT=0"}
		// Under WSL, az is often the Windows Azure CLI (an extensionless az
		// script that runs python.exe), which receives only the variables
		// WSLENV names. gh and glab found on PATH are always Linux binaries.
		return append(env, wslenvFor(env))
	}
	return []string{"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_PAGER=cat",
		"NO_COLOR=1", "GIT_TERMINAL_PROMPT=0"}
}

// wslenvFor is a WSLENV entry that hands env's variables to Windows
// processes started from WSL, on top of the server's own WSLENV. An existing
// entry for one of env's names is replaced by the bare name, since a flag such
// as /u would keep the value from crossing over. Outside WSL it is inert.
func wslenvFor(env []string) string {
	names := make([]string, 0, len(env))
	ours := make(map[string]bool, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
		ours[name] = true
	}
	var kept []string
	for _, item := range strings.Split(os.Getenv("WSLENV"), ":") {
		name, _, _ := strings.Cut(item, "/")
		if name != "" && !ours[name] {
			kept = append(kept, item)
		}
	}
	return "WSLENV=" + strings.Join(append(kept, names...), ":")
}

// Sentinel errors for opening a request. The API maps each to its own code so
// the UI can say exactly what is missing.
var (
	// ErrNoRemote means the repository has no remote the branch can be pushed
	// to, or several and none of them is the obvious one.
	ErrNoRemote = errors.New("worktree: no remote to push to")
	// ErrProviderUnknown means the remote cannot identify a usable forge.
	ErrProviderUnknown = errors.New("worktree: cannot resolve the request repository")
	// ErrGHMissing means the GitHub CLI is not on the server's PATH.
	ErrGHMissing = errors.New("worktree: gh is not installed")
	// ErrGHAuth means gh is installed but not signed in.
	ErrGHAuth = errors.New("worktree: gh is not signed in")
	// ErrGLabMissing means the GitLab CLI is not on the server's PATH.
	ErrGLabMissing = errors.New("worktree: glab is not installed")
	// ErrGLabAuth means glab is installed but not signed in.
	ErrGLabAuth = errors.New("worktree: glab is not signed in")
	// ErrAzMissing means the Azure CLI is not on the server's PATH, or its
	// azure-devops extension is not installed.
	ErrAzMissing = errors.New("worktree: az or its azure-devops extension is not installed")
	// ErrAzAuth means az is installed but cannot reach the repository: not
	// signed in, or the identity has no access to it.
	ErrAzAuth = errors.New("worktree: az is not signed in to Azure DevOps")
	// ErrPushFailed means git push was refused or could not reach the remote.
	ErrPushFailed = errors.New("worktree: push failed")
	// ErrPRFailed means the provider could not open the request after the
	// branch was pushed.
	ErrPRFailed = errors.New("worktree: opening the request failed")
)

// GHBinary, GLabBinary and AzBinary are the CLIs looked up on PATH.
const (
	GHBinary   = "gh"
	GLabBinary = "glab"
	AzBinary   = "az"
)

// Variables only for the tests.
var (
	// pushTimeout bounds one git push.
	pushTimeout = 2 * time.Minute
	// cliTimeout bounds one gh, glab or az call.
	cliTimeout = time.Minute
)

// PullRequestInput names the branch to publish and the request to open.
type PullRequestInput struct {
	// Repo is the task's checkout; the branch lives in its repository.
	Repo string
	// Worktree is the task's worktree. When it still exists it must be clean,
	// since uncommitted changes would silently be left out of the request.
	Worktree string
	Branch   string
	// BaseBranch is the branch the request targets. Empty or HEAD lets the
	// provider use the repository's default branch.
	BaseBranch string
	Title      string
	Body       string
	// An empty provider detects it from the remote.
	Provider Provider
	// Expected binds the push to what the server resolved before the API call.
	Expected *RequestDestination
	// Draft asks for a request that is not ready to merge. One that is open
	// already stays as it is.
	Draft bool
	// Commit, when given, is exactly what is pushed: a branch that is no
	// longer on it is ErrMoved.
	Commit string
	// Single looks for an open request of the branch into any other branch
	// first, and uses that one: a provider only refuses a second one into the
	// same branch.
	Single bool
}

// PullRequest is an opened (or already open) pull or merge request.
type PullRequest struct {
	URL      string   `json:"url"`
	Provider Provider `json:"provider"`
	Remote   string   `json:"remote"`
	Branch   string   `json:"branch"`
	Base     string   `json:"base_branch,omitempty"`
	// Existing reports that a request for this branch was already open; the
	// push still updated it.
	Existing bool `json:"existing,omitempty"`
}

// OpenPullRequest checks the checkout and publishes without force. CLI
// requests finish here. For API providers only the server has credentials,
// so this machine performs just the push to the checked destination.
func (m *Manager) OpenPullRequest(ctx context.Context, in PullRequestInput) (*PullRequest, error) {
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		return nil, fmt.Errorf("%w: branch is required", ErrBranchMissing)
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, errors.New("worktree: request title is required")
	}
	provider, ok := ParseProvider(string(in.Provider))
	if !ok {
		return nil, fmt.Errorf("worktree: unknown provider %q", in.Provider)
	}
	root, err := m.repoRoot(ctx, in.Repo)
	if err != nil {
		return nil, err
	}
	if !branchExists(ctx, root, branch) {
		return nil, fmt.Errorf("%w: %s", ErrBranchMissing, branch)
	}
	exists, err := ExistsChecked(in.Worktree)
	if err != nil {
		return nil, err
	}
	if exists {
		clean, err := m.Clean(ctx, in.Worktree)
		if err != nil {
			return nil, err
		}
		if !clean {
			return nil, fmt.Errorf("%w: commit or discard the changes in %s before opening a request",
				ErrDirty, in.Worktree)
		}
	}
	base := strings.TrimSpace(in.BaseBranch)
	if base == "HEAD" {
		base = ""
	}
	if base == branch {
		return nil, fmt.Errorf("%w: %s is the branch the request would go into", ErrSameBranch, branch)
	}
	dest, err := requestDestination(ctx, root, branch, base)
	if err != nil {
		return nil, err
	}
	remote := dest.Remote
	if in.Expected != nil && *in.Expected != dest {
		return nil, fmt.Errorf("%w: the remote changed, reopen the dialog", ErrNoRemote)
	}
	if provider == "" {
		provider = DetectProvider(dest.TargetURL)
	}
	if provider == "" {
		return nil, fmt.Errorf("%w: choose a provider for %s", ErrProviderUnknown, remote)
	}
	pr := &PullRequest{Provider: provider, Remote: remote, Branch: branch, Base: base}
	if provider.UsesAPI() {
		if in.Expected == nil {
			return nil, fmt.Errorf("%w: a server connection is required", ErrProviderUnknown)
		}
		if _, err := dest.Repos(provider); err != nil {
			return nil, err
		}
		if err := pushRequest(ctx, root, dest, branch, in.Commit); err != nil {
			return nil, err
		}
		return pr, nil
	}
	tool, err := readyRequestTool(ctx, root, provider, dest)
	if err != nil {
		return nil, err
	}
	var open *OpenRequest
	if in.Single {
		if open, err = tool.open(ctx, branch); err != nil {
			return nil, tool.signInError(ctx, err, "")
		}
	}
	if err := pushRequest(ctx, root, dest, branch, in.Commit); err != nil {
		return nil, err
	}
	if open != nil {
		pr.URL, pr.Base, pr.Existing = open.URL, open.Base, true
		return pr, nil
	}
	if pr.URL, pr.Existing, err = tool.create(ctx, in, branch, base, title); err != nil {
		return nil, tool.signInError(ctx, err, "; the branch is already pushed")
	}
	return pr, nil
}

// pinnedRemote gives a remote of its own to one git command: with exactly the
// checked push address as its url or pushurl, whichever key says. env and
// args, which go before the command, hold it; the remote is called name.
func pinnedRemote(ctx context.Context, root string, dest RequestDestination, key string) (name string, env, args []string, err error) {
	// CLI authentication can take a minute. Check the URL again, then use
	// these exact bytes even if the named remote changes as Git starts.
	push, err := pushAddress(ctx, root, dest.Remote)
	if err != nil || pushID(push) != dest.PushID {
		return "", nil, nil, fmt.Errorf("%w: the push address changed, reopen the dialog", ErrNoRemote)
	}
	// Git runs the hooks and the configuration of a repository on this machine
	// that it pushes to.
	if key == "pushurl" && gitguard.AgentWrites(root, push) {
		return "", nil, nil, fmt.Errorf("%w: %s is a folder that an agent can write in, whose hooks a push would run", ErrNoRemote, push)
	}
	// Git gives its transport helper and pre-push hook the URL in argv.
	// Keep credentials in Git credential helpers, out of those arguments.
	if strings.Contains(push, "://") {
		u, err := url.Parse(push)
		if err != nil || u.RawQuery != "" || u.Fragment != "" || (u.User != nil && (u.Scheme != "ssh" || strings.Contains(u.User.String(), ":"))) {
			return "", nil, nil, fmt.Errorf("%w: use a push URL without credentials, query or fragment and configure Git credentials separately", ErrNoRemote)
		}
	}
	// Git rewrites even explicit URLs. Use a fresh remote with one explicit
	// address (no pushInsteadOf) and an exact, single-pass insteadOf mapping
	// so the already expanded URL cannot be rewritten a second time.
	name = "platform-" + rand.Text()
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	alias := "GIT_CONFIG_VALUE_" + strconv.Itoa(n)
	env = []string{
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(n+1),
		"GIT_CONFIG_KEY_" + strconv.Itoa(n) + "=url." + push + ".insteadOf",
		alias + "=" + name,
	}
	// Require --config-env so older Git fails instead of silently ignoring
	// the environment configuration and treating the alias as a literal URL.
	return name, env, []string{"--config-env=remote." + name + "." + key + "=" + alias}, nil
}

// pushRequest pushes branch, or exactly commit when that is given, to the
// branch of the same name. It never forces.
func pushRequest(ctx context.Context, root string, dest RequestDestination, branch, commit string) error {
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	from := "refs/heads/" + branch
	if commit != "" {
		head, err := refHead(ctx, root, branch)
		if err != nil {
			return err
		}
		if head != commit {
			return fmt.Errorf("%w: %s has other commits than the ones that were checked", ErrMoved, branch)
		}
		from = commit
	}
	return pushRef(ctx, root, dest, from, branch)
}

// ExactPush is one commit to push to a branch.
type ExactPush struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Commit string `json:"commit"`
	// Expected is where it goes: PushState.Destination, as it was checked.
	Expected RequestDestination `json:"expected"`
}

// PushExact pushes one commit of a branch to the branch of the same name on
// the Git host, and opens no request. The branch may have moved on since the
// commit was checked; one that no longer holds it is ErrMoved. It never forces.
func (m *Manager) PushExact(ctx context.Context, in ExactPush) error {
	root, err := m.repoRoot(ctx, in.Repo)
	if err != nil {
		return err
	}
	head, err := refHead(ctx, root, in.Branch)
	if err != nil {
		return err
	}
	if !fullCommit.MatchString(in.Commit) {
		return fmt.Errorf("%w: %q is no commit", ErrMoved, in.Commit)
	}
	holds, err := isAncestor(ctx, root, in.Commit, head)
	if err != nil {
		return err
	}
	if !holds {
		return fmt.Errorf("%w: %s no longer holds %s", ErrMoved, in.Branch, shortSHA(in.Commit))
	}
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	return pushRef(ctx, root, in.Expected, in.Commit, in.Branch)
}

// fullCommit is a commit id in full, which no ref and no option is.
var fullCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// pushRef pushes from, a ref or a commit, to branch at dest and nothing else:
// no tags either, whatever the repository's push.followTags says.
func pushRef(ctx context.Context, root string, dest RequestDestination, from, branch string) error {
	name, env, args, err := pinnedRemote(ctx, root, dest, "pushurl")
	if err != nil {
		return err
	}
	out, err := gitEnv(ctx, root, env, append(args, "push", "--porcelain", "--no-follow-tags", "--", name, from+":refs/heads/"+branch)...)
	if err != nil {
		// git stderr can contain the complete remote URL, including credentials.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			// The address was checked to be the previewed one.
			address, _ := pushAddress(context.WithoutCancel(ctx), root, dest.Remote)
			return gitTimedOut(ctx, root, address, ErrPushFailed, branch+" to "+dest.Remote+"; ")
		}
		var cmdErr *CommandError
		if errors.As(err, &cmdErr) {
			out += "\n" + cmdErr.Stderr
		}
		return fmt.Errorf("%w: %s to %s; %s", ErrPushFailed, branch, dest.Remote,
			refusalWords(out, "check Git access and branch permissions"))
	}
	return nil
}

// cliURL refuses a link for a different project, including a CLI default
// or a same-named branch in the wrong fork. Keep no userinfo or query.
func (repos RequestRepos) cliURL(out string, p Provider) string {
	raw := requestURL(out, p)
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Host, repos.Host) || u.User != nil {
		return ""
	}
	marker := "/pull/"
	if p == ProviderGitLab {
		marker = "/-/merge_requests/"
	}
	prefix := "/" + repos.Target + marker
	if len(u.Path) <= len(prefix) || !strings.EqualFold(u.Path[:len(prefix)], prefix) || requestNumber(u.Path[len(prefix):]) == 0 {
		return ""
	}
	return RedactURL(raw)
}

// createPullRequest runs gh pr create. Flags carry their value after "=" so a
// title or body that starts with a dash is never read as a flag.
func createPullRequest(ctx context.Context, gh string, repos RequestRepos, root, branch, base, title, body string, draft bool) (string, bool, error) {
	args := []string{"pr", "create", "--head=" + repos.Head(branch), "--title=" + title, "--body=" + body, "--repo=" + repos.Host + "/" + repos.Target}
	if base != "" {
		args = append(args, "--base="+base)
	}
	if draft {
		args = append(args, "--draft")
	}
	out, err := runCLI(ctx, ProviderGitHub, gh, root, args...)
	if err != nil {
		// gh refuses a second request for the same branch and names the open
		// one; the push already updated it.
		if msg := out + " " + err.Error(); strings.Contains(strings.ToLower(msg), "already exists") {
			if u := repos.cliURL(msg, ProviderGitHub); u != "" {
				return u, true, nil
			}
		}
		return "", false, cliFailed(ErrPRFailed, "gh pr create", firstLine(out, err), err)
	}
	u := repos.cliURL(out, ProviderGitHub)
	if u == "" {
		return "", false, fmt.Errorf("%w: gh printed no pull request URL", ErrPRFailed)
	}
	return u, false, nil
}

// createMergeRequest runs glab mr create. glab does not push by itself unless
// --fill or --push is given, so the branch pushed above is what it uses.
func createMergeRequest(ctx context.Context, glab string, repos RequestRepos, root, branch, base, title, body string, draft bool) (string, bool, error) {
	if strings.TrimSpace(body) == "-" {
		// glab reads a description of "-" as "open an editor".
		body = ""
	}
	args := []string{"mr", "create", "--source-branch=" + branch, "--title=" + title,
		"--description=" + body, "--yes", "--repo=https://" + repos.Host + "/" + repos.Target}
	if repos.Source != repos.Target {
		args = append(args, "--head="+repos.Source)
	}
	if base != "" {
		args = append(args, "--target-branch="+base)
	}
	if draft {
		args = append(args, "--draft")
	}
	out, err := runCLI(ctx, ProviderGitLab, glab, root, args...)
	if err != nil {
		// GitLab answers 409 "Another open merge request already exists for
		// this source branch"; the URL in that reply is the API's, not the
		// request's, so look the open one up by its branch.
		if msg := out + " " + err.Error(); strings.Contains(strings.ToLower(msg), "already exists") {
			if open, err := openMergeRequests(ctx, glab, root, repos, branch, base); err == nil && len(open) > 0 {
				return open[0].URL, true, nil
			}
		}
		return "", false, cliFailed(ErrPRFailed, "glab mr create", firstLine(out, err), err)
	}
	u := repos.cliURL(out, ProviderGitLab)
	if u == "" {
		return "", false, fmt.Errorf("%w: glab printed no merge request URL", ErrPRFailed)
	}
	return u, false, nil
}

// authStatus checks that the CLI is signed in. Without a host it checks the
// host the CLI resolves from the repository; some versions check every host
// they know and fail when any one is signed out, so a failure is retried for
// the remote's own host before it counts.
func authStatus(ctx context.Context, p Provider, cli, root, host string) (string, error) {
	out, err := runCLI(ctx, p, cli, root, "auth", "status")
	if err == nil || host == "" || ctx.Err() != nil {
		return out, err
	}
	if errors.Is(err, errTimedOut) {
		// Another host it knows may be what held it up: a short second try.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, signInWait)
		defer cancel()
	}
	return runCLI(ctx, p, cli, root, "auth", "status", "--hostname="+host)
}

func providerErrors(p Provider) (missing, unauth error) {
	switch p {
	case ProviderGitLab:
		return ErrGLabMissing, ErrGLabAuth
	case ProviderAzureDevOps:
		return ErrAzMissing, ErrAzAuth
	}
	return ErrGHMissing, ErrGHAuth
}

// PullRequestTarget is what opening a request would use, for the dialog that
// asks the human to confirm it. Reading it never pushes or calls a network.
type PullRequestTarget struct {
	RequestDestination
	// RemoteError says why no remote could be chosen; opening would fail.
	RemoteError string `json:"remote_error,omitempty"`
	// Detected is the provider the address names, or empty.
	Detected  Provider       `json:"detected,omitempty"`
	Providers []ProviderInfo `json:"providers"`
}

// ProviderInfo describes one provider and whether its CLI is on PATH. For
// Azure DevOps that is az alone; its extension is checked when opening.
type ProviderInfo struct {
	Provider  Provider `json:"provider"`
	Label     string   `json:"label"`
	Noun      string   `json:"noun"`
	CLI       string   `json:"cli"`
	Installed bool     `json:"installed"`
}

// PullRequestTarget reports the remote a request for branch would be pushed
// to, the provider its address names, and which CLIs are installed. It runs
// local git and PATH lookups only: no push, no sign-in check.
func (m *Manager) PullRequestTarget(ctx context.Context, repo, branch, base string) (*PullRequestTarget, error) {
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	if base = strings.TrimSpace(base); base == "HEAD" {
		base = ""
	}
	target := &PullRequestTarget{Providers: make([]ProviderInfo, 0, len(Providers))}
	if dest, err := requestDestination(ctx, root, strings.TrimSpace(branch), base); err != nil {
		if !errors.Is(err, ErrNoRemote) {
			return nil, err
		}
		target.RemoteError = strings.TrimPrefix(err.Error(), "worktree: ")
	} else {
		target.RequestDestination = dest
		target.Detected = DetectProvider(dest.TargetURL)
	}
	for _, p := range Providers {
		installed := false
		if !p.UsesAPI() {
			_, err := exec.LookPath(p.CLI())
			installed = err == nil
		}
		target.Providers = append(target.Providers, ProviderInfo{
			Provider: p, Label: p.Label(), Noun: p.Noun(), CLI: p.CLI(), Installed: installed,
		})
	}
	return target, nil
}

// pushRemote respects explicit git push settings before upstreams.
func pushRemote(ctx context.Context, root, branch, base string) (string, error) {
	keys := []string{"branch." + branch + ".pushRemote", "remote.pushDefault", "branch." + branch + ".remote"}
	if base != "" {
		keys = append(keys, "branch."+base+".remote")
	}
	for _, key := range keys {
		if r := configuredRemote(ctx, root, key); r != "" {
			return r, nil
		}
	}
	remote, remotes, err := fallbackRemote(ctx, root)
	switch {
	case err != nil:
		return "", err
	case remote != "":
		return remote, nil
	case len(remotes) == 0:
		return "", fmt.Errorf("%w: the repository has no remote; add one with git remote add", ErrNoRemote)
	default:
		return "", fmt.Errorf("%w: several remotes (%s) and none is origin or the base branch's upstream",
			ErrNoRemote, strings.Join(remotes, ", "))
	}
}

// remoteAddress is the address that identifies remote: its fetch URL, or its
// push URL when the fetch URL names no provider. git applies insteadOf
// rewrites, so this is the address git really uses. Empty when unknown.
func remoteAddress(ctx context.Context, root, remote string) string {
	fetch, _ := git(ctx, root, "remote", "get-url", remote)
	fetch = strings.TrimSpace(fetch)
	if DetectProvider(fetch) != "" {
		return fetch
	}
	push, _ := git(ctx, root, "remote", "get-url", "--push", remote)
	if push = strings.TrimSpace(push); DetectProvider(push) != "" {
		return push
	}
	return fetch
}

// DetectProvider names the provider a remote address points at, from its
// host: github.com or a host with "github" in it is GitHub, gitlab.com or a
// host with "gitlab" in it is GitLab. Gitea and Forgejo names, Codeberg
// and Bitbucket Cloud are recognised too. dev.azure.com, ssh.dev.azure.com or
// *.visualstudio.com is Azure DevOps. On any other host a path with a _git
// segment (.../{project}/_git/{repository}) is Azure DevOps Server. Anything
// else (a self-hosted forge on its own domain, a local path) is "", and the
// human chooses.
func DetectProvider(address string) Provider {
	host := remoteHost(address)
	switch {
	case host == "":
		return ""
	case host == "github.com" || strings.HasSuffix(host, ".github.com"):
		return ProviderGitHub
	case host == "gitlab.com" || strings.HasSuffix(host, ".gitlab.com"):
		return ProviderGitLab
	case host == "bitbucket.org" || host == "altssh.bitbucket.org":
		return ProviderBitbucket
	case host == "codeberg.org" || strings.Contains(host, "gitea") || strings.Contains(host, "forgejo"):
		return ProviderGitea
	case isAzureHost(host):
		return ProviderAzureDevOps
	case strings.Contains(host, "github"):
		return ProviderGitHub
	case strings.Contains(host, "gitlab"):
		return ProviderGitLab
	}
	if _, ok := parseAzureRemote(address); ok {
		return ProviderAzureDevOps
	}
	return ""
}

// remoteHost is the lower-cased host of a git remote address: a URL
// (https://host/path, ssh://user@host:22/path) or scp-like syntax
// (user@host:path). A local path has no host.
func remoteHost(address string) string {
	address = strings.TrimSpace(address)
	if address == "" {
		return ""
	}
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || u.Scheme == "file" {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	// scp-like: the colon must come before any slash, or it is a path.
	colon := strings.Index(address, ":")
	if colon <= 0 || strings.Contains(address[:colon], "/") {
		return ""
	}
	host := address[:colon]
	if at := strings.LastIndex(host, "@"); at >= 0 {
		host = host[at+1:]
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// RedactURL drops credentials from a URL-form remote address, so it can be
// shown and logged. scp-like addresses carry only a user name and are kept.
func RedactURL(address string) string {
	if !strings.Contains(address, "://") {
		return address
	}
	u, err := url.Parse(address)
	if err != nil {
		return "(unparseable remote address)"
	}
	u.User = nil
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	return u.String()
}

// runCLI runs gh, glab or az in dir with prompts disabled and stdin empty,
// and returns its combined output.
func runCLI(ctx context.Context, p Provider, cli, dir string, args ...string) (string, error) {
	var out bytes.Buffer
	err := runCLIInto(ctx, p, cli, dir, &out, &out, args...)
	return out.String(), err
}

// runCLISplit is runCLI with standard output and standard error kept apart,
// for a CLI whose result is JSON on standard output.
func runCLISplit(ctx context.Context, p Provider, cli, dir string, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	err = runCLIInto(ctx, p, cli, dir, &out, &errOut, args...)
	return out.String(), errOut.String(), err
}

func runCLIInto(ctx context.Context, p Provider, cli, dir string, stdout, stderr *bytes.Buffer, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, cliTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, args...)
	cmd.Env = append(os.Environ(), p.Env()...)
	if err := gitguard.PrepareCLI(ctx, cmd, dir); err != nil {
		return err
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := childproc.Run(cmd)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s %w", p.CLI(), errTimedOut)
	}
	return err
}

var (
	urlPattern  = regexp.MustCompile(`https?://[^\s"'<>]+`)
	ansiPattern = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

// requestURL is the request's URL in gh or glab output: the last URL that
// looks like one of the provider's requests (/pull/ on GitHub,
// /merge_requests/ on GitLab), else the last URL that is not an API endpoint.
// az answers in JSON and is read by createAzurePullRequest instead.
func requestURL(out string, p Provider) string {
	urls := urlPattern.FindAllString(ansiPattern.ReplaceAllString(out, ""), -1)
	marker := "/pull/"
	if p == ProviderGitLab {
		marker = "/merge_requests/"
	}
	fallback := ""
	for i := len(urls) - 1; i >= 0; i-- {
		u := strings.TrimRight(urls[i], ".,)]:;")
		if strings.Contains(u, marker) {
			return u
		}
		if fallback == "" && !strings.Contains(u, "/api/") {
			fallback = u
		}
	}
	return fallback
}

// firstLine is the first non-empty line of out, or err when out is empty.
func firstLine(out string, err error) string {
	for _, line := range strings.Split(ansiPattern.ReplaceAllString(out, ""), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	if err != nil {
		return err.Error()
	}
	return "no output"
}
