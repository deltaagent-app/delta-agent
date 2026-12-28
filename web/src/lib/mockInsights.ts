/*
 * Mock-mode project insights (GET /api/projects/{id}/insights). The fixture
 * projects get a deterministic history that reads like a few months of real
 * use: atlas-api has three named agents and some unnamed Claude work, a
 * profile that was deleted since, three schedules plus one deleted one;
 * pulse-web has unnamed agents only, so the cross-project page has a second
 * row. Any other project gets the empty payload a new project answers with.
 * Numbers are keyed by how many weeks ago they happened, so the current week
 * does not change when the window widens from 8 to 26 weeks. Mara's account
 * moved to a subscription five weeks ago and Kai's runs on one throughout, so
 * the cost view has API-key spend and subscription work side by side.
 */
import type {
  AgentProfile,
  CrossProjectInsights,
  InsightAgent,
  InsightAgentCost,
  InsightAgentOutcome,
  InsightContext,
  InsightContextRun,
  InsightModelCost,
  InsightOutcome,
  InsightSchedule,
  InsightSpend,
  InsightTokens,
  InsightWaitStats,
  InsightWaitWeek,
  InsightWeek,
  ProjectInsights,
  ProjectSpend,
  RunContext,
  Schedule,
  TaskStatus,
} from "./api";
import { INSIGHTS_DEFAULT_WEEKS, INSIGHTS_MAX_WEEKS } from "./api";

export interface InsightsMockInput {
  projectId: string;
  /** Raw `weeks` query value; clamped like the server does. */
  weeks: string | null;
  /** True for a project that owns fixture history. */
  fixture: boolean;
  /** Skip the named and deleted-agent plans; pulse-web gets unnamed work only. */
  unnamedOnly?: boolean;
  /** The tasks of no project: a little API-key work an integration started. */
  unfiled?: boolean;
  profiles: AgentProfile[];
  schedules: Schedule[];
  taskStatus: (taskId: string) => TaskStatus | undefined;
  /** Tasks of the project the context section's runs link to, by agent kind. */
  contextTasks?: { id: string; title: string; kind: string }[];
  now?: Date;
}

const DAY_MS = 86_400_000;
/** The fixture project's first week, counted back from the current one. */
const HISTORY_WEEKS = 17;
const DELETED_PROFILE_ID = "prf_01JCM0Z9Y8X7W6V5T4S3R2Q1P0";

function clampWeeks(raw: string | null): number {
  const parsed = raw === null || raw.trim() === "" ? NaN : Number(raw);
  const weeks = Number.isInteger(parsed) ? parsed : INSIGHTS_DEFAULT_WEEKS;
  return Math.min(Math.max(weeks, 1), INSIGHTS_MAX_WEEKS);
}

/** Deterministic 0..1 noise for a (series, week) pair. */
function noise(series: number, weeksAgo: number): number {
  let x = (series * 374_761_393 + weeksAgo * 668_265_263) >>> 0;
  x = Math.imul(x ^ (x >>> 13), 1_274_126_177) >>> 0;
  return ((x ^ (x >>> 16)) >>> 0) / 4_294_967_296;
}

function mondayOf(date: Date): Date {
  const monday = new Date(date.getFullYear(), date.getMonth(), date.getDate());
  monday.setDate(monday.getDate() - ((monday.getDay() + 6) % 7));
  return monday;
}

function localDate(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
}

/** ISO week label: the week's Thursday decides the year and the number. */
function isoWeekLabel(monday: Date): string {
  const thursday = new Date(monday);
  thursday.setDate(monday.getDate() + 3);
  const year = thursday.getFullYear();
  const ordinal =
    (Date.UTC(year, thursday.getMonth(), thursday.getDate()) - Date.UTC(year, 0, 1)) / DAY_MS;
  return `${year}-W${String(Math.floor(ordinal / 7) + 1).padStart(2, "0")}`;
}

