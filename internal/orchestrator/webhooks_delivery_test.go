package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// scriptedHook answers each POST with the next status in its script (the
// last one repeats) and records when each request arrived.
type scriptedHook struct {
	mu         sync.Mutex
	statuses   []int
	retryAfter string
	hits       []time.Time
	bodies     [][]byte
}

func newScriptedHook(t *testing.T, statuses ...int) (*httptest.Server, *scriptedHook) {
	t.Helper()
	h := &scriptedHook{statuses: statuses}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		i := len(h.hits)
		h.hits = append(h.hits, time.Now())
		h.bodies = append(h.bodies, body)
		status := h.statuses[len(h.statuses)-1]
		if i < len(h.statuses) {
			status = h.statuses[i]
		}
		retryAfter := h.retryAfter
		h.mu.Unlock()
		if retryAfter != "" && status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, http.StatusText(status))
	}))
	t.Cleanup(srv.Close)
	return srv, h
}

func (h *scriptedHook) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.hits)
}

func (h *scriptedHook) times() []time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Time(nil), h.hits...)
}

// retryGapTolerance covers timer jitter and next_attempt_at's millisecond
// precision when comparing request arrival times with the configured backoff.
const retryGapTolerance = 5 * time.Millisecond

// fastWebhooks shrinks the retry policy so a test runs in milliseconds.
func fastWebhooks(o *Orchestrator, backoff ...time.Duration) {
	o.hooks.setPolicy(backoff, time.Hour)
}

// waitDeliveries polls the log until ok accepts it.
func waitDeliveries(t *testing.T, st *store.Store, ok func([]model.WebhookDelivery) bool) []model.WebhookDelivery {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		list, err := st.ListWebhookDeliveries(context.Background(), store.WebhookDeliveryFilter{Limit: 100})
		if err != nil {
			t.Fatalf("ListWebhookDeliveries: %v", err)
		}
		if ok(list) {
			return list
		}
		if time.Now().After(deadline) {
			raw, _ := json.MarshalIndent(list, "", "  ")
			t.Fatalf("deliveries never reached the expected state:\n%s", raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func settled(list []model.WebhookDelivery, n int) bool {
	if len(list) != n {
		return false
	}
	for _, d := range list {
		if d.State == model.WebhookPending {
			return false
		}
	}
	return true
}

func TestWebhookRetriesWithBackoffThenDelivers(t *testing.T) {
	srv, hook := newScriptedHook(t, 503, 500, 200)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL + "/services/T1/B2/secret"
		cfg.Notifications.WebhookFormat = config.WebhookFormatGeneric
	})
	backoff := []time.Duration{40 * time.Millisecond, 80 * time.Millisecond, 120 * time.Millisecond}
	fastWebhooks(o, backoff...)
	createWebhookTask(t, st, "tsk_retry", model.TaskRunning)

	o.notifyWebhook("tsk_retry", "run_retry", "Hook task tsk_retry", model.TaskFailed, "boom")
	list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	d := list[0]
	if d.State != model.WebhookDelivered || d.Attempts != 3 || d.MaxAttempts != 4 ||
		d.LastStatus != 200 || d.LastError != "" || d.DeliveredAt == nil || d.NextAttemptAt != nil {
		t.Fatalf("delivery = %+v", d)
	}
	if d.Destination != "default" || d.Event != "failed" || d.TaskID != "tsk_retry" ||
		d.RunID != "run_retry" || d.Format != "generic" || d.TaskTitle != "Hook task tsk_retry" {
		t.Fatalf("delivery identity = %+v", d)
	}
	hits := hook.times()
	if len(hits) != 3 {
		t.Fatalf("hits = %d, want 3", len(hits))
	}
	for i := 1; i < len(hits); i++ {
		if gap := hits[i].Sub(hits[i-1]); gap < backoff[i-1]-retryGapTolerance {
			t.Errorf("retry %d came after %v, want >= %v (tolerance %v)", i, gap, backoff[i-1], retryGapTolerance)
		}
	}
	// Every attempt sent the same recorded bytes.
	hook.mu.Lock()
	for i, body := range hook.bodies {
		if string(body) != string(d.Payload) {
			t.Errorf("attempt %d body differs from the logged payload", i+1)
		}
	}
	hook.mu.Unlock()
	// The URL's secret path is never stored.
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), srv.URL) {
		t.Fatalf("delivery row leaks the destination URL: %s", raw)
	}
}

