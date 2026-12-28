package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the DST cases need Europe/Amsterdam on any host

	"deltaagent.app/delta-agent/internal/model"
)

func amsterdam(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Fatalf("load location: %v", err)
	}
	return loc
}

// insightClock is Wednesday 25 November 2026 12:00 in Amsterdam (CET). With
// three weeks the window is W46 (9 Nov), W47 (16 Nov) and W48 (23 Nov).
func insightClock(t *testing.T) (time.Time, func(month time.Month, day, hour, minute int) time.Time) {
	loc := amsterdam(t)
	at := func(month time.Month, day, hour, minute int) time.Time {
		return time.Date(2026, month, day, hour, minute, 0, 0, loc)
	}
	return at(time.November, 25, 12, 0), at
}

type insightSeed struct {
	t  *testing.T
	s  *Store
	n  int
	db *sql.DB
}

func newInsightSeed(t *testing.T) *insightSeed {
	s := newTestStore(t)
	return &insightSeed{t: t, s: s, db: s.db}
}

func (k *insightSeed) exec(query string, args ...any) {
	k.t.Helper()
	if _, err := k.db.ExecContext(context.Background(), query, args...); err != nil {
		k.t.Fatalf("seed: %v\n%s", err, query)
	}
}

type seedTask struct {
	id, project, profile, kind, status, schedule, title string
	created, updated                                    time.Time
}

func (k *insightSeed) task(st seedTask) {
	k.t.Helper()
	if st.kind == "" {
		st.kind = "claude"
	}
	if st.project == "" {
		st.project = "prj_a"
	}
	if st.title == "" {
		st.title = "Task " + st.id
	}
	if st.updated.IsZero() {
		st.updated = st.created
	}
	k.exec(`INSERT INTO task (id, title, prompt, repo_path, agent_kind, status, created_at, updated_at,
		project_id, profile_id, schedule_id) VALUES (?, ?, 'brief', '/repo', ?, ?, ?, ?, ?, ?, ?)`,
		st.id, st.title, st.kind, st.status, toMillis(st.created), toMillis(st.updated),
		st.project, nullString(st.profile), nullString(st.schedule))
}

type seedRun struct {
	id, task, kind, model string
	attempt               int
	started               time.Time
	resumed               bool
	cost                  float64
	input, output         int64
}

func (k *insightSeed) run(r seedRun) {
	k.t.Helper()
	if r.kind == "" {
		r.kind = "claude"
	}
	if r.attempt == 0 {
		r.attempt = 1
	}
	resumed := 0
	if r.resumed {
		resumed = 1
	}
	k.exec(`INSERT INTO run (id, task_id, attempt, herdr_session, agent_kind, status, started_at,
		last_activity_at, cost_usd, tokens_input, tokens_output, model, resumed)
		VALUES (?, ?, ?, 'platform', ?, 'ended', ?, ?, ?, ?, ?, ?, ?)`,
		r.id, r.task, r.attempt, r.kind, toMillis(r.started), toMillis(r.started),
		r.cost, r.input, r.output, nullString(r.model), resumed)
}

func (k *insightSeed) event(taskID, runID, typ, payload string, at time.Time) {
	k.t.Helper()
	k.exec(`INSERT INTO event (task_id, run_id, type, payload, created_at) VALUES (?, ?, ?, ?, ?)`,
		nullString(taskID), nullString(runID), typ, payload, toMillis(at))
}

func (k *insightSeed) userMessage(runID string, at time.Time) {
	k.t.Helper()
	k.n++
	k.exec(`INSERT INTO message (id, run_id, seq, role, kind, content, created_at)
		VALUES (?, ?, ?, 'user', 'text', 'follow-up', ?)`,
		fmt.Sprintf("msg_%d", k.n), runID, k.n, toMillis(at))
}

func (k *insightSeed) profile(id, name string) {
	k.t.Helper()
	k.exec(`INSERT INTO agent_profile (id, name, project_id, created_at, updated_at) VALUES (?, ?, 'prj_a', 0, 0)`, id, name)
}

func (k *insightSeed) project(id, name, path string, archived bool) {
	k.t.Helper()
	off := 0
	if archived {
		off = 1
	}
	k.exec(`INSERT INTO project (id, name, path, description, archived, cleanup_claude_scratchpads,
		created_at, updated_at) VALUES (?, ?, ?, '', ?, 0, 0, 0)`, id, name, path, off)
}

func (k *insightSeed) schedule(id, project, name string, enabled bool) {
	k.t.Helper()
	on := 0
	if enabled {
		on = 1
	}
	k.exec(`INSERT INTO schedule (id, name, prompt, interval_minutes, enabled, project_id, created_at, updated_at)
		VALUES (?, ?, 'brief', 1440, ?, ?, 0, 0)`, id, name, on, project)
}

