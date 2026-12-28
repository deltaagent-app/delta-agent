package issuetracker

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// githubClient speaks the GitHub REST API (v2022-11-28) for one repository.
type githubClient struct {
	h    httpDoer
	base string
	repo string
}

// githubAPI is the REST root: api.github.com, or /api/v3 on an Enterprise
// host given without a path.
func githubAPI(base string) string {
	if base == "" {
		return "https://api.github.com"
	}
	if u, err := url.Parse(base); err == nil && u.Host != "api.github.com" && (u.Path == "" || u.Path == "/") {
		return base + "/api/v3"
	}
	return base
}

type githubIssue struct {
	Number      int    `json:"number"`
	HTMLURL     string `json:"html_url"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	State       string `json:"state"`
	StateReason string `json:"state_reason"`
	UpdatedAt   string `json:"updated_at"`
	Labels      []struct {
		Name string `json:"name"`
	} `json:"labels"`
	PullRequest *struct{} `json:"pull_request"`
}

func (c *githubClient) Provider() string  { return GitHub }
func (c *githubClient) HasPriority() bool { return false }

func (c *githubClient) auth(r *http.Request) {
	r.Header.Set("Authorization", "Bearer "+c.h.token)
	r.Header.Set("Accept", "application/vnd.github+json")
	r.Header.Set("X-GitHub-Api-Version", "2022-11-28")
}

func (c *githubClient) url(path string) string {
	return c.base + "/repos/" + c.repo + path
}

// StatusKey: GitHub knows open, closed as completed, and closed as not
// planned.
func (c *githubClient) StatusKey(_ context.Context, s model.IssueStatus) (string, error) {
	return githubKey(s), nil
}

func githubKey(s model.IssueStatus) string {
	switch s {
	case model.IssueDone:
		return "done"
	case model.IssueCancelled:
		return "cancelled"
	}
	return "open"
}

func (c *githubClient) Check(ctx context.Context) error {
	_, err := c.h.do(ctx, http.MethodGet, c.base+"/repos/"+c.repo, c.auth, nil, nil)
	return err
}

func (c *githubClient) List(ctx context.Context, since time.Time) ([]RemoteIssue, error) {
	q := url.Values{"per_page": {"100"}, "sort": {"updated"}, "direction": {"asc"}}
	if since.IsZero() {
		q.Set("state", "open")
	} else {
		q.Set("state", "all")
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	var out []RemoteIssue
	for page := 1; page <= maxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var batch []githubIssue
		if _, err := c.h.do(ctx, http.MethodGet, c.url("/issues?"+q.Encode()), c.auth, nil, &batch); err != nil {
			return nil, err
		}
		for _, gi := range batch {
			if gi.PullRequest != nil {
				continue // the issues endpoint lists pull requests too
			}
			out = append(out, gi.remote())
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

func (c *githubClient) Get(ctx context.Context, ref string) (*RemoteIssue, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(ref), "#"))
	if err != nil || n <= 0 {
		return nil, fmt.Errorf("%w: a GitHub issue is its number, such as #12", ErrInvalid)
	}
	var gi githubIssue
	if _, err := c.h.do(ctx, http.MethodGet, c.url("/issues/"+strconv.Itoa(n)), c.auth, nil, &gi); err != nil {
		return nil, err
	}
	if gi.PullRequest != nil {
		return nil, fmt.Errorf("%w: #%d is a pull request", ErrInvalid, n)
	}
	r := gi.remote()
	return &r, nil
}

func (c *githubClient) Create(ctx context.Context, f Fields) (*RemoteIssue, error) {
	body := c.payload(f)
	var gi githubIssue
	if _, err := c.h.do(ctx, http.MethodPost, c.url("/issues"), c.auth, body, &gi); err != nil {
		return nil, err
	}
	r := gi.remote()
	// A new issue is always open; close it in a second call when asked.
	if f.Status != nil && f.Status.Closed() {
		return c.Update(ctx, r.ID, Fields{Status: f.Status})
	}
	return &r, nil
}

func (c *githubClient) Update(ctx context.Context, id string, f Fields) (*RemoteIssue, error) {
	var gi githubIssue
	if _, err := c.h.do(ctx, http.MethodPatch, c.url("/issues/"+url.PathEscape(id)), c.auth, c.payload(f), &gi); err != nil {
		return nil, err
	}
	r := gi.remote()
	return &r, nil
}

func (c *githubClient) payload(f Fields) map[string]any {
	body := map[string]any{}
	if f.Title != nil {
		body["title"] = *f.Title
	}
	if f.Body != nil {
		body["body"] = *f.Body
	}
	if f.Labels != nil {
		labels := *f.Labels
		if labels == nil {
			labels = []string{}
		}
		body["labels"] = labels
	}
	if f.Status != nil {
		switch *f.Status {
		case model.IssueDone:
			body["state"], body["state_reason"] = "closed", "completed"
		case model.IssueCancelled:
			body["state"], body["state_reason"] = "closed", "not_planned"
		default:
			body["state"] = "open"
		}
	}
	return body
}

func (gi githubIssue) remote() RemoteIssue {
	r := RemoteIssue{
		ID:        strconv.Itoa(gi.Number),
		Key:       "#" + strconv.Itoa(gi.Number),
		URL:       gi.HTMLURL,
		Title:     gi.Title,
		Body:      gi.Body,
		Labels:    []string{},
		Open:      gi.State != "closed",
		UpdatedAt: parseTime(gi.UpdatedAt),
	}
	for _, l := range gi.Labels {
		r.Labels = append(r.Labels, l.Name)
	}
	if !r.Open {
		r.Status = model.IssueDone
		if gi.StateReason == "not_planned" {
			r.Status = model.IssueCancelled
		}
	}
	r.StatusKey = githubKey(r.Status)
	return r
}
