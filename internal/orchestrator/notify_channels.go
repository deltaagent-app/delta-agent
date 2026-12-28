package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// Notification channels: where one webhook or push notification goes, and
// the routing every channel shares (events, projects, digest, quiet hours).
//
// A channel is a webhook destination (config.toml with the settings
// overrides) or a push device (the database, cached in o.push). Its name keys
// the delivery log and the holds: a destination's name or a device's id. A
// push device with an owner is that person's channel (notify_people.go): it
// takes only what reaches its owner, in their quiet hours.
//
// dispatch decides per channel: skip it (wrong event, project or person),
// hold the notification (quiet hours, or a digest interval), or record a
// delivery and make its first attempt. The delivery loop releases what is held as one
// digest delivery per channel (releaseDueHolds).

// notifyChannel is one place a notification goes.
type notifyChannel struct {
	Name             string
	Format           string
	Events           []string
	Projects         []string
	Digest           time.Duration
	IgnoreQuietHours bool
	// dest is set for a webhook destination, device for a push device.
	dest   config.WebhookDestination
	device *model.PushDevice
	// owner is the account a personal push device belongs to; "" for a
	// shared channel. quiet is the owner's own quiet hours, nil for the
	// server's.
	owner string
	quiet *config.QuietHours
}

// quietUntil applies the quiet hours the channel follows at now.
func (c notifyChannel) quietUntil(server config.QuietHours, now time.Time) (time.Time, bool) {
	if c.quiet != nil {
		return c.quiet.QuietUntil(now)
	}
	return server.QuietUntil(now)
}

func (c notifyChannel) isPush() bool { return c.device != nil }

// label is the destination name or the device label.
func (c notifyChannel) label() string {
	if c.device != nil && c.device.Label != "" {
		return c.device.Label
	}
	return c.Name
}

// wants reports whether the channel subscribes to event.
func (c notifyChannel) wants(event string) bool {
	if c.device == nil {
		return c.dest.Wants(event)
	}
	return slices.Contains(c.Events, event)
}

// wantsProject applies the channel's project filter.
func (c notifyChannel) wantsProject(projectID string, instanceWide bool) bool {
	return config.ProjectsInclude(c.Projects, projectID, instanceWide)
}

func destinationChannel(d config.WebhookDestination) notifyChannel {
	return notifyChannel{
		Name: d.Name, Format: webhookFormat(d.Format), Events: d.Events, Projects: d.Projects,
		Digest: d.DigestInterval(), IgnoreQuietHours: d.IgnoreQuietHours, dest: d,
	}
}

func deviceChannel(d model.PushDevice) notifyChannel {
	dev := d
	return notifyChannel{
		Name: d.ID, Format: formatWebPush, Events: d.Events, Projects: d.Projects,
		Digest: config.DigestInterval(d.Digest), IgnoreQuietHours: d.IgnoreQuietHours, device: &dev,
	}
}

// notifyChannels lists every channel: the webhook destinations in config
// order, then the push devices. A personal device whose owner is disabled,
// gone or has push switched off is no channel: nothing reaches it, and what
// it held is dropped.
func (o *Orchestrator) notifyChannels() []notifyChannel {
	dests := o.webhookDestinations()
	devices := o.pushDevices()
	people := o.notifyPeople()
	out := make([]notifyChannel, 0, len(dests)+len(devices))
	for _, d := range dests {
		out = append(out, destinationChannel(d))
	}
	for _, d := range devices {
		c := deviceChannel(d)
		if d.UserID != "" {
			p, ok := people[d.UserID]
			if !ok || p.ref.Disabled || !p.prefs.Push {
				continue
			}
			c.owner, c.quiet = d.UserID, p.quiet
		}
		out = append(out, c)
	}
	return out
}

// channelsFor lists the channels that subscribe to event. The project filter
// is applied later, by dispatch, once the event's project is known.
func (o *Orchestrator) channelsFor(event string) []notifyChannel {
	var out []notifyChannel
	for _, c := range o.notifyChannels() {
		if c.wants(event) {
			out = append(out, c)
		}
	}
	return out
}

// notifyChannelNamed finds a channel by destination name or device id.
func (o *Orchestrator) notifyChannelNamed(name string) (notifyChannel, bool) {
	for _, c := range o.notifyChannels() {
		if c.Name == name {
			return c, true
		}
	}
	return notifyChannel{}, false
}

