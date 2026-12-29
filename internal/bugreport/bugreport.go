// Package bugreport builds the bundle a bug report carries: the versions of
// Delta Agent, the runtime and each agent CLI, the operating system, the system
// checks `delta-agent doctor` prints, the effective configuration, the end of the
// server's and the runtime's logs and, for a task, its runs and timeline.
//
// Every file passes through one Redactor, so the bundle holds no secret,
// address, e-mail, home folder or project folder, and no title, brief,
// conversation or free text of the timeline unless the person includes them.
// Nothing is sent anywhere: `delta-agent bug-report` writes the zip, Settings ›
// Report a problem downloads it, and the person attaches it themselves.
package bugreport

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
)

// Environment is what a maintainer needs to set up the same system.
type Environment struct {
	Platform string    `json:"platform"`
	Build    string    `json:"build,omitempty"`
	Built    time.Time `json:"built,omitzero"`
	Go       string    `json:"go"`
	OS       string    `json:"os"`
	Arch     string    `json:"arch"`
	Host     Host      `json:"host"`
	// Backend is where agents run: "direct" (the built-in terminal host)
	// or "herdr".
	Backend string `json:"backend"`
	// Runtime is the runtime's version: herdr's, or the host's build.
	Runtime string `json:"runtime,omitempty"`
	// Isolation is how agents are kept apart: task scopes, an agent user,
	// containers.
	Isolation string  `json:"isolation,omitempty"`
	Agents    []Agent `json:"agents"`
	// Source is what made the bundle: "cli" (platform bug-report) or
	// "server" (the panel).
	Source string `json:"source"`
}

// Agent is one agent CLI Delta Agent may start.
type Agent struct {
	Kind    string `json:"kind"`
	Version string `json:"version,omitempty"`
	// Compatibility is where the version falls in the tested range (ok, old,
	// new, unknown).
	Compatibility string `json:"compatibility,omitempty"`
	// Note says why there is no version: not installed, in the container
	// image, a custom agent.
	Note string `json:"note,omitempty"`
}

// Bundle is everything one bug report holds, before redaction.
type Bundle struct {
	Generated   time.Time
	Environment Environment
	// Doctor is the system checks' report; nil when they could not run.
	Doctor *health.Report
	// DoctorNote says why there is no report, or that it is the server's
	// last one.
	DoctorNote string
	// Config is the effective configuration; ConfigText the raw
	// config.toml, used instead when it does not load (ConfigError).
	Config      *config.Config
	ConfigText  string
	ConfigError string
	// Overrides are the configuration keys Settings stored over
	// config.toml.
	Overrides []string
	Logs      []LogFile
	LogLines  int
	Task      *Task
	// Problems are what went wrong while the bundle was made; they go in
	// its README instead of failing it.
	Problems []string
	Redactor *Redactor
}

// FileName is the zip's name for a bundle made at t.
func FileName(t time.Time) string {
	return "delta-agent-bug-report-" + t.Format("20060102-150405") + ".zip"
}

