package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

const (
	// prStatusFresh is how long an open request's status is reused before
	// the list reads it again. az takes seconds per call, so every page visit
	// cannot ask afresh; the page's refresh button can.
	prStatusFresh = 2 * time.Minute
	// prStatusFreshClosed is the same for a closed request, which someone
	// may reopen.
	prStatusFreshClosed = 30 * time.Minute
	// prStatusFreshMerged is the same for a merged request, whose state no
	// longer changes.
	prStatusFreshMerged = 24 * time.Hour
	// prStatusFreshError is how long a failed read is kept, so a signed-out
	// CLI is not asked again on every row while the page loads.
	prStatusFreshError = 30 * time.Second
	// prStatusBackoffMax is how long the merge loop leaves a request alone at
	// most after reads of it failed one after the other (prStatusCache.resting).
	prStatusBackoffMax = 5 * time.Minute
	// prStatusParallel caps the reads running at once: each a batch of
	// requests that share a provider call, or one Azure DevOps request with
	// its three az processes, which are heavy under WSL.
	prStatusParallel = 3
	// prStatusTimeout bounds one read, waiting for a slot included.
	prStatusTimeout = 3 * time.Minute
	// prStatusMaxURLs caps the requests one call may ask for.
	prStatusMaxURLs = 50
)

// prStatusReader reads requests' live status, one result per URL in order
// (worktree.RequestStatuses).
type prStatusReader func(ctx context.Context, urls []string, dir string) []worktree.StatusResult

// prReadResult is one request's status, or why it was not read. runner names
// the remote runner whose CLI read it (or failed to), "" for this server's.
type prReadResult struct {
	status *model.PullRequestStatus
	runner string
	err    error
}

// prReads says how the cache reads the requests it is asked for.
type prReads struct {
	// group names the requests one read can take together; "" is alone.
	group func(url string) string
	// read reads requests of one group, one result per URL in order.
	read func(ctx context.Context, urls []string) []prReadResult
}

// prStatusCache keeps the last status read per request URL, lets one read per
// URL run at a time and caps the reads in flight. Its zero value is ready;
// its lock is a leaf and is never held while a CLI runs.
type prStatusCache struct {
	mu      sync.Mutex
	entries map[string]*prStatusEntry
	slots   chan struct{}
	// read replaces worktree.RequestStatuses in tests.
	read prStatusReader
}

type prStatusEntry struct {
	status *model.PullRequestStatus
	// inflight is closed when the read in flight ends; nil when none runs.
	inflight chan struct{}
	// failed counts the reads that failed since the last one that did not.
	failed int
}

// fresh reports whether a status is recent enough to reuse at now.
func prStatusIsFresh(st *model.PullRequestStatus, now time.Time) bool {
	if st == nil {
		return false
	}
	ttl := prStatusFresh
	switch {
	case st.Error != "":
		ttl = prStatusFreshError
	case st.State == model.PullRequestMerged:
		ttl = prStatusFreshMerged
	case st.State == model.PullRequestClosed:
		ttl = prStatusFreshClosed
	}
	return now.Sub(st.CheckedAt) < ttl
}

// cached is the last status read for url, and whether it is stale.
func (c *prStatusCache) cached(url string) (*model.PullRequestStatus, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[url]
	if e == nil || e.status == nil {
		return nil, false
	}
	return e.status, !prStatusIsFresh(e.status, time.Now())
}

// resting is the failure on record for url while a loop that nobody waits for
// leaves it alone, nil once it may ask again: a host that is out of reach, or
// that refuses because it was asked too often, is asked less and less.
func (c *prStatusCache) resting(url string, now time.Time) *model.PullRequestStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[url]
	if e == nil || e.failed == 0 || e.status == nil || e.inflight != nil {
		return nil
	}
	pause := min(prStatusFreshError<<min(e.failed-1, 10), prStatusBackoffMax)
	if now.Sub(e.status.CheckedAt) >= pause {
		return nil
	}
	return e.status
}

// readHere reads statuses with this server's CLIs (or the test's reader).
func (c *prStatusCache) readHere(ctx context.Context, urls []string, dir string) []worktree.StatusResult {
	c.mu.Lock()
	read := c.read
	c.mu.Unlock()
	if read == nil {
		read = worktree.RequestStatuses
	}
	return read(ctx, urls, dir)
}

