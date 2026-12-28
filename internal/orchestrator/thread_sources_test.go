package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	_ "time/tzdata" // the zone cases need Europe/Amsterdam and Pacific/Auckland on any host

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
)

func TestSourceWindowResolvesInTheZone(t *testing.T) {
	ams, _ := time.LoadLocation("Europe/Amsterdam")
	// Wednesday 25 November 2026, 00:30 in Amsterdam: still Tuesday in UTC.
	now := time.Date(2026, time.November, 25, 0, 30, 0, 0, ams)
	day := func(loc *time.Location, month time.Month, d int) time.Time {
		return time.Date(2026, month, d, 0, 0, 0, 0, loc).UTC()
	}
	cases := []struct {
		r          model.SourceRange
		from, to   string
		start, end time.Time
	}{
		{model.SourceRange{Preset: model.SourceToday, Timezone: "Europe/Amsterdam"},
			"2026-11-25", "2026-11-25", day(ams, 11, 25), day(ams, 11, 26)},
		{model.SourceRange{Preset: model.SourceToday, Timezone: "UTC"},
			"2026-11-24", "2026-11-24", day(time.UTC, 11, 24), day(time.UTC, 11, 25)},
		{model.SourceRange{Preset: model.SourceThisWeek, Timezone: "Europe/Amsterdam"},
			"2026-11-23", "2026-11-25", day(ams, 11, 23), day(ams, 11, 26)},
		{model.SourceRange{Preset: model.SourceLastWeek, Timezone: "Europe/Amsterdam"},
			"2026-11-16", "2026-11-22", day(ams, 11, 16), day(ams, 11, 23)},
		{model.SourceRange{Preset: model.SourceLast7Days, Timezone: "Europe/Amsterdam"},
			"2026-11-19", "2026-11-25", day(ams, 11, 19), day(ams, 11, 26)},
		{model.SourceRange{Preset: model.SourceLast30Days, Timezone: "Europe/Amsterdam"},
			"2026-10-27", "2026-11-25", day(ams, 10, 27), day(ams, 11, 26)},
		// Both dates are included; the week of the DST change lasts 7 days
		// and one hour.
		{model.SourceRange{Preset: model.SourceCustom, From: "2026-10-19", To: "2026-10-25", Timezone: "Europe/Amsterdam"},
			"2026-10-19", "2026-10-25", day(ams, 10, 19), day(ams, 10, 26)},
	}
	for _, c := range cases {
		w, err := resolveWindow(c.r, now)
		if err != nil {
			t.Fatalf("%+v: %v", c.r, err)
		}
		if w.From != c.from || w.To != c.to || !w.Start.Equal(c.start) || !w.End.Equal(c.end) {
			t.Errorf("%+v: got %s..%s [%s, %s), want %s..%s [%s, %s)", c.r, w.From, w.To, w.Start, w.End, c.from, c.to, c.start, c.end)
		}
	}
	if w, _ := resolveWindow(cases[6].r, now); w.End.Sub(w.Start) != 7*24*time.Hour+time.Hour {
		t.Errorf("DST week lasts %v", w.End.Sub(w.Start))
	}
	// Sunday is the last day of this week, not the first of the next.
	sunday := time.Date(2026, time.November, 29, 23, 0, 0, 0, ams)
	if w, _ := resolveWindow(model.SourceRange{Preset: model.SourceThisWeek, Timezone: "Europe/Amsterdam"}, sunday); w.From != "2026-11-23" || w.To != "2026-11-29" {
		t.Errorf("Sunday's week %s..%s", w.From, w.To)
	}
	for _, bad := range []model.SourceRange{
		{Preset: model.SourceToday},
		{Preset: model.SourceToday, Timezone: "Local"},
		{Preset: model.SourceToday, Timezone: "Mars/Olympus"},
		{Preset: "yesterday", Timezone: "UTC"},
		{Preset: model.SourceToday, Timezone: "UTC", From: "2026-11-01"},
		{Preset: model.SourceCustom, Timezone: "UTC", From: "2026-11-02", To: "2026-11-01"},
		{Preset: model.SourceCustom, Timezone: "UTC", From: "2026-11-02"},
		{Preset: model.SourceCustom, Timezone: "UTC", From: "2025-01-01", To: "2026-11-01"},
		{Preset: model.SourceCustom, Timezone: "Europe/Amsterdam", From: "2025-11-01", To: "2026-11-02"},
	} {
		if _, err := resolveWindow(bad, now); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v, want invalid", bad, err)
		}
	}
	// A year of calendar days, both ends included, whatever DST does to it.
	year := model.SourceRange{Preset: model.SourceCustom, Timezone: "Europe/Amsterdam", From: "2025-11-02", To: "2026-11-02"}
	if w, err := resolveWindow(year, now); err != nil || w.From != "2025-11-02" || w.To != "2026-11-02" {
		t.Errorf("366 days: %+v, %v", w, err)
	}
}

