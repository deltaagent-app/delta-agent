import { PlainButton } from "../lib/astryx";
import { useState, type ReactNode } from "react";
import {
  errorMessage,
  getCrossProjectInsights,
  INSIGHTS_DEFAULT_WEEKS,
  type CrossProjectInsights,
  type InsightSpend,
  type ProjectSpend,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useCoalesced } from "../hooks/useCoalesced";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { isTaskLifecycleEvent } from "../lib/eventRouting";
import { formatCost, formatDate, formatNumber, formatTokenCount } from "../lib/format";
import { t } from "../i18n";
import { shortProjectPath, useProject } from "../lib/project";
import { Link, useLocation, useNavigate } from "../lib/router";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import {
  HeadCell,
  InsightsTable,
  Note,
  ViewToggle,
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
import { isAdmin, useViewer } from "../lib/viewer";
import { PlatformSpendControls } from "../components/PlatformSpendControls";
import { ProjectCostControls } from "../components/ProjectCostControls";
import { SkeletonRows } from "../components/Skeleton";
import { SpendChart, type SpendChartSeries } from "../components/SpendChart";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { TableBody, TableCell, TableHeader, TableRow } from "@astryxdesign/core/Table";
import { PageTitle } from "../components/PageHelp";

/*
 * The pattern for an extracted page (docs/guides/translations.md): every
 * string the page shows, titles and aria-labels included, comes from
 * i18n/messages/en.json through t() or tRich(); every number, date and cost
 * goes through lib/format.ts. Counts are ICU plurals.
 */

/** Window lengths offered; the server takes any value from 1 to 26. */
const WEEK_CHOICES = [8, 13, 26] as const;

/** The stream is chatty; a cross-project aggregate needs at most this often. */
const REFRESH_COALESCE_MS = 15_000;

function parseWeeks(search: string): number {
  const raw = Number(new URLSearchParams(search).get("weeks"));
  return (WEEK_CHOICES as readonly number[]).includes(raw) ? raw : INSIGHTS_DEFAULT_WEEKS;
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

function ProjectName({ project }: { project: ProjectSpend }): ReactNode {
  const { select } = useProject();
  return (
    <span className="insights-project">
      <span className="insights-project__name">
        <Link
          to="/insights"
          onClick={(event) => {
            if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
            select(project.project_id);
          }}
          title={t("acrossProjects.project.open")}
        >
          {project.name}
        </Link>
        {project.archived ? (
          <span className="insights-agent__note">{t("acrossProjects.project.archived")}</span>
        ) : null}
      </span>
      {project.path ? (
        <span className="insights-project__path mono">{shortProjectPath(project.path)}</span>
      ) : null}
    </span>
  );
}

/** One row of the tables and one series of the chart. */
interface SpendRow {
  key: string;
  name: string;
  /** The row's heading: the project's link, or plain text for unfiled tasks. */
  heading: ReactNode;
  total: InsightSpend;
  weeks: InsightSpend[];
}

/** The projects, biggest spend first, then the unfiled tasks when any ran. */
function spendRows({ projects, unfiled }: CrossProjectInsights): SpendRow[] {
  const rows: SpendRow[] = projects.map((project) => ({
    key: project.project_id,
    name: project.name,
    heading: <ProjectName project={project} />,
    total: project.total,
    weeks: project.weeks,
  }));
  if (unfiled) {
    const name = t("acrossProjects.row.unfiled");
    rows.push({
      key: "unfiled",
      name,
      heading: (
        <span className="insights-project">
          <span className="insights-project__name" title={t("acrossProjects.row.unfiledTitle")}>
            {name}
          </span>
        </span>
      ),
      total: unfiled.total,
      weeks: unfiled.weeks,
    });
  }
  return rows;
}

/* ── Spend ───────────────────────────────────────────────────────────────── */

function spendSeries(row: SpendRow, metric: SpendMetric): SpendChartSeries {
  return {
    key: row.key,
    name: row.name,
    values: row.weeks.map((spend) => spendValue(spend, metric)),
    subscriptionValues: row.weeks.map((spend) => subscriptionValue(spend, metric)),
    weekRuns: row.weeks.map((spend) => spend.runs),
    runs: row.total.runs,
    costReportedRuns: row.total.cost_reported_runs,
  };
}

function spendLede({ projects, total, unfiled }: CrossProjectInsights): string {
  if (total.runs === 0) return t("acrossProjects.spend.ledeEmpty");
  const values = {
    projects: projects.length,
    unfiled: unfiled ? "yes" : "no",
    runs: total.runs,
    output: formatTokenCount(total.tokens.output_tokens),
  };
  return total.cost_reported_runs > 0
    ? t("acrossProjects.spend.ledeWithCost", {
        ...values,
        costRuns: total.cost_reported_runs,
        cost: formatCost(total.cost_usd),
        split: total.subscription_usd > 0 ? "yes" : "no",
        apiKey: formatCost(total.api_key_usd),
        subscription: formatCost(total.subscription_usd),
      })
    : t("acrossProjects.spend.ledeNoCost", values);
}

function SpendSection({ insights }: { insights: CrossProjectInsights }): ReactNode {
  const [view, setView] = useState<InsightView>("chart");
  const [metric, setMetric] = useState<SpendMetric>("output");
  const { weeks, projects, total, weekly } = insights;
  const rows = spendRows(insights);
  const last = weeks.length - 1;
  const share = (spend: InsightSpend) =>
    metric === "cost"
      ? percent(spend.cost_usd, total.cost_usd)
      : percent(spend.tokens.output_tokens, total.tokens.output_tokens);
  const tokenOnlyProjects = projects.filter(
    (project) => project.total.runs > project.total.cost_reported_runs,
  ).length;

  return (
    <section className="section insights-section" aria-labelledby="projects-insights-spend">
      <div className="section__head insights-section__head">
        <h2 className="section__title" id="projects-insights-spend">
          {t("acrossProjects.spend.title")}
        </h2>
        <div className="insights-section__controls">
          <SegmentedControl
            label={t("acrossProjects.spend.measure")}
            size="sm"
            value={metric}
            onChange={(value) => setMetric(value === "cost" ? "cost" : "output")}
          >
            <SegmentedControlItem value="output" label={t("acrossProjects.metric.output")} />
            <SegmentedControlItem value="cost" label={t("acrossProjects.metric.cost")} />
          </SegmentedControl>
          <ViewToggle view={view} onChange={setView} label={t("acrossProjects.spend.showAs")} />
        </div>
      </div>
      <p className="insights-lede">{spendLede(insights)}</p>

      {view === "chart" ? (
        <SpendChart
          weeks={weeks}
          metric={metric}
          dimension="project"
          series={rows.map((row) => spendSeries(row, metric))}
        />
      ) : (
        <InsightsTable label={t("acrossProjects.spend.tableLabel")} className="insights-table">
          <caption className="sr-only">{t("acrossProjects.spend.tableCaption", { metric })}</caption>
          <TableHeader>
            <TableRow isHeaderRow>
              <HeadCell scope="col">{t("acrossProjects.column.project")}</HeadCell>
              {weeks.map((week, index) => (
                <HeadCell scope="col" key={week.label} title={weekTitle(week, index === last)}>
                  {weekShort(week)}
                  {index === last ? (
                    <span className="insights-table__sub">{t("acrossProjects.week.soFar")}</span>
                  ) : null}
                </HeadCell>
              ))}
              <HeadCell scope="col">{t("acrossProjects.column.total")}</HeadCell>
              <HeadCell scope="col">{t("acrossProjects.column.runs")}</HeadCell>
              <HeadCell scope="col">{t("acrossProjects.column.share", { metric })}</HeadCell>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((row) => (
              <TableRow key={row.key}>
                <HeadCell scope="row">{row.heading}</HeadCell>
                {row.weeks.map((spend, index) => (
                  <TableCell
                    key={weeks[index].label}
                    className="mono"
                    data-zero={spend.runs === 0 ? "true" : undefined}
                  >
                    {spend.runs === 0 ? "·" : <SpendFigure spend={spend} metric={metric} />}
                  </TableCell>
                ))}
                <TableCell className="mono insights-table__total">
                  <SpendFigure spend={row.total} metric={metric} />
                </TableCell>
                <TableCell className="mono">{formatNumber(row.total.runs)}</TableCell>
                <TableCell className="mono">{share(row.total)}</TableCell>
              </TableRow>
            ))}
            <TableRow data-total="true">
              <HeadCell scope="row">{t("acrossProjects.row.all")}</HeadCell>
              {weekly.map((spend, index) => (
                <TableCell key={weeks[index].label} className="mono insights-table__total">
                  {spend.runs === 0 ? "·" : <SpendFigure spend={spend} metric={metric} />}
                </TableCell>
              ))}
              <TableCell className="mono insights-table__total">
                <SpendFigure spend={total} metric={metric} />
              </TableCell>
              <TableCell className="mono">{formatNumber(total.runs)}</TableCell>
              <TableCell className="mono">
                {metric === "cost"
                  ? percent(total.cost_usd, total.cost_usd)
                  : percent(total.tokens.output_tokens, total.tokens.output_tokens)}
              </TableCell>
            </TableRow>
          </TableBody>
        </InsightsTable>
      )}

      <Note>{t("acrossProjects.spend.note", { tokenOnlyProjects })}</Note>
    </section>
  );
}

/* ── Usage ───────────────────────────────────────────────────────────────── */

function UsageSection({ insights }: { insights: CrossProjectInsights }): ReactNode {
  const { total } = insights;
  const share = (cost: number) => percent(cost, total.cost_usd);
  const reportedCost = (spend: InsightSpend) =>
    spend.cost_reported_runs > 0 ? (
      <SpendFigure spend={spend} metric="cost" />
    ) : (
      t("acrossProjects.usage.noCost")
    );

  return (
    <section className="section insights-section" aria-labelledby="projects-insights-usage">
      <div className="section__head insights-section__head">
        <h2 className="section__title" id="projects-insights-usage">
          {t("acrossProjects.usage.title")}
        </h2>
      </div>
      <p className="insights-lede">{t("acrossProjects.usage.lede")}</p>
      <InsightsTable
        label={t("acrossProjects.usage.tableLabel")}
        className="insights-table insights-table--models"
      >
        <caption className="insights-table__caption">{t("acrossProjects.usage.tableCaption")}</caption>
        <TableHeader>
          <TableRow isHeaderRow>
            <HeadCell scope="col">{t("acrossProjects.column.project")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.column.runs")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.column.input")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.column.output")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.column.reasoning")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.column.cacheRead")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.column.cacheWrite")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.metric.cost")}</HeadCell>
            <HeadCell scope="col">{t("acrossProjects.column.share", { metric: "cost" })}</HeadCell>
          </TableRow>
        </TableHeader>
        <TableBody>
          {spendRows(insights).map((row) => (
            <TableRow key={row.key}>
              <HeadCell scope="row">{row.heading}</HeadCell>
              <TableCell className="mono">{formatNumber(row.total.runs)}</TableCell>
              <TableCell className="mono">
                {formatTokenCount(row.total.tokens.input_tokens)}
              </TableCell>
              <TableCell className="mono">
                {formatTokenCount(row.total.tokens.output_tokens)}
              </TableCell>
              <TableCell className="mono">
                {formatTokenCount(row.total.tokens.reasoning_tokens)}
              </TableCell>
              <TableCell className="mono">
                {formatTokenCount(row.total.tokens.cache_read_tokens)}
              </TableCell>
              <TableCell className="mono">
                {formatTokenCount(row.total.tokens.cache_write_tokens)}
              </TableCell>
              <TableCell className="mono">{reportedCost(row.total)}</TableCell>
              <TableCell className="mono">{share(row.total.cost_usd)}</TableCell>
            </TableRow>
          ))}
          <TableRow data-total="true">
            <HeadCell scope="row">{t("acrossProjects.row.all")}</HeadCell>
            <TableCell className="mono">{formatNumber(total.runs)}</TableCell>
            <TableCell className="mono">{formatTokenCount(total.tokens.input_tokens)}</TableCell>
            <TableCell className="mono">{formatTokenCount(total.tokens.output_tokens)}</TableCell>
            <TableCell className="mono">{formatTokenCount(total.tokens.reasoning_tokens)}</TableCell>
            <TableCell className="mono">{formatTokenCount(total.tokens.cache_read_tokens)}</TableCell>
            <TableCell className="mono">{formatTokenCount(total.tokens.cache_write_tokens)}</TableCell>
            <TableCell className="mono">{reportedCost(total)}</TableCell>
            <TableCell className="mono">{share(total.cost_usd)}</TableCell>
          </TableRow>
        </TableBody>
      </InsightsTable>
      <Note>{t("acrossProjects.usage.note")}</Note>
    </section>
  );
}

