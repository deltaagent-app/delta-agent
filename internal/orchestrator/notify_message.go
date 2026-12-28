package orchestrator

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
)

// Outbound notifications in channel-neutral form, and their rendering into
// every format a webhook destination or a push device takes. The generic
// format keeps its own structured body per event; every other format renders
// from the notice.

const (
	// formatWebPush is the delivery format of a push device. No destination
	// can name it.
	formatWebPush = "webpush"
	// eventDigest is the delivery event of held notifications sent together.
	// It has no task and cannot be subscribed to.
	eventDigest = "digest"
	// eventTest is a synthetic test event; it is neither logged nor held.
	eventTest = "test"

	// digestMaxItems bounds the lines a digest lists; the rest are counted.
	digestMaxItems = 25
	// pushBodyMax and pushTitleMax keep a push payload far below the 4 KB
	// the push services accept after encryption.
	pushBodyMax  = 900
	pushTitleMax = 200
	// pushActionLabelMax bounds an answer button's label; the notification
	// shortens it further to fit.
	pushActionLabelMax = 60
	// quickAnswerMaxOptions is the most options a dialog may have for its
	// push to offer answer buttons.
	quickAnswerMaxOptions = 4
)

// notice is one notification as every format but generic renders it.
type notice struct {
	Event string
	// Title is the headline: a task title, a schedule name, a pause line.
	Title string
	// Lines are detail lines shown before the link ("Status: …").
	Lines []string
	// Link is where the notification opens, absolute; Path is the same
	// place relative to Delta Agent's origin, for push.
	Link string
	Path string
	// Trailer are lines after the link.
	Trailer []string
	// Summary is one short line: a push body, a digest entry.
	Summary string
	// TaskID ties the notification to a task; empty for a pause, a bake-off
	// or a digest.
	TaskID string
	// Tag tells the pushes of one event apart when they have no task: a push
	// replaces the one before it with the same tag.
	Tag string
	// Answers are the replies a push offers as notification buttons, for a
	// needs_input whose dialog is a simple approval (quickAnswers); nil
	// otherwise. Only the push format carries them.
	Answers *pushDialog
}

// outbound is one notification ready for any channel.
type outbound struct {
	notice  notice
	generic any
	// private is the owner of the private thread it is about: among the
	// personal channels only theirs take it.
	private string
}

// payload renders the notification for one delivery format.
func (m outbound) payload(format string) any {
	switch format {
	case config.WebhookFormatGeneric:
		return m.generic
	case config.WebhookFormatDiscord:
		return discordPayload(m.notice)
	case config.WebhookFormatTeams:
		return teamsPayload(m.notice)
	case config.WebhookFormatNtfy:
		return ntfyPayload(m.notice)
	case config.WebhookFormatEmail:
		return emailPayload(m.notice)
	case formatWebPush:
		return pushPayload(m.notice)
	}
	return slackPayload(m.notice)
}

// eventLabel words an event for headlines.
func eventLabel(event string) string {
	switch event {
	case config.WebhookEventNeedsInput:
		return "Needs input"
	case config.WebhookEventReview:
		return "Ready for review"
	case config.WebhookEventDone:
		return "Done"
	case config.WebhookEventFailed:
		return "Failed"
	case config.WebhookEventScheduleBlocked:
		return "Schedule held"
	case config.WebhookEventPause:
		return "Pause"
	case config.WebhookEventSpendAlert:
		return "Spend alert"
	case config.WebhookEventBakeOffReady:
		return "Bake-off ready to compare"
	case config.WebhookEventAgentSchedule:
		return "Agent schedule"
	case config.WebhookEventAgentWaiting:
		return "Agent waits for you"
	case eventDigest:
		return "Digest"
	case eventTest:
		return "Test"
	}
	return event
}

