package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func newWebhookOrchestrator(t *testing.T, mutate func(*config.Config)) (*Orchestrator, *store.Store) {
	t.Helper()
	st := newTestStore(t)
	cfg := config.Defaults()
	cfg.Agents.Default = "claude"
	cfg.UI.Notifications = false
	if mutate != nil {
		mutate(&cfg)
	}
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	t.Cleanup(o.Close)
	return o, st
}

type webhookCapture struct {
	body        []byte
	contentType string
}

func newWebhookServer(t *testing.T, status int) (*httptest.Server, <-chan webhookCapture) {
	t.Helper()
	ch := make(chan webhookCapture, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		ch <- webhookCapture{body: body, contentType: r.Header.Get("Content-Type")}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, ch
}

func waitWebhook(t *testing.T, ch <-chan webhookCapture) webhookCapture {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(testWaitBound(t)):
		t.Fatal("webhook was not delivered")
		return webhookCapture{}
	}
}

func assertNoWebhook(t *testing.T, ch <-chan webhookCapture) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("unexpected webhook payload: %s", got.body)
	case <-time.After(200 * time.Millisecond):
	}
}

func createWebhookTask(t *testing.T, st *store.Store, id string, status model.TaskStatus) *model.AgentProfile {
	t.Helper()
	ctx := context.Background()
	profile, err := st.CreateProfile(ctx, model.AgentProfile{
		ID: "prf_" + id, Name: "Hook agent", Role: "Reviewer",
	})
	if err != nil {
		t.Fatalf("CreateProfile: %v", err)
	}
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: "Hook task " + id, Prompt: "do it",
		RepoPath: "/repo/hook", AgentKind: "claude", Status: status,
		ProfileID: profile.ID,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return profile
}

func TestWebhookSlackPayloadsForTransitions(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatSlack
		cfg.Notifications.WebhookEvents = config.WebhookEventNames()
	})
	createWebhookTask(t, st, "tsk_hook", model.TaskRunning)

	for _, status := range []model.TaskStatus{
		model.TaskNeedsInput, model.TaskReview, model.TaskDone, model.TaskFailed,
	} {
		event := webhookEvent(status)
		if err := st.SetTaskStatus(context.Background(), "tsk_hook", status, ""); err != nil {
			t.Fatal(err)
		}
		o.notifyWebhook("tsk_hook", "run_"+event, "Hook task tsk_hook", status, "boom")
		got := waitWebhook(t, ch)
		if !strings.Contains(got.contentType, "application/json") {
			t.Errorf("%s content type = %q", event, got.contentType)
		}
		var payload struct {
			Text   string           `json:"text"`
			Blocks []map[string]any `json:"blocks"`
		}
		if err := json.Unmarshal(got.body, &payload); err != nil {
			t.Fatalf("%s decode: %v (%s)", event, err, got.body)
		}
		for _, want := range []string{
			"[" + event + "]", "Hook task tsk_hook", "Profile: Hook agent (Reviewer)",
			"/repo/hook", "http://127.0.0.1:8789/tasks/tsk_hook",
		} {
			if !strings.Contains(payload.Text, want) {
				t.Errorf("%s slack text missing %q: %q", event, want, payload.Text)
			}
		}
		if len(payload.Blocks) == 0 {
			t.Errorf("%s slack payload has no blocks", event)
		}
		if status == model.TaskFailed && !strings.Contains(payload.Text, "Error: boom") {
			t.Errorf("failed slack text missing error: %q", payload.Text)
		}
	}
}

func TestWebhookGenericPayloads(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusNoContent)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatGeneric
		cfg.Notifications.WebhookEvents = config.WebhookEventNames()
	})
	createWebhookTask(t, st, "tsk_generic", model.TaskRunning)

	for _, status := range []model.TaskStatus{
		model.TaskNeedsInput, model.TaskReview, model.TaskDone, model.TaskFailed,
	} {
		event := webhookEvent(status)
		if err := st.SetTaskStatus(context.Background(), "tsk_generic", status, ""); err != nil {
			t.Fatal(err)
		}
		o.notifyWebhook("tsk_generic", "run_"+event, "Hook task tsk_generic", status, "reason-"+event)
		got := waitWebhook(t, ch)
		var payload genericWebhookPayload
		if err := json.Unmarshal(got.body, &payload); err != nil {
			t.Fatalf("%s decode: %v (%s)", event, err, got.body)
		}
		if payload.Event != event {
			t.Errorf("event = %q, want %q", payload.Event, event)
		}
		if payload.Task.ID != "tsk_generic" || payload.Task.Status != string(status) ||
			payload.Task.RepoPath != "/repo/hook" || payload.Task.ProfileID != "prf_tsk_generic" {
			t.Errorf("%s task = %+v", event, payload.Task)
		}
		if payload.Profile == nil || payload.Profile.ID != "prf_tsk_generic" ||
			payload.Profile.Name != "Hook agent" || payload.Profile.Role != "Reviewer" {
			t.Errorf("%s profile = %+v", event, payload.Profile)
		}
		if payload.URL != "http://127.0.0.1:8789/tasks/tsk_generic" {
			t.Errorf("%s url = %q", event, payload.URL)
		}
		if payload.At.IsZero() {
			t.Errorf("%s at is zero", event)
		}
		if status == model.TaskFailed && payload.Task.Error != "reason-failed" {
			t.Errorf("failed error = %q", payload.Task.Error)
		}
	}
}

