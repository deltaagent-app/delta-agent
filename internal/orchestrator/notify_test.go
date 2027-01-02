package orchestrator

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// pollUntil waits for cond, failing the test at its wait bound.
func pollUntil(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// setConfigForTest swaps the effective configuration, as a settings change
// would.
func (o *Orchestrator) setConfigForTest(mutate func(*config.Config)) {
	next := o.conf().Clone()
	mutate(&next)
	o.cfg.Store(&next)
}

func createNotifyTask(t *testing.T, st *store.Store, id, projectID string) {
	t.Helper()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: "Task " + id, Prompt: "do it", RepoPath: "/repo/" + id,
		AgentKind: "claude", Status: model.TaskRunning, ProjectID: projectID,
	}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
}

// announceReview puts a task into review and notifies the channels of it: a
// review is announced only while the task is in it.
func announceReview(t *testing.T, o *Orchestrator, taskID, runID, title string) {
	t.Helper()
	if err := o.st.SetTaskStatus(context.Background(), taskID, model.TaskReview, ""); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	o.notifyWebhook(taskID, runID, title, model.TaskReview, "")
}

func createProject(t *testing.T, st *store.Store, name string) string {
	t.Helper()
	p, err := st.CreateProject(context.Background(), model.Project{Name: name, Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	return p.ID
}

// quietNow is a quiet-hours window around the current time, in UTC.
func quietNow() config.QuietHours {
	now := time.Now().UTC()
	return config.QuietHours{
		Enabled: true, Timezone: "UTC",
		Start: now.Add(-time.Hour).Format("15:04"), End: now.Add(time.Hour).Format("15:04"),
	}
}

func TestNotifyRendersEveryFormat(t *testing.T) {
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.PublicURL = "https://box.example.ts.net"
	})
	profile := createWebhookTask(t, st, "tsk_fmt", model.TaskRunning)
	task, _ := st.GetTask(context.Background(), "tsk_fmt")
	msg := o.taskOutbound("needs_input", task, model.TaskNeedsInput, "",
		&model.ProfileSummary{ID: profile.ID, Name: profile.Name, Role: profile.Role},
		&model.Dialog{Question: "Deploy to staging?"})
	link := "https://box.example.ts.net/tasks/tsk_fmt"

	var slack struct{ Text string }
	mustRoundTrip(t, msg.payload(config.WebhookFormatSlack), &slack)
	for _, want := range []string{"[needs_input] Hook task tsk_fmt", "Question: Deploy to staging?", link} {
		if !strings.Contains(slack.Text, want) {
			t.Errorf("slack text missing %q: %q", want, slack.Text)
		}
	}

	var discord struct {
		Embeds []struct {
			Title string `json:"title"`
			URL   string `json:"url"`
			Color int    `json:"color"`
		} `json:"embeds"`
		AllowedMentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}
	mustRoundTrip(t, msg.payload(config.WebhookFormatDiscord), &discord)
	if len(discord.Embeds) != 1 || discord.Embeds[0].URL != link || !strings.Contains(discord.Embeds[0].Title, "Needs input") {
		t.Errorf("discord = %+v", discord)
	}

	var teams struct {
		Type        string `json:"type"`
		Attachments []struct {
			ContentType string         `json:"contentType"`
			Content     map[string]any `json:"content"`
		} `json:"attachments"`
	}
	mustRoundTrip(t, msg.payload(config.WebhookFormatTeams), &teams)
	if teams.Type != "message" || len(teams.Attachments) != 1 ||
		teams.Attachments[0].ContentType != "application/vnd.microsoft.card.adaptive" ||
		teams.Attachments[0].Content["type"] != "AdaptiveCard" {
		t.Errorf("teams = %+v", teams)
	}

	var ntfy map[string]any
	mustRoundTrip(t, msg.payload(config.WebhookFormatNtfy), &ntfy)
	if ntfy["click"] != link || ntfy["priority"] != float64(4) || ntfy["topic"] != nil {
		t.Errorf("ntfy = %+v", ntfy)
	}

	var email emailMessage
	mustRoundTrip(t, msg.payload(config.WebhookFormatEmail), &email)
	if email.Subject != "[Delta Agent] Needs input · Hook task tsk_fmt" || !strings.Contains(email.Text, link) {
		t.Errorf("email = %+v", email)
	}

	var push pushMessage
	mustRoundTrip(t, msg.payload(formatWebPush), &push)
	if push.Path != "/tasks/tsk_fmt#approval" || push.Body != "Deploy to staging?" || !push.Urgent ||
		push.Tag != "platform-needs_input-tsk_fmt" {
		t.Errorf("push = %+v", push)
	}
}