// headline is "Needs input · Fix the login form".
func (n notice) headline() string {
	// Its title says it all; the label would say it a second time.
	if n.Event == config.WebhookEventAgentWaiting {
		return n.Title
	}
	return eventLabel(n.Event) + " · " + n.Title
}

// urgent marks the events a human should act on now.
func (n notice) urgent() bool {
	return n.Event == config.WebhookEventNeedsInput || n.Event == config.WebhookEventFailed
}

// text is the plain message: "[event] title", the lines, the link, the
// trailer. Slack, email and ntfy bodies are built from it.
func (n notice) text() string {
	lines := append([]string{fmt.Sprintf("[%s] %s", n.Event, n.Title)}, n.Lines...)
	if n.Link != "" {
		lines = append(lines, n.Link)
	}
	return strings.Join(append(lines, n.Trailer...), "\n")
}

// body is the lines and trailer without the headline or link.
func (n notice) body() string {
	return strings.Join(append(append([]string(nil), n.Lines...), n.Trailer...), "\n")
}

func slackPayload(n notice) any {
	text := n.text()
	return map[string]any{
		"text": text,
		"blocks": []any{
			map[string]any{
				"type": "section",
				"text": map[string]any{"type": "mrkdwn", "text": text},
			},
		},
	}
}

// eventColour is the signal-box lamp colour of an event (DESIGN.md: colour
// means state), as an RGB integer for Discord.
func eventColour(event string) int {
	switch event {
	case config.WebhookEventNeedsInput, config.WebhookEventScheduleBlocked:
		return 0xffc845
	case config.WebhookEventReview, config.WebhookEventBakeOffReady:
		return 0x9fcdff
	case config.WebhookEventDone:
		return 0x5be09a
	case config.WebhookEventFailed:
		return 0xff7c6b
	}
	return 0x98a5be
}

// discordPayload is a Discord webhook message with one embed. Mentions are
// disabled: a task title written by an agent must not ping @everyone.
func discordPayload(n notice) any {
	embed := map[string]any{
		"title":       clip(n.headline(), 256),
		"description": clip(n.body(), 4000),
		"color":       eventColour(n.Event),
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
	}
	if n.Link != "" {
		embed["url"] = n.Link
	}
	return map[string]any{
		"username":         "Delta Agent",
		"embeds":           []any{embed},
		"allowed_mentions": map[string]any{"parse": []string{}},
	}
}

// teamsPayload is an Adaptive Card message, the body a Teams Workflows
// "When a Teams webhook request is received" flow posts to a channel.
func teamsPayload(n notice) any {
	body := []any{
		map[string]any{
			"type": "TextBlock", "text": n.headline(), "weight": "Bolder", "size": "Medium", "wrap": true,
			"color": teamsColour(n.Event),
		},
	}
	for _, line := range append(append([]string(nil), n.Lines...), n.Trailer...) {
		body = append(body, map[string]any{"type": "TextBlock", "text": line, "wrap": true, "spacing": "Small"})
	}
	card := map[string]any{
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"type":    "AdaptiveCard",
		"version": "1.4",
		"body":    body,
	}
	if n.Link != "" {
		card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": "Open in Delta Agent", "url": n.Link}}
	}
	return map[string]any{
		"type": "message",
		"attachments": []any{map[string]any{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"contentUrl":  nil,
			"content":     card,
		}},
	}
}

func teamsColour(event string) string {
	switch event {
	case config.WebhookEventNeedsInput, config.WebhookEventScheduleBlocked:
		return "Warning"
	case config.WebhookEventFailed:
		return "Attention"
	case config.WebhookEventDone:
		return "Good"
	}
	return "Default"
}