// sourceWorld is Atlas and Pulse, which the person reads, and Orbit, which
// they do not, each with an issue, a task in review with a run, and work
// whose text must never reach the model.
type sourceWorld struct {
	o                    *Orchestrator
	atlas, pulse, orbit  *model.Project
	atlasIssue, orbitRef string
	mu                   sync.Mutex
	inputs               [][]turnText
	reaches              map[string]bool
	// zone is the person's timezone the API resolved; "" has none.
	zone string
}

const (
	sourceDescriptionCanary = "description-canary-7f3a"
	sourcePromptCanary      = "prompt-canary-7f3a"
)

func newSourceWorld(t *testing.T) *sourceWorld {
	t.Helper()
	o, st := newTestOrchestrator(t)
	// The operator token seals the secrets key, so a test can lock it.
	useTokenHash(t, o, keyTestToken)
	ctx := t.Context()
	w := &sourceWorld{o: o}
	w.atlas = createTestProject(t, o, "Atlas", t.TempDir())
	w.pulse = createTestProject(t, o, "Pulse", t.TempDir())
	w.orbit = createTestProject(t, o, "Orbit", t.TempDir())
	desc := sourceDescriptionCanary
	me := model.AssigneeMe
	w.atlasIssue = createTestIssue(t, o, w.atlas.ID, "Atlas login bug", IssueInput{Description: &desc, Assignee: &me}).Identifier
	closed := createTestIssue(t, o, w.atlas.ID, "Atlas closed this week", IssueInput{Description: &desc})
	if _, err := o.UpdateIssue(ctx, w.atlas.ID, closed.ID, IssueInput{Status: issueStatusp(model.IssueDone)}); err != nil {
		t.Fatal(err)
	}
	createTestIssue(t, o, w.pulse.ID, "Pulse onboarding", IssueInput{Description: &desc})
	w.orbitRef = createTestIssue(t, o, w.orbit.ID, "Orbit acquisition plan", IssueInput{Description: &desc}).Identifier

	now := time.Now().UTC()
	task := func(id, project, title string, status model.TaskStatus, run model.Run) {
		t.Helper()
		if err := st.CreateTask(ctx, model.Task{ID: id, ProjectID: project, Title: title, Prompt: sourcePromptCanary,
			RepoPath: t.TempDir(), AgentKind: "claude", Status: status, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
		run.ID, run.TaskID, run.Attempt, run.AgentKind, run.HerdrSession = "run_"+id, id, 1, "claude", "test"
		run.StartedAt, run.LastActivityAt = now, now
		if run.Status == "" {
			run.Status = model.RunEnded
		}
		if err := st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	task("tsk_atlas", w.atlas.ID, "Atlas review me", model.TaskReview, model.Run{Usage: &model.Usage{CostUSD: 1.5, Input: 100, Output: 10}})
	task("tsk_pulse", w.pulse.ID, "Pulse review me", model.TaskReview, model.Run{})
	task("tsk_orbit", w.orbit.ID, "Orbit secret task", model.TaskReview, model.Run{Usage: &model.Usage{CostUSD: 42.42}})

	w.reaches = map[string]bool{w.atlas.ID: true, w.pulse.ID: true}
	o.turns.run = func(ctx context.Context, h []turnText, emit func(string)) (string, *model.Usage, error) {
		w.mu.Lock()
		w.inputs = append(w.inputs, slices.Clone(h))
		w.mu.Unlock()
		return "Done [" + w.atlasIssue + "].", &model.Usage{Output: 3}, nil
	}
	return w
}

func (w *sourceWorld) reader() SourceReader {
	reaches := maps.Clone(w.reaches)
	return SourceReader{Reaches: func(id string) bool { return reaches[id] }, Zone: w.zone}
}

// turn runs one turn as the current reader and returns its input.
func (w *sourceWorld) turn(t *testing.T, id, question string) []turnText {
	t.Helper()
	ctx := WithSourceReader(t.Context(), w.reader())
	if _, err := w.o.StartThreadTurn(ctx, chatOwner, id, question, question, 0); err != nil {
		t.Fatal(err)
	}
	settledThread(t, w.o, id)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inputs[len(w.inputs)-1]
}

func sourceData(t *testing.T, input []turnText) (sourceBlock, string) {
	t.Helper()
	if len(input) < 2 || input[len(input)-2].Role != sourceRole {
		t.Fatalf("no work_sources before the question: %+v", input)
	}
	raw := input[len(input)-2].Content
	var b sourceBlock
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatal(err)
	}
	return b, raw
}

// sentBytes is the element's size on stdin, encoded as runClaudeTurn does.
func sentBytes(t *testing.T, raw string) int {
	t.Helper()
	sent, err := json.Marshal(turnText{sourceRole, raw})
	if err != nil {
		t.Fatal(err)
	}
	return len(bytes.ReplaceAll(sent, []byte("@"), []byte(`\u0040`)))
}

func projectIn(b sourceBlock, id string) *projectBlock {
	for i := range b.Projects {
		if b.Projects[i].ProjectID == id {
			return &b.Projects[i]
		}
	}
	return nil
}

var lastWeek = model.SourceRange{Preset: model.SourceLast7Days, Timezone: "UTC"}

func TestThreadSourcesNeverSendRestrictedData(t *testing.T) {
	w := newSourceWorld(t)
	ctx := t.Context()
	id := testThread(t, w.o)

	// Selecting a project the person does not read is refused.
	all := []string{w.atlas.ID, w.pulse.ID, w.orbit.ID}
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: all, Range: lastWeek}, w.reader()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("selecting Orbit: %v", err)
	}
	// Selected while they read it, Orbit is dropped once they no longer do.
	w.reaches[w.orbit.ID] = true
	view, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: all, Range: lastWeek}, w.reader())
	if err != nil || len(view.Projects) != 3 || view.Projects[2].Name != "Orbit" || view.Window == nil {
		t.Fatalf("select: %+v %v", view, err)
	}
	delete(w.reaches, w.orbit.ID)

	input := w.turn(t, id, "What changed this week and what is waiting on me?")
	if input[len(input)-1] != (turnText{"user", "What changed this week and what is waiting on me?"}) {
		t.Fatalf("question is not last: %+v", input)
	}
	b, raw := sourceData(t, input)
	for _, banned := range []string{"Orbit", w.orbit.ID, w.orbitRef, "42.42", "tsk_orbit",
		sourceDescriptionCanary, sourcePromptCanary, w.atlas.Path, w.pulse.Path} {
		if strings.Contains(raw, banned) {
			t.Errorf("model input holds %q:\n%s", banned, raw)
		}
	}
	if len(b.Dropped) != 1 || b.Dropped[0].Reason != model.SourceDroppedNoAccess || b.Dropped[0].ProjectID != "" {
		t.Fatalf("dropped %+v", b.Dropped)
	}
	atlas := projectIn(b, w.atlas.ID)
	if atlas == nil || atlas.Issues == nil || atlas.Issues.Opened != 2 || atlas.Issues.Closed != 1 ||
		atlas.Tasks == nil || atlas.Tasks.Created.Total != 1 || atlas.Usage.Status != model.SourceUsageComplete ||
		atlas.Usage.CostUSD == nil || *atlas.Usage.CostUSD != 1.5 {
		t.Fatalf("atlas %+v", atlas)
	}
	if atlas.Waiting == nil || atlas.Waiting.Review.Total != 1 || atlas.Waiting.Issues.Total != 1 ||
		atlas.Waiting.Issues.Items[0].Cite != "["+w.atlasIssue+"]" {
		t.Fatalf("atlas waiting %+v", atlas.Waiting)
	}
	// Missing usage: Pulse's run reported no cost.
	pulse := projectIn(b, w.pulse.ID)
	if pulse == nil || pulse.Usage.Status != model.SourceUsageMissing || pulse.Usage.CostUSD != nil ||
		!slices.ContainsFunc(pulse.Notes, func(n string) bool { return strings.HasPrefix(n, "Usage missing") }) {
		t.Fatalf("pulse %+v", pulse)
	}

	// The record: projects, range, counts and the citations offered.
	v, err := w.o.GetThread(ctx, chatOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil {
		t.Fatal(err)
	}
	rec := v.Messages[0].Sources
	if rec == nil || rec.Window.Preset != model.SourceLast7Days || len(rec.Projects) != 2 || rec.Bytes != sentBytes(t, raw) ||
		len(rec.Dropped) != 1 || rec.Dropped[0].ID != w.orbit.ID {
		t.Fatalf("record %+v", rec)
	}
	ra := rec.Projects[0]
	if ra.Name != "Atlas" || ra.Access != model.SourceAccessOK || ra.Counts.IssuesOpened != 2 || ra.Counts.IssuesClosed != 1 ||
		ra.Counts.TasksCreated != 1 || ra.Counts.CostUSD == nil || ra.Cites[w.atlasIssue] == "" || ra.Cites["task:tsk_atlas"] != "tsk_atlas" {
		t.Fatalf("atlas record %+v", ra)
	}
	if rp := rec.Projects[1]; rp.Usage != model.SourceUsageMissing || rp.Counts.CostUSD != nil {
		t.Fatalf("pulse record %+v", rp)
	}
	if v.Sources == nil || v.Sources.Projects[2].Access != model.SourceAccessNone || v.Sources.Projects[2].Name != "" {
		t.Fatalf("selection %+v", v.Sources)
	}
}