function zoneName(now: Date): string {
  try {
    const part = new Intl.DateTimeFormat(undefined, { timeZoneName: "short" })
      .formatToParts(now)
      .find((p) => p.type === "timeZoneName");
    return part?.value ?? "UTC";
  } catch {
    return "UTC";
  }
}

function emptyTokens(): InsightTokens {
  return {
    input_tokens: 0,
    output_tokens: 0,
    reasoning_tokens: 0,
    cache_read_tokens: 0,
    cache_write_tokens: 0,
  };
}

function emptySpend(): InsightSpend {
  return {
    runs: 0,
    cost_reported_runs: 0,
    cost_usd: 0,
    api_key_usd: 0,
    subscription_usd: 0,
    tokens: emptyTokens(),
  };
}

function emptyOutcome(): InsightOutcome {
  return { tasks: 0, done: 0, failed: 0, stopped: 0, open: 0, started: 0, runs: 0, retried: 0 };
}

function emptyWait(): InsightWaitStats {
  return { total_seconds: 0, count: 0, median_seconds: 0, p90_seconds: 0 };
}

function addSpend(into: InsightSpend, add: InsightSpend): void {
  into.runs += add.runs;
  into.cost_reported_runs += add.cost_reported_runs;
  into.cost_usd = Math.round((into.cost_usd + add.cost_usd) * 1e6) / 1e6;
  into.api_key_usd = Math.round((into.api_key_usd + add.api_key_usd) * 1e6) / 1e6;
  into.subscription_usd = Math.round((into.subscription_usd + add.subscription_usd) * 1e6) / 1e6;
  for (const key of Object.keys(into.tokens) as (keyof InsightTokens)[]) {
    into.tokens[key] += add.tokens[key];
  }
}

const OUTCOME_KEYS: (keyof InsightOutcome)[] = [
  "tasks",
  "done",
  "failed",
  "stopped",
  "open",
  "started",
  "runs",
  "retried",
];

/** Adds the counts only; an agent row's `agent` key is left alone. */
function addOutcome(into: InsightOutcome, add: InsightOutcome): void {
  for (const key of OUTCOME_KEYS) into[key] += add[key];
}

interface AgentPlan {
  key: string;
  series: number;
  kind: string;
  model: string;
  /** Runs in a full week at full activity. */
  runs: number;
  /** Weeks ago the agent was active: [newest, oldest]. */
  active: [number, number];
  failRate: number;
  stopRate: number;
  retryRate: number;
  /** Per run: output, input, cache read, cache write, reasoning tokens. */
  perRun: [number, number, number, number, number];
  /** Cost per run in USD when the agent reports one (OpenCode). */
  costPerRun?: number;
  /**
   * Weeks ago up to which the agent's account was billed as a subscription:
   * its cost in those weeks is list-price value, older weeks were API key.
   * Unset means API key throughout.
   */
  subscriptionSince?: number;
}

interface AgentWeek {
  spend: InsightSpend;
  outcome: InsightOutcome;
}