// ntfyPayload is ntfy's JSON publish body without its topic: the topic is the
// secret on a public server, so it is added from the destination URL when the
// message is sent and never stored with the delivery.
func ntfyPayload(n notice) any {
	priority := 3
	switch n.Event {
	case config.WebhookEventNeedsInput, config.WebhookEventFailed:
		priority = 4
	case config.WebhookEventDone:
		priority = 2
	}
	out := map[string]any{
		"title":    clip(n.headline(), 250),
		"message":  clip(n.body(), 3500),
		"priority": priority,
		"tags":     []string{"platform", n.Event},
	}
	if n.Link != "" {
		out["click"] = n.Link
	}
	return out
}

// emailMessage is the stored body of an email delivery: the transport adds
// the sender, the recipients and the headers.
type emailMessage struct {
	Subject string `json:"subject"`
	Text    string `json:"text"`
}

func emailPayload(n notice) any {
	return emailMessage{Subject: clip("[Delta Agent] "+n.headline(), 200), Text: n.text() + "\n"}
}

// pushMessage is what the service worker receives, decrypted: it shows title
// and body and opens path on Delta Agent's own origin when tapped.
type pushMessage struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	Path   string `json:"path"`
	Tag    string `json:"tag"`
	Event  string `json:"event"`
	TaskID string `json:"task_id,omitempty"`
	Urgent bool   `json:"urgent,omitempty"`
	// Dialog lets the service worker answer from the notification itself:
	// each action becomes a button that posts its option and the dialog id
	// to /api/tasks/{task_id}/answer.
	Dialog *pushDialog `json:"dialog,omitempty"`
}

// pushDialog is the dialog a needs_input push can answer: its fingerprint
// and the options offered as buttons. The answer endpoint refuses the id
// with 409 dialog_changed once the agent shows anything else, so a button
// tapped late never answers a different question.
type pushDialog struct {
	ID      string       `json:"id"`
	Actions []pushAction `json:"actions"`
}

// pushAction is one answer button: the option's index in the dialog, as
// DialogAnswer.Option takes it, and its label.
type pushAction struct {
	Option int    `json:"option"`
	Label  string `json:"label"`
}

// quickAnswers picks the replies a push offers as buttons, or nil. Only a
// simple approval qualifies: one single-choice question (no steps, no
// checkboxes) with two to quickAnswerMaxOptions options, none of which takes
// text or submits a form, and a highlight Delta Agent can see, so the answer
// can be steered. The buttons are its first and last options: "Yes" and
// "No" on Claude's and Codex's permission prompts, "Allow once" and
// "Reject" on OpenCode's, both choices of a two-option prompt. The options
// in between ("Yes, and don't ask again …", "Always allow") grant more than
// this one request and are offered only in the app.
func quickAnswers(d *model.Dialog) *pushDialog {
	if d == nil || d.ID == "" || d.Multi || d.NotesOpen || len(d.Steps) > 0 || d.Cursor < 0 {
		return nil
	}
	if d.Layout != prompt.LayoutList && d.Layout != prompt.LayoutButtons {
		return nil
	}
	n := len(d.Options)
	if n < 2 || n > quickAnswerMaxOptions {
		return nil
	}
	for _, opt := range d.Options {
		if opt.Input || opt.Submit || opt.Checked != nil || strings.TrimSpace(opt.Label) == "" {
			return nil
		}
	}
	out := &pushDialog{ID: d.ID}
	for _, i := range []int{0, n - 1} {
		out.Actions = append(out.Actions, pushAction{
			Option: i, Label: clip(strings.TrimSpace(d.Options[i].Label), pushActionLabelMax),
		})
	}
	return out
}

func pushPayload(n notice) any {
	path := n.Path
	if path == "" {
		path = "/"
	}
	tag := "platform-" + n.Event
	if n.TaskID != "" {
		tag += "-" + n.TaskID
	} else if n.Tag != "" {
		tag += "-" + n.Tag
	}
	body := n.Summary
	if body == "" {
		body = n.body()
	}
	msg := pushMessage{
		Title:  clip(n.headline(), pushTitleMax),
		Body:   clip(body, pushBodyMax),
		Path:   path,
		Tag:    tag,
		Event:  n.Event,
		TaskID: n.TaskID,
		Urgent: n.urgent(),
	}
	if n.TaskID != "" {
		msg.Dialog = n.Answers
	}
	return msg
}