func TestWebhookGivesUpAfterRetries(t *testing.T) {
	srv, hook := newScriptedHook(t, 502)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
	})
	fastWebhooks(o, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	createWebhookTask(t, st, "tsk_giveup", model.TaskRunning)

	o.notifyWebhook("tsk_giveup", "run_giveup", "t", model.TaskDone, "")
	list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	d := list[0]
	if d.State != model.WebhookFailed || d.Attempts != 4 || d.LastStatus != 502 ||
		!strings.Contains(d.LastError, "502") || d.NextAttemptAt != nil || d.DeliveredAt != nil {
		t.Fatalf("delivery = %+v", d)
	}
	time.Sleep(60 * time.Millisecond)
	if n := hook.count(); n != 4 {
		t.Fatalf("hits = %d, want 4 (one attempt plus three retries)", n)
	}
}

func TestWebhookDoesNotRetryClientErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv, hook := newScriptedHook(t, status, 200)
			o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
				cfg.Notifications.WebhookURL = srv.URL
			})
			fastWebhooks(o, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
			createWebhookTask(t, st, "tsk_4xx", model.TaskRunning)

			o.notifyWebhook("tsk_4xx", "run_4xx", "t", model.TaskNeedsInput, "")
			list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
			if d := list[0]; d.State != model.WebhookFailed || d.Attempts != 1 || d.LastStatus != status {
				t.Fatalf("delivery = %+v", d)
			}
			time.Sleep(80 * time.Millisecond)
			if n := hook.count(); n != 1 {
				t.Fatalf("hits = %d, want 1", n)
			}
		})
	}
}

func TestWebhookHonoursRetryAfterWithinCap(t *testing.T) {
	// A 429 is retried, and Retry-After pushes the next attempt out.
	srv, hook := newScriptedHook(t, 429, 200)
	hook.retryAfter = "2"
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
	})
	fastWebhooks(o, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	createWebhookTask(t, st, "tsk_429", model.TaskRunning)

	o.notifyWebhook("tsk_429", "run_429", "t", model.TaskDone, "")
	list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool {
		return len(l) == 1 && l[0].Attempts == 1
	})
	d := list[0]
	if d.State != model.WebhookPending || d.LastStatus != 429 || d.NextAttemptAt == nil {
		t.Fatalf("after 429 = %+v", d)
	}
	if wait := d.NextAttemptAt.Sub(d.UpdatedAt); wait < 1900*time.Millisecond || wait > 2100*time.Millisecond {
		t.Fatalf("Retry-After 2 scheduled the retry %v later", wait)
	}

	// A Retry-After beyond the cap is clamped to the cap.
	srv2, hook2 := newScriptedHook(t, 429, 200)
	hook2.retryAfter = "3600"
	o2, st2 := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv2.URL
	})
	o2.hooks.setPolicy([]time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}, 100*time.Millisecond)
	createWebhookTask(t, st2, "tsk_cap", model.TaskRunning)
	o2.notifyWebhook("tsk_cap", "run_cap", "t", model.TaskDone, "")
	list = waitDeliveries(t, st2, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	if d := list[0]; d.State != model.WebhookDelivered || d.Attempts != 2 {
		t.Fatalf("capped retry = %+v", d)
	}
	hits := hook2.times()
	// next_attempt_at is stored truncated to the millisecond, so the retry
	// may fire up to 1ms before the 100ms cap.
	if gap := hits[1].Sub(hits[0]); gap < 99*time.Millisecond || gap > 2*time.Second {
		t.Fatalf("capped Retry-After gap = %v, want about 100ms", gap)
	}
}

