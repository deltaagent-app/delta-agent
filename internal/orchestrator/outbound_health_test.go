package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/issuetracker"
	"deltaagent.app/delta-agent/internal/model"
)

func TestOutboundChecks(t *testing.T) {
	refused, _ := newScriptedHook(t, 404)
	fine, _ := newScriptedHook(t, 200)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "ops", URL: refused.URL + "/hooks/hush", Format: config.WebhookFormatGeneric},
			{Name: "team", URL: fine.URL, Format: config.WebhookFormatGeneric},
			{Name: "quiet", URL: fine.URL, Format: config.WebhookFormatGeneric, Events: []string{"done"}},
		}
	})
	fastWebhooks(o, time.Millisecond)
	createWebhookTask(t, st, "tsk_out", model.TaskRunning)
	o.notifyWebhook("tsk_out", "run_1", "t", model.TaskFailed, "boom")
	waitDeliveries(t, st, func(l []model.WebhookDelivery) bool { return settled(l, 2) })

	ctx := context.Background()
	project := createTestProject(t, o, "Atlas", t.TempDir())
	o.trackerNew = func(issuetracker.Config) (issuetracker.Client, error) {
		return nil, errors.New("github: 401 Bad credentials")
	}
	if _, err := st.PutIssueTracker(ctx, model.IssueTracker{
		ProjectID: project.ID, Provider: "github", Repo: "acme/atlas", Enabled: true,
		ImportStatus: model.IssueTriage,
	}); err != nil {
		t.Fatalf("PutIssueTracker: %v", err)
	}
	if err := st.RecordIssueTrackerSync(ctx, project.ID, nil, time.Now(), "github: 401 Bad credentials"); err != nil {
		t.Fatalf("RecordIssueTrackerSync: %v", err)
	}

	byID := map[string]health.Check{}
	for _, c := range o.OutboundChecks(ctx) {
		if c.Group != "outbound" {
			t.Fatalf("check %s in group %q", c.ID, c.Group)
		}
		byID[c.ID] = c
	}

	ops := byID["outbound.webhook.ops"]
	if ops.Status != health.Warn || !strings.Contains(ops.Summary, "HTTP 404") || ops.Fix == nil ||
		ops.Fix.Link != "/settings#notifications" || ops.Detail == "" {
		t.Fatalf("ops = %+v", ops)
	}
	for _, c := range byID {
		if strings.Contains(c.Summary+c.Detail+c.Explain, "hush") {
			t.Fatalf("check %s shows the secret URL path: %+v", c.ID, c)
		}
		// The panel words each text from its catalogue, as the English says it.
		if i18n.Render(c.TitleMsg) != c.Title || i18n.Render(c.SummaryMsg) != c.Summary || i18n.Render(c.ExplainMsg) != c.Explain {
			t.Fatalf("check %s: its messages do not word its text: %+v", c.ID, c)
		}
		if f := c.Fix; f != nil && (i18n.Render(f.TextMsg) != f.Text || i18n.Render(f.LinkLabelMsg) != f.LinkLabel) {
			t.Fatalf("check %s: its fix's messages do not word its text: %+v", c.ID, f)
		}
	}
	if c := byID["outbound.webhook.team"]; c.Status != health.OK || !strings.Contains(c.Summary, "went through") {
		t.Fatalf("team = %+v", c)
	}
	if c := byID["outbound.webhook.quiet"]; c.Status != health.OK || !strings.Contains(c.Summary, "nothing sent yet") {
		t.Fatalf("quiet = %+v", c)
	}
	tracker := byID["outbound.tracker."+project.ID]
	if tracker.Status != health.Warn || !strings.Contains(tracker.Summary, "github acme/atlas (Atlas)") ||
		tracker.Detail != "github: 401 Bad credentials" || tracker.Fix == nil {
		t.Fatalf("tracker = %+v", tracker)
	}
}
