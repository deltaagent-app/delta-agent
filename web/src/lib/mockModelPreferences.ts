/*
 * Mock of a person's own subscription and model preferences: GET/PUT
 * /api/me/model-preferences, GET /api/me/model-preferences/effective, and the
 * marks they leave in the model menus. Kept per person, as on the server; the
 * first one starts with an example: an order, a block for all work, one for
 * the atlas project and one for an account that is gone.
 */
import type {
  AgentModels,
  EffectivePreferences,
  ModelPreferences,
  ModelPreferencesView,
  PreferenceBlock,
  PreferenceScope,
  ServerEventType,
  UsagePlan,
} from "./api";
import type { MockResponse } from "./mock";
import { planBlock, planKey, scopeKey } from "./modelPreferences";

export interface ModelPreferencesMockDeps {
  nowIso(): string;
  fail(status: number, code: string, message: string): MockResponse;
  /** The signed-in person ("operator" without accounts), or "". */
  owner(): string;
  /** The subscriptions that can pay (GET /api/agent-billing). */
  subscriptions(): (UsagePlan & { label: string })[];
  hasProject(id: string): boolean;
  seedProject: string;
  emit(type: ServerEventType): void;
}

export interface ModelPreferencesMock {
  route(method: string, pathname: string, body: unknown, query: URLSearchParams): MockResponse | null;
  /** The person's blocks for work in a project with an agent, widest first. */
  blocks(projectId?: string, agentId?: string): PreferenceBlock[];
  /** What their settings come to for work in a project with an agent. */
  effective(projectId: string, agentId: string): EffectivePreferences;
  /** Marks what they block in a menu; `payer` is the subscription it runs on. */
  mark(menu: AgentModels, payer: UsagePlan | undefined, projectId: string): AgentModels;
}

const PATH = "/api/me/model-preferences";

/** A model's id without its provider, as a block names it. */
export function mockModelKey(id: string): string {
  return id.slice(id.indexOf("/") + 1).replace(/\[[^\]]*\]$/, "");
}

