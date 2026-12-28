package orchestrator

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
)

// OutboundChecks are Settings › Health's checks of the features that reach
// other services: webhook destinations, push devices and issue trackers. Each
// reads the result the feature already stored (a delivery, a push, a sync), so
// the checks send nothing. The errors they show are the ones the API already
// serves, which never carry a URL or a token.
func (o *Orchestrator) OutboundChecks(ctx context.Context) []health.Check {
	var out []health.Check
	out = append(out, o.webhookChecks(ctx)...)
	out = append(out, o.pushChecks()...)
	out = append(out, o.trackerChecks(ctx)...)
	return out
}

const outboundGroup = health.GroupOutbound

// The outbound checks. {name} is a webhook destination's name and
// {endpoint} its host; {ago} words how long ago with {n}: "now", "min",
// "hours" or "days".
var (
	placeNotifications = i18n.Define("server.health.place.notifications", "Notifications",
		"Settings › Health: a place in the panel a fix links to (Settings › Notifications).")
	placeIssues = i18n.Define("server.health.place.issues", "Issues",
		"Settings › Health: a place in the panel a fix links to (the Issues page).")
	msgWebhookTitle = i18n.Define("server.health.outbound.webhook.title", "Webhook {name}",
		"Settings › Health: the title of a webhook destination's check. {name} is the destination's name.")
	msgWebhookUnread = i18n.Define("server.health.outbound.webhook.unread", "webhook {name} ({endpoint}): its deliveries could not be read",
		"Settings › Health: a check's finding, in lower case like the other findings. {endpoint} is a host name.")
	msgWebhookIdle = i18n.Define("server.health.outbound.webhook.idle", "webhook {name} ({endpoint}): nothing sent yet",
		"Settings › Health: a webhook destination has had no notification to send.")
	msgWebhookFailed = i18n.Define("server.health.outbound.webhook.failed",
		"webhook {name} ({endpoint}): the last delivery failed ({answered, select, yes {HTTP {status}} other {no answer}})",
		"Settings › Health: a check's finding. {status} is an HTTP status code such as 404.")
	msgWebhookFailedExplain = i18n.Define("server.health.outbound.webhook.failed.explain",
		"Notifications to this destination are not arriving. Delta Agent tried {tries, plural, one {once} other {# times}} before it gave up on the {event} message.",
		"Settings › Health: what a failed webhook delivery means. {event} is the notification's event name, such as failed or review.")
	msgWebhookFailedFix = i18n.Define("server.health.outbound.webhook.failed.fix",
		"Check the destination's URL, send a test, then Redeliver from its delivery log",
		"Settings › Health: a fix. Redeliver is a button in the delivery log: use the panel's word for it.")
	msgWebhookRetrying = i18n.Define("server.health.outbound.webhook.retrying",
		"webhook {name} ({endpoint}): {count, plural, one {# delivery} other {# deliveries}} waiting to be retried",
		"Settings › Health: a check's finding.")
	msgWebhookRetryingExplain = i18n.Define("server.health.outbound.webhook.retrying.explain",
		"The destination refused or did not answer; Delta Agent tries again with a growing delay.",
		"Settings › Health: what webhook deliveries waiting to be retried means.")
	msgWebhookRetryingFix = i18n.Define("server.health.outbound.webhook.retrying.fix", "Look at its delivery log",
		"Settings › Health: a fix that links to Settings › Notifications.")
	msgWebhookOK = i18n.Define("server.health.outbound.webhook.ok", "webhook {name} ({endpoint}): the last delivery went through",
		"Settings › Health: a check's finding.")
	msgPushTitle = i18n.Define("server.health.outbound.push.title", "Push to {named, select, yes {{device}} other {a device}}",
		"Settings › Health: the title of a push device's check. {device} is the device's name.")
	msgPushFailed = i18n.Define("server.health.outbound.push.failed",
		"push to {named, select, yes {{device}} other {a device}} failed {ago, select, now {just now} min {{n} min ago} hours {{n} h ago} other {{n, plural, one {# day ago} other {# days ago}}}}",
		"Settings › Health: a check's finding, in lower case like the other findings. {device} is the device's name; {n} counts minutes, hours or days.")
	msgPushFailedExplain = i18n.Define("server.health.outbound.push.failed.explain",
		"That device gets no notifications until a push goes through. A browser that dropped its subscription has to turn push on again.",
		"Settings › Health: what a failed push means.")
	msgPushFailedFix = i18n.Define("server.health.outbound.push.failed.fix",
		"Send it a test; if that fails, remove the device and turn push on again on it",
		"Settings › Health: a fix that links to Settings › Notifications.")
	msgTrackersTitle = i18n.Define("server.health.outbound.trackers.title", "Issue trackers",
		"Settings › Health: the title of the check of the links to GitHub, GitLab, Linear or Jira Cloud issues.")
	msgTrackersUnread = i18n.Define("server.health.outbound.trackers.unread", "the issue tracker links could not be read",
		"Settings › Health: a check's finding.")
	msgTrackerTitle = i18n.Define("server.health.outbound.tracker.title", "Issue tracker",
		"Settings › Health: the title of a project's issue tracker check.")
	msgTrackerFailed = i18n.Define("server.health.outbound.tracker.failed", "issue tracker {name}: the last sync failed",
		"Settings › Health: a check's finding. {name} is the tracker, its repository and project, such as github acme/api (API).")
	msgTrackerFailedExplain = i18n.Define("server.health.outbound.tracker.failed.explain",
		"Issues stop mirroring both ways until a sync goes through; Delta Agent keeps trying. A token that expired or lost access is the usual cause.",
		"Settings › Health: what a failed issue tracker sync means.")
	msgTrackerFailedFix = i18n.Define("server.health.outbound.tracker.failed.fix",
		"Open the project's Issues page, then the tracker's settings, and test the connection",
		"Settings › Health: a fix that links to the Issues page.")
	msgTrackerNew = i18n.Define("server.health.outbound.tracker.new", "issue tracker {name}: not synced yet",
		"Settings › Health: a check's finding. {name} is the tracker, its repository and project.")
	msgTrackerSynced = i18n.Define("server.health.outbound.tracker.synced",
		"issue tracker {name}: synced {ago, select, now {just now} min {{n} min ago} hours {{n} h ago} other {{n, plural, one {# day ago} other {# days ago}}}}",
		"Settings › Health: a check's finding. {name} is the tracker, its repository and project; {n} counts minutes, hours or days.")
)

