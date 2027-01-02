package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// insightRange is one local calendar week in Unix milliseconds, [lo, hi).
type insightRange struct {
	lo, hi int64
	week   model.InsightWeek
}

// insightWeeks cuts n ISO weeks (at most InsightsMaxWeeks) in loc ending with
// the week that holds now.
// Weeks start on Monday 00:00 local time; time.Date normalises the day
// arithmetic, so a week that crosses a DST change is 167 or 169 hours long.
func insightWeeks(now time.Time, loc *time.Location, n int) []insightRange {
	n = min(n, model.InsightsMaxWeeks)
	local := now.In(loc)
	monday := (int(local.Weekday()) + 6) % 7
	current := time.Date(local.Year(), local.Month(), local.Day()-monday, 0, 0, 0, 0, loc)
	out := make([]insightRange, 0, model.InsightsMaxWeeks)
	for i := range n {
		start := current.AddDate(0, 0, -7*(n-1-i))
		end := start.AddDate(0, 0, 7)
		year, week := start.ISOWeek()
		out = append(out, insightRange{
			lo: start.UnixMilli(),
			hi: end.UnixMilli(),
			week: model.InsightWeek{
				Label: isoWeekLabel(year, week),
				Start: start.UTC(),
				Date:  start.Format(time.DateOnly),
			},
		})
	}
	return out
}

func isoWeekLabel(year, week int) string {
	return fmt.Sprintf("%04d-W%02d", year, week)
}

// weekIndex returns the range holding ms, or -1.
func weekIndex(ranges []insightRange, ms int64) int {
	for i, r := range ranges {
		if ms >= r.lo && ms < r.hi {
			return i
		}
	}
	return -1
}

// weeksCTE renders the window as a VALUES table so the aggregates can GROUP BY
// week in SQL. The boundaries come from Go because SQLite's localtime modifier
// has no ISO week and the server zone may observe DST.
func weeksCTE(ranges []insightRange) (string, []any) {
	var b strings.Builder
	b.WriteString(`weeks(idx, lo, hi) AS (VALUES `)
	args := make([]any, 0, len(ranges)*3)
	for i, r := range ranges {
		if i > 0 {
			b.WriteString(`, `)
		}
		b.WriteString(`(?, ?, ?)`)
		args = append(args, i, r.lo, r.hi)
	}
	b.WriteString(`)`)
	return b.String(), args
}

// insightAgentKey is the per-agent grouping key: the named agent, or the
// agent kind for tasks started without one.
func insightAgentKey(profileID, kind string) string {
	if profileID != "" {
		return profileID
	}
	return "kind:" + kind
}

// ProjectInsights aggregates a project's history over the given number of
// local calendar weeks, ending with the week that holds now. weeks is clamped
// to 1–26. Every query is scoped by task.project_id, so unfiled tasks never
// count.
func (s *Store) ProjectInsights(ctx context.Context, projectID string, weeks int, now time.Time, loc *time.Location) (*model.ProjectInsights, error) {
	if projectID == "" {
		return nil, errors.New("store: project insights: project id is required")
	}
	if loc == nil {
		loc = time.Local
	}
	weeks = min(max(weeks, 1), model.InsightsMaxWeeks)
	ranges := insightWeeks(now, loc, weeks)
	zone, _ := now.In(loc).Zone()

	out := &model.ProjectInsights{
		ProjectID:   projectID,
		GeneratedAt: now.UTC(),
		Timezone:    zone,
		From:        fromMillis(ranges[0].lo),
		To:          now.UTC(),
		Weeks:       make([]model.InsightWeek, len(ranges)),
		Agents:      []model.InsightAgent{},
		Schedules:   []model.InsightSchedule{},
	}
	for i, r := range ranges {
		out.Weeks[i] = r.week
	}

	agents := map[string]string{} // key -> kind, for unnamed rows
	var err error
	if out.Cost, err = s.insightCost(ctx, projectID, ranges, agents); err != nil {
		return nil, wrapID("project insights cost", projectID, err)
	}
	if out.Context, err = s.insightContext(ctx, projectID, ranges, agents); err != nil {
		return nil, wrapID("project insights context", projectID, err)
	}
	scheduleTasks := map[string]*model.InsightOutcome{}
	if out.Outcomes, err = s.insightOutcomes(ctx, projectID, ranges, agents, scheduleTasks); err != nil {
		return nil, wrapID("project insights outcomes", projectID, err)
	}
	if out.Waits, err = s.insightWaits(ctx, projectID, ranges, now.UnixMilli()); err != nil {
		return nil, wrapID("project insights waits", projectID, err)
	}
	if out.Schedules, err = s.insightSchedules(ctx, projectID, ranges[0].lo, scheduleTasks); err != nil {
		return nil, wrapID("project insights schedules", projectID, err)
	}
	if out.Agents, err = s.insightAgents(ctx, agents); err != nil {
		return nil, wrapID("project insights agents", projectID, err)
	}
	return out, nil
}