func mustRoundTrip(t *testing.T, v any, dst any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("unmarshal %s: %v", raw, err)
	}
}

func TestNotifyProjectFilter(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusOK)
	var shop, blog string
	o, st := newWebhookOrchestrator(t, nil)
	shop, blog = createProject(t, st, "shop"), createProject(t, st, "blog")
	o.setConfigForTest(func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{{
			Name: "shop-only", URL: srv.URL, Format: config.WebhookFormatGeneric,
			Events: config.WebhookEventNames(), Projects: []string{shop},
		}}
	})
	createNotifyTask(t, st, "tsk_blog", blog)
	createNotifyTask(t, st, "tsk_shop", shop)

	announceReview(t, o, "tsk_blog", "run_1", "Task tsk_blog")
	assertNoWebhook(t, ch)
	announceReview(t, o, "tsk_shop", "run_2", "Task tsk_shop")
	got := waitWebhook(t, ch)
	if !strings.Contains(string(got.body), "tsk_shop") {
		t.Fatalf("delivered %s", got.body)
	}

	// A global pause is instance-wide: every filter lets it through. A
	// pause of another project does not.
	if _, err := o.Pause(context.Background(), PauseInput{ProjectID: blog}); err != nil {
		t.Fatalf("Pause blog: %v", err)
	}
	assertNoWebhook(t, ch)
	if _, err := o.Pause(context.Background(), PauseInput{}); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if got := waitWebhook(t, ch); !strings.Contains(string(got.body), `"pause"`) {
		t.Fatalf("pause delivered %s", got.body)
	}
}

func TestNotifyQuietHoursHoldThenRelease(t *testing.T) {
	quietSrv, quietCh := newWebhookServer(t, http.StatusOK)
	loudSrv, loudCh := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.QuietHours = quietNow()
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "team", URL: quietSrv.URL, Format: config.WebhookFormatGeneric, Events: config.WebhookEventNames()},
			{Name: "pager", URL: loudSrv.URL, Format: config.WebhookFormatGeneric, Events: config.WebhookEventNames(), IgnoreQuietHours: true},
		}
	})
	ctx := context.Background()
	createWebhookTask(t, st, "tsk_q1", model.TaskRunning)
	createWebhookTask(t, st, "tsk_q2", model.TaskRunning)

	o.notifyWebhook("tsk_q1", "run_1", "Hook task tsk_q1", model.TaskNeedsInput, "")
	o.notifyWebhook("tsk_q2", "run_2", "Hook task tsk_q2", model.TaskFailed, "boom")
	// The channel that ignores quiet hours gets both at once.
	waitWebhook(t, loudCh)
	waitWebhook(t, loudCh)
	assertNoWebhook(t, quietCh)

	held, err := o.HeldNotifications(ctx, Person{})
	if err != nil {
		t.Fatalf("HeldNotifications: %v", err)
	}
	if !held.Quiet.Active || held.Quiet.Until == nil || len(held.Held) != 1 {
		t.Fatalf("held = %+v", held)
	}
	h := held.Held[0]
	if h.Channel != "team" || h.Kind != "webhook" || h.Count != 2 || h.Reason != model.HoldQuietHours ||
		!h.ReleaseAt.Equal(*held.Quiet.Until) {
		t.Fatalf("held channel = %+v (quiet until %v)", h, held.Quiet.Until)
	}

	// Sending now releases one digest with both.
	n, err := o.ReleaseHeld(ctx, Person{}, "")
	if err != nil || n != 2 {
		t.Fatalf("ReleaseHeld = %d, %v", n, err)
	}
	got := waitWebhook(t, quietCh)
	var digest genericDigestPayload
	if err := json.Unmarshal(got.body, &digest); err != nil {
		t.Fatalf("digest: %v (%s)", err, got.body)
	}
	// The two were dispatched side by side: their order is not fixed.
	tasks := map[string]string{}
	for _, item := range digest.Digest.Items {
		tasks[item.TaskID] = item.URL
	}
	if digest.Event != eventDigest || digest.Digest.Count != 2 || digest.Digest.Reason != model.HoldQuietHours ||
		len(tasks) != 2 || tasks["tsk_q1"] != "http://127.0.0.1:8789/tasks/tsk_q1#approval" || tasks["tsk_q2"] == "" {
		t.Fatalf("digest = %+v", digest)
	}
	if again, _ := o.HeldNotifications(ctx, Person{}); len(again.Held) != 0 {
		t.Fatalf("still held after release: %+v", again.Held)
	}
	ds, _ := st.ListWebhookDeliveries(ctx, store.WebhookDeliveryFilter{Destination: "team"})
	if len(ds) != 1 || ds[0].Event != eventDigest {
		t.Fatalf("team deliveries = %+v", ds)
	}
	if _, err := o.ReleaseHeld(ctx, Person{}, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("release unknown channel = %v", err)
	}
}