func TestWebhookNetworkErrorIsRetriedWithoutLeakingURL(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL + "/services/T1/B2/secret?token=hush"
	dead.Close()
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = deadURL
	})
	fastWebhooks(o, 10*time.Millisecond, 10*time.Millisecond, 10*time.Millisecond)
	createWebhookTask(t, st, "tsk_net", model.TaskRunning)

	o.notifyWebhook("tsk_net", "run_net", "t", model.TaskFailed, "x")
	list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	d := list[0]
	if d.State != model.WebhookFailed || d.Attempts != 4 || d.LastStatus != 0 || d.LastError == "" {
		t.Fatalf("delivery = %+v", d)
	}
	if strings.Contains(d.LastError, "secret") || strings.Contains(d.LastError, "hush") {
		t.Fatalf("last_error leaks the URL: %q", d.LastError)
	}
}

func TestWebhookMultipleDestinations(t *testing.T) {
	legacy, legacyHook := newScriptedHook(t, 200)
	ops, opsHook := newScriptedHook(t, 200)
	quiet, quietHook := newScriptedHook(t, 200)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = legacy.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatSlack
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "ops", URL: ops.URL, Format: config.WebhookFormatGeneric, Events: []string{"failed"}},
			{Name: "quiet", URL: quiet.URL, Format: config.WebhookFormatGeneric, Events: []string{"done"}},
		}
	})
	createWebhookTask(t, st, "tsk_multi", model.TaskRunning)

	o.notifyWebhook("tsk_multi", "run_1", "t", model.TaskNeedsInput, "")
	waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	o.notifyWebhook("tsk_multi", "run_1", "t", model.TaskFailed, "boom")
	list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 3) })

	byDest := map[string][]model.WebhookDelivery{}
	for _, d := range list {
		if d.State != model.WebhookDelivered {
			t.Fatalf("delivery = %+v", d)
		}
		byDest[d.Destination] = append(byDest[d.Destination], d)
	}
	if len(byDest["default"]) != 2 || len(byDest["ops"]) != 1 || len(byDest["quiet"]) != 0 {
		t.Fatalf("deliveries by destination = %v", byDest)
	}
	if legacyHook.count() != 2 || opsHook.count() != 1 || quietHook.count() != 0 {
		t.Fatalf("hits legacy=%d ops=%d quiet=%d", legacyHook.count(), opsHook.count(), quietHook.count())
	}
	// Each destination gets its own payload shape.
	opsRow := byDest["ops"][0]
	var generic genericWebhookPayload
	if err := json.Unmarshal(opsRow.Payload, &generic); err != nil || generic.Event != "failed" ||
		opsRow.Format != "generic" {
		t.Fatalf("ops payload = %s (%v)", opsRow.Payload, err)
	}
	for _, d := range byDest["default"] {
		if d.Format != "slack" || !strings.Contains(string(d.Payload), `"text"`) {
			t.Fatalf("default payload = %s", d.Payload)
		}
	}

	// Test per destination: the named one is hit, an unknown name is 404.
	result, err := o.TestWebhook(context.Background(), "quiet")
	if err != nil || !result.OK || result.Destination != "quiet" || quietHook.count() != 1 {
		t.Fatalf("test quiet = %+v %v (hits %d)", result, err, quietHook.count())
	}
	if _, err := o.TestWebhook(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("test unknown = %v", err)
	}
	if result, err := o.TestWebhook(context.Background(), ""); err != nil || result.Destination != "default" {
		t.Fatalf("test default = %+v %v", result, err)
	}

	views := o.WebhookDestinationViews()
	if len(views) != 3 || views[0].Name != "default" || !views[0].Legacy ||
		views[1].Endpoint != ops.URL || views[2].Events[0] != "done" {
		t.Fatalf("views = %+v", views)
	}
}

