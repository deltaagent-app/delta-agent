package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQuietUntil(t *testing.T) {
	ams, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Skip("no Europe/Amsterdam zone on this host")
	}
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, ams)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	nights := QuietHours{Enabled: true, Start: "22:00", End: "07:00", Timezone: "Europe/Amsterdam"}
	weekends := QuietHours{Enabled: true, Start: "22:00", End: "07:00", AllDay: []string{"sat", "sun"}, Timezone: "Europe/Amsterdam"}
	daytime := QuietHours{Enabled: true, Start: "12:00", End: "13:30", Timezone: "Europe/Amsterdam"}
	daysOnly := QuietHours{Enabled: true, AllDay: []string{"wed"}, Timezone: "Europe/Amsterdam"}

	cases := []struct {
		name  string
		q     QuietHours
		now   string
		quiet bool
		until string
	}{
		// 2026-12-09 is a Wednesday.
		{"evening before the window", nights, "2026-12-09 21:59", false, ""},
		{"window start", nights, "2026-12-09 22:00", true, "2026-12-10 07:00"},
		{"after midnight", nights, "2026-12-10 03:15", true, "2026-12-10 07:00"},
		{"window end is not quiet", nights, "2026-12-10 07:00", false, ""},
		{"daytime window", daytime, "2026-12-09 12:30", true, "2026-12-09 13:30"},
		{"outside daytime window", daytime, "2026-12-09 13:30", false, ""},
		{"friday night runs through the weekend", weekends, "2026-12-11 23:00", true, "2026-12-14 07:00"},
		{"saturday noon", weekends, "2026-12-12 12:00", true, "2026-12-14 07:00"},
		{"monday early", weekends, "2026-12-14 06:00", true, "2026-12-14 07:00"},
		{"weekday afternoon", weekends, "2026-12-14 15:00", false, ""},
		{"whole day only", daysOnly, "2026-12-09 09:00", true, "2026-12-10 00:00"},
		{"disabled", QuietHours{Start: "00:00", End: "23:59"}, "2026-12-09 09:00", false, ""},
		// 25 Oct 2026 is the night the clocks go back in Amsterdam.
		{"across the DST change", nights, "2026-10-25 01:30", true, "2026-10-25 07:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q, err := NormalizeQuietHours(c.q)
			if err != nil {
				t.Fatalf("normalize: %v", err)
			}
			until, quiet := q.QuietUntil(at(c.now))
			if quiet != c.quiet {
				t.Fatalf("quiet = %v, want %v", quiet, c.quiet)
			}
			if c.quiet && !until.Equal(at(c.until)) {
				t.Fatalf("until = %s, want %s", until.In(ams).Format("2006-01-02 15:04"), c.until)
			}
		})
	}
}

func TestNormalizeQuietHours(t *testing.T) {
	q, err := NormalizeQuietHours(QuietHours{Enabled: true, Start: " 7:05 ", End: "23:00", AllDay: []string{"Sunday", "sat"}})
	if err != nil {
		t.Fatal(err)
	}
	if q.Start != "07:05" || !slices.Equal(q.AllDay, []string{"sat", "sun"}) {
		t.Fatalf("normalized = %+v", q)
	}
	bad := []struct {
		q    QuietHours
		want string
	}{
		{QuietHours{Start: "22:00"}, "go together"},
		{QuietHours{Start: "25:00", End: "07:00"}, "start"},
		{QuietHours{Start: "07:00", End: "07:00"}, "same time"},
		{QuietHours{AllDay: []string{"funday"}}, "unknown day"},
		{QuietHours{AllDay: []string{"sat", "saturday"}}, "twice"},
		{QuietHours{AllDay: QuietDayNames()}, "every day"},
		{QuietHours{Timezone: "Mars/Olympus"}, "timezone"},
		{QuietHours{Enabled: true}, "need a start and end"},
	}
	for _, c := range bad {
		if _, err := NormalizeQuietHours(c.q); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: err = %v, want %q", c.q, err, c.want)
		}
	}
}

