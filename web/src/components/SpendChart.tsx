import { type ReactNode, useId, useMemo } from "react";
import {
  Bar,
  BarChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
  type TooltipContentProps,
} from "recharts";
import type { InsightWeek } from "../lib/api";
import { formatCost, formatCostCompact, formatList, formatNumber, formatTokenCount } from "../lib/format";
import { t } from "../i18n";
import { CostSplit, HatchSwatch, weekShort, weekTitle, type SpendMetric } from "./InsightParts";

/** One bar series: an agent or a project over the same weeks. */
export interface SpendChartSeries {
  key: string;
  name: string;
  /** Identity colour token, e.g. "var(--id-blue)". */
  preferredColor?: string;
  /**
   * Aligned with the chart's weeks: output tokens, or for cost what was
   * billed by API key (and on accounts with no billing mode).
   */
  values: number[];
  /**
   * Cost only: the list-price value of work on subscription accounts,
   * aligned with the chart's weeks. The chart stacks it hatched, in the
   * series' colour, above every series' API-key bar.
   */
  subscriptionValues?: number[];
  /** Runs per week, aligned with the chart's weeks. */
  weekRuns: number[];
  runs: number;
  /** Runs with a reported cost: a zero here means "tokens only". */
  costReportedRuns: number;
}

/**
 * Ten identity colours are enough for the legend to stay readable; an eleventh
 * series would start repeating colours, so the smallest ones fold together.
 */
const MAX_SERIES = 10;
const PALETTE = [
  "var(--id-amber)",
  "var(--id-blue)",
  "var(--id-green)",
  "var(--id-violet)",
  "var(--id-red)",
  "var(--id-slate)",
  "var(--id-claude)",
  "var(--id-codex)",
  "var(--id-opencode)",
  "var(--id-agy)",
];
const OTHER_COLOR = "var(--faint)";

interface PreparedSeries extends SpendChartSeries {
  /** The whole window: values, subscription value, and both together. */
  paid: number;
  subscription: number;
  total: number;
  color: string;
}

function sumValues(values: number[] | undefined): number {
  return (values ?? []).reduce((sum, value) => sum + (value ?? 0), 0);
}

/** Week-by-week sums over the rows folded into "Other". */
function foldWeeks(
  rows: SpendChartSeries[],
  weeks: number,
  pick: (row: SpendChartSeries) => number[] | undefined,
): number[] {
  return Array.from({ length: weeks }, (_, index) =>
    rows.reduce((sum, row) => sum + (pick(row)?.[index] ?? 0), 0),
  );
}

function withTotals(row: SpendChartSeries): Omit<PreparedSeries, "color"> {
  const paid = sumValues(row.values);
  const subscription = sumValues(row.subscriptionValues);
  return { ...row, paid, subscription, total: paid + subscription };
}

/** Largest series first, folding the rest into one neutral "Other" bar. */
function prepareSeries(series: SpendChartSeries[], weeks: number): PreparedSeries[] {
  const ranked = series.map(withTotals).sort((a, b) => b.total - a.total);
  const rest = ranked.slice(MAX_SERIES - 1);
  const shown =
    ranked.length > MAX_SERIES
      ? [
          ...ranked.slice(0, MAX_SERIES - 1),
          withTotals({
            key: "__other__",
            name: t("spendChart.other", { count: rest.length }),
            preferredColor: OTHER_COLOR,
            values: foldWeeks(rest, weeks, (row) => row.values),
            subscriptionValues: rest.some((row) => row.subscriptionValues)
              ? foldWeeks(rest, weeks, (row) => row.subscriptionValues)
              : undefined,
            weekRuns: foldWeeks(rest, weeks, (row) => row.weekRuns),
            runs: rest.reduce((sum, row) => sum + row.runs, 0),
            costReportedRuns: rest.reduce((sum, row) => sum + row.costReportedRuns, 0),
          }),
        ]
      : ranked;

  // Prefer each agent's own identity colour, but never draw two series in the
  // same colour while a free one is left.
  const used = new Set<string>();
  return shown.map((row) => {
    const preferred = row.preferredColor;
    const color =
      preferred && !used.has(preferred)
        ? preferred
        : (PALETTE.find((candidate) => !used.has(candidate)) ?? preferred ?? PALETTE[0]);
    used.add(color);
    return { ...row, color };
  });
}

/** Compact enough for an axis tick; the tooltip and legend keep the cents. */
function formatAxis(value: number, metric: SpendMetric): string {
  return metric === "cost" ? formatCostCompact(value) : formatTokenCount(value);
}

function formatValue(value: number, metric: SpendMetric): string {
  if (metric === "cost") return value > 0 ? formatCost(value) : t("spendChart.noCost");
  return formatTokenCount(value);
}

/** Whether a series' cost has a subscription part to show apart. */
function hasSplit(row: PreparedSeries, metric: SpendMetric): boolean {
  return metric === "cost" && row.costReportedRuns > 0 && row.subscription > 0;
}

