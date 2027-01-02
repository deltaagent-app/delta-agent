// Package health is the shared shape of Delta Agent's system checks: what
// `delta-agent doctor` prints and what Settings › Health shows. A check says
// what it found, what that means in plain words and how to fix it: a command
// to run, a place in the UI, or an action the server can take itself.
//
// The checks themselves run in cmd/delta-agent (they reach into the container,
// isolation and runtime helpers there); serve hands the same sequence to the
// API, so the page and the command report the same conditions.
package health

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/i18n"
)

// Status is a check's outcome.
type Status string

const (
	// OK: works as it should.
	OK Status = "ok"
	// Info: worth knowing, nothing to fix.
	Info Status = "info"
	// Warn: something works worse or less safely than it could, or an
	// optional feature is unusable.
	Warn Status = "warn"
	// Fail: Delta Agent cannot do its core job (start or reach agents) until it
	// is fixed. One failing check makes the whole report not ready
	// (Summary.Ready), so a problem that leaves tasks working is a Warn.
	Fail Status = "fail"
)

// Groups order the page and name each check's area.
const (
	GroupRuntime   = "runtime"
	GroupAgents    = "agents"
	GroupTools     = "tools"
	GroupSecurity  = "security"
	GroupStorage   = "storage"
	GroupContainer = "container"
	GroupOutbound  = "outbound"
	GroupServer    = "server"
)

// ActionUseHost is the fix action that moves agents from herdr to the
// built-in terminal host: the live switch Settings › Runtime makes.
const ActionUseHost = "runtime.use_host"

// Fix is what to do about a check that is not OK. Every field is optional;
// a fix has at least Text.
//
// A text field's _msg sibling (TextMsg, ActionLabelMsg, LinkLabelMsg,
// URLLabelMsg) is the same text as the panel's catalogue words it (internal/i18n). The English
// fields stay what doctor and the diagnostics file print.
type Fix struct {
	// Text is the remedy in one plain sentence.
	Text    string    `json:"text"`
	TextMsg *i18n.Msg `json:"text_msg,omitempty"`
	// Command is the exact shell command to run, when there is one.
	Command string `json:"command,omitempty"`
	// Action names a fix the server performs itself (POST /api/health/fix).
	Action         string    `json:"action,omitempty"`
	ActionLabel    string    `json:"action_label,omitempty"`
	ActionLabelMsg *i18n.Msg `json:"action_label_msg,omitempty"`
	// Link is a place in the UI that fixes it, such as /settings#herdr.
	Link         string    `json:"link,omitempty"`
	LinkLabel    string    `json:"link_label,omitempty"`
	LinkLabelMsg *i18n.Msg `json:"link_label_msg,omitempty"`
	// URL is a page outside Delta Agent that helps, such as a program's install
	// instructions.
	URL         string    `json:"url,omitempty"`
	URLLabel    string    `json:"url_label,omitempty"`
	URLLabelMsg *i18n.Msg `json:"url_label_msg,omitempty"`
}

// NewFix is a fix whose text m words with args.
func NewFix(m i18n.Message, args i18n.Args) *Fix {
	f := &Fix{}
	f.Text, f.TextMsg = m.Say(args)
	return f
}

// WithCommand sets the command to run.
func (f *Fix) WithCommand(command string) *Fix {
	f.Command = command
	return f
}

// WithLink sets the place in the UI that fixes it, and the label naming it.
func (f *Fix) WithLink(link string, label i18n.Message) *Fix {
	f.Link = link
	f.LinkLabel, f.LinkLabelMsg = label.Say(nil)
	return f
}

// WithURL sets the outside page that helps, and the label naming it.
func (f *Fix) WithURL(url string, label i18n.Message) *Fix {
	f.URL = url
	f.URLLabel, f.URLLabelMsg = label.Say(nil)
	return f
}

// WithAction sets a fix the server performs, and its button's label.
func (f *Fix) WithAction(action string, label i18n.Message) *Fix {
	f.Action = action
	f.ActionLabel, f.ActionLabelMsg = label.Say(nil)
	return f
}

