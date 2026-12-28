// Package issuetracker talks to the external issue trackers a project can
// mirror its backlog with: GitHub Issues, GitLab issues, Linear and Jira Cloud. Each
// provider is a small HTTP client behind one interface, so the orchestrator's
// sync logic never sees a provider's wire format. The package depends on the
// standard library and internal/model only; it never reads the database and
// never logs a token.
package issuetracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// Providers.
const (
	GitHub = "github"
	GitLab = "gitlab"
	Linear = "linear"
	Jira   = "jira"
)

// Providers lists the supported trackers in the order the UI offers them.
var Providers = []string{GitHub, GitLab, Linear, Jira}

// Errors a client returns, so callers can tell them apart.
var (
	// ErrNotFound: the repository, team or issue does not exist, or the
	// token cannot see it.
	ErrNotFound = errors.New("issuetracker: not found")
	// ErrUnauthorized: the tracker refused the token.
	ErrUnauthorized = errors.New("issuetracker: the tracker refused the token")
	// ErrInvalid: the configuration cannot name a tracker.
	ErrInvalid = errors.New("issuetracker: invalid configuration")
)

const (
	// requestTimeout bounds one HTTP call.
	requestTimeout = 30 * time.Second
	// maxPages bounds one listing, at 100 issues a page.
	maxPages = 20
	// maxResponseBytes bounds one response body.
	maxResponseBytes = 16 << 20
)

// Config names one tracker and how to reach it.
type Config struct {
	Provider string
	// Repo is GitHub's owner/name, GitLab's project path (group/sub/name) or
	// Linear's team key or Jira's project key (ENG).
	Repo string
	// BaseURL is the API root for a self-hosted GitHub or GitLab, a Jira Cloud site,
	// or a test server.
	BaseURL string
	// Token authenticates every call. Never logged.
	Token string
	// HTTPClient is optional; tests pass their own.
	HTTPClient *http.Client
}

// RemoteIssue is one issue as the tracker reports it, normalised across
// providers.
type RemoteIssue struct {
	// ID is the stable id Delta Agent stores: GitHub's issue number, GitLab's
	// iid, Linear's issue UUID or Jira's numeric issue ID.
	ID string
	// Key is what people call it: "#12" or "ENG-42".
	Key    string
	URL    string
	Title  string
	Body   string
	Labels []string
	// Open is false once the issue is closed, completed or cancelled.
	Open bool
	// Status is the Delta Agent status the remote state names exactly: every
	// state for Linear, done or cancelled for a closed GitHub, GitLab or Jira
	// issue, and empty for an open one (open says nothing finer).
	Status model.IssueStatus
	// StatusKey is the coarse state the client compares, as StatusKey
	// computes it for a Delta Agent status.
	StatusKey string
	// Priority is 0-4 like Delta Agent's; only Linear reports one.
	Priority  int
	UpdatedAt time.Time
}

// Fields is an update to push. Nil members are left alone.
type Fields struct {
	Title    *string
	Body     *string
	Labels   *[]string
	Status   *model.IssueStatus
	Priority *int
}

// Empty reports whether the update changes nothing.
func (f Fields) Empty() bool {
	return f.Title == nil && f.Body == nil && f.Labels == nil && f.Status == nil && f.Priority == nil
}

// Client is one tracker.
type Client interface {
	// Provider is github, gitlab, linear or jira.
	Provider() string
	// HasPriority reports whether the tracker keeps a priority Delta Agent
	// mirrors.
	HasPriority() bool
	// StatusKey is the coarse remote state a Delta Agent status maps to, in the
	// same terms as RemoteIssue.StatusKey: two statuses with one key look the
	// same to the tracker.
	StatusKey(ctx context.Context, s model.IssueStatus) (string, error)
	// Check reaches the repository or team, which proves the token works.
	Check(ctx context.Context) error
	// List returns issues updated at or after since; a zero since lists only
	// the open issues.
	List(ctx context.Context, since time.Time) ([]RemoteIssue, error)
	// Get reads one issue by its ID or its Key.
	Get(ctx context.Context, ref string) (*RemoteIssue, error)
	// Create files a new issue.
	Create(ctx context.Context, f Fields) (*RemoteIssue, error)
	// Update changes an issue by its ID.
	Update(ctx context.Context, id string, f Fields) (*RemoteIssue, error)
	// Comments returns the comments updated at or after since on any issue
	// of the repository or team, oldest update first where the tracker can
	// order them. Edits show up again with their new text.
	Comments(ctx context.Context, since time.Time) ([]RemoteComment, error)
	// IssueComments returns every comment on one issue by its ID, oldest
	// first.
	IssueComments(ctx context.Context, issueID string) ([]RemoteComment, error)
	// AddComment posts a comment on an issue by its ID.
	AddComment(ctx context.Context, issueID, body string) (*RemoteComment, error)
}