func (k *insightSeed) insights(now time.Time, weeks int) *model.ProjectInsights {
	k.t.Helper()
	got, err := k.s.ProjectInsights(context.Background(), "prj_a", weeks, now, amsterdam(k.t))
	if err != nil {
		k.t.Fatalf("ProjectInsights: %v", err)
	}
	return got
}

const hour = int64(3600)

func TestInsightWeeksCrossDSTAndYear(t *testing.T) {
	loc := amsterdam(t)

	// 25 October 2026 ends summer time, so W43 runs 169 hours.
	ranges := insightWeeks(time.Date(2026, time.October, 28, 12, 0, 0, 0, loc), loc, 2)
	if got := ranges[0].week; got.Label != "2026-W43" || got.Date != "2026-10-19" {
		t.Fatalf("week 0 = %+v, want 2026-W43 starting 2026-10-19", got)
	}
	if got := ranges[0].week.Start; !got.Equal(time.Date(2026, time.October, 18, 22, 0, 0, 0, time.UTC)) {
		t.Errorf("W43 start = %s, want Monday 00:00 CEST", got)
	}
	if got := time.Duration(ranges[0].hi-ranges[0].lo) * time.Millisecond; got != 169*time.Hour {
		t.Errorf("W43 length = %s, want 169h", got)
	}
	if ranges[0].hi != ranges[1].lo {
		t.Errorf("weeks are not contiguous: %d != %d", ranges[0].hi, ranges[1].lo)
	}
	if got := ranges[1].week.Start; !got.Equal(time.Date(2026, time.October, 25, 23, 0, 0, 0, time.UTC)) {
		t.Errorf("W44 start = %s, want Monday 00:00 CET", got)
	}

	// 1 January 2027 is a Friday in ISO week 2026-W53.
	ranges = insightWeeks(time.Date(2027, time.January, 1, 9, 0, 0, 0, loc), loc, 1)
	if got := ranges[0].week; got.Label != "2026-W53" || got.Date != "2026-12-28" {
		t.Errorf("new year week = %+v, want 2026-W53 starting 2026-12-28", got)
	}
}

func TestProjectInsightsEmptyProject(t *testing.T) {
	k := newInsightSeed(t)
	now, _ := insightClock(t)
	got := k.insights(now, 0) // clamped to one week

	if len(got.Weeks) != 1 || got.Weeks[0].Label != "2026-W48" {
		t.Fatalf("weeks = %+v, want the current week only", got.Weeks)
	}
	if got.Timezone != "CET" {
		t.Errorf("timezone = %q, want CET", got.Timezone)
	}
	if len(got.Cost.Weeks) != 1 || len(got.Waits.Weeks) != 1 || len(got.Outcomes.Weeks) != 1 {
		t.Errorf("per-week slices are not aligned with weeks: %d %d %d",
			len(got.Cost.Weeks), len(got.Waits.Weeks), len(got.Outcomes.Weeks))
	}
	if got.Agents == nil || got.Schedules == nil || got.Cost.Agents == nil ||
		got.Cost.Models == nil || got.Outcomes.Agents == nil {
		t.Errorf("empty lists must be non-nil so they encode as []: %+v", got)
	}
	if got.Cost.Total != (model.InsightSpend{}) || got.Outcomes.Total != (model.InsightOutcome{}) {
		t.Errorf("empty project has activity: %+v %+v", got.Cost.Total, got.Outcomes.Total)
	}

	if got := k.insights(now, 99); len(got.Weeks) != model.InsightsMaxWeeks {
		t.Errorf("weeks = %d, want the cap %d", len(got.Weeks), model.InsightsMaxWeeks)
	}
}