/** A series' window total as plain text, for the chart's description. */
function formatSeriesTotal(row: PreparedSeries, metric: SpendMetric): string {
  if (metric === "cost" && (row.costReportedRuns === 0 || row.total === 0)) return t("spendChart.noCost");
  if (hasSplit(row, metric)) {
    return t("spendChart.costSplit", {
      apiKey: formatCost(row.paid),
      subscription: formatCost(row.subscription),
    });
  }
  return formatValue(row.paid, metric);
}

/** A data key that cannot collide with the row's own week/index keys. */
function seriesKey(key: string): string {
  return `series:${key}`;
}

/** The data key of a series' subscription part. */
function subscriptionKey(key: string): string {
  return `subscription:${key}`;
}

function SpendTooltip({
  active,
  payload,
  weeks,
  series,
  metric,
}: TooltipContentProps & {
  weeks: InsightWeek[];
  series: PreparedSeries[];
  metric: SpendMetric;
}): ReactNode {
  if (!active || !payload?.length) return null;
  const row = payload[0]?.payload as { index?: number } | undefined;
  const index = typeof row?.index === "number" ? row.index : -1;
  const week = weeks[index];
  if (!week) return null;

  const entries = series
    .map((item) => ({
      ...item,
      value: item.values[index] ?? 0,
      sub: metric === "cost" ? (item.subscriptionValues?.[index] ?? 0) : 0,
      weekRuns: item.weekRuns[index] ?? 0,
    }))
    .filter((item) => item.value > 0 || item.sub > 0 || (metric === "cost" && item.weekRuns > 0))
    .sort((a, b) => b.value + b.sub - (a.value + a.sub) || b.weekRuns - a.weekRuns);
  const paid = entries.reduce((sum, item) => sum + item.value, 0);
  const sub = entries.reduce((sum, item) => sum + item.sub, 0);
  const total = paid + sub;
  const runs = series.reduce((sum, item) => sum + (item.weekRuns[index] ?? 0), 0);

  return (
    <div className="insights-tooltip">
      <p className="insights-tooltip__title">
        {weekTitle(week, index === weeks.length - 1)}
      </p>
      <p className="insights-tooltip__total mono">
        {sub > 0 ? (
          <CostSplit apiKey={paid} subscription={sub} />
        ) : total > 0
          ? formatValue(total, metric)
          : metric === "cost"
            ? t("spendChart.tooltip.noReportedCost")
            : t("spendChart.tooltip.noUsage")}
        <span>{t("spendChart.runs", { count: runs })}</span>
      </p>
      {entries.length ? (
        <ul className="insights-tooltip__rows">
          {entries.map((item) => (
            <li key={item.key}>
              <span
                className="insights-tooltip__swatch"
                style={{ background: item.color }}
                aria-hidden="true"
              />
              <span className="insights-tooltip__name">{item.name}</span>
              <span className="mono">
                {item.sub > 0 ? (
                  <CostSplit apiKey={item.value} subscription={item.sub} color={item.color} />
                ) : item.value > 0 ? (
                  formatValue(item.value, metric)
                ) : metric === "cost" ? (
                  t("spendChart.noCost")
                ) : (
                  formatNumber(0)
                )}
              </span>
              <span className="insights-tooltip__runs">{t("spendChart.runs", { count: item.weekRuns })}</span>
            </li>
          ))}
        </ul>
      ) : (
        <p className="insights-tooltip__empty">{t("spendChart.tooltip.emptyWeek")}</p>
      )}
    </div>
  );
}

/**
 * A stacked weekly bar chart for the spend sections. Colour names the agent or
 * project, as on its avatar; the legend repeats the whole-window total and the
 * table view keeps every number. No animation, like the rest of Insights.
 */