// Write writes the bundle as a zip to w.
func Write(w io.Writer, b Bundle) error {
	if b.Redactor == nil {
		b.Redactor = NewRedactor("", nil, nil)
	}
	if b.LogLines <= 0 {
		b.LogLines = DefaultLogLines
	}
	b.LogLines = min(b.LogLines, MaxLogLines)
	if b.Generated.IsZero() {
		b.Generated = time.Now()
	}
	r := b.Redactor
	dir := strings.TrimSuffix(FileName(b.Generated), ".zip") + "/"
	z := zip.NewWriter(w)
	add := func(name, text string) error {
		f, err := z.CreateHeader(&zip.FileHeader{Name: dir + name, Method: zip.Deflate, Modified: b.Generated})
		if err != nil {
			return err
		}
		_, err = io.WriteString(f, text)
		return err
	}
	var files []string
	write := func(name, text string) error {
		files = append(files, name)
		return add(name, text)
	}

	env := r.Environment(b.Environment)
	envJSON, err := indentJSON(env)
	if err != nil {
		return err
	}
	if err := write("environment.json", envJSON); err != nil {
		return err
	}

	if b.Doctor != nil {
		r := r.withHosts(signInHosts(*b.Doctor))
		if err := write("doctor.txt", r.Text(DoctorText(*b.Doctor))); err != nil {
			return err
		}
		raw, err := json.Marshal(b.Doctor)
		if err != nil {
			return err
		}
		var tree any
		if err := json.Unmarshal(raw, &tree); err != nil {
			return err
		}
		doctorJSON, err := indentJSON(r.jsonStrings(tree))
		if err != nil {
			return err
		}
		if err := write("doctor.json", doctorJSON); err != nil {
			return err
		}
	} else if b.DoctorNote != "" {
		if err := write("doctor.txt", r.Text(b.DoctorNote)+"\n"); err != nil {
			return err
		}
	}

	switch {
	case b.Config != nil:
		text, err := r.Config(*b.Config)
		if err != nil {
			b.Problems = append(b.Problems, err.Error())
		} else if err := write("config.toml", configHeader(b.ConfigError)+text); err != nil {
			return err
		}
	case b.ConfigText != "":
		text, err := r.ConfigTOML(b.ConfigText)
		if err != nil {
			b.Problems = append(b.Problems, "config.toml: "+err.Error())
		} else if err := write("config.toml", configHeader(b.ConfigError)+text); err != nil {
			return err
		}
	}
	if len(b.Overrides) > 0 {
		var s strings.Builder
		s.WriteString("# What Settings stored over config.toml, by name; config.toml shows the result.\n")
		for _, key := range b.Overrides {
			s.WriteString(r.Text(key) + "\n")
		}
		if err := write("settings.txt", s.String()); err != nil {
			return err
		}
	}

	var needles []string
	if b.Task != nil {
		needles = append(needles, b.Task.Task.ID)
		for _, run := range b.Task.Runs {
			needles = append(needles, run.ID)
		}
	}
	for _, l := range b.Logs {
		tail, matched, err := logTail(l.Path, b.LogLines, needles)
		if err != nil {
			b.Problems = append(b.Problems, r.Text(fmt.Sprintf("%s: %v", l.Name, err)))
			continue
		}
		if tail == nil {
			continue
		}
		if err := write("logs/"+l.Name, r.lines(tail)); err != nil {
			return err
		}
		if len(matched) > 0 {
			name := strings.TrimSuffix(l.Name, ".log") + ".task.log"
			if err := write("logs/"+name, r.lines(matched)); err != nil {
				return err
			}
		}
	}

	if t := b.Task; t != nil {
		rec := r.taskRecord(t, "")
		if p := r.projectOf(t.Task.RepoPath); p != "" {
			rec.Project = p
		}
		text, err := indentJSON(rec)
		if err != nil {
			return err
		}
		if err := write("task/task.json", text); err != nil {
			return err
		}
		var events strings.Builder
		for _, e := range t.Events {
			line, err := json.Marshal(r.eventRecord(e, t.Text))
			if err != nil {
				return err
			}
			events.Write(line)
			events.WriteByte('\n')
		}
		if err := write("task/events.jsonl", events.String()); err != nil {
			return err
		}
		if t.Text {
			var msgs strings.Builder
			for _, m := range t.Messages {
				line, err := json.Marshal(r.messageRecord(m))
				if err != nil {
					return err
				}
				msgs.Write(line)
				msgs.WriteByte('\n')
			}
			if err := write("task/messages.jsonl", msgs.String()); err != nil {
				return err
			}
		}
	}

	if err := add("report.md", Summary(env, b.Doctor)+BundleLine(FileName(b.Generated))); err != nil {
		return err
	}
	if err := add("README.txt", readme(b, append([]string{"report.md"}, files...))); err != nil {
		return err
	}
	return z.Close()
}

