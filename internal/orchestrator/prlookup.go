package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Looking up requests opened outside Delta Agent. An agent that runs gh pr
// create, glab mr create or az repos pr create in its own shell, or a human
// who opens a request in the browser, leaves no URL on the run. After a turn
// settles, and while the Pull requests page lists, the task's branch is looked
// up on its provider at a low rate and a request found is recorded on the run
// like one Delta Agent opened, with a pr.found timeline row. The lookup is
// read-only: one list call through gh, glab or az.
const (
	// prLookupAfterSettle is the least time between two lookups of one task
	// triggered by settled turns.
	prLookupAfterSettle = time.Minute
	// prLookupIdle is the least time between two lookups of one task
	// triggered by the Pull requests page.
	prLookupIdle = 10 * time.Minute
	// prLookupUnavailable is how long a task whose branch has no remote,
	// known provider or installed CLI is left alone.
	prLookupUnavailable = time.Hour
	// prLookupWindow bounds the page's lookups to tasks whose latest branch
	// run started this recently.
	prLookupWindow = 14 * 24 * time.Hour
	// prLookupPerList caps the lookups one listing of the page starts.
	prLookupPerList = 8
	// prLookupParallel caps the lookups running at once, apart from the
	// status reads' own slots.
	prLookupParallel = 2
	// prLookupTimeout bounds one lookup, waiting for a slot included.
	prLookupTimeout = 2 * time.Minute
	// prLookupSlack is how long before the task was created a merged or
	// closed request may have been opened and still count, for clock skew.
	prLookupSlack = 5 * time.Minute
)

// prFinder looks up a branch's request (worktree.FindRequest).
type prFinder func(ctx context.Context, dir, branch string, since time.Time) (*worktree.FoundRequest, error)

// prLookups rate-limits and caps the lookups. Its zero value is ready; its
// lock is a leaf and is never held while a CLI runs.
type prLookups struct {
	mu       sync.Mutex
	next     map[string]time.Time // task id -> earliest next lookup
	inflight map[string]bool
	slots    chan struct{}
	// find replaces worktree.FindRequest in tests.
	find prFinder
}

// reserve claims a lookup of taskID that may run now, or reports none may:
// one is in flight or the last ended less than its gap ago.
func (l *prLookups) reserve(taskID string, gap time.Duration, now time.Time) (chan struct{}, prFinder, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.next == nil {
		l.next = map[string]time.Time{}
		l.inflight = map[string]bool{}
		l.slots = make(chan struct{}, prLookupParallel)
	}
	if l.inflight[taskID] || now.Before(l.next[taskID]) {
		return nil, nil, false
	}
	l.inflight[taskID] = true
	l.next[taskID] = now.Add(gap)
	find := l.find
	if find == nil {
		find = worktree.FindRequest
	}
	return l.slots, find, true
}

// release ends taskID's lookup; a positive backoff pushes the next one out.
func (l *prLookups) release(taskID string, backoff time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.inflight, taskID)
	if backoff > 0 {
		if until := time.Now().Add(backoff); until.After(l.next[taskID]) {
			l.next[taskID] = until
		}
	}
}

// lookupPullRequest starts a lookup of the request for taskID's branch in the
// background, unless one ran for the task less than gap ago. The channel is
// closed when it ends, and nil when none was started.
func (o *Orchestrator) lookupPullRequest(taskID string, gap time.Duration) <-chan struct{} {
	if o.Offline() {
		return nil
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return nil
	}
	slots, find, ok := o.prLookup.reserve(taskID, gap, time.Now())
	if !ok {
		o.mu.Unlock()
		return nil
	}
	o.prLookupWG.Add(1)
	o.mu.Unlock()
	ended := make(chan struct{})
	go func() {
		defer o.prLookupWG.Done()
		defer close(ended)
		ctx, cancel := context.WithTimeout(o.schedCtx, prLookupTimeout)
		defer cancel()
		var backoff time.Duration
		select {
		case slots <- struct{}{}:
			backoff = o.findTaskRequest(ctx, taskID, find)
			<-slots
		case <-ctx.Done():
		}
		o.prLookup.release(taskID, backoff)
	}()
	return ended
}

// findTaskRequest looks up and records the request for taskID's branch when
// its run has none. It returns how long to leave the task alone afterwards
// beyond the usual gap.
func (o *Orchestrator) findTaskRequest(ctx context.Context, taskID string, find prFinder) time.Duration {
	if o.Offline() {
		return 0
	}
	task, ref, err := o.taskBranch(ctx, taskID)
	if err != nil {
		return 0
	}
	if ref.Run.PRURL != "" {
		return 0
	}
	// A runner's task is looked up with the runner's git and CLIs; while
	// the runner is away the lookup waits for a later settle or listing.
	g, err := o.gitFor(*task)
	if err != nil {
		return 0
	}
	if g.remote() {
		find = g.findRequest
	}
	if !ref.Isolated {
		// A shared checkout on the base branch has no request of its own.
		if _, err := taskMergeBase(ctx, g, *task, ref, ""); err != nil {
			return 0
		}
	}
	found, err := find(ctx, task.RepoPath, ref.Branch, task.CreatedAt.Add(-prLookupSlack))
	if err != nil {
		o.log.Debug("request lookup", "task", taskID, "branch", ref.Branch, "err", err)
		if errors.Is(err, worktree.ErrNoRequestLookup) || errors.Is(err, worktree.ErrNotRepository) {
			return prLookupUnavailable
		}
		return 0
	}
	if found == nil || strings.TrimSpace(found.URL) == "" {
		return 0
	}
	written, err := o.st.SetRunPRURLIfEmpty(ctx, ref.Run.ID, found.URL)
	if err != nil {
		o.log.Warn("request lookup: save url", "task", taskID, "run", ref.Run.ID, "url", found.URL, "err", err)
		return 0
	}
	if !written {
		return 0
	}
	o.timeline(ctx, taskID, ref.Run.ID, "pr.found", map[string]any{
		"url": found.URL, "provider": found.Provider, "branch": found.Branch, "remote": found.Remote,
		"state": found.State,
	})
	o.publish(events.TaskUpdated, taskID, ref.Run.ID, 0)
	return 0
}

// lookupProjectRequests starts lookups for a project's recent tasks whose
// branch has no recorded request, at most prLookupPerList per call. It reads
// only the database; the lookups run in the background.
func (o *Orchestrator) lookupProjectRequests(ctx context.Context, projectID string) {
	runs, err := o.st.ListBranchRuns(ctx, projectID)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-prLookupWindow)
	seen := map[string]bool{}
	started := 0
	for _, r := range runs {
		if seen[r.TaskID] {
			continue
		}
		seen[r.TaskID] = true
		if r.Run.PRURL != "" || r.Run.StartedAt.Before(cutoff) || r.TaskStatus == model.TaskQueued {
			continue
		}
		o.lookupPullRequest(r.TaskID, prLookupIdle)
		if started++; started >= prLookupPerList {
			return
		}
	}
}
