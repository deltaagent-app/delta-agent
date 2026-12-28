import type { AgentModels, LimitStop, PreferenceBlock, SwitchSubscription, Task, TaskSwitchOptions } from "./api";
import { planBlock } from "./modelPreferences";

/*
 * Tasks of the demo that a usage limit stopped, following the server
 * (internal/orchestrator/limit_stop.go, task_switch_recommend.go) in short: a
 * queued task tells from its hold, another from what the seed says.
 */

/** The limit that ended the last turn of a task. */
export type MockLimit = Pick<LimitStop, "window" | "resets_at" | "since">;

export function mockLimitStop(task: Task, limit: MockLimit | undefined, plan: { kind: string; account: string; label: string }): LimitStop | undefined {
  const hold = task.queue_hold;
  if (task.status === "queued") {
    if (hold?.reason !== "usage_exhausted") return undefined;
    return { ...plan, runner: hold.runner, window: hold.window, resets_at: hold.resets_at, since: hold.since, queued: true };
  }
  if (!limit || !["review", "failed"].includes(task.status)) return undefined;
  return { ...plan, ...limit, reset: limit.resets_at !== undefined && Date.parse(limit.resets_at) <= Date.now() || undefined };
}

/** The suggestion: room at the same agent first, else at another; never what is blocked, used up or not allowed. */
export function mockSwitchAdvice(
  task: Task, stop: LimitStop, subscriptions: readonly SwitchSubscription[],
  deps: { blocks: PreferenceBlock[]; menu(kind: string): AgentModels | undefined; name(sub: SwitchSubscription): string },
): Omit<TaskSwitchOptions, "subscriptions"> {
  const others = subscriptions.filter((sub) => !sub.current && !sub.not_allowed && !planBlock(deps.blocks, sub));
  const fullest = ({ windows = [] }: SwitchSubscription) => Math.max(0, ...windows.map(({ percent }) => percent));
  const room = others.filter(({ usage }) => usage === "ok").sort((a, b) => fullest(a) - fullest(b));
  const best = room.find(({ kind }) => kind === task.agent_kind) ?? room[0];
  if (best) {
    const same = best.kind === task.agent_kind;
    const models = deps.menu(best.kind)?.models ?? [];
    const model = models.find(({ id }) => same && id === task.agent_model) ?? models.find(({ id }) => /^claude-opus-\d|sol/.test(id)) ?? models[0];
    const tightest = [...(best.windows ?? [])].sort((a, b) => b.percent - a.percent)[0];
    return {
      limit_stop: stop,
      recommended: {
        kind: best.kind, kind_label: best.kind_label, account: best.account, label: deps.name(best),
        model: model?.id ?? "", model_label: model?.label || model?.id || "", effort: same ? task.agent_effort : undefined, same_agent: same,
        headroom: tightest && tightest.percent >= 80 ? "tight" : "room",
        ...(tightest ? { limit: { key: tightest.key, label: tightest.label, percent_left: 100 - tightest.percent, resets_at: tightest.resets_at } } : {}),
      },
    };
  }
  const resets = [
    ...others.flatMap((sub) => (sub.usage === "limited" && sub.resets_at ? [{ label: deps.name(sub), resets_at: sub.resets_at }] : [])),
    ...(stop.resets_at ? [{ label: stop.label, resets_at: stop.resets_at }] : []),
  ].sort((a, b) => Date.parse(a.resets_at) - Date.parse(b.resets_at));
  return {
    limit_stop: stop,
    none_reason: others.length ? "no_headroom" : "none_allowed",
    ...(resets.length ? { first_reset: resets[0] } : {}),
  };
}