// Environment is env with its free text redacted: what the bundle and an
// issue's summary say about it.
func (r *Redactor) Environment(env Environment) Environment {
	env.Runtime = r.Text(env.Runtime)
	env.Isolation = r.Text(env.Isolation)
	env.Host.Distro = r.Text(env.Host.Distro)
	agents := make([]Agent, len(env.Agents))
	for i, a := range env.Agents {
		a.Note = r.Text(a.Note)
		agents[i] = a
	}
	env.Agents = agents
	return env
}

// LogsFrom are the logs a health report lists that are files, each named
// in the bundle after its file.
func LogsFrom(logs []health.LogFile) []LogFile {
	var out []LogFile
	seen := map[string]bool{}
	names := map[string]bool{}
	for _, l := range logs {
		if l.Path == "" || seen[l.Path] {
			continue
		}
		seen[l.Path] = true
		base := strings.TrimSuffix(filepath.Base(l.Path), ".log")
		name := base + ".log"
		for n := 2; names[name]; n++ {
			name = fmt.Sprintf("%s-%d.log", base, n)
		}
		names[name] = true
		out = append(out, LogFile{Name: name, Path: l.Path})
	}
	return out
}

// projectOf is the label the redactor gives the project folder holding path.
func (r *Redactor) projectOf(path string) string {
	if path == "" {
		return ""
	}
	if text := r.Text(path); strings.HasPrefix(text, "[project ") {
		if i := strings.IndexByte(text, ']'); i > 0 {
			return text[:i+1]
		}
	}
	return ""
}

func (r *Redactor) lines(lines []string) string {
	var b strings.Builder
	for _, line := range lines {
		b.WriteString(r.Log(strings.ToValidUTF8(line, "�")))
		b.WriteByte('\n')
	}
	return b.String()
}

// jsonStrings redacts every string in a decoded JSON value.
func (r *Redactor) jsonStrings(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if secretKey(strings.ToLower(k)) {
				if s, ok := child.(string); ok && s != "" {
					t[k] = Redacted
					continue
				}
			}
			t[k] = r.jsonStrings(child)
		}
	case []any:
		for i, child := range t {
			t[i] = r.jsonStrings(child)
		}
	case string:
		return r.Text(t)
	}
	return v
}

func indentJSON(v any) (string, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", err
	}
	return string(raw) + "\n", nil
}

func configHeader(loadErr string) string {
	h := "# The effective configuration: config.toml with what Settings stored applied.\n" +
		"# Secrets, addresses and identities read " + Redacted + "; URLs keep their scheme only.\n"
	if loadErr != "" {
		h = "# config.toml as written: it does not load (" + loadErr + ").\n" +
			"# Secrets, addresses and identities read " + Redacted + "; URLs keep their scheme only.\n"
	}
	return h + "\n"
}

// signInHosts are the Git hosts that the sign-in checks name: a self-hosted one
// says whose installation this is.
func signInHosts(rep health.Report) []string {
	var out []string
	for _, c := range rep.Checks {
		if !strings.HasPrefix(c.ID, "tools.") || c.SummaryMsg == nil {
			continue
		}
		for _, key := range []string{"host", "hosts"} {
			names, _ := c.SummaryMsg.Params[key].(string)
			for _, name := range strings.Split(names, ", ") {
				if strings.Contains(name, ".") {
					out = append(out, name)
				}
			}
		}
	}
	return out
}

// DoctorText is a report as `delta-agent doctor` prints it: the facts, every
// check with its explanation and fix, the verdict and the logs.
func DoctorText(rep health.Report) string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "delta-agent doctor (checked %s, %d ms)\n", rep.GeneratedAt.Format(time.RFC3339), rep.DurationMS)
	p := &health.Printer{W: &b}
	for _, f := range rep.Facts {
		p.Fact(f)
	}
	b.WriteByte('\n')
	for _, c := range rep.Checks {
		p.Check(c)
	}
	fmt.Fprintf(&b, "\n%s\n", p.Verdict())
	for _, l := range rep.Logs {
		p.Log(l)
	}
	return b.String()
}

