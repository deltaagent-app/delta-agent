package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

const (
	// webhookTimeout bounds one POST attempt. A slow endpoint must never keep
	// a goroutine (or a transition) waiting.
	webhookTimeout = 5 * time.Second
	// webhookStoreTimeout bounds the delivery log reads and writes around an
	// attempt.
	webhookStoreTimeout = 5 * time.Second
	// webhookDedupeTTL is how long a task+status+run delivery stays
	// suppressed, needs_input aside (dialogNoticeTTL).
	webhookDedupeTTL = time.Hour
	// webhookReviewDedupeTTL is shorter: one run settles into review once per
	// turn, so only converging paths of the same turn are suppressed.
	webhookReviewDedupeTTL = 30 * time.Second
	// dialogNoticeTTL is how long the record that a run's dialog was notified
	// is kept. It is dropped sooner, once the dialog is answered or leaves
	// the screen (forgetDialogNotices). Kept long, it clears out runs that
	// ended blocked without ever sending a question the agent moved past (a
	// dialog answered in the terminal stays cached while the agent works)
	// in place of its next one (awaitNoticeDialog).
	dialogNoticeTTL = 24 * time.Hour
	// webhookMaxRetryAfter caps how long a Retry-After header can push the
	// next attempt out.
	webhookMaxRetryAfter = 15 * time.Minute
	// webhookIdleWait is the longest the delivery loop sleeps when nothing is
	// scheduled; new deliveries and finished attempts wake it earlier.
	webhookIdleWait = time.Minute
	// webhookDueBatch is how many due deliveries one loop pass picks up.
	webhookDueBatch = 50
	// webhookRetryConcurrency bounds the retries running at once.
	webhookRetryConcurrency = 4
	// The log is capped by age and by row count; pending rows are never
	// pruned. The loop prunes at boot and then hourly.
	webhookLogMaxAge    = 30 * 24 * time.Hour
	webhookLogMaxRows   = 1000
	webhookPruneEvery   = time.Hour
	webhookErrorMaxText = 240
)

// defaultWebhookBackoff are the delays before each retry: three retries
// after the first attempt, at about 10 s, 1 min and 5 min.
var defaultWebhookBackoff = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}

// WebhookTestResult is the /api/webhooks/test response.
type WebhookTestResult struct {
	OK          bool   `json:"ok"`
	Status      int    `json:"status"`
	Error       string `json:"error,omitempty"`
	Destination string `json:"destination"`
}

// WebhookDestinationView is one configured destination as the API shows it.
// Endpoint is the URL's scheme and host only: the path and query usually
// carry the secret and are never returned.
type WebhookDestinationView struct {
	Name     string   `json:"name"`
	Endpoint string   `json:"endpoint"`
	Format   string   `json:"format"`
	Events   []string `json:"events"`
	// Projects are the project ids it gets events of; empty: every project.
	Projects []string `json:"projects"`
	// Digest is "" (send at once) or the interval held notifications are
	// batched over.
	Digest           string `json:"digest"`
	IgnoreQuietHours bool   `json:"ignore_quiet_hours"`
	// Legacy marks the destination built from [notifications] webhook_url.
	Legacy bool `json:"legacy"`
}

// WebhookDeliveryQuery filters GET /api/webhooks/deliveries.
type WebhookDeliveryQuery struct {
	Destination string
	State       string
	TaskID      string
	Limit       int
}

type genericWebhookTask struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	ProfileID string `json:"profile_id,omitempty"`
	RepoPath  string `json:"repo_path,omitempty"`
	Error     string `json:"error,omitempty"`
}

type genericWebhookProfile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// genericWebhookSchedule is the schedule of a schedule_blocked event: how
// many occurrences in a row it skipped behind the event's task, since when.
type genericWebhookSchedule struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	SkippedCount int        `json:"skipped_count"`
	SkippedSince *time.Time `json:"skipped_since,omitempty"`
	NextRunAt    *time.Time `json:"next_run_at,omitempty"`
	URL          string     `json:"url"`
}

type genericWebhookPayload struct {
	Event   string                 `json:"event"`
	Task    genericWebhookTask     `json:"task"`
	Profile *genericWebhookProfile `json:"profile,omitempty"`
	// Schedule is set only on schedule_blocked; Task is then the live task
	// the schedule is held behind.
	Schedule *genericWebhookSchedule `json:"schedule,omitempty"`
	URL      string                  `json:"url"`
	At       time.Time               `json:"at"`
}

// webhookRunner holds the delivery engine's state: the deliveries being
// attempted right now (so the loop and a transition never send one twice),
// the retry policy and the loop's wake-up channel. mu is a leaf lock.
type webhookRunner struct {
	// Serialize reading holds and replacing them with a digest. A manual
	// release and the loop waking on reconnect can select the same holds.
	digestMu sync.Mutex

	mu            sync.Mutex
	inflight      map[string]struct{}
	closed        bool
	wg            sync.WaitGroup
	backoff       []time.Duration
	maxRetryAfter time.Duration
	lastPrune     time.Time
	afterDueRead  func([]model.WebhookDelivery)

	kick chan struct{}
	once sync.Once
	sem  chan struct{}
}

func newWebhookRunner() *webhookRunner {
	return &webhookRunner{
		inflight:      make(map[string]struct{}),
		backoff:       append([]time.Duration(nil), defaultWebhookBackoff...),
		maxRetryAfter: webhookMaxRetryAfter,
		kick:          make(chan struct{}, 1),
		sem:           make(chan struct{}, webhookRetryConcurrency),
	}
}

