package issuetracker

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RemoteComment is one comment on a tracker issue, normalised across
// providers. GitLab's system notes ("changed the label") are not comments
// and never appear.
type RemoteComment struct {
	// ID is the tracker's stable comment id.
	ID string
	// IssueID is the issue's stable id, as RemoteIssue.ID.
	IssueID string
	// Author is the user's login or display name.
	Author    string
	Body      string
	URL       string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// --- GitHub ------------------------------------------------------------------------

type githubComment struct {
	ID        int64  `json:"id"`
	HTMLURL   string `json:"html_url"`
	IssueURL  string `json:"issue_url"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	User      *struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (gc githubComment) remote(issueID string) RemoteComment {
	if issueID == "" {
		// issue_url ends in /issues/<number>.
		if i := strings.LastIndex(gc.IssueURL, "/"); i >= 0 {
			issueID = gc.IssueURL[i+1:]
		}
	}
	r := RemoteComment{
		ID: strconv.FormatInt(gc.ID, 10), IssueID: issueID, URL: gc.HTMLURL, Body: gc.Body,
		CreatedAt: parseTime(gc.CreatedAt), UpdatedAt: parseTime(gc.UpdatedAt),
	}
	if gc.User != nil {
		r.Author = gc.User.Login
	}
	return r
}

// Comments uses the repository-wide comment listing, which also covers pull
// requests; their comments name no linked issue and the caller drops them.
func (c *githubClient) Comments(ctx context.Context, since time.Time) ([]RemoteComment, error) {
	q := url.Values{"per_page": {"100"}, "sort": {"updated"}, "direction": {"asc"}}
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	return c.comments(ctx, "/issues/comments", q, "")
}

func (c *githubClient) IssueComments(ctx context.Context, issueID string) ([]RemoteComment, error) {
	return c.comments(ctx, "/issues/"+url.PathEscape(issueID)+"/comments", url.Values{"per_page": {"100"}}, issueID)
}

func (c *githubClient) comments(ctx context.Context, path string, q url.Values, issueID string) ([]RemoteComment, error) {
	var out []RemoteComment
	for page := 1; page <= maxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var batch []githubComment
		if _, err := c.h.do(ctx, http.MethodGet, c.url(path+"?"+q.Encode()), c.auth, nil, &batch); err != nil {
			return nil, err
		}
		for _, gc := range batch {
			out = append(out, gc.remote(issueID))
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

func (c *githubClient) AddComment(ctx context.Context, issueID, body string) (*RemoteComment, error) {
	var gc githubComment
	if _, err := c.h.do(ctx, http.MethodPost, c.url("/issues/"+url.PathEscape(issueID)+"/comments"), c.auth,
		map[string]any{"body": body}, &gc); err != nil {
		return nil, err
	}
	r := gc.remote(issueID)
	return &r, nil
}

// --- GitLab ------------------------------------------------------------------------

type gitlabNote struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	System    bool   `json:"system"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
	Author    *struct {
		Username string `json:"username"`
	} `json:"author"`
}

func (n gitlabNote) remote(issueID, issueURL string) RemoteComment {
	r := RemoteComment{
		ID: strconv.FormatInt(n.ID, 10), IssueID: issueID, Body: n.Body,
		CreatedAt: parseTime(n.CreatedAt), UpdatedAt: parseTime(n.UpdatedAt),
	}
	if issueURL != "" {
		r.URL = issueURL + "#note_" + r.ID
	}
	if n.Author != nil {
		r.Author = n.Author.Username
	}
	return r
}

// Comments: GitLab has no project-wide note listing, but a new note touches
// its issue, so the issues updated since name every issue to read. Each
// issue's notes are read newest update first until one is older than since.
func (c *gitlabClient) Comments(ctx context.Context, since time.Time) ([]RemoteComment, error) {
	if since.IsZero() {
		return nil, errors.New("issuetracker: gitlab: listing every comment needs a start time")
	}
	issues, err := c.List(ctx, since)
	if err != nil {
		return nil, err
	}
	var out []RemoteComment
	for _, is := range issues {
		notes, err := c.notes(ctx, is.ID, is.URL, url.Values{"order_by": {"updated_at"}, "sort": {"desc"}}, since)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		out = append(out, notes...)
	}
	return out, nil
}

func (c *gitlabClient) IssueComments(ctx context.Context, issueID string) ([]RemoteComment, error) {
	is, err := c.Get(ctx, issueID)
	if err != nil {
		return nil, err
	}
	return c.notes(ctx, is.ID, is.URL, url.Values{"order_by": {"created_at"}, "sort": {"asc"}}, time.Time{})
}

// notes reads one issue's user notes in the given order. A non-zero stop
// ends the listing at the first note updated before it (the order must then
// be newest update first).
func (c *gitlabClient) notes(ctx context.Context, issueID, issueURL string, q url.Values, stop time.Time) ([]RemoteComment, error) {
	q.Set("per_page", "100")
	var out []RemoteComment
	for page := 1; page <= maxPages; page++ {
		q.Set("page", strconv.Itoa(page))
		var batch []gitlabNote
		if _, err := c.h.do(ctx, http.MethodGet, c.url("/issues/"+url.PathEscape(issueID)+"/notes?"+q.Encode()), c.auth, nil, &batch); err != nil {
			return nil, err
		}
		for _, n := range batch {
			r := n.remote(issueID, issueURL)
			if !stop.IsZero() && r.UpdatedAt.Before(stop) {
				return out, nil
			}
			if !n.System {
				out = append(out, r)
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

func (c *gitlabClient) AddComment(ctx context.Context, issueID, body string) (*RemoteComment, error) {
	var n gitlabNote
	if _, err := c.h.do(ctx, http.MethodPost, c.url("/issues/"+url.PathEscape(issueID)+"/notes"), c.auth,
		map[string]any{"body": body}, &n); err != nil {
		return nil, err
	}
	r := n.remote(issueID, "")
	return &r, nil
}

// --- Linear ------------------------------------------------------------------------

type linearComment struct {
	ID        string `json:"id"`
	Body      string `json:"body"`
	URL       string `json:"url"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	User      *struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	} `json:"user"`
	Issue *struct {
		ID string `json:"id"`
	} `json:"issue"`
}

const linearCommentFields = `id body url createdAt updatedAt user { name displayName } issue { id }`

func (lc linearComment) remote() RemoteComment {
	r := RemoteComment{
		ID: lc.ID, Body: lc.Body, URL: lc.URL,
		CreatedAt: parseTime(lc.CreatedAt), UpdatedAt: parseTime(lc.UpdatedAt),
	}
	if lc.Issue != nil {
		r.IssueID = lc.Issue.ID
	}
	if lc.User != nil {
		r.Author = lc.User.DisplayName
		if r.Author == "" {
			r.Author = lc.User.Name
		}
	}
	return r
}

type linearCommentPage struct {
	Nodes    []linearComment `json:"nodes"`
	PageInfo struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
}

// Comments lists the team's comments by their own update time, so a comment
// is seen whether or not it moved its issue's updatedAt.
func (c *linearClient) Comments(ctx context.Context, since time.Time) ([]RemoteComment, error) {
	t, err := c.loadTeam(ctx)
	if err != nil {
		return nil, err
	}
	filter := map[string]any{"issue": map[string]any{"team": map[string]any{"id": map[string]any{"eq": t.ID}}}}
	if !since.IsZero() {
		filter["updatedAt"] = map[string]any{"gte": since.UTC().Format(time.RFC3339)}
	}
	var out []RemoteComment
	var after any
	for page := 0; page < maxPages; page++ {
		var data struct {
			Comments linearCommentPage `json:"comments"`
		}
		if err := c.query(ctx, `query Comments($filter: CommentFilter, $after: String) {
			comments(filter: $filter, first: 100, after: $after, orderBy: updatedAt) {
				nodes { `+linearCommentFields+` } pageInfo { hasNextPage endCursor } }
		}`, map[string]any{"filter": filter, "after": after}, &data); err != nil {
			return nil, err
		}
		for _, lc := range data.Comments.Nodes {
			out = append(out, lc.remote())
		}
		if !data.Comments.PageInfo.HasNextPage {
			break
		}
		after = data.Comments.PageInfo.EndCursor
	}
	return out, nil
}

func (c *linearClient) IssueComments(ctx context.Context, issueID string) ([]RemoteComment, error) {
	var out []RemoteComment
	var after any
	for page := 0; page < maxPages; page++ {
		var data struct {
			Issue *struct {
				Comments linearCommentPage `json:"comments"`
			} `json:"issue"`
		}
		if err := c.query(ctx, `query IssueComments($id: String!, $after: String) {
			issue(id: $id) { comments(first: 100, after: $after) {
				nodes { `+linearCommentFields+` } pageInfo { hasNextPage endCursor } } }
		}`, map[string]any{"id": issueID, "after": after}, &data); err != nil {
			return nil, err
		}
		if data.Issue == nil {
			return nil, ErrNotFound
		}
		for _, lc := range data.Issue.Comments.Nodes {
			r := lc.remote()
			if r.IssueID == "" {
				r.IssueID = issueID
			}
			out = append(out, r)
		}
		if !data.Issue.Comments.PageInfo.HasNextPage {
			break
		}
		after = data.Issue.Comments.PageInfo.EndCursor
	}
	return out, nil
}

func (c *linearClient) AddComment(ctx context.Context, issueID, body string) (*RemoteComment, error) {
	var data struct {
		CommentCreate struct {
			Success bool           `json:"success"`
			Comment *linearComment `json:"comment"`
		} `json:"commentCreate"`
	}
	if err := c.query(ctx, `mutation Comment($input: CommentCreateInput!) {
		commentCreate(input: $input) { success comment { `+linearCommentFields+` } }
	}`, map[string]any{"input": map[string]any{"issueId": issueID, "body": body}}, &data); err != nil {
		return nil, err
	}
	if !data.CommentCreate.Success || data.CommentCreate.Comment == nil {
		return nil, errors.New("issuetracker: linear did not add the comment")
	}
	r := data.CommentCreate.Comment.remote()
	if r.IssueID == "" {
		r.IssueID = issueID
	}
	return &r, nil
}
