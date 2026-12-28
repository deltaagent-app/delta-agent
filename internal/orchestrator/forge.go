package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/worktree"
)

var ErrForgeConnection = errors.New("no usable forge API connection")

// forgeAPI never crosses the runner boundary. Only an enabled connection can
// choose the credential destination. Neither git nor a response can change it.
type forgeAPI struct {
	client                 http.Client
	provider               worktree.Provider
	repos                  worktree.RequestRepos
	endpoint, token, email string
	connectionVersion      string
}

func (o *Orchestrator) forgeAPI(ctx context.Context, d worktree.RequestDestination, p worktree.Provider, projectID string) (*forgeAPI, error) {
	repos, err := d.Repos(p)
	if err != nil {
		return nil, err
	}
	missing := fmt.Errorf("%w: enable a matching %s API connection for this project in Settings", ErrForgeConnection, p.Label())
	if !o.moduleOn(ctx, projectID, modules.Connections) {
		return nil, missing
	}
	conns, err := o.projectConnections(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var found *forgeAPI
	for _, c := range conns {
		if c.Kind != model.ConnectionAPI || c.Locked || c.Unreadable {
			continue
		}
		u, err := url.Parse(c.URL)
		if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			continue
		}
		path := strings.TrimSuffix(u.EscapedPath(), "/")
		f := &forgeAPI{provider: p, repos: repos, connectionVersion: c.ID + "/" + c.UpdatedAt.String()}
		switch p {
		case worktree.ProviderGitea:
			if !strings.EqualFold(u.Host, repos.Host) || (path != "" && path != "/api/v1") {
				continue
			}
			f.endpoint = "https://" + u.Host + "/api/v1/repos/" + repos.Target
			f.token = c.Env["GITEA_TOKEN"]
			if f.token == "" {
				f.token = c.Env["FORGEJO_TOKEN"]
			}
		case worktree.ProviderBitbucket:
			if !strings.EqualFold(u.Host, "api.bitbucket.org") || (path != "" && path != "/2.0") {
				continue
			}
			f.endpoint = "https://api.bitbucket.org/2.0/repositories/" + repos.Target
			f.email = c.Env["BITBUCKET_EMAIL"]
			if f.email == "" || strings.Contains(f.email, ":") {
				continue
			}
			f.token = c.Env["BITBUCKET_API_TOKEN"]
		}
		if strings.TrimSpace(f.token) == "" || strings.ContainsAny(f.token, "\r\n") {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("%w: multiple connections match this forge", ErrForgeConnection)
		}
		found = f
	}
	if found == nil {
		return nil, missing
	}
	found.client = http.Client{
		Timeout:       20 * time.Second,
		Transport:     OutboundTransport{Offline: o.Offline, Base: o.forgeTransport},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return found, nil
}

// call limits replies and deliberately omits response text, URLs and transport
// errors from user-facing errors. A provider can echo credentials in any of them.
func (f *forgeAPI) call(ctx context.Context, suffix string, payload, result any) (int, error) {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return 0, worktree.ErrPRFailed
		}
		method, body = http.MethodPost, bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, f.endpoint+suffix, body)
	if err != nil {
		return 0, worktree.ErrPRFailed
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if f.provider == worktree.ProviderBitbucket {
		req.SetBasicAuth(f.email, f.token)
	} else {
		req.Header.Set("Authorization", "token "+f.token)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		if errors.Is(err, ErrOffline) {
			return 0, ErrOffline
		}
		return 0, fmt.Errorf("%w: could not reach %s", worktree.ErrPRFailed, f.provider.Label())
	}
	defer resp.Body.Close()
	code := resp.StatusCode
	if code == 401 || code == 403 {
		return code, fmt.Errorf("%w: check %s access and token permissions", ErrForgeConnection, f.provider.Label())
	}
	if code < 200 || code >= 300 {
		return code, fmt.Errorf("%w: %s returned HTTP %d", worktree.ErrPRFailed, f.provider.Label(), code)
	}
	const limit = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, result) != nil {
		return code, fmt.Errorf("%w: invalid %s reply", worktree.ErrPRFailed, f.provider.Label())
	}
	return code, nil
}

// Check repository access before pushing and resolve the remote default
// (which may differ from the local checkout's main branch).
func (f *forgeAPI) prepare(ctx context.Context, base string) (string, error) {
	var repo struct {
		FullName string                `json:"full_name"`
		Default  string                `json:"default_branch"`
		Main     struct{ Name string } `json:"mainbranch"`
	}
	if _, err := f.call(ctx, "", nil, &repo); err != nil {
		return "", err
	}
	if !strings.EqualFold(repo.FullName, f.repos.Target) {
		return "", fmt.Errorf("%w: unexpected repository", worktree.ErrPRFailed)
	}
	if base != "" && base != "HEAD" {
		return base, nil
	}
	if f.provider == worktree.ProviderBitbucket {
		repo.Default = repo.Main.Name
	}
	if repo.Default == "" {
		return "", fmt.Errorf("%w: missing default branch", worktree.ErrPRFailed)
	}
	return repo.Default, nil
}