// policy returns the retry delays and the Retry-After cap.
func (r *webhookRunner) policy() ([]time.Duration, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration(nil), r.backoff...), r.maxRetryAfter
}

// setPolicy replaces the retry delays and the Retry-After cap (tests).
func (r *webhookRunner) setPolicy(backoff []time.Duration, maxRetryAfter time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backoff = append([]time.Duration(nil), backoff...)
	r.maxRetryAfter = maxRetryAfter
}

// setAfterDueRead runs fn after DueWebhookDeliveries and before claim (tests).
func (r *webhookRunner) setAfterDueRead(fn func([]model.WebhookDelivery)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.afterDueRead = fn
}

func (r *webhookRunner) onDueRead(due []model.WebhookDelivery) {
	r.mu.Lock()
	fn := r.afterDueRead
	r.mu.Unlock()
	if fn != nil {
		fn(due)
	}
}

func (r *webhookRunner) isClaimed(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.inflight[id]
	return ok
}

// maxAttempts is the first attempt plus one per retry delay.
func (r *webhookRunner) maxAttempts() int {
	backoff, _ := r.policy()
	return len(backoff) + 1
}

// begin registers background work so close can wait for it. It reports false
// once the runner is closed.
func (r *webhookRunner) begin() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	r.wg.Add(1)
	return true
}

func (r *webhookRunner) done() { r.wg.Done() }

// claim marks a delivery as being attempted. It reports false when another
// goroutine already holds it or the runner is closed.
func (r *webhookRunner) claim(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return false
	}
	if _, busy := r.inflight[id]; busy {
		return false
	}
	r.inflight[id] = struct{}{}
	r.wg.Add(1)
	return true
}

// release ends a claim and wakes the loop so it recomputes its next wake-up.
func (r *webhookRunner) release(id string) {
	r.unclaim(id)
	r.wake()
}

// unclaim drops a claim without waking the loop, when a claimed row turns out
// to be settled or not due yet.
func (r *webhookRunner) unclaim(id string) {
	r.mu.Lock()
	delete(r.inflight, id)
	r.mu.Unlock()
	r.wg.Done()
}

func (r *webhookRunner) wake() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// close refuses new work and waits for attempts in flight. The caller has
// already cancelled schedCtx, so an attempt mid-POST returns at once and
// leaves its row pending for the next boot.
func (r *webhookRunner) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.wg.Wait()
}

// webhookDestinations is the single place the engine reads its destinations
// from: config.toml with the runtime overrides applied (see settings.go).
func (o *Orchestrator) webhookDestinations() []config.WebhookDestination {
	return o.conf().Notifications.WebhookDestinations()
}

func (o *Orchestrator) webhookDestination(name string) (config.WebhookDestination, bool) {
	for _, d := range o.webhookDestinations() {
		if d.Name == name {
			return d, true
		}
	}
	return config.WebhookDestination{}, false
}

// WebhookDestinationViews lists the configured destinations without their
// secret URL path or query.
func (o *Orchestrator) WebhookDestinationViews() []WebhookDestinationView {
	return destinationViews(o.webhookDestinations())
}

func destinationViews(dests []config.WebhookDestination) []WebhookDestinationView {
	out := make([]WebhookDestinationView, 0, len(dests))
	for _, d := range dests {
		out = append(out, destinationView(d))
	}
	return out
}

// destinationView is the API form of a destination: the URL reduced to its
// scheme and host, defaults filled in.
func destinationView(d config.WebhookDestination) WebhookDestinationView {
	events := append([]string(nil), d.Events...)
	if len(events) == 0 {
		events = config.WebhookEventNames()
	}
	format := d.Format
	if format == "" {
		format = config.WebhookFormatSlack
	}
	projects := append([]string{}, d.Projects...)
	return WebhookDestinationView{
		Name:             d.Name,
		Endpoint:         config.RedactWebhookURL(d.URL),
		Format:           format,
		Events:           events,
		Projects:         projects,
		Digest:           d.Digest,
		IgnoreQuietHours: d.IgnoreQuietHours,
		Legacy:           d.Legacy,
	}
}

// notifyWebhook records and sends one delivery per channel (webhook
// destination or push device) that wants this transition. It never blocks
// the transition and never changes task state: the work runs on its own
// goroutine, and failures are retried by the delivery loop. The
// task+status+run key prevents the same transition being sent twice when
// several lifecycle paths (transition, finish, abort) converge on it; review
// uses a short window because every settled turn of a run is a new review,
// and goes out only when it is news (reviewIsNews).
//
// needs_input is keyed on the dialog instead, once it has been read
// (deliverTaskWebhook): each question a run asks is a new reason to come
// back, while the same question seen again (herdr reading the agent blocked,
// working and blocked on it) is not. Every channel gets each one, push
// devices and destinations alike: a destination that wants fewer narrows its
// events or takes a digest.
func (o *Orchestrator) notifyWebhook(taskID, runID, title string, status model.TaskStatus, reason string) {
	event := webhookEvent(status)
	if event == "" {
		return
	}
	chans := o.channelsFor(event)
	if len(chans) == 0 {
		return
	}
	key := taskID + "|" + event + "|" + runID
	if status == model.TaskReview {
		// The rule the desktop follows: only a review that is news goes out.
		at := time.Now()
		if !o.hooks.begin() {
			return
		}
		go func() {
			defer o.hooks.done()
			if o.reviewIsNews(o.schedCtx, taskID, runID) && o.claimNotice(key, webhookReviewDedupeTTL) {
				o.deliverTaskWebhook(taskID, runID, title, status, reason, chans, nil, at)
			}
		}()
		return
	}
	if status != model.TaskNeedsInput && !o.claimNotice(key, webhookDedupeTTL) {
		return
	}
	o.sendTaskWebhook(taskID, runID, title, status, reason, chans, nil, time.Now())
}

