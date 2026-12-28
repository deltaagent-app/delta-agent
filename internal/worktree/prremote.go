package worktree

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// RequestDestination is safe to show in the dialog and send to a runner.
// RemoteURL identifies the source forge repository even for a filesystem
// mirror. PushURL is the actual address Git resolved, with secrets removed.
type RequestDestination struct {
	Remote       string `json:"remote,omitempty"`
	RemoteURL    string `json:"remote_url,omitempty"`
	PushURL      string `json:"push_url,omitempty"`
	PushID       string `json:"push_id,omitempty"`
	TargetRemote string `json:"target_remote,omitempty"`
	TargetURL    string `json:"target_url,omitempty"`
}

// Only the repository machine sees unredacted push URLs. Bind the preview
// to the exact bytes (including e.g. the SSH user) without publishing a
// guessable digest of credentials. A restart invalidates old previews.
var pushKey = []byte(rand.Text())

func pushID(address string) string {
	mac := hmac.New(sha256.New, pushKey)
	mac.Write([]byte(address))
	return hex.EncodeToString(mac.Sum(nil))
}

func configuredRemote(ctx context.Context, root, key string) string {
	out, err := git(ctx, root, "config", "--get", key)
	if r := strings.TrimSpace(out); err == nil && r != "." {
		return r
	}
	return ""
}

func requestDestination(ctx context.Context, root, branch, base string) (RequestDestination, error) {
	var d RequestDestination
	remote, err := pushRemote(ctx, root, branch, base)
	if err != nil {
		return d, err
	}
	push, err := pushAddress(ctx, root, remote)
	if err != nil {
		return d, err
	}
	d.PushURL, d.PushID = RedactURL(push), pushID(push)
	fetch, err := git(ctx, root, "remote", "get-url", "--", remote)
	if err != nil {
		return d, ErrNoRemote
	}
	fetch = trimNL(fetch)
	// A filesystem mirror has no forge identity. Its named fetch URL does.
	if remoteHost(push) == "" {
		push = fetch
	}
	target := remote
	if base == "" {
		base, _ = DefaultBranch(ctx, root)
	}
	if base != "" {
		if r := configuredRemote(ctx, root, "branch."+base+".remote"); r != "" {
			target = r
		}
	}
	if target != remote {
		fetch, err = git(ctx, root, "remote", "get-url", "--", target)
		if err != nil {
			return d, fmt.Errorf("%w: check the base branch's upstream", ErrNoRemote)
		}
		fetch = trimNL(fetch)
	}
	if remoteHost(fetch) == "" && target == remote {
		fetch = push
	}
	if DetectProvider(push) == ProviderAzureDevOps {
		target, fetch = remote, push
	}
	d.Remote, d.RemoteURL = remote, RedactURL(push)
	d.TargetRemote, d.TargetURL = target, RedactURL(fetch)
	return d, nil
}

func pushAddress(ctx context.Context, root, remote string) (string, error) {
	// get-url applies insteadOf and pushInsteadOf. Remove only Git's line
	// terminator so even an empty second address fails closed.
	push, err := git(ctx, root, "remote", "get-url", "--push", "--all", "--", remote)
	push = strings.TrimSuffix(push, "\n")
	if err != nil || push == "" || strings.ContainsAny(push, "\r\n") {
		return "", fmt.Errorf("%w: configure one push address for the remote", ErrNoRemote)
	}
	return push, nil
}

// RequestRepos identifies both sides on the same forge. Paths contain only
// repository components, never URL credentials, query strings or flags.
type RequestRepos struct {
	Host, Source, Target string
}

var repoPart = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func requestRepo(address string) (host, path string) {
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "ssh" && u.Scheme != "git") {
			return "", ""
		}
		host = strings.ToLower(u.Host)
		if u.Scheme == "ssh" || u.Scheme == "git" {
			host = strings.ToLower(u.Hostname())
		}
		path = u.EscapedPath()
	} else {
		host = remoteHost(address)
		_, path, _ = strings.Cut(address, ":")
	}
	switch host {
	case "ssh.github.com":
		host = "github.com"
	case "altssh.bitbucket.org":
		host = "bitbucket.org"
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if !strings.Contains(path, "/") {
		return "", ""
	}
	for _, part := range strings.Split(path, "/") {
		if !repoPart.MatchString(part) {
			return "", ""
		}
	}
	return host, path
}

func (d RequestDestination) Repos(p Provider) (RequestRepos, error) {
	sh, source := requestRepo(d.RemoteURL)
	th, target := requestRepo(d.TargetURL)
	if sh == "" || sh != th || (p != ProviderGitLab && (strings.Count(source, "/") != 1 || strings.Count(target, "/") != 1)) ||
		(p == ProviderBitbucket && th != "bitbucket.org") {
		return RequestRepos{}, fmt.Errorf("%w: use repository URLs on the same %s host", ErrProviderUnknown, p.Label())
	}
	if (p == ProviderGitHub || p == ProviderGitea) && source != target && strings.Split(source, "/")[0] == strings.Split(target, "/")[0] {
		return RequestRepos{}, fmt.Errorf("%w: a fork must name a different owner", ErrProviderUnknown)
	}
	return RequestRepos{th, source, target}, nil
}

func (r RequestRepos) Head(branch string) string {
	if r.Source != r.Target {
		return strings.Split(r.Source, "/")[0] + ":" + branch
	}
	return branch
}