func TestCrossProjectInsightsSpendPerProject(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	nov := func(day, h int) time.Time { return at(time.November, day, h, 0) }

	k.project("prj_a", "Atlas", "/repos/atlas", false)
	k.project("prj_b", "Pulse", "/repos/pulse", false)
	k.project("prj_c", "Orbit", "/repos/orbit", true)

	// Atlas: a resumed run counts only its increase, in the week it started.
	k.task(seedTask{id: "a1", status: "review", created: nov(10, 9), updated: nov(24, 10)})
	k.run(seedRun{id: "ar1", task: "a1", attempt: 1, started: nov(10, 10), input: 100, output: 50})
	k.run(seedRun{id: "ar2", task: "a1", attempt: 2, started: nov(24, 10), resumed: true, input: 300, output: 80})
	k.task(seedTask{id: "a2", project: "prj_a", kind: "opencode", status: "done", created: nov(24, 8), updated: nov(24, 12)})
	k.run(seedRun{id: "ar3", task: "a2", kind: "opencode", started: nov(24, 8), cost: 0.40, input: 1000, output: 200})
	// Pulse: the window's biggest cost, in W47.
	k.task(seedTask{id: "b1", project: "prj_b", status: "done", created: nov(17, 9)})
	k.run(seedRun{id: "br1", task: "b1", started: nov(17, 9), cost: 9, input: 2000, output: 500})
	// An archived project still counts.
	k.task(seedTask{id: "c1", project: "prj_c", status: "done", created: nov(24, 9)})
	k.run(seedRun{id: "cr1", task: "c1", started: nov(24, 9), cost: 1, input: 10, output: 10})
	// Unfiled work, with no project or an empty one, is a row of its own. A
	// resumed run counts only its increase there too.
	k.task(seedTask{id: "u1", status: "done", created: nov(17, 9), updated: nov(24, 9)})
	k.run(seedRun{id: "ur1", task: "u1", started: nov(17, 9), cost: 5, input: 20, output: 4})
	k.run(seedRun{id: "ur2", task: "u1", attempt: 2, started: nov(24, 9), resumed: true, cost: 5.5, input: 50, output: 10})
	k.task(seedTask{id: "u2", status: "done", created: nov(24, 9)})
	k.run(seedRun{id: "ur3", task: "u2", started: nov(24, 9), input: 5, output: 1})
	k.exec(`UPDATE task SET project_id = NULL WHERE id = 'u1'`)
	k.exec(`UPDATE task SET project_id = '' WHERE id = 'u2'`)
	// Out-of-window work never counts, filed or not.
	k.task(seedTask{id: "u_old", status: "done", created: at(time.November, 2, 9, 0)})
	k.run(seedRun{id: "uor1", task: "u_old", started: at(time.November, 2, 9, 0), cost: 3})
	k.exec(`UPDATE task SET project_id = NULL WHERE id = 'u_old'`)
	k.task(seedTask{id: "old", status: "done", created: at(time.November, 2, 9, 0)})
	k.run(seedRun{id: "or1", task: "old", started: at(time.November, 2, 9, 0), cost: 7})

	got, err := k.s.CrossProjectInsights(context.Background(), 3, now, amsterdam(t))
	if err != nil {
		t.Fatalf("CrossProjectInsights: %v", err)
	}
	if len(got.Weeks) != 3 || len(got.Weekly) != 3 {
		t.Fatalf("weeks = %d, weekly = %d, want 3 each", len(got.Weeks), len(got.Weekly))
	}
	if got.Timezone != "CET" {
		t.Errorf("timezone = %q, want CET", got.Timezone)
	}
	if got.Total.Runs != 8 || got.Total.CostReportedRuns != 5 || !closeTo(got.Total.CostUSD, 15.90) {
		t.Errorf("total = %+v, want 8 runs (5 priced) costing 15.90", got.Total)
	}
	wantWeekly := []struct {
		runs, costRuns int
		cost           float64
		input, output  int64
	}{
		{1, 0, 0, 100, 50},
		{2, 2, 14, 2020, 504},
		{5, 3, 1.90, 1245, 247},
	}
	for i, want := range wantWeekly {
		row := got.Weekly[i]
		if row.Runs != want.runs || row.CostReportedRuns != want.costRuns ||
			!closeTo(row.CostUSD, want.cost) || row.Tokens.Input != want.input ||
			row.Tokens.Output != want.output {
			t.Errorf("week %d = %+v, want runs %d (priced %d) cost %v in %d out %d",
				i, row, want.runs, want.costRuns, want.cost, want.input, want.output)
		}
	}

	if len(got.Projects) != 3 {
		t.Fatalf("projects = %+v, want three", got.Projects)
	}
	// Biggest spend first; an archived project is still listed.
	if got.Projects[0].ProjectID != "prj_b" || got.Projects[1].ProjectID != "prj_c" ||
		got.Projects[2].ProjectID != "prj_a" {
		t.Errorf("project order = %s, %s, %s", got.Projects[0].ProjectID,
			got.Projects[1].ProjectID, got.Projects[2].ProjectID)
	}
	pulse := got.Projects[0]
	if pulse.Name != "Pulse" || pulse.Path != "/repos/pulse" || pulse.Archived {
		t.Errorf("pulse = %+v", pulse)
	}
	if !got.Projects[1].Archived || got.Projects[1].Name != "Orbit" {
		t.Errorf("orbit = %+v, want archived and named", got.Projects[1])
	}
	atlas := got.Projects[2]
	if atlas.Name != "Atlas" || atlas.Total.Runs != 3 || !closeTo(atlas.Total.CostUSD, 0.40) {
		t.Errorf("atlas = %+v", atlas)
	}
	wantAtlasWeeks := []struct {
		runs, costRuns int
		cost           float64
		input, output  int64
	}{
		{1, 0, 0, 100, 50},
		{0, 0, 0, 0, 0},
		{2, 1, 0.40, 1200, 230},
	}
	for i, want := range wantAtlasWeeks {
		row := atlas.Weeks[i]
		if row.Runs != want.runs || row.CostReportedRuns != want.costRuns ||
			!closeTo(row.CostUSD, want.cost) || row.Tokens.Input != want.input ||
			row.Tokens.Output != want.output {
			t.Errorf("atlas week %d = %+v, want runs %d (priced %d) cost %v in %d out %d",
				i, row, want.runs, want.costRuns, want.cost, want.input, want.output)
		}
	}

	unfiled := got.Unfiled
	if unfiled == nil || len(unfiled.Weeks) != 3 {
		t.Fatalf("unfiled = %+v, want three weeks", unfiled)
	}
	if unfiled.Total.Runs != 3 || unfiled.Total.CostReportedRuns != 2 || !closeTo(unfiled.Total.CostUSD, 5.50) ||
		unfiled.Total.Tokens.Input != 55 || unfiled.Total.Tokens.Output != 11 {
		t.Errorf("unfiled total = %+v, want 3 runs (2 priced) costing 5.50, in 55 out 11", unfiled.Total)
	}
	for i, want := range []struct {
		runs int
		cost float64
	}{{0, 0}, {1, 5}, {2, 0.50}} {
		if row := unfiled.Weeks[i]; row.Runs != want.runs || !closeTo(row.CostUSD, want.cost) {
			t.Errorf("unfiled week %d = %+v, want runs %d cost %v", i, row, want.runs, want.cost)
		}
	}
}