// notifyNewDialog sends the needs_input notification of a dialog that took
// the place of the one a blocked task showed, with no transition to send it:
// the agent's next question right after an answer, a dialog changed in the
// terminal, or the next startup question. The desktop alerts about it too
// (alertQuestion).
func (o *Orchestrator) notifyNewDialog(taskID, runID, title string, d *model.Dialog) {
	at := time.Now()
	o.alertQuestion(taskID, runID, title, "", d, at)
	chans := o.channelsFor(config.WebhookEventNeedsInput)
	if len(chans) == 0 {
		return
	}
	o.sendTaskWebhook(taskID, runID, title, model.TaskNeedsInput, "", chans, d, at)
}

func (o *Orchestrator) sendTaskWebhook(taskID, runID, title string, status model.TaskStatus, reason string, chans []notifyChannel, dialog *model.Dialog, at time.Time) {
	if !o.hooks.begin() {
		return
	}
	go func() {
		defer o.hooks.done()
		o.deliverTaskWebhook(taskID, runID, title, status, reason, chans, dialog, at)
	}()
}

// noticeMark is when a notification key was sent and how long it suppresses
// the same key.
type noticeMark struct {
	at  time.Time
	ttl time.Duration
}

// claimNotice records key as sent now. It reports false when key was sent
// less than its window ago, so the caller sends nothing.
func (o *Orchestrator) claimNotice(key string, ttl time.Duration) bool {
	now := time.Now()
	o.webhookMu.Lock()
	defer o.webhookMu.Unlock()
	if o.webhookSeen == nil {
		o.webhookSeen = make(map[string]noticeMark)
	}
	for seen, m := range o.webhookSeen {
		if now.Sub(m.at) >= m.ttl {
			delete(o.webhookSeen, seen)
		}
	}
	if m, ok := o.webhookSeen[key]; ok && now.Sub(m.at) < m.ttl {
		return false
	}
	o.webhookSeen[key] = noticeMark{at: now, ttl: ttl}
	return true
}

// noticeSent returns when key was last sent, if it still suppresses itself.
func (o *Orchestrator) noticeSent(key string) (time.Time, bool) {
	o.webhookMu.Lock()
	defer o.webhookMu.Unlock()
	m, ok := o.webhookSeen[key]
	if !ok || time.Since(m.at) >= m.ttl {
		return time.Time{}, false
	}
	return m.at, true
}

// noticeScope names who a run's questions are notified to. Each keeps its
// own record of what it sent, so the one that is silenced or has nothing to
// send does not swallow a question for the other.
type noticeScope string

const (
	// noticeChannels is the push devices and webhook destinations.
	noticeChannels noticeScope = "channels"
	// noticeDesktop is herdr's popup and the alert of an open Delta Agent tab
	// (alertQuestion).
	noticeDesktop noticeScope = "desktop"
)

// dialogNoticePrefix starts every needs_input key of one run.
func dialogNoticePrefix(taskID, runID string) string {
	return taskID + "|" + config.WebhookEventNeedsInput + "|" + runID + "|"
}

// dialogNoticeKey is the needs_input key of the dialog d a run shows, for
// one scope.
func dialogNoticeKey(scope noticeScope, taskID, runID string, d *model.Dialog) string {
	return dialogNoticePrefix(taskID, runID) + string(scope) + "|" + dialogNoticeID(d)
}

// dialogNoticeID tells the questions of a run apart: a dialog's fingerprint,
// except that the question tabs of one form (and its review screen) share
// their step labels, so paging through a form is one notification. A blocked
// agent whose dialog was not recognised has the empty one.
func dialogNoticeID(d *model.Dialog) string {
	switch {
	case d == nil:
		return ""
	case len(d.Steps) > 0:
		labels := make([]string, len(d.Steps))
		for i, s := range d.Steps {
			labels[i] = s.Label
		}
		return "form:" + strings.Join(labels, "\x00")
	default:
		return d.ID
	}
}

// forgetDialogNotices drops what was notified of a run's dialogs once its
// dialog was answered or left the screen: the same question asked again
// later, such as the same command once more, is a new one. The notice of a
// task blocked with no dialog read (one the parser does not know, or a hold
// at the spend limit, which an agent that keeps spending settles into again
// after each interrupt) stays until the next turn, which drops them all
// (newTurn).
func (o *Orchestrator) forgetDialogNotices(taskID, runID string, newTurn bool) {
	if runID == "" {
		return
	}
	prefix := dialogNoticePrefix(taskID, runID)
	held := map[string]bool{
		dialogNoticeKey(noticeChannels, taskID, runID, nil): !newTurn,
		dialogNoticeKey(noticeDesktop, taskID, runID, nil):  !newTurn,
	}
	o.webhookMu.Lock()
	defer o.webhookMu.Unlock()
	for key := range o.webhookSeen {
		if strings.HasPrefix(key, prefix) && !held[key] {
			delete(o.webhookSeen, key)
		}
	}
}