/** One agent's week: its runs, their usage and the outcome of its tasks. */
function agentWeek(plan: AgentPlan, weeksAgo: number, elapsed: number): AgentWeek {
  const spend = emptySpend();
  const outcome = emptyOutcome();
  if (weeksAgo < plan.active[0] || weeksAgo > plan.active[1]) return { spend, outcome };
  const ramp = Math.min(1, 0.45 + (HISTORY_WEEKS - weeksAgo) / 10);
  const n = (offset: number) => noise(plan.series * 7 + offset, weeksAgo);
  const tasks = Math.round(plan.runs * ramp * elapsed * (0.55 + 0.7 * n(1)) / 1.2);
  if (tasks === 0) return { spend, outcome };

  // Recent weeks still hold work in progress; older ones have settled.
  const openShare = weeksAgo === 0 ? 0.55 : weeksAgo === 1 ? 0.2 : weeksAgo === 2 ? 0.06 : 0;
  outcome.tasks = tasks;
  outcome.open = Math.round(tasks * openShare);
  const settled = tasks - outcome.open;
  outcome.failed = Math.min(settled, Math.round(settled * plan.failRate * (0.4 + 1.2 * n(2))));
  outcome.stopped = Math.min(
    settled - outcome.failed,
    Math.round(settled * plan.stopRate * (0.4 + 1.2 * n(3))),
  );
  outcome.done = settled - outcome.failed - outcome.stopped;
  outcome.started = tasks - (weeksAgo === 0 && tasks > 2 ? 1 : 0);
  outcome.retried = Math.min(
    outcome.started,
    Math.round(outcome.started * plan.retryRate * (0.4 + 1.2 * n(4))),
  );
  outcome.runs = outcome.started + outcome.retried + (outcome.retried > 2 ? 1 : 0);

  spend.runs = outcome.runs;
  const [output, input, cacheRead, cacheWrite, reasoning] = plan.perRun;
  const scale = (base: number, offset: number) =>
    Math.round(base * spend.runs * (0.7 + 0.6 * n(offset)));
  spend.tokens = {
    output_tokens: scale(output, 5),
    input_tokens: scale(input, 6),
    cache_read_tokens: scale(cacheRead, 7),
    cache_write_tokens: scale(cacheWrite, 8),
    reasoning_tokens: scale(reasoning, 9),
  };
  if (plan.costPerRun) {
    spend.cost_reported_runs = spend.runs;
    spend.cost_usd = Math.round(plan.costPerRun * spend.runs * (0.7 + 0.6 * n(10)) * 100) / 100;
    if (plan.subscriptionSince !== undefined && weeksAgo <= plan.subscriptionSince) {
      spend.subscription_usd = spend.cost_usd;
    } else {
      spend.api_key_usd = spend.cost_usd;
    }
  }
  return { spend, outcome };
}

/** Waits on the human in one week, scaled by how much work the week saw. */
function waitWeek(weeksAgo: number, outcome: InsightOutcome): InsightWaitWeek {
  if (outcome.tasks === 0) return { needs_input: emptyWait(), review: emptyWait() };
  const n = (offset: number) => noise(900 + offset, weeksAgo);
  const prompts = Math.round(outcome.runs * (1.2 + 0.9 * n(1)));
  const promptMedian = Math.round(150 + 240 * n(2));
  const promptP90 = Math.round(promptMedian * (5 + 4 * n(3)));
  const reviews = Math.round(outcome.tasks * (1.1 + 0.5 * n(4)));
  const reviewMedian = Math.round(1_800 + 4_200 * n(5));
  const reviewP90 = Math.round(26_000 + 34_000 * n(6));
  return {
    needs_input: {
      total_seconds: Math.round(prompts * (promptMedian * 0.6 + promptP90 * 0.22)),
      count: prompts,
      median_seconds: promptMedian,
      p90_seconds: promptP90,
    },
    review: {
      total_seconds: Math.round(reviews * (reviewMedian * 0.6 + reviewP90 * 0.14)),
      count: reviews,
      median_seconds: reviewMedian,
      p90_seconds: reviewP90,
    },
  };
}

/** Window statistics from weekly ones, weighting each week by its waits. */
function foldWait(weeks: InsightWaitStats[], open: number): InsightWaitStats {
  const out = emptyWait();
  let medians = 0;
  let p90 = 0;
  for (const week of weeks) {
    out.total_seconds += week.total_seconds;
    out.count += week.count;
    medians += week.median_seconds * week.count;
    p90 = Math.max(p90, week.p90_seconds);
  }
  if (out.count > 0) {
    out.median_seconds = Math.round(medians / out.count);
    out.p90_seconds = p90;
  }
  if (open > 0) out.open = open;
  return out;
}