export function SpendChart({
  weeks,
  series,
  metric,
  dimension,
}: {
  weeks: InsightWeek[];
  series: SpendChartSeries[];
  metric: SpendMetric;
  /** "agent" or "project", for the chart's accessible description. */
  dimension: "agent" | "project";
}): ReactNode {
  const prepared = useMemo(() => prepareSeries(series, weeks.length), [series, weeks.length]);
  const hasUsage = prepared.some((row) => row.total > 0);
  // Hatched subscription parts, cost only: one SVG pattern per series colour.
  const hatched = metric === "cost" ? prepared.filter((row) => row.subscription > 0) : [];
  const patternBase = `spend-hatch-${useId().replace(/[^A-Za-z0-9_-]/g, "")}`;
  const paidTotal = prepared.reduce((sum, row) => sum + row.paid, 0);
  const subscriptionTotal = hatched.reduce((sum, row) => sum + row.subscription, 0);
  const data = useMemo(
    () =>
      weeks.map((week, index) => {
        const row: Record<string, string | number> = { week: week.label, index };
        for (const item of prepared) {
          row[seriesKey(item.key)] = item.values[index] ?? 0;
          row[subscriptionKey(item.key)] = item.subscriptionValues?.[index] ?? 0;
        }
        return row;
      }),
    [prepared, weeks],
  );

  const description = t("spendChart.description", {
    metric,
    dimension,
    split: hatched.length > 0 ? "yes" : "no",
    totals: formatList(
      prepared.map((row) => t("spendChart.seriesTotal", { name: row.name, total: formatSeriesTotal(row, metric) })),
      { type: "unit", style: "short" },
    ),
  });

  if (!hasUsage) {
    return (
      <p className="section__empty">
        {metric === "cost" ? t("spendChart.empty.cost") : t("spendChart.empty.output")}
      </p>
    );
  }

  return (
    <div className="insights-chart-panel">
      <div className="insights-chart-panel__plot" role="img" aria-label={description}>
        <ResponsiveContainer width="100%" height="100%">
          <BarChart
            data={data}
            margin={{ top: 8, right: 8, bottom: 0, left: 0 }}
            barCategoryGap="24%"
          >
            {hatched.length > 0 ? (
              <defs>
                {hatched.map((row, index) => (
                  <pattern
                    key={row.key}
                    id={`${patternBase}-${index}`}
                    patternUnits="userSpaceOnUse"
                    width={6}
                    height={6}
                    patternTransform="rotate(45)"
                  >
                    <rect width={6} height={6} fill={row.color} fillOpacity={0.22} />
                    <rect width={2.5} height={6} fill={row.color} />
                  </pattern>
                ))}
              </defs>
            ) : null}
            <CartesianGrid
              vertical={false}
              stroke="var(--border-soft)"
              strokeDasharray="3 3"
            />
            <XAxis
              dataKey="week"
              tickFormatter={(value: string) => {
                const week = weeks.find((item) => item.label === value);
                return week ? weekShort(week) : value;
              }}
              interval="preserveStartEnd"
              minTickGap={18}
              tickMargin={7}
              tick={{ fill: "var(--faint)", fontSize: 11, fontFamily: "var(--font-mono)" }}
              axisLine={{ stroke: "var(--border)" }}
              tickLine={false}
            />
            <YAxis
              tickFormatter={(value: number) => formatAxis(value, metric)}
              tickCount={4}
              width={54}
              tickMargin={6}
              tick={{ fill: "var(--faint)", fontSize: 11, fontFamily: "var(--font-mono)" }}
              axisLine={false}
              tickLine={false}
            />
            <Tooltip
              content={(props) => (
                <SpendTooltip
                  {...props}
                  weeks={weeks}
                  series={prepared}
                  metric={metric}
                />
              )}
              cursor={{ fill: "var(--panel-hover)", opacity: 0.45 }}
              isAnimationActive={false}
            />
            {prepared.map((row) => (
              <Bar
                key={row.key}
                dataKey={seriesKey(row.key)}
                name={row.name}
                stackId="spend"
                fill={row.color}
                stroke="var(--panel)"
                strokeWidth={1}
                isAnimationActive={false}
              />
            ))}
            {/* Subscription work stacks above every API-key bar, so the
                solid part of a column is what was billed per token. */}
            {hatched.map((row, index) => (
              <Bar
                key={subscriptionKey(row.key)}
                dataKey={subscriptionKey(row.key)}
                name={t("spendChart.subscriptionSeries", { name: row.name })}
                stackId="spend"
                fill={`url(#${patternBase}-${index})`}
                stroke="var(--panel)"
                strokeWidth={1}
                isAnimationActive={false}
              />
            ))}
          </BarChart>
        </ResponsiveContainer>
      </div>
      {hatched.length > 0 ? (
        <p className="insights-split-key">
          <span className="insights-split-key__item">
            <span className="insights-split-key__solid" aria-hidden="true" />
            <span>{t("spendChart.key.apiKey")}</span>
            <span className="mono">{formatCost(paidTotal)}</span>
          </span>
          <span className="insights-split-key__item">
            <HatchSwatch />
            <span>{t("spendChart.key.subscription")}</span>
            <span className="mono">{formatCost(subscriptionTotal)}</span>
          </span>
        </p>
      ) : null}
      <ul className="insights-series">
        {prepared.map((row) => (
          <li className="insights-series__item" key={row.key}>
            <span
              className="insights-series__swatch"
              style={{ background: row.color }}
              aria-hidden="true"
            />
            <span className="insights-series__name" title={row.name}>
              {row.name}
            </span>
            <span className="insights-series__value mono">
              {hasSplit(row, metric) ? (
                <CostSplit apiKey={row.paid} subscription={row.subscription} color={row.color} />
              ) : (
                formatSeriesTotal(row, metric)
              )}
            </span>
            <span className="insights-series__runs">
              {t("spendChart.runs", { count: row.runs })}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}
