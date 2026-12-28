package issuetracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

var (
	jiraProjectRE = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)
	jiraSiteRE    = regexp.MustCompile(`^https://[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.atlassian\.net$`)
	jiraIDRE      = regexp.MustCompile(`^[1-9][0-9]*$`)
	errJiraData   = errors.New("issuetracker: invalid Jira response")
	errJiraPages  = errors.New("issuetracker: Jira page limit reached")
)

// jiraClient speaks Jira Cloud REST v3 on one site, scoped to one project.
// Jira's issue and comment endpoints are site-wide, even for numeric IDs.
type jiraClient struct {
	h             httpDoer
	site, project string
}

func newJira(h httpDoer, site, project string) (*jiraClient, error) {
	email, token, _ := strings.Cut(h.token, ":")
	if !strings.Contains(email, "@") || token == "" || strings.ContainsAny(h.token, " \r\n\t") {
		return nil, fmt.Errorf("%w: the Jira secret must contain email:API_TOKEN", ErrInvalid)
	}
	client := *h.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	h.client = &client
	return &jiraClient{h: h, site: site, project: project}, nil
}

func (c *jiraClient) Provider() string  { return Jira }
func (c *jiraClient) HasPriority() bool { return false }
func (c *jiraClient) StatusKey(_ context.Context, s model.IssueStatus) (string, error) {
	if s.Closed() {
		return "closed", nil
	}
	return "open", nil
}

// Jira's error messages can echo input. Only report the operation and status,
// since errors reach last_error, the API and the log.
func (c *jiraClient) do(ctx context.Context, method, path string, body, out any) error {
	status, _, data, err := c.h.send(ctx, method, c.site+"/rest/api/3"+path, func(r *http.Request) {
		email, token, _ := strings.Cut(c.h.token, ":")
		r.SetBasicAuth(email, token)
	}, body)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("issuetracker: Jira request failed")
	}
	if status >= 300 {
		return statusErr(method, "Jira"+path, status, nil)
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return errJiraData
	}
	return nil
}

func (c *jiraClient) Check(ctx context.Context) error {
	// A public project may be visible even when the credentials don't work.
	if err := c.do(ctx, http.MethodGet, "/myself", nil, nil); err != nil {
		return err
	}
	var project struct{ Key string }
	if err := c.do(ctx, http.MethodGet, "/project/"+c.project, nil, &project); err != nil {
		return err
	}
	if project.Key != c.project {
		return ErrNotFound
	}
	return nil
}

type jiraStatus struct{ StatusCategory struct{ Key string } }
type jiraIssue struct {
	ID, Key string
	Fields  struct {
		Project          struct{ Key string }
		Summary, Updated string
		Description      *jiraNode
		Labels           []string
		Status           jiraStatus
	}
}

func jiraTime(s string) time.Time {
	t, err := time.Parse("2006-01-02T15:04:05-0700", s)
	if err != nil {
		return parseTime(s)
	}
	return t.UTC()
}

func (c *jiraClient) validKey(key string) bool {
	n, ok := strings.CutPrefix(key, c.project+"-")
	return ok && jiraIDRE.MatchString(n)
}

func (c *jiraClient) remote(i jiraIssue) (RemoteIssue, error) {
	f := i.Fields
	if !jiraIDRE.MatchString(i.ID) || i.Key == "" || f.Project.Key == "" {
		return RemoteIssue{}, errJiraData
	}
	if f.Project.Key != c.project || !c.validKey(i.Key) {
		return RemoteIssue{}, ErrNotFound
	}
	r := RemoteIssue{ID: i.ID, Key: i.Key, URL: c.site + "/browse/" + i.Key, Title: f.Summary, Body: f.Description.plain(), Labels: f.Labels, UpdatedAt: jiraTime(f.Updated)}
	if r.UpdatedAt.IsZero() || r.Title == "" {
		return RemoteIssue{}, errJiraData
	}
	switch f.Status.StatusCategory.Key {
	case "done":
		r.Status, r.StatusKey = model.IssueDone, "closed"
	case "new", "indeterminate":
		r.Open, r.StatusKey = true, "open"
	default:
		return RemoteIssue{}, errJiraData
	}
	return r, nil
}

const jiraFields = "project,summary,description,labels,status,updated"