interface SchedulePlan {
  id: string;
  name: string;
  enabled: boolean;
  deleted?: boolean;
  /** Occurrences per week while active, and the weeks-ago range. */
  perWeek: number;
  active: [number, number];
  failRate: number;
  skippedEvery?: number;
  createFailedAt?: number;
  lastTaskId?: string;
}

function scheduleRecord(
  plan: SchedulePlan,
  weeks: number,
  now: Date,
  taskStatus: (id: string) => TaskStatus | undefined,
): InsightSchedule | null {
  const record: InsightSchedule = {
    id: plan.id,
    name: plan.name,
    enabled: plan.enabled,
    ...emptyOutcome(),
    skipped: 0,
    create_failed: 0,
  };
  if (plan.deleted) record.deleted = true;
  for (let ago = plan.active[0]; ago <= plan.active[1] && ago < weeks; ago += 1) {
    const occurrences = ago === 0 ? Math.ceil(plan.perWeek / 2) : plan.perWeek;
    const skipped = plan.skippedEvery && ago % plan.skippedEvery === 1 ? 1 : 0;
    const failed = plan.createFailedAt === ago ? 1 : 0;
    const tasks = Math.max(0, occurrences - skipped - failed);
    const n = noise(500 + plan.perWeek, ago);
    const bad = Math.min(tasks, Math.round(tasks * plan.failRate * (0.5 + n)));
    const open = ago === 0 ? Math.min(1, tasks) : 0;
    record.tasks += tasks;
    record.failed += bad;
    record.open += open;
    record.done += tasks - bad - open;
    record.started += tasks;
    const retried = bad > 0 ? 1 : 0;
    record.retried += retried;
    record.runs += tasks + retried;
    record.skipped += skipped;
    record.create_failed += failed;
  }
  if (plan.deleted && record.tasks === 0) return null;
  const lastAgo = plan.active[0];
  const status = plan.lastTaskId ? taskStatus(plan.lastTaskId) : undefined;
  const at = new Date(now.getTime() - (lastAgo * 7 + 1) * DAY_MS + 3_600_000 * 2);
  record.last =
    plan.skippedEvery && lastAgo > 0
      ? { outcome: "skipped", at: at.toISOString() }
      : { outcome: status ?? "done", at: at.toISOString(), task_id: plan.lastTaskId };
  return record;
}

/**
 * The runs that stand out in the context section: long sessions, compactions
 * and cache rewrites. series names the agent plan that ran them; a plan the
 * project does not have drops its runs.
 */
