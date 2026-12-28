package config

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// Notification routing: quiet hours, digests, the project filter, the link
// base URL and the per-format destination URL rules. The orchestrator applies
// them; this file only describes and validates them.

const (
	// MinDigestInterval and MaxDigestInterval bound a destination's or a
	// push device's digest.
	MinDigestInterval = 5 * time.Minute
	MaxDigestInterval = 24 * time.Hour
	// maxRoutingProjects bounds a project list; a longer one is a mistake.
	maxRoutingProjects = 200
)

// QuietHours hold webhook and push notifications back. A time is quiet when
// its weekday is listed in AllDay, or when its time of day falls in the
// daily window from Start to End (End before Start crosses midnight). What
// was held goes out as one digest per channel when the quiet time ends; a
// channel with ignore_quiet_hours sends at once. They also silence the
// desktop alerts unless DesktopRouting.IgnoreQuietHours is set.
type QuietHours struct {
	Enabled bool `toml:"enabled" json:"enabled"`
	// Start and End are "HH:MM", 24-hour. Both empty means no daily
	// window: only the whole days in AllDay are quiet.
	Start string `toml:"start" json:"start"`
	End   string `toml:"end" json:"end"`
	// AllDay are weekdays ("mon" … "sun") that are quiet from 00:00 to
	// 24:00. Never all seven.
	AllDay []string `toml:"all_day" json:"all_day"`
	// Timezone is an IANA name; empty is the server's local zone.
	Timezone string `toml:"timezone" json:"timezone"`
}

// DefaultQuietHours are off, with a 22:00 to 07:00 window ready to enable.
func DefaultQuietHours() QuietHours {
	return QuietHours{Start: "22:00", End: "07:00", AllDay: []string{}}
}

// quietDays maps the accepted weekday spellings to time.Weekday.
var quietDays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// QuietDayNames are the weekday names AllDay takes, Monday first.
func QuietDayNames() []string {
	return []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
}

// NormalizeQuietHours trims and checks quiet hours: both times or neither,
// valid HH:MM, a window that is not empty, known weekdays without repeats
// (full names such as "saturday" are accepted and shortened), not every day,
// and a time zone this build knows. Enabled quiet hours need a window or a
// whole day. Disabled ones are still checked, so a typo surfaces at once.
func NormalizeQuietHours(q QuietHours) (QuietHours, error) {
	q.Start, q.End, q.Timezone = strings.TrimSpace(q.Start), strings.TrimSpace(q.End), strings.TrimSpace(q.Timezone)
	if (q.Start == "") != (q.End == "") {
		return q, errors.New("start and end go together: give both times, or neither for whole days only")
	}
	if q.Start != "" {
		start, err := parseClock(q.Start)
		if err != nil {
			return q, fmt.Errorf("start: %w", err)
		}
		end, err := parseClock(q.End)
		if err != nil {
			return q, fmt.Errorf("end: %w", err)
		}
		if start == end {
			return q, errors.New("start and end are the same time; list the days in all_day to make whole days quiet")
		}
		q.Start, q.End = formatClock(start), formatClock(end)
	}
	days := make([]string, 0, len(q.AllDay))
	for _, raw := range q.AllDay {
		day := strings.ToLower(strings.TrimSpace(raw))
		if len(day) > 3 {
			if d, ok := quietDays[day[:3]]; ok && strings.EqualFold(d.String(), day) {
				day = day[:3]
			}
		}
		if _, ok := quietDays[day]; !ok {
			return q, fmt.Errorf("all_day: unknown day %q (use %s)", raw, strings.Join(QuietDayNames(), ", "))
		}
		if slices.Contains(days, day) {
			return q, fmt.Errorf("all_day: %s is listed twice", day)
		}
		days = append(days, day)
	}
	if len(days) == len(quietDays) {
		return q, errors.New("all_day lists every day, which would hold every notification forever")
	}
	// Monday first, whatever order the file used.
	slices.SortFunc(days, func(a, b string) int {
		return slices.Index(QuietDayNames(), a) - slices.Index(QuietDayNames(), b)
	})
	q.AllDay = days
	if q.Timezone != "" {
		if _, err := loadZone(q.Timezone); err != nil {
			return q, fmt.Errorf("timezone %q is not a known IANA zone", q.Timezone)
		}
	}
	if q.Enabled && q.Start == "" && len(q.AllDay) == 0 {
		return q, errors.New("enabled quiet hours need a start and end time or at least one whole day")
	}
	return q, nil
}