// newDialogLocked reports whether d, about to be cached for the blocked
// task of ar, is a question it was not showing: a dialog in place of none or
// of another (other than the next tab of the same form). Called with o.mu
// held.
func newDialogLocked(ar *activeRun, d *model.Dialog) bool {
	if d == nil || ar.task.Status != model.TaskNeedsInput {
		return false
	}
	return ar.dialog == nil || dialogNoticeID(ar.dialog) != dialogNoticeID(d)
}

// deliverTaskWebhook builds the notification of a task transition made at
// at and dispatches it to the channels. A needs_input notification sent for
// a dialog already read carries it in dialog.
func (o *Orchestrator) deliverTaskWebhook(taskID, runID, fallbackTitle string, status model.TaskStatus, reason string, chans []notifyChannel, dialog *model.Dialog, at time.Time) {
	event := webhookEvent(status)
	// The question a blocked agent asks is the best line of a needs_input
	// notification, on a phone's lock screen above all. The dialog is read
	// from the screen just after the transition, so wait for it briefly.
	// Each question is sent once (dialogNoticeKey).
	if status == model.TaskNeedsInput {
		if dialog == nil {
			var skip bool
			dialog, skip = o.awaitNoticeDialog(noticeChannels, taskID, runID, at, o.timing.notifyDialogWait)
			if skip {
				return
			}
		}
		if !o.claimNotice(dialogNoticeKey(noticeChannels, taskID, runID, dialog), dialogNoticeTTL) {
			return
		}
	}
	ctx, cancel := context.WithTimeout(o.schedCtx, webhookStoreTimeout)
	defer cancel()

	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		if !isStoreNotFound(err) {
			o.log.Warn("webhook: load task", "task", taskID, "err", err)
			return
		}
		task = &model.Task{ID: taskID, Title: fallbackTitle, Status: status}
	}
	if task.Title == "" {
		task.Title = fallbackTitle
	}
	var profile *model.ProfileSummary
	if task.ProfileID != "" {
		profile = o.profileSummary(ctx, task.ProfileID)
	}
	if status == model.TaskFailed && task.Error == "" {
		task.Error = reason
	}
	// Masked before the payload clips the error: a value cut in half would
	// no longer match. dispatch masks the encoded body again.
	masker := o.maskerFor(ctx, task.ProjectID)
	task.Title, task.Error, reason = masker.Mask(task.Title), masker.Mask(task.Error), masker.Mask(reason)
	dialog = maskDialog(masker, dialog)
	o.dispatch(ctx, event, runID, task, chans, o.taskOutbound(event, task, status, reason, profile, dialog), false)
}

// awaitNoticeDialog returns the dialog the needs_input notification of a
// transition at since should carry, waiting up to wait for it to be read. A
// task with no live run has none to wait for.
//
// A dialog already notified to scope is not the answer while time is left.
// Notified before since, it is the previous question still cached (answered
// in the terminal while the agent worked on), and the new one is still to be
// read. Notified at or after since, it was read meanwhile and sent by itself
// (notifyNewDialog). skip then reports that nothing is left to send, as it
// does once Delta Agent shuts down.
func (o *Orchestrator) awaitNoticeDialog(scope noticeScope, taskID, runID string, since time.Time, wait time.Duration) (d *model.Dialog, skip bool) {
	deadline := since.Add(wait)
	for {
		o.mu.Lock()
		cur, live := o.active[taskID]
		live = live && cur.run.ID == runID
		d = nil
		var ruled bool
		if live {
			d = cur.dialog
			// A rule took up a question since: it answered the one the
			// transition is about, or notifies it itself when it could not.
			ruled = !cur.ruleAnsweredAt.IsZero() && !cur.ruleAnsweredAt.Before(since)
		}
		o.mu.Unlock()
		if d == nil && ruled {
			return nil, true
		}
		if d != nil {
			at, sent := o.noticeSent(dialogNoticeKey(scope, taskID, runID, d))
			if !sent {
				return d, false
			}
			if !at.Before(since) {
				return d, true
			}
		}
		if !live || !time.Now().Before(deadline) {
			return d, false
		}
		select {
		case <-o.schedCtx.Done():
			return nil, true
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// startWebhookLoop runs the retry loop from construction until Close, so
// deliveries a previous process left pending resume at boot.
func (o *Orchestrator) startWebhookLoop() {
	if o.st == nil {
		return
	}
	o.hooks.once.Do(func() {
		if !o.hooks.begin() {
			return
		}
		go func() {
			defer o.hooks.done()
			o.webhookLoop(o.schedCtx)
		}()
	})
}

func (o *Orchestrator) webhookLoop(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-o.hooks.kick:
		}
		if ctx.Err() != nil {
			return
		}
		o.pruneWebhookLog(ctx)
		wait := o.runDueWebhooks(ctx)
		if held := o.releaseDueHolds(ctx); held < wait {
			wait = held
		}
		if wait < 10*time.Millisecond {
			wait = 10 * time.Millisecond
		}
		timer.Reset(wait)
	}
}

// runDueWebhooks starts an attempt for every due delivery not already in
// flight and returns how long the loop may sleep before the next one is due.
func (o *Orchestrator) runDueWebhooks(ctx context.Context) time.Duration {
	if o.Offline() {
		return webhookIdleWait
	}
	now := time.Now().UTC()
	due, err := o.st.DueWebhookDeliveries(ctx, now, webhookDueBatch)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("webhook: due deliveries", "err", err)
		}
		return webhookIdleWait
	}
	o.hooks.onDueRead(due)
	for _, d := range due {
		if !o.hooks.claim(d.ID) {
			continue
		}
		fresh, ok := o.claimedDueWebhook(ctx, d.ID, now)
		if !ok {
			o.hooks.unclaim(d.ID)
			continue
		}
		go func(d model.WebhookDelivery) {
			defer o.hooks.release(d.ID)
			select {
			case o.hooks.sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-o.hooks.sem }()
			o.attemptWebhook(d)
		}(*fresh)
	}
	wait := webhookIdleWait
	next, ok, err := o.st.NextWebhookAttemptAt(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("webhook: next attempt", "err", err)
		}
		return wait
	}
	if ok {
		if until := time.Until(next); until < wait {
			wait = until
		}
	}
	if wait < 10*time.Millisecond {
		wait = 10 * time.Millisecond
	}
	return wait
}