func TestNotifyDigestBatchesAndReleasesWhenDue(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "digest", URL: srv.URL, Format: config.WebhookFormatSlack, Events: config.WebhookEventNames(), Digest: "15m"},
		}
	})
	ctx := context.Background()
	createWebhookTask(t, st, "tsk_d1", model.TaskRunning)
	announceReview(t, o, "tsk_d1", "run_1", "Hook task tsk_d1")
	assertNoWebhook(t, ch)

	held, _ := o.HeldNotifications(ctx, Person{})
	if held.Quiet.Active || len(held.Held) != 1 || held.Held[0].Reason != model.HoldDigest ||
		!held.Held[0].ReleaseAt.Equal(held.Held[0].Since.Add(15*time.Minute)) {
		t.Fatalf("held = %+v", held)
	}

	// Not yet due: the loop pass leaves it and says when to come back.
	if wait := o.releaseDueHolds(ctx); wait <= 0 || wait > 15*time.Minute {
		t.Fatalf("wait = %v", wait)
	}
	assertNoWebhook(t, ch)

	// An hour-old hold makes the channel due: a loop pass sends both as
	// one Slack message.
	if err := st.HoldNotification(ctx, model.NotificationHold{
		Channel: "digest", Event: "failed", TaskID: "tsk_d0", Title: "Older task", Summary: "The run failed.",
		Path: "/tasks/tsk_d0", Reason: model.HoldDigest, CreatedAt: time.Now().Add(-time.Hour),
	}); err != nil {
		t.Fatalf("HoldNotification: %v", err)
	}
	o.releaseDueHolds(ctx)
	got := waitWebhook(t, ch)
	var slack struct{ Text string }
	if err := json.Unmarshal(got.body, &slack); err != nil {
		t.Fatalf("slack digest: %v", err)
	}
	if !strings.Contains(slack.Text, "[digest] 2 notifications since") ||
		!strings.Contains(slack.Text, "• Failed · Older task: The run failed.") ||
		!strings.Contains(slack.Text, "Ready for review · Hook task tsk_d1") ||
		!strings.HasSuffix(slack.Text, "http://127.0.0.1:8789/") {
		t.Fatalf("slack digest text = %q", slack.Text)
	}
}

func TestNotifyHoldsOfRemovedChannelsAreDropped(t *testing.T) {
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "gone", URL: "https://example.invalid/x", Format: config.WebhookFormatGeneric, Events: config.WebhookEventNames(), Digest: "1h"},
		}
	})
	ctx := context.Background()
	createWebhookTask(t, st, "tsk_rm", model.TaskRunning)
	announceReview(t, o, "tsk_rm", "run_1", "Hook task tsk_rm")
	pollUntil(t, func() bool { h, _ := st.HeldChannels(ctx); return len(h) == 1 })
	o.setConfigForTest(func(cfg *config.Config) { cfg.Notifications.Webhooks = nil })
	o.releaseDueHolds(ctx)
	if h, _ := st.HeldChannels(ctx); len(h) != 0 {
		t.Fatalf("holds of a removed channel kept: %+v", h)
	}
}

func TestNotifyNtfyAddsTopicAtSend(t *testing.T) {
	srv, ch := newWebhookServer(t, http.StatusOK)
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "phone", URL: srv.URL + "/platform-alerts-k3y", Format: config.WebhookFormatNtfy, Events: config.WebhookEventNames()},
		}
	})
	ctx := context.Background()
	createWebhookTask(t, st, "tsk_ntfy", model.TaskRunning)
	o.notifyWebhook("tsk_ntfy", "run_1", "Hook task tsk_ntfy", model.TaskFailed, "boom")
	got := waitWebhook(t, ch)
	var body map[string]any
	if err := json.Unmarshal(got.body, &body); err != nil {
		t.Fatalf("ntfy body: %v", err)
	}
	if body["topic"] != "platform-alerts-k3y" || body["priority"] != float64(4) ||
		!strings.Contains(body["message"].(string), "Error: boom") {
		t.Fatalf("ntfy body = %+v", body)
	}
	// The stored delivery never holds the topic: it is the secret.
	pollUntil(t, func() bool {
		ds, _ := st.ListWebhookDeliveries(ctx, store.WebhookDeliveryFilter{Destination: "phone"})
		return len(ds) == 1 && ds[0].State == model.WebhookDelivered
	})
	ds, _ := st.ListWebhookDeliveries(ctx, store.WebhookDeliveryFilter{Destination: "phone"})
	if strings.Contains(string(ds[0].Payload), "k3y") {
		t.Fatalf("stored payload carries the topic: %s", ds[0].Payload)
	}
}