/* ── Page ────────────────────────────────────────────────────────────────── */

export function AcrossProjects({
  pollMs,
}: {
  pollMs: number;
}): ReactNode {
  const viewer = useViewer();
  const admin = isAdmin(viewer.role);
  const location = useLocation();
  const navigate = useNavigate();
  const weeks = parseWeeks(location.search);
  const refreshNonce = useEventRefresh(isTaskLifecycleEvent);
  const refreshKey = useCoalesced(refreshNonce, REFRESH_COALESCE_MS);
  const api = useApi(
    (signal) => getCrossProjectInsights(weeks, signal),
    // A changed timezone cuts the weeks anew.
    [weeks, refreshKey, viewer.user?.timezone],
    { pollMs: pollMs ? Math.max(pollMs, 60_000) : 0, enabled: !viewer.limited },
  );
  const insights = api.data ?? null;

  const chooseWeeks = (value: number) => {
    const params = new URLSearchParams(location.search);
    if (value === INSIGHTS_DEFAULT_WEEKS) params.delete("weeks");
    else params.set("weeks", String(value));
    const search = params.toString();
    navigate(`${location.pathname}${search ? `?${search}` : ""}`, { replace: true });
  };

  const first = insights?.weeks[0];
  if (viewer.limited) {
    // This page reaches every project; the server refuses it to a person an
    // admin limited to some.
    return (
      <section className="page page--insights">
        <header className="page__header insights-header">
          <PageTitle topic="all-projects">{t("acrossProjects.title")}</PageTitle>
        </header>
        <EmptyState
          title={t("acrossProjects.limited.title")}
          body={t("acrossProjects.limited.body")}
          action={
            <Link to="/work" className="btn btn--sm">
              {t("acrossProjects.empty.action")}
            </Link>
          }
        />
      </section>
    );
  }
  return (
    <section className="page page--insights">
      <header className="page__header insights-header">
        <div>
          <PageTitle topic="all-projects">{t("acrossProjects.title")}</PageTitle>
          <p className="page__subtitle">
            {insights && first
              ? t("acrossProjects.subtitle", {
                  weeks,
                  from: weekDate(first),
                  start: weekStart(),
                  timezone: insights.timezone_name || insights.timezone,
                })
              : t("acrossProjects.subtitleLoading", { weeks })}
          </p>
        </div>
        <div className="page__actions">
          <SegmentedControl
            label={t("acrossProjects.weeks.label")}
            value={String(weeks)}
            onChange={(value) => chooseWeeks(Number(value))}
          >
            {WEEK_CHOICES.map((choice) => (
              <SegmentedControlItem
                key={choice}
                value={String(choice)}
                label={t("acrossProjects.weeks.choice", { weeks: choice })}
              />
            ))}
          </SegmentedControl>
        </div>
      </header>

      <PlatformSpendControls refreshKey={refreshKey} />
      {admin ? <ProjectCostControls refreshKey={refreshKey} /> : null}

      {api.error ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span>
            {insights
              ? t("acrossProjects.error.refresh", { error: errorMessage(api.error) })
              : t("acrossProjects.error.load", { error: errorMessage(api.error) })}
          </span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {!insights ? (
        api.error ? null : <SkeletonRows rows={6} height={44} />
      ) : insights.total.runs === 0 ? (
        <EmptyState
          title={t("acrossProjects.empty.title")}
          body={t("acrossProjects.empty.body")}
          action={
            <Link to="/work" className="btn btn--sm">
              {t("acrossProjects.empty.action")}
            </Link>
          }
        />
      ) : (
        <div className="insights" aria-busy={api.refreshing}>
          <SpendSection insights={insights} />
          <UsageSection insights={insights} />
        </div>
      )}
    </section>
  );
}
