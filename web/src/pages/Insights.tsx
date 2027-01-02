import { canOperate, useViewer } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import { Button } from "@astryxdesign/core/Button";
import { useMemo, useState, type ReactNode } from "react";
import {
  errorMessage,
  getProjectInsights,
  INSIGHTS_DEFAULT_WEEKS,
  type InsightAgent,
  type InsightAgentCost,
  type InsightContext,
  type InsightContextRun,
  type InsightOutcome,
  type InsightSchedule,
  type InsightWaitStats,
  type ProjectInsights,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useCoalesced } from "../hooks/useCoalesced";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { useNow } from "../hooks/useNow";
import { isTaskLifecycleEvent } from "../lib/eventRouting";
import {
  agentLabel,
  formatCost,
  formatDate,
  formatDateTime,
  formatDurationSeconds,
  formatList,
  formatNumber,
  formatRelative,
  formatTokenCount,
} from "../lib/format";
import { t, tRich } from "../i18n";
import { profileAccent } from "../lib/knowledge";
import { contextCompactions, contextStart } from "../lib/runContext";
import { useProject } from "../lib/project";
import { Link, useLocation, useNavigate } from "../lib/router";
import { AgentBadge } from "../components/AgentBadge";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import {
  HeadCell,
  InsightsTable,
  Note,
  ViewToggle,
  WeekAxis,
  barHeight,
  percent,
  SpendFigure,
  spendValue,
  subscriptionValue,
  weekDate,
  weekShort,
  weekTitle,
  type InsightView,
  type SpendMetric,
} from "../components/InsightParts";
import { ProfileAvatar } from "../components/ProfileAvatar";
import { SkeletonRows } from "../components/Skeleton";
import { SpendChart, type SpendChartSeries } from "../components/SpendChart";
import { StatusPill } from "../components/StatusPill";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import {
  TableBody,
  TableCell,
  TableHeader,
  TableRow,
} from "@astryxdesign/core/Table";
import { PageTitle } from "../components/PageHelp";

/** Window lengths offered; the server takes any value from 1 to 26. */
const WEEK_CHOICES = [8, 13, 26] as const;

/**
 * The stream notifies on every message an agent writes. The insights read
 * aggregates the whole project, so stream-driven refreshes are coalesced to
 * at most one per interval (trailing, so the last change always lands).
 */
const REFRESH_COALESCE_MS = 15_000;

type View = InsightView;

function parseWeeks(search: string): number {
  const raw = Number(new URLSearchParams(search).get("weeks"));
  return (WEEK_CHOICES as readonly number[]).includes(raw) ? raw : INSIGHTS_DEFAULT_WEEKS;
}

function runsPerTask(outcome: InsightOutcome): string {
  return outcome.started > 0
    ? formatNumber(outcome.runs / outcome.started, {
        minimumFractionDigits: 2,
        maximumFractionDigits: 2,
      })
    : "—";
}

/** When an ISO week starts, as a weekday and a time: "Monday 00:00", "Monday 12:00 AM". */
function weekStart(): string {
  // 1 January 2024 was a Monday; read in UTC, it stays one in every zone.
  return formatDate(Date.UTC(2024, 0, 1), {
    weekday: "long",
    hour: "2-digit",
    minute: "2-digit",
    timeZone: "UTC",
  });
}

function settledCount(outcome: InsightOutcome): number {
  return outcome.done + outcome.failed + outcome.stopped;
}

function waitTotal(stats: InsightWaitStats): number {
  return stats.total_seconds;
}

function hasHistory(insights: ProjectInsights): boolean {
  return (
    insights.outcomes.total.tasks > 0 ||
    insights.cost.total.runs > 0 ||
    insights.schedules.length > 0 ||
    waitTotal(insights.waits.needs_input) + waitTotal(insights.waits.review) > 0
  );
}

/* ── Small parts ─────────────────────────────────────────────────────────── */

function AgentName({ agent, agentKey }: { agent?: InsightAgent; agentKey: string }): ReactNode {
  if (!agent) {
    return <span className="insights-agent mono">{agentKey}</span>;
  }
  if (agent.kind) {
    return (
      <span className="insights-agent">
        <AgentBadge kind={agent.kind} />
        <span className="insights-agent__note">{t("insights.agent.unnamed")}</span>
      </span>
    );
  }
  return (
    <span className="insights-agent" data-deleted={agent.deleted ? "true" : undefined}>
      {agent.deleted ? null : (
        <ProfileAvatar emoji={agent.emoji} accent={agent.accent} name={agent.name} size="xs" />
      )}
      <span className="insights-agent__name">{agent.name}</span>
      {agent.archived ? <span className="insights-agent__note">{t("insights.agent.archived")}</span> : null}
    </span>
  );
}

/* ── Spend ───────────────────────────────────────────────────────────────── */

/** The agent's identity colour, the same one its avatar wears. */
function spendColor(agent?: InsightAgent): string | undefined {
  if (!agent) return undefined;
  if (agent.kind) {
    if (
      agent.kind === "claude" ||
      agent.kind === "codex" ||
      agent.kind === "opencode" ||
      agent.kind === "agy"
    ) {
      return `var(--id-${agent.kind})`;
    }
    return undefined;
  }
  return `var(--id-${profileAccent(agent.accent)})`;
}