// get returns the urls' statuses in order: the cached one while fresh unless
// refresh is set, else a new read, shared by the requests of one group. A
// read already in flight for a url is joined, never started twice. The reads
// run on their own and outlive a caller that gives up, so their results
// still land in the cache for the next visit.
func (c *prStatusCache) get(ctx context.Context, urls []string, how prReads, refresh bool) ([]*model.PullRequestStatus, error) {
	out := make([]*model.PullRequestStatus, len(urls))
	waits := make([]chan struct{}, len(urls))
	var batches [][]string
	open := map[string]int{} // group -> its batch that still has room
	now := time.Now()

	// Grouping may look a runner up, so it happens before the lock.
	groups := make([]string, len(urls))
	for i, url := range urls {
		groups[i] = how.group(url)
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*prStatusEntry{}
		c.slots = make(chan struct{}, prStatusParallel)
	}
	for i, url := range urls {
		e := c.entries[url]
		if e == nil {
			e = &prStatusEntry{}
			c.entries[url] = e
		}
		switch {
		case e.inflight != nil:
			// Its result is fresh, so it serves a refresh too.
			waits[i] = e.inflight
			continue
		case !refresh && prStatusIsFresh(e.status, now):
			out[i] = e.status
			continue
		}
		e.inflight = make(chan struct{})
		waits[i] = e.inflight
		if at, ok := open[groups[i]]; ok && groups[i] != "" && len(batches[at]) < worktree.RequestBatchSize {
			batches[at] = append(batches[at], url)
			continue
		}
		open[groups[i]] = len(batches)
		batches = append(batches, []string{url})
	}
	slots := c.slots
	c.mu.Unlock()

	for _, batch := range batches {
		go c.readBatch(context.WithoutCancel(ctx), slots, how.read, batch)
	}
	for i, wait := range waits {
		if wait == nil {
			continue
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		c.mu.Lock()
		out[i] = c.entries[urls[i]].status
		c.mu.Unlock()
	}
	return out, nil
}

// readBatch waits for a free slot, reads one batch and stores its statuses.
// A failure becomes a status that carries the error, so one signed-out CLI or
// missing request never fails the whole list.
func (c *prStatusCache) readBatch(ctx context.Context, slots chan struct{},
	read func(context.Context, []string) []prReadResult, urls []string) {
	ctx, cancel := context.WithTimeout(ctx, prStatusTimeout)
	defer cancel()
	var results []prReadResult
	missing := fmt.Errorf("%w: no status", worktree.ErrRequestStatus)
	select {
	case slots <- struct{}{}:
		results = read(ctx, urls)
		<-slots
	case <-ctx.Done():
		missing = fmt.Errorf("%w: timed out waiting for other requests to be read", worktree.ErrRequestStatus)
	}
	now := time.Now().UTC()
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, url := range urls {
		res := prReadResult{err: missing}
		if i < len(results) && (results[i].status != nil || results[i].err != nil) {
			res = results[i]
		}
		st := res.status
		if res.err != nil {
			st = &model.PullRequestStatus{
				Error: strings.TrimPrefix(res.err.Error(), "worktree: "), ErrorCode: worktree.RequestStatusCode(res.err),
			}
		}
		st.URL, st.Runner, st.CheckedAt = url, res.runner, now
		if ref, err := worktree.ParseRequestURL(url); err == nil {
			st.Provider, st.Number = string(ref.Provider), ref.Number
		}
		e := c.entries[url]
		close(e.inflight)
		e.status, e.inflight = st, nil
		if e.failed++; st.Error == "" {
			e.failed = 0
		}
	}
}

// pullRequestEntries groups a project's runs that recorded a request by URL,
// newest first, with the tasks that recorded each.
func pullRequestEntries(runs []store.BranchRun) []model.PullRequestEntry {
	out := []model.PullRequestEntry{}
	at := map[string]int{}
	seen := map[string]bool{}
	for _, r := range runs {
		url := strings.TrimSpace(r.Run.PRURL)
		if url == "" {
			continue
		}
		i, ok := at[url]
		if !ok {
			branch := r.Run.Branch
			if branch == "" {
				branch = r.Run.CheckoutBranch
			}
			entry := model.PullRequestEntry{
				URL: url, Repo: r.RepoPath, RunnerID: r.Run.RunnerID, Branch: branch, Base: r.Run.BaseBranch,
				RecordedAt: r.Run.StartedAt, Tasks: []model.BranchTask{},
			}
			if entry.Base == "HEAD" {
				entry.Base = ""
			}
			if ref, err := worktree.ParseRequestURL(url); err == nil {
				entry.Provider, entry.Number = string(ref.Provider), ref.Number
			}
			i = len(out)
			at[url] = i
			out = append(out, entry)
		}
		if key := url + "\x00" + r.TaskID; !seen[key] {
			seen[key] = true
			out[i].Tasks = append(out[i].Tasks, model.BranchTask{
				ID: r.TaskID, Title: r.TaskTitle, Status: r.TaskStatus, RunID: r.Run.ID,
				Isolated: r.Run.Branch != "", IssueID: r.TaskIssueID,
			})
		}
	}
	return out
}

// projectPullRequests checks the project and returns its requests.
func (o *Orchestrator) projectPullRequests(ctx context.Context, projectID string) ([]model.PullRequestEntry, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, fmt.Errorf("%w: project_id is required", ErrInvalid)
	}
	if _, err := o.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	runs, err := o.st.ListPullRequestRuns(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return pullRequestEntries(runs), nil
}

// PullRequests lists every pull or merge request a project's tasks opened,
// newest first, with the status last read from its provider. It reads only
// the database and the status cache: no CLI runs, so it answers at once. It
// also starts background lookups, at a low rate, of requests opened outside
// Delta Agent for the project's recent task branches (see prlookup.go).
func (o *Orchestrator) PullRequests(ctx context.Context, projectID string) (*model.PullRequestReport, error) {
	entries, err := o.projectPullRequests(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		entries[i].Status, entries[i].StatusStale = o.prStatus.cached(entries[i].URL)
	}
	// Requests opened outside Delta Agent show on a later listing: a lookup
	// that finds one publishes task.updated, and the page refetches.
	o.lookupProjectRequests(ctx, projectID)
	return &model.PullRequestReport{ProjectID: projectID, PullRequests: entries}, nil
}

// PullRequestStatus reads one of a project's requests, as
// PullRequestStatuses does. A URL no task of the project recorded is
// ErrNotFound.
func (o *Orchestrator) PullRequestStatus(ctx context.Context, projectID, url string, refresh bool) (*model.PullRequestStatus, error) {
	report, err := o.PullRequestStatuses(ctx, projectID, []string{url}, refresh)
	if err != nil {
		return nil, err
	}
	if len(report.Statuses) == 0 {
		return nil, fmt.Errorf("%w: no task of project %s recorded the request %s", ErrNotFound, projectID, strings.TrimSpace(url))
	}
	return &report.Statuses[0], nil
}

// PullRequestStatuses reads a project's requests from their providers
// through gh, glab or az: state, reviews, comments and CI. Requests of one
// GitHub host or GitLab project share a call. A recent status is reused
// unless refresh is set. Only URLs a task of the project recorded are read;
// others are left out of the answer. A CLI that is missing or signed out, or
// a request it cannot see, is reported in the status's error, not as a
// failure of the call. A request a runner's task opened is read with the
// runner's CLIs, signed in there, and with this server's when the runner
// cannot.
func (o *Orchestrator) PullRequestStatuses(ctx context.Context, projectID string, urls []string, refresh bool) (*model.PullRequestStatusReport, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	asked := map[string]bool{}
	for _, url := range urls {
		if url = strings.TrimSpace(url); url != "" {
			asked[url] = true
		}
	}
	if len(asked) == 0 {
		return nil, fmt.Errorf("%w: url is required", ErrInvalid)
	}
	if len(asked) > prStatusMaxURLs {
		return nil, fmt.Errorf("%w: at most %d urls at once", ErrInvalid, prStatusMaxURLs)
	}
	entries, err := o.projectPullRequests(ctx, projectID)
	if err != nil {
		return nil, err
	}
	known := map[string]model.PullRequestEntry{}
	var read []string
	for _, e := range entries {
		if asked[e.URL] {
			known[e.URL] = e
			read = append(read, e.URL)
		}
	}
	statuses, err := o.prStatus.get(ctx, read, o.requestStatusReads(known), refresh)
	if err != nil {
		return nil, err
	}
	report := &model.PullRequestStatusReport{ProjectID: projectID, Statuses: make([]model.PullRequestStatus, len(statuses))}
	for i, st := range statuses {
		report.Statuses[i] = *st
	}
	return report, nil
}

// requestStatusReads is where requests' statuses are read: with this
// server's CLI for requests tasks here opened (in a checkout of theirs when
// one is still there), with their runner's for those a runner's tasks
// opened. When the runner is away, too old, or its CLI is missing or signed
// out, this server's CLI reads them instead; when that fails too, a status
// carries the runner's failure, or this server's with why the runner could
// not.
func (o *Orchestrator) requestStatusReads(entries map[string]model.PullRequestEntry) prReads {
	return prReads{
		group: func(url string) string {
			group, runner := worktree.RequestGroup(url), entries[url].RunnerID
			if group == "" || runner == "" {
				return group
			}
			// A runner of an older build reads one request per call.
			if rc := o.runnerConn(runner); rc != nil && !rc.hello.Has(runnerapi.FeatureRequestStatuses) {
				return ""
			}
			return runner + " " + group
		},
		read: func(ctx context.Context, urls []string) []prReadResult {
			if runner := entries[urls[0]].RunnerID; runner != "" {
				return o.readStatusesOnRunner(ctx, runner, entries[urls[0]].Repo, urls)
			}
			dir := ""
			for _, url := range urls {
				if info, err := os.Stat(entries[url].Repo); err == nil && info.IsDir() {
					dir = entries[url].Repo
					break
				}
			}
			return o.readStatusesHere(ctx, urls, dir)
		},
	}
}

func (o *Orchestrator) readStatusesHere(ctx context.Context, urls []string, dir string) []prReadResult {
	out := make([]prReadResult, len(urls))
	for i, res := range o.prStatus.readHere(ctx, urls, dir) {
		out[i] = prReadResult{status: res.Status, err: res.Err}
	}
	return out
}

// readStatusesOnRunner reads requests of one group on their runner, and with
// this server's CLI, never in a folder of the runner, those it could not.
func (o *Orchestrator) readStatusesOnRunner(ctx context.Context, runnerID, dir string, urls []string) []prReadResult {
	rc, err := o.branchRunner(runnerID, "reading a request's status")
	if err != nil {
		// Away or too old: this server's CLI may still read them.
		out := o.readStatusesHere(ctx, urls, "")
		for i := range out {
			if out[i].err != nil {
				out[i].err = fmt.Errorf("%w (%v)", out[i].err, err)
			}
		}
		return out
	}
	name := o.runnerName(ctx, runnerID)
	out := make([]prReadResult, len(urls))
	var again []int
	for i, res := range runnerStatuses(ctx, rc, dir, urls) {
		out[i] = prReadResult{status: res.Status, runner: name, err: res.Err}
		if forgeCLIUnusable(res.Err) {
			again = append(again, i)
		}
	}
	if len(again) > 0 {
		retry := make([]string, len(again))
		for n, i := range again {
			retry[n] = urls[i]
		}
		for n, res := range o.readStatusesHere(ctx, retry, "") {
			if res.err == nil {
				out[again[n]] = res
			}
		}
	}
	return out
}

// runnerStatuses asks a runner for requests' statuses: one through the
// operation every runner serves, several through FeatureRequestStatuses.
func runnerStatuses(ctx context.Context, rc *runnerConn, dir string, urls []string) []worktree.StatusResult {
	out := make([]worktree.StatusResult, len(urls))
	if len(urls) == 1 {
		var st model.PullRequestStatus
		if err := rc.callWithin(ctx, prStatusTimeout, runnerapi.PathRequestStatus,
			runnerapi.RequestStatusRequest{URL: urls[0], Dir: dir}, &st); err != nil {
			out[0].Err = err
		} else {
			out[0].Status = &st
		}
		return out
	}
	var reply runnerapi.RequestStatusesResponse
	err := rc.callWithin(ctx, prStatusTimeout, runnerapi.PathRequestStatuses,
		runnerapi.RequestStatusesRequest{URLs: urls, Dir: dir}, &reply)
	if err == nil && len(reply.Results) != len(urls) {
		err = fmt.Errorf("%w: the runner answered %d of %d requests", worktree.ErrRequestStatus, len(reply.Results), len(urls))
	}
	for i := range out {
		switch {
		case err != nil:
			out[i].Err = err
		case reply.Results[i].Error != nil:
			out[i].Err = reply.Results[i].Error
		default:
			out[i].Status = reply.Results[i].Status
		}
	}
	return out
}

// forgeCLIUnusable reports a status read that failed because the
// provider's CLI is missing, signed out or without an answer of its sign-in
// where it ran.
func forgeCLIUnusable(err error) bool {
	for _, e := range []error{
		worktree.ErrGHMissing, worktree.ErrGHAuth, worktree.ErrGLabMissing, worktree.ErrGLabAuth,
		worktree.ErrAzMissing, worktree.ErrAzAuth, worktree.ErrSignInNoAnswer,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// requestHoldsOnRunner is worktree.RequestHolds with a runner's CLI.
func (o *Orchestrator) requestHoldsOnRunner(ctx context.Context, runnerID string, r reviewRequest, commit string) (bool, error) {
	rc, err := o.branchRunner(runnerID, "reading a request's commits")
	if err != nil {
		return false, err
	}
	var reply runnerapi.RequestHoldsResponse
	if err := rc.callWithin(ctx, prStatusTimeout, runnerapi.PathRequestStatus,
		runnerapi.RequestStatusRequest{URL: r.status.URL, Dir: r.task.RepoPath, Holds: commit}, &reply); err != nil {
		return false, err
	}
	if reply.Holds == nil {
		return false, fmt.Errorf("%w: the runner runs an older Delta Agent", worktree.ErrRequestStatus)
	}
	return *reply.Holds, nil
}
