import type { QueueHold, Task, TaskStatus } from "./api";
import { formatLocale, t, type MessageKey } from "../i18n";
import { numberMarks, withNumberMarks, type NumberMarks } from "../i18n/locale";

/*
 * Numbers, dates, durations and money follow the format locale (i18n/locale.ts):
 * the UI's language in the browser's region. Every Intl formatter here is
 * built once per option set and reused; a table of costs formats hundreds of
 * cells per render.
 */

const numberFormats = new Map<string, Intl.NumberFormat>();
const dateFormats = new Map<string, Intl.DateTimeFormat>();
const listFormats = new Map<string, Intl.ListFormat>();
let relativeFormat: Intl.RelativeTimeFormat | undefined;

function numberFormat(options: Intl.NumberFormatOptions = {}): Intl.NumberFormat {
  const key = JSON.stringify(options);
  let format = numberFormats.get(key);
  if (!format) {
    format = new Intl.NumberFormat(formatLocale(), options);
    numberFormats.set(key, format);
  }
  return format;
}

function dateFormat(options: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
  const key = JSON.stringify(options);
  let format = dateFormats.get(key);
  if (!format) {
    format = new Intl.DateTimeFormat(formatLocale(), options);
    dateFormats.set(key, format);
  }
  return format;
}

/** "5m ago" in English: one amount of one unit, past or future. */
function relative(): Intl.RelativeTimeFormat {
  relativeFormat ??= new Intl.RelativeTimeFormat(formatLocale(), { numeric: "always", style: "narrow" });
  return relativeFormat;
}

/** A number in the format locale: 1,234.5 or 1.234,5. */
export function formatNumber(value: number, options?: Intl.NumberFormatOptions): string {
  if (value === undefined || value === null || Number.isNaN(value)) return "—";
  return numberFormat(options).format(value);
}

/** The marks plain numbers and costs are written with: "." and "," in en-US, "," and "." in nl-NL. */
export function localNumberMarks(): NumberMarks {
  return numberMarks(numberFormat());
}

/** A whole percentage, given from 0 to 100: "82%", "82 %". */
export function formatPercent(percent: number): string {
  if (percent === undefined || percent === null || Number.isNaN(percent)) return "—";
  return numberFormat({ style: "percent", maximumFractionDigits: 0 }).format(percent / 100);
}

/** A share of a whole as a rounded percentage; "<1%" for a sliver, "—" for no whole. */
export function formatShare(part: number, whole: number): string {
  if (whole <= 0) return "—";
  const share = part / whole;
  if (share > 0 && share < 0.01) return t("format.share.belowOne", { percent: formatPercent(1) });
  return formatPercent(share * 100);
}

/** A date or time in the format locale; "—" for no value or an unreadable one. */
export function formatDate(
  value: string | number | Date | undefined,
  options: Intl.DateTimeFormatOptions,
): string {
  if (value === undefined || value === "") return "—";
  const timestamp = typeof value === "string" ? Date.parse(value) : Number(value);
  if (Number.isNaN(timestamp)) return "—";
  try {
    return dateFormat(options).format(timestamp);
  } catch {
    return "—"; // An unknown timeZone in options.
  }
}

/** "12 Dec" or "Dec 12": a day without its year. */
export function formatDayMonth(value: string | number | Date | undefined): string {
  return formatDate(value, { day: "numeric", month: "short" });
}

/** Two calendar days (YYYY-MM-DD, both included) as one short range: "Dec 15 – 21, 2026". */
export function formatDayRange(from: string, to: string): string {
  const lo = Date.parse(`${from}T12:00:00Z`);
  const hi = Date.parse(`${to}T12:00:00Z`);
  if (Number.isNaN(lo) || Number.isNaN(hi)) return "—";
  const format = dateFormat({ day: "numeric", month: "short", year: "numeric", timeZone: "UTC" });
  return lo === hi ? format.format(lo) : format.formatRange(Math.min(lo, hi), Math.max(lo, hi));
}

/** Items joined as the locale lists them: "a, b and c" (conjunction) or "a, b, c" (unit). */
export function formatList(items: readonly string[], options: Intl.ListFormatOptions = {}): string {
  const key = JSON.stringify(options);
  let format = listFormats.get(key);
  if (!format) {
    format = new Intl.ListFormat(formatLocale(), options);
    listFormats.set(key, format);
  }
  return format.format(items);
}

type DurationUnit = "second" | "minute" | "hour" | "day";

