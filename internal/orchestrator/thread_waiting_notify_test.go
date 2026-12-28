package orchestrator

import (
	"net/http"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// agent_waiting for a reason that sends none by default: silent until it is
// switched on, then once for each new wait, and silent about what waited
// already.
func TestAgentWaitingForEveryReason(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusOK)
	w := newStartWorld(t)
	o := w.o
	holdFollowUpLoop(t, o)
	setConfig(o, func(c *config.Config) {
		c.Notifications.Webhooks = []config.WebhookDestination{{Name: "team", URL: srv.URL, Format: config.WebhookFormatGeneric, Events: []string{config.WebhookEventAgentWaiting}}}
	})
	old := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	thread := agentThread(t, o, chatOwner, model.AutonomyAsk, w.project.ID)
	writes(t, o, chatOwner, old, whichFormat)
	o.lookForWaiting(t.Context(), nil)
	assertNoWebhook(t, ch)

	setConfig(o, func(c *config.Config) { c.Notifications.AgentWaitingEveryReason = true })
	o.lookForWaiting(t.Context(), nil) // the first look
	assertNoWebhook(t, ch)

	writes(t, o, chatOwner, thread, whichFormat)
	o.lookForWaiting(t.Context(), nil)
	body := string(waitWebhook(t, ch).body)
	if !strings.Contains(body, `"reason":"reply"`) || !strings.Contains(body, "/agent/"+thread+"?waiting=1") || strings.Contains(body, "format") || strings.Contains(body, "Atlas") {
		t.Fatalf("sent %s", body)
	}
	o.lookForWaiting(t.Context(), nil)
	assertNoWebhook(t, ch) // once, however the watch and the test take turns
}

// The push of a thread that waits is headed by its title alone: the event's
// label says the same words.
func TestAgentWaitingHeadline(t *testing.T) {
	n := notice{Event: config.WebhookEventAgentWaiting, Title: "An Agent thread waits for you"}
	if got := n.headline(); got != n.Title {
		t.Errorf("headline %q", got)
	}
}