// Location is the zone quiet hours are read in.
func (q QuietHours) Location() *time.Location {
	if q.Timezone == "" {
		return time.Local
	}
	loc, err := loadZone(q.Timezone)
	if err != nil {
		return time.Local
	}
	return loc
}

// zoneCache keeps loaded zones: quiet hours are checked on every
// notification and LoadLocation reads a file each time.
var zoneCache sync.Map

func loadZone(name string) (*time.Location, error) {
	if loc, ok := zoneCache.Load(name); ok {
		return loc.(*time.Location), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, err
	}
	zoneCache.Store(name, loc)
	return loc, nil
}

// QuietUntil reports whether t is quiet and, if so, when that quiet time
// ends: the first moment after t that is not quiet. Disabled quiet hours are
// never quiet.
func (q QuietHours) QuietUntil(t time.Time) (time.Time, bool) {
	if !q.Enabled {
		return time.Time{}, false
	}
	loc := q.Location()
	t = t.In(loc)
	if !q.quietAt(t) {
		return time.Time{}, false
	}
	// Each step moves to the end of the quiet stretch t is in (the end of
	// a whole day, or of the window). Seven whole days are refused, so a
	// non-quiet moment comes within a week; the bound is defensive.
	for range 32 {
		next := q.nextBoundary(t)
		if !next.After(t) {
			next = t.Add(time.Minute)
		}
		t = next
		if !q.quietAt(t) {
			return t, true
		}
	}
	return t, true
}

func (q QuietHours) quietAt(t time.Time) bool {
	if q.dayQuiet(t.Weekday()) {
		return true
	}
	start, end, ok := q.window()
	if !ok {
		return false
	}
	tod := t.Hour()*60 + t.Minute()
	if start < end {
		return tod >= start && tod < end
	}
	return tod >= start || tod < end
}

func (q QuietHours) dayQuiet(d time.Weekday) bool {
	for _, name := range q.AllDay {
		if quietDays[name] == d {
			return true
		}
	}
	return false
}

// window returns the daily window in minutes after midnight.
func (q QuietHours) window() (int, int, bool) {
	if q.Start == "" {
		return 0, 0, false
	}
	start, err1 := parseClock(q.Start)
	end, err2 := parseClock(q.End)
	if err1 != nil || err2 != nil || start == end {
		return 0, 0, false
	}
	return start, end, true
}

// nextBoundary is where the quiet stretch t is in may end: the next midnight
// on a whole quiet day, else the end of the window t is in.
func (q QuietHours) nextBoundary(t time.Time) time.Time {
	y, m, d := t.Date()
	midnight := time.Date(y, m, d+1, 0, 0, 0, 0, t.Location())
	if q.dayQuiet(t.Weekday()) {
		return midnight
	}
	_, end, _ := q.window()
	endToday := time.Date(y, m, d, end/60, end%60, 0, 0, t.Location())
	if t.Before(endToday) {
		return endToday
	}
	return time.Date(y, m, d+1, end/60, end%60, 0, 0, t.Location())
}

func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q is not a 24-hour HH:MM time", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func formatClock(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60, minutes%60)
}

// Clone returns a copy that shares no slice.
func (q QuietHours) Clone() QuietHours {
	q.AllDay = append([]string{}, q.AllDay...)
	return q
}

// Equal reports whether two normalized quiet hours are the same.
func (q QuietHours) Equal(o QuietHours) bool {
	return q.Enabled == o.Enabled && q.Start == o.Start && q.End == o.End &&
		q.Timezone == o.Timezone && slices.Equal(q.AllDay, o.AllDay)
}

// DesktopRouting routes the desktop alerts: herdr's popup ([ui]
// notifications, which switches them on) and the browser notification of an
// open Delta Agent tab. Unlike a channel they are never held for a digest: an
// alert that should not show is dropped, and the dashboard still lists what
// waits.
type DesktopRouting struct {
	// Projects limits the alerts to these project ids. Empty means every
	// project; an instance-wide event (an all-projects spend alert) shows
	// either way.
	Projects []string `toml:"projects" json:"projects"`
	// IgnoreQuietHours alerts during quiet hours too. By default quiet
	// hours silence the desktop.
	IgnoreQuietHours bool `toml:"ignore_quiet_hours" json:"ignore_quiet_hours"`
}