/** "1h 20m": each part in the locale's narrow unit, joined as it joins units. */
function durationParts(parts: [number, DurationUnit][]): string {
  return formatList(
    parts.map(([value, unit]) => numberFormat({ style: "unit", unit, unitDisplay: "narrow" }).format(value)),
    { type: "unit", style: "narrow" },
  );
}

/** The largest one or two units of a duration in seconds: 42s, 12m, 1h 20m, 2d 3h. */
function durationLabel(totalSeconds: number): string {
  const seconds = Math.max(0, Math.floor(totalSeconds));
  if (seconds < 60) return durationParts([[seconds, "second"]]);
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return durationParts([[minutes, "minute"]]);
  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    return durationParts(minutes % 60 ? [[hours, "hour"], [minutes % 60, "minute"]] : [[hours, "hour"]]);
  }
  const days = Math.floor(hours / 24);
  return durationParts(hours % 24 ? [[days, "day"], [hours % 24, "hour"]] : [[days, "day"]]);
}

const ANSI_PATTERN =
  // eslint-disable-next-line no-control-regex
  /[\u001B\u009B][[\]()#;?]*(?:(?:(?:[a-zA-Z\d]*(?:;[-a-zA-Z\d/#&.:=?%@~_]+)*)?\u0007)|(?:(?:\d{1,4}(?:[;:]\d{0,4})*)?[\dA-PR-TZcf-nq-uy=><~]))/g;

export function stripAnsi(input: string): string {
  return input.replace(ANSI_PATTERN, "");
}

const HOME_PATTERN = /^\/(?:home|Users)\/[^/]+/;

export function shortPath(path: string): string {
  return path.replace(HOME_PATTERN, "~");
}

export function basename(path: string): string {
  const cleaned = path.replace(/\/+$/, "");
  const index = cleaned.lastIndexOf("/");
  return index >= 0 ? cleaned.slice(index + 1) : cleaned;
}

/** Compact form of a generated id, e.g. tsk_…7F for chips. */
export function shortId(id: string | undefined, length = 8): string {
  if (!id) return "—";
  const tail = id.slice(-length);
  return `…${tail}`;
}

export function formatElapsed(
  startIso: string | undefined,
  endIsoOrNow: string | number | undefined,
  maybeNow?: number,
): string {
  if (!startIso) return "—";
  const start = Date.parse(startIso);
  if (Number.isNaN(start)) return "—";
  let end: number;
  if (typeof endIsoOrNow === "number") end = endIsoOrNow;
  else if (typeof endIsoOrNow === "string") {
    const parsed = Date.parse(endIsoOrNow);
    end = Number.isNaN(parsed) ? Date.now() : parsed;
  } else {
    end = maybeNow ?? Date.now();
  }
  const seconds = Math.max(0, Math.floor((end - start) / 1000));
  const h = Math.floor(seconds / 3600);
  const m = Math.floor((seconds % 3600) / 60);
  const s = seconds % 60;
  if (h >= 24) {
    return t("format.elapsed.days", { days: Math.floor(h / 24), hours: String(h % 24).padStart(2, "0") });
  }
  if (h > 0) return `${h}:${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}`;
  return `${String(m).padStart(2, "0")}:${String(s).padStart(2, "0")}`;
}

export function formatRelative(iso: string | undefined, now = Date.now()): string {
  if (!iso) return "—";
  const timestamp = Date.parse(iso);
  if (Number.isNaN(timestamp)) return "—";
  const delta = Math.max(0, now - timestamp);
  const seconds = Math.floor(delta / 1000);
  if (seconds < 10) return t("format.relative.justNow");
  if (seconds < 60) return relative().format(-seconds, "second");
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return relative().format(-minutes, "minute");
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return relative().format(-hours, "hour");
  const days = Math.floor(hours / 24);
  if (days < 7) return relative().format(-days, "day");
  return formatDayMonth(timestamp);
}

export function formatClock(iso: string | undefined): string {
  return formatDate(iso, { hour: "2-digit", minute: "2-digit" });
}

export function formatDateTime(iso: string | undefined): string {
  return formatDate(iso, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
}

/**
 * A reset time in local time, as short as stays unambiguous: "14:00" today,
 * "Thu 14:00" within the week, "Nov 28, 14:00" beyond.
 */
export function formatResetTime(iso: string | undefined, now = Date.now()): string {
  if (!iso) return "—";
  const timestamp = Date.parse(iso);
  if (Number.isNaN(timestamp)) return "—";
  const at = new Date(timestamp);
  const today = new Date(now);
  if (at.toDateString() === today.toDateString()) return formatClock(iso);
  if (timestamp > now && timestamp - now < 6 * 24 * 60 * 60 * 1000) {
    return formatDate(timestamp, { weekday: "short", hour: "2-digit", minute: "2-digit" });
  }
  return formatDateTime(iso);
}

/**
 * The plan a queue hold names: "ChatGPT", "OpenCode Go", "Mistral",
 * "Google Gemini", "Claude" or "Claude · cacct_…".
 */
export function queueHoldAccount(hold: QueueHold): string {
  if (hold.kind === "codex") return "ChatGPT";
  if (hold.kind === "opencode") {
    if (!hold.account || hold.account === "opencode-go") return "OpenCode Go";
    if (hold.account === "mistral") return "Mistral";
    if (hold.account === "google") return "Google Gemini";
  }
  if (hold.kind === "agy" && !hold.account) return "Antigravity CLI";
  const kind = agentLabel(hold.kind);
  return hold.account && hold.account !== "default" ? `${kind} · ${hold.account}` : kind;
}

/** One line for a held queued task: "Waiting for reset at 14:00". */
export function queueHoldLabel(hold: QueueHold, now = Date.now()): string {
  switch (queueHoldReason(hold, now)) {
    case "agentRestricted":
      return t("format.queueHold.agentRestricted");
    case "projectBudget":
      return t("format.queueHold.projectBudget");
    case "platformBudget":
      return t("format.queueHold.platformBudget");
    case "automationBudget":
      return t("format.queueHold.automationBudget");
    case "memoryPressure":
      return t("format.queueHold.memoryPressure");
    case "waitingForUsage":
      return t("format.queueHold.waitingForUsage");
    case "resetPassed":
      return t("format.queueHold.resetPassed");
    case "waitingForReset":
      return t("format.queueHold.waitingForReset", { time: formatResetTime(hold.resets_at ?? "", now) });
  }
}

/** Why the queue holds a task, as a keyword a message can select on. */
export function queueHoldReason(
  hold: QueueHold,
  now = Date.now(),
):
  | "agentRestricted"
  | "projectBudget"
  | "platformBudget"
  | "automationBudget"
  | "memoryPressure"
  | "waitingForUsage"
  | "resetPassed"
  | "waitingForReset" {
  switch (hold.reason) {
    case "project_agent_restricted":
      return "agentRestricted";
    case "project_budget_reached":
      return "projectBudget";
    case "platform_budget_reached":
      return "platformBudget";
    case "automation_budget_reached":
      return "automationBudget";
    case "memory_pressure":
      return "memoryPressure";
  }
  if (!hold.resets_at) return "waitingForUsage";
  if (Date.parse(hold.resets_at) <= now) return "resetPassed";
  return "waitingForReset";
}

/**
 * Where a hold applies when it is not this server's own: one remote runner
 * (by name when known), or every runner of the task's pool.
 */
export function queueHoldPlace(
  hold: QueueHold,
  runnerName?: string,
): { where: "runner" | "pool"; runner: string } | null {
  if (hold.runner) return { where: "runner", runner: runnerName || hold.runner };
  if (hold.pool) return { where: "pool", runner: "" };
  return null;
}

/** A hold's line with the runner it applies on: "Waiting for reset at 14:00 on runner gpu-box". */
export function withQueueHoldPlace(label: string, hold: QueueHold, runnerName?: string): string {
  const place = queueHoldPlace(hold, runnerName);
  return place ? t("format.queueHold.on", { label, ...place }) : label;
}

/** The longer explanation for a tooltip or dialog; runnerName names hold.runner. */
export function queueHoldDetail(hold: QueueHold, runnerName?: string): string {
  if (hold.message) return hold.message;
  const values = {
    who: hold.kind === "claude" && (!hold.account || hold.account === "default") ? "defaultClaude" : "account",
    account: queueHoldAccount(hold),
    limit: hold.window ? "named" : "none",
    window: hold.window ?? "",
  };
  const place = queueHoldPlace(hold, runnerName);
  if (place) {
    return hold.resets_at
      ? t("format.queueHold.detailRunnerUntil", { ...values, ...place, time: formatDateTime(hold.resets_at) })
      : t("format.queueHold.detailRunner", { ...values, ...place });
  }
  return hold.resets_at
    ? t("format.queueHold.detailUntil", { ...values, time: formatDateTime(hold.resets_at) })
    : t("format.queueHold.detail", values);
}

const STATUS_LABELS: Record<TaskStatus, MessageKey> = {
  queued: "format.status.queued",
  starting: "format.status.starting",
  running: "format.status.running",
  needs_input: "format.status.needsInput",
  review: "format.status.review",
  waiting: "format.status.waiting",
  done: "format.status.done",
  failed: "format.status.failed",
  stopped: "format.status.stopped",
};

/** A task status as people read it; a status this build does not know shows as it is. */
export function statusLabel(status: TaskStatus | string): string {
  const key = Object.hasOwn(STATUS_LABELS, status) ? STATUS_LABELS[status as TaskStatus] : undefined;
  return key ? t(key) : status.replace(/_/g, " ");
}

const STATUS_HINTS: Record<TaskStatus, MessageKey> = {
  queued: "format.statusHint.queued",
  starting: "format.statusHint.starting",
  running: "format.statusHint.running",
  needs_input: "format.statusHint.needsInput",
  waiting: "format.statusHint.waiting",
  review: "format.statusHint.review",
  done: "format.statusHint.done",
  failed: "format.statusHint.failed",
  stopped: "format.statusHint.stopped",
};

/**
 * What a task status means, in a sentence: the status pill's tooltip. The
 * glossary (docs/glossary.md, "Task status") says the same at more length.
 */
export function statusHint(status: TaskStatus | string): string | undefined {
  const key = Object.hasOwn(STATUS_HINTS, status) ? STATUS_HINTS[status as TaskStatus] : undefined;
  return key ? t(key) : undefined;
}

/** The noun for one background job kind. */
export function backgroundKindLabel(kind: string): string {
  switch (kind) {
    case "shell":
      return t("format.background.shell");
    case "monitor":
      return t("format.background.monitor");
    case "agent":
      return t("format.background.agent");
    default:
      return kind.charAt(0).toUpperCase() + kind.slice(1);
  }
}

/**
 * One line naming what a waiting task waits on: the first job's command (or
 * description), plus how many more there are.
 */
export function backgroundSummary(
  jobs: { kind: string; command?: string; description?: string }[] | undefined,
): string {
  if (!jobs?.length) return "";
  const first = jobs[0];
  const what =
    first.command?.split("\n")[0].trim() ||
    first.description?.trim() ||
    t("format.background.unnamed", { kind: first.kind });
  const more = jobs.length - 1;
  return more > 0 ? t("format.background.summaryMore", { what, more }) : what;
}

export function agentLabel(kind: string): string {
  const labels: Record<string, string> = {
    claude: "Claude",
    codex: "Codex",
    opencode: "OpenCode",
    agy: "Antigravity",
  };
  return labels[kind] ?? kind.charAt(0).toUpperCase() + kind.slice(1);
}

export function elapsedForTask(task: Pick<Task, "created_at" | "run" | "finished_at">, now = Date.now()): string {
  return formatElapsed(task.run?.started_at ?? task.created_at, task.finished_at, now);
}

export function prettyJson(input: string): string {
  try {
    const parsed: unknown = JSON.parse(input);
    return JSON.stringify(parsed, null, 2);
  } catch {
    return input;
  }
}

export function tryParseJson(input: string): unknown {
  try {
    return JSON.parse(input) as unknown;
  } catch {
    return undefined;
  }
}

export function truncate(input: string, max: number): string {
  if (input.length <= max) return input;
  return `${input.slice(0, Math.max(0, max - 1)).trimEnd()}…`;
}

export function oneLine(input: string, max = 160): string {
  const cleaned = stripAnsi(input)
    .replace(/```[\s\S]*?```/g, (block) => block.replace(/```\w*/g, ""))
    .replace(/[#>*_`]/g, "")
    .replace(/\s+/g, " ")
    .trim();
  return truncate(cleaned, max);
}

export function titleFromPrompt(prompt: string): string {
  const firstLine = prompt
    .split("\n")
    .map((line) => line.trim())
    .find(Boolean);
  if (!firstLine) return t("format.untitledTask");
  const cleaned = firstLine
    .replace(/^#+\s*/, "")
    .replace(/^[-*]\s*/, "")
    .replace(/[`*_]/g, "")
    .trim();
  return truncate(cleaned, 72) || t("format.untitledTask");
}


/**
 * A segment's label with the count it filters to: "Open · 3". Astryx's
 * SegmentedControlItem takes its label as one string, so the count joins the
 * name after the panel's separator dot instead of sitting in its own mono
 * cell. Tabs keep their counts as `endContent`.
 */
export function segmentLabel(name: string, count: number): string {
  return `${name} · ${formatNumber(count)}`;
}

/** Compact token count for headers: 948, 12.4K, 1.2M (12,4K in a comma-decimal region). */
export function formatTokenCount(value: number | undefined): string {
  if (value === undefined || value === null || Number.isNaN(value)) return "—";
  return numberFormat({ notation: "compact", maximumFractionDigits: 1 }).format(value);
}

/**
 * The currency every cost is in. The server records costs in US dollars
 * (`cost_usd`, `*_cents`), whatever the browser's region; only how the amount
 * is written follows the locale.
 */
export const COST_CURRENCY = "USD";

/** An amount in the marks of the locale's plain numbers (see withNumberMarks). */
function money(format: Intl.NumberFormat, value: number): string {
  return withNumberMarks(format, numberFormat(), value);
}

function costFormat(fractionDigits: number): Intl.NumberFormat {
  return numberFormat({
    style: "currency",
    currency: COST_CURRENCY,
    currencyDisplay: "narrowSymbol",
    minimumFractionDigits: fractionDigits,
    maximumFractionDigits: fractionDigits,
  });
}

/** A cost to the cent, or to four places below a cent: $1,234.50, $0.0042, 1.234,50 $. */
export function formatCost(value: number | undefined): string {
  if (value === undefined || value === null || Number.isNaN(value)) return "—";
  return money(costFormat(value > 0 && value < 0.01 ? 4 : 2), value);
}

/** A cost short enough for a chart axis: $0, $0.40, $12, $1.2K. */
export function formatCostCompact(value: number): string {
  if (value <= 0) return money(costFormat(0), 0);
  if (value < 1) return money(costFormat(2), value);
  if (value < 1000) return money(costFormat(0), Math.round(value));
  const compact = numberFormat({
    style: "currency",
    currency: COST_CURRENCY,
    currencyDisplay: "narrowSymbol",
    notation: "compact",
    maximumFractionDigits: 1,
  });
  return money(compact, value);
}

/** Whole seconds between two instants; undefined when the start is unknown. */
export function secondsBetween(
  startIso: string | undefined,
  endIsoOrNow: string | number | undefined,
  now = Date.now(),
): number | undefined {
  if (!startIso) return undefined;
  const start = Date.parse(startIso);
  if (Number.isNaN(start)) return undefined;
  let end: number;
  if (typeof endIsoOrNow === "number") end = endIsoOrNow;
  else if (typeof endIsoOrNow === "string") {
    const parsed = Date.parse(endIsoOrNow);
    end = Number.isNaN(parsed) ? now : parsed;
  } else {
    end = now;
  }
  return Math.max(0, Math.floor((end - start) / 1000));
}

/** Compact human duration: 42s, 12m, 1h 20m, 2d 3h. */
export function formatDurationSeconds(value: number | undefined): string {
  if (value === undefined || value === null || Number.isNaN(value)) return "—";
  return durationLabel(value);
}

/** Duration of the task's latest run; absent before the first run. */
export function taskRunDurationSeconds(
  task: {
    status: TaskStatus;
    run?: { started_at: string; ended_at?: string; last_activity_at: string };
  },
  now = Date.now(),
): number | undefined {
  if (!task.run) return undefined;
  const settled = ["done", "failed", "stopped"].includes(task.status);
  const end = task.run.ended_at ?? (settled ? task.run.last_activity_at : now);
  return secondsBetween(task.run.started_at, end, now);
}

/** Future-facing relative time for schedules: in 12m, in 3h, due now. */
export function formatCountdown(iso: string | undefined, now = Date.now()): string {
  if (!iso) return t("format.countdown.due");
  const timestamp = Date.parse(iso);
  if (Number.isNaN(timestamp)) return t("format.countdown.due");
  const delta = timestamp - now;
  if (delta <= 0) return t("format.countdown.due");
  const seconds = Math.floor(delta / 1000);
  if (seconds < 60) return t("format.countdown.underMinute", { duration: durationParts([[1, "minute"]]) });
  if (seconds < 7 * 24 * 60 * 60) return t("format.countdown.in", { duration: durationLabel(seconds) });
  return formatDayMonth(timestamp);
}

/** "15m", "6h": one amount of one unit, narrow, as a schedule's period. */
function narrowUnit(value: number, unit: DurationUnit | "week"): string {
  return numberFormat({ style: "unit", unit, unitDisplay: "narrow" }).format(value);
}

/** Human cadence for a schedule interval: "Hourly", "Every 15m", "Every 2d". */
export function scheduleIntervalLabel(minutes: number): string {
  if (!Number.isFinite(minutes) || minutes < 1) return t("format.schedule.everyMinute");
  if (minutes === 60) return t("format.schedule.hourly");
  if (minutes === 1440) return t("format.schedule.daily");
  if (minutes === 10080) return t("format.schedule.weekly");
  const period =
    minutes % 10080 === 0
      ? narrowUnit(minutes / 10080, "week")
      : minutes % 1440 === 0
        ? narrowUnit(minutes / 1440, "day")
        : minutes % 60 === 0
          ? narrowUnit(minutes / 60, "hour")
          : narrowUnit(minutes, "minute");
  return t("format.schedule.every", { period });
}

const WEEKDAY_ORDER = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"] as const;

/** A weekday's short name in the format locale: "Mon", "ma", "Mo.". */
function weekdayShort(day: (typeof WEEKDAY_ORDER)[number]): string {
  // 1 January 2024 was a Monday; read in UTC, it stays one in every zone.
  const monday = Date.UTC(2024, 0, 1);
  return formatDate(monday + WEEKDAY_ORDER.indexOf(day) * 86_400_000, { weekday: "short", timeZone: "UTC" });
}

/** "Daily", "Weekdays", "Weekends" or "Mon, Wed, Fri" for a calendar's days. */
export function scheduleWeekdaysLabel(days: readonly string[] | undefined): string {
  const set = new Set(days && days.length ? days : WEEKDAY_ORDER);
  const ordered = WEEKDAY_ORDER.filter((day) => set.has(day));
  if (ordered.length === 7) return t("format.schedule.daily");
  if (ordered.length === 5 && !set.has("sat") && !set.has("sun")) return t("format.schedule.weekdays");
  if (ordered.length === 2 && set.has("sat") && set.has("sun")) return t("format.schedule.weekends");
  return formatList(ordered.map(weekdayShort), { type: "unit", style: "short" });
}

/** "09:00", "09:00, 14:30" or "09:00, 12:00, 15:00 +2" for a calendar's times. */
export function scheduleTimesLabel(times: readonly string[] | undefined): string {
  const list = times ?? [];
  const shown = formatList(list.slice(0, 3), { type: "unit", style: "short" });
  if (list.length <= 3) return shown;
  return t("format.schedule.timesMore", { times: shown, more: list.length - 3 });
}

/** The browser's IANA zone, or "" when the runtime does not say. */
export function browserTimeZone(): string {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone ?? "";
  } catch {
    return "";
  }
}

/** Human cadence for any schedule: "Hourly", "Weekdays at 09:00". */
export function scheduleCadenceLabel(schedule: {
  kind?: string;
  interval_minutes: number;
  times?: readonly string[];
  weekdays?: readonly string[];
}): string {
  if (schedule.kind !== "calendar") return scheduleIntervalLabel(schedule.interval_minutes);
  return t("format.schedule.calendar", {
    days: scheduleWeekdaysLabel(schedule.weekdays),
    times: scheduleTimesLabel(schedule.times),
  });
}

/**
 * The calendar zone worth showing next to a cadence: the schedule's own zone
 * when it differs from the viewer's, else "".
 */
export function scheduleZoneNote(schedule: { kind?: string; timezone?: string }): string {
  if (schedule.kind !== "calendar" || !schedule.timezone) return "";
  return schedule.timezone === browserTimeZone() ? "" : schedule.timezone;
}

/** A run time in the viewer's zone with its weekday: "Mon 24 Nov, 09:00". */
export function formatRunTime(iso: string): string {
  return formatDate(iso, {
    weekday: "short",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
}

/** A run time's wall clock in another zone: "Tue 03:00". "" when unknown. */
export function formatRunTimeIn(iso: string, timeZone: string): string {
  if (Number.isNaN(Date.parse(iso)) || !timeZone) return "";
  const formatted = formatDate(iso, { weekday: "short", hour: "2-digit", minute: "2-digit", timeZone });
  return formatted === "—" ? "" : formatted;
}

export function repoName(path: string): string {
  return basename(path) || path;
}