// TestCrossProjectInsightsUsesIndexes keeps both halves of the cross-project
// read on an index that is cut by the window: filed tasks on the partial index
// of migration 0046, unfiled ones on idx_task_project.
func TestCrossProjectInsightsUsesIndexes(t *testing.T) {
	s := newTestStore(t)
	now, _ := insightClock(t)
	ranges := insightWeeks(now, amsterdam(t), 8)
	for _, c := range []struct{ name, tasks, index string }{
		{"filed", filedTaskSQL, "USING INDEX idx_task_filed_updated (updated_at>?)"},
		{"unfiled", unfiledTaskSQL, "USING INDEX idx_task_project (project_id=? AND updated_at>?)"},
	} {
		query, args := crossProjectSpendQuery(ranges, c.tasks)
		rows, err := s.db.Query(`EXPLAIN QUERY PLAN `+query, args...)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		text := strings.Join(plan, "\n")
		if !strings.Contains(text, c.index) || strings.Contains(text, "SCAN t") || strings.Contains(text, "SCAN r ") {
			t.Errorf("%s tasks are not read through %q:\n%s", c.name, c.index, text)
		}
	}
}

func TestCrossProjectInsightsEmpty(t *testing.T) {
	k := newInsightSeed(t)
	now, _ := insightClock(t)

	got, err := k.s.CrossProjectInsights(context.Background(), 0, now, amsterdam(t))
	if err != nil {
		t.Fatalf("CrossProjectInsights: %v", err)
	}
	if len(got.Weeks) != 1 || len(got.Weekly) != 1 {
		t.Errorf("weeks = %d, weekly = %d, want the current week only", len(got.Weeks), len(got.Weekly))
	}
	if got.Projects == nil {
		t.Error("projects must be non-nil so it encodes as []")
	}
	if got.Unfiled != nil {
		t.Errorf("unfiled = %+v, want nil without unfiled runs", got.Unfiled)
	}
	if got.Total != (model.InsightSpend{}) || got.Weekly[0] != (model.InsightSpend{}) {
		t.Errorf("empty window has spend: %+v %+v", got.Total, got.Weekly[0])
	}
}