// dispatch sends one notification to every channel that takes it. task names
// the delivery's task and project (a pause passes a task-less stand-in whose
// title is the headline); instanceWide marks an event of no single project,
// which every project filter lets through. A personal channel takes it only
// when it reaches its owner (audienceFor). The work runs on the caller's
// goroutine; each first attempt runs on its own.
func (o *Orchestrator) dispatch(ctx context.Context, event, runID string, task *model.Task, chans []notifyChannel, msg outbound, instanceWide bool) {
	if o.Offline() {
		return
	}
	maxAttempts := o.hooks.maxAttempts()
	// The payload carries the task's title and error, which an agent can
	// fill: it is masked before it is stored or sent (redact.go).
	masker := o.maskerFor(ctx, task.ProjectID)
	title := masker.Mask(task.Title)
	now := time.Now()
	serverQuiet := o.conf().Notifications.QuietHours
	// Read once, and only when a personal channel asks.
	var aud *audience
	for _, c := range chans {
		if !c.wantsProject(task.ProjectID, instanceWide) {
			continue
		}
		if c.owner != "" {
			if aud == nil {
				o.freshNotifyPeople(ctx)
				a := audience{private: msg.private}
				if msg.private == "" {
					a = o.audienceFor(ctx, event, task)
				}
				aud = &a
			}
			if p, ok := o.notifyPerson(c.owner); !ok || !aud.reaches(p) {
				continue
			}
		}
		quietEnd, quiet := c.quietUntil(serverQuiet, now)
		switch {
		case quiet && !c.IgnoreQuietHours:
			o.holdNotification(ctx, c, event, runID, task, msg, model.HoldQuietHours, quietEnd)
			continue
		case c.Digest > 0:
			o.holdNotification(ctx, c, event, runID, task, msg, model.HoldDigest, time.Time{})
			continue
		}
		raw, err := json.Marshal(msg.payload(c.Format))
		if err != nil {
			o.log.Warn("webhook: encode payload", "destination", c.Name, "task", task.ID, "event", event, "err", err)
			continue
		}
		raw = []byte(masker.MaskJSON(string(raw)))
		// Claim before the row exists, so the loop cannot pick it up too.
		id := newID("whd_")
		if !o.hooks.claim(id) {
			return
		}
		d, err := o.st.CreateWebhookDelivery(ctx, model.WebhookDelivery{
			ID:          id,
			ProjectID:   task.ProjectID,
			Destination: c.Name,
			Event:       event,
			TaskID:      task.ID,
			RunID:       runID,
			TaskTitle:   title,
			Format:      c.Format,
			Payload:     raw,
			MaxAttempts: maxAttempts,
		})
		if err != nil {
			// Without a row there is nothing to retry: send once, as before
			// the log existed, rather than drop the notification.
			o.log.Warn("webhook: record delivery", "destination", c.Name, "task", task.ID, "err", err)
			go func(c notifyChannel) {
				defer o.hooks.release(id)
				if res := o.deliver(o.schedCtx, c, c.Format, raw); res.err != nil {
					o.log.Warn("webhook delivery failed", "destination", c.Name, "task", task.ID,
						"event", event, "status", res.status, "err", res.err)
				}
			}(c)
			continue
		}
		// Channels are attempted side by side: a slow one never delays
		// another.
		go func(d model.WebhookDelivery) {
			defer o.hooks.release(d.ID)
			o.attemptWebhook(d)
		}(*d)
	}
}

// holdNotification stores one notification for a channel to send later, as
// part of a digest. Holding never fails the caller: a store error is logged
// and the notification is dropped, like a delivery without a row would be.
func (o *Orchestrator) holdNotification(ctx context.Context, c notifyChannel, event, runID string, task *model.Task, msg outbound, reason string, quietEnd time.Time) {
	masker := o.maskerFor(ctx, task.ProjectID)
	h := model.NotificationHold{
		Channel:   c.Name,
		ProjectID: task.ProjectID,
		Event:     event,
		TaskID:    task.ID,
		RunID:     runID,
		Title:     clip(masker.Mask(msg.notice.Title), 300),
		Summary:   clip(masker.Mask(msg.notice.Summary), 300),
		Path:      msg.notice.Path,
		Reason:    reason,
	}
	if err := o.st.HoldNotification(ctx, h); err != nil {
		o.log.Warn("notification: hold", "channel", c.Name, "task", task.ID, "event", event, "err", err)
		return
	}
	attrs := []any{"channel", c.Name, "task", task.ID, "event", event, "reason", reason}
	if !quietEnd.IsZero() {
		attrs = append(attrs, "until", quietEnd)
	}
	o.log.Debug("notification held", attrs...)
	// The loop recomputes when the next digest is due.
	o.hooks.wake()
}

