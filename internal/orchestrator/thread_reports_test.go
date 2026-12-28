package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func bodies(sections []model.ReportSection) map[string]string {
	out := map[string]string{}
	for _, s := range sections {
		out[s.Key] = s.Body
	}
	return out
}

const wellFormed = `# Regional orders data review

## Summary
North sold the most units.

## Evidence
- North: 27 units [file: orders.csv, rows 1, 5].
- Missing evidence: March is not in the file.

## Tables
| Region | Units |
| --- | --- |
| North | 27 |

## Uncertainties
Two values are missing.

## Recommended actions
1. **Fill the gaps**
   - Done when: East and West have every value.`

func TestParseReport(t *testing.T) {
	for _, tc := range []struct {
		name, text, title string
		want              map[string]string
		ok                bool
	}{
		{name: "well formed", text: wellFormed, title: "Regional orders data review", ok: true, want: map[string]string{
			model.ReportSummary:       "North sold the most units.",
			model.ReportTables:        "| Region | Units |\n| --- | --- |\n| North | 27 |",
			model.ReportUncertainties: "Two values are missing.",
		}},
		{name: "fenced, CRLF", text: "```markdown\r\n" + strings.ReplaceAll(wellFormed, "\n", "\r\n") + "\r\n```", title: "Regional orders data review", ok: true,
			want: map[string]string{model.ReportSummary: "North sold the most units."}},
		{name: "no headings", text: "Just a paragraph about the orders.", ok: true,
			want: map[string]string{model.ReportSummary: "Just a paragraph about the orders.", model.ReportEvidence: "", model.ReportActions: ""}},
		{name: "bold and numbered headings, other names", ok: true,
			text: "**TL;DR**\nShort.\n\n1. Key findings\n\n## 2) Key findings\n- one\n\n**Limitations:**\nSome.\n\n### Next steps\n1. **Do it**",
			want: map[string]string{model.ReportSummary: "Short.\n\n1. Key findings", model.ReportEvidence: "- one",
				model.ReportUncertainties: "Some.", model.ReportActions: "1. **Do it**"}},
		{name: "unknown and sub headings stay in their section", ok: true,
			text: "## Summary\nA.\n## Background\nB.\n## Evidence\n### Data sources\nC.\n**Missing evidence**\nD.",
			want: map[string]string{model.ReportSummary: "A.\n## Background\nB.", model.ReportEvidence: "### Data sources\nC.\n**Missing evidence**\nD.", model.ReportTables: ""}},
		{name: "headings inside code stay", ok: true,
			text: "## Evidence\n```\n## Summary\n```\n## Evidence\nmore",
			want: map[string]string{model.ReportEvidence: "```\n## Summary\n```\nmore", model.ReportSummary: ""}},
		{name: "preamble goes to the summary", ok: true, text: "Here is your report.\n## Evidence\nE.",
			want: map[string]string{model.ReportSummary: "Here is your report.", model.ReportEvidence: "E."}},
		{name: "a section name as the top heading is not a title", ok: true, text: "# Summary\nS.",
			want: map[string]string{model.ReportSummary: "S."}},
		{name: "empty", text: "  \n\n"},
		{name: "headings only", text: "# Title\n## Summary\n## Evidence\n## Tables\n", title: "Title"},
		{name: "broken markup", text: "#\n##\n**\n```\n## Summary", ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title, sections, ok := parseReport(tc.text)
			if ok != tc.ok || title != tc.title {
				t.Fatalf("title %q ok %v, want %q %v", title, ok, tc.title, tc.ok)
			}
			if len(sections) != len(model.ReportSectionKeys) {
				t.Fatalf("sections: %+v", sections)
			}
			for i, s := range sections {
				if s.Key != model.ReportSectionKeys[i] {
					t.Fatalf("section %d is %s", i, s.Key)
				}
			}
			got := bodies(sections)
			for key, want := range tc.want {
				if got[key] != want {
					t.Errorf("%s = %q, want %q", key, got[key], want)
				}
			}
		})
	}
}

