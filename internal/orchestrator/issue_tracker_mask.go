package orchestrator

import (
	"context"
	"time"

	"deltaagent.app/delta-agent/internal/issuetracker"
)

// maskingTracker masks issue text where it crosses the tracker boundary, in
// both directions: titles, bodies and comments Delta Agent sends, and those it
// reads back. What Delta Agent stores is masked already (applyIssueInput,
// AddIssueComment); the outbound mask also covers rows stored before masking
// existed, and the inbound one keeps a value someone wrote in the tracker out
// of Delta Agent's database, snapshots included. Because both sides of every
// comparison in the sync are masked text, a masked push does not look like a
// remote edit on the next pull.
type maskingTracker struct {
	issuetracker.Client
	m *secretMasker
}

// trackerMasker is the masker a tracker client applies; nil (credential
// shapes only) for a client that does not mask.
func trackerMasker(c issuetracker.Client) *secretMasker {
	if mc, ok := c.(maskingTracker); ok {
		return mc.m
	}
	return nil
}

func (c maskingTracker) issue(r *issuetracker.RemoteIssue) *issuetracker.RemoteIssue {
	if r != nil {
		r.Title, r.Body = c.m.Mask(r.Title), c.m.Mask(r.Body)
		if c.Provider() == issuetracker.Jira {
			for i, label := range r.Labels {
				r.Labels[i] = c.m.Mask(label)
			}
		}
	}
	return r
}

func (c maskingTracker) comment(r *issuetracker.RemoteComment) *issuetracker.RemoteComment {
	if r != nil {
		r.Body = c.m.Mask(r.Body)
		r.Author = c.m.Mask(r.Author)
	}
	return r
}

func (c maskingTracker) fields(f issuetracker.Fields) issuetracker.Fields {
	if f.Title != nil {
		v := c.m.Mask(*f.Title)
		f.Title = &v
	}
	if f.Body != nil {
		v := c.m.Mask(*f.Body)
		f.Body = &v
	}
	return f
}

func (c maskingTracker) List(ctx context.Context, since time.Time) ([]issuetracker.RemoteIssue, error) {
	list, err := c.Client.List(ctx, since)
	for i := range list {
		c.issue(&list[i])
	}
	return list, err
}

func (c maskingTracker) Get(ctx context.Context, ref string) (*issuetracker.RemoteIssue, error) {
	r, err := c.Client.Get(ctx, ref)
	return c.issue(r), err
}

func (c maskingTracker) Create(ctx context.Context, f issuetracker.Fields) (*issuetracker.RemoteIssue, error) {
	r, err := c.Client.Create(ctx, c.fields(f))
	return c.issue(r), err
}

func (c maskingTracker) Update(ctx context.Context, id string, f issuetracker.Fields) (*issuetracker.RemoteIssue, error) {
	r, err := c.Client.Update(ctx, id, c.fields(f))
	return c.issue(r), err
}

func (c maskingTracker) Comments(ctx context.Context, since time.Time) ([]issuetracker.RemoteComment, error) {
	list, err := c.Client.Comments(ctx, since)
	for i := range list {
		c.comment(&list[i])
	}
	return list, err
}

func (c maskingTracker) IssueComments(ctx context.Context, issueID string) ([]issuetracker.RemoteComment, error) {
	list, err := c.Client.IssueComments(ctx, issueID)
	for i := range list {
		c.comment(&list[i])
	}
	return list, err
}

func (c maskingTracker) AddComment(ctx context.Context, issueID, body string) (*issuetracker.RemoteComment, error) {
	r, err := c.Client.AddComment(ctx, issueID, c.m.Mask(body))
	return c.comment(r), err
}