const CONTEXT_FIXTURES: {
  ago: number;
  days: number;
  series: number;
  attempt: number;
  cost: number;
  context: RunContext;
}[] = [
  {
    ago: 0, days: 1, series: 1, attempt: 1, cost: 11.6,
    context: {
      calls: 214, start_tokens: 31_200, start_cached_tokens: 24_800, peak_tokens: 287_400,
      compactions: 3,
      compacted: [
        { before_tokens: 281_900, after_tokens: 21_400, trigger: "auto" },
        { before_tokens: 279_300, after_tokens: 24_100, trigger: "auto" },
        { before_tokens: 287_400, after_tokens: 22_800, trigger: "auto" },
      ],
      cache_rewrites: 4, cache_rewrite_tokens: 612_000,
    },
  },
  {
    ago: 0, days: 3, series: 2, attempt: 2, cost: 4.3,
    context: {
      calls: 96, start_tokens: 188_400, start_cached_tokens: 0, peak_tokens: 241_000,
      compactions: 1, compacted: [{ before_tokens: 241_000, after_tokens: 16_600 }],
      cache_rewrites: 2, cache_rewrite_tokens: 214_000,
    },
  },
  {
    ago: 1, days: 2, series: 1, attempt: 1, cost: 7.9,
    context: {
      calls: 158, start_tokens: 29_700, start_cached_tokens: 23_100, peak_tokens: 264_200,
      compactions: 1, compacted: [{ before_tokens: 264_200, after_tokens: 19_800, trigger: "auto" }],
      cache_rewrites: 0, cache_rewrite_tokens: 0,
    },
  },
  {
    ago: 2, days: 1, series: 3, attempt: 1, cost: 1.6,
    context: {
      calls: 38, start_tokens: 18_400, start_cached_tokens: 12_800, peak_tokens: 128_600,
      compactions: 1, compacted: [{ before_tokens: 129_100, after_tokens: 23_400, trigger: "auto" }],
      cache_rewrites: 0, cache_rewrite_tokens: 0,
    },
  },
  {
    ago: 2, days: 4, series: 4, attempt: 1, cost: 1.8,
    context: {
      calls: 61, start_tokens: 22_600, start_cached_tokens: 17_900, peak_tokens: 132_400,
      compactions: 0, cache_rewrites: 2, cache_rewrite_tokens: 196_300,
    },
  },
  {
    ago: 4, days: 1, series: 1, attempt: 3, cost: 6.2,
    context: {
      calls: 77, start_tokens: 214_900, start_cached_tokens: 0, peak_tokens: 226_500,
      compactions: 1, compacted: [{ before_tokens: 226_500, after_tokens: 18_200, trigger: "manual" }],
      cache_rewrites: 1, cache_rewrite_tokens: 201_700,
    },
  },
  {
    ago: 9, days: 2, series: 5, attempt: 1, cost: 3.1,
    context: {
      calls: 119, start_tokens: 19_300, start_cached_tokens: 12_000, peak_tokens: 205_800,
      compactions: 1, compacted: [{ before_tokens: 205_800, after_tokens: 15_100 }],
      cache_rewrites: 0, cache_rewrite_tokens: 0,
    },
  },
  {
    ago: 12, days: 3, series: 6, attempt: 1, cost: 2.2,
    context: {
      calls: 84, start_tokens: 17_800, start_cached_tokens: 11_200, peak_tokens: 212_300,
      compactions: 1, compacted: [{ before_tokens: 212_300, after_tokens: 14_900 }],
      cache_rewrites: 1, cache_rewrite_tokens: 61_400,
    },
  },
];

const LONG_CONTEXT_TOKENS = 200_000;

function emptyContext(): InsightContext {
  return {
    long_tokens: LONG_CONTEXT_TOKENS,
    measured_runs: 0,
    measured_cost_usd: 0,
    long_runs: 0,
    long_cost_usd: 0,
    compacted_runs: 0,
    compactions: 0,
    rewrite_runs: 0,
    cache_rewrites: 0,
    cache_rewrite_tokens: 0,
    runs: [],
  };
}

/**
 * The context section shows fixture runs inside the window. All three
 * built-in agent kinds report context during a run.
 */
function mockContext(
  plans: AgentPlan[],
  costRows: InsightAgentCost[],
  weeks: number,
  thisMonday: Date,
  tasks: { id: string; title: string; kind: string }[],
): InsightContext {
  const out = emptyContext();
  for (const plan of plans) {
    const row = costRows.find((r) => r.agent === plan.key);
    if (!row) continue;
    out.measured_runs += row.total.runs;
    out.measured_cost_usd += row.total.cost_usd;
  }
  CONTEXT_FIXTURES.forEach((fixture, index) => {
    const plan = plans.find((p) => p.series === fixture.series);
    if (!plan || fixture.ago >= weeks || tasks.length === 0) return;
    const ofKind = tasks.filter((t) => t.kind === plan.kind);
    const pool = ofKind.length > 0 ? ofKind : tasks;
    const task = pool[index % pool.length];
    const started = new Date(thisMonday.getTime() - fixture.ago * 7 * DAY_MS + fixture.days * 3_600_000 * 5);
    const run: InsightContextRun = {
      run_id: `run_01JCMCTX${String(index).padStart(2, "0")}Q8T2W6Y0B3E5H7K`,
      task_id: task.id,
      task_title: task.title,
      attempt: fixture.attempt,
      agent: plan.key,
      kind: plan.kind,
      model: plan.model,
      started_at: started.toISOString(),
      cost_usd: fixture.cost,
      context: fixture.context,
    };
    out.runs.push(run);
    const c = fixture.context;
    if (c.peak_tokens > LONG_CONTEXT_TOKENS) {
      out.long_runs += 1;
      out.long_cost_usd += fixture.cost;
    }
    if (c.compactions > 0) {
      out.compacted_runs += 1;
      out.compactions += c.compactions;
    }
    if (c.cache_rewrites > 0) {
      out.rewrite_runs += 1;
      out.cache_rewrites += c.cache_rewrites;
      out.cache_rewrite_tokens += c.cache_rewrite_tokens;
    }
  });
  // The plans' weekly figures are smooth; keep the listed runs a believable
  // share of the whole.
  const listed = out.runs.reduce((sum, run) => sum + run.cost_usd, 0);
  out.measured_runs = Math.max(out.measured_runs, out.runs.length * 4);
  out.measured_cost_usd = Math.max(out.measured_cost_usd, listed / 0.8);
  out.runs.sort((a, b) => b.cost_usd - a.cost_usd);
  return out;
}

