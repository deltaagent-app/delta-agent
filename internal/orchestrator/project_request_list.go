package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

type projectRequestList struct {
	urls     []string
	statuses map[string]*model.PullRequestStatus // status already in an API list reply
}

// projectRequestLists shares one listing per destination and identity at a
// time, bounds concurrent host calls and gives a failed host time to recover.
type projectRequestLists struct {
	mu      sync.Mutex
	entries map[string]*projectRequestListEntry
	slots   chan struct{}
}

type projectRequestListEntry struct {
	done   chan struct{}
	list   projectRequestList
	err    error
	until  time.Time
	failed int
}

func (c *projectRequestLists) get(ctx context.Context, key string, read func() (projectRequestList, error)) (projectRequestList, error) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*projectRequestListEntry{}
		c.slots = make(chan struct{}, prStatusParallel)
	}
	now := time.Now()
	old := c.entries[key]
	if old != nil && (old.until.IsZero() || now.Before(old.until)) {
		c.mu.Unlock()
		select {
		case <-old.done:
			return old.list, old.err
		case <-ctx.Done():
			return projectRequestList{}, ctx.Err()
		}
	}
	if len(c.entries) >= 128 {
		for k, entry := range c.entries {
			if !entry.until.IsZero() && now.After(entry.until) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= 128 {
			c.mu.Unlock()
			return projectRequestList{}, worktree.ErrRequestRate
		}
	}
	entry := &projectRequestListEntry{done: make(chan struct{})}
	c.entries[key] = entry
	c.mu.Unlock()

	var list projectRequestList
	var err error
	select {
	case c.slots <- struct{}{}:
		list, err = read()
		<-c.slots
	case <-ctx.Done():
		err = ctx.Err()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	entry.list, entry.err = list, err
	defer close(entry.done)
	if ctx.Err() != nil {
		delete(c.entries, key)
		entry.err = ctx.Err()
		return list, entry.err
	}
	pause := prStatusFresh
	if err != nil {
		entry.failed = 1
		if old != nil {
			entry.failed += old.failed
		}
		pause = min(prStatusFreshError<<min(entry.failed-1, 10), prStatusBackoffMax)
		if errors.Is(err, worktree.ErrRequestRate) {
			pause = prStatusBackoffMax
		}
	}
	entry.until = time.Now().Add(pause)
	return list, err
}

func (f *forgeAPI) listOpen(ctx context.Context) (projectRequestList, error) {
	n := worktree.ProjectRequestLimit + 1
	var pulls []forgePull
	if f.provider == worktree.ProviderBitbucket {
		var reply struct {
			Values []forgePull
		}
		code, err := f.call(ctx, fmt.Sprintf("/pullrequests?state=OPEN&pagelen=%d", n), nil, &reply)
		if err != nil {
			return projectRequestList{}, listForgeError(code, err)
		}
		pulls = reply.Values
	} else {
		// Gitea defaults to a maximum of 50 per page. When full, ask just
		// for the next page to distinguish a complete list from truncation.
		const pageSize = worktree.ProjectRequestLimit
		code, err := f.call(ctx, fmt.Sprintf("/pulls?state=open&limit=%d", pageSize), nil, &pulls)
		if err != nil {
			return projectRequestList{}, listForgeError(code, err)
		}
		if len(pulls) == pageSize {
			var next []forgePull
			code, err := f.call(ctx, fmt.Sprintf("/pulls?state=open&limit=%d&page=2", pageSize), nil, &next)
			if err != nil {
				return projectRequestList{}, listForgeError(code, err)
			}
			pulls = append(pulls, next...)
		}
	}
	if pulls == nil {
		return projectRequestList{}, worktree.ErrRequestHost
	}
	out := projectRequestList{urls: []string{}, statuses: map[string]*model.PullRequestStatus{}}
	for _, pr := range pulls {
		link, err := f.link(pr)
		if err != nil {
			return projectRequestList{}, worktree.ErrRequestHost
		}
		st := &model.PullRequestStatus{URL: link, State: model.PullRequestOpen, Draft: pr.Draft, CheckedAt: time.Now().UTC()}
		if f.provider == worktree.ProviderBitbucket {
			st.Number, st.SourceBranch, st.TargetBranch = pr.ID, pr.Source.Branch.Name, pr.Destination.Branch.Name
			st.SourceRepo = pr.Source.Repository.FullName
		} else {
			st.Number, st.SourceBranch, st.TargetBranch = pr.Number, pr.Head.Ref, pr.Base.Ref
			st.SourceRepo, st.Draft = pr.Head.Repo.FullName, pr.Draft || giteaDraft(pr.Title)
		}
		out.urls = append(out.urls, link)
		out.statuses[link] = st
	}
	return out, nil
}

func listForgeError(code int, err error) error {
	switch {
	case code == http.StatusTooManyRequests:
		return worktree.ErrRequestRate
	case code == http.StatusNotFound, errors.Is(err, ErrForgeConnection):
		return worktree.ErrRequestAccess
	case errors.Is(err, ErrOffline):
		return err
	default:
		return worktree.ErrRequestHost
	}
}