// clip shortens s to at most max bytes on a rune boundary, with an ellipsis.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len("…")
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// genericDigestItem is one held notification in a generic digest.
type genericDigestItem struct {
	Event   string    `json:"event"`
	TaskID  string    `json:"task_id,omitempty"`
	Title   string    `json:"title"`
	Summary string    `json:"summary,omitempty"`
	URL     string    `json:"url"`
	At      time.Time `json:"at"`
}

type genericDigest struct {
	// Reason is quiet_hours when any of them waited for quiet hours to
	// end, else digest.
	Reason string              `json:"reason"`
	Count  int                 `json:"count"`
	Since  time.Time           `json:"since"`
	Items  []genericDigestItem `json:"items"`
}

type genericDigestPayload struct {
	Event  string        `json:"event"`
	Digest genericDigest `json:"digest"`
	URL    string        `json:"url"`
	At     time.Time     `json:"at"`
}

// digestOutbound is held notifications as one message: a count, one line per
// notification (the first digestMaxItems), and a link to the one task they
// share, to where a single one leads, or to the dashboard.
func (o *Orchestrator) digestOutbound(holds []model.NotificationHold) outbound {
	base := o.publicBaseURL()
	quiet := false
	tasks := map[string]bool{}
	for _, h := range holds {
		quiet = quiet || h.Reason == model.HoldQuietHours
		tasks[h.TaskID] = true
	}
	n := notice{Event: eventDigest, Path: "/"}
	switch {
	case len(tasks) == 1 && holds[0].TaskID != "":
		n.TaskID = holds[0].TaskID
		n.Path = holds[0].Path
	case len(holds) == 1 && holds[0].Path != "":
		// One notification about no task, such as a bake-off's.
		n.Path = holds[0].Path
	}
	n.Link = base + n.Path
	count := fmt.Sprintf("%d notifications", len(holds))
	if len(holds) == 1 {
		count = "1 notification"
	}
	reason := model.HoldDigest
	if quiet {
		reason = model.HoldQuietHours
		n.Title = count + " held during quiet hours"
	} else {
		// The clock time reads in the zone quiet hours are kept in: the
		// operator's own.
		loc := o.conf().Notifications.QuietHours.Location()
		n.Title = count + " since " + holds[0].CreatedAt.In(loc).Format("15:04")
	}
	payload := genericDigestPayload{
		Event: eventDigest,
		Digest: genericDigest{
			Reason: reason, Count: len(holds), Since: holds[0].CreatedAt,
			Items: make([]genericDigestItem, 0, len(holds)),
		},
		URL: n.Link,
		At:  time.Now().UTC(),
	}
	summary := make([]string, 0, 4)
	for i, h := range holds {
		payload.Digest.Items = append(payload.Digest.Items, genericDigestItem{
			Event: h.Event, TaskID: h.TaskID, Title: h.Title, Summary: h.Summary,
			URL: base + h.Path, At: h.CreatedAt,
		})
		line := notice{Event: h.Event, Title: h.Title}.headline()
		if i < 4 {
			summary = append(summary, line)
		}
		if i < digestMaxItems {
			if h.Summary != "" && h.Summary != eventLabel(h.Event) {
				line += ": " + h.Summary
			}
			n.Lines = append(n.Lines, "• "+line)
		}
	}
	if more := len(holds) - digestMaxItems; more > 0 {
		n.Lines = append(n.Lines, fmt.Sprintf("… and %d more", more))
	}
	if more := len(holds) - len(summary); more > 0 {
		summary = append(summary, fmt.Sprintf("and %d more", more))
	}
	n.Summary = strings.Join(summary, "\n")
	return outbound{notice: n, generic: payload}
}