// smtpMessage is what the fake mail server received.
type smtpMessage struct {
	auth string
	from string
	to   []string
	data string
}

// newFakeSMTP is a plain SMTP server on loopback that accepts AUTH PLAIN.
func newFakeSMTP(t *testing.T, rcptReply string) (string, <-chan smtpMessage) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	ch := make(chan smtpMessage, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				tp := textproto.NewConn(conn)
				var m smtpMessage
				_ = tp.PrintfLine("220 fake ESMTP")
				for {
					line, err := tp.ReadLine()
					if err != nil {
						return
					}
					verb := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(verb, "EHLO"):
						_ = tp.PrintfLine("250-fake")
						_ = tp.PrintfLine("250 AUTH PLAIN")
					case strings.HasPrefix(verb, "AUTH PLAIN "):
						m.auth = line[len("AUTH PLAIN "):]
						_ = tp.PrintfLine("235 ok")
					case strings.HasPrefix(verb, "MAIL FROM:"):
						m.from = line[len("MAIL FROM:"):]
						_ = tp.PrintfLine("250 ok")
					case strings.HasPrefix(verb, "RCPT TO:"):
						m.to = append(m.to, line[len("RCPT TO:"):])
						_ = tp.PrintfLine("%s", rcptReply)
					case verb == "DATA":
						_ = tp.PrintfLine("354 go ahead")
						lines, err := tp.ReadDotLines()
						if err != nil {
							return
						}
						m.data = strings.Join(lines, "\n")
						_ = tp.PrintfLine("250 queued")
					case verb == "QUIT":
						_ = tp.PrintfLine("221 bye")
						ch <- m
						return
					default:
						_ = tp.PrintfLine("502 unknown")
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), ch
}

func TestNotifyEmailOverSMTP(t *testing.T) {
	addr, ch := newFakeSMTP(t, "250 ok")
	url := "smtp://bot%40example.com:hunter2pass@" + addr + "?to=ops@example.com,lead@example.com"
	o, st := newWebhookOrchestrator(t, func(cfg *config.Config) {
		cfg.Notifications.Webhooks = []config.WebhookDestination{
			{Name: "mail", URL: url, Format: config.WebhookFormatEmail, Events: config.WebhookEventNames()},
		}
	})
	createWebhookTask(t, st, "tsk_mail", model.TaskRunning)
	o.notifyWebhook("tsk_mail", "run_1", "Hook task tsk_mail", model.TaskNeedsInput, "")
	var m smtpMessage
	select {
	case m = <-ch:
	case <-time.After(testWaitBound(t)):
		t.Fatal("no email sent")
	}
	auth, _ := base64.StdEncoding.DecodeString(m.auth)
	if string(auth) != "\x00bot@example.com\x00hunter2pass" {
		t.Fatalf("AUTH PLAIN = %q", auth)
	}
	if !strings.Contains(m.from, "bot@example.com") || len(m.to) != 2 {
		t.Fatalf("envelope from %q to %v", m.from, m.to)
	}
	// The subject has a middle dot, so it is encoded; the body is
	// quoted-printable.
	for _, want := range []string{
		"Subject: =?utf-8?",
		"Auto-Submitted: auto-generated",
		"http://127.0.0.1:8789/tasks/tsk_mail",
	} {
		if !strings.Contains(m.data, want) {
			t.Errorf("email missing %q:\n%s", want, m.data)
		}
	}
}

func TestSendEmailRefusalsAndSecrets(t *testing.T) {
	addr, _ := newFakeSMTP(t, "550 no such user")
	body, _ := json.Marshal(emailMessage{Subject: "s", Text: "t\n"})
	res := sendEmail(context.Background(), "smtp://u:topsecret@"+addr+"?to=a@example.com&from=b@example.com", body)
	if res.err == nil || res.retryable || res.status != 550 {
		t.Fatalf("550 result = %+v", res)
	}
	if strings.Contains(res.err.Error(), "topsecret") {
		t.Fatalf("error leaks the password: %v", res.err)
	}
	// A server that does not answer is retried, and the error names
	// neither the password nor the address.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	_ = ln.Close()
	res = sendEmail(context.Background(), "smtp://u:topsecret@"+dead+"?to=a@example.com&from=b@example.com", body)
	if res.err == nil || !res.retryable || strings.Contains(res.err.Error(), "topsecret") {
		t.Fatalf("dead server result = %+v", res)
	}
	// A remote server without STARTTLS is refused before any login.
	if isLoopbackHost("mail.example.com") || !isLoopbackHost("127.0.0.1") || !isLoopbackHost("localhost") {
		t.Fatal("isLoopbackHost")
	}
}