func (c *jiraClient) List(ctx context.Context, since time.Time) ([]RemoteIssue, error) {
	filter := "statusCategory != Done"
	if !since.IsZero() {
		// JQL interprets absolute dates in the account's timezone. Use a
		// relative minute with overlap and compare the precise instants below.
		minutes := max(1, int(time.Since(since)/time.Minute)+2)
		filter = fmt.Sprintf(`updated >= "-%dm"`, minutes)
	}
	body := map[string]any{
		"jql":    fmt.Sprintf(`project = "%s" AND %s ORDER BY updated ASC, key ASC`, c.project, filter),
		"fields": strings.Split(jiraFields, ","), "maxResults": 100,
	}
	var out []RemoteIssue
	for range maxPages {
		var page struct {
			Issues        []jiraIssue
			NextPageToken string
			IsLast        *bool
		}
		if err := c.do(ctx, http.MethodPost, "/search/jql", body, &page); err != nil {
			return nil, err
		}
		if page.Issues == nil {
			return nil, errJiraData
		}
		for _, i := range page.Issues {
			r, err := c.remote(i)
			if err != nil {
				return nil, err
			}
			if (since.IsZero() && r.Open) || (!since.IsZero() && !r.UpdatedAt.Before(since)) {
				out = append(out, r)
			}
		}
		if page.NextPageToken == "" {
			if page.IsLast != nil && !*page.IsLast {
				return nil, errJiraData
			}
			return out, nil
		}
		if page.NextPageToken == body["nextPageToken"] {
			return nil, errJiraData
		}
		body["nextPageToken"] = page.NextPageToken
	}
	return nil, errJiraPages
}

func (c *jiraClient) Get(ctx context.Context, ref string) (*RemoteIssue, error) {
	ref = strings.ToUpper(strings.TrimSpace(ref))
	if !c.validKey(ref) && !jiraIDRE.MatchString(ref) {
		return nil, fmt.Errorf("%w: use an issue key from the configured Jira project or a numeric ID", ErrInvalid)
	}
	var i jiraIssue
	if err := c.do(ctx, http.MethodGet, "/issue/"+ref+"?fields="+jiraFields, nil, &i); err != nil {
		return nil, err
	}
	r, err := c.remote(i)
	if err != nil {
		return nil, err
	}
	if jiraIDRE.MatchString(ref) && ref != r.ID {
		return nil, ErrNotFound
	}
	return &r, nil
}

func jiraPayload(f Fields) map[string]any {
	fields := map[string]any{}
	if f.Title != nil {
		fields["summary"] = *f.Title
	}
	if f.Body != nil {
		fields["description"] = nil
		if *f.Body != "" {
			fields["description"] = jiraDoc(*f.Body)
		}
	}
	if f.Labels != nil {
		fields["labels"] = append([]string{}, (*f.Labels)...)
	}
	return fields
}

func (c *jiraClient) Create(ctx context.Context, f Fields) (*RemoteIssue, error) {
	fields := jiraPayload(f)
	fields["project"] = map[string]string{"key": c.project}
	fields["issuetype"] = map[string]string{"name": "Task"}
	var created struct{ ID, Key string }
	if err := c.do(ctx, http.MethodPost, "/issue", map[string]any{"fields": fields}, &created); err != nil {
		return nil, err
	}
	if !jiraIDRE.MatchString(created.ID) || !c.validKey(created.Key) {
		return nil, errJiraData
	}
	// Jira returns only the new identity. A failed follow-up read must not
	// cause the queue to create a second issue on retry.
	r := &RemoteIssue{ID: created.ID, Key: created.Key, URL: c.site + "/browse/" + created.Key, Open: true, StatusKey: "open"}
	if f.Title != nil {
		r.Title = *f.Title
	}
	if f.Body != nil {
		r.Body = *f.Body
	}
	if f.Labels != nil {
		r.Labels = *f.Labels
	}
	if f.Status != nil && f.Status.Closed() {
		return c.Update(ctx, r.ID, Fields{Status: f.Status})
	}
	return r, nil
}

func (c *jiraClient) Update(ctx context.Context, id string, f Fields) (*RemoteIssue, error) {
	r, err := c.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	path := "/issue/" + r.ID
	if fields := jiraPayload(f); len(fields) > 0 {
		if err := c.do(ctx, http.MethodPut, path, map[string]any{"fields": fields}, nil); err != nil {
			return nil, err
		}
	}
	if f.Status != nil && r.Open == f.Status.Closed() {
		if err := c.transition(ctx, path, f.Status.Closed()); err != nil {
			return nil, err
		}
	}
	return c.Get(ctx, r.ID)
}

func (c *jiraClient) transition(ctx context.Context, path string, closeIssue bool) error {
	var result struct {
		Transitions []struct {
			ID string
			To jiraStatus
		}
	}
	path += "/transitions"
	if err := c.do(ctx, http.MethodGet, path, nil, &result); err != nil {
		return err
	}
	for _, tr := range result.Transitions {
		key := tr.To.StatusCategory.Key
		if (closeIssue && key == "done") || (!closeIssue && (key == "new" || key == "indeterminate")) {
			return c.do(ctx, http.MethodPost, path, map[string]any{"transition": map[string]string{"id": tr.ID}}, nil)
		}
	}
	return errors.New("issuetracker: Jira workflow has no direct transition to the requested status")
}