// Check is one finding. TitleMsg, SummaryMsg and ExplainMsg are the title,
// summary and explanation as the panel's catalogue words them; a title that
// is a name (git, an agent platform) has none.
type Check struct {
	// ID is stable across runs, such as "agent.claude.signed_in".
	ID     string `json:"id"`
	Group  string `json:"group"`
	Status Status `json:"status"`
	// Title names what was checked, short: "Claude Code sign-in".
	Title    string    `json:"title"`
	TitleMsg *i18n.Msg `json:"title_msg,omitempty"`
	// Summary is the finding in one line: doctor's line.
	Summary    string    `json:"summary"`
	SummaryMsg *i18n.Msg `json:"summary_msg,omitempty"`
	// Explain says what the finding means for the operator, in plain words.
	Explain    string    `json:"explain,omitempty"`
	ExplainMsg *i18n.Msg `json:"explain_msg,omitempty"`
	// Detail is the raw error or output behind the finding. It stays as the
	// error or the program said it.
	Detail string `json:"detail,omitempty"`
	Fix    *Fix   `json:"fix,omitempty"`
}

// Fact is one line of doctor's header: a value worth seeing, not a verdict.
// The panel words the labels itself; ValueMsg words a value made of words
// ("disabled"), and a path or a version has none.
type Fact struct {
	Label    string    `json:"label"`
	Value    string    `json:"value"`
	ValueMsg *i18n.Msg `json:"value_msg,omitempty"`
	// Path marks a value the UI offers to copy.
	Path bool `json:"path,omitempty"`
}

// LogFile is a log the operator may need to read. LabelMsg and NoteMsg are
// its label and note as the panel's catalogue words them.
type LogFile struct {
	Label    string    `json:"label"`
	LabelMsg *i18n.Msg `json:"label_msg,omitempty"`
	Path     string    `json:"path"`
	// Exists is false for a log the process has not written yet.
	Exists bool  `json:"exists"`
	Size   int64 `json:"size,omitempty"`
	// Note says where the log goes when it is not a file Delta Agent knows.
	Note    string    `json:"note,omitempty"`
	NoteMsg *i18n.Msg `json:"note_msg,omitempty"`
}

// Options choose how much runs.
type Options struct {
	// Full adds the checks that are slow or talk to other services: the
	// forge CLIs' sign-in (gh asks GitHub) and the interactive shell probe.
	Full bool
	// Deep adds the probes that start containers.
	Deep bool
}

// Summary counts a report's checks by status.
type Summary struct {
	OK   int `json:"ok"`
	Info int `json:"info"`
	Warn int `json:"warn"`
	Fail int `json:"fail"`
	// Status is the worst status among the checks.
	Status Status `json:"status"`
	// Ready says a first task can run here: checks ran and none failed.
	Ready bool `json:"ready"`
}

// Report is one run of the checks.
type Report struct {
	GeneratedAt time.Time `json:"generated_at"`
	DurationMS  int64     `json:"duration_ms"`
	Full        bool      `json:"full"`
	Deep        bool      `json:"deep"`
	Summary     Summary   `json:"summary"`
	Facts       []Fact    `json:"facts"`
	Checks      []Check   `json:"checks"`
	Logs        []LogFile `json:"logs"`
}

// Summarize counts checks by status and says whether a task can run.
func Summarize(checks []Check) Summary {
	s := Summary{Status: OK}
	for _, c := range checks {
		switch c.Status {
		case OK:
			s.OK++
		case Info:
			s.Info++
		case Warn:
			s.Warn++
		case Fail:
			s.Fail++
		}
		if rank(c.Status) > rank(s.Status) {
			s.Status = c.Status
		}
	}
	s.Ready = len(checks) > 0 && s.Fail == 0
	return s
}

func rank(s Status) int {
	switch s {
	case Fail:
		return 3
	case Warn:
		return 2
	case Info:
		return 1
	default:
		return 0
	}
}

// Reporter receives findings as they are made.
type Reporter interface {
	Fact(Fact)
	Check(Check)
	Log(LogFile)
}

// Runner runs the check sequence against rep.
type Runner func(ctx context.Context, opts Options, rep Reporter)

// Collector gathers a run into a Report. Safe for concurrent use.
type Collector struct {
	mu     sync.Mutex
	facts  []Fact
	checks []Check
	logs   []LogFile
	seen   map[string]int
}

func (c *Collector) Fact(f Fact) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.facts = append(c.facts, f)
}

// Check records a finding. An ID seen before gets a numeric suffix, so the
// page can key rows by it.
func (c *Collector) Check(ch Check) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = map[string]int{}
	}
	c.seen[ch.ID]++
	if n := c.seen[ch.ID]; n > 1 {
		ch.ID = fmt.Sprintf("%s.%d", ch.ID, n)
	}
	c.checks = append(c.checks, ch)
}

func (c *Collector) Log(l LogFile) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logs = append(c.logs, l)
}