// claimedDueWebhook reloads a claimed delivery so an attempt that recorded its
// outcome and released its claim between DueWebhookDeliveries and claim is
// neither sent again once settled nor retried ahead of its new backoff.
func (o *Orchestrator) claimedDueWebhook(ctx context.Context, id string, dueAt time.Time) (*model.WebhookDelivery, bool) {
	d, err := o.st.GetWebhookDelivery(ctx, id)
	if err != nil {
		if !isStoreNotFound(err) && ctx.Err() == nil {
			o.log.Warn("webhook: load delivery", "delivery", id, "err", err)
		}
		return nil, false
	}
	if d.State != model.WebhookPending {
		return nil, false
	}
	if d.NextAttemptAt != nil {
		cur := time.Now().UTC()
		if cur.Before(dueAt) {
			cur = dueAt
		}
		if d.NextAttemptAt.UnixMilli() > cur.UnixMilli() {
			return nil, false
		}
	}
	return d, true
}

// pruneWebhookLog caps the delivery log at boot and then hourly.
func (o *Orchestrator) pruneWebhookLog(ctx context.Context) {
	now := time.Now().UTC()
	o.hooks.mu.Lock()
	if !o.hooks.lastPrune.IsZero() && now.Sub(o.hooks.lastPrune) < webhookPruneEvery {
		o.hooks.mu.Unlock()
		return
	}
	o.hooks.lastPrune = now
	o.hooks.mu.Unlock()
	n, err := o.st.PruneWebhookDeliveries(ctx, now.Add(-webhookLogMaxAge), webhookLogMaxRows)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("webhook: prune delivery log", "err", err)
		}
		return
	}
	if n > 0 {
		o.log.Info("webhook: pruned delivery log", "deleted", n)
	}
}

// attemptWebhook sends one claimed, pending delivery and records the
// outcome: delivered on 2xx; pending with the next backoff on a network
// error, 5xx or 429 while attempts remain; failed otherwise. A shutdown in
// the middle of the POST records nothing, so the row stays pending and the
// next boot tries again.
func (o *Orchestrator) attemptWebhook(d model.WebhookDelivery) {
	if o.Offline() {
		return
	}
	if d.State != model.WebhookPending {
		return
	}
	c, ok := o.notifyChannelNamed(d.Destination)
	if !ok {
		reason := "destination is no longer configured"
		if strings.HasPrefix(d.Destination, pushDevicePrefix) {
			reason = "push device was removed"
		}
		o.recordWebhookAttempt(d, store.WebhookAttempt{
			ID: d.ID, State: model.WebhookFailed, Attempts: d.Attempts,
			LastStatus: d.LastStatus, LastError: reason,
		})
		return
	}
	if c.Format != d.Format {
		// The body was built for the old format: an email body to a chat
		// webhook, or a Slack message to an SMTP server, would fail or
		// read as nonsense.
		o.recordWebhookAttempt(d, store.WebhookAttempt{
			ID: d.ID, State: model.WebhookFailed, Attempts: d.Attempts, LastStatus: d.LastStatus,
			LastError: fmt.Sprintf("the destination's format changed from %s to %s since this was recorded", d.Format, c.Format),
		})
		return
	}
	res := o.deliver(o.schedCtx, c, d.Format, d.Payload)
	if errors.Is(res.err, ErrOffline) || res.err != nil && o.schedCtx.Err() != nil {
		return
	}
	now := time.Now().UTC()
	attempt := store.WebhookAttempt{
		ID: d.ID, Attempts: d.Attempts + 1, LastStatus: res.status, At: now,
	}
	maxAttempts := d.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = o.hooks.maxAttempts()
	}
	switch {
	case res.err == nil:
		attempt.State = model.WebhookDelivered
		attempt.DeliveredAt = &now
	case res.retryable && attempt.Attempts < maxAttempts:
		attempt.State = model.WebhookPending
		attempt.LastError = truncate(res.err.Error(), webhookErrorMaxText)
		next := now.Add(o.webhookRetryDelay(attempt.Attempts, res.retryAfter))
		attempt.NextAttemptAt = &next
	default:
		attempt.State = model.WebhookFailed
		attempt.LastError = truncate(res.err.Error(), webhookErrorMaxText)
	}
	o.recordWebhookAttempt(d, attempt)
	if c.isPush() {
		o.notePushResult(*c.device, res, now)
	}
}