func TestParseSection(t *testing.T) {
	for _, tc := range []struct{ text, key, want string }{
		{"A shorter summary.", model.ReportSummary, "A shorter summary."},
		{"## Summary\nA shorter summary.", model.ReportSummary, "A shorter summary."},
		{"Sure, here it is:\n\n## Tables\n| a |\n\n## Evidence\nignored", model.ReportTables, "| a |"},
		{"```markdown\n## Tables\n| a |\n```", model.ReportTables, "| a |"},
		{"## Tables\n", model.ReportTables, ""},
		{"  ", model.ReportSummary, ""},
		// A heading that names another section is kept as text.
		{"### Data quality\nGood.", model.ReportEvidence, "### Data quality\nGood."},
	} {
		if got := parseSection(tc.text, tc.key); got != tc.want {
			t.Errorf("parseSection(%q, %s) = %q, want %q", tc.text, tc.key, got, tc.want)
		}
	}
}

// reportModel stands in for the model: it answers a generation with
// wellFormed and a refine with the refined text, and records each input.
type reportModel struct {
	mu      sync.Mutex
	inputs  [][]turnText
	hold    chan struct{}
	started chan struct{}
	answer  func(last string) string
}

func (m *reportModel) run(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
	m.mu.Lock()
	m.inputs = append(m.inputs, h)
	hold, started, answer := m.hold, m.started, m.answer
	m.mu.Unlock()
	last := h[len(h)-1].Content
	if last == "question" {
		return "North sold 27 units [file: orders.csv, rows 1-3].", nil, nil
	}
	emit("# Regional")
	if started != nil {
		close(started)
	}
	if hold != nil {
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-hold:
		}
	}
	if answer != nil {
		return answer(last), &model.Usage{Output: 7}, nil
	}
	if strings.HasPrefix(last, "Rewrite only") {
		return "## Summary\nNorth sold 27 units in January and February.", &model.Usage{Output: 5}, nil
	}
	return wellFormed, &model.Usage{Output: 9}, nil
}

// holdNext makes the next job wait for the returned release, and closes
// started when it begins.
func (m *reportModel) holdNext() (started, release chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hold, m.started = make(chan struct{}), make(chan struct{})
	return m.started, m.hold
}

func (m *reportModel) free() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hold, m.started = nil, nil
}

func (m *reportModel) answerWith(f func(string) string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answer = f
}

func (m *reportModel) last() []turnText {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inputs[len(m.inputs)-1]
}

func (m *reportModel) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.inputs)
}