type forgeBranch struct {
	Ref  string `json:"ref"`
	Repo struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
	Branch     struct{ Name string } `json:"branch"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

type forgePull struct {
	Number, ID                      int
	State, Title                    string
	Draft                           bool
	Head, Base, Source, Destination forgeBranch
}

func (f *forgeAPI) open(ctx context.Context, in worktree.PullRequestInput, base string) (string, bool, error) {
	var payload any
	path := "/pulls"
	bitbucket := f.provider == worktree.ProviderBitbucket
	if bitbucket {
		path = "/pullrequests"
		side := func(repo, branch string) any {
			return map[string]any{"branch": map[string]string{"name": branch}, "repository": map[string]string{"full_name": repo}}
		}
		fields := map[string]any{"title": in.Title, "description": in.Body, "source": side(f.repos.Source, in.Branch), "destination": side(f.repos.Target, base)}
		if in.Draft {
			fields["draft"] = true
		}
		payload = fields
	} else {
		title := in.Title
		if in.Draft && !giteaDraft(title) {
			title = giteaDraftPrefix + title
		}
		payload = map[string]string{"title": title, "body": in.Body, "base": base, "head": f.repos.Head(in.Branch)}
	}
	var pr forgePull
	code, err := f.call(ctx, path, payload, &pr)
	existing := false
	if err != nil {
		if code != 409 && code != 422 && code != 400 {
			return "", false, err
		}
		// A conflict alone does not identify a request. Never take a URL from
		// error text, or a request for the same branch name in another fork.
		found, lookupErr := f.existing(ctx, path, in.Branch, base)
		if lookupErr != nil {
			return "", false, lookupErr
		}
		if found == nil {
			return "", false, err
		}
		pr, existing = *found, true
	}
	link, err := f.link(pr)
	return link, existing, err
}

// link is the page of a request. An address in a reply is never taken over.
func (f *forgeAPI) link(pr forgePull) (string, error) {
	n, web := pr.Number, "/pulls/"
	if f.provider == worktree.ProviderBitbucket {
		n, web = pr.ID, "/pull-requests/"
	}
	if n <= 0 {
		return "", fmt.Errorf("%w: missing request number", worktree.ErrPRFailed)
	}
	return fmt.Sprintf("https://%s/%s%s%d", f.repos.Host, f.repos.Target, web, n), nil
}

// A Gitea or Forgejo request is a draft by the start of its title: these are
// the prefixes a server has unless its admin chose others.
const giteaDraftPrefix = "WIP: "

func giteaDraft(title string) bool {
	title = strings.ToUpper(strings.TrimSpace(title))
	return strings.HasPrefix(title, "WIP:") || strings.HasPrefix(title, "[WIP]")
}

// openOf is the request that is open for a branch, whatever branch it goes
// into, nil when there is none.
func (f *forgeAPI) openOf(ctx context.Context, branch string) (*worktree.OpenRequest, error) {
	path := "/pulls"
	if f.provider == worktree.ProviderBitbucket {
		path = "/pullrequests"
	}
	pr, err := f.existing(ctx, path, branch, "")
	if err != nil || pr == nil {
		return nil, err
	}
	link, err := f.link(*pr)
	if err != nil {
		return nil, err
	}
	if f.provider == worktree.ProviderBitbucket {
		return &worktree.OpenRequest{URL: link, Base: pr.Destination.Branch.Name, Draft: pr.Draft}, nil
	}
	return &worktree.OpenRequest{URL: link, Base: pr.Base.Ref, Draft: pr.Draft || giteaDraft(pr.Title)}, nil
}

// existing finds the open request of a branch into base, or into any branch
// when that is empty.
func (f *forgeAPI) existing(ctx context.Context, path, branch, base string) (*forgePull, error) {
	// Rebuild every page on the pinned endpoint instead of following next links.
	for page := 1; page <= 10; page++ {
		if f.provider == worktree.ProviderBitbucket {
			var list struct {
				Values []forgePull
				Next   string
			}
			q := url.Values{"state": {"OPEN"}, "q": {fmt.Sprintf("source.branch.name = %q", branch)}}
			if _, err := f.call(ctx, fmt.Sprintf("%s?%s&page=%d", path, q.Encode(), page), nil, &list); err != nil {
				return nil, err
			}
			for _, pr := range list.Values {
				if pr.State == "OPEN" && pr.Source.Branch.Name == branch && (base == "" || pr.Destination.Branch.Name == base) && strings.EqualFold(pr.Source.Repository.FullName, f.repos.Source) {
					return &pr, nil
				}
			}
			if list.Next == "" {
				break
			}
		} else {
			var list []forgePull
			if _, err := f.call(ctx, fmt.Sprintf("%s?state=open&limit=50&page=%d", path, page), nil, &list); err != nil {
				return nil, err
			}
			for _, pr := range list {
				if pr.State == "open" && pr.Head.Ref == branch && (base == "" || pr.Base.Ref == base) && strings.EqualFold(pr.Head.Repo.FullName, f.repos.Source) {
					return &pr, nil
				}
			}
			if len(list) < 50 {
				break
			}
		}
	}
	return nil, nil
}