func (o *Orchestrator) recordWebhookAttempt(d model.WebhookDelivery, a store.WebhookAttempt) {
	ctx, cancel := context.WithTimeout(context.Background(), webhookStoreTimeout)
	defer cancel()
	if _, err := o.st.RecordWebhookAttempt(ctx, a); err != nil {
		o.log.Warn("webhook: record attempt", "delivery", d.ID, "err", err)
		return
	}
	attrs := []any{"delivery", d.ID, "destination", d.Destination, "event", d.Event,
		"task", d.TaskID, "attempt", a.Attempts, "status", a.LastStatus}
	switch a.State {
	case model.WebhookFailed:
		o.log.Warn("webhook delivery failed", append(attrs, "err", a.LastError)...)
	case model.WebhookPending:
		o.log.Info("webhook delivery will retry", append(attrs, "err", a.LastError, "next", a.NextAttemptAt)...)
	}
}

// webhookRetryDelay is the backoff after the given number of attempts. A
// Retry-After header can only push it later, never earlier, and is capped.
func (o *Orchestrator) webhookRetryDelay(attempts int, retryAfter time.Duration) time.Duration {
	backoff, maxRetryAfter := o.hooks.policy()
	if len(backoff) == 0 {
		return 0
	}
	i := attempts - 1
	if i < 0 {
		i = 0
	}
	if i >= len(backoff) {
		i = len(backoff) - 1
	}
	delay := backoff[i]
	if retryAfter > maxRetryAfter {
		retryAfter = maxRetryAfter
	}
	if retryAfter > delay {
		delay = retryAfter
	}
	return delay
}

// ListWebhookDeliveries returns the newest deliveries first. limit defaults
// to 50 and is capped at 200.
func (o *Orchestrator) ListWebhookDeliveries(ctx context.Context, q WebhookDeliveryQuery) ([]model.WebhookDelivery, error) {
	state := model.WebhookDeliveryState(strings.ToLower(strings.TrimSpace(q.State)))
	if state != "" && !state.Valid() {
		return nil, fmt.Errorf("%w: state must be pending, delivered or failed", ErrInvalid)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	return o.st.ListWebhookDeliveries(ctx, store.WebhookDeliveryFilter{
		Destination: strings.TrimSpace(q.Destination),
		State:       state,
		TaskID:      strings.TrimSpace(q.TaskID),
		Limit:       limit,
	})
}

// RedeliverWebhook sends a settled delivery again as a new delivery with the
// same destination and payload, linked by redelivery_of. The first attempt
// runs before it returns; a retryable failure continues on the normal
// backoff. A pending delivery cannot be redelivered: it is still retrying.
func (o *Orchestrator) RedeliverWebhook(ctx context.Context, id string) (*model.WebhookDelivery, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	id = strings.TrimSpace(id)
	orig, err := o.st.GetWebhookDelivery(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: webhook delivery %s", ErrNotFound, id)
		}
		return nil, err
	}
	if orig.State == model.WebhookPending {
		return nil, conflict("webhook delivery %s is still pending; it is retried automatically", id)
	}
	if _, ok := o.notifyChannelNamed(orig.Destination); !ok {
		return nil, conflict("webhook destination %q is no longer configured", orig.Destination)
	}
	// A payload stored before masking existed is masked on its way out again.
	masker := o.maskerFor(ctx, orig.ProjectID)
	orig.TaskTitle = masker.Mask(orig.TaskTitle)
	orig.Payload = json.RawMessage(masker.MaskJSON(string(orig.Payload)))
	newDeliveryID := newID("whd_")
	if !o.hooks.claim(newDeliveryID) {
		// Not ErrUnavailable: that maps to herdr_unavailable, which this is not.
		return nil, errors.New("Delta Agent is shutting down; redeliver after it restarts")
	}
	d, err := o.st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		ID:           newDeliveryID,
		ProjectID:    orig.ProjectID,
		Destination:  orig.Destination,
		Event:        orig.Event,
		TaskID:       orig.TaskID,
		RunID:        orig.RunID,
		TaskTitle:    orig.TaskTitle,
		Format:       orig.Format,
		Payload:      orig.Payload,
		MaxAttempts:  o.hooks.maxAttempts(),
		RedeliveryOf: orig.ID,
	})
	if err != nil {
		o.hooks.release(newDeliveryID)
		return nil, err
	}
	o.attemptWebhook(*d)
	o.hooks.release(newDeliveryID)
	return o.st.GetWebhookDelivery(ctx, d.ID)
}

// TestWebhook sends one synthetic event to a destination: the named one, or
// the first configured (the legacy "default" when webhook_url is set). It is
// not logged and never retried. No destination at all is invalid input
// (400); an unknown name is not found; a delivery failure is reported in the
// body so the settings page can show it.
func (o *Orchestrator) TestWebhook(ctx context.Context, destination string) (*WebhookTestResult, error) {
	if o.Offline() {
		return nil, ErrOffline
	}
	dests := o.webhookDestinations()
	if len(dests) == 0 {
		return nil, fmt.Errorf("%w: no webhook destination is configured ([notifications] webhook_url or [[notifications.webhooks]])", ErrInvalid)
	}
	dest := dests[0]
	if name := strings.TrimSpace(destination); name != "" {
		var ok bool
		if dest, ok = o.webhookDestination(name); !ok {
			return nil, fmt.Errorf("%w: webhook destination %q", ErrNotFound, name)
		}
	}
	task := &model.Task{ID: "tsk_webhook_test", Title: "Webhook test", Status: model.TaskStatus(eventTest)}
	c := destinationChannel(dest)
	raw, err := json.Marshal(o.taskOutbound(eventTest, task, model.TaskStatus(eventTest), "", nil, nil).payload(c.Format))
	if err != nil {
		return nil, fmt.Errorf("encode webhook: %w", err)
	}
	res := o.deliver(ctx, c, c.Format, raw)
	result := &WebhookTestResult{OK: res.err == nil, Status: res.status, Destination: dest.Name}
	if res.err != nil {
		result.Error = truncate(res.err.Error(), webhookErrorMaxText)
	}
	return result, nil
}