// DefaultDesktopRouting alerts about every project, outside quiet hours.
func DefaultDesktopRouting() DesktopRouting {
	return DesktopRouting{Projects: []string{}}
}

// NormalizeDesktopRouting trims and dedupes the project list.
func NormalizeDesktopRouting(d DesktopRouting) (DesktopRouting, error) {
	projects, err := NormalizeProjects(d.Projects)
	if err != nil {
		return d, err
	}
	d.Projects = projects
	return d, nil
}

// Clone returns a copy that shares no slice.
func (d DesktopRouting) Clone() DesktopRouting {
	d.Projects = append([]string{}, d.Projects...)
	return d
}

// Equal reports whether two normalized routings are the same.
func (d DesktopRouting) Equal(o DesktopRouting) bool {
	return d.IgnoreQuietHours == o.IgnoreQuietHours && slices.Equal(d.Projects, o.Projects)
}

// WantsProject applies the project filter.
func (d DesktopRouting) WantsProject(projectID string, instanceWide bool) bool {
	return ProjectsInclude(d.Projects, projectID, instanceWide)
}

// NormalizeDigest checks a digest interval and writes it compactly ("90m"
// becomes "1h30m", "60m" becomes "1h"). Empty or "0" means no digest.
func NormalizeDigest(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "0" || strings.EqualFold(raw, "off") {
		return "", nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return "", fmt.Errorf("digest %q is not a duration such as \"30m\" or \"2h\"", raw)
	}
	if d%time.Minute != 0 {
		return "", fmt.Errorf("digest %q must be whole minutes", raw)
	}
	if d < MinDigestInterval || d > MaxDigestInterval {
		return "", fmt.Errorf("digest %q must be from 5m to 24h, or empty to send at once", raw)
	}
	return formatDigest(d), nil
}

func formatDigest(d time.Duration) string {
	h, m := int(d/time.Hour), int((d%time.Hour)/time.Minute)
	switch {
	case h > 0 && m > 0:
		return fmt.Sprintf("%dh%dm", h, m)
	case h > 0:
		return fmt.Sprintf("%dh", h)
	}
	return fmt.Sprintf("%dm", m)
}

// DigestInterval is a normalized digest's interval; 0 sends at once.
func DigestInterval(digest string) time.Duration {
	if digest == "" {
		return 0
	}
	d, err := time.ParseDuration(digest)
	if err != nil || d < 0 {
		return 0
	}
	return d
}

// NormalizeProjects trims and dedupes a project id list, keeping its order.
func NormalizeProjects(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, id := range raw {
		id = strings.TrimSpace(id)
		if id == "" || slices.Contains(out, id) {
			continue
		}
		if len(id) > 64 || strings.ContainsAny(id, " \t\r\n") {
			return nil, fmt.Errorf("projects: %q is not a project id", id)
		}
		out = append(out, id)
	}
	if len(out) > maxRoutingProjects {
		return nil, fmt.Errorf("projects: at most %d", maxRoutingProjects)
	}
	return out, nil
}

func normalizeRouting(r webhookRouting) (webhookRouting, error) {
	var err error
	if r.Projects, err = NormalizeProjects(r.Projects); err != nil {
		return r, err
	}
	if r.Digest, err = NormalizeDigest(r.Digest); err != nil {
		return r, err
	}
	return r, nil
}

// SetDefaultRouting sets the legacy "default" destination's projects, digest
// and quiet-hours choice, which only a settings override carries.
func (n *NotificationsConfig) SetDefaultRouting(projects []string, digest string, ignoreQuietHours bool) {
	n.defaultRouting = webhookRouting{
		Projects: append([]string(nil), projects...), Digest: digest, IgnoreQuietHours: ignoreQuietHours,
	}
}

// NormalizePublicURL checks the link base URL: empty, or an absolute http(s)
// origin with no query or fragment. A trailing slash is dropped.
func NormalizePublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("must be an absolute URL such as https://platform.example.ts.net")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("must use http or https (got scheme %q)", u.Scheme)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("must be an origin without credentials, query or fragment")
	}
	if p := strings.TrimRight(u.Path, "/"); p != "" {
		return "", errors.New("must be an origin without a path: Delta Agent is served from /")
	}
	return u.Scheme + "://" + u.Host, nil
}