function spendSeries(
  row: InsightAgentCost,
  agent: InsightAgent | undefined,
  metric: SpendMetric,
): SpendChartSeries {
  return {
    key: row.agent,
    name: agent?.kind ? agentLabel(agent.kind) : (agent?.name ?? row.agent),
    preferredColor: spendColor(agent),
    values: row.weeks.map((spend) => spendValue(spend, metric)),
    subscriptionValues: row.weeks.map((spend) => subscriptionValue(spend, metric)),
    weekRuns: row.weeks.map((spend) => spend.runs),
    runs: row.total.runs,
    costReportedRuns: row.total.cost_reported_runs,
  };
}

function SpendSection({
  insights,
  agents,
}: {
  insights: ProjectInsights;
  agents: Map<string, InsightAgent>;
}): ReactNode {
  const [view, setView] = useState<View>("chart");
  const [metric, setMetric] = useState<SpendMetric>("output");
  const { cost, weeks } = insights;
  const last = weeks.length - 1;
  const total = cost.total;
  const costRuns = total.cost_reported_runs;
  const tokenOnlyKinds = [
    ...new Set(
      cost.models.filter((m) => m.total.runs > m.total.cost_reported_runs).map((m) => m.kind),
    ),
  ].map(agentLabel);

  const lede =
    total.runs === 0
      ? t("insights.spend.ledeEmpty")
      : costRuns > 0
        ? t("insights.spend.ledeWithCost", {
            runs: total.runs,
            output: formatTokenCount(total.tokens.output_tokens),
            costRuns,
            cost: formatCost(total.cost_usd),
            split: total.subscription_usd > 0 ? "yes" : "no",
            apiKey: formatCost(total.api_key_usd),
            subscription: formatCost(total.subscription_usd),
          })
        : t("insights.spend.ledeNoCost", {
            runs: total.runs,
            output: formatTokenCount(total.tokens.output_tokens),
          });

  return (
    <section className="section insights-section" aria-labelledby="insights-spend" data-tour="spend">
      <div className="section__head insights-section__head">
        <h2 className="section__title" id="insights-spend">
          {t("insights.spend.title")}
        </h2>
        <div className="insights-section__controls">
          <SegmentedControl
            label={t("insights.spend.measure")}
            size="sm"
            value={metric}
            onChange={(value) => setMetric(value === "cost" ? "cost" : "output")}
          >
            <SegmentedControlItem value="output" label={t("insights.metric.output")} />
            <SegmentedControlItem value="cost" label={t("insights.metric.cost")} />
          </SegmentedControl>
          <ViewToggle view={view} onChange={setView} label={t("insights.spend.showAs")} />
        </div>
      </div>
      <p className="insights-lede">{lede}</p>

      {cost.agents.length === 0 ? (
        <p className="section__empty">{t("insights.spend.empty")}</p>
      ) : view === "chart" ? (
        <SpendChart
          weeks={weeks}
          metric={metric}
          dimension="agent"
          series={cost.agents.map((row) =>
            spendSeries(row, agents.get(row.agent), metric),
          )}
        />
      ) : (
        <InsightsTable label={t("insights.spend.tableLabel")} className="insights-table">
            <caption className="sr-only">
              {metric === "cost"
                ? t("insights.spend.captionCost")
                : t("insights.spend.captionOutput")}
            </caption>
            <TableHeader>
              <TableRow isHeaderRow>
                <HeadCell scope="col">{t("insights.col.agent")}</HeadCell>
                {weeks.map((week, index) => (
                  <HeadCell scope="col" key={week.label} title={weekTitle(week, index === last)}>
                    {weekShort(week)}
                    {index === last ? <span className="insights-table__sub">{t("insights.week.soFar")}</span> : null}
                  </HeadCell>
                ))}
                <HeadCell scope="col">{t("insights.col.total")}</HeadCell>
                <HeadCell scope="col">{t("insights.col.runs")}</HeadCell>
              </TableRow>
            </TableHeader>
            <TableBody>
              {cost.agents.map((row) => (
                <TableRow key={row.agent}>
                  <HeadCell scope="row">
                    <AgentName agent={agents.get(row.agent)} agentKey={row.agent} />
                  </HeadCell>
                  {row.weeks.map((spend, index) => (
                    <TableCell key={weeks[index].label} className="mono" data-zero={spend.runs === 0 ? "true" : undefined}>
                      {spend.runs === 0 ? "·" : <SpendFigure spend={spend} metric={metric} />}
                    </TableCell>
                  ))}
                  <TableCell className="mono insights-table__total">
                    <SpendFigure spend={row.total} metric={metric} />
                  </TableCell>
                  <TableCell className="mono">{row.total.runs}</TableCell>
                </TableRow>
              ))}
            </TableBody>
        </InsightsTable>
      )}

      {cost.models.length > 0 ? (
        <InsightsTable label={t("insights.models.tableLabel")} className="insights-table insights-table--models">
            <caption className="insights-table__caption">{t("insights.models.caption")}</caption>
            <TableHeader>
              <TableRow isHeaderRow>
                <HeadCell scope="col">{t("insights.models.col.kindModel")}</HeadCell>
                <HeadCell scope="col">{t("insights.col.runs")}</HeadCell>
                <HeadCell scope="col">{t("insights.models.col.input")}</HeadCell>
                <HeadCell scope="col">{t("insights.models.col.output")}</HeadCell>
                <HeadCell scope="col">{t("insights.models.col.reasoning")}</HeadCell>
                <HeadCell scope="col">{t("insights.models.col.cacheRead")}</HeadCell>
                <HeadCell scope="col">{t("insights.models.col.cacheWrite")}</HeadCell>
                <HeadCell scope="col">{t("insights.metric.cost")}</HeadCell>
              </TableRow>
            </TableHeader>
            <TableBody>
              {cost.models.map((row) => (
                <TableRow key={`${row.kind}/${row.model}`}>
                  <HeadCell scope="row">
                    <span className="insights-agent">
                      <AgentBadge kind={row.kind} />
                      <span className="mono insights-agent__model">{row.model || t("insights.models.noModel")}</span>
                    </span>
                  </HeadCell>
                  <TableCell className="mono">{row.total.runs}</TableCell>
                  <TableCell className="mono">{formatTokenCount(row.total.tokens.input_tokens)}</TableCell>
                  <TableCell className="mono">{formatTokenCount(row.total.tokens.output_tokens)}</TableCell>
                  <TableCell className="mono">{formatTokenCount(row.total.tokens.reasoning_tokens)}</TableCell>
                  <TableCell className="mono">{formatTokenCount(row.total.tokens.cache_read_tokens)}</TableCell>
                  <TableCell className="mono">{formatTokenCount(row.total.tokens.cache_write_tokens)}</TableCell>
                  <TableCell className="mono">
                    {row.total.cost_reported_runs > 0 ? (
                      <SpendFigure spend={row.total} metric="cost" />
                    ) : (
                      t("insights.models.noCost")
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
        </InsightsTable>
      ) : null}

      <Note>{t("insights.spend.note", { kinds: formatList(tokenOnlyKinds), tokenOnly: tokenOnlyKinds.length })}</Note>
    </section>
  );
}

/* ── Context ─────────────────────────────────────────────────────────────── */

type ContextFilter = "all" | "long" | "compacted" | "rewrites";

function contextMatches(run: InsightContextRun, filter: ContextFilter, long: number): boolean {
  switch (filter) {
    case "long":
      return run.context.peak_tokens > long;
    case "compacted":
      return run.context.compactions > 0;
    case "rewrites":
      return run.context.cache_rewrites > 0;
    default:
      return true;
  }
}

function ContextSection({
  context,
  agents,
}: {
  context: InsightContext;
  agents: Map<string, InsightAgent>;
}): ReactNode {
  const [filter, setFilter] = useState<ContextFilter>("all");
  const long = formatTokenCount(context.long_tokens);
  const counts: Record<ContextFilter, number> = {
    all: context.runs.length,
    long: context.runs.filter((run) => contextMatches(run, "long", context.long_tokens)).length,
    compacted: context.runs.filter((run) => contextMatches(run, "compacted", context.long_tokens)).length,
    rewrites: context.runs.filter((run) => contextMatches(run, "rewrites", context.long_tokens)).length,
  };
  const shown = context.runs.filter((run) => contextMatches(run, filter, context.long_tokens));

  return (
    <section className="section insights-section" aria-labelledby="insights-context">
      <div className="section__head insights-section__head">
        <h2 className="section__title" id="insights-context">
          {t("insights.context.title")}
        </h2>
        {context.runs.length > 0 ? (
          <div className="insights-section__controls">
            <SegmentedControl
              label={t("insights.context.filter")}
              size="sm"
              value={filter}
              onChange={(value) =>
                setFilter(value === "long" || value === "compacted" || value === "rewrites" ? value : "all")
              }
            >
              <SegmentedControlItem value="all" label={t("insights.context.filter.all", { count: counts.all })} />
              <SegmentedControlItem
                value="long"
                label={t("insights.context.filter.long", { count: counts.long })}
              />
              <SegmentedControlItem
                value="compacted"
                label={t("insights.context.filter.compacted", { count: counts.compacted })}
              />
              <SegmentedControlItem
                value="rewrites"
                label={t("insights.context.filter.rewrites", { count: counts.rewrites })}
              />
            </SegmentedControl>
          </div>
        ) : null}
      </div>
      {context.measured_runs === 0 ? (
        <p className="section__empty">{t("insights.context.empty")}</p>
      ) : (
        <>
          <p className="insights-lede">
            {t("insights.context.lede", {
              long: context.long_runs,
              measured: context.measured_runs,
              tokens: long,
              share: percent(context.long_cost_usd, context.measured_cost_usd),
              cost: formatCost(context.long_cost_usd),
            })}{" "}
            {t("insights.context.ledeMore", {
              compacted: context.compacted_runs,
              compactions: context.compactions,
              rewriteRuns: context.rewrite_runs,
              rewrites: context.cache_rewrites,
              rewriteTokens: formatTokenCount(context.cache_rewrite_tokens),
            })}
          </p>
          {context.runs.length === 0 ? (
            <p className="section__empty">{t("insights.context.none", { tokens: long })}</p>
          ) : (
            <InsightsTable label={t("insights.context.tableLabel")} className="insights-table insights-table--context">
              <caption className="sr-only">{t("insights.context.caption", { tokens: long })}</caption>
              <TableHeader>
                <TableRow isHeaderRow>
                  <HeadCell scope="col">{t("insights.context.col.run")}</HeadCell>
                  <HeadCell scope="col" className="insights-table__agent">{t("insights.col.agent")}</HeadCell>
                  <HeadCell scope="col" title={t("insights.context.col.startTitle")}>
                    {t("insights.context.col.start")}
                  </HeadCell>
                  <HeadCell scope="col">{t("insights.context.col.peak")}</HeadCell>
                  <HeadCell scope="col">{t("insights.context.col.compactions")}</HeadCell>
                  <HeadCell scope="col" title={t("insights.context.col.rewritesTitle")}>
                    {t("insights.context.col.rewrites")}
                  </HeadCell>
                  <HeadCell scope="col">{t("insights.metric.cost")}</HeadCell>
                </TableRow>
              </TableHeader>
              <TableBody>
                {shown.map((run) => {
                  const c = run.context;
                  return (
                    <TableRow key={run.run_id}>
                      <HeadCell scope="row">
                        <span className="insights-run">
                          <Link className="insights-run__title" to={`/tasks/${run.task_id}`} title={run.task_title}>
                            {run.task_title || run.task_id}
                          </Link>
                          <span className="insights-agent__note">
                            {t("insights.context.runNote", {
                              attempt: run.attempt,
                              date: formatDate(run.started_at, { day: "numeric", month: "short" }),
                            })}
                          </span>
                        </span>
                      </HeadCell>
                      <TableCell className="insights-table__agent">
                        <span className="insights-agent">
                          <AgentName agent={agents.get(run.agent)} agentKey={run.agent} />
                          {run.model ? <span className="mono insights-agent__model">{run.model}</span> : null}
                        </span>
                      </TableCell>
                      <TableCell className="mono">{contextStart(c)}</TableCell>
                      <TableCell className="mono" data-long={c.peak_tokens > context.long_tokens ? "true" : undefined}>
                        {formatTokenCount(c.peak_tokens)}
                      </TableCell>
                      <TableCell className="mono" data-zero={c.compactions === 0 ? "true" : undefined}>
                        {c.compactions === 0 ? (
                          "·"
                        ) : (
                          <>
                            <span title={contextCompactions(c)} aria-hidden="true">
                              {formatNumber(c.compactions)}
                            </span>
                            <span className="sr-only">{contextCompactions(c)}</span>
                          </>
                        )}
                      </TableCell>
                      <TableCell className="mono" data-zero={c.cache_rewrites === 0 ? "true" : undefined}>
                        {c.cache_rewrites === 0
                          ? "·"
                          : t("insights.context.rewritesValue", {
                              count: c.cache_rewrites,
                              tokens: formatTokenCount(c.cache_rewrite_tokens),
                            })}
                      </TableCell>
                      <TableCell className="mono insights-table__total">{formatCost(run.cost_usd)}</TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </InsightsTable>
          )}
          <Note>{t("insights.context.note", { tokens: long })}</Note>
        </>
      )}
    </section>
  );
}

/* ── Waits ───────────────────────────────────────────────────────────────── */

function waitSentence(kind: "prompt" | "review", stats: InsightWaitStats): string {
  const values = {
    count: stats.count,
    median: formatDurationSeconds(stats.median_seconds),
    p90: formatDurationSeconds(stats.p90_seconds),
  };
  if (kind === "prompt") {
    return stats.count === 0
      ? t("insights.waits.prompt.none")
      : t("insights.waits.prompt.ended", values);
  }
  return stats.count === 0
    ? t("insights.waits.review.none")
    : t("insights.waits.review.ended", values);
}

function WaitsSection({ insights }: { insights: ProjectInsights }): ReactNode {
  const [view, setView] = useState<View>("chart");
  const { waits, weeks } = insights;
  const last = weeks.length - 1;
  const max = Math.max(
    0,
    ...waits.weeks.map((week) => Math.max(week.needs_input.total_seconds, week.review.total_seconds)),
  );
  const total = waits.needs_input.total_seconds + waits.review.total_seconds;
  const openNow = (waits.needs_input.open ?? 0) + (waits.review.open ?? 0);

  return (
    <section className="section insights-section" aria-labelledby="insights-waits">
      <div className="section__head insights-section__head">
        <h2 className="section__title" id="insights-waits">
          {t("insights.waits.title")}
        </h2>
        <div className="insights-section__controls">
          <ViewToggle view={view} onChange={setView} label={t("insights.waits.showAs")} />
        </div>
      </div>
      {total === 0 ? (
        <p className="section__empty">{t("insights.waits.empty")}</p>
      ) : (
        <>
          <p className="insights-lede">
            {t("insights.waits.lede", {
              total: formatDurationSeconds(total),
              held: formatDurationSeconds(waits.needs_input.total_seconds),
              review: formatDurationSeconds(waits.review.total_seconds),
              openNow,
              prompts: waits.needs_input.open ?? 0,
              reviews: waits.review.open ?? 0,
            })}
          </p>
          {/* Swatches, not lamps: these keys explain the chart, and a lit lamp
              here would compete with the agents actually held on the panel. */}
          <ul className="insights-facts">
            <li>
              <span className="insights-legend__swatch" data-state="needs_input" aria-hidden="true" />
              <span>
                <span className="insights-facts__key">{t("insights.waits.needsInput")}</span>{" "}
                {waitSentence("prompt", waits.needs_input)}
              </span>
            </li>
            <li>
              <span className="insights-legend__swatch" data-state="review" aria-hidden="true" />
              <span>
                <span className="insights-facts__key">{t("insights.waits.review")}</span>{" "}
                {waitSentence("review", waits.review)}
              </span>
            </li>
          </ul>

          {view === "chart" ? (
            <div
              className="insights-chart"
              role="img"
              aria-label={t("insights.waits.chartLabel", { max: formatDurationSeconds(max) })}
            >
              <div className="insights-chart__scale" aria-hidden="true">
                <span>{formatDurationSeconds(max)}</span>
                <span>0</span>
              </div>
              <div
                className="insights-columns"
                style={{ gridTemplateColumns: `repeat(${weeks.length}, minmax(0, 1fr))` }}
              >
                {waits.weeks.map((week, index) => (
                  <div
                    key={weeks[index].label}
                    className="insights-columns__col"
                    title={t("insights.waits.columnTitle", {
                      week: weekTitle(weeks[index], index === last),
                      needsInput: formatDurationSeconds(week.needs_input.total_seconds),
                      review: formatDurationSeconds(week.review.total_seconds),
                    })}
                  >
                    <span
                      className="insights-columns__bar"
                      data-state="needs_input"
                      data-partial={index === last ? "true" : undefined}
                      style={{ height: barHeight(week.needs_input.total_seconds, max) }}
                    />
                    <span
                      className="insights-columns__bar"
                      data-state="review"
                      data-partial={index === last ? "true" : undefined}
                      style={{ height: barHeight(week.review.total_seconds, max) }}
                    />
                  </div>
                ))}
              </div>
              <span aria-hidden="true" />
              <WeekAxis weeks={weeks} />
            </div>
          ) : (
            <InsightsTable label={t("insights.waits.tableLabel")} className="insights-table">
                <caption className="sr-only">{t("insights.waits.caption")}</caption>
                <TableHeader>
                  <TableRow isHeaderRow>
                    <HeadCell scope="col" rowSpan={2}>
                      {t("insights.col.week")}
                    </HeadCell>
                    <HeadCell scope="colgroup" colSpan={4}>
                      {t("insights.waits.needsInput")}
                    </HeadCell>
                    <HeadCell scope="colgroup" colSpan={4}>
                      {t("insights.waits.review")}
                    </HeadCell>
                  </TableRow>
                  <TableRow isHeaderRow>
                    {["needs_input", "review"].flatMap((state) =>
                      [
                        t("insights.col.total"),
                        t("insights.waits.col.waits"),
                        t("insights.waits.col.median"),
                        t("insights.waits.col.p90"),
                      ].map((label, column) => (
                        <HeadCell scope="col" key={`${state}-${column}`}>
                          {label}
                        </HeadCell>
                      )),
                    )}
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {waits.weeks.map((week, index) => (
                    <TableRow key={weeks[index].label}>
                      <HeadCell scope="row" title={weekTitle(weeks[index], index === last)}>
                        {weekShort(weeks[index])}
                        <span className="insights-table__sub">
                          {index === last ? t("insights.week.soFar") : weekDate(weeks[index])}
                        </span>
                      </HeadCell>
                      {[week.needs_input, week.review].flatMap((stats, group) => [
                        <TableCell key={`${group}-t`} className="mono">
                          {stats.total_seconds ? formatDurationSeconds(stats.total_seconds) : "·"}
                        </TableCell>,
                        <TableCell key={`${group}-c`} className="mono">
                          {stats.count || "·"}
                        </TableCell>,
                        <TableCell key={`${group}-m`} className="mono">
                          {stats.count ? formatDurationSeconds(stats.median_seconds) : "·"}
                        </TableCell>,
                        <TableCell key={`${group}-p`} className="mono">
                          {stats.count ? formatDurationSeconds(stats.p90_seconds) : "·"}
                        </TableCell>,
                      ])}
                    </TableRow>
                  ))}
                </TableBody>
            </InsightsTable>
          )}
        </>
      )}
      <Note>{t("insights.waits.note")}</Note>
    </section>
  );
}

/* ── Outcomes ────────────────────────────────────────────────────────────── */

const OUTCOME_PARTS = [{ key: "done" }, { key: "failed" }, { key: "stopped" }, { key: "open" }] as const;

function outcomeLabel(key: (typeof OUTCOME_PARTS)[number]["key"]): string {
  switch (key) {
    case "done":
      return t("insights.outcome.done");
    case "failed":
      return t("insights.outcome.failed");
    case "stopped":
      return t("insights.outcome.stopped");
    case "open":
      return t("insights.outcome.open");
  }
}

function OutcomeMix({ outcome }: { outcome: InsightOutcome }): ReactNode {
  if (outcome.tasks === 0) return null;
  return (
    <span className="insights-mix" aria-hidden="true">
      {OUTCOME_PARTS.map((part) =>
        outcome[part.key] > 0 ? (
          <span
            key={part.key}
            className="insights-mix__part"
            data-outcome={part.key}
            style={{ flexGrow: outcome[part.key] }}
          />
        ) : null,
      )}
    </span>
  );
}

function OutcomesSection({
  insights,
  agents,
}: {
  insights: ProjectInsights;
  agents: Map<string, InsightAgent>;
}): ReactNode {
  const [view, setView] = useState<View>("chart");
  const { outcomes, weeks } = insights;
  const last = weeks.length - 1;
  const total = outcomes.total;
  const max = Math.max(0, ...outcomes.weeks.map((week) => week.tasks));
  const settled = settledCount(total);

  return (
    <section className="section insights-section" aria-labelledby="insights-outcomes">
      <div className="section__head insights-section__head">
        <h2 className="section__title" id="insights-outcomes">
          {t("insights.outcomes.title")}
        </h2>
        <div className="insights-section__controls">
          <ViewToggle view={view} onChange={setView} label={t("insights.outcomes.showAs")} />
        </div>
      </div>
      {total.tasks === 0 ? (
        <p className="section__empty">{t("insights.outcomes.empty")}</p>
      ) : (
        <>
          <p className="insights-lede">
            {t("insights.outcomes.lede", {
              tasks: total.tasks,
              done: formatNumber(total.done),
              failed: formatNumber(total.failed),
              stopped: total.stopped,
              open: total.open,
              started: total.started > 0 ? "yes" : "no",
              runs: runsPerTask(total),
              retried: percent(total.retried, total.started),
            })}
          </p>

          {view === "chart" ? (
            <div
              className="insights-chart"
              role="img"
              aria-label={t("insights.outcomes.chartLabel", { max })}
            >
              <div className="insights-chart__scale" aria-hidden="true">
                <span>{max}</span>
                <span>0</span>
              </div>
              <div
                className="insights-columns"
                style={{ gridTemplateColumns: `repeat(${weeks.length}, minmax(0, 1fr))` }}
              >
                {outcomes.weeks.map((week, index) => (
                  <div
                    key={weeks[index].label}
                    className="insights-columns__col"
                    title={t("insights.outcomes.columnTitle", {
                      week: weekTitle(weeks[index], index === last),
                      tasks: week.tasks,
                      done: formatNumber(week.done),
                      failed: formatNumber(week.failed),
                      stopped: formatNumber(week.stopped),
                      open: formatNumber(week.open),
                    })}
                  >
                    <span className="insights-stack" style={{ height: barHeight(week.tasks, max) }}>
                      {OUTCOME_PARTS.map((part) =>
                        week[part.key] > 0 ? (
                          <span
                            key={part.key}
                            className="insights-stack__part"
                            data-outcome={part.key}
                            style={{ flexGrow: week[part.key] }}
                          />
                        ) : null,
                      )}
                    </span>
                  </div>
                ))}
              </div>
              <span aria-hidden="true" />
              <WeekAxis weeks={weeks} />
            </div>
          ) : (
            <InsightsTable label={t("insights.outcomes.tableLabel")} className="insights-table">
                <caption className="sr-only">{t("insights.outcomes.caption")}</caption>
                <TableHeader>
                  <TableRow isHeaderRow>
                    <HeadCell scope="col">{t("insights.col.week")}</HeadCell>
                    <HeadCell scope="col">{t("insights.col.tasks")}</HeadCell>
                    <HeadCell scope="col">{t("insights.outcome.done")}</HeadCell>
                    <HeadCell scope="col">{t("insights.outcome.failed")}</HeadCell>
                    <HeadCell scope="col">{t("insights.outcome.stopped")}</HeadCell>
                    <HeadCell scope="col">{t("insights.outcome.open")}</HeadCell>
                    <HeadCell scope="col">{t("insights.col.runs")}</HeadCell>
                    <HeadCell scope="col">{t("insights.outcomes.col.retried")}</HeadCell>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {outcomes.weeks.map((week, index) => (
                    <TableRow key={weeks[index].label}>
                      <HeadCell scope="row" title={weekTitle(weeks[index], index === last)}>
                        {weekShort(weeks[index])}
                        <span className="insights-table__sub">
                          {index === last ? t("insights.week.soFar") : weekDate(weeks[index])}
                        </span>
                      </HeadCell>
                      <TableCell className="mono">{week.tasks || "·"}</TableCell>
                      <TableCell className="mono">{week.done || "·"}</TableCell>
                      <TableCell className="mono">{week.failed || "·"}</TableCell>
                      <TableCell className="mono">{week.stopped || "·"}</TableCell>
                      <TableCell className="mono">{week.open || "·"}</TableCell>
                      <TableCell className="mono">{week.runs || "·"}</TableCell>
                      <TableCell className="mono">{week.retried || "·"}</TableCell>
                    </TableRow>
                  ))}
                </TableBody>
            </InsightsTable>
          )}
          <div className="insights-legend" aria-hidden="true">
            {OUTCOME_PARTS.map((part) => (
              <span className="insights-legend__item" key={part.key}>
                <span className="insights-legend__swatch" data-outcome={part.key} />
                {outcomeLabel(part.key)}
              </span>
            ))}
          </div>

          <h3 className="insights-subhead">{t("insights.outcomes.perAgent")}</h3>
          <InsightsTable label={t("insights.outcomes.agentTableLabel")} className="insights-table insights-table--agents">
              <caption className="sr-only">{t("insights.outcomes.agentCaption")}</caption>
              <TableHeader>
                <TableRow isHeaderRow>
                  <HeadCell scope="col">{t("insights.col.agent")}</HeadCell>
                  <HeadCell scope="col">{t("insights.col.tasks")}</HeadCell>
                  <HeadCell scope="col" className="insights-table__mix">{t("insights.col.mix")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.done")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.failed")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.stopped")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.open")}</HeadCell>
                  <HeadCell scope="col" title={t("insights.outcomes.col.failedOrStoppedTitle")}>
                    {t("insights.outcomes.col.failedOrStopped")}
                  </HeadCell>
                  <HeadCell scope="col" title={t("insights.outcomes.col.runsPerTaskTitle")}>
                    {t("insights.outcomes.col.runsPerTask")}
                  </HeadCell>
                  <HeadCell scope="col" title={t("insights.outcomes.col.neededRetryTitle")}>
                    {t("insights.outcomes.col.neededRetry")}
                  </HeadCell>
                </TableRow>
              </TableHeader>
              <TableBody>
                {outcomes.agents.map((row) => (
                  <TableRow key={row.agent}>
                    <HeadCell scope="row">
                      <AgentName agent={agents.get(row.agent)} agentKey={row.agent} />
                    </HeadCell>
                    <TableCell className="mono">{row.tasks}</TableCell>
                    <TableCell className="insights-table__mix">
                      <OutcomeMix outcome={row} />
                    </TableCell>
                    <TableCell className="mono">{row.done}</TableCell>
                    <TableCell className="mono">{row.failed}</TableCell>
                    <TableCell className="mono">{row.stopped}</TableCell>
                    <TableCell className="mono">{row.open}</TableCell>
                    <TableCell className="mono">{percent(row.failed + row.stopped, settledCount(row))}</TableCell>
                    <TableCell className="mono">{runsPerTask(row)}</TableCell>
                    <TableCell className="mono">{percent(row.retried, row.started)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
          </InsightsTable>
          <Note>{t("insights.outcomes.note", { settled })}</Note>
        </>
      )}
    </section>
  );
}

/* ── Schedules ───────────────────────────────────────────────────────────── */

function LastOccurrence({
  last,
  now,
}: {
  last: InsightSchedule["last"];
  now: number;
}): ReactNode {
  if (!last) return <span className="insights-muted">{t("insights.schedules.neverRan")}</span>;
  const when = (
    <time className="insights-muted" dateTime={last.at} title={formatDateTime(last.at)}>
      {formatRelative(last.at, now)}
    </time>
  );
  let what: ReactNode;
  if (last.outcome === "skipped") {
    what = <span className="insights-occurrence">{t("insights.schedules.skipped")}</span>;
  } else if (last.outcome === "create_failed") {
    what = (
      <span className="insights-occurrence insights-occurrence--failed">
        <Icon name="warning" size={14} />
        {t("insights.schedules.couldNotCreate")}
      </span>
    );
  } else if (last.task_id) {
    what = (
      <Link
        className="insights-occurrence-link"
        to={`/tasks/${encodeURIComponent(last.task_id)}`}
        title={t("insights.schedules.openLastTask")}
      >
        <StatusPill status={last.outcome} />
      </Link>
    );
  } else {
    what = <StatusPill status={last.outcome} />;
  }
  return (
    <span className="insights-last">
      {what}
      {when}
    </span>
  );
}

function SchedulesSection({ insights, now }: { insights: ProjectInsights; now: number }): ReactNode {
  const { schedules } = insights;
  const tasks = schedules.reduce((sum, s) => sum + s.tasks, 0);
  const skipped = schedules.reduce((sum, s) => sum + s.skipped, 0);
  const failedToCreate = schedules.reduce((sum, s) => sum + s.create_failed, 0);
  return (
    <section className="section insights-section" aria-labelledby="insights-schedules">
      <div className="section__head insights-section__head">
        <h2 className="section__title" id="insights-schedules">
          {t("insights.schedules.title")}
        </h2>
        <Link className="section__link" to="/automations">
          {t("nav.automations")}
          <Icon name="chevron-right" size={14} />
        </Link>
      </div>
      {schedules.length === 0 ? (
        <p className="section__empty">
          {tRich("insights.schedules.empty", {
            link: (chunks) => <Link to="/automations">{chunks}</Link>,
          })}
        </p>
      ) : (
        <>
          <p className="insights-lede">
            {t("insights.schedules.lede", {
              schedules: schedules.length,
              tasks,
              skipped,
              failed: failedToCreate,
            })}
          </p>
          <InsightsTable label={t("insights.schedules.tableLabel")} className="insights-table insights-table--schedules">
              <caption className="sr-only">{t("insights.schedules.caption")}</caption>
              <TableHeader>
                <TableRow isHeaderRow>
                  <HeadCell scope="col">{t("insights.schedules.col.schedule")}</HeadCell>
                  <HeadCell scope="col">{t("insights.col.tasks")}</HeadCell>
                  <HeadCell scope="col" className="insights-table__mix">{t("insights.col.mix")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.done")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.failed")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.stopped")}</HeadCell>
                  <HeadCell scope="col">{t("insights.outcome.open")}</HeadCell>
                  <HeadCell scope="col">{t("insights.schedules.skipped")}</HeadCell>
                  <HeadCell scope="col">{t("insights.schedules.couldNotCreate")}</HeadCell>
                  <HeadCell scope="col">{t("insights.schedules.col.last")}</HeadCell>
                </TableRow>
              </TableHeader>
              <TableBody>
                {schedules.map((schedule) => (
                  <TableRow key={schedule.id} data-enabled={schedule.enabled ? "true" : "false"}>
                    <HeadCell scope="row">
                      <span className="insights-schedule">
                        <span className="insights-schedule__name">{schedule.name || schedule.id}</span>
                        {schedule.deleted ? (
                          <span className="insights-agent__note">{t("insights.schedules.deleted")}</span>
                        ) : !schedule.enabled ? (
                          <span className="insights-agent__note">{t("insights.schedules.paused")}</span>
                        ) : null}
                      </span>
                    </HeadCell>
                    <TableCell className="mono">{schedule.tasks}</TableCell>
                    <TableCell className="insights-table__mix">
                      <OutcomeMix outcome={schedule} />
                    </TableCell>
                    <TableCell className="mono">{schedule.done}</TableCell>
                    <TableCell className="mono">{schedule.failed}</TableCell>
                    <TableCell className="mono">{schedule.stopped}</TableCell>
                    <TableCell className="mono">{schedule.open}</TableCell>
                    <TableCell className="mono">{schedule.skipped}</TableCell>
                    <TableCell className="mono">{schedule.create_failed}</TableCell>
                    <TableCell>
                      <LastOccurrence last={schedule.last} now={now} />
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
          </InsightsTable>
          <Note>{t("insights.schedules.note")}</Note>
        </>
      )}
    </section>
  );
}

/* ── Page ────────────────────────────────────────────────────────────────── */

export function Insights({
  pollMs,
  onNewTask,
}: {
  pollMs: number;
  onNewTask: () => void;
}): ReactNode {
  const { role, limited, user } = useViewer();
  const operates = canOperate(role);
  const { project } = useProject();
  const location = useLocation();
  const navigate = useNavigate();
  const now = useNow(60_000);
  const weeks = parseWeeks(location.search);
  const refreshNonce = useEventRefresh(isTaskLifecycleEvent);
  const refreshKey = useCoalesced(refreshNonce, REFRESH_COALESCE_MS);
  const projectId = project?.id ?? "";
  const api = useApi(
    (signal) => getProjectInsights(projectId, weeks, signal),
    // A changed timezone cuts the weeks anew.
    [projectId, weeks, refreshKey, user?.timezone],
    { enabled: Boolean(projectId), pollMs: pollMs ? Math.max(pollMs, 60_000) : 0 },
  );
  const insights = api.data && api.data.project_id === projectId ? api.data : null;
  const agents = useMemo(
    () => new Map((insights?.agents ?? []).map((agent) => [agent.key, agent])),
    [insights?.agents],
  );

  const chooseWeeks = (value: number) => {
    const params = new URLSearchParams(location.search);
    if (value === INSIGHTS_DEFAULT_WEEKS) params.delete("weeks");
    else params.set("weeks", String(value));
    const search = params.toString();
    navigate(`${location.pathname}${search ? `?${search}` : ""}`, { replace: true });
  };

  const first = insights?.weeks[0];
  return (
    <section className="page page--insights">
      <header className="page__header insights-header">
        <div>
          <PageTitle topic="insights">{t("nav.insights")}</PageTitle>
          <p className="page__subtitle">
            {insights && first
              ? t("insights.subtitle", {
                  weeks,
                  from: weekDate(first),
                  start: weekStart(),
                  timezone: insights.timezone_name || insights.timezone,
                })
              : t("insights.subtitleLoading", { weeks })}
          </p>
        </div>
        <div className="page__actions">
          {limited ? null : (
            <Link className="section__link" to="/platform">
              {t("insights.acrossProjects")}
              <Icon name="chevron-right" size={14} />
            </Link>
          )}
          <SegmentedControl
            label={t("insights.weeks.label")}
            value={String(weeks)}
            onChange={(value) => chooseWeeks(Number(value))}
          >
            {WEEK_CHOICES.map((choice) => (
              <SegmentedControlItem key={choice} value={String(choice)} label={t("insights.weeks.choice", { weeks: choice })} />
            ))}
          </SegmentedControl>
        </div>
      </header>

      {api.error ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span>
            {insights
              ? t("insights.error.refresh", { error: errorMessage(api.error) })
              : t("insights.error.load", { error: errorMessage(api.error) })}
          </span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {!projectId ? (
        <EmptyState
          title={t("insights.noProject.title")}
          body={t("insights.noProject.body")}
        />
      ) : !insights ? (
        api.error ? null : <SkeletonRows rows={6} height={44} />
      ) : !hasHistory(insights) ? (
        <EmptyState
          title={t("insights.empty.title")}
          body={t("insights.empty.body")}
          action={operates ? <Button label={t("insights.empty.action")} size="sm" onClick={() => onNewTask()} /> : undefined}
        />
      ) : (
        <div className="insights" aria-busy={api.refreshing}>
          <SpendSection insights={insights} agents={agents} />
          {insights.context ? <ContextSection context={insights.context} agents={agents} /> : null}
          <WaitsSection insights={insights} />
          <OutcomesSection insights={insights} agents={agents} />
          <SchedulesSection insights={insights} now={now} />
        </div>
      )}
    </section>
  );
}
