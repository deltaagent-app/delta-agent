package bugreport

import (
	"net"
	"net/url"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Redactor takes out of a bundle's text what a stranger reading it must not
// see. In order:
//
//   - text shaped like a credential, through Mask (the masker Delta Agent
//     applies to everything an agent prints: "[token github]", "[password]");
//   - URLs, cut to their scheme ("https://[redacted]"), except file:// and
//     loopback addresses, which keep their host and path but lose their
//     query and fragment (a sign-in link carries its token after #);
//   - e-mail addresses, which become "[email]";
//   - each project's folder, which becomes "[project N]", the home folder,
//     which becomes "~", and the account's name (WithUser), "[user]".
//
// It is pattern-based: it cannot know every private name, which is why the
// bundle's README asks the person to read it before sharing it.
type Redactor struct {
	mask  func(string) string
	home  string
	paths []labelledPath
	// user matches the account's name as a whole word; nil leaves it.
	user *regexp.Regexp
	// hosts are Git hosts, the longest first (withHosts).
	hosts []string
}

type labelledPath struct{ path, label string }

// NewRedactor returns a redactor for the home folder home and the project
// folders paths. mask replaces credential shapes; nil leaves them.
func NewRedactor(home string, paths []string, mask func(string) string) *Redactor {
	r := &Redactor{mask: mask, home: cleanDir(home)}
	var clean []string
	for _, p := range paths {
		if p = cleanDir(p); p != "" && p != r.home && !slices.Contains(clean, p) {
			clean = append(clean, p)
		}
	}
	// Numbered in sorted order, so a bundle made twice names them alike;
	// replaced longest first, so a project inside another keeps its own.
	slices.Sort(clean)
	for i, p := range clean {
		r.paths = append(r.paths, labelledPath{p, "[project " + strconv.Itoa(i+1) + "]"})
	}
	slices.SortStableFunc(r.paths, func(a, b labelledPath) int { return len(b.path) - len(a.path) })
	return r
}

// genericUsers are account names that say nothing about a person, and are
// words a report needs ("root can become root").
var genericUsers = map[string]bool{
	"root": true, "admin": true, "user": true, "platform": true, "node": true, "app": true,
	"dev": true, "ubuntu": true, "debian": true, "runner": true, "agent": true, "build": true,
}

// WithUser makes r replace the account name as a whole word with "[user]",
// unless it is a generic one or too short to tell from other words.
func (r *Redactor) WithUser(name string) *Redactor {
	if i := strings.LastIndexByte(name, '\\'); i >= 0 {
		// DOMAIN\name on Windows.
		name = name[i+1:]
	}
	name = strings.TrimSpace(name)
	if len(name) < 3 || genericUsers[strings.ToLower(name)] {
		return r
	}
	r.user = regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`)
	return r
}

// withHosts is a copy of r that also replaces these hosts with "[Git host]".
func (r *Redactor) withHosts(hosts []string) *Redactor {
	out := *r
	out.hosts = slices.Clone(hosts)
	slices.SortStableFunc(out.hosts, func(a, b string) int { return len(b) - len(a) })
	return &out
}

// CurrentUser is the name of the account this process runs as, or "".
func CurrentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

// cleanDir is an absolute folder without its trailing slash, or "" for one
// too short to replace safely ("/", "/home").
func cleanDir(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	p = filepath.Clean(p)
	if strings.Count(filepath.ToSlash(p), "/") < 2 {
		return ""
	}
	return p
}

// Text returns s with everything the redactor knows taken out.
func (r *Redactor) Text(s string) string {
	if s == "" {
		return s
	}
	if r.mask != nil {
		s = r.mask(s)
	}
	if strings.Contains(s, "://") {
		s = urlRE.ReplaceAllStringFunc(s, redactURL)
	}
	if strings.Contains(s, "@") {
		s = emailRE.ReplaceAllString(s, "[email]")
	}
	for _, h := range r.hosts {
		s = strings.ReplaceAll(s, h, "[Git host]")
	}
	for _, p := range r.paths {
		s = replacePath(s, p.path, p.label)
	}
	if r.home != "" {
		s = replacePath(s, r.home, "~")
	}
	if r.user != nil {
		s = r.user.ReplaceAllString(s, "[user]")
	}
	return s
}

// logAttrRE is a log attribute named after what a person wrote, in the text
// format (agent=fix-the-login-x3ok) or JSON ("branch":"…"): an agent and a
// branch are named after their task's title.
var logAttrRE = regexp.MustCompile(`(^|[\s{,])("?)(agent|branch|title|name|prompt|text|query)("?)([=:])("(?:[^"\\]|\\.)*"|[^\s,}]+)`)

// Log is one log line redacted: Text, and the attributes that carry a
// task's title withheld.
func (r *Redactor) Log(line string) string {
	line = logAttrRE.ReplaceAllStringFunc(line, func(m string) string {
		sub := logAttrRE.FindStringSubmatch(m)
		value := "[withheld]"
		if strings.HasPrefix(sub[6], `"`) {
			value = `"[withheld]"`
		}
		return sub[1] + sub[2] + sub[3] + sub[4] + sub[5] + value
	})
	return r.Text(line)
}

// urlRE is a URL in running text: a scheme, an IPv6 host in brackets if
// there is one, then everything up to a space, a quote or a bracket.
var urlRE = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]{1,15}://(?:[^\s"'<>()\[\]{}@/` + "`" + `]*@)?(?:\[[0-9a-f:.%]+\])?[^\s"'<>()\[\]{}` + "`" + `]*`)

// emailRE is an address with a dotted domain: user@example.com, not
// git@host or an npm scope (@types/node).
var emailRE = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)

