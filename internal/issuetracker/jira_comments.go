package issuetracker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Jira v3 uses Atlassian Document Format for descriptions and comments.
// Keep text, line boundaries and inline references. Delta Agent edits are plain
// text paragraphs, so a field that wasn't edited must be left out of PUT.
type jiraNode struct {
	Type    string                                 `json:"type"`
	Version int                                    `json:"version,omitempty"`
	Text    string                                 `json:"text,omitempty"`
	Content []jiraNode                             `json:"content,omitempty"`
	Attrs   *struct{ Text, URL, ShortName string } `json:"attrs,omitempty"`
}

func jiraDoc(text string) jiraNode {
	doc := jiraNode{Type: "doc", Version: 1}
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		p := jiraNode{Type: "paragraph"}
		if line != "" {
			p.Content = []jiraNode{{Type: "text", Text: line}}
		}
		doc.Content = append(doc.Content, p)
	}
	return doc
}

func (n *jiraNode) plain() string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	n.writeText(&b)
	return strings.TrimSuffix(b.String(), "\n")
}

func (n jiraNode) writeText(b *strings.Builder) {
	b.WriteString(n.Text)
	if a := n.Attrs; a != nil {
		switch n.Type {
		case "mention":
			b.WriteString(a.Text)
		case "emoji":
			b.WriteString(a.ShortName)
		case "inlineCard", "blockCard":
			b.WriteString(a.URL)
		}
	}
	for _, child := range n.Content {
		child.writeText(b)
	}
	switch n.Type {
	case "paragraph", "hardBreak", "heading", "codeBlock", "rule", "blockCard":
		b.WriteByte('\n')
	}
}

type jiraComment struct {
	ID, Created, Updated string
	Body                 *jiraNode
	Author               struct{ DisplayName string }
	Visibility           *struct{}
	JsdPublic            *bool
}

func (j jiraComment) remote(issue *RemoteIssue) (RemoteComment, error) {
	r := RemoteComment{ID: j.ID, IssueID: issue.ID, URL: issue.URL + "?focusedCommentId=" + j.ID, Body: j.Body.plain(), Author: j.Author.DisplayName, CreatedAt: jiraTime(j.Created), UpdatedAt: jiraTime(j.Updated)}
	if !jiraIDRE.MatchString(j.ID) || r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() {
		return RemoteComment{}, errJiraData
	}
	return r, nil
}

// Like GitLab, Jira has per-issue comment lists. Check each updated issue,
// including closed ones. An edit can be anywhere in creation order.
func (c *jiraClient) Comments(ctx context.Context, since time.Time) ([]RemoteComment, error) {
	if since.IsZero() {
		return nil, errors.New("issuetracker: Jira comment sync needs a start time")
	}
	issues, err := c.List(ctx, since)
	if err != nil {
		return nil, err
	}
	var out []RemoteComment
	for _, i := range issues {
		comments, err := c.comments(ctx, &i, since)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, comments...)
	}
	return out, nil
}

func (c *jiraClient) IssueComments(ctx context.Context, id string) ([]RemoteComment, error) {
	issue, err := c.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return c.comments(ctx, issue, time.Time{})
}

func (c *jiraClient) comments(ctx context.Context, i *RemoteIssue, since time.Time) ([]RemoteComment, error) {
	var out []RemoteComment
	offset := 0
	for range maxPages {
		var page struct {
			StartAt  int
			Total    *int
			Comments []jiraComment
		}
		path := fmt.Sprintf("/issue/%s/comment?orderBy=created&maxResults=100&startAt=%d", i.ID, offset)
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		if page.StartAt != offset || page.Total == nil || page.Comments == nil {
			return nil, errJiraData
		}
		for _, j := range page.Comments {
			// A Jira group/role restriction cannot be represented in Delta Agent.
			if j.Visibility != nil || (j.JsdPublic != nil && !*j.JsdPublic) {
				continue
			}
			r, err := j.remote(i)
			if err != nil {
				return nil, err
			}
			if !r.UpdatedAt.Before(since) {
				out = append(out, r)
			}
		}
		offset += len(page.Comments)
		if offset >= *page.Total {
			return out, nil
		}
		if len(page.Comments) == 0 {
			return nil, errJiraData
		}
	}
	return nil, errJiraPages
}

func (c *jiraClient) AddComment(ctx context.Context, id, body string) (*RemoteComment, error) {
	i, err := c.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	var j jiraComment
	if err := c.do(ctx, http.MethodPost, "/issue/"+i.ID+"/comment", map[string]any{"body": jiraDoc(body)}, &j); err != nil {
		return nil, err
	}
	r, err := j.remote(i)
	if err != nil {
		return nil, err
	}
	return &r, nil
}
