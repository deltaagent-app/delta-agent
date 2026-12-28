import { type ComponentProps, type CSSProperties, type ReactNode } from "react";
import type { InsightSpend, InsightWeek } from "../lib/api";
import { formatCost, formatDayMonth, formatShare, formatTokenCount } from "../lib/format";
import { t } from "../i18n";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@astryxdesign/core/SegmentedControl";
import {
  Table,
  TableHeaderCell,
} from "@astryxdesign/core/Table";
import { Icon } from "./Icon";

/** Shared chart and table parts for the project and cross-project insights. */

export type InsightView = "chart" | "table";
export type SpendMetric = "output" | "cost";

export function percent(part: number, whole: number): string {
  return formatShare(part, whole);
}

/** "W48", the week without its year. */
export function weekShort(week: InsightWeek): string {
  const index = week.label.indexOf("W");
  return index >= 0 ? t("insights.week.short", { week: week.label.slice(index + 1) }) : week.label;
}

/** The week's Monday as a day and month: "24 Nov". */
export function weekDate(week: InsightWeek): string {
  const [year, month, day] = week.date.split("-").map(Number);
  return formatDayMonth(new Date(year, month - 1, day));
}

export function weekTitle(week: InsightWeek, current: boolean): string {
  const values = { label: week.label, date: weekDate(week) };
  return current ? t("insights.week.titleCurrent", values) : t("insights.week.title", values);
}

/** Which week labels an axis prints, so 26 weeks stay legible on a phone. */
export function axisStep(weeks: number): number {
  if (weeks > 13) return 4;
  if (weeks > 8) return 2;
  return 1;
}

/**
 * The solid part of a spend bar: output tokens, or the cost billed by API key
 * (and on accounts with no billing mode), which spend limits count.
 */
export function spendValue(spend: InsightSpend, metric: SpendMetric): number {
  return metric === "cost" ? spend.api_key_usd : spend.tokens.output_tokens;
}

/**
 * The hatched part of a cost bar: the list-price value of work on accounts
 * billed as a subscription, which costs nothing per token. Zero for tokens.
 */
export function subscriptionValue(spend: InsightSpend, metric: SpendMetric): number {
  return metric === "cost" ? spend.subscription_usd : 0;
}

export function formatSpend(spend: InsightSpend, metric: SpendMetric): string {
  if (metric === "cost") return spend.cost_reported_runs > 0 ? formatCost(spend.cost_usd) : "—";
  return formatTokenCount(spend.tokens.output_tokens);
}

/** A hatched swatch: subscription work, in a series colour or neutral. */
export function HatchSwatch({ color }: { color?: string }): ReactNode {
  return (
    <span
      className="insights-hatch"
      style={color ? ({ "--hatch-color": color } as CSSProperties) : undefined}
      aria-hidden="true"
    />
  );
}

/**
 * A cost split by billing: what was billed by API key, then, hatched, the
 * list-price value of subscription work. Each part shows only when it has an
 * amount, so plain API-key work reads as before. stacked puts the parts on two
 * lines, for a narrow table cell.
 */
export function CostSplit({
  apiKey,
  subscription,
  color,
  stacked,
}: {
  apiKey: number;
  subscription: number;
  color?: string;
  stacked?: boolean;
}): ReactNode {
  const showKey = apiKey > 0 || !(subscription > 0);
  return (
    <span className={`cost-split${stacked ? " cost-split--stacked" : ""}`}>
      {showKey ? <span className="cost-split__key">{formatCost(apiKey)}</span> : null}
      {subscription > 0 ? (
        <span className="cost-split__sub" title={t("insights.billing.subscriptionTitle")}>
          <HatchSwatch color={color} />
          <span className="sr-only">{t("insights.billing.subscriptionLabel")}</span>
          {formatCost(subscription)}
        </span>
      ) : null}
    </span>
  );
}

/**
 * A table cell's figure: output tokens, or a cost split by billing, on two
 * lines, when the period has subscription work.
 */
export function SpendFigure({ spend, metric }: { spend: InsightSpend; metric: SpendMetric }): ReactNode {
  if (metric !== "cost" || spend.cost_reported_runs === 0 || !(spend.subscription_usd > 0)) {
    return formatSpend(spend, metric);
  }
  return <CostSplit apiKey={spend.api_key_usd} subscription={spend.subscription_usd} stacked />;
}

/** Bar height as a share of the tallest bar, with a visible floor. */
export function barHeight(value: number, max: number): string {
  if (value <= 0 || max <= 0) return "0%";
  return `${Math.max(3, (value / max) * 100)}%`;
}

export function ViewToggle({
  view,
  onChange,
  label,
}: {
  view: InsightView;
  onChange: (view: InsightView) => void;
  label: string;
}): ReactNode {
  return (
    <SegmentedControl
      label={label}
      size="sm"
      value={view}
      onChange={(value) => onChange(value === "table" ? "table" : "chart")}
    >
      <SegmentedControlItem value="chart" label={t("insights.view.chart")} />
      <SegmentedControlItem value="table" label={t("insights.view.table")} />
    </SegmentedControl>
  );
}

export function Note({ children }: { children: ReactNode }): ReactNode {
  return (
    <p className="insights-note">
      <Icon name="info" size={14} />
      <span>{children}</span>
    </p>
  );
}

/**
 * A week or agent table on a plate. Astryx Table scrolls it sideways when
 * the columns outgrow the page; its scroll region takes `label` as its name
 * and joins the tab order while it overflows.
 */
export function InsightsTable({
  label,
  className,
  children,
}: {
  label: string;
  className: string;
  children: ReactNode;
}): ReactNode {
  return (
    <div className="insights-table-wrap">
      <Table className={className} density="compact" aria-label={label}>
        {children}
      </Table>
    </div>
  );
}

/**
 * Astryx's header cell with the <th> attributes its props leave out: spans
 * for the grouped wait columns, a title for a week's dates. It passes them
 * to the <th> it renders.
 */
export function HeadCell({
  colSpan,
  rowSpan,
  title,
  ...props
}: ComponentProps<typeof TableHeaderCell> & {
  colSpan?: number;
  rowSpan?: number;
  title?: string;
}): ReactNode {
  const th: Record<string, unknown> = { colSpan, rowSpan, title };
  return <TableHeaderCell {...props} {...th} />;
}

export function WeekAxis({ weeks }: { weeks: InsightWeek[] }): ReactNode {
  const step = axisStep(weeks.length);
  const last = weeks.length - 1;
  return (
    <div
      className="insights-axis"
      style={{ gridTemplateColumns: `repeat(${weeks.length}, minmax(0, 1fr))` }}
      aria-hidden="true"
    >
      {weeks.map((week, index) => (
        <span key={week.label} className="insights-axis__label" title={weekTitle(week, index === last)}>
          {(last - index) % step === 0 ? weekShort(week) : ""}
        </span>
      ))}
    </div>
  );
}