// webhookPayload builds a task transition's body in one format: the generic
// JSON shape, or a message (Slack, Discord, Teams, ntfy, email, push) with a
// concise title, status, profile, repo and a task link.
func (o *Orchestrator) webhookPayload(format, event string, task *model.Task, status model.TaskStatus, reason string, profile *model.ProfileSummary) any {
	return o.taskOutbound(event, task, status, reason, profile, nil).payload(webhookFormat(format))
}

// taskOutbound is a task transition as a notification. dialog is the
// question a blocked agent asks, when it is known.
func (o *Orchestrator) taskOutbound(event string, task *model.Task, status model.TaskStatus, reason string, profile *model.ProfileSummary, dialog *model.Dialog) outbound {
	title := task.Title
	if title == "" {
		title = task.ID
	}
	link := o.webhookTaskURL(task.ID)
	statusLabel := webhookStatusLabel(status)

	generic := genericWebhookPayload{
		Event: event,
		Task: genericWebhookTask{
			ID: task.ID, Title: title, Status: string(status),
			ProfileID: task.ProfileID, RepoPath: task.RepoPath,
		},
		URL: link,
		At:  time.Now().UTC(),
	}
	if task.Error != "" {
		generic.Task.Error = task.Error
	} else if status == model.TaskFailed && reason != "" {
		generic.Task.Error = reason
	}
	if profile != nil {
		generic.Profile = &genericWebhookProfile{
			ID: profile.ID, Name: profile.Name, Role: profile.Role,
		}
	}

	lines := []string{"Status: " + statusLabel}
	question := dialogLine(dialog)
	if question != "" {
		lines = append(lines, "Question: "+question)
	}
	if profile != nil {
		line := "Profile: " + profile.Name
		if role := strings.TrimSpace(profile.Role); role != "" {
			line += " (" + role + ")"
		}
		lines = append(lines, line)
	}
	if task.RepoPath != "" {
		lines = append(lines, "Repo: "+task.RepoPath)
	}
	detail := ""
	if status == model.TaskFailed {
		detail = strings.TrimSpace(task.Error)
		if detail == "" {
			detail = strings.TrimSpace(reason)
		}
		if detail != "" {
			lines = append(lines, "Error: "+truncate(detail, 240))
		}
	}
	n := notice{
		Event: event, Title: title, Lines: lines, Link: link,
		Path: "/tasks/" + url.PathEscape(task.ID), TaskID: task.ID,
	}
	switch status {
	case model.TaskNeedsInput:
		// The task page opens on the approval.
		n.Path += "#approval"
		n.Summary = "The agent is waiting for your answer."
		if question != "" {
			n.Summary = question
		}
		n.Answers = quickAnswers(dialog)
	case model.TaskReview:
		n.Summary = "The agent finished its turn: reply, check the work or mark it done."
	case model.TaskDone:
		n.Summary = "Marked done."
	case model.TaskFailed:
		n.Summary = "The run failed."
		if detail != "" {
			n.Summary = truncate(detail, 240)
		}
	default:
		n.Summary = "Status: " + statusLabel
	}
	return outbound{notice: n, generic: generic}
}

// dialogLine words a blocked agent's dialog in one line: its title, what it
// is about and the question ("Bash command: rm -rf build · Do you want to
// proceed?").
func dialogLine(d *model.Dialog) string {
	if d == nil {
		return ""
	}
	parts := make([]string, 0, 3)
	head := strings.TrimSpace(d.Title)
	if ctx := dialogFirstLine(d.Context); ctx != "" {
		if head != "" {
			head += ": "
		}
		head += ctx
	}
	if head != "" {
		parts = append(parts, head)
	}
	if q := dialogFirstLine(d.Question); q != "" {
		parts = append(parts, q)
	}
	return truncate(strings.Join(parts, " · "), 300)
}

// dialogFirstLine is the first line of a dialog field, trimmed.
func dialogFirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// webhookFormat normalizes a destination's format; anything unknown is
// Slack, the default.
func webhookFormat(format string) string {
	if f, err := config.NormalizeWebhookFormat(format); err == nil {
		return f
	}
	return config.WebhookFormatSlack
}

// webhookResult is the outcome of one attempt. retryable is set for network
// errors, 5xx and 429 (4xx SMTP replies for email); retryAfter is the parsed
// Retry-After header, if any; gone marks a push subscription the push service
// no longer knows (404, 410). status is the HTTP status, or the SMTP reply
// code for email.
type webhookResult struct {
	status     int
	retryAfter time.Duration
	retryable  bool
	gone       bool
	err        error
}