export function mockProjectInsights(input: InsightsMockInput): ProjectInsights {
  const now = input.now ?? new Date();
  const weeks = clampWeeks(input.weeks);
  const thisMonday = mondayOf(now);
  const weekList: InsightWeek[] = [];
  for (let i = weeks - 1; i >= 0; i -= 1) {
    const monday = new Date(thisMonday);
    monday.setDate(thisMonday.getDate() - i * 7);
    weekList.push({ label: isoWeekLabel(monday), start: monday.toISOString(), date: localDate(monday) });
  }
  const insights: ProjectInsights = {
    project_id: input.projectId,
    generated_at: now.toISOString(),
    timezone: zoneName(now),
    from: weekList[0].start,
    to: now.toISOString(),
    weeks: weekList,
    agents: [],
    cost: { total: emptySpend(), weeks: weekList.map(emptySpend), agents: [], models: [] },
    context: emptyContext(),
    waits: {
      needs_input: emptyWait(),
      review: emptyWait(),
      weeks: weekList.map(() => ({ needs_input: emptyWait(), review: emptyWait() })),
    },
    outcomes: { total: emptyOutcome(), weeks: weekList.map(emptyOutcome), agents: [] },
    schedules: [],
  };
  if (!input.fixture) return insights;

  const byName = (name: string) => input.profiles.find((p) => p.name.startsWith(name));
  const mara = byName("Mara");
  const jules = byName("Jules");
  const kai = byName("Kai");
  const plans: AgentPlan[] = [];
  if (mara) {
    plans.push({
      key: mara.id, series: 1, kind: "claude", model: "opus", runs: 9, active: [0, 16],
      failRate: 0.07, stopRate: 0.05, retryRate: 0.14,
      perRun: [24_000, 3_100, 1_900_000, 120_000, 0], costPerRun: 2.4, subscriptionSince: 5,
    });
  }
  if (jules) {
    plans.push({
      key: jules.id, series: 2, kind: "codex", model: "gpt-5.5-codex", runs: 6, active: [0, 14],
      failRate: 0.16, stopRate: 0.04, retryRate: 0.26,
      perRun: [16_000, 2_400_000, 2_150_000, 0, 9_500], costPerRun: 1.1,
    });
  }
  if (kai) {
    plans.push({
      key: kai.id, series: 3, kind: "opencode", model: "opencode-go/kimi-k2", runs: 5, active: [0, 11],
      failRate: 0.09, stopRate: 0.12, retryRate: 0.18,
      perRun: [11_000, 62_000, 780_000, 40_000, 3_200], costPerRun: 0.74,
      subscriptionSince: HISTORY_WEEKS,
    });
  }
  if (input.unfiled) {
    plans.push({
      key: "kind:codex", series: 6, kind: "codex", model: "gpt-5.5-codex", runs: 2, active: [0, 7],
      failRate: 0.1, stopRate: 0.05, retryRate: 0.1,
      perRun: [7_000, 900_000, 780_000, 0, 3_000], costPerRun: 0.6,
    });
  } else {
    plans.push({
      key: "kind:claude", series: 4, kind: "claude", model: "sonnet", runs: 3, active: [0, 16],
      failRate: 0.05, stopRate: 0.1, retryRate: 0.08,
      perRun: [9_000, 1_400, 620_000, 48_000, 0],
    });
  }
  if (!input.unnamedOnly) {
    plans.push({
      key: DELETED_PROFILE_ID, series: 5, kind: "codex", model: "gpt-5.5-codex", runs: 4,
      active: [9, 16], failRate: 0.22, stopRate: 0.08, retryRate: 0.3,
      perRun: [14_000, 1_900_000, 1_700_000, 0, 8_000], costPerRun: 0.9,
    });
  }

  const elapsedThisWeek = Math.max(0.15, (now.getTime() - thisMonday.getTime()) / (7 * DAY_MS));
  const costRows: InsightAgentCost[] = [];
  const outcomeRows: InsightAgentOutcome[] = [];
  const models = new Map<string, InsightModelCost>();
  for (const plan of plans) {
    const cost: InsightAgentCost = { agent: plan.key, total: emptySpend(), weeks: [] };
    const outcome: InsightAgentOutcome = { agent: plan.key, ...emptyOutcome() };
    weekList.forEach((_, index) => {
      const ago = weeks - 1 - index;
      const week = agentWeek(plan, ago, ago === 0 ? elapsedThisWeek : 1);
      cost.weeks.push(week.spend);
      addSpend(cost.total, week.spend);
      addSpend(insights.cost.weeks[index], week.spend);
      addOutcome(outcome, week.outcome);
      addOutcome(insights.outcomes.weeks[index], week.outcome);
    });
    if (cost.total.runs === 0 && outcome.tasks === 0) continue;
    costRows.push(cost);
    outcomeRows.push(outcome);
    addSpend(insights.cost.total, cost.total);
    addOutcome(insights.outcomes.total, outcome);
    const modelKey = `${plan.kind}\u0000${plan.model}`;
    const model = models.get(modelKey) ?? { kind: plan.kind, model: plan.model, total: emptySpend() };
    addSpend(model.total, cost.total);
    models.set(modelKey, model);
  }
  const bySpend = (a: InsightSpend, b: InsightSpend) =>
    b.cost_usd - a.cost_usd || b.tokens.output_tokens - a.tokens.output_tokens || b.runs - a.runs;
  insights.cost.agents = costRows.sort((a, b) => bySpend(a.total, b.total));
  insights.cost.models = [...models.values()].sort((a, b) => bySpend(a.total, b.total));
  insights.outcomes.agents = outcomeRows;
  insights.context = mockContext(plans, costRows, weeks, thisMonday, input.contextTasks ?? []);

  insights.waits.weeks = insights.outcomes.weeks.map((outcome, index) =>
    waitWeek(weeks - 1 - index, outcome),
  );
  insights.waits.needs_input = foldWait(insights.waits.weeks.map((w) => w.needs_input), 1);
  insights.waits.review = foldWait(insights.waits.weeks.map((w) => w.review), 3);

  const agents: InsightAgent[] = [];
  for (const row of outcomeRows) {
    const profile = input.profiles.find((p) => p.id === row.agent);
    if (profile) {
      agents.push({
        key: profile.id,
        profile_id: profile.id,
        name: profile.name,
        emoji: profile.emoji,
        accent: profile.accent,
        ...(profile.archived ? { archived: true } : {}),
      });
    } else if (row.agent.startsWith("kind:")) {
      const kind = row.agent.slice(5);
      agents.push({ key: row.agent, kind, name: kind });
    } else {
      agents.push({ key: row.agent, profile_id: row.agent, name: "Deleted agent", deleted: true });
    }
  }
  insights.agents = agents.sort((a, b) =>
    Boolean(a.kind) !== Boolean(b.kind) ? (a.kind ? 1 : -1) : a.name.localeCompare(b.name),
  );

  const schedulePlans: SchedulePlan[] = input.schedules.map((schedule, index) => {
    const weekly = schedule.kind !== "calendar" && schedule.interval_minutes >= 10_080;
    const ageWeeks = Math.floor((now.getTime() - Date.parse(schedule.created_at)) / (7 * DAY_MS));
    return {
      id: schedule.id,
      name: schedule.name,
      enabled: schedule.enabled,
      perWeek:
        schedule.kind === "calendar"
          ? (schedule.times?.length || 1) * (schedule.weekdays?.length || 7)
          : weekly
            ? 1
            : 7,
      active: [schedule.enabled ? 0 : 1, schedule.enabled ? Math.max(ageWeeks, 1) : 6],
      failRate: [0.06, 0.12, 0.2][index % 3],
      skippedEvery: schedule.enabled ? undefined : 2,
      createFailedAt: index === 2 ? 3 : undefined,
      lastTaskId: schedule.last_task_id,
    };
  });
  schedulePlans.push({
    id: "sch_01JCK2D4F6H8K0M2P4R6T8V0X2",
    name: "Nightly docs link check",
    enabled: false,
    deleted: true,
    perWeek: 7,
    active: [5, 9],
    failRate: 0.04,
  });
  insights.schedules = schedulePlans
    .map((plan) => scheduleRecord(plan, weeks, now, input.taskStatus))
    .filter((record): record is InsightSchedule => record !== null);
  return insights;
}

