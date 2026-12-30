/**
 * A model menu's own models, and the models another subscription pays for
 * (AgentModelOption.plan) as one group per plan, in the menu's order. A picker
 * shows each group under the plan's name, so nobody spends another plan
 * without seeing it.
 */
export function splitByPlan<T extends { plan?: string }>(items: readonly T[]): {
  own: T[];
  plans: { plan: string; items: T[] }[];
} {
  const own: T[] = [];
  const plans = new Map<string, T[]>();
  for (const item of items) {
    if (!item.plan) own.push(item);
    else if (plans.has(item.plan)) plans.get(item.plan)?.push(item);
    else plans.set(item.plan, [item]);
  }
  return { own, plans: [...plans].map(([plan, grouped]) => ({ plan, items: grouped })) };
}