// deliver sends one body to a channel by its format's transport: an SMTP
// message for email, ntfy's JSON publish (the topic added from the URL), an
// encrypted Web Push message for a device, else a JSON POST.
func (o *Orchestrator) deliver(ctx context.Context, c notifyChannel, format string, body []byte) webhookResult {
	if o.Offline() {
		return webhookResult{err: ErrOffline}
	}
	switch {
	case c.isPush():
		return o.sendPush(ctx, *c.device, body)
	case format == config.WebhookFormatEmail:
		return sendEmail(ctx, c.dest.URL, body)
	case format == config.WebhookFormatNtfy:
		return o.postNtfy(ctx, c.dest.URL, body)
	}
	return o.postJSON(ctx, c.dest.URL, c.dest.URL, body)
}

// postNtfy publishes to the server root with the topic in the body: the
// topic URL itself would take the JSON as the message text.
func (o *Orchestrator) postNtfy(ctx context.Context, rawURL string, body []byte) webhookResult {
	root, topic, err := config.NtfyTopic(rawURL)
	if err != nil {
		return webhookResult{err: errors.New("ntfy destination: " + err.Error())}
	}
	var msg map[string]any
	if err := json.Unmarshal(body, &msg); err != nil || msg == nil {
		return webhookResult{err: errors.New("ntfy destination: the payload is not an ntfy message")}
	}
	msg["topic"] = topic
	raw, err := json.Marshal(msg)
	if err != nil {
		return webhookResult{err: fmt.Errorf("ntfy destination: encode: %w", err)}
	}
	return o.postJSON(ctx, root.String(), rawURL, raw)
}

// postJSON sends one JSON POST to target. Errors never contain the
// destination URL secret: Go's transport errors quote the request URL, and
// its path (or an ntfy topic, or credentials) is usually the secret.
func (o *Orchestrator) postJSON(ctx context.Context, target, secretURL string, body []byte) webhookResult {
	ctx, cancel := context.WithTimeout(ctx, webhookTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return webhookResult{err: errors.New("build webhook request: invalid destination URL")}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "platform-webhook/1")

	client := &http.Client{Timeout: webhookTimeout, Transport: OutboundTransport{Offline: o.Offline}}
	resp, err := client.Do(req)
	if errors.Is(err, ErrOffline) {
		return webhookResult{err: ErrOffline}
	}
	if err != nil {
		return webhookResult{retryable: true, err: sanitizeWebhookError(sanitizeWebhookError(err, target), secretURL)}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return webhookResult{status: resp.StatusCode}
	}
	detail := strings.TrimSpace(string(raw))
	if detail != "" {
		detail = ": " + truncate(detail, webhookErrorMaxText)
	}
	res := webhookResult{
		status: resp.StatusCode,
		err:    fmt.Errorf("webhook returned %s%s", resp.Status, detail),
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		res.retryable = true
		res.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
	}
	return res
}

// sanitizeWebhookError strips the request URL from a transport error.
func sanitizeWebhookError(err error, rawURL string) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return fmt.Errorf("no response within %s", webhookTimeout)
		}
		err = urlErr.Err
	}
	msg := err.Error()
	if rawURL != "" {
		msg = strings.ReplaceAll(msg, rawURL, config.RedactWebhookURL(rawURL))
	}
	return errors.New(msg)
}

// parseRetryAfter reads a Retry-After header: delay seconds or an HTTP date.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		if d := at.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

// webhookTaskURL builds the task link messages carry.
func (o *Orchestrator) webhookTaskURL(taskID string) string {
	return o.publicBaseURL() + "/tasks/" + url.PathEscape(taskID)
}

// publicBaseURL is the origin links in messages point at: [notifications]
// public_url, else [server] public_url, else Delta Agent's own listener
// (platformBaseURL).
func (o *Orchestrator) publicBaseURL() string {
	cfg := o.conf()
	if u := cfg.Notifications.PublicURL; u != "" {
		return u
	}
	if u := cfg.Server.PublicURL; u != "" {
		return u
	}
	return o.platformBaseURL()
}

// platformBaseURL is Delta Agent's own origin from [server] addr, with no
// trailing slash. A wildcard bind is rewritten to 127.0.0.1 because 0.0.0.0
// is neither clickable nor a destination a local client should dial.
func (o *Orchestrator) platformBaseURL() string {
	addr := strings.TrimSpace(o.conf().Server.Addr)
	host, port := addr, ""
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host, port = h, p
	}
	host = strings.Trim(host, "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	authority := host
	if strings.Contains(host, ":") {
		authority = "[" + host + "]"
	}
	if port != "" {
		authority += ":" + port
	}
	return "http://" + authority
}

func webhookEvent(status model.TaskStatus) string {
	switch status {
	case model.TaskNeedsInput:
		return config.WebhookEventNeedsInput
	case model.TaskReview:
		return config.WebhookEventReview
	case model.TaskDone:
		return config.WebhookEventDone
	case model.TaskFailed:
		return config.WebhookEventFailed
	}
	return ""
}

func webhookStatusLabel(status model.TaskStatus) string {
	switch status {
	case model.TaskNeedsInput:
		return "needs input"
	case model.TaskReview:
		return "ready for review"
	case model.TaskDone:
		return "done"
	case model.TaskFailed:
		return "failed"
	}
	return string(status)
}

func isStoreNotFound(err error) bool {
	return errors.Is(err, store.ErrNotFound)
}