export function createModelPreferencesMock(deps: ModelPreferencesMockDeps): ModelPreferencesMock {
  const stored = new Map<string, ModelPreferences[]>();

  const settingsOf = (owner: string): ModelPreferences[] => {
    let settings = stored.get(owner);
    if (!settings) {
      const at = deps.nowIso();
      const empty = { plans: null, families: null, blocked_plans: [], blocked_families: [], blocked_models: [] };
      settings = stored.size
        ? []
        : [
            {
              ...empty,
              scope: "everywhere",
              scope_id: "",
              plans: [{ kind: "claude", account: "default" }, { kind: "codex", account: "" }],
              families: ["claude-opus", "gpt-sol", "claude-sonnet"],
              blocked_plans: [{ kind: "claude", account: "cla_gone" }],
              blocked_models: ["claude-fable-5-2"],
              revision: 1,
              updated_at: at,
            },
            {
              ...empty,
              scope: "project",
              scope_id: deps.seedProject,
              blocked_plans: [{ kind: "opencode", account: "" }],
              revision: 1,
              updated_at: at,
            },
          ];
      stored.set(owner, settings);
    }
    return settings;
  };

  /** The scopes that count for a project and agent, widest first. */
  const applying = (projectId: string, agentId: string): ModelPreferences[] => {
    const wanted: PreferenceScope[] = [
      { scope: "everywhere", scope_id: "" },
      ...(projectId ? [{ scope: "project" as const, scope_id: projectId }] : []),
      ...(agentId ? [{ scope: "agent" as const, scope_id: agentId }] : []),
    ];
    const settings = settingsOf(deps.owner());
    return wanted.flatMap((scope) => settings.find((entry) => scopeKey(entry) === scopeKey(scope)) ?? []);
  };

  const blocks = (projectId = "", agentId = ""): PreferenceBlock[] =>
    !deps.owner()
      ? []
      : applying(projectId, agentId).flatMap(({ scope, scope_id, blocked_plans, blocked_families, blocked_models }) => [
          ...blocked_plans.map((subscription) => ({ kind: "subscription" as const, scope, scope_id, subscription })),
          ...blocked_families.map((family) => ({ kind: "family" as const, scope, scope_id, family })),
          ...blocked_models.map((model) => ({ kind: "model" as const, scope, scope_id, model })),
        ]);

  const effective = (projectId: string, agentId: string): EffectivePreferences => {
    const scopes = applying(projectId, agentId).reverse();
    const from = (list: "plans" | "families") => scopes.find((settings) => settings[list]);
    const scopeOf = (settings: ModelPreferences | undefined): PreferenceScope | null =>
      settings ? { scope: settings.scope, scope_id: settings.scope_id } : null;
    const held = blocks(projectId, agentId);
    return {
      project_id: projectId,
      agent_id: agentId,
      plans: (from("plans")?.plans ?? []).filter((plan) => !planBlock(held, plan)),
      plans_scope: scopeOf(from("plans")),
      families: (from("families")?.families ?? []).filter((family) => !held.some((block) => block.family === family)),
      families_scope: scopeOf(from("families")),
      blocks: held,
    };
  };

  return {
    blocks,
    effective,
    mark(menu, payer, projectId) {
      const held = blocks(projectId);
      const own = payer && planBlock(held, payer);
      const block = (id: string, family?: string): PreferenceBlock | undefined => {
        const prefix = id.slice(0, id.indexOf("/") + 1);
        const other: UsagePlan | undefined =
          prefix === "opencode-go/"
            ? { kind: "opencode", account: "" }
            : prefix === "mistral/" || prefix === "google/"
              ? { kind: "opencode", account: prefix.slice(0, -1) }
              : prefix === "openai/"
                ? { kind: "codex", account: "" }
                : undefined;
        const paid = other && planBlock(held, other);
        if (paid && paid !== own) return paid;
        return held.find(
          (entry) => (family && entry.family === family) || (entry.model && entry.model === mockModelKey(id)),
        );
      };
      const models = menu.models.map((model) => {
        const blocked = block(model.id, model.family);
        return blocked ? { ...model, blocked } : model;
      });
      return {
        ...menu,
        models,
        families: menu.families?.map((family) => {
          const blocked = models.find((model) => model.id === family.model)?.blocked;
          return blocked ? { ...family, blocked } : family;
        }),
        ...(own ? { blocked: own } : {}),
      };
    },
    route(method, pathname, body, query) {
      if (pathname !== PATH && pathname !== `${PATH}/effective`) return null;
      const owner = deps.owner();
      if (!owner) return deps.fail(401, "unauthorized", "Sign in first.");
      const project = query.get("project")?.trim() ?? "";
      if (pathname !== PATH) {
        if (method !== "GET") return null;
        if (project && !deps.hasProject(project)) return deps.fail(404, "not_found", `project ${project}`);
        return { status: 200, body: effective(project, query.get("agent")?.trim() ?? "") };
      }
      const settings = settingsOf(owner);
      if (method === "GET") {
        const view: ModelPreferencesView = {
          settings: structuredClone(settings.filter((entry) => entry.scope !== "project" || deps.hasProject(entry.scope_id))),
          subscriptions: deps.subscriptions(),
        };
        return { status: 200, body: view };
      }
      if (method !== "PUT") return null;
      const next = structuredClone(body) as ModelPreferences;
      if (next.scope === "project" && !deps.hasProject(next.scope_id)) {
        return deps.fail(404, "not_found", `project ${next.scope_id}`);
      }
      const at = settings.findIndex((entry) => scopeKey(entry) === scopeKey(next));
      if ((settings[at]?.revision ?? 0) !== next.revision) {
        return deps.fail(
          409,
          "model_preferences_changed",
          "these preferences changed since you opened them: look at the latest before saving",
        );
      }
      const vague = next.blocked_models.map(mockModelKey).find((id) => /^(opus|sonnet|haiku|fable|default)$/.test(id) || /\s/.test(id));
      if (vague) {
        return deps.fail(
          400,
          "invalid_input",
          `invalid input: "${vague}" is not one exact model; block a family to block all its versions`,
        );
      }
      const unique = <T>(list: T[], key: (entry: T) => string) => [...new Map(list.map((entry) => [key(entry), entry])).values()];
      const saved: ModelPreferences = {
        ...next,
        blocked_plans: unique(next.blocked_plans, planKey),
        blocked_models: unique(next.blocked_models.map(mockModelKey), String),
        revision: next.revision + 1,
        updated_at: deps.nowIso(),
      };
      if (at < 0) settings.push(saved);
      else settings[at] = saved;
      deps.emit("settings.updated");
      return { status: 200, body: structuredClone(saved) };
    },
  };
}