func TestThreadSourcesRecheckEveryTurn(t *testing.T) {
	w := newSourceWorld(t)
	ctx := t.Context()
	id := testThread(t, w.o)
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{
		Projects: []string{w.atlas.ID, w.pulse.ID}, Range: lastWeek}, w.reader()); err != nil {
		t.Fatal(err)
	}
	first, _ := sourceData(t, w.turn(t, id, "first"))
	if len(first.Projects) != 2 || len(first.Dropped) != 0 {
		t.Fatalf("first %+v", first)
	}
	firstAtlas := func() model.TurnSourceProject {
		t.Helper()
		v, err := w.o.GetThread(ctx, chatOwner, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil {
			t.Fatal(err)
		}
		return v.Messages[0].Sources.Projects[0]
	}
	if a := firstAtlas(); a.Counts.IssuesOpened != 2 || a.Counts.WaitingIssues != 1 || a.Cites[w.atlasIssue] == "" || a.Partial {
		t.Fatalf("first turn's Atlas with Issues on %+v %+v", a, a.Counts)
	}

	// Membership in Pulse is removed and Atlas turns its Issues module off.
	delete(w.reaches, w.pulse.ID)
	setModules(t, w.o, w.atlas.ID, map[string]bool{modules.Issues: false})
	second, raw := sourceData(t, w.turn(t, id, "second"))
	if len(second.Projects) != 1 || len(second.Dropped) != 1 || second.Dropped[0].Reason != model.SourceDroppedNoAccess {
		t.Fatalf("second %+v", second)
	}
	for _, banned := range []string{"Pulse", w.pulse.ID, "Atlas login bug", w.atlasIssue} {
		if strings.Contains(raw, banned) {
			t.Errorf("second input holds %q:\n%s", banned, raw)
		}
	}
	atlas := projectIn(second, w.atlas.ID)
	if atlas.Issues != nil || len(atlas.Waiting.Issues.Items) != 0 ||
		!slices.ContainsFunc(atlas.Notes, func(n string) bool { return strings.Contains(n, "Issues module is off") }) {
		t.Fatalf("atlas with Issues off %+v", atlas)
	}

	// The reopened thread hides what the owner no longer reaches, in the
	// first turn's record too, while the reply text stays.
	v, err := w.o.GetThread(ctx, chatOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil {
		t.Fatal(err)
	}
	gone := v.Messages[0].Sources.Projects[1]
	if gone.ID != w.pulse.ID || gone.Access != model.SourceAccessNone || gone.Name != "" || gone.Counts != nil || gone.Cites != nil {
		t.Fatalf("first turn's Pulse %+v", gone)
	}
	if v.Messages[1].Content == "" || !v.Messages[2].Sources.Projects[0].Partial {
		t.Fatalf("messages %+v", v.Messages)
	}
	if rec := v.Messages[2].Sources; len(rec.Dropped) != 1 || rec.Dropped[0].Name != "" {
		t.Fatalf("second record %+v", rec)
	}
	// The first turn read Atlas's issues while the module was on; with it
	// off, its record shows no issue figures or links, only the tasks.
	a := v.Messages[0].Sources.Projects[0]
	if c := a.Counts; c.IssuesOpened != 0 || c.IssuesClosed != 0 || c.IssueChanges != 0 || c.WaitingIssues != 0 ||
		c.TasksCreated != 1 || c.Waiting != 1 || !a.Partial || a.Cites[w.atlasIssue] != "" || a.Cites["task:tsk_atlas"] != "tsk_atlas" {
		t.Fatalf("first turn's Atlas with Issues off %+v %+v", a, a.Counts)
	}
	setModules(t, w.o, w.atlas.ID, map[string]bool{modules.Issues: true})
	if a := firstAtlas(); a.Counts.IssuesOpened != 2 || a.Cites[w.atlasIssue] == "" {
		t.Fatalf("first turn's Atlas with Issues on again %+v", a)
	}
	setModules(t, w.o, w.atlas.ID, map[string]bool{modules.Issues: false})

	// Archived: dropped by name, and no longer selectable.
	if _, err := w.o.UpdateProject(ctx, w.atlas.ID, ProjectInput{Archived: new(true)}); err != nil {
		t.Fatal(err)
	}
	third, _ := sourceData(t, w.turn(t, id, "third"))
	if len(third.Projects) != 0 || len(third.Dropped) != 2 || third.Dropped[0].Reason != model.SourceDroppedArchived || third.Dropped[0].Project != "Atlas" {
		t.Fatalf("third %+v", third)
	}
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: []string{w.atlas.ID}, Range: lastWeek}, w.reader()); !errors.Is(err, ErrProjectArchived) {
		t.Fatalf("select archived: %v", err)
	}

	// Without a reader (a path that did not resolve the caller) nothing goes.
	if _, err := w.o.StartThreadTurn(ctx, chatOwner, id, "fourth", "fourth", 0); err != nil {
		t.Fatal(err)
	}
	settledThread(t, w.o, id)
	fourth, _ := sourceData(t, w.inputs[len(w.inputs)-1])
	if len(fourth.Projects) != 0 || len(fourth.Dropped) != 2 || fourth.Dropped[1].Reason != model.SourceDroppedNoAccess {
		t.Fatalf("fourth %+v", fourth)
	}
}