var (
	githubRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	gitlabRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)+$`)
	linearTeamRE = regexp.MustCompile(`^[A-Za-z0-9]{1,10}$`)
)

// Validate checks a provider and repository and returns them cleaned: the
// repository trimmed of slashes and a ".git" suffix, a Linear key upper-case.
func Validate(provider, repo, baseURL string) (string, string, string, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	repo = strings.Trim(strings.TrimSpace(repo), "/")
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL != "" {
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return "", "", "", fmt.Errorf("%w: base URL must be an http(s) address", ErrInvalid)
		}
	}
	switch provider {
	case GitHub:
		repo = strings.TrimSuffix(repo, ".git")
		if !githubRepoRE.MatchString(repo) {
			return "", "", "", fmt.Errorf("%w: a GitHub repository is owner/name", ErrInvalid)
		}
	case GitLab:
		repo = strings.TrimSuffix(repo, ".git")
		if !gitlabRepoRE.MatchString(repo) {
			return "", "", "", fmt.Errorf("%w: a GitLab project is its path, group/name", ErrInvalid)
		}
	case Jira:
		repo = strings.ToUpper(repo)
		baseURL = strings.ToLower(baseURL)
		if !jiraProjectRE.MatchString(repo) {
			return "", "", "", fmt.Errorf("%w: a Jira project key looks like ENG", ErrInvalid)
		}
		if !jiraSiteRE.MatchString(baseURL) {
			return "", "", "", fmt.Errorf("%w: use the Jira Cloud site URL, such as https://example.atlassian.net", ErrInvalid)
		}
	case Linear:
		if !linearTeamRE.MatchString(repo) {
			return "", "", "", fmt.Errorf("%w: a Linear team is its key, such as ENG", ErrInvalid)
		}
		repo = strings.ToUpper(repo)
	default:
		return "", "", "", fmt.Errorf("%w: provider must be github, gitlab, linear or jira", ErrInvalid)
	}
	return provider, repo, baseURL, nil
}

// New returns the client for cfg.
func New(cfg Config) (Client, error) {
	provider, repo, base, err := Validate(cfg.Provider, cfg.Repo, cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Token) == "" {
		return nil, fmt.Errorf("%w: no token", ErrUnauthorized)
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: requestTimeout}
	}
	h := httpDoer{client: hc, token: strings.TrimSpace(cfg.Token)}
	switch provider {
	case GitHub:
		return &githubClient{h: h, base: githubAPI(base), repo: repo}, nil
	case GitLab:
		return &gitlabClient{h: h, base: gitlabAPI(base), project: repo}, nil
	case Jira:
		return newJira(h, base, repo)
	default:
		if base == "" {
			base = "https://api.linear.app"
		}
		return &linearClient{h: h, endpoint: base + "/graphql", teamKey: repo}, nil
	}
}

// CLIHost is the host whose gh or glab login can lend a token when the
// project names no secret: github.com or gitlab.com, or a self-hosted base
// URL's host. Linear and Jira return "".
func CLIHost(provider, baseURL string) string {
	host := ""
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil {
		host = u.Host
	}
	switch provider {
	case GitHub:
		if host == "" || host == "api.github.com" {
			return "github.com"
		}
		return host
	case GitLab:
		if host == "" {
			return "gitlab.com"
		}
		return host
	}
	return ""
}

// --- HTTP ------------------------------------------------------------------------

type httpDoer struct {
	client *http.Client
	token  string
}

// do sends one JSON request with auth applied by setAuth and decodes the
// response into out. It returns the response headers for paging.
func (h httpDoer) do(ctx context.Context, method, rawURL string, setAuth func(*http.Request), body, out any) (http.Header, error) {
	status, header, data, err := h.send(ctx, method, rawURL, setAuth, body)
	if err != nil {
		return nil, err
	}
	if err := statusErr(method, rawURL, status, data); err != nil {
		return nil, err
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, fmt.Errorf("issuetracker: decode %s: %w", redactURL(rawURL), err)
		}
	}
	return header, nil
}

// statusErr maps an HTTP status to the package's errors; nil below 300.
func statusErr(method, rawURL string, status int, data []byte) error {
	switch {
	case status == http.StatusUnauthorized:
		return ErrUnauthorized
	case status == http.StatusNotFound || status == http.StatusGone:
		return ErrNotFound
	case status == http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrUnauthorized, apiMessage(data, http.StatusText(status)))
	case status >= 300:
		return fmt.Errorf("issuetracker: %s %s: %s", method, redactURL(rawURL), apiMessage(data, fmt.Sprintf("%d %s", status, http.StatusText(status))))
	}
	return nil
}

// send performs one JSON request and returns the status and body unmapped.
func (h httpDoer) send(ctx context.Context, method, rawURL string, setAuth func(*http.Request), body any) (int, http.Header, []byte, error) {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, err
		}
		reader = bytes.NewReader(buf)
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", "platform-issue-sync")
	setAuth(req)
	resp, err := h.client.Do(req)
	if err != nil {
		// The URL holds no secret, but the transport error may echo it; keep
		// only the operation.
		return 0, nil, nil, fmt.Errorf("%s %s: %w", method, redactURL(rawURL), unwrapURLError(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, resp.Header, data, nil
}

// apiMessage pulls a short message out of an error response.
func apiMessage(data []byte, status string) string {
	var m struct {
		Message any    `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(data, &m) == nil {
		switch v := m.Message.(type) {
		case string:
			if v != "" {
				return clip(v, 300)
			}
		case nil:
		default:
			if b, err := json.Marshal(v); err == nil {
				return clip(string(b), 300)
			}
		}
		if m.Error != "" {
			return clip(m.Error, 300)
		}
	}
	return status
}

func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "request"
	}
	u.RawQuery = ""
	u.User = nil
	return u.String()
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