// ValidateDestinationURL checks a destination URL for its format: email
// takes smtp:// or smtps:// with a recipient, ntfy an http(s) topic URL, and
// every other format an http(s) URL. Errors never echo the URL.
func ValidateDestinationURL(format, raw string) error {
	switch format {
	case WebhookFormatEmail:
		_, err := ParseEmailURL(raw)
		return err
	case WebhookFormatNtfy:
		if err := ValidateWebhookURL(raw); err != nil {
			return err
		}
		if _, _, err := NtfyTopic(raw); err != nil {
			return err
		}
		return nil
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err == nil && (u.Scheme == "smtp" || u.Scheme == "smtps") {
		return errors.New("is an SMTP URL; use format \"email\" for it")
	}
	return ValidateWebhookURL(raw)
}

// NtfyTopic splits an ntfy topic URL into the server root messages are
// published to (credentials and query kept) and the topic, which is the
// secret on a public server.
func NtfyTopic(raw string) (root *url.URL, topic string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, "", errors.New("not a valid URL")
	}
	path := strings.TrimRight(u.Path, "/")
	i := strings.LastIndex(path, "/")
	topic = path[i+1:]
	if i < 0 || topic == "" {
		return nil, "", errors.New("needs the topic as its last path segment (https://ntfy.sh/<topic>)")
	}
	if len(topic) > 64 || strings.ContainsAny(topic, " ?#") {
		return nil, "", errors.New("has a topic ntfy does not accept (at most 64 letters, digits, - and _)")
	}
	r := *u
	r.Path = path[:i+1]
	r.RawPath = ""
	r.Fragment = ""
	return &r, topic, nil
}

// EmailTarget is a parsed email destination URL.
type EmailTarget struct {
	// Addr is host:port to dial.
	Addr string
	Host string
	// ImplicitTLS is smtps: TLS from the first byte (port 465 by default).
	// Otherwise STARTTLS is required unless the host is a loopback address.
	ImplicitTLS bool
	Username    string
	Password    string
	HasAuth     bool
	From        string
	To          []string
}

// ParseEmailURL reads smtp://user:pass@host:587?from=a@example.com&to=b@example.com,c@example.com
// (or smtps://, port 465). The sender defaults to the user name when that is
// an address. Errors never echo the URL or its credentials.
func ParseEmailURL(raw string) (EmailTarget, error) {
	var t EmailTarget
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return t, errors.New("not a valid URL")
	}
	switch u.Scheme {
	case "smtp":
	case "smtps":
		t.ImplicitTLS = true
	default:
		return t, fmt.Errorf("must use smtp or smtps for email (got scheme %q)", u.Scheme)
	}
	t.Host = u.Hostname()
	if t.Host == "" {
		return t, errors.New("has no host")
	}
	port := u.Port()
	if port == "" {
		port = "587"
		if t.ImplicitTLS {
			port = "465"
		}
	}
	t.Addr = net.JoinHostPort(t.Host, port)
	if u.User != nil {
		t.HasAuth = true
		t.Username = u.User.Username()
		t.Password, _ = u.User.Password()
	}
	q := u.Query()
	for _, part := range q["to"] {
		for _, addr := range strings.Split(part, ",") {
			addr = strings.TrimSpace(addr)
			if addr == "" {
				continue
			}
			a, err := mail.ParseAddress(addr)
			if err != nil {
				return t, errors.New("has a to= address that is not valid")
			}
			t.To = append(t.To, a.Address)
		}
	}
	if len(t.To) == 0 {
		return t, errors.New("needs at least one recipient: add ?to=you@example.com")
	}
	from := strings.TrimSpace(q.Get("from"))
	if from == "" && strings.Contains(t.Username, "@") {
		from = t.Username
	}
	if from == "" {
		return t, errors.New("needs a sender: add &from=platform@example.com")
	}
	a, err := mail.ParseAddress(from)
	if err != nil {
		return t, errors.New("has a from= address that is not valid")
	}
	t.From = a.Address
	return t, nil
}