func TestProjectInsightsCostPerAgentPerWeek(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	nov := func(day, h int) time.Time { return at(time.November, day, h, 0) }

	k.profile("prf_rev", "Reviewer")
	// A named claude agent: three attempts, two of them resumed. Usage is
	// cumulative per session, so a resumed run counts only its increase.
	k.task(seedTask{id: "t1", profile: "prf_rev", status: "review", created: nov(10, 9), updated: nov(24, 10)})
	k.run(seedRun{id: "r1", task: "t1", attempt: 1, started: nov(10, 10), input: 100, output: 50, model: "claude-opus-5-5"})
	k.run(seedRun{id: "r2", task: "t1", attempt: 2, started: nov(17, 10), resumed: true, input: 300, output: 80, model: "claude-opus-5-5"})
	// A resumed report lower than the one before it never counts negative.
	k.run(seedRun{id: "r3", task: "t1", attempt: 3, started: nov(24, 10), resumed: true, input: 300, output: 70, model: "claude-opus-5-5"})
	// Unnamed OpenCode work that reports cost; a fresh retry counts whole.
	k.task(seedTask{id: "t2", kind: "opencode", status: "done", created: nov(24, 8), updated: nov(24, 12)})
	k.run(seedRun{id: "r4", task: "t2", kind: "opencode", started: nov(24, 8), cost: 0.40, input: 1000, output: 200, model: "opencode/x"})
	k.run(seedRun{id: "r5", task: "t2", kind: "opencode", attempt: 2, started: nov(24, 11), cost: 0.10, input: 50, output: 10, model: "opencode/x"})
	// Outside the window, and another project: neither counts.
	k.task(seedTask{id: "t3", kind: "opencode", status: "done", created: at(time.November, 2, 9, 0)})
	k.run(seedRun{id: "r6", task: "t3", kind: "opencode", started: at(time.November, 2, 9, 0), cost: 5})
	k.task(seedTask{id: "t4", project: "prj_b", kind: "opencode", status: "done", created: nov(24, 9)})
	k.run(seedRun{id: "r7", task: "t4", kind: "opencode", started: nov(24, 9), cost: 9})

	got := k.insights(now, 3)
	cost := got.Cost

	if cost.Total.Runs != 5 || cost.Total.CostReportedRuns != 2 {
		t.Errorf("total runs = %d (cost reported %d), want 5 (2)", cost.Total.Runs, cost.Total.CostReportedRuns)
	}
	if !closeTo(cost.Total.CostUSD, 0.50) {
		t.Errorf("total cost = %v, want 0.50", cost.Total.CostUSD)
	}
	if len(cost.Agents) != 2 {
		t.Fatalf("cost agents = %+v, want two", cost.Agents)
	}
	open, rev := cost.Agents[0], cost.Agents[1]
	if open.Agent != "kind:opencode" || rev.Agent != "prf_rev" {
		t.Fatalf("agent order = %s, %s; want the costlier opencode first", open.Agent, rev.Agent)
	}
	if !closeTo(open.Weeks[2].CostUSD, 0.50) || open.Weeks[2].Runs != 2 || open.Weeks[0].Runs != 0 {
		t.Errorf("opencode weeks = %+v", open.Weeks)
	}
	if open.Total.Tokens.Input != 1050 || open.Total.Tokens.Output != 210 {
		t.Errorf("opencode tokens = %+v, want 1050 in / 210 out", open.Total.Tokens)
	}
	wantRev := []model.InsightTokens{{Input: 100, Output: 50}, {Input: 200, Output: 30}, {}}
	for i, want := range wantRev {
		if got := rev.Weeks[i]; got.Runs != 1 || got.Tokens != want {
			t.Errorf("reviewer week %d = %+v, want one run with %+v", i, got, want)
		}
	}
	if rev.Total.Tokens.Input != 300 || rev.Total.Tokens.Output != 80 || rev.Total.CostReportedRuns != 0 {
		t.Errorf("reviewer total = %+v, want the session's 300 in / 80 out and no cost", rev.Total)
	}
	if len(cost.Models) != 2 || cost.Models[0].Model != "opencode/x" || cost.Models[1].Kind != "claude" ||
		cost.Models[1].Total.Runs != 3 {
		t.Errorf("models = %+v", cost.Models)
	}

	names := map[string]model.InsightAgent{}
	for _, a := range got.Agents {
		names[a.Key] = a
	}
	if names["prf_rev"].Name != "Reviewer" || names["kind:opencode"].Kind != "opencode" {
		t.Errorf("agents = %+v", got.Agents)
	}
	if got.Agents[0].Key != "prf_rev" {
		t.Errorf("named agents come first: %+v", got.Agents)
	}
}

func TestProjectInsightsOutcomesAndRetries(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	nov := func(day, h int) time.Time { return at(time.November, day, h, 0) }

	k.profile("prf_rev", "Reviewer")
	k.task(seedTask{id: "t1", profile: "prf_rev", status: "done", created: nov(10, 9)})
	k.run(seedRun{id: "r1", task: "t1", started: nov(10, 9)})
	k.task(seedTask{id: "t2", profile: "prf_rev", status: "failed", created: nov(17, 9)})
	k.run(seedRun{id: "r2", task: "t2", started: nov(17, 9)})
	k.run(seedRun{id: "r3", task: "t2", attempt: 2, started: nov(17, 11)})
	k.task(seedTask{id: "t3", kind: "codex", status: "stopped", created: nov(24, 9)})
	k.run(seedRun{id: "r4", task: "t3", kind: "codex", started: nov(24, 9)})
	k.task(seedTask{id: "t4", kind: "codex", status: "review", created: nov(24, 9)})
	for i := 1; i <= 3; i++ {
		k.run(seedRun{id: fmt.Sprintf("r4_%d", i), task: "t4", kind: "codex", attempt: i, started: nov(24, 9+i)})
	}
	k.task(seedTask{id: "t5", kind: "codex", status: "queued", created: nov(24, 9)})
	// Created before the window: its later update does not pull it in.
	k.task(seedTask{id: "t6", status: "done", created: at(time.November, 1, 9, 0), updated: nov(20, 9)})
	k.run(seedRun{id: "r6", task: "t6", started: nov(20, 9)})

	got := k.insights(now, 3).Outcomes

	want := model.InsightOutcome{Tasks: 5, Done: 1, Failed: 1, Stopped: 1, Open: 2, Started: 4, Runs: 7, Retried: 2}
	if got.Total != want {
		t.Errorf("total = %+v, want %+v", got.Total, want)
	}
	wantWeeks := []model.InsightOutcome{
		{Tasks: 1, Done: 1, Started: 1, Runs: 1},
		{Tasks: 1, Failed: 1, Started: 1, Runs: 2, Retried: 1},
		{Tasks: 3, Stopped: 1, Open: 2, Started: 2, Runs: 4, Retried: 1},
	}
	for i, w := range wantWeeks {
		if got.Weeks[i] != w {
			t.Errorf("week %d = %+v, want %+v", i, got.Weeks[i], w)
		}
	}
	if len(got.Agents) != 2 || got.Agents[0].Agent != "kind:codex" || got.Agents[0].Tasks != 3 ||
		got.Agents[1].Agent != "prf_rev" || got.Agents[1].Failed != 1 || got.Agents[1].Retried != 1 {
		t.Errorf("agents = %+v", got.Agents)
	}
}