// CrossProjectInsights aggregates spend over every project for the given
// number of local calendar weeks, ending with the week that holds now. weeks
// is clamped to 1–26. Only projects with runs that started in the window are
// listed, sorted by spend. Unfiled tasks get a row of their own and count in
// the totals, so the billing split equals SpendBetween with an empty scope
// over the same span.
func (s *Store) CrossProjectInsights(ctx context.Context, weeks int, now time.Time, loc *time.Location) (*model.CrossProjectInsights, error) {
	if loc == nil {
		loc = time.Local
	}
	weeks = min(max(weeks, 1), model.InsightsMaxWeeks)
	ranges := insightWeeks(now, loc, weeks)
	zone, _ := now.In(loc).Zone()

	out := &model.CrossProjectInsights{
		GeneratedAt: now.UTC(),
		Timezone:    zone,
		From:        fromMillis(ranges[0].lo),
		To:          now.UTC(),
		Weeks:       make([]model.InsightWeek, len(ranges)),
		Weekly:      make([]model.InsightSpend, len(ranges)),
		Projects:    []model.ProjectSpend{},
	}
	for i, r := range ranges {
		out.Weeks[i] = r.week
	}

	meta, err := s.projectSpendMeta(ctx)
	if err != nil {
		return nil, wrap("cross-project insights projects", err)
	}

	byProject := map[string]*model.ProjectSpend{}
	err = s.crossProjectSpend(ctx, ranges, filedTaskSQL, func(idx int, projectID string, spend model.InsightSpend) {
		p := byProject[projectID]
		if p == nil {
			p = &model.ProjectSpend{ProjectID: projectID, Weeks: make([]model.InsightSpend, len(ranges))}
			byProject[projectID] = p
		}
		addSpend(&p.Weeks[idx], spend)
		addSpend(&p.Total, spend)
		addSpend(&out.Weekly[idx], spend)
		addSpend(&out.Total, spend)
	})
	if err != nil {
		return nil, wrap("cross-project insights cost", err)
	}
	err = s.crossProjectSpend(ctx, ranges, unfiledTaskSQL, func(idx int, _ string, spend model.InsightSpend) {
		if out.Unfiled == nil {
			out.Unfiled = &model.UnfiledSpend{Weeks: make([]model.InsightSpend, len(ranges))}
		}
		addSpend(&out.Unfiled.Weeks[idx], spend)
		addSpend(&out.Unfiled.Total, spend)
		addSpend(&out.Weekly[idx], spend)
		addSpend(&out.Total, spend)
	})
	if err != nil {
		return nil, wrap("cross-project insights unfiled cost", err)
	}
	for _, p := range byProject {
		if m, ok := meta[p.ProjectID]; ok {
			p.Name = m.name
			p.Path = m.path
			p.Archived = m.archived
		}
		if p.Name == "" {
			p.Name = p.ProjectID
		}
		out.Projects = append(out.Projects, *p)
	}
	sort.Slice(out.Projects, func(i, j int) bool {
		a, b := out.Projects[i], out.Projects[j]
		if a.Total.CostUSD != b.Total.CostUSD {
			return a.Total.CostUSD > b.Total.CostUSD
		}
		if a.Total.Tokens.Output != b.Total.Tokens.Output {
			return a.Total.Tokens.Output > b.Total.Tokens.Output
		}
		if a.Total.Runs != b.Total.Runs {
			return a.Total.Runs > b.Total.Runs
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ProjectID < b.ProjectID
	})
	return out, nil
}

// The two halves of the cross-project read, as conditions on a task t. They
// are read apart so that each stays on an index: idx_task_filed_updated
// (migration 0046) leaves unfiled tasks out, and idx_task_project finds those.
const (
	filedTaskSQL   = `t.project_id IS NOT NULL AND t.project_id != ''`
	unfiledTaskSQL = `(t.project_id IS NULL OR t.project_id = '')`
)

// crossProjectSpendQuery adds up the runs of the tasks that the condition
// selects, per week and project. It uses the same delta arithmetic and billing
// split as insightCost: a resumed run counts only its increase over the
// attempt before it, and counts in the week it started. CROSS JOIN makes
// SQLite read the tasks first: without statistics (Delta Agent never runs
// ANALYZE) it would scan every run ever recorded instead.
func crossProjectSpendQuery(ranges []insightRange, tasks string) (string, []any) {
	cte, args := weeksCTE(ranges)
	return `
		WITH ` + cte + `,
		runs AS MATERIALIZED (
			SELECT COALESCE(r.started_at, r.last_activity_at) AS started_at,
			       t.project_id AS project_id,
			       r.cost_usd AS cost,
			       r.cost_usd - CASE WHEN r.resumed = 1 THEN LAG(r.cost_usd, 1, 0) OVER w ELSE 0 END AS d_cost,
			       r.tokens_input - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_input, 1, 0) OVER w ELSE 0 END AS d_input,
			       r.tokens_output - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_output, 1, 0) OVER w ELSE 0 END AS d_output,
			       r.tokens_reasoning - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_reasoning, 1, 0) OVER w ELSE 0 END AS d_reasoning,
			       r.tokens_cache_read - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_cache_read, 1, 0) OVER w ELSE 0 END AS d_cache_read,
			       r.tokens_cache_write - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_cache_write, 1, 0) OVER w ELSE 0 END AS d_cache_write,
			       ` + runBillingSQL + ` AS billing
			FROM task t
			CROSS JOIN run r ON r.task_id = t.id
			WHERE ` + tasks + ` AND t.updated_at >= ?
			WINDOW w AS (PARTITION BY r.task_id ORDER BY r.attempt)
		)
		SELECT weeks.idx, COALESCE(runs.project_id, ''),
		       COUNT(*),
		       SUM(CASE WHEN runs.cost > 0 THEN 1 ELSE 0 END),
		       TOTAL(MAX(runs.d_cost, 0)),
		       ` + billingSplitSQL("runs.billing", "runs.d_cost") + `,
		       SUM(MAX(runs.d_input, 0)),
		       SUM(MAX(runs.d_output, 0)),
		       SUM(MAX(runs.d_reasoning, 0)),
		       SUM(MAX(runs.d_cache_read, 0)),
		       SUM(MAX(runs.d_cache_write, 0))
		FROM runs
		JOIN weeks ON runs.started_at >= weeks.lo AND runs.started_at < weeks.hi
		GROUP BY weeks.idx, runs.project_id`, append(args, ranges[0].lo)
}

// crossProjectSpend runs crossProjectSpendQuery and hands each row to add.
func (s *Store) crossProjectSpend(ctx context.Context, ranges []insightRange, tasks string, add func(week int, projectID string, spend model.InsightSpend)) error {
	query, args := crossProjectSpendQuery(ranges, tasks)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			week      int
			projectID string
			spend     model.InsightSpend
		)
		if err := rows.Scan(&week, &projectID, &spend.Runs, &spend.CostReportedRuns,
			&spend.CostUSD, &spend.APIKeyUSD, &spend.SubscriptionUSD,
			&spend.Tokens.Input, &spend.Tokens.Output, &spend.Tokens.Reasoning,
			&spend.Tokens.CacheRead, &spend.Tokens.CacheWrite); err != nil {
			return err
		}
		add(week, projectID, spend)
	}
	return rows.Err()
}