func settledReport(t *testing.T, o *Orchestrator, id, report string) *model.AgentReportView {
	t.Helper()
	until := time.Now().Add(time.Minute)
	for time.Now().Before(until) {
		v, err := o.GetReport(t.Context(), chatOwner, id, report, 0)
		if err != nil {
			t.Fatal(err)
		}
		if v.Job == nil || v.Job.State != "pending" {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the report's job did not settle")
	return nil
}

func reportCode(err error) string {
	var r *ReportError
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestReportJobs(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := t.Context()
	m := &reportModel{}
	o.turns.run = m.run
	id := testThread(t, o)

	if _, _, err := o.CreateReport(ctx, chatOwner, id, "r1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a report of a thread without an answer: %v", err)
	}
	if _, err := o.StartThreadTurn(ctx, chatOwner, id, "t1", "question", 0); err != nil {
		t.Fatal(err)
	}
	settledThread(t, o, id)
	if _, err := st.AddThreadFile(ctx, chatOwner, id, store.NewThreadFile{Name: "orders.csv", Kind: model.FileKindCSV,
		Content: "region,units\nNorth,12\n", Size: 22}, MaxThreadFiles); err != nil {
		t.Fatal(err)
	}

	// Generate: the conversation, then the files, then the instruction.
	started, release := m.holdNext()
	v, created, err := o.CreateReport(ctx, chatOwner, id, "r1")
	if err != nil || !created || v.Job == nil || v.Job.Kind != model.ReportJobGenerate || v.Revisions != 0 {
		t.Fatalf("create: %v %v %+v", err, created, v)
	}
	report := v.ID
	if !strings.HasPrefix(report, "rpt_") {
		t.Fatalf("report id %q", report)
	}
	<-started
	if v, _ = o.GetReport(ctx, chatOwner, id, report, 0); v.Job == nil || v.Job.Draft != "# Regional" {
		t.Fatalf("the draft: %+v", v.Job)
	}
	// A retry answers with the same report and starts nothing.
	if again, created, err := o.CreateReport(ctx, chatOwner, id, "r1"); err != nil || created || again.ID != report {
		t.Fatalf("retry: %v %v %+v", err, created, again)
	}
	if _, _, err := o.ReviseReport(ctx, chatOwner, id, report, ReportReviseInput{Base: 0, Restore: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an edit without a base: %v", err)
	}
	close(release)
	m.free()
	v = settledReport(t, o, id, report)
	if m.calls() != 2 {
		t.Fatalf("model calls = %d, want the turn and one generation", m.calls())
	}
	in := m.last()
	if in[0] != (turnText{"user", "question"}) || in[1].Role != "assistant" || in[2].Role != turnFilesRole ||
		in[3].Role != "user" || in[3].Content != reportInstruction || len(in) != 4 {
		t.Fatalf("the generation's input: %+v", in)
	}
	got := bodies(v.Revision.Sections)
	if v.Title != "Regional orders data review" || v.Revisions != 1 || v.Revision.Kind != model.ReportGenerated ||
		got[model.ReportSummary] != "North sold the most units." || v.Revision.Usage.Output != 9 {
		t.Fatalf("the first revision: %+v %+v", v.AgentReport, v.Revision)
	}
	b := v.Revision.Basis
	if b.Turns != 1 || b.Omitted != 0 || b.From == nil || b.To == nil || len(b.Files) != 1 || b.Files[0].Name != "orders.csv" {
		t.Fatalf("the basis: %+v", b)
	}

	// Refine one section: the report and the request go last.
	if _, err := o.StartReportJob(ctx, chatOwner, id, report, ReportJobInput{Kind: model.ReportJobRefine, Section: "nope", Instruction: "x", Base: 1}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown section: %v", err)
	}
	if _, err := o.StartReportJob(ctx, chatOwner, id, report, ReportJobInput{Kind: model.ReportJobRefine, Section: model.ReportSummary, Instruction: "Name the months", Base: 1}); err != nil {
		t.Fatal(err)
	}
	v = settledReport(t, o, id, report)
	last := m.last()[len(m.last())-1].Content
	if !strings.HasPrefix(last, `Rewrite only the "Summary" section`) || !strings.Contains(last, "## Recommended actions") || !strings.HasSuffix(last, "Name the months") {
		t.Fatalf("the refine's instruction: %q", last)
	}
	refined := bodies(v.Revision.Sections)
	if v.Revisions != 2 || v.Revision.Kind != model.ReportRefined || v.Revision.Section != model.ReportSummary ||
		refined[model.ReportSummary] != "North sold 27 units in January and February." || refined[model.ReportTables] != got[model.ReportTables] {
		t.Fatalf("the refined revision: %+v", v.Revision)
	}

	// Correct a figure, then restore the first revision: both are new revisions.
	body := "| Region | Units |\n| --- | --- |\n| North | 28 |"
	if _, _, err := o.ReviseReport(ctx, chatOwner, id, report, ReportReviseInput{Base: 1, Section: model.ReportTables, Body: &body}); reportCode(err) != "report_stale" {
		t.Fatalf("an edit of an older revision: %v", err)
	}
	if v, _, err = o.ReviseReport(ctx, chatOwner, id, report, ReportReviseInput{Base: 2, Section: model.ReportTables, Body: &body}); err != nil ||
		v.Revisions != 3 || bodies(v.Revision.Sections)[model.ReportTables] != body {
		t.Fatalf("correct a figure: %v %+v", err, v)
	}
	if v, _, err = o.ReviseReport(ctx, chatOwner, id, report, ReportReviseInput{Base: 3, Restore: 1}); err != nil ||
		v.Revisions != 4 || v.Revision.RestoredFrom != 1 || bodies(v.Revision.Sections)[model.ReportTables] != got[model.ReportTables] {
		t.Fatalf("restore: %v %+v", err, v)
	}

	// An answer without any section fails as unreadable and saves nothing.
	m.answerWith(func(string) string { return "## Summary\n## Evidence\n" })
	if _, err := o.StartReportJob(ctx, chatOwner, id, report, ReportJobInput{Kind: model.ReportJobGenerate, Base: 4}); err != nil {
		t.Fatal(err)
	}
	v = settledReport(t, o, id, report)
	if v.Job == nil || v.Job.State != "failed" || v.Job.Failure != "unreadable" || v.Revisions != 4 {
		t.Fatalf("an unreadable answer: %+v", v.Job)
	}
	if v, err = o.StopReportJob(ctx, chatOwner, id, report); err != nil || v.Job != nil {
		t.Fatalf("dismiss the failure: %v %+v", err, v)
	}

	// Stop a running job: nothing is saved and the slot is free again.
	m.answerWith(nil)
	started, _ = m.holdNext()
	if _, err := o.StartReportJob(ctx, chatOwner, id, report, ReportJobInput{Kind: model.ReportJobGenerate, Base: 4}); err != nil {
		t.Fatal(err)
	}
	<-started
	if _, err := o.StartReportJob(ctx, chatOwner, id, report, ReportJobInput{Kind: model.ReportJobGenerate, Base: 4}); reportCode(err) != "report_busy" {
		t.Fatalf("a second job: %v", err)
	}
	if v, err = o.StopReportJob(ctx, chatOwner, id, report); err != nil || v.Job != nil || v.Revisions != 4 {
		t.Fatalf("stop: %v %+v", err, v)
	}
	m.free()

	// A pause holds reports as it holds turns.
	if _, err := o.Pause(ctx, PauseInput{}); err != nil {
		t.Fatal(err)
	}
	var paused *PausedError
	if _, err := o.StartReportJob(ctx, chatOwner, id, report, ReportJobInput{Kind: model.ReportJobGenerate, Base: 4}); !errors.As(err, &paused) {
		t.Fatalf("a job during a pause: %v", err)
	}
	if _, _, err := o.CreateReport(ctx, chatOwner, id, "r2"); !errors.As(err, &paused) {
		t.Fatalf("a report during a pause: %v", err)
	}
	if _, err := o.Resume(ctx, PauseInput{}); err != nil {
		t.Fatal(err)
	}

	// Another person reaches nothing.
	if _, err := o.GetReport(ctx, "usr_other", id, report, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("another person's read: %v", err)
	}
	if list, err := o.ListReports(ctx, chatOwner, id); err != nil || len(list) != 1 {
		t.Fatalf("list: %v %+v", err, list)
	}

	// Deleting the thread stops a running job and erases the report.
	started, _ = m.holdNext()
	if _, _, err := o.CreateReport(ctx, chatOwner, id, "r3"); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := o.DeleteThread(ctx, chatOwner, id, false); err != nil {
		t.Fatal(err)
	}
	o.closeThreadTurns()
	if _, err := st.GetReport(ctx, chatOwner, id, report, 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the report after its thread's deletion: %v", err)
	}
	assertNoWork(t, st)
}

func TestReportJobsInterruptedAtBoot(t *testing.T) {
	st := newTestStore(t)
	ctx := t.Context()
	cfg := config.Defaults()
	o := New(Deps{Config: cfg, Store: st, Bus: events.New()})
	o.turns.run = (&reportModel{}).run
	id := testThread(t, o)
	if _, err := o.StartThreadTurn(ctx, chatOwner, id, "t1", "question", 0); err != nil {
		t.Fatal(err)
	}
	settledThread(t, o, id)
	o.Close()
	// A job the previous process left pending.
	r, _, err := st.CreateReport(ctx, chatOwner, id, store.NewReport{ClientID: "c", Title: "t", JobID: "job-old", Limit: MaxThreadReports})
	if err != nil {
		t.Fatal(err)
	}
	o = New(Deps{Config: cfg, Store: st, Bus: events.New()})
	t.Cleanup(o.Close)
	v, err := o.GetReport(ctx, chatOwner, id, r.ID, 0)
	if err != nil || v.Job == nil || v.Job.State != "failed" || v.Job.Failure != "interrupted" {
		t.Fatalf("after a restart: %v %+v", err, v)
	}
	assertNoWork(t, st)
}