// Summary is the environment in a few lines of Markdown: the part of an issue
// that says where the problem happened. It holds versions and counts only.
func Summary(env Environment, rep *health.Report) string {
	var b strings.Builder
	b.WriteString("**Environment**\n\n")
	platform := env.Platform
	if env.Build != "" {
		platform += " (build " + env.Build + ")"
	}
	fmt.Fprintf(&b, "- Delta Agent: %s\n", platform)
	osLine := env.OS + "/" + env.Arch
	if env.Host.Distro != "" {
		osLine += ", " + env.Host.Distro
	}
	if env.Host.Kernel != "" {
		osLine += ", kernel " + env.Host.Kernel
	}
	if env.Host.WSL {
		osLine += ", WSL"
	}
	if env.Host.Container {
		osLine += ", in a container"
	}
	fmt.Fprintf(&b, "- System: %s; %s\n", osLine, env.Go)
	runtime := env.Backend
	switch env.Backend {
	case config.BackendDirect:
		runtime = "built-in terminal host"
	case config.BackendHerdr:
		runtime = "herdr"
	}
	if env.Runtime != "" {
		runtime += " " + env.Runtime
	}
	fmt.Fprintf(&b, "- Runtime: %s\n", runtime)
	if env.Isolation != "" {
		fmt.Fprintf(&b, "- Isolation: %s\n", env.Isolation)
	}
	if len(env.Agents) > 0 {
		var agents []string
		for _, a := range env.Agents {
			s := a.Kind
			switch {
			case a.Version != "":
				s += " " + a.Version
				if a.Compatibility != "" && a.Compatibility != "ok" {
					s += " (" + compatWords(a.Compatibility) + ")"
				}
			case a.Note != "":
				s += " (" + a.Note + ")"
			}
			agents = append(agents, s)
		}
		fmt.Fprintf(&b, "- Agents: %s\n", strings.Join(agents, ", "))
	}
	if rep != nil {
		s := rep.Summary
		verdict := "every check passed"
		switch {
		case s.Fail > 0:
			verdict = fmt.Sprintf("%d failed, %d warned", s.Fail, s.Warn)
		case s.Warn > 0:
			verdict = fmt.Sprintf("%d warned, nothing failed", s.Warn)
		}
		fmt.Fprintf(&b, "- System checks: %s\n", verdict)
	}
	return b.String()
}

// BundleLine is the line an issue's body ends with: the bundle to attach.
func BundleLine(fileName string) string {
	return "\nBundle: `" + fileName + "` (attached).\n"
}

func compatWords(c string) string {
	switch c {
	case "new":
		return "newer than tested"
	case "old":
		return "older than supported"
	}
	return "untested"
}