func TestThreadSourcesStaleAndNoSelection(t *testing.T) {
	w := newSourceWorld(t)
	ctx := t.Context()
	id := testThread(t, w.o)

	// No selection: the input is exactly the conversation.
	if input := w.turn(t, id, "plain"); !slices.Equal(input, []turnText{{"user", "plain"}}) {
		t.Fatalf("no selection: %+v", input)
	}
	v, err := w.o.GetThread(ctx, chatOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil || v.Sources != nil || v.Messages[0].Sources != nil {
		t.Fatalf("no selection view %+v %v", v.Sources, err)
	}

	// A run still active in the range: its usage is counted so far.
	now := time.Now().UTC()
	if err := w.o.st.CreateRun(ctx, model.Run{ID: "run_live", TaskID: "tsk_atlas", Attempt: 2, AgentKind: "claude",
		HerdrSession: "test", Status: model.RunRunning, StartedAt: now, LastActivityAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: []string{w.atlas.ID}, Range: lastWeek}, w.reader()); err != nil {
		t.Fatal(err)
	}
	b, _ := sourceData(t, w.turn(t, id, "costs?"))
	atlas := projectIn(b, w.atlas.ID)
	if atlas.Usage.ActiveRuns != 1 || atlas.Usage.Status != model.SourceUsagePartial ||
		!slices.ContainsFunc(atlas.Notes, func(n string) bool { return strings.HasPrefix(n, "Stale") }) {
		t.Fatalf("stale %+v", atlas)
	}
	v, _ = w.o.GetThread(ctx, chatOwner, id)
	if err := w.o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil || !v.Messages[2].Sources.Projects[0].Stale {
		t.Fatalf("stale record %+v %v", v.Messages[2].Sources, err)
	}

	// Clearing the selection brings the plain input back.
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{}, w.reader()); err != nil {
		t.Fatal(err)
	}
	if input := w.turn(t, id, "again"); input[len(input)-2].Role == sourceRole {
		t.Fatalf("cleared selection still sent: %+v", input)
	}
	// Another owner's thread is not found.
	if _, err := w.o.SetThreadSources(ctx, "usr_other", id, ThreadSourcesInput{}, w.reader()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other owner: %v", err)
	}
}