func notificationsFix(m i18n.Message) *health.Fix {
	return health.NewFix(m, nil).WithLink("/settings#notifications", placeNotifications)
}

// webhookChecks reports each destination's latest finished delivery.
func (o *Orchestrator) webhookChecks(ctx context.Context) []health.Check {
	var out []health.Check
	for _, d := range o.WebhookDestinationViews() {
		args := i18n.Args{"name": d.Name, "endpoint": d.Endpoint}
		c := health.Check{ID: "outbound.webhook." + d.Name, Group: outboundGroup}
		c.Title, c.TitleMsg = msgWebhookTitle.Say(args)
		deliveries, err := o.ListWebhookDeliveries(ctx, WebhookDeliveryQuery{Destination: d.Name, Limit: 10})
		if err != nil {
			c.Status = health.Info
			c.Summary, c.SummaryMsg = msgWebhookUnread.Say(args)
			c.Detail = err.Error()
			out = append(out, c)
			continue
		}
		var last *model.WebhookDelivery
		retrying := 0
		for i := range deliveries {
			switch deliveries[i].State {
			case model.WebhookDelivered, model.WebhookFailed:
				if last == nil {
					last = &deliveries[i]
				}
			case model.WebhookPending:
				if deliveries[i].Attempts > 0 {
					retrying++
				}
			}
		}
		switch {
		case last == nil && retrying == 0:
			c.Status = health.OK
			c.Summary, c.SummaryMsg = msgWebhookIdle.Say(args)
		case last != nil && last.State == model.WebhookFailed:
			c.Status = health.Warn
			args["answered"], args["status"] = "no", strconv.Itoa(last.LastStatus)
			if last.LastStatus > 0 {
				args["answered"] = "yes"
			}
			c.Summary, c.SummaryMsg = msgWebhookFailed.Say(args)
			c.Explain, c.ExplainMsg = msgWebhookFailedExplain.Say(i18n.Args{"tries": last.Attempts, "event": last.Event})
			c.Detail = last.LastError
			c.Fix = notificationsFix(msgWebhookFailedFix)
		case retrying > 0:
			c.Status = health.Info
			args["count"] = retrying
			c.Summary, c.SummaryMsg = msgWebhookRetrying.Say(args)
			c.Explain, c.ExplainMsg = msgWebhookRetryingExplain.Say(nil)
			c.Fix = notificationsFix(msgWebhookRetryingFix)
		default:
			c.Status = health.OK
			c.Summary, c.SummaryMsg = msgWebhookOK.Say(args)
		}
		out = append(out, c)
	}
	return out
}