type projectSpendMeta struct {
	name     string
	path     string
	archived bool
}

func (s *Store) projectSpendMeta(ctx context.Context) (map[string]projectSpendMeta, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, path, archived FROM project`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]projectSpendMeta{}
	for rows.Next() {
		var (
			id       string
			m        projectSpendMeta
			archived int
		)
		if err := rows.Scan(&id, &m.name, &m.path, &archived); err != nil {
			return nil, err
		}
		m.archived = archived != 0
		out[id] = m
	}
	return out, rows.Err()
}

// insightCost sums run usage per agent, kind/model and week. Usage counters
// are cumulative per agent session and a resumed run is seeded with the
// previous attempt's totals, so a resumed run counts only its increase over
// the attempt before it (clamped at zero). A run's usage is attributed to the
// week it started: only the last report is stored, so it cannot be split.
// Each cost is also split by billing mode (billingSplitSQL), as spend limits
// count it.
func (s *Store) insightCost(ctx context.Context, projectID string, ranges []insightRange, agents map[string]string) (model.InsightCost, error) {
	n := len(ranges)
	cost := model.InsightCost{
		Weeks:  make([]model.InsightSpend, n),
		Agents: []model.InsightAgentCost{},
		Models: []model.InsightModelCost{},
	}
	cte, args := weeksCTE(ranges)
	// task.updated_at moves with every status change, and starting a run is
	// one, so it bounds which tasks can own a run that started in the window
	// and lets idx_task_project do the narrowing. runs is MATERIALIZED: as a
	// co-routine the planner re-ran its window function once per week.
	args = append(args, projectID, ranges[0].lo)
	rows, err := s.db.QueryContext(ctx, `
		WITH `+cte+`,
		runs AS MATERIALIZED (
			SELECT COALESCE(r.started_at, r.last_activity_at) AS started_at,
			       r.agent_kind AS kind,
			       COALESCE(r.model, '') AS model,
			       COALESCE(t.profile_id, '') AS profile_id,
			       r.cost_usd AS cost,
			       r.cost_usd - CASE WHEN r.resumed = 1 THEN LAG(r.cost_usd, 1, 0) OVER w ELSE 0 END AS d_cost,
			       r.tokens_input - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_input, 1, 0) OVER w ELSE 0 END AS d_input,
			       r.tokens_output - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_output, 1, 0) OVER w ELSE 0 END AS d_output,
			       r.tokens_reasoning - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_reasoning, 1, 0) OVER w ELSE 0 END AS d_reasoning,
			       r.tokens_cache_read - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_cache_read, 1, 0) OVER w ELSE 0 END AS d_cache_read,
			       r.tokens_cache_write - CASE WHEN r.resumed = 1 THEN LAG(r.tokens_cache_write, 1, 0) OVER w ELSE 0 END AS d_cache_write,
			       `+runBillingSQL+` AS billing
			FROM task t
			JOIN run r ON r.task_id = t.id
			WHERE t.project_id = ? AND t.updated_at >= ?
			WINDOW w AS (PARTITION BY r.task_id ORDER BY r.attempt)
		)
		SELECT weeks.idx, runs.profile_id, runs.kind, runs.model,
		       COUNT(*),
		       SUM(CASE WHEN runs.cost > 0 THEN 1 ELSE 0 END),
		       TOTAL(MAX(runs.d_cost, 0)),
		       `+billingSplitSQL("runs.billing", "runs.d_cost")+`,
		       SUM(MAX(runs.d_input, 0)),
		       SUM(MAX(runs.d_output, 0)),
		       SUM(MAX(runs.d_reasoning, 0)),
		       SUM(MAX(runs.d_cache_read, 0)),
		       SUM(MAX(runs.d_cache_write, 0))
		FROM runs
		JOIN weeks ON runs.started_at >= weeks.lo AND runs.started_at < weeks.hi
		GROUP BY weeks.idx, runs.profile_id, runs.kind, runs.model`, args...)
	if err != nil {
		return cost, err
	}
	defer rows.Close()

	byAgent := map[string]*model.InsightAgentCost{}
	type modelKey struct{ kind, model string }
	byModel := map[modelKey]*model.InsightModelCost{}
	for rows.Next() {
		var (
			idx                      int
			profileID, kind, modelID string
			spend                    model.InsightSpend
		)
		if err := rows.Scan(&idx, &profileID, &kind, &modelID, &spend.Runs, &spend.CostReportedRuns,
			&spend.CostUSD, &spend.APIKeyUSD, &spend.SubscriptionUSD,
			&spend.Tokens.Input, &spend.Tokens.Output, &spend.Tokens.Reasoning,
			&spend.Tokens.CacheRead, &spend.Tokens.CacheWrite); err != nil {
			return cost, err
		}
		key := insightAgentKey(profileID, kind)
		agents[key] = kind
		a := byAgent[key]
		if a == nil {
			a = &model.InsightAgentCost{Agent: key, Weeks: make([]model.InsightSpend, n)}
			byAgent[key] = a
		}
		addSpend(&a.Weeks[idx], spend)
		addSpend(&a.Total, spend)
		addSpend(&cost.Weeks[idx], spend)
		addSpend(&cost.Total, spend)
		m := byModel[modelKey{kind, modelID}]
		if m == nil {
			m = &model.InsightModelCost{Kind: kind, Model: modelID}
			byModel[modelKey{kind, modelID}] = m
		}
		addSpend(&m.Total, spend)
	}
	if err := rows.Err(); err != nil {
		return cost, err
	}
	for _, a := range byAgent {
		cost.Agents = append(cost.Agents, *a)
	}
	sort.Slice(cost.Agents, func(i, j int) bool {
		return spendBefore(cost.Agents[i].Total, cost.Agents[j].Total, cost.Agents[i].Agent, cost.Agents[j].Agent)
	})
	for _, m := range byModel {
		cost.Models = append(cost.Models, *m)
	}
	sort.Slice(cost.Models, func(i, j int) bool {
		a, b := cost.Models[i], cost.Models[j]
		return spendBefore(a.Total, b.Total, a.Kind+"\x00"+a.Model, b.Kind+"\x00"+b.Model)
	})
	return cost, nil
}

// insightContext sums the context figures of the window's runs that have
// them and lists the runs that stand out. A run's cost is what it added
// itself, as insightCost counts it; its figures are its own already.
func (s *Store) insightContext(ctx context.Context, projectID string, ranges []insightRange, agents map[string]string) (model.InsightContext, error) {
	out := model.InsightContext{
		LongTokens: model.InsightsLongContextTokens,
		Runs:       []model.InsightContextRun{},
	}
	// As in insightCost: task.updated_at bounds the tasks that can own a run
	// started in the window, and the window function needs every attempt.
	rows, err := s.db.QueryContext(ctx, `
		WITH runs AS MATERIALIZED (
			SELECT r.id, r.task_id, t.title, r.attempt,
			       COALESCE(t.profile_id, '') AS profile_id, r.agent_kind,
			       COALESCE(r.model, '') AS model,
			       COALESCE(r.started_at, r.last_activity_at) AS started_at,
			       r.cost_usd - CASE WHEN r.resumed = 1 THEN LAG(r.cost_usd, 1, 0) OVER w ELSE 0 END AS d_cost,
			       r.context_calls, r.context_start, r.context_start_cached,
			       r.context_peak, r.context_compactions, r.context_compacted,
			       r.context_cache_rewrites, r.context_cache_rewrite_tokens
			FROM task t
			JOIN run r ON r.task_id = t.id
			WHERE t.project_id = ? AND t.updated_at >= ?
			WINDOW w AS (PARTITION BY r.task_id ORDER BY r.attempt)
		)
		SELECT id, task_id, title, attempt, profile_id, agent_kind, model,
		       started_at, MAX(d_cost, 0),
		       context_calls, context_start, context_start_cached, context_peak,
		       context_compactions, context_compacted, context_cache_rewrites,
		       context_cache_rewrite_tokens
		FROM runs
		WHERE context_calls > 0 AND started_at >= ? AND started_at < ?`,
		projectID, ranges[0].lo, ranges[0].lo, ranges[len(ranges)-1].hi)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			run       model.InsightContextRun
			profileID string
			started   int64
			compacted string
			c         = &run.Context
		)
		if err := rows.Scan(&run.RunID, &run.TaskID, &run.TaskTitle, &run.Attempt, &profileID,
			&run.Kind, &run.Model, &started, &run.CostUSD,
			&c.Calls, &c.StartTokens, &c.StartCachedTokens, &c.PeakTokens,
			&c.Compactions, &compacted, &c.CacheRewrites, &c.CacheRewriteTokens); err != nil {
			return out, err
		}
		run.StartedAt = fromMillis(started)
		run.Agent = insightAgentKey(profileID, run.Kind)
		out.MeasuredRuns++
		out.MeasuredCostUSD += run.CostUSD
		long := c.PeakTokens > out.LongTokens
		if long {
			out.LongRuns++
			out.LongCostUSD += run.CostUSD
		}
		if c.Compactions > 0 {
			out.CompactedRuns++
			out.Compactions += c.Compactions
		}
		if c.CacheRewrites > 0 {
			out.RewriteRuns++
			out.CacheRewrites += c.CacheRewrites
			out.CacheRewriteTokens += c.CacheRewriteTokens
		}
		if !long && c.Compactions == 0 && c.CacheRewrites == 0 {
			continue
		}
		if compacted != "" && json.Unmarshal([]byte(compacted), &c.Compacted) != nil {
			c.Compacted = nil
		}
		agents[run.Agent] = run.Kind
		out.Runs = append(out.Runs, run)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	sort.Slice(out.Runs, func(i, j int) bool {
		a, b := out.Runs[i], out.Runs[j]
		if a.CostUSD != b.CostUSD {
			return a.CostUSD > b.CostUSD
		}
		if a.Context.PeakTokens != b.Context.PeakTokens {
			return a.Context.PeakTokens > b.Context.PeakTokens
		}
		return a.RunID < b.RunID
	})
	if len(out.Runs) > model.InsightsContextRunsMax {
		out.Runs = out.Runs[:model.InsightsContextRunsMax]
	}
	return out, nil
}

func addSpend(dst *model.InsightSpend, src model.InsightSpend) {
	dst.Runs += src.Runs
	dst.CostReportedRuns += src.CostReportedRuns
	dst.CostUSD += src.CostUSD
	dst.APIKeyUSD += src.APIKeyUSD
	dst.SubscriptionUSD += src.SubscriptionUSD
	dst.Tokens.Input += src.Tokens.Input
	dst.Tokens.Output += src.Tokens.Output
	dst.Tokens.Reasoning += src.Tokens.Reasoning
	dst.Tokens.CacheRead += src.Tokens.CacheRead
	dst.Tokens.CacheWrite += src.Tokens.CacheWrite
}

// spendBefore orders by cost, then output tokens, then runs, all descending,
// with the key as a stable tie-break.
func spendBefore(a, b model.InsightSpend, ka, kb string) bool {
	if a.CostUSD != b.CostUSD {
		return a.CostUSD > b.CostUSD
	}
	if a.Tokens.Output != b.Tokens.Output {
		return a.Tokens.Output > b.Tokens.Output
	}
	if a.Runs != b.Runs {
		return a.Runs > b.Runs
	}
	return ka < kb
}

// insightOutcomes counts the tasks created in the window by their current
// status and runs, per agent and per creation week. Tasks a schedule created
// are also tallied into scheduleTasks by schedule id.
func (s *Store) insightOutcomes(ctx context.Context, projectID string, ranges []insightRange, agents map[string]string, scheduleTasks map[string]*model.InsightOutcome) (model.InsightOutcomes, error) {
	n := len(ranges)
	out := model.InsightOutcomes{
		Weeks:  make([]model.InsightOutcome, n),
		Agents: []model.InsightAgentOutcome{},
	}
	cte, args := weeksCTE(ranges)
	// created_at <= updated_at, so the updated_at bound is implied; it is
	// spelled out so idx_task_project narrows the scan.
	args = append(args, projectID, ranges[0].lo, ranges[0].lo)
	rows, err := s.db.QueryContext(ctx, `
		WITH `+cte+`,
		tk AS (
			SELECT id, COALESCE(profile_id, '') AS profile_id, agent_kind,
			       COALESCE(schedule_id, '') AS schedule_id, status, created_at
			FROM task
			WHERE project_id = ? AND updated_at >= ? AND created_at >= ?
		),
		rc AS (
			SELECT r.task_id, COUNT(*) AS runs
			FROM tk JOIN run r ON r.task_id = tk.id
			GROUP BY r.task_id
		)
		SELECT weeks.idx, tk.profile_id, tk.agent_kind, tk.schedule_id, tk.status,
		       COUNT(*),
		       COALESCE(SUM(rc.runs), 0),
		       SUM(CASE WHEN rc.runs >= 1 THEN 1 ELSE 0 END),
		       SUM(CASE WHEN rc.runs > 1 THEN 1 ELSE 0 END)
		FROM tk
		JOIN weeks ON tk.created_at >= weeks.lo AND tk.created_at < weeks.hi
		LEFT JOIN rc ON rc.task_id = tk.id
		GROUP BY weeks.idx, tk.profile_id, tk.agent_kind, tk.schedule_id, tk.status`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	byAgent := map[string]*model.InsightAgentOutcome{}
	for rows.Next() {
		var (
			idx                                 int
			profileID, kind, scheduleID, status string
			tasks, runs, started, retried       int
		)
		if err := rows.Scan(&idx, &profileID, &kind, &scheduleID, &status,
			&tasks, &runs, &started, &retried); err != nil {
			return out, err
		}
		o := model.InsightOutcome{Tasks: tasks, Runs: runs, Started: started, Retried: retried}
		switch model.TaskStatus(status) {
		case model.TaskDone:
			o.Done = tasks
		case model.TaskFailed:
			o.Failed = tasks
		case model.TaskStopped:
			o.Stopped = tasks
		default:
			o.Open = tasks
		}
		key := insightAgentKey(profileID, kind)
		agents[key] = kind
		a := byAgent[key]
		if a == nil {
			a = &model.InsightAgentOutcome{Agent: key}
			byAgent[key] = a
		}
		addOutcome(&a.InsightOutcome, o)
		addOutcome(&out.Weeks[idx], o)
		addOutcome(&out.Total, o)
		if scheduleID != "" {
			sch := scheduleTasks[scheduleID]
			if sch == nil {
				sch = &model.InsightOutcome{}
				scheduleTasks[scheduleID] = sch
			}
			addOutcome(sch, o)
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	for _, a := range byAgent {
		out.Agents = append(out.Agents, *a)
	}
	sort.Slice(out.Agents, func(i, j int) bool {
		a, b := out.Agents[i], out.Agents[j]
		if a.Tasks != b.Tasks {
			return a.Tasks > b.Tasks
		}
		return a.Agent < b.Agent
	})
	return out, nil
}

func addOutcome(dst *model.InsightOutcome, src model.InsightOutcome) {
	dst.Tasks += src.Tasks
	dst.Done += src.Done
	dst.Failed += src.Failed
	dst.Stopped += src.Stopped
	dst.Open += src.Open
	dst.Started += src.Started
	dst.Runs += src.Runs
	dst.Retried += src.Retried
}

// waitSignal is one timeline fact about a task's status: the state it moved
// into, and for agent.status/task.status rows the state it recorded leaving.
type waitSignal struct {
	taskID string
	at     int64
	seq    int64 // event id; 0 for a message, which sorts first on a tie
	state  string
	prior  string
}

// waitOccurrence is one continuous stretch in a waiting state.
type waitOccurrence struct {
	state      string
	start, end int64
	open       bool
}

const (
	waitNeedsInput = string(model.TaskNeedsInput)
	waitReview     = string(model.TaskReview)
)

func isWaitState(state string) bool {
	return state == waitNeedsInput || state == waitReview
}

// waitSignalSQL maps the timeline onto task states. task.status is the measured
// transition written by the orchestrator. Once a task has one, inferred signals
// at or after it are ignored: a user message may precede the actual transition,
// and a nearby turn.settled may describe background work rather than a human
// wait. Signals before the first task.status retain the older inference:
//   - agent.status records from and to; the rest imply the state entered.
//   - turn.settled and reconcile.attached carry the agent's status: blocked is
//     needs_input, working is running, anything else settled into review.
//   - agent.started of a resumed run settles into review without its own event.
//   - a user message (a follow-up, an answer, a handback) puts the agent back
//     to work; it is the only record of review -> running.
//   - done, stopped and failed events end the task's wait.
//
// CROSS JOIN pins the join order: messages are found per selected task
// through idx_message_user_run (migration 0029). Left to the planner it scans
// every run and every message first. Rows are sorted per task in Go.
const waitSignalSQL = `,
	measured AS MATERIALIZED (
		SELECT e.task_id, MIN(e.created_at) AS first_at
		FROM tk JOIN event e ON e.task_id = tk.id
		WHERE e.type = 'task.status'
		GROUP BY e.task_id
	)
	SELECT e.task_id, e.created_at, e.id,
	       CASE e.type
	         WHEN 'task.status' THEN COALESCE(json_extract(e.payload, '$.to'), '')
	         WHEN 'agent.status' THEN COALESCE(json_extract(e.payload, '$.to'), '')
	         WHEN 'turn.settled' THEN CASE json_extract(e.payload, '$.agent_status')
	           WHEN 'blocked' THEN 'needs_input' WHEN 'working' THEN 'running' ELSE 'review' END
	         WHEN 'reconcile.attached' THEN CASE json_extract(e.payload, '$.agent_status')
	           WHEN 'blocked' THEN 'needs_input' WHEN 'working' THEN 'running' ELSE 'review' END
	         WHEN 'agent.needs_setup' THEN 'needs_input'
	         WHEN 'agent.started' THEN CASE
	           WHEN (SELECT resumed FROM run WHERE run.id = e.run_id) = 1 THEN 'review' ELSE 'running' END
	         WHEN 'run.starting' THEN 'starting'
	         WHEN 'dialog.answer' THEN 'running'
	         WHEN 'task.done' THEN 'done'
	         WHEN 'task.stopped' THEN 'stopped'
	         WHEN 'run.stopped' THEN 'stopped'
	         ELSE 'failed'
	       END,
	       CASE WHEN e.type IN ('agent.status', 'task.status')
	         THEN COALESCE(json_extract(e.payload, '$.from'), '') ELSE '' END
	FROM tk
	LEFT JOIN measured ON measured.task_id = tk.id
	JOIN event e ON e.task_id = tk.id
	WHERE e.type IN ('task.status', 'agent.status', 'turn.settled', 'reconcile.attached', 'agent.needs_setup',
	                 'agent.started', 'run.starting', 'dialog.answer', 'task.done', 'task.stopped',
	                 'run.stopped', 'run.failed', 'agent.disappeared', 'reconcile.pane_lost')
	  AND (e.type = 'task.status' OR measured.first_at IS NULL OR e.created_at < measured.first_at)
	UNION ALL
	SELECT r.task_id, m.created_at, 0, 'running', ''
	FROM tk
	LEFT JOIN measured ON measured.task_id = tk.id
	CROSS JOIN run r ON r.task_id = tk.id
	CROSS JOIN message m ON m.run_id = r.id AND m.role = 'user'
	WHERE measured.first_at IS NULL OR m.created_at < measured.first_at`

// waitTasksCTE picks the tasks whose waits can overlap the window: any task
// whose status changed since the window opened (a wait that ended in the
// window ended with a status change), plus tasks waiting right now.
const waitTasksCTE = `
	tk AS (
		SELECT id, status, updated_at, question IS NOT NULL AS asks FROM task WHERE project_id = ? AND updated_at >= ?
		UNION
		SELECT id, status, updated_at, question IS NOT NULL AS asks FROM task WHERE project_id = ? AND status IN ('needs_input', 'review')
	)`

// insightWaits measures how long tasks waited on the human, from the
// reconstructed state timeline of every task that can overlap the window.
func (s *Store) insightWaits(ctx context.Context, projectID string, ranges []insightRange, now int64) (model.InsightWaits, error) {
	n := len(ranges)
	waits := model.InsightWaits{Weeks: make([]model.InsightWaitWeek, n)}
	args := []any{projectID, ranges[0].lo, projectID}

	type taskState struct {
		status  string
		updated int64
		asks    bool
	}
	tasks := map[string]taskState{}
	rows, err := s.db.QueryContext(ctx, `WITH `+waitTasksCTE+` SELECT id, status, updated_at, asks FROM tk`, args...)
	if err != nil {
		return waits, err
	}
	for rows.Next() {
		var id string
		var ts taskState
		if err := rows.Scan(&id, &ts.status, &ts.updated, &ts.asks); err != nil {
			rows.Close()
			return waits, err
		}
		tasks[id] = ts
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return waits, err
	}
	rows.Close()
	if len(tasks) == 0 {
		return waits, nil
	}

	rows, err = s.db.QueryContext(ctx, `WITH `+waitTasksCTE+waitSignalSQL, args...)
	if err != nil {
		return waits, err
	}
	signals := map[string][]waitSignal{}
	for rows.Next() {
		var sig waitSignal
		if err := rows.Scan(&sig.taskID, &sig.at, &sig.seq, &sig.state, &sig.prior); err != nil {
			rows.Close()
			return waits, err
		}
		signals[sig.taskID] = append(signals[sig.taskID], sig)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return waits, err
	}
	rows.Close()

	var occurrences []waitOccurrence
	for id, ts := range tasks {
		// Sorting per task in Go is cheaper than one ORDER BY over the union.
		sigs := signals[id]
		sort.Slice(sigs, func(i, j int) bool {
			if sigs[i].at != sigs[j].at {
				return sigs[i].at < sigs[j].at
			}
			return sigs[i].seq < sigs[j].seq
		})
		found := taskWaits(sigs, ts.status, ts.updated, now)
		if ts.asks {
			// Nobody reviews the answer to a question.
			found = slices.DeleteFunc(found, func(w waitOccurrence) bool { return w.state == waitReview })
		}
		occurrences = append(occurrences, found...)
	}
	foldWaits(&waits, occurrences, ranges, now)
	return waits, nil
}

// taskWaits rebuilds one task's waits from its ordered signals. A signal's
// recorded prior state overrides the inferred one, which corrects a settle
// that was really waiting on background work, or an answer after which the
// agent went idle. The task's current row closes the timeline: a wait it is in
// now stays open until now, and a move the timeline missed is dated by the
// task's last status change (updated_at).
func taskWaits(signals []waitSignal, status string, updated, now int64) []waitOccurrence {
	var (
		out   []waitOccurrence
		cur   string
		since int64
		known bool
	)
	closeAt := func(end int64, open bool) {
		if known && isWaitState(cur) && end > since {
			out = append(out, waitOccurrence{state: cur, start: since, end: end, open: open})
		}
	}
	for _, sig := range signals {
		if sig.prior != "" {
			cur = sig.prior
		}
		if known && sig.state == cur {
			continue
		}
		closeAt(sig.at, false)
		cur, since, known = sig.state, sig.at, true
	}
	switch {
	case isWaitState(status) && known && cur == status:
		closeAt(now, true)
	case isWaitState(status):
		// The move into the current wait was not recorded: it happened at
		// the last status change, which also ended any earlier wait.
		start := updated
		if known && since > start {
			start = since
		}
		closeAt(start, false)
		if now > start {
			out = append(out, waitOccurrence{state: status, start: start, end: now, open: true})
		}
	case known && isWaitState(cur):
		end := updated
		if end > now {
			end = now
		}
		closeAt(end, false)
	}
	return out
}

// foldWaits splits each wait over the weeks it overlaps for the time totals,
// and files each finished wait, whole, under the week it ended in for the
// per-wait median and p90 (nearest rank).
func foldWaits(waits *model.InsightWaits, occurrences []waitOccurrence, ranges []insightRange, now int64) {
	n := len(ranges)
	type bucket struct {
		ms        int64
		durations []int64
	}
	weekly := make([]map[string]*bucket, n)
	for i := range weekly {
		weekly[i] = map[string]*bucket{waitNeedsInput: {}, waitReview: {}}
	}
	window := map[string]*bucket{waitNeedsInput: {}, waitReview: {}}
	open := map[string]int{}

	for _, occ := range occurrences {
		for i, r := range ranges {
			lo := max(occ.start, r.lo)
			hi := min(occ.end, r.hi, now)
			if hi > lo {
				weekly[i][occ.state].ms += hi - lo
				window[occ.state].ms += hi - lo
			}
		}
		if occ.open {
			if occ.end > ranges[0].lo {
				open[occ.state]++
			}
			continue
		}
		if i := weekIndex(ranges, occ.end); i >= 0 {
			d := occ.end - occ.start
			weekly[i][occ.state].durations = append(weekly[i][occ.state].durations, d)
			window[occ.state].durations = append(window[occ.state].durations, d)
		}
	}

	stats := func(b *bucket) model.InsightWaitStats {
		st := model.InsightWaitStats{TotalSeconds: b.ms / 1000, Count: len(b.durations)}
		if len(b.durations) > 0 {
			sort.Slice(b.durations, func(i, j int) bool { return b.durations[i] < b.durations[j] })
			st.MedianSeconds = nearestRank(b.durations, 0.5) / 1000
			st.P90Seconds = nearestRank(b.durations, 0.9) / 1000
		}
		return st
	}
	for i := range weekly {
		waits.Weeks[i] = model.InsightWaitWeek{
			NeedsInput: stats(weekly[i][waitNeedsInput]),
			Review:     stats(weekly[i][waitReview]),
		}
	}
	waits.NeedsInput = stats(window[waitNeedsInput])
	waits.NeedsInput.Open = open[waitNeedsInput]
	waits.Review = stats(window[waitReview])
	waits.Review.Open = open[waitReview]
}

// nearestRank returns the p-th percentile of sorted values by nearest rank.
func nearestRank(sorted []int64, p float64) int64 {
	rank := int(math.Ceil(p * float64(len(sorted))))
	rank = min(max(rank, 1), len(sorted))
	return sorted[rank-1]
}

// Timeline types the scheduler writes for an occurrence that created no task.
// schedule.missed is reserved for a missed-run policy.
var (
	scheduleSkipTypes = []string{"schedule.skipped", "schedule.missed"}
	scheduleFailTypes = []string{"schedule.failed"}
)

// insightSchedules reports every schedule of the project, plus deleted
// schedules that still own tasks in the window. Only id, name and enabled are
// read from the schedule row, so the cadence model can change freely.
func (s *Store) insightSchedules(ctx context.Context, projectID string, from int64, scheduleTasks map[string]*model.InsightOutcome) ([]model.InsightSchedule, error) {
	byID := map[string]*model.InsightSchedule{}
	order := []string{}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, enabled FROM schedule WHERE project_id = ? ORDER BY name, id`, projectID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var sch model.InsightSchedule
		var enabled int
		if err := rows.Scan(&sch.ID, &sch.Name, &enabled); err != nil {
			rows.Close()
			return nil, err
		}
		sch.Enabled = enabled != 0
		byID[sch.ID] = &sch
		order = append(order, sch.ID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// A deleted schedule is listed only while it has tasks in the window.
	deleted := []string{}
	for id := range scheduleTasks {
		if _, ok := byID[id]; !ok {
			byID[id] = &model.InsightSchedule{ID: id, Deleted: true}
			deleted = append(deleted, id)
		}
	}
	for id, o := range scheduleTasks {
		byID[id].InsightOutcome = *o
	}
	if len(byID) == 0 {
		return []model.InsightSchedule{}, nil
	}

	// The newest task of each schedule, at any time: the one inserted last
	// (rowid), since the wall clock can step backwards between two tasks.
	rows, err = s.db.QueryContext(ctx, `
		SELECT schedule_id, id, title, status, created_at FROM (
			SELECT schedule_id, id, title, status, created_at,
			       ROW_NUMBER() OVER (PARTITION BY schedule_id ORDER BY rowid DESC) AS rn
			FROM task
			WHERE project_id = ? AND schedule_id IS NOT NULL
		) WHERE rn = 1`, projectID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var scheduleID, taskID, title, status string
		var created int64
		if err := rows.Scan(&scheduleID, &taskID, &title, &status, &created); err != nil {
			rows.Close()
			return nil, err
		}
		sch := byID[scheduleID]
		if sch == nil {
			continue
		}
		sch.Last = &model.InsightScheduleLast{Outcome: status, At: fromMillis(created), TaskID: taskID}
		if sch.Deleted {
			sch.Name = title
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Occurrences that created no task carry no task_id or project_id; the
	// schedule id in the payload ties them to this project.
	types := append(append([]string{}, scheduleSkipTypes...), scheduleFailTypes...)
	args := []any{from}
	for _, t := range types {
		args = append(args, t)
	}
	rows, err = s.db.QueryContext(ctx, `
		SELECT COALESCE(json_extract(payload, '$.schedule'), ''), type,
		       SUM(CASE WHEN created_at >= ? THEN 1 ELSE 0 END),
		       MAX(created_at)
		FROM event
		WHERE task_id IS NULL AND type IN (`+placeholders(len(types))+`)
		GROUP BY 1, 2`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var scheduleID, typ string
		var inWindow int
		var last int64
		if err := rows.Scan(&scheduleID, &typ, &inWindow, &last); err != nil {
			rows.Close()
			return nil, err
		}
		sch := byID[scheduleID]
		if sch == nil {
			continue
		}
		outcome := model.InsightScheduleSkipped
		if typ == "schedule.failed" {
			outcome = model.InsightScheduleCreateFailed
			sch.CreateFailed += inWindow
		} else {
			sch.Skipped += inWindow
		}
		if sch.Last == nil || last > toMillis(sch.Last.At) {
			sch.Last = &model.InsightScheduleLast{Outcome: outcome, At: fromMillis(last)}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	sort.Strings(deleted)
	out := make([]model.InsightSchedule, 0, len(order)+len(deleted))
	for _, id := range append(order, deleted...) {
		out = append(out, *byID[id])
	}
	return out, nil
}

// insightAgents names the agent keys the sections used: named agents first,
// by name, then unnamed work by kind.
func (s *Store) insightAgents(ctx context.Context, keys map[string]string) ([]model.InsightAgent, error) {
	agents := make([]model.InsightAgent, 0, len(keys))
	ids := []any{}
	for key, kind := range keys {
		if strings.HasPrefix(key, "kind:") {
			agents = append(agents, model.InsightAgent{Key: key, Kind: kind, Name: kind})
			continue
		}
		ids = append(ids, key)
	}
	profiles := map[string]model.InsightAgent{}
	if len(ids) > 0 {
		rows, err := s.db.QueryContext(ctx, `
			SELECT id, name, emoji, accent, archived FROM agent_profile
			WHERE id IN (`+placeholders(len(ids))+`)`, ids...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var a model.InsightAgent
			var archived int
			if err := rows.Scan(&a.ProfileID, &a.Name, &a.Emoji, &a.Accent, &archived); err != nil {
				rows.Close()
				return nil, err
			}
			a.Key = a.ProfileID
			a.Archived = archived != 0
			profiles[a.ProfileID] = a
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	for _, id := range ids {
		key := id.(string)
		if a, ok := profiles[key]; ok {
			agents = append(agents, a)
			continue
		}
		agents = append(agents, model.InsightAgent{Key: key, ProfileID: key, Name: "Deleted agent", Deleted: true})
	}
	sort.Slice(agents, func(i, j int) bool {
		a, b := agents[i], agents[j]
		if (a.Kind == "") != (b.Kind == "") {
			return a.Kind == ""
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Key < b.Key
	})
	return agents, nil
}