// holdRelease is when a channel's held notifications go out: its digest
// interval after the oldest, and not before a quiet time it honours ends.
// held reports quiet hours as the reason the channel waits now.
func holdRelease(c notifyChannel, oldest, now time.Time, quietEnd time.Time, quiet bool) (time.Time, string) {
	at := oldest.Add(c.Digest)
	if quiet && !c.IgnoreQuietHours {
		if quietEnd.After(at) {
			at = quietEnd
		}
		return at, model.HoldQuietHours
	}
	return at, model.HoldDigest
}

// releaseDueHolds sends every channel's held notifications that are due, one
// digest delivery per channel, drops the holds of channels that are gone, and
// returns how long the loop may sleep before the next one is due.
func (o *Orchestrator) releaseDueHolds(ctx context.Context) time.Duration {
	if o.Offline() {
		return webhookIdleWait
	}
	wait := webhookIdleWait
	held, err := o.st.HeldChannels(ctx)
	if err != nil {
		if ctx.Err() == nil {
			o.log.Warn("notification: held channels", "err", err)
		}
		return wait
	}
	if len(held) == 0 {
		return wait
	}
	chans := make(map[string]notifyChannel)
	for _, c := range o.notifyChannels() {
		chans[c.Name] = c
	}
	gone := false
	now := time.Now()
	serverQuiet := o.conf().Notifications.QuietHours
	for _, h := range held {
		c, ok := chans[h.Channel]
		if !ok {
			gone = true
			continue
		}
		quietEnd, quiet := c.quietUntil(serverQuiet, now)
		at, _ := holdRelease(c, h.Oldest, now, quietEnd, quiet)
		if now.Before(at) {
			if until := at.Sub(now); until < wait {
				wait = until
			}
			continue
		}
		o.releaseChannel(ctx, c)
	}
	if gone {
		names := make([]string, 0, len(chans))
		for name := range chans {
			names = append(names, name)
		}
		if n, err := o.st.DeleteHoldsExcept(ctx, names); err != nil {
			o.log.Warn("notification: drop holds of removed channels", "err", err)
		} else if n > 0 {
			o.log.Info("notification: dropped holds of removed channels", "deleted", n)
		}
	}
	return wait
}

// releaseChannel turns everything a channel holds into one digest delivery
// and makes its first attempt. It returns how many notifications it sent.
func (o *Orchestrator) releaseChannel(ctx context.Context, c notifyChannel) int {
	o.hooks.digestMu.Lock()
	defer o.hooks.digestMu.Unlock()
	if o.Offline() {
		return 0
	}
	holds, err := o.st.ListHolds(ctx, c.Name)
	if err != nil {
		o.log.Warn("notification: list holds", "channel", c.Name, "err", err)
		return 0
	}
	if len(holds) == 0 {
		return 0
	}
	msg := o.digestOutbound(holds)
	raw, err := json.Marshal(msg.payload(c.Format))
	if err != nil {
		o.log.Warn("notification: encode digest", "channel", c.Name, "err", err)
		return 0
	}
	ids := make([]string, 0, len(holds))
	projects := map[string]bool{}
	for _, h := range holds {
		ids = append(ids, h.ID)
		projects[h.ProjectID] = true
	}
	d := model.WebhookDelivery{
		ID:          newID("whd_"),
		Destination: c.Name,
		Event:       eventDigest,
		TaskID:      msg.notice.TaskID,
		TaskTitle:   msg.notice.Title,
		Format:      c.Format,
		Payload:     raw,
		MaxAttempts: o.hooks.maxAttempts(),
	}
	if len(projects) == 1 {
		d.ProjectID = holds[0].ProjectID
	}
	if !o.hooks.claim(d.ID) {
		return 0
	}
	stored, err := o.st.ReleaseHolds(ctx, ids, &d)
	if err != nil {
		o.hooks.release(d.ID)
		o.log.Warn("notification: release holds", "channel", c.Name, "err", err)
		return 0
	}
	o.log.Info("notification digest", "channel", c.Name, "count", len(holds), "delivery", d.ID)
	go func(d model.WebhookDelivery) {
		defer o.hooks.release(d.ID)
		o.attemptWebhook(d)
	}(*stored)
	return len(holds)
}

