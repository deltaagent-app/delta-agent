package health

import (
	"context"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/i18n"
)

func TestFormat(t *testing.T) {
	got := Format(Check{
		Status: Warn, Summary: "agent codex not found in PATH",
		Explain: "Tasks on Codex fail to start.", Detail: "exec: not found",
		Fix: &Fix{Text: "Install Codex.", Command: "npm install -g @openai/codex"},
	})
	want := "WARN  agent codex not found in PATH\n" +
		"      Tasks on Codex fail to start.\n" +
		"      (exec: not found)\n" +
		"      fix: Install Codex: npm install -g @openai/codex\n"
	if got != want {
		t.Fatalf("Format =\n%s\nwant\n%s", got, want)
	}
	// An OK check prints its summary only, and a link-only fix names the place.
	if got := Format(Check{Status: OK, Summary: "git 2.47", Fix: &Fix{Text: "x"}}); got != "OK    git 2.47\n" {
		t.Fatalf("OK Format = %q", got)
	}
	if got := Format(Check{Status: Fail, Summary: "no agent", Fix: &Fix{Text: "Add one", Link: "/settings#agents", LinkLabel: "Settings › Agent platforms"}}); !strings.Contains(got, "fix: Add one (Settings › Agent platforms in the web UI)") {
		t.Fatalf("link Format = %q", got)
	}
}

func TestSummarize(t *testing.T) {
	s := Summarize([]Check{{Status: OK}, {Status: Info}, {Status: Warn}, {Status: Warn}})
	if s.OK != 1 || s.Info != 1 || s.Warn != 2 || s.Fail != 0 || s.Status != Warn {
		t.Fatalf("Summarize = %+v", s)
	}
	if !s.Ready {
		t.Fatal("warnings alone made the report not ready")
	}
	if s := Summarize(nil); s.Status != OK || s.Ready {
		t.Fatalf("empty Summarize = %+v", s)
	}
	if s := Summarize([]Check{{Status: Warn}, {Status: Fail}, {Status: Info}}); s.Status != Fail || s.Ready {
		t.Fatalf("fail Summarize = %+v", s)
	}
}

// Doctor's last lines: ready, or each failing check with its fix.
func TestVerdict(t *testing.T) {
	var out strings.Builder
	p := &Printer{W: &out}
	if got := p.Verdict(); got != "Not ready: no checks ran.\n" {
		t.Fatalf("empty verdict = %q", got)
	}
	p.Check(Check{Status: OK, Summary: "git 2.47"})
	p.Check(Check{Status: Warn, Summary: "glab is not signed in", Fix: &Fix{Text: "Sign it in"}})
	if got := p.Verdict(); got != "Ready: a task can run.\n" {
		t.Fatalf("ready verdict = %q", got)
	}
	p.Check(Check{Status: Fail, Summary: "git is not installed", Fix: &Fix{Text: "Install git", Command: "brew install git"}})
	p.Check(Check{Status: Fail, Summary: "no agent platform is enabled", Fix: &Fix{Text: "Add one.", Link: "/settings#agents", LinkLabel: "Settings › Agent platforms"}})
	want := "Not ready. Fix this before the first task:\n" +
		"  1. git is not installed\n" +
		"     fix: Install git: brew install git\n" +
		"  2. no agent platform is enabled\n" +
		"     fix: Add one (Settings › Agent platforms in the web UI)\n"
	if got := p.Verdict(); got != want {
		t.Fatalf("verdict =\n%s\nwant\n%s", got, want)
	}
	if s := p.Summary(); s.OK != 1 || s.Warn != 1 || s.Fail != 2 || s.Ready {
		t.Fatalf("summary = %+v", s)
	}
}

func TestRunCollectsAndDedupesIDs(t *testing.T) {
	r := Run(context.Background(), func(_ context.Context, opts Options, rep Reporter) {
		rep.Fact(Fact{Label: "version", Value: "dev"})
		rep.Check(Check{ID: "a", Status: OK})
		rep.Check(Check{ID: "a", Status: Fail})
		rep.Log(LogFile{Label: "Server log"})
	}, Options{Full: true})
	if !r.Full || r.Deep || len(r.Facts) != 1 || len(r.Logs) != 1 {
		t.Fatalf("report = %+v", r)
	}
	if len(r.Checks) != 2 || r.Checks[0].ID != "a" || r.Checks[1].ID != "a.2" {
		t.Fatalf("checks = %+v", r.Checks)
	}
	if r.Summary.Status != Fail || r.GeneratedAt.IsZero() {
		t.Fatalf("summary = %+v at %v", r.Summary, r.GeneratedAt)
	}
}

// A finding that quotes its command gets the command as its fix, worded,
// and doctor prints it under the line.
func TestRunCommand(t *testing.T) {
	c := Check{Status: Info, Summary: "x is built when the next task starts, or run `delta-agent container build`"}
	c.Fix = RunCommand(QuotedCommand(c.Summary))
	if c.Fix.Command != "delta-agent container build" || i18n.Render(c.Fix.TextMsg) != c.Fix.Text {
		t.Fatalf("fix = %+v", c.Fix)
	}
	want := "INFO  " + c.Summary + "\n      fix: Run this command: delta-agent container build\n"
	if got := Format(c); got != want {
		t.Fatalf("Format = %q, want %q", got, want)
	}
	if QuotedCommand("no command here") != "" {
		t.Fatal("QuotedCommand found a command in plain text")
	}
}