func TestWebhookDisabledByURLOrEvent(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatSlack
		cfg.Notifications.WebhookEvents = []string{config.WebhookEventDone}
	})
	createWebhookTask(t, st, "tsk_filtered", model.TaskNeedsInput)

	o.notifyWebhook("tsk_filtered", "run_filtered", "Hook task tsk_filtered", model.TaskNeedsInput, "")
	o.notifyWebhook("tsk_filtered", "run_filtered", "Hook task tsk_filtered", model.TaskFailed, "nope")
	assertNoWebhook(t, ch)

	// A configured URL with all events still delivers.
	o.notifyWebhook("tsk_filtered", "run_done", "Hook task tsk_filtered", model.TaskDone, "")
	got := waitWebhook(t, ch)
	if !strings.Contains(string(got.body), "[done]") {
		t.Fatalf("done payload = %s", got.body)
	}

	disabled, _ := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = ""
		cfg.Notifications.WebhookEvents = config.WebhookEventNames()
	})
	// No local server is involved; the empty URL must short-circuit.
	disabled.notifyWebhook("tsk_filtered", "run_off", "Hook task tsk_filtered", model.TaskDone, "")
}

func TestWebhookDedupeAndNonBlocking(t *testing.T) {
	var mu sync.Mutex
	var hits int
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		<-release // hold the delivery open to prove the caller never waits
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookEvents = config.WebhookEventNames()
	})
	createWebhookTask(t, st, "tsk_block", model.TaskRunning)

	start := time.Now()
	o.notifyWebhook("tsk_block", "run_block", "Hook task tsk_block", model.TaskNeedsInput, "")
	o.notifyWebhook("tsk_block", "run_block", "Hook task tsk_block", model.TaskNeedsInput, "")
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("notifyWebhook blocked for %v", elapsed)
	}

	deadline := time.Now().Add(testWaitBound(t))
	for {
		mu.Lock()
		n := hits
		mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("webhook hits = %d, want 1", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	n := hits
	mu.Unlock()
	if n != 1 {
		t.Fatalf("duplicate webhook delivery: hits = %d", n)
	}
}

func TestWebhookTestEndpoint(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusAccepted)
	o, _ := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = srv.URL
		cfg.Notifications.WebhookFormat = config.WebhookFormatGeneric
	})
	result, err := o.TestWebhook(context.Background(), "")
	if err != nil {
		t.Fatalf("TestWebhook: %v", err)
	}
	if !result.OK || result.Status != http.StatusAccepted || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
	got := waitWebhook(t, ch)
	var payload genericWebhookPayload
	if err := json.Unmarshal(got.body, &payload); err != nil {
		t.Fatalf("decode test payload: %v", err)
	}
	if payload.Event != "test" || payload.Task.Title != "Webhook test" {
		t.Fatalf("test payload = %+v", payload)
	}

	failing, failCh := newWebhookServer(t, http.StatusInternalServerError)
	o2, _ := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.WebhookURL = failing.URL
	})
	result, err = o2.TestWebhook(context.Background(), "")
	if err != nil {
		t.Fatalf("TestWebhook failing server: %v", err)
	}
	_ = waitWebhook(t, failCh)
	if result.OK || result.Status != http.StatusInternalServerError || result.Error == "" {
		t.Fatalf("failing result = %+v", result)
	}

	o3, _ := newWebhookOrchestrator(t, nil)
	if _, err := o3.TestWebhook(context.Background(), ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unconfigured TestWebhook = %v, want ErrInvalid", err)
	}
}