func TestProjectInsightsWaitsAcrossWeekBoundaries(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	nov := func(day, h, m int) time.Time { return at(time.November, day, h, m) }

	// w1: a review that spans the weekend into W47, ended by a follow-up;
	// then a dialog answered after 30 minutes and a review closed by done.
	k.task(seedTask{id: "w1", status: "done", created: nov(13, 9, 0), updated: nov(16, 14, 0)})
	k.run(seedRun{id: "rw1", task: "w1", started: nov(13, 9, 0)})
	k.event("w1", "rw1", "run.starting", `{"attempt":1}`, nov(13, 9, 0))
	k.event("w1", "rw1", "turn.settled", `{"agent_status":"idle"}`, nov(13, 20, 0))
	k.userMessage("rw1", nov(16, 8, 0))
	k.event("w1", "rw1", "agent.status", `{"from":"running","to":"needs_input"}`, nov(16, 10, 0))
	k.event("w1", "rw1", "dialog.answer", `{"answer":"Yes"}`, nov(16, 10, 30))
	k.event("w1", "rw1", "turn.settled", `{"agent_status":"idle"}`, nov(16, 12, 0))
	k.event("w1", "rw1", "task.done", `{}`, nov(16, 14, 0))

	// w2: settled yesterday and still in review: an open wait.
	k.task(seedTask{id: "w2", status: "review", created: nov(24, 9, 0), updated: nov(24, 12, 0)})
	k.event("w2", "", "turn.settled", `{"agent_status":"idle"}`, nov(24, 12, 0))

	// w3: the settle was really background work; agent.status's recorded
	// "from" corrects it, so only the last hour is review.
	k.task(seedTask{id: "w3", status: "done", created: nov(24, 7, 0), updated: nov(24, 10, 0)})
	k.event("w3", "", "turn.settled", `{"agent_status":"idle"}`, nov(24, 8, 0))
	k.event("w3", "", "agent.status", `{"from":"waiting","to":"review","reason":"background"}`, nov(24, 9, 0))
	k.event("w3", "", "task.done", `{}`, nov(24, 10, 0))

	// w5: a review that began before the window and ended inside it.
	k.task(seedTask{id: "w5", status: "stopped", created: nov(8, 9, 0), updated: nov(9, 13, 0)})
	k.run(seedRun{id: "rw5", task: "w5", started: nov(8, 9, 0)})
	k.event("w5", "rw5", "turn.settled", `{"agent_status":"idle"}`, nov(8, 12, 0))
	k.userMessage("rw5", nov(9, 12, 0))
	k.event("w5", "rw5", "task.stopped", `{}`, nov(9, 13, 0))

	// w6: held on a prompt since its last status change, which the
	// timeline missed: dated by updated_at.
	k.task(seedTask{id: "w6", status: "needs_input", created: nov(25, 9, 0), updated: nov(25, 11, 0)})
	k.run(seedRun{id: "rw6", task: "w6", started: nov(25, 9, 0)})
	k.userMessage("rw6", nov(25, 10, 0))

	// Finished before the window, and another project: neither counts.
	k.task(seedTask{id: "w4", status: "done", created: at(time.October, 30, 9, 0), updated: at(time.November, 1, 9, 0)})
	k.event("w4", "", "turn.settled", `{"agent_status":"idle"}`, at(time.October, 30, 12, 0))
	k.task(seedTask{id: "w7", project: "prj_b", status: "review", created: nov(24, 9, 0)})
	k.event("w7", "", "turn.settled", `{"agent_status":"idle"}`, nov(24, 9, 0))

	got := k.insights(now, 3).Waits

	wantWeeks := []model.InsightWaitWeek{
		{Review: model.InsightWaitStats{TotalSeconds: 64 * hour, Count: 1, MedianSeconds: 24 * hour, P90Seconds: 24 * hour}},
		{
			NeedsInput: model.InsightWaitStats{TotalSeconds: 1800, Count: 1, MedianSeconds: 1800, P90Seconds: 1800},
			Review:     model.InsightWaitStats{TotalSeconds: 10 * hour, Count: 2, MedianSeconds: 2 * hour, P90Seconds: 60 * hour},
		},
		{
			NeedsInput: model.InsightWaitStats{TotalSeconds: 1 * hour},
			Review:     model.InsightWaitStats{TotalSeconds: 25 * hour, Count: 1, MedianSeconds: hour, P90Seconds: hour},
		},
	}
	for i, w := range wantWeeks {
		if got.Weeks[i] != w {
			t.Errorf("week %d = %+v, want %+v", i, got.Weeks[i], w)
		}
	}
	wantReview := model.InsightWaitStats{TotalSeconds: 99 * hour, Count: 4, MedianSeconds: 2 * hour, P90Seconds: 60 * hour, Open: 1}
	if got.Review != wantReview {
		t.Errorf("review = %+v, want %+v", got.Review, wantReview)
	}
	wantInput := model.InsightWaitStats{TotalSeconds: 1800 + hour, Count: 1, MedianSeconds: 1800, P90Seconds: 1800, Open: 1}
	if got.NeedsInput != wantInput {
		t.Errorf("needs_input = %+v, want %+v", got.NeedsInput, wantInput)
	}
}