export interface CrossProjectMockInput {
  project: { id: string; name: string; path: string; archived?: boolean };
  insights: ProjectInsights;
}

/**
 * Joins per-project mock histories into the cross-project payload the page
 * reads, exactly as the server aggregates them: only projects with runs in
 * the window, biggest spend first, and the unfiled tasks' history apart but
 * counted in the totals.
 */
export function mockCrossProjectInsights(
  inputs: CrossProjectMockInput[],
  unfiled?: ProjectInsights,
): CrossProjectInsights {
  const first = inputs[0]?.insights;
  const weeks = first?.weeks ?? [];
  const out: CrossProjectInsights = {
    generated_at: first?.generated_at ?? new Date().toISOString(),
    timezone: first?.timezone ?? "UTC",
    from: first?.from ?? new Date().toISOString(),
    to: first?.to ?? new Date().toISOString(),
    weeks,
    total: emptySpend(),
    weekly: weeks.map(emptySpend),
    projects: [],
  };

  for (const { project, insights } of inputs) {
    if (insights.cost.total.runs === 0) continue;
    const row: ProjectSpend = {
      project_id: project.id,
      name: project.name,
      path: project.path,
      ...(project.archived ? { archived: true } : {}),
      total: insights.cost.total,
      weeks: insights.cost.weeks,
    };
    addSpend(out.total, row.total);
    row.weeks.forEach((spend, index) => {
      if (out.weekly[index]) addSpend(out.weekly[index], spend);
    });
    out.projects.push(row);
  }

  if (unfiled && unfiled.cost.total.runs > 0) {
    out.unfiled = { total: unfiled.cost.total, weeks: unfiled.cost.weeks };
    addSpend(out.total, unfiled.cost.total);
    unfiled.cost.weeks.forEach((spend, index) => {
      if (out.weekly[index]) addSpend(out.weekly[index], spend);
    });
  }

  out.projects.sort(
    (a, b) =>
      b.total.cost_usd - a.total.cost_usd ||
      b.total.tokens.output_tokens - a.total.tokens.output_tokens ||
      b.total.runs - a.total.runs ||
      a.name.localeCompare(b.name),
  );
  return out;
}
