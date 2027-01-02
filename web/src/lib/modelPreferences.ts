import type {
  AgentModels,
  ModelPreferences,
  ModelPreferencesView,
  PreferenceBlock,
  PreferenceScope,
  UsagePlan,
} from "./api";

/* A person's own subscription and model preferences, as Settings edits them:
   no React, no i18n, so node --test can import them
   (scripts/modelPreferences.test.mjs). What they mean for a task or a chat is
   the server's to say (internal/orchestrator/model_preferences.go). */

/** Settings section these are edited in. */
export const MODEL_PREFERENCES_SECTION = "model-preferences";

export const EVERYWHERE: PreferenceScope = { scope: "everywhere", scope_id: "" };

/** Age after which a usage reading no longer says what is left. Claude's is
 *  as old as the account's last run. */
export const STALE_READING_MS = 7 * 60_000;

export function scopeKey(scope: PreferenceScope): string {
  return scope.scope === "everywhere" ? "everywhere" : `${scope.scope}:${scope.scope_id}`;
}

export function parseScopeKey(key: string): PreferenceScope {
  const [scope, ...id] = key.split(":");
  return scope === "project" || scope === "agent" ? { scope, scope_id: id.join(":") } : EVERYWHERE;
}

/** A subscription's identity; Claude's own account may come without an id. */
export function planKey(plan: { kind: string; account?: string }): string {
  return `${plan.kind}:${plan.account || (plan.kind === "claude" ? "default" : "")}`;
}

/** What is saved in a scope, or its empty start. */
export function settingsIn(view: ModelPreferencesView, scope: PreferenceScope): ModelPreferences {
  return (
    view.settings.find((settings) => scopeKey(settings) === scopeKey(scope)) ?? {
      ...scope,
      plans: null,
      families: null,
      blocked_plans: [],
      blocked_families: [],
      blocked_models: [],
      revision: 0,
    }
  );
}

/** The order that applies in a scope and whether the scope sets it itself.
 *  For all work there is nothing wider, so an unset order is an empty one. */
export function orderIn<K extends "plans" | "families">(
  view: ModelPreferencesView,
  scope: PreferenceScope,
  list: K,
): { own: boolean; order: NonNullable<ModelPreferences[K]> } {
  const here = settingsIn(view, scope)[list];
  if (here) return { own: true, order: here };
  return {
    own: scope.scope === "everywhere",
    order: (settingsIn(view, EVERYWHERE)[list] ?? []) as NonNullable<ModelPreferences[K]>,
  };
}

/** Moves one entry a place up (-1) or down (1). */
export function moved<T>(order: readonly T[], index: number, delta: 1 | -1): T[] {
  const next = [...order];
  const target = index + delta;
  if (index < 0 || target < 0 || index >= next.length || target >= next.length) return next;
  [next[index], next[target]] = [next[target], next[index]];
  return next;
}

/** One entry of a list switched on or off. */
export function toggled<T>(list: readonly T[], entry: T, on: boolean, key: (entry: T) => string): T[] {
  const rest = list.filter((other) => key(other) !== key(entry));
  return on ? [...rest, entry] : rest;
}

/** Whether something is blocked in this scope, and whether for all work,
 *  which a narrower scope cannot lift. */
export function blockState(
  view: ModelPreferencesView,
  scope: PreferenceScope,
  list: "blocked_plans" | "blocked_families" | "blocked_models",
  key: string,
): { here: boolean; wider: boolean } {
  const holds = (settings: ModelPreferences) =>
    (settings[list] as (UsagePlan | string)[]).some((entry) => (typeof entry === "string" ? entry : planKey(entry)) === key);
  return {
    here: holds(settingsIn(view, scope)),
    wider: scope.scope !== "everywhere" && holds(settingsIn(view, EVERYWHERE)),
  };
}

export interface ModelVersion {
  /** As a block names it. */
  key: string;
  label: string;
  version: string;
}

export interface ModelFamily {
  key: string;
  label: string;
  /** Agent kinds whose menu lists it. */
  platforms: string[];
  /** Newest first. */
  versions: ModelVersion[];
}

function newerFirst(a: string, b: string): number {
  const left = a.split(/[^0-9]+/).map(Number);
  const right = b.split(/[^0-9]+/).map(Number);
  for (let i = 0; i < Math.max(left.length, right.length); i++) {
    const diff = (right[i] || 0) - (left[i] || 0);
    if (diff) return diff;
  }
  return 0;
}

/** The families every platform's menu offers together, and the models of no
 *  known family. A family is one row however many platforms or providers
 *  offer it, as one block covers them all. */
export function modelsOf(menus: readonly AgentModels[]): { families: ModelFamily[]; others: ModelVersion[] } {
  const families = new Map<string, ModelFamily>();
  const others = new Map<string, ModelVersion>();
  for (const menu of menus) {
    const labels = new Map((menu.families ?? []).map((family) => [family.model, family.label]));
    for (const model of menu.models) {
      const key = model.key ?? "";
      if (!model.family) {
        if (key && !others.has(key)) others.set(key, { key, label: model.label || key, version: "" });
        continue;
      }
      let family = families.get(model.family);
      if (!family) {
        family = { key: model.family, label: model.family, platforms: [], versions: [] };
        families.set(model.family, family);
      }
      // Each menu names a family by the version it means now.
      const label = labels.get(model.id);
      if (label && family.label === family.key) family.label = label;
      if (!family.platforms.includes(menu.kind)) family.platforms.push(menu.kind);
      if (key && !family.versions.some((version) => version.key === key)) {
        family.versions.push({ key, label: model.label || key, version: model.version ?? "" });
      }
    }
  }
  for (const family of families.values()) family.versions.sort((a, b) => newerFirst(a.version, b.version));
  return {
    families: [...families.values()].sort((a, b) => a.label.localeCompare(b.label)),
    others: [...others.values()].sort((a, b) => a.key.localeCompare(b.key)),
  };
}

/** The block that covers a subscription, if any: the widest scope's. */
export function planBlock(blocks: readonly PreferenceBlock[] | undefined, plan: { kind: string; account?: string }): PreferenceBlock | undefined {
  return blocks?.find((block) => block.subscription && planKey(block.subscription) === planKey(plan));
}

/** The block that covers a model or family choice a menu does not list, read
 *  from its name; the server marks the ones it lists. */
export function modelBlock(blocks: readonly PreferenceBlock[] | undefined, choice: string): PreferenceBlock | undefined {
  const name = choice.trim().toLowerCase();
  const key = name.slice(name.indexOf("/") + 1).replace(/\[[^\]]*\]$/, "");
  // "claude-opus,newest" and, without its version, "claude-opus-5-6" or "gpt-6-sol".
  const family = key.replace(/,newest$/, "").replace(/-\d[\d.]*(?=-|$)/g, "");
  return blocks?.find((block) => (block.family !== undefined && block.family === family) || (block.model !== undefined && block.model === key));
}

/** Whether a usage figure still says what is left: read recently, and its
 *  window has not reset since. Use only rises within a window, so one that
 *  was used up (`full`) says so until it resets, however old the reading. */
export function freshReading(updatedAt: string | undefined, resetsAt: string | undefined, now: number, full = false): boolean {
  const read = Date.parse(updatedAt ?? "");
  const reset = Date.parse(resetsAt ?? "");
  if (Number.isNaN(read) || reset <= now) return false;
  return now - read < STALE_READING_MS || (full && !Number.isNaN(reset));
}
