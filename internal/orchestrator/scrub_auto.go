package orchestrator

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Masking knows only the values stored when text is written. A key an agent
// printed before the human saved it as a secret, or one a human pasted into a
// task, stays in messages, artifacts and issues. So once a secret or
// connection value is added or changed, or reaches a project it did not reach
// before, the server scrubs the stored text of the projects it reaches, in
// the background: the pass of `delta-agent secrets scrub` (redact_backfill.go),
// limited to those projects. It pages through each table and pauses after
// each page and bounded rewrite for at least as long as it held the store's
// one connection, so the API and the transcript tailers keep it in between,
// and records its counts on the timeline as the CLI does. Saves made while a
// pass runs are taken up by the next one.
// The queue lives in memory: a pass a restart cuts short is not resumed, and
// `delta-agent secrets scrub` covers it. Copies already sent (a tracker, a
// webhook) and backups taken earlier keep the value.

// scrubPagePause is the minimum wait after each page read and rewrite of the
// server's scrub; each wait is at least as long as the call it follows, so
// the pass never holds the store's one connection for more than about half
// the time. A var so tests can shorten or disable it.
var scrubPagePause = 20 * time.Millisecond

// scrubCloseWait bounds how long Close waits for a pass in flight, which
// stops at its next page once cancelled. A var so tests can change it.
var scrubCloseWait = 10 * time.Second

// scrubQueue is what the next automatic pass covers. mu is a leaf lock.
type scrubQueue struct {
	mu sync.Mutex
	// projects holds the projects to scrub ("" for unfiled tasks); why says
	// what was saved, by name, never a value.
	projects map[string]bool
	why      []string
	kick     chan struct{}
	// cancel stops the loop; it and the loop's Add are guarded by o.mu, so
	// no Add races Close's Wait.
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// scrubReach is the set of projects whose tasks a value reaches, "" standing
// for unfiled tasks.
type scrubReach map[string]bool

func (r scrubReach) minus(other scrubReach) scrubReach {
	out := scrubReach{}
	for id := range r {
		if !other[id] {
			out[id] = true
		}
	}
	return out
}

// scrubTargets lists every project, archived ones included, and "" for
// unfiled tasks: what a value can reach.
func (o *Orchestrator) scrubTargets(ctx context.Context) ([]string, error) {
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(projects)+1)
	ids = append(ids, "")
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	return ids, nil
}

// secretReach is where maskerFor looks for a secret: its own project, or for
// a shared or personal one every project it reaches (unfiled tasks too when
// it reaches all).
func secretReach(s model.Secret, targets []string) scrubReach {
	out := scrubReach{}
	if !s.Shared && !s.Personal {
		if s.ProjectID != "" {
			out[s.ProjectID] = true
		}
		return out
	}
	for _, id := range targets {
		if s.Scope.Reaches(s.Projects, id) {
			out[id] = true
		}
	}
	return out
}

// connectionReach is where maskerFor looks for a connection's values: every
// project that loads it. A connection without values reaches none.
func connectionReach(enabled, hasValues bool, scope model.ShareScope, projects, optOuts, targets []string) scrubReach {
	out := scrubReach{}
	if !hasValues {
		return out
	}
	for _, id := range targets {
		if connectionReaches(enabled, scope, projects, optOuts, id) {
			out[id] = true
		}
	}
	return out
}

// queueScrub asks for a pass over the stored text of the projects reach
// computes from the current project list. why names what was saved. A failure
// to list the projects is logged: the value is masked in text written from
// now on, and `delta-agent secrets scrub` covers the rest.
func (o *Orchestrator) queueScrub(ctx context.Context, why string, reach func(targets []string) scrubReach) {
	targets, err := o.scrubTargets(ctx)
	if err != nil {
		o.log.Warn("secret scrub: list projects", "why", why, "err", err)
		return
	}
	r := reach(targets)
	if len(r) == 0 {
		return
	}
	q := &o.scrub
	q.mu.Lock()
	if q.projects == nil {
		q.projects = map[string]bool{}
	}
	for id := range r {
		q.projects[id] = true
	}
	q.why = append(q.why, why)
	q.mu.Unlock()
	select {
	case q.kick <- struct{}{}:
	default:
	}
}

// StartSecretScrub starts the loop that runs the queued passes; serve calls
// it. Without it (tests, the offline commands) saves only queue, and
// RunQueuedScrub drains the queue.
func (o *Orchestrator) StartSecretScrub(ctx context.Context) {
	o.mu.Lock()
	if o.closed || o.scrub.cancel != nil {
		o.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	o.scrub.cancel = cancel
	o.scrub.wg.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.scrub.wg.Done()
		for {
			// A save queued before the loop started runs at once.
			o.RunQueuedScrub(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-o.scrub.kick:
			}
		}
	}()
}

// waitSecretScrub joins the loop after Close cancelled it, so a pass does
// not write after the store closes; bounded, like retention's wait.
func (o *Orchestrator) waitSecretScrub() {
	done := make(chan struct{})
	go func() {
		o.scrub.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(scrubCloseWait):
		o.log.Warn("secret scrub: shutdown wait timed out", "wait", scrubCloseWait)
	}
}

// RunQueuedScrub runs one pass over everything queued since the last and
// reports whether there was anything. The loop calls it; tests call it to
// drain the queue synchronously. A failed pass is logged, never retried.
func (o *Orchestrator) RunQueuedScrub(ctx context.Context) (ScrubReport, bool) {
	q := &o.scrub
	q.mu.Lock()
	reach, why := q.projects, q.why
	q.projects, q.why = nil, nil
	q.mu.Unlock()
	if len(reach) == 0 {
		return ScrubReport{}, false
	}
	projects := make([]string, 0, len(reach))
	for id := range reach {
		projects = append(projects, id)
	}
	sort.Strings(projects)
	pass := scrubPass{projects: projects, pause: scrubPagePause, audit: map[string]any{
		"automatic": true, "after": why, "scope": projects,
	}}
	// Every project and unfiled tasks: the plain pass, without a filter.
	if targets, err := o.scrubTargets(ctx); err == nil && coversAll(reach, targets) {
		pass.projects = nil
		pass.audit["scope"] = "all"
	}
	start := time.Now()
	rep, err := o.scrubStoredText(ctx, pass)
	attrs := []any{
		"after", strings.Join(why, "; "), "projects", len(projects), "scanned", rep.Scanned,
		"masked", rep.Masked, "took", time.Since(start).Round(time.Millisecond).String(),
	}
	switch {
	case err != nil && ctx.Err() != nil:
		o.log.Info("secret scrub: stopped; `delta-agent secrets scrub` finishes it", attrs...)
	case err != nil:
		o.log.Warn("secret scrub: pass failed; `delta-agent secrets scrub` retries it", append(attrs, "err", err)...)
	default:
		o.log.Info("secret scrub: pass done", attrs...)
	}
	return rep, true
}

func coversAll(reach scrubReach, targets []string) bool {
	for _, id := range targets {
		if !reach[id] {
			return false
		}
	}
	return true
}