func TestProjectInsightsWaitsPreferTaskStatusEvents(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	nov := func(day, h, m int) time.Time { return at(time.November, day, h, m) }

	// This task spans the upgrade: its first wait is inferred from history
	// before the first measured status, then task.status is authoritative.
	k.task(seedTask{id: "measured_review", status: "done", created: nov(23, 8, 0), updated: nov(23, 16, 0)})
	k.run(seedRun{id: "r_measured_review", task: "measured_review", started: nov(23, 8, 0)})
	k.event("measured_review", "r_measured_review", "turn.settled", `{"agent_status":"idle"}`, nov(23, 9, 0))
	k.event("measured_review", "r_measured_review", "task.status", `{"from":"review","to":"running","run":"r_measured_review"}`, nov(23, 10, 0))
	k.event("measured_review", "r_measured_review", "task.status", `{"from":"running","to":"review","run":"r_measured_review"}`, nov(23, 12, 0))
	// Neither a conflicting adjacent event nor the user message may move the
	// measured state; the real review -> running transition is at 15:00.
	k.event("measured_review", "r_measured_review", "turn.settled", `{"agent_status":"blocked"}`, nov(23, 13, 0))
	k.userMessage("r_measured_review", nov(23, 14, 0))
	k.event("measured_review", "r_measured_review", "task.status", `{"from":"review","to":"running","run":"r_measured_review"}`, nov(23, 15, 0))
	k.event("measured_review", "r_measured_review", "task.status", `{"from":"running","to":"done","run":"r_measured_review"}`, nov(23, 16, 0))

	// The same preference applies to needs_input: dialog.answer and the message
	// do not end the wait before the measured transition does.
	k.task(seedTask{id: "measured_input", status: "done", created: nov(23, 8, 0), updated: nov(23, 13, 0)})
	k.run(seedRun{id: "r_measured_input", task: "measured_input", started: nov(23, 8, 0)})
	k.event("measured_input", "r_measured_input", "task.status", `{"from":"running","to":"needs_input","run":"r_measured_input"}`, nov(23, 10, 0))
	k.event("measured_input", "r_measured_input", "dialog.answer", `{"answer":"Yes"}`, nov(23, 11, 0))
	k.userMessage("r_measured_input", nov(23, 11, 30))
	k.event("measured_input", "r_measured_input", "task.status", `{"from":"needs_input","to":"running","run":"r_measured_input"}`, nov(23, 12, 0))
	k.event("measured_input", "r_measured_input", "task.status", `{"from":"running","to":"done","run":"r_measured_input"}`, nov(23, 13, 0))

	// A task with no measured events keeps the legacy inference.
	k.task(seedTask{id: "legacy", status: "done", created: nov(23, 8, 0), updated: nov(23, 12, 0)})
	k.run(seedRun{id: "r_legacy", task: "legacy", started: nov(23, 8, 0)})
	k.event("legacy", "r_legacy", "turn.settled", `{"agent_status":"idle"}`, nov(23, 9, 0))
	k.userMessage("r_legacy", nov(23, 11, 0))
	k.event("legacy", "r_legacy", "task.done", `{}`, nov(23, 12, 0))

	got := k.insights(now, 1).Waits
	wantReview := model.InsightWaitStats{TotalSeconds: 6 * hour, Count: 3, MedianSeconds: 2 * hour, P90Seconds: 3 * hour}
	if got.Review != wantReview {
		t.Errorf("review = %+v, want %+v", got.Review, wantReview)
	}
	wantInput := model.InsightWaitStats{TotalSeconds: 2 * hour, Count: 1, MedianSeconds: 2 * hour, P90Seconds: 2 * hour}
	if got.NeedsInput != wantInput {
		t.Errorf("needs_input = %+v, want %+v", got.NeedsInput, wantInput)
	}
	if got.Weeks[0].Review != wantReview || got.Weeks[0].NeedsInput != wantInput {
		t.Errorf("week = %+v, want review %+v and needs_input %+v", got.Weeks[0], wantReview, wantInput)
	}
}