// IssueFormURL is the new-issue form at issueURL with title and body filled
// in: GitLab's issue[title] and issue[description], or the title and body
// GitHub, Gitea and Forgejo read. issueURL may name the tracker (…/issues)
// or its form (…/issues/new). It returns "" for an empty or invalid URL. The
// link may be too long to open: see IssueFormFits. Keep in step with
// issueFormUrl in web/src/lib/issueForm.ts.
func IssueFormURL(issueURL, title, body string) string {
	u, err := url.Parse(strings.TrimSpace(issueURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/issues") {
		path += "/new"
	}
	u.Path = path
	q := u.Query()
	if strings.Contains(path, "/-/issues") {
		q.Set("issue[title]", title)
		q.Set("issue[description]", body)
	} else {
		q.Set("title", title)
		q.Set("body", body)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// maxIssueFormLink is the longest a form's link may be once it is encoded
// again, as GitHub does for someone who is signed out: it sends them to
// /login?return_to=<link>, which works up to about 7,000 characters. Keep in
// step with MAX_ISSUE_FORM_LINK in web/src/lib/issueForm.ts, which says what
// was measured.
const maxIssueFormLink = 6500

// IssueFormFits reports whether the tracker takes a form link of this length.
func IssueFormFits(form string) bool {
	return len(url.QueryEscape(form)) <= maxIssueFormLink
}

// PublicTracker reports whether issueURL is Delta Agent's own public tracker,
// or the one this build was released with: what is filed there anyone can
// read, so the person is told before the form opens.
func PublicTracker(issueURL string) bool {
	id := trackerID(issueURL)
	return id != "" && (id == trackerID(config.PublicIssueURL) || id == trackerID(config.DefaultIssueURL()))
}

// trackerID is a tracker's host and path, the same for its issues page and
// its new-issue form.
func trackerID(issueURL string) string {
	u, err := url.Parse(strings.TrimSpace(issueURL))
	if err != nil || u.Host == "" {
		return ""
	}
	path := strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/new")
	return strings.ToLower(strings.TrimPrefix(u.Hostname(), "www.") + path)
}

func readme(b Bundle, files []string) string {
	var s strings.Builder
	source := "delta-agent bug-report"
	if b.Environment.Source == "server" {
		source = "Report a problem in the web panel"
	}
	fmt.Fprintf(&s, "Delta Agent bug report\n\nMade %s by %s, Delta Agent %s.\nNothing was sent anywhere: attach this file to the issue yourself.\n\n",
		b.Generated.Format(time.RFC3339), source, b.Environment.Platform)
	s.WriteString("What is in it\n")
	about := map[string]string{
		"report.md":           "the summary to paste into the issue",
		"environment.json":    "versions: Delta Agent, Go, the operating system, the runtime, each agent CLI",
		"doctor.txt":          "the system checks as `delta-agent doctor` prints them",
		"doctor.json":         "the same checks, structured",
		"config.toml":         "the effective configuration",
		"settings.txt":        "which settings Settings stored over config.toml (names only)",
		"task/task.json":      "the task's settings, outcome and runs",
		"task/events.jsonl":   "the task's timeline, one event a line",
		"task/messages.jsonl": "the task's conversation",
	}
	for _, f := range files {
		what, ok := about[f]
		if !ok && strings.HasPrefix(f, "logs/") {
			what = fmt.Sprintf("the last %d lines of the log", b.LogLines)
			if strings.HasSuffix(f, ".task.log") {
				what = "the log's lines that name the task or its runs"
			}
		}
		fmt.Fprintf(&s, "  %-22s %s\n", f, what)
	}
	s.WriteString("\nWhat was taken out\n" +
		"  - secrets, tokens and passwords, and text shaped like a credential: " + Redacted + ", or a label such as [token github]\n" +
		"  - addresses and identities in the configuration (public URL, hosts, sign-in provider): " + Redacted + "\n" +
		"  - URLs: only their scheme is left (https://[redacted]); addresses on this machine keep their path, not their query\n" +
		"  - e-mail addresses: [email]\n" +
		"  - your home folder: ~; each project's folder: [project N]; your account's name: [user]\n" +
		"  - in the logs, the agent and branch names, which repeat a task's title: [withheld]\n")
	if b.Task != nil && !b.Task.Text {
		s.WriteString("  - the task's title, brief and conversation, and any sentence its timeline quotes: [withheld: N characters]\n")
	}
	if b.Task != nil && b.Task.Text {
		s.WriteString("\nThe task's title, brief and conversation are included, as asked: they may hold code and\n" +
			"private details the patterns above cannot recognise.\n")
	}
	s.WriteString("\nRead the files before you share them: the redaction works on patterns and cannot know every\nprivate name.\n")
	if b.DoctorNote != "" && b.Doctor != nil {
		fmt.Fprintf(&s, "\n%s\n", b.Redactor.Text(b.DoctorNote))
	}
	if len(b.Problems) > 0 {
		s.WriteString("\nNot included\n")
		for _, p := range b.Problems {
			fmt.Fprintf(&s, "  - %s\n", b.Redactor.Text(p))
		}
	}
	return s.String()
}
