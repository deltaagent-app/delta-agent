/*
 * Mock of `choose` on task creation: Delta Agent picks the subscription,
 * model and effort. The server's rules in short (task_choice.go), on Claude
 * and ChatGPT alone: what suits the work, then the person's orders, then the
 * most room.
 */
import type {
  AgentModels,
  EffectivePreferences,
  LimitWindow,
  LimitsSnapshot,
  PreferenceBlock,
  ProviderLimits,
  TaskChoice,
  TaskChoiceLimit,
  UsagePlan,
} from "./api";
import type { MockResponse } from "./mock";

export interface TaskChoiceMockDeps {
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  menu(kind: string): AgentModels | undefined;
  limits(): LimitsSnapshot;
  preferences(projectId: string): EffectivePreferences;
  planKey(plan: UsagePlan): string;
  planBlock(blocks: PreferenceBlock[], plan: UsagePlan): PreferenceBlock | undefined;
  modelKey(id: string): string;
  windows(provider: ProviderLimits, model: string): LimitWindow[];
}

type Difficulty = TaskChoice["difficulty"];

/** Lines that suit each difficulty, with their effort (task_choice_table.go). */
const FITS: Record<Difficulty, [family: string, effort: string][]> = {
  small: [["claude-haiku", "medium"], ["gpt-luna", "medium"]],
  normal: [["claude-sonnet", "medium"], ["gpt-sol", "medium"]],
  hard: [["claude-opus", "high"], ["gpt-sol", "high"]],
  very_hard: [["claude-fable", "high"], ["gpt-astra", "high"], ["claude-opus", "xhigh"], ["gpt-sol", "xhigh"]],
};

/** Percent left from which a subscription counts as nearly used up. */
const CLOSE_TO_LIMIT = 20;

const familyOf = (id: string): string =>
  /^claude-([a-z]+)-/.exec(id)?.[0].slice(0, -1) ?? id.replace(/^gpt-[\d.]+-/, "gpt-");

interface Candidate {
  plan: UsagePlan;
  id: string;
  label: string;
  family: string;
  effort: string;
  step: number;
  limit?: TaskChoiceLimit;
}