func TestThreadSourcesFitTheBudget(t *testing.T) {
	w := newSourceWorld(t)
	ctx := t.Context()
	// @ goes out as \u0040 and quotes are encoded once more on stdin: the
	// cap holds for what is sent, not for the element before that.
	title := strings.Repeat(`Ask @lead about "it" `, 9)
	var projects []string
	for _, name := range []string{"Aster", "Birch", "Cedar", "Dahlia", "Elm", "Fern", "Gorse", "Hazel", "Iris", "Juniper"} {
		p := createTestProject(t, w.o, name, t.TempDir())
		projects = append(projects, p.ID)
		w.reaches[p.ID] = true
		for range 25 {
			createTestIssue(t, w.o, p.ID, title, IssueInput{})
		}
	}
	id := testThread(t, w.o)
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: projects, Range: lastWeek}, w.reader()); err != nil {
		t.Fatal(err)
	}
	b, raw := sourceData(t, w.turn(t, id, "everything"))
	sent := sentBytes(t, raw)
	if sent > maxSourceBytes || sent <= len(raw)+strings.Count(raw, "@")*5 {
		t.Fatalf("%d bytes sent for %d bytes of element", sent, len(raw))
	}
	touched := b.Projects[0].Issues.Touched
	if touched.Total != 25 || !touched.Truncated || touched.Shown >= 25 {
		t.Fatalf("touched %d of %d (truncated %v)", touched.Shown, touched.Total, touched.Truncated)
	}
	v, _ := w.o.GetThread(ctx, chatOwner, id)
	if err := w.o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil || !v.Messages[0].Sources.Truncated {
		t.Fatalf("record not truncated: %v", err)
	}
	if got := v.Messages[0].Sources.Bytes; got != sent {
		t.Fatalf("record says %d bytes, %d sent", got, sent)
	}
	// Only the citations the turn sent are recorded.
	if cites := v.Messages[0].Sources.Projects[0].Cites; len(cites) != touched.Shown {
		t.Fatalf("%d cites for %d shown", len(cites), touched.Shown)
	}
	// Eleven projects are refused.
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: append(projects, w.atlas.ID), Range: lastWeek}, w.reader()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("eleven: %v", err)
	}
}