// Report returns what was collected.
func (c *Collector) Report(started time.Time, opts Options) Report {
	c.mu.Lock()
	defer c.mu.Unlock()
	checks := append([]Check(nil), c.checks...)
	return Report{
		GeneratedAt: time.Now().UTC(),
		DurationMS:  time.Since(started).Milliseconds(),
		Full:        opts.Full,
		Deep:        opts.Deep,
		Summary:     Summarize(checks),
		Facts:       append([]Fact{}, c.facts...),
		Checks:      append([]Check{}, checks...),
		Logs:        append([]LogFile{}, c.logs...),
	}
}

// Run runs runner and returns its report.
func Run(ctx context.Context, runner Runner, opts Options) Report {
	started := time.Now()
	var c Collector
	runner(ctx, opts, &c)
	return c.Report(started, opts)
}

// Printer writes findings as doctor's text, one line per check as it
// arrives, and keeps them for the verdict.
type Printer struct {
	W      io.Writer
	mu     sync.Mutex
	checks []Check
}

func (p *Printer) Fact(f Fact) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintf(p.W, "  %-12s %s\n", f.Label, f.Value)
}

func (p *Printer) Check(c Check) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprint(p.W, Format(c))
	p.checks = append(p.checks, c)
}

func (p *Printer) Log(l LogFile) {
	p.mu.Lock()
	defer p.mu.Unlock()
	where := l.Path
	switch {
	case l.Path == "":
		where = l.Note
	case !l.Exists:
		where += " (not written yet)"
	}
	fmt.Fprintf(p.W, "  %-12s %s\n", strings.ToLower(l.Label), where)
}

// Summary counts the checks printed so far.
func (p *Printer) Summary() Summary {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Summarize(p.checks)
}

// Failing are the failed checks printed so far.
func (p *Printer) Failing() []Check {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(p.checks), func(c Check) bool { return c.Status != Fail })
}

// Verdict is doctor's last word on the checks printed so far (see Verdict).
func (p *Printer) Verdict() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Verdict(p.checks)
}

// Verdict says whether a task can run, and when it cannot, what has to be
// fixed first: each failing check with its fix.
func Verdict(checks []Check) string {
	s := Summarize(checks)
	switch {
	case s.Ready:
		return "Ready: a task can run.\n"
	case s.Fail == 0:
		return "Not ready: no checks ran.\n"
	}
	var b strings.Builder
	b.WriteString("Not ready. Fix this before the first task:\n")
	n := 0
	for _, c := range checks {
		if c.Status != Fail {
			continue
		}
		n++
		fmt.Fprintf(&b, "  %d. %s\n", n, c.Summary)
		if c.Fix != nil {
			fmt.Fprintf(&b, "     %s\n", fixLine(c.Fix))
		}
	}
	return b.String()
}

// Prefix is doctor's six-column status label.
func Prefix(s Status) string {
	switch s {
	case OK:
		return "OK    "
	case Warn:
		return "WARN  "
	case Fail:
		return "FAIL  "
	default:
		return "INFO  "
	}
}

// Format renders c as doctor's lines: the status and summary, then the
// explanation and the fix indented under it.
func Format(c Check) string {
	var b strings.Builder
	b.WriteString(Prefix(c.Status))
	b.WriteString(c.Summary)
	b.WriteByte('\n')
	indent := func(s string) {
		for _, line := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
			b.WriteString("      ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	if c.Explain != "" {
		indent(c.Explain)
	}
	if c.Detail != "" && c.Status != OK {
		indent("(" + c.Detail + ")")
	}
	if c.Fix != nil && c.Status != OK {
		indent(fixLine(c.Fix))
	}
	return b.String()
}

// fixLine is f on one line: what to do, then the command or the place in
// the web UI that does it, then the outside page that helps.
func fixLine(f *Fix) string {
	line := "fix: " + strings.TrimSuffix(f.Text, ".")
	switch {
	case f.Command != "":
		line += ": " + f.Command
	case f.Link != "" && f.LinkLabel != "":
		line += " (" + f.LinkLabel + " in the web UI)"
	}
	if f.URL != "" {
		line += " (" + f.URLLabel + ": " + f.URL + ")"
	}
	return line
}

// Tee sends every finding to each reporter.
type Tee []Reporter

func (t Tee) Fact(f Fact) {
	for _, r := range t {
		r.Fact(f)
	}
}

func (t Tee) Check(c Check) {
	for _, r := range t {
		r.Check(c)
	}
}

func (t Tee) Log(l LogFile) {
	for _, r := range t {
		r.Log(l)
	}
}