func TestTaskWaitsResumedRunSettlesIntoReview(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	nov := func(day, h int) time.Time { return at(time.November, day, h, 0) }

	// A resumed attempt settles into review with no event of its own; its
	// agent.started is the only mark, and the follow-up ends the wait.
	k.task(seedTask{id: "t1", status: "running", created: nov(24, 8), updated: nov(24, 12)})
	k.run(seedRun{id: "r1", task: "t1", started: nov(24, 8)})
	k.run(seedRun{id: "r2", task: "t1", attempt: 2, resumed: true, started: nov(24, 10)})
	k.event("t1", "r2", "run.starting", `{"attempt":2,"resumed":true}`, nov(24, 10))
	k.event("t1", "r2", "agent.started", `{"status":"idle"}`, nov(24, 10))
	k.userMessage("r2", nov(24, 12))

	got := k.insights(now, 1).Waits.Review
	if got.TotalSeconds != 2*hour || got.Count != 1 || got.Open != 0 {
		t.Errorf("review = %+v, want one finished two-hour wait", got)
	}
}

func TestProjectInsightsScheduleOutcomes(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	nov := func(day, h int) time.Time { return at(time.November, day, h, 0) }

	k.schedule("sch_nightly", "prj_a", "Nightly", true)
	k.schedule("sch_paused", "prj_a", "Paused", false)
	k.schedule("sch_other", "prj_b", "Elsewhere", true)

	k.task(seedTask{id: "n0", schedule: "sch_nightly", status: "done", created: at(time.November, 1, 2, 0)})
	k.task(seedTask{id: "n1", schedule: "sch_nightly", status: "done", created: nov(10, 2)})
	k.run(seedRun{id: "rn1", task: "n1", started: nov(10, 2)})
	k.task(seedTask{id: "n2", schedule: "sch_nightly", status: "failed", created: nov(17, 2)})
	k.run(seedRun{id: "rn2", task: "n2", started: nov(17, 2)})
	k.run(seedRun{id: "rn2b", task: "n2", attempt: 2, started: nov(17, 5)})
	k.task(seedTask{id: "n3", schedule: "sch_nightly", status: "review", created: nov(24, 2)})
	k.run(seedRun{id: "rn3", task: "n3", started: nov(24, 2)})
	k.event("", "", "schedule.skipped", `{"schedule":"sch_nightly","task":"n0","reason":"previous task is active"}`, at(time.November, 2, 2, 0))
	k.event("", "", "schedule.failed", `{"schedule":"sch_nightly","error":"queue full"}`, nov(20, 2))
	k.event("", "", "schedule.skipped", `{"schedule":"sch_nightly","task":"n3","reason":"previous task is active"}`, nov(24, 18))
	k.event("", "", "schedule.skipped", `{"schedule":"sch_other","task":"x"}`, nov(24, 18))

	// A deleted schedule is listed while its tasks fall in the window.
	k.task(seedTask{id: "g1", schedule: "sch_gone", title: "Old digest", status: "stopped", created: nov(18, 2)})

	got := k.insights(now, 3).Schedules
	if len(got) != 3 {
		t.Fatalf("schedules = %+v, want nightly, paused and the deleted one", got)
	}
	nightly, paused, gone := got[0], got[1], got[2]

	if nightly.ID != "sch_nightly" || !nightly.Enabled {
		t.Fatalf("first schedule = %+v", nightly)
	}
	wantNightly := model.InsightOutcome{Tasks: 3, Done: 1, Failed: 1, Open: 1, Started: 3, Runs: 4, Retried: 1}
	if nightly.InsightOutcome != wantNightly || nightly.Skipped != 1 || nightly.CreateFailed != 1 {
		t.Errorf("nightly = %+v (skipped %d, create failed %d), want %+v, 1, 1",
			nightly.InsightOutcome, nightly.Skipped, nightly.CreateFailed, wantNightly)
	}
	if nightly.Last == nil || nightly.Last.Outcome != model.InsightScheduleSkipped || !nightly.Last.At.Equal(nov(24, 18)) {
		t.Errorf("nightly last = %+v, want the skip at 24 Nov 18:00", nightly.Last)
	}

	if paused.ID != "sch_paused" || paused.Enabled || paused.Tasks != 0 || paused.Last != nil {
		t.Errorf("paused = %+v, want an idle disabled schedule", paused)
	}

	if !gone.Deleted || gone.Name != "Old digest" || gone.Stopped != 1 ||
		gone.Last == nil || gone.Last.Outcome != "stopped" || gone.Last.TaskID != "g1" {
		t.Errorf("deleted schedule = %+v (last %+v)", gone, gone.Last)
	}
}

func closeTo(a, b float64) bool {
	d := a - b
	return d < 1e-9 && d > -1e-9
}