// RedactedURL is what a URL that is not on this machine becomes.
func RedactedURL(scheme string) string { return strings.ToLower(scheme) + "://[redacted]" }

func redactURL(raw string) string {
	// A sentence's full stop or comma is not part of the address.
	trail := ""
	for len(raw) > 0 && strings.ContainsRune(".,;:!?", rune(raw[len(raw)-1])) {
		trail = raw[len(raw)-1:] + trail
		raw = raw[:len(raw)-1]
	}
	scheme, rest, _ := strings.Cut(raw, "://")
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return RedactedURL(scheme) + trail
	}
	switch strings.ToLower(scheme) {
	case "file", "unix":
		// A path on this machine: the folders in it are redacted as paths.
		return strings.ToLower(scheme) + "://" + cutQuery(rest) + trail
	}
	if !loopback(u.Hostname()) {
		return RedactedURL(scheme) + trail
	}
	out := strings.ToLower(scheme) + "://" + cutQuery(rest)
	return out + trail
}

// cutQuery keeps a URL's host and path and drops its query and fragment,
// saying so.
func cutQuery(rest string) string {
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		return rest[:i] + string(rest[i]) + "[redacted]"
	}
	return rest
}

// loopback reports whether host names this machine.
func loopback(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// replacePath replaces every whole occurrence of the folder dir in s: one
// that is not part of a longer name ("/home/a" in "/home/ab", or in
// "/mnt/home/a"), and is followed by its end, a separator or anything that
// cannot be part of a file name.
func replacePath(s, dir, label string) string {
	if !strings.Contains(s, dir) {
		return s
	}
	var b strings.Builder
	for {
		i := strings.Index(s, dir)
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		end := i + len(dir)
		whole := (i == 0 || !nameByte(s[i-1])) && (end == len(s) || !nameByte(s[end]))
		b.WriteString(s[:i])
		if whole {
			b.WriteString(label)
		} else {
			b.WriteString(dir)
		}
		s = s[end:]
	}
}

// nameByte reports whether c can continue a file or folder name.
func nameByte(c byte) bool {
	return c == '.' || c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		c >= 0x80
}