func TestNormalizeDigest(t *testing.T) {
	good := map[string]string{"": "", "0": "", "off": "", "60m": "1h", "90m": "1h30m", "5m": "5m", "24h": "24h"}
	for in, want := range good {
		got, err := NormalizeDigest(in)
		if err != nil || got != want {
			t.Errorf("NormalizeDigest(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"1m", "25h", "90s", "soon", "-1h"} {
		if _, err := NormalizeDigest(in); err == nil {
			t.Errorf("NormalizeDigest(%q) accepted", in)
		}
	}
	if DigestInterval("1h30m") != 90*time.Minute || DigestInterval("") != 0 {
		t.Fatal("DigestInterval")
	}
}

func TestParseEmailURL(t *testing.T) {
	got, err := ParseEmailURL("smtp://me%40example.com:p%40ss@mail.example.com?to=a@example.com,%20b@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.Addr != "mail.example.com:587" || got.ImplicitTLS || got.Username != "me@example.com" ||
		got.Password != "p@ss" || got.From != "me@example.com" || !slices.Equal(got.To, []string{"a@example.com", "b@example.com"}) {
		t.Fatalf("parsed = %+v", got)
	}
	tls, err := ParseEmailURL("smtps://mail.example.com?from=Delta Agent%20%3Cp@example.com%3E&to=a@example.com")
	if err != nil || tls.Addr != "mail.example.com:465" || !tls.ImplicitTLS || tls.From != "p@example.com" || tls.HasAuth {
		t.Fatalf("smtps = %+v, %v", tls, err)
	}
	for raw, want := range map[string]string{
		"https://mail.example.com?to=a@example.com":          "smtp or smtps",
		"smtp://mail.example.com?from=p@example.com":         "recipient",
		"smtp://user:pw@mail.example.com?to=a@example.com":   "sender",
		"smtp://mail.example.com?from=p@example.com&to=nope": "to= address",
	} {
		_, err := ParseEmailURL(raw)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", raw, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "pw") {
			t.Errorf("error echoes the password: %v", err)
		}
	}
}

func TestNtfyTopic(t *testing.T) {
	root, topic, err := NtfyTopic("https://u:p@ntfy.example.com/sub/alerts-42?auth=x")
	if err != nil {
		t.Fatal(err)
	}
	if topic != "alerts-42" || root.String() != "https://u:p@ntfy.example.com/sub/?auth=x" {
		t.Fatalf("root %s topic %s", root, topic)
	}
	if _, _, err := NtfyTopic("https://ntfy.sh/"); err == nil {
		t.Fatal("a URL without a topic was accepted")
	}
}

func TestValidateDestinationURL(t *testing.T) {
	if err := ValidateDestinationURL(WebhookFormatEmail, "smtp://h?from=a@b.example&to=c@d.example"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDestinationURL(WebhookFormatSlack, "smtp://h?from=a@b.example&to=c@d.example"); err == nil ||
		!strings.Contains(err.Error(), "format \"email\"") {
		t.Fatalf("an SMTP URL on slack: %v", err)
	}
	if err := ValidateDestinationURL(WebhookFormatNtfy, "https://ntfy.sh"); err == nil {
		t.Fatal("an ntfy URL without a topic was accepted")
	}
	if err := ValidateDestinationURL(WebhookFormatDiscord, "https://discord.com/api/webhooks/1/x"); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizePublicURL(t *testing.T) {
	for in, want := range map[string]string{"": "", " https://p.example.ts.net/ ": "https://p.example.ts.net", "http://10.0.0.2:8789": "http://10.0.0.2:8789"} {
		got, err := NormalizePublicURL(in)
		if err != nil || got != want {
			t.Errorf("%q = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"p.example.ts.net", "ftp://p.example", "https://p.example/sub", "https://u:p@p.example", "https://p.example/?x=1"} {
		if _, err := NormalizePublicURL(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestLoadNotificationRouting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	body := `[notifications]
public_url = "https://platform.example.ts.net/"

[notifications.quiet_hours]
enabled = true
start = "22:30"
end = "06:45"
all_day = ["sun"]
timezone = "UTC"

[[notifications.webhooks]]
name = "phone"
url = "https://ntfy.sh/platform-secret"
format = "ntfy"
events = ["needs_input"]
projects = ["prj_a", " prj_a ", "prj_b"]
digest = "60m"
ignore_quiet_hours = true

[[notifications.webhooks]]
name = "mail"
url = "smtps://me%40example.com:pw@mail.example.com?to=me@example.com"
format = "email"
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	n := c.Notifications
	if n.PublicURL != "https://platform.example.ts.net" || !n.QuietHours.Enabled || n.QuietHours.Start != "22:30" ||
		!slices.Equal(n.QuietHours.AllDay, []string{"sun"}) {
		t.Fatalf("notifications = %+v", n)
	}
	phone, ok := n.WebhookDestination("phone")
	if !ok || phone.Digest != "1h" || !phone.IgnoreQuietHours || !slices.Equal(phone.Projects, []string{"prj_a", "prj_b"}) {
		t.Fatalf("phone = %+v", phone)
	}
	if !phone.WantsProject("prj_b", false) || phone.WantsProject("prj_c", false) || phone.WantsProject("", false) ||
		!phone.WantsProject("", true) {
		t.Fatal("project filter")
	}
	if mail, ok := n.WebhookDestination("mail"); !ok || mail.Format != WebhookFormatEmail {
		t.Fatalf("mail = %+v", mail)
	}

	bad := strings.Replace(body, `digest = "60m"`, `digest = "2m"`, 1)
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "phone") || !strings.Contains(err.Error(), "digest") {
		t.Fatalf("a short digest: %v", err)
	}
}

func TestNotificationOverrides(t *testing.T) {
	base := Defaults()
	base.Notifications.WebhookURL = "https://hooks.example.com/x"
	base, err := finalize(base)
	if err != nil {
		t.Fatal(err)
	}
	q := QuietHours{Enabled: true, Start: "21:00", End: "08:00", AllDay: []string{"sat"}}
	url := "https://platform.example.ts.net"
	ov := Overrides{
		QuietHours: &q,
		PublicURL:  &url,
		Webhooks: map[string]WebhookOverride{
			LegacyWebhookName: {URL: "https://hooks.example.com/x", Format: "slack", Projects: []string{"prj_a"}, Digest: "30m"},
			"chat":            {URL: "https://discord.com/api/webhooks/1/t", Format: "discord", IgnoreQuietHours: true},
		},
	}
	// Every key survives an encode and decode round trip, as the store keeps it.
	var stored Overrides
	for _, key := range ov.Keys() {
		raw, err := ov.Encode(key)
		if err != nil {
			t.Fatal(key, err)
		}
		if err := stored.Decode(key, raw); err != nil {
			t.Fatal(key, err)
		}
	}
	if !slices.Contains(stored.Keys(), KeyQuietHours) || !slices.Contains(stored.Keys(), KeyPublicURL) {
		t.Fatalf("keys = %v", stored.Keys())
	}
	c, err := stored.Apply(base)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Notifications.QuietHours.Enabled || c.Notifications.QuietHours.Start != "21:00" || c.Notifications.PublicURL != url {
		t.Fatalf("applied = %+v", c.Notifications)
	}
	def, _ := c.Notifications.WebhookDestination(LegacyWebhookName)
	if def.Digest != "30m" || !slices.Equal(def.Projects, []string{"prj_a"}) || !def.Legacy {
		t.Fatalf("default = %+v", def)
	}
	chat, _ := c.Notifications.WebhookDestination("chat")
	if chat.Format != WebhookFormatDiscord || !chat.IgnoreQuietHours {
		t.Fatalf("chat = %+v", chat)
	}
	if base.Notifications.QuietHours.Enabled || base.Notifications.PublicURL != "" {
		t.Fatal("Apply wrote through to its base")
	}

	badQ := QuietHours{Enabled: true}
	if _, err := (Overrides{QuietHours: &badQ}).Apply(base); err == nil {
		t.Fatal("enabled quiet hours without a window or day were accepted")
	}
	badURL := "https://platform.example/sub"
	if _, err := (Overrides{PublicURL: &badURL}).Apply(base); err == nil {
		t.Fatal("a public URL with a path was accepted")
	}
	stored.Clear(KeyQuietHours)
	stored.Clear(KeyPublicURL)
	if stored.Has(KeyQuietHours) || stored.Has(KeyPublicURL) {
		t.Fatal("Clear")
	}
}

func TestDesktopRouting(t *testing.T) {
	dir := t.TempDir()
	// A fresh file says where the desktop goes and keeps the defaults.
	created := filepath.Join(dir, "fresh", "config.toml")
	c, err := Load(created)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(created)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "[notifications.desktop]") {
		t.Fatalf("default file has no [notifications.desktop]:\n%s", raw)
	}
	if d := c.Notifications.Desktop; d.Projects == nil || len(d.Projects) != 0 || d.IgnoreQuietHours {
		t.Fatalf("default desktop = %+v", d)
	}
	if !c.Notifications.Desktop.WantsProject("prj_any", false) || !c.Notifications.Desktop.WantsProject("", false) {
		t.Fatal("an empty project list should take every project, unfiled included")
	}

	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[notifications.desktop]\nprojects = [\" prj_a \", \"prj_a\", \"prj_b\"]\nignore_quiet_hours = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	d := c.Notifications.Desktop
	if !slices.Equal(d.Projects, []string{"prj_a", "prj_b"}) || !d.IgnoreQuietHours {
		t.Fatalf("loaded desktop = %+v", d)
	}
	if d.WantsProject("prj_c", false) || d.WantsProject("", false) || !d.WantsProject("prj_c", true) {
		t.Fatal("project filter: another project and an unfiled task are left out, an instance-wide event is not")
	}

	// The override is stored whole, round-trips and replaces the file's.
	ov := Overrides{Desktop: &DesktopRouting{Projects: []string{"prj_c"}}}
	var stored Overrides
	for _, key := range ov.Keys() {
		raw, err := ov.Encode(key)
		if err != nil {
			t.Fatal(key, err)
		}
		if err := stored.Decode(key, raw); err != nil {
			t.Fatal(key, err)
		}
	}
	if !stored.Has(KeyDesktop) || !slices.Contains(ObjectSettingKeys(), KeyDesktop) {
		t.Fatalf("keys = %v", stored.Keys())
	}
	applied, err := stored.Apply(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := applied.Notifications.Desktop; !slices.Equal(got.Projects, []string{"prj_c"}) || got.IgnoreQuietHours {
		t.Fatalf("applied desktop = %+v", got)
	}
	if !slices.Equal(c.Notifications.Desktop.Projects, []string{"prj_a", "prj_b"}) {
		t.Fatal("Apply wrote through to its base")
	}
	bad := DesktopRouting{Projects: []string{"two words"}}
	if _, err := (Overrides{Desktop: &bad}).Apply(c); err == nil {
		t.Fatal("a project id with a space was accepted")
	}
	stored.Clear(KeyDesktop)
	if stored.Has(KeyDesktop) {
		t.Fatal("Clear")
	}
}