// pushChecks reports push devices whose last push failed after their last
// success: the browser's push service refused it, or the subscription ended.
func (o *Orchestrator) pushChecks() []health.Check {
	var out []health.Check
	for _, d := range o.pushDevices() {
		if d.LastError == "" || d.LastErrorAt == nil {
			continue
		}
		if d.LastSuccessAt != nil && !d.LastSuccessAt.Before(*d.LastErrorAt) {
			continue
		}
		args := healthAgo(*d.LastErrorAt)
		args["device"], args["named"] = d.Label, "yes"
		if d.Label == "" {
			args["named"] = "no"
		}
		c := health.Check{ID: "outbound.push." + d.ID, Group: outboundGroup, Status: health.Warn, Detail: d.LastError}
		c.Title, c.TitleMsg = msgPushTitle.Say(args)
		c.Summary, c.SummaryMsg = msgPushFailed.Say(args)
		c.Explain, c.ExplainMsg = msgPushFailedExplain.Say(nil)
		c.Fix = notificationsFix(msgPushFailedFix)
		out = append(out, c)
	}
	return out
}

// trackerChecks reports each enabled issue tracker's last sync.
func (o *Orchestrator) trackerChecks(ctx context.Context) []health.Check {
	trackers, err := o.st.ListIssueTrackers(ctx)
	if err != nil {
		c := health.Check{ID: "outbound.trackers", Group: outboundGroup, Status: health.Info, Detail: err.Error()}
		c.Title, c.TitleMsg = msgTrackersTitle.Say(nil)
		c.Summary, c.SummaryMsg = msgTrackersUnread.Say(nil)
		return []health.Check{c}
	}
	var out []health.Check
	for _, t := range trackers {
		if !t.Enabled {
			continue
		}
		name := fmt.Sprintf("%s %s", t.Provider, t.Repo)
		if p, err := o.st.GetProject(ctx, t.ProjectID); err == nil && p != nil {
			name += " (" + p.Name + ")"
		}
		c := health.Check{ID: "outbound.tracker." + t.ProjectID, Group: outboundGroup}
		c.Title, c.TitleMsg = msgTrackerTitle.Say(nil)
		switch {
		case t.LastError != "":
			c.Status = health.Warn
			c.Summary, c.SummaryMsg = msgTrackerFailed.Say(i18n.Args{"name": name})
			c.Explain, c.ExplainMsg = msgTrackerFailedExplain.Say(nil)
			c.Detail = t.LastError
			c.Fix = health.NewFix(msgTrackerFailedFix, nil).WithLink("/issues", placeIssues)
		case t.LastSyncAt == nil:
			c.Status = health.OK
			c.Summary, c.SummaryMsg = msgTrackerNew.Say(i18n.Args{"name": name})
		default:
			c.Status = health.OK
			args := healthAgo(*t.LastSyncAt)
			args["name"] = name
			c.Summary, c.SummaryMsg = msgTrackerSynced.Say(args)
		}
		out = append(out, c)
	}
	return out
}

// healthAgo is a rough "5 min ago", as the {ago} and {n} of a message.
func healthAgo(t time.Time) i18n.Args {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return i18n.Args{"ago": "now", "n": 0}
	case d < time.Hour:
		return i18n.Args{"ago": "min", "n": int(d.Minutes())}
	case d < 48*time.Hour:
		return i18n.Args{"ago": "hours", "n": int(d.Hours())}
	default:
		return i18n.Args{"ago": "days", "n": int(d.Hours() / 24)}
	}
}