// Titles go out masked or not at all: while the secrets key is locked a
// project holding sealed values is left out, never sent unmasked.
func TestThreadSourcesFailClosedWhileTheKeyIsLocked(t *testing.T) {
	w := newSourceWorld(t)
	ctx := t.Context()
	const value = "hunter2-source-title"
	// Written before the secret existed, so stored as typed.
	createTestIssue(t, w.o, w.atlas.ID, "Rotate "+value, IssueInput{})
	w.o.UnlockSecrets(keyTestToken)
	if _, err := w.o.CreateSecret(ctx, w.atlas.ID, SecretInput{Name: sp("API_TOKEN"), Value: sp(value)}); err != nil {
		t.Fatal(err)
	}
	id := testThread(t, w.o)
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{
		Projects: []string{w.atlas.ID, w.pulse.ID}, Range: lastWeek}, w.reader()); err != nil {
		t.Fatal(err)
	}

	w.o.forgetSecretsKey()
	locked, raw := sourceData(t, w.turn(t, id, "locked"))
	if len(locked.Projects) != 1 || projectIn(locked, w.pulse.ID) == nil || len(locked.Dropped) != 1 {
		t.Fatalf("locked %+v", locked)
	}
	if d := locked.Dropped[0]; d.ProjectID != w.atlas.ID || d.Reason != model.SourceDroppedFailed || !strings.Contains(d.Note, "secrets key") {
		t.Fatalf("locked drop %+v", d)
	}
	for _, banned := range []string{value, "Rotate", "Atlas login bug"} {
		if strings.Contains(raw, banned) {
			t.Errorf("locked input holds %q", banned)
		}
	}

	// Unlocked, Atlas goes again with the value masked.
	w.o.UnlockSecrets(keyTestToken)
	open, raw := sourceData(t, w.turn(t, id, "unlocked"))
	if projectIn(open, w.atlas.ID) == nil || strings.Contains(raw, value) || !strings.Contains(raw, "Rotate [secret API_TOKEN]") {
		t.Fatalf("unlocked input:\n%s", raw)
	}
}