// HeldChannelView is one channel's held notifications for the settings page.
type HeldChannelView struct {
	Channel string `json:"channel"`
	Kind    string `json:"kind"`
	Label   string `json:"label"`
	// Owner names the account a personal push device belongs to.
	Owner     *model.PersonRef `json:"owner,omitempty"`
	Count     int              `json:"count"`
	Since     time.Time        `json:"since"`
	ReleaseAt time.Time        `json:"release_at"`
	Reason    string           `json:"reason"`
}

// QuietState is whether quiet hours hold notifications now.
type QuietState struct {
	Active bool       `json:"active"`
	Until  *time.Time `json:"until,omitempty"`
}

// HeldNotifications is GET /api/notifications/held.
type HeldNotifications struct {
	Quiet QuietState        `json:"quiet"`
	Held  []HeldChannelView `json:"held"`
}

// HeldNotifications reports the quiet state and what every channel p may
// see holds: the shared channels and, for a signed-in person, their own
// devices (an admin's view holds everyone's). The quiet state is the quiet
// hours p follows: a person's own, else the server's.
func (o *Orchestrator) HeldNotifications(ctx context.Context, p Person) (*HeldNotifications, error) {
	now := time.Now()
	serverQuiet := o.conf().Notifications.QuietHours
	followed := serverQuiet
	if person, ok := o.notifyPerson(p.UserID); ok && p.signedIn() {
		followed = person.quietHours(serverQuiet)
	}
	quietEnd, quiet := followed.QuietUntil(now)
	out := &HeldNotifications{Quiet: QuietState{Active: quiet}, Held: []HeldChannelView{}}
	if quiet {
		end := quietEnd.UTC()
		out.Quiet.Until = &end
	}
	held, err := o.st.HeldChannels(ctx)
	if err != nil {
		return nil, err
	}
	for _, h := range held {
		c, ok := o.notifyChannelNamed(h.Channel)
		if !ok || !p.sees(c.owner) {
			// A removed channel's holds are dropped by the next loop pass.
			continue
		}
		chEnd, chQuiet := c.quietUntil(serverQuiet, now)
		at, reason := holdRelease(c, h.Oldest, now, chEnd, chQuiet)
		kind := "webhook"
		if c.isPush() {
			kind = "push"
		}
		out.Held = append(out.Held, HeldChannelView{
			Channel: c.Name, Kind: kind, Label: c.label(), Owner: o.personRef(c.owner), Count: h.Count,
			Since: h.Oldest, ReleaseAt: at.UTC(), Reason: reason,
		})
	}
	return out, nil
}

// ReleaseHeld sends what one channel holds, or every channel p may see when
// channel is empty, now, whatever the quiet hours and digest intervals say.
// A person releases only the shared channels and their own devices. It
// returns how many notifications went out.
func (o *Orchestrator) ReleaseHeld(ctx context.Context, p Person, channel string) (int, error) {
	if o.Offline() {
		return 0, ErrOffline
	}
	channel = strings.TrimSpace(channel)
	var chans []notifyChannel
	if channel != "" {
		c, ok := o.notifyChannelNamed(channel)
		if !ok || !p.sees(c.owner) {
			return 0, fmt.Errorf("%w: notification channel %q", ErrNotFound, channel)
		}
		chans = []notifyChannel{c}
	} else {
		held, err := o.st.HeldChannels(ctx)
		if err != nil {
			return 0, err
		}
		for _, h := range held {
			if c, ok := o.notifyChannelNamed(h.Channel); ok && p.sees(c.owner) {
				chans = append(chans, c)
			}
		}
	}
	total := 0
	for _, c := range chans {
		total += o.releaseChannel(ctx, c)
	}
	return total, nil
}