// A retry left pending when the process stops resumes when the next process
// opens the same database.
func TestWebhookPendingRetryResumesAfterRestart(t *testing.T) {
	srv, hook := newScriptedHook(t, 503, 200)
	path := filepath.Join(t.TempDir(), "restart.db")
	cfg := config.Defaults()
	cfg.UI.Notifications = false
	cfg.Notifications.WebhookURL = srv.URL

	writeTestStoreTemplate(t, path)
	st1, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	o1 := New(Deps{Config: cfg, Store: st1, Bus: events.New()})
	o1.hooks.setPolicy([]time.Duration{300 * time.Millisecond, time.Hour, time.Hour}, time.Hour)
	createWebhookTask(t, st1, "tsk_resume", model.TaskRunning)
	o1.notifyWebhook("tsk_resume", "run_resume", "t", model.TaskDone, "")
	waitDeliveries(t, st1, func(l []model.WebhookDelivery) bool {
		return len(l) == 1 && l[0].Attempts == 1 && l[0].State == model.WebhookPending
	})
	o1.Close()
	if err := st1.Close(); err != nil {
		t.Fatal(err)
	}
	if n := hook.count(); n != 1 {
		t.Fatalf("hits before restart = %d", n)
	}

	st2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st2.Close() })
	o2 := New(Deps{Config: cfg, Store: st2, Bus: events.New()})
	t.Cleanup(o2.Close)
	list := waitDeliveries(t, st2, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	if d := list[0]; d.State != model.WebhookDelivered || d.Attempts != 2 || d.LastStatus != 200 {
		t.Fatalf("after restart = %+v", d)
	}
	if n := hook.count(); n != 2 {
		t.Fatalf("hits after restart = %d", n)
	}
}

// Close aborts a POST in flight without recording it: the row stays pending
// with no attempt counted, for the next boot.
func TestWebhookCloseLeavesDeliveryPending(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
	})
	createWebhookTask(t, st, "tsk_close", model.TaskRunning)
	o.notifyWebhook("tsk_close", "run_close", "t", model.TaskDone, "")
	waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return len(l) == 1 })
	start := time.Now()
	o.Close()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close waited %v for an in-flight POST", elapsed)
	}
	list, err := st.ListWebhookDeliveries(context.Background(), store.WebhookDeliveryFilter{})
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %v %v", list, err)
	}
	if d := list[0]; d.State != model.WebhookPending || d.Attempts != 0 {
		t.Fatalf("after close = %+v", d)
	}
}