// The person's timezone decides each turn's days: a selection saved in one
// zone follows their zone from the next turn on, without saving it again,
// and keeps its own zone only while they have none.
func TestThreadSourcesFollowThePersonsZone(t *testing.T) {
	w := newSourceWorld(t)
	ctx := t.Context()
	id := testThread(t, w.o)
	week := model.SourceRange{Preset: model.SourceThisWeek, Timezone: "Europe/Amsterdam"}
	inZone := func(zone string) model.SourceWindow {
		t.Helper()
		win, err := resolveWindow(model.SourceRange{Preset: model.SourceThisWeek, Timezone: zone}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return win
	}

	// No zone of their own: the zone the selection was saved with.
	view, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: []string{w.atlas.ID}, Range: week}, w.reader())
	if err != nil || view.Window == nil || view.Window.Timezone != "Europe/Amsterdam" {
		t.Fatalf("saved view %+v %v", view, err)
	}
	if b, _ := sourceData(t, w.turn(t, id, "first")); b.Range.Timezone != "Europe/Amsterdam" {
		t.Fatalf("first turn range %+v", b.Range)
	}

	// Their zone changes: the next turn and the shown window follow it,
	// while the stored selection and the turn before keep theirs.
	w.zone = "Pacific/Auckland"
	want := inZone("Pacific/Auckland")
	if b, _ := sourceData(t, w.turn(t, id, "second")); b.Range.Timezone != want.Timezone || b.Range.From != want.From || b.Range.To != want.To {
		t.Fatalf("second turn range %+v, want %+v", b.Range, want)
	}
	v, err := w.o.GetThread(ctx, chatOwner, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.o.DescribeThreadSources(ctx, chatOwner, v, w.reader()); err != nil {
		t.Fatal(err)
	}
	if v.Sources.Range.Timezone != "Europe/Amsterdam" || v.Sources.Window.Timezone != "Pacific/Auckland" || v.Sources.Window.From != want.From {
		t.Fatalf("view after the change %+v / %+v", v.Sources.Range, v.Sources.Window)
	}
	if first, second := v.Messages[0].Sources, v.Messages[2].Sources; first.Window.Timezone != "Europe/Amsterdam" ||
		second.Window.Timezone != "Pacific/Auckland" {
		t.Fatalf("turn records %+v / %+v", first.Window, second.Window)
	}

	// A range sent without a zone takes the person's; with neither it is refused.
	view, err = w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: []string{w.atlas.ID},
		Range: model.SourceRange{Preset: model.SourceToday}}, w.reader())
	if err != nil || view.Range.Timezone != "Pacific/Auckland" {
		t.Fatalf("zoneless range %+v %v", view, err)
	}
	w.zone = ""
	if _, err := w.o.SetThreadSources(ctx, chatOwner, id, ThreadSourcesInput{Projects: []string{w.atlas.ID},
		Range: model.SourceRange{Preset: model.SourceToday}}, w.reader()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zoneless range without a person zone: %v", err)
	}
}

func TestNormalizeTimeZone(t *testing.T) {
	for in, want := range map[string]string{"": "", "  ": "", " Europe/Amsterdam ": "Europe/Amsterdam", "UTC": "UTC"} {
		if got, err := NormalizeTimeZone(in); err != nil || got != want {
			t.Errorf("NormalizeTimeZone(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"Local", "local", "Mars/Olympus", "../etc/passwd", strings.Repeat("A", 65)} {
		if _, err := NormalizeTimeZone(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("NormalizeTimeZone(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}