/** The choice for a POST /api/tasks body with `choose`, or the refusal. */
export function mockTaskChoice(
  deps: TaskChoiceMockDeps,
  input: Record<string, unknown>,
  projectId: string,
): { choice: TaskChoice } | { refused: MockResponse } {
  const { planKey, planBlock } = deps;
  const refuse = (status: number, code: string, message: string) => ({ refused: deps.fail(status, code, message) });
  if (["agent_kind", "agent_account", "agent_model", "agent_effort"].some((field) => input[field] !== undefined)) {
    return refuse(400, "invalid_input", "with choose, leave out agent_kind, agent_account, agent_model and agent_effort");
  }
  const ask = input.choose as {
    difficulty?: Difficulty;
    reason?: string;
    named?: { subscription?: UsagePlan; model?: string; effort?: string };
    /** The mock's own, for a start by an agent: the share of each subscription its person keeps. */
    keep_free?: number;
  };
  const difficulty = ask.difficulty;
  const reason = ask.reason?.trim() ?? "";
  if (!difficulty || !(difficulty in FITS)) {
    return refuse(400, "invalid_input", "choose.difficulty must be one of small, normal, hard, very_hard");
  }
  if (!reason) return refuse(400, "invalid_input", "choose.reason is required");

  const named = ask.named ?? {};
  const { blocks, plans, families } = deps.preferences(projectId);
  const candidates: Candidate[] = [];
  for (const provider of deps.limits().providers) {
    if (provider.kind !== "claude" && provider.kind !== "codex") continue;
    const plan: UsagePlan = { kind: provider.kind, account: provider.account ?? "" };
    if (named.subscription && planKey(named.subscription) !== planKey(plan)) continue;
    for (const model of deps.menu(provider.kind)?.models ?? []) {
      const family = familyOf(model.id);
      const step = FITS[difficulty].findIndex(([line]) => line === family);
      if (named.model ? named.model !== model.id && named.model !== family && named.model !== model.label : step < 0) continue;
      if (candidates.some((other) => other.family === family && planKey(other.plan) === planKey(plan))) continue; // newest first
      const blocked =
        planBlock(blocks, plan) ??
        blocks.find((block) => block.family === family || (block.model && block.model === deps.modelKey(model.id)));
      if (blocked) {
        if (named.model || named.subscription) {
          return refuse(409, "blocked_by_preferences", `${model.label ?? model.id} is blocked in your settings`);
        }
        continue;
      }
      const tightest = [...deps.windows(provider, model.id)].sort((a, b) => b.percent - a.percent)[0];
      candidates.push({
        plan, id: model.id, label: model.label ?? model.id, family,
        effort: named.effort || (FITS[difficulty][step]?.[1] ?? "medium"),
        step: Math.max(step, 0) >> 1, // each step has a line per platform
        limit: tightest && {
          key: tightest.key, label: tightest.label, percent_left: Math.max(0, 100 - tightest.percent), resets_at: tightest.resets_at,
        },
      });
    }
  }
  if (!candidates.length) return refuse(409, "no_suitable_model", `nothing that can run here suits ${difficulty.replace("_", " ")} work`);

  const left = (c: Candidate): number => c.limit?.percent_left ?? -1;
  // A subscription whose usage is not known is used.
  const spared = candidates.filter((c) => c.limit && left(c) < (ask.keep_free ?? 0));
  if (spared.length === candidates.length) return refuse(409, "kept_free", "less is left of the subscription than the part kept free for the person");
  const usable = candidates.filter((c) => !spared.includes(c) && (named.subscription || left(c) !== 0));
  if (!usable.length) {
    const full = candidates.filter((c, i) => candidates.findIndex((other) => planKey(other.plan) === planKey(c.plan)) === i);
    const subscriptions = full
      .map((c) => ({ subscription: c.plan, label: c.plan.kind === "codex" ? "ChatGPT" : "Claude", resets_at: c.limit?.resets_at ?? null }))
      .sort((a, b) => (a.resets_at ?? "9").localeCompare(b.resets_at ?? "9"));
    const resets_at = subscriptions[0]?.resets_at ?? null;
    return {
      refused: {
        status: 409,
        body: {
          error: {
            code: "no_headroom",
            message: `every subscription that suits ${difficulty.replace("_", " ")} work is used up`,
            details: { difficulty, resets_at, subscriptions },
          },
        },
      },
    };
  }
  const tier = (c: Candidate): number => (left(c) > CLOSE_TO_LIMIT ? 0 : left(c) >= 0 ? 1 : 2);
  const place = (order: string[], key: string): number => (order.includes(key) ? order.indexOf(key) : order.length);
  const planOrder = plans.map(planKey);
  const rank = (c: Candidate): number[] => [
    tier(c), place(families, c.family), place(planOrder, planKey(c.plan)), c.step, -left(c),
  ];
  usable.sort((a, b) => {
    const other = rank(b);
    return rank(a).map((value, i) => value - (other[i] ?? 0)).find((difference) => difference !== 0) ?? 0;
  });
  const best = usable[0]!;
  return {
    choice: {
      difficulty, reason,
      agent_kind: best.plan.kind,
      agent_account: best.plan.account === "default" ? "" : best.plan.account,
      agent_model: best.id, agent_effort: best.effort, model_label: best.label,
      subscription: best.plan,
      named: (["subscription", "model", "effort"] as const).filter((part) => named[part]),
      headroom: left(best) === 0 ? "full" : (["room", "tight", "unknown"] as const)[tier(best)]!,
      limit: best.limit,
      open_tasks: 0,
      chosen_at: deps.nowIso(),
    },
  };
}