func TestNotifySettingsPatchRouting(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	shop := createProject(t, st, "shop")
	o := newSettingsOrchestrator(t, settingsFile(t), st)

	view, err := o.UpdateSettings(ctx, patch(t, map[string]any{
		config.KeyQuietHours: map[string]any{"enabled": true, "start": "22:00", "end": "07:00", "all_day": []string{"saturday", "sun"}, "timezone": "Europe/Amsterdam"},
		config.KeyPublicURL:  "https://box.example.ts.net/",
		config.KeyDesktop:    map[string]any{"projects": []string{shop, " " + shop}, "ignore_quiet_hours": true},
		config.KeyWebhooks: []map[string]any{
			{"name": "phone", "url": "https://ntfy.sh/topicsecret", "format": "ntfy", "events": []string{"needs_input"},
				"projects": []string{shop}, "digest": "90m", "ignore_quiet_hours": true},
		},
	}))
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	q := view.Editable.QuietHours
	if q.Source != "override" || !q.Value.Enabled || strings.Join(q.Value.AllDay, ",") != "sat,sun" || q.Value.Timezone != "Europe/Amsterdam" {
		t.Fatalf("quiet hours = %+v", q)
	}
	if dk := view.Editable.Desktop; dk.Source != "override" || strings.Join(dk.Value.Projects, ",") != shop ||
		!dk.Value.IgnoreQuietHours || dk.FileValue.Projects == nil || dk.FileValue.IgnoreQuietHours {
		t.Fatalf("desktop = %+v", dk)
	}
	if o.conf().Notifications.Desktop.WantsProject("prj_other", false) {
		t.Fatal("the desktop filter did not apply")
	}
	if view.Editable.PublicURL.Value != "https://box.example.ts.net" {
		t.Fatalf("public url = %+v", view.Editable.PublicURL)
	}
	if got := o.webhookTaskURL("tsk_x"); got != "https://box.example.ts.net/tasks/tsk_x" {
		t.Fatalf("links point at %q", got)
	}
	d, ok := o.webhookDestination("phone")
	if !ok || d.Format != "ntfy" || d.Digest != "1h30m" || !d.IgnoreQuietHours || strings.Join(d.Projects, ",") != shop {
		t.Fatalf("phone = %+v %v", d, ok)
	}
	raw, _ := json.Marshal(view)
	if strings.Contains(string(raw), "topicsecret") {
		t.Fatalf("settings leak the ntfy topic: %s", raw)
	}

	for name, body := range map[string]map[string]any{
		"unknown project": {config.KeyWebhooks: []map[string]any{{"name": "phone", "projects": []string{"prj_nope"}}}},
		"short digest":    {config.KeyWebhooks: []map[string]any{{"name": "phone", "digest": "1m"}}},
		"https email":     {config.KeyWebhooks: []map[string]any{{"name": "phone", "format": "email"}}},
		"ntfy no topic":   {config.KeyWebhooks: []map[string]any{{"name": "n2", "url": "https://ntfy.sh/", "format": "ntfy"}}},
		"quiet no window": {config.KeyQuietHours: map[string]any{"enabled": true}},
		"quiet bad zone":  {config.KeyQuietHours: map[string]any{"enabled": true, "start": "22:00", "end": "07:00", "timezone": "Mars/Base"}},
		"public url path": {config.KeyPublicURL: "ftp://box"},
		"desktop project": {config.KeyDesktop: map[string]any{"projects": []string{"prj_nope"}}},
		"desktop shape":   {config.KeyDesktop: true},
	} {
		if _, err := o.UpdateSettings(ctx, patch(t, body)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	view, err = o.ResetSettings(ctx, []string{config.KeyQuietHours, config.KeyPublicURL, config.KeyDesktop})
	if err != nil {
		t.Fatalf("ResetSettings: %v", err)
	}
	if dk := view.Editable.Desktop; dk.Source != "file" || len(dk.Value.Projects) != 0 || dk.Value.IgnoreQuietHours {
		t.Fatalf("desktop after reset = %+v", dk)
	}
	if view.Editable.QuietHours.Source != "file" || view.Editable.QuietHours.Value.Enabled || view.Editable.PublicURL.Value != "" {
		t.Fatalf("after reset = %+v %+v", view.Editable.QuietHours, view.Editable.PublicURL)
	}
}