func TestRedeliverWebhook(t *testing.T) {
	srv, hook := newScriptedHook(t, 400, 200)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
	})
	createWebhookTask(t, st, "tsk_redeliver", model.TaskRunning)
	ctx := context.Background()

	o.notifyWebhook("tsk_redeliver", "run_r", "t", model.TaskFailed, "x")
	list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	orig := list[0]
	if orig.State != model.WebhookFailed || orig.LastStatus != 400 {
		t.Fatalf("original = %+v", orig)
	}

	again, err := o.RedeliverWebhook(ctx, orig.ID)
	if err != nil {
		t.Fatalf("RedeliverWebhook: %v", err)
	}
	if again.ID == orig.ID || again.RedeliveryOf != orig.ID || again.State != model.WebhookDelivered ||
		again.Attempts != 1 || again.LastStatus != 200 || string(again.Payload) != string(orig.Payload) ||
		again.Destination != orig.Destination || again.TaskID != orig.TaskID || again.Event != orig.Event {
		t.Fatalf("redelivery = %+v", again)
	}
	if hook.count() != 2 {
		t.Fatalf("hits = %d", hook.count())
	}
	// The original keeps its own history.
	if got, _ := st.GetWebhookDelivery(ctx, orig.ID); got.State != model.WebhookFailed {
		t.Fatalf("original after redelivery = %+v", got)
	}

	if _, err := o.RedeliverWebhook(ctx, "whd_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing = %v", err)
	}
	pending, err := st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		Destination: "default", Event: "done", TaskID: "tsk_redeliver", Format: "slack",
		Payload: json.RawMessage(`{}`), MaxAttempts: 4,
		NextAttemptAt: webhookTimePtr(time.Now().Add(time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.RedeliverWebhook(ctx, pending.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending redelivery = %v", err)
	}
	gone, err := st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		Destination: "removed", Event: "done", TaskID: "tsk_redeliver", Format: "slack",
		Payload: json.RawMessage(`{}`), MaxAttempts: 4, State: model.WebhookFailed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.RedeliverWebhook(ctx, gone.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("removed destination redelivery = %v", err)
	}

	if _, err := o.ListWebhookDeliveries(ctx, WebhookDeliveryQuery{State: "sent"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad state filter = %v", err)
	}
	rows, err := o.ListWebhookDeliveries(ctx, WebhookDeliveryQuery{State: "failed", Destination: "default"})
	if err != nil || len(rows) != 1 || rows[0].ID != orig.ID {
		t.Fatalf("failed default rows = %+v %v", rows, err)
	}
}

// A pending delivery whose destination was removed from the config fails on
// its next attempt instead of retrying forever.
func TestWebhookPendingForRemovedDestinationFails(t *testing.T) {
	o, st := newWebhookOrchestrator(t, nil)
	ctx := context.Background()
	d, err := st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
		Destination: "removed", Event: "done", TaskID: "tsk_x", Format: "slack",
		Payload: json.RawMessage(`{}`), MaxAttempts: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	o.hooks.wake()
	list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
	if got := list[0]; got.ID != d.ID || got.State != model.WebhookFailed || got.Attempts != 0 ||
		!strings.Contains(got.LastError, "no longer configured") {
		t.Fatalf("delivery = %+v", got)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"":    0,
		"0":   0,
		"-3":  0,
		"7":   7 * time.Second,
		"abc": 0,
		now.Add(90 * time.Second).Format(http.TimeFormat): 90 * time.Second,
		now.Add(-time.Minute).Format(http.TimeFormat):     0,
	}
	for in, want := range cases {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

// When an in-flight attempt records its outcome and releases its claim after
// runDueWebhooks read the due rows and before it claims each one, a settled
// delivery must not be sent twice and a rescheduled retry must wait for its
// new backoff without being lost.
func TestWebhookAttemptFinishingBetweenDueReadAndClaim(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		wantState model.WebhookDeliveryState
	}{
		{name: "delivered", status: http.StatusOK, wantState: model.WebhookDelivered},
		{name: "failed", status: http.StatusBadRequest, wantState: model.WebhookFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			finishFirst := make(chan struct{})
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hits.Add(1) == 1 {
					entered <- struct{}{}
					select {
					case <-finishFirst:
					case <-r.Context().Done():
					}
				}
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(func() {
				select {
				case <-finishFirst:
				default:
					close(finishFirst)
				}
				srv.Close()
			})

			o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
				cfg.Notifications.WebhookURL = srv.URL
			})
			createWebhookTask(t, st, "tsk_settled_race", model.TaskRunning)

			var hookOnce sync.Once
			interleaved := make(chan struct{})
			o.hooks.setAfterDueRead(func(due []model.WebhookDelivery) {
				if len(due) != 1 {
					return
				}
				hookOnce.Do(func() {
					id := due[0].ID
					close(finishFirst)
					deadline := time.Now().Add(testWaitBound(t))
					for o.hooks.isClaimed(id) && time.Now().Before(deadline) {
						time.Sleep(time.Millisecond)
					}
					close(interleaved)
				})
			})

			o.notifyWebhook("tsk_settled_race", "run_settled_race", "t", model.TaskDone, "")
			select {
			case <-entered:
			case <-time.After(testWaitBound(t)):
				t.Fatal("first attempt never started")
			}
			o.hooks.wake()
			select {
			case <-interleaved:
			case <-time.After(testWaitBound(t)):
				t.Fatal("retry loop never read the due delivery while in flight")
			}

			list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
			time.Sleep(80 * time.Millisecond)
			if got := hits.Load(); got != 1 {
				t.Fatalf("hits = %d, want 1", got)
			}
			if d := list[0]; d.State != tc.wantState || d.Attempts != 1 {
				t.Fatalf("delivery = %+v", d)
			}
		})
	}

	t.Run("rescheduled_retry", func(t *testing.T) {
		const backoff = 120 * time.Millisecond
		entered := make(chan struct{}, 1)
		finishFirst := make(chan struct{})
		var (
			mu          sync.Mutex
			hits        int
			firstDoneAt time.Time
			secondAt    time.Time
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			hits++
			n := hits
			if n == 2 {
				secondAt = time.Now()
			}
			mu.Unlock()
			if n == 1 {
				entered <- struct{}{}
				select {
				case <-finishFirst:
				case <-r.Context().Done():
				}
				mu.Lock()
				firstDoneAt = time.Now()
				mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(func() {
			select {
			case <-finishFirst:
			default:
				close(finishFirst)
			}
			srv.Close()
		})

		o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
			cfg.Notifications.WebhookURL = srv.URL
		})
		fastWebhooks(o, backoff, backoff, backoff)
		createWebhookTask(t, st, "tsk_retry_race", model.TaskRunning)

		var hookOnce sync.Once
		interleaved := make(chan struct{})
		o.hooks.setAfterDueRead(func(due []model.WebhookDelivery) {
			if len(due) != 1 {
				return
			}
			hookOnce.Do(func() {
				id := due[0].ID
				close(finishFirst)
				deadline := time.Now().Add(testWaitBound(t))
				for o.hooks.isClaimed(id) && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				close(interleaved)
			})
		})

		o.notifyWebhook("tsk_retry_race", "run_retry_race", "t", model.TaskDone, "")
		select {
		case <-entered:
		case <-time.After(testWaitBound(t)):
			t.Fatal("first attempt never started")
		}
		o.hooks.wake()
		select {
		case <-interleaved:
		case <-time.After(testWaitBound(t)):
			t.Fatal("retry loop never read the due delivery while in flight")
		}

		list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
		time.Sleep(60 * time.Millisecond)
		mu.Lock()
		gotHits, gap := hits, secondAt.Sub(firstDoneAt)
		mu.Unlock()
		if gotHits != 2 {
			t.Fatalf("hits = %d, want 2", gotHits)
		}
		if gap < backoff-retryGapTolerance {
			t.Fatalf("retry fired %v after the first attempt, want >= %v", gap, backoff-retryGapTolerance)
		}
		if d := list[0]; d.State != model.WebhookDelivered || d.Attempts != 2 {
			t.Fatalf("delivery = %+v", d)
		}
	})

	t.Run("due_retry", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		finishFirst := make(chan struct{})
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hits.Add(1) == 1 {
				entered <- struct{}{}
				select {
				case <-finishFirst:
				case <-r.Context().Done():
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(func() {
			select {
			case <-finishFirst:
			default:
				close(finishFirst)
			}
			srv.Close()
		})

		o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
			cfg.Notifications.WebhookURL = srv.URL
		})
		fastWebhooks(o, 0)
		createWebhookTask(t, st, "tsk_due_retry_race", model.TaskRunning)

		var hookOnce sync.Once
		interleaved := make(chan struct{})
		o.hooks.setAfterDueRead(func(due []model.WebhookDelivery) {
			if len(due) != 1 {
				return
			}
			hookOnce.Do(func() {
				id := due[0].ID
				close(finishFirst)
				deadline := time.Now().Add(testWaitBound(t))
				for o.hooks.isClaimed(id) && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				close(interleaved)
			})
		})

		o.notifyWebhook("tsk_due_retry_race", "run_due_retry_race", "t", model.TaskDone, "")
		select {
		case <-entered:
		case <-time.After(testWaitBound(t)):
			t.Fatal("first attempt never started")
		}
		o.hooks.wake()
		select {
		case <-interleaved:
		case <-time.After(testWaitBound(t)):
			t.Fatal("retry loop never read the due delivery while in flight")
		}

		list := waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 1) })
		time.Sleep(60 * time.Millisecond)
		if got := hits.Load(); got != 2 {
			t.Fatalf("hits = %d, want 2", got)
		}
		if d := list[0]; d.State != model.WebhookDelivered || d.Attempts != 2 {
			t.Fatalf("delivery = %+v", d)
		}
	})
}

func webhookTimePtr(t time.Time) *time.Time { return &t }
