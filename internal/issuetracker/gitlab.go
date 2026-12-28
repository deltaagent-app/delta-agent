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

// gitlabClient speaks the GitLab REST API v4 for one project.
type gitlabClient struct {
	h       httpDoer
	base    string
	project string
}

// gitlabAPI is the v4 root of gitlab.com or a self-hosted instance.
func gitlabAPI(base string) string {
	if base == "" {
		base = "https://gitlab.com"
	}
	if strings.HasSuffix(base, "/api/v4") {
		return base
	}
	return base + "/api/v4"
}

type gitlabIssue struct {
	IID         int      `json:"iid"`
	WebURL      string   `json:"web_url"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	State       string   `json:"state"`
	Labels      []string `json:"labels"`
	UpdatedAt   string   `json:"updated_at"`
}

func (c *gitlabClient) Provider() string  { return GitLab }
func (c *gitlabClient) HasPriority() bool { return false }

// auth sends the token as a bearer: GitLab accepts personal, project and
// OAuth tokens (glab's login) that way.
func (c *gitlabClient) auth(r *http.Request) {
	r.Header.Set("Authorization", "Bearer "+c.h.token)
}

func (c *gitlabClient) url(path string) string {
	return c.base + "/projects/" + url.PathEscape(c.project) + path
}

// StatusKey: GitLab knows opened and closed only.
func (c *gitlabClient) StatusKey(_ context.Context, s model.IssueStatus) (string, error) {
	if s.Closed() {
		return "closed", nil
	}
	return "opened", nil
}

func (c *gitlabClient) Check(ctx context.Context) error {
	_, err := c.h.do(ctx, http.MethodGet, c.url(""), c.auth, nil, nil)
	return err
}

func (c *gitlabClient) List(ctx context.Context, since time.Time) ([]RemoteIssue, error) {
	q := url.Values{"per_page": {"100"}, "order_by": {"updated_at"}, "sort": {"asc"}}
	if since.IsZero() {
		q.Set("state", "opened")
	} else {
		q.Set("updated_after", since.UTC().Format(time.RFC3339))
	}
	var out []RemoteIssue
	for page := 1; page <= maxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var batch []gitlabIssue
		if _, err := c.h.do(ctx, http.MethodGet, c.url("/issues?"+q.Encode()), c.auth, nil, &batch); err != nil {
			return nil, err
		}
		for _, gi := range batch {
			out = append(out, gi.remote())
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

func (c *gitlabClient) Get(ctx context.Context, ref string) (*RemoteIssue, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(ref), "#"))
	if err != nil || n <= 0 {
		return nil, fmt.Errorf("%w: a GitLab issue is its number, such as #12", ErrInvalid)
	}
	var gi gitlabIssue
	if _, err := c.h.do(ctx, http.MethodGet, c.url("/issues/"+strconv.Itoa(n)), c.auth, nil, &gi); err != nil {
		return nil, err
	}
	r := gi.remote()
	return &r, nil
}

func (c *gitlabClient) Create(ctx context.Context, f Fields) (*RemoteIssue, error) {
	body := c.payload(f, true)
	var gi gitlabIssue
	if _, err := c.h.do(ctx, http.MethodPost, c.url("/issues"), c.auth, body, &gi); err != nil {
		return nil, err
	}
	r := gi.remote()
	if f.Status != nil && f.Status.Closed() {
		return c.Update(ctx, r.ID, Fields{Status: f.Status})
	}
	return &r, nil
}

func (c *gitlabClient) Update(ctx context.Context, id string, f Fields) (*RemoteIssue, error) {
	var gi gitlabIssue
	if _, err := c.h.do(ctx, http.MethodPut, c.url("/issues/"+url.PathEscape(id)), c.auth, c.payload(f, false), &gi); err != nil {
		return nil, err
	}
	r := gi.remote()
	return &r, nil
}

func (c *gitlabClient) payload(f Fields, creating bool) map[string]any {
	body := map[string]any{}
	if f.Title != nil {
		body["title"] = *f.Title
	}
	if f.Body != nil {
		body["description"] = *f.Body
	}
	if f.Labels != nil {
		// GitLab takes a comma-separated list; "" clears them.
		body["labels"] = strings.Join(*f.Labels, ",")
	}
	if f.Status != nil && !creating {
		if f.Status.Closed() {
			body["state_event"] = "close"
		} else {
			body["state_event"] = "reopen"
		}
	}
	return body
}

func (gi gitlabIssue) remote() RemoteIssue {
	r := RemoteIssue{
		ID:        strconv.Itoa(gi.IID),
		Key:       "#" + strconv.Itoa(gi.IID),
		URL:       gi.WebURL,
		Title:     gi.Title,
		Body:      gi.Description,
		Labels:    append([]string{}, gi.Labels...),
		Open:      gi.State != "closed",
		UpdatedAt: parseTime(gi.UpdatedAt),
		StatusKey: "opened",
	}
	if !r.Open {
		r.Status = model.IssueDone
		r.StatusKey = "closed"
	}
	return r
}
