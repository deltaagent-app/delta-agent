import type { AgentAction, Connection, Secret } from "./api";
import type { MockResponse } from "./mock";

/* save_secret and save_connection in the demo, as the server handles them
   (internal/orchestrator/thread_secret_actions.go, thread_connection_actions.go):
   the card names the values the person types, accepting saves through the same
   routes as the Connections screen, and no value is kept on the card. */

export interface MockSecretAction {
  name: "save_secret";
  input: { secret_id?: string; project_id?: string; name?: string; description?: string; always_ask?: boolean; scope?: string; projects?: string[]; new_value?: boolean; reason: string };
}

export interface MockConnectionAction {
  name: "save_connection";
  input: {
    connection_id?: string; name?: string; description?: string; kind?: "mcp" | "api"; transport?: string; command?: string; args?: string[]; url?: string;
    values?: string[]; remove_values?: string[]; enabled?: boolean; auto_approve_tools?: boolean; scope?: string; projects?: string[]; reason: string;
  };
}

export type MockCredentialAction = MockSecretAction | MockConnectionAction;

export interface CredentialDeps {
  fail(status: number, code: string, message: string): MockResponse;
  nowIso(): string;
  name(project: string): string;
  /** A request to the demo's own routes. */
  call(method: string, path: string, body?: unknown, project?: string): MockResponse | null;
}

type Fields = Record<string, unknown>;

export const isCredentialMock = (action: { name: string }): action is MockCredentialAction => action.name === "save_secret" || action.name === "save_connection";

export function createCredentialActionsMock({ fail, nowIso, name, call }: CredentialDeps) {
  const named = (ids: string[] = []) => ids.map((id) => ({ id, name: name(id) }));
  const shared = ({ scope, projects }: { scope?: string; projects?: string[] }): Fields => (scope === "projects" ? { scope, projects: named(projects) } : { scope: "all" });

  function findSecret(id: string, project: string): Secret | undefined {
    const lists = [call("GET", "/api/secrets", undefined, project), call("GET", "/api/secrets?shared=true")];
    return lists.flatMap((answer) => (answer?.body as { secrets?: Secret[] } | undefined)?.secrets ?? []).find((secret) => secret.id === id);
  }
  function findConnection(id: string): Connection | undefined {
    const answer = call("GET", `/api/connections/${id}`);
    return answer?.status === 200 ? (answer.body as Connection) : undefined;
  }

  function secretCard({ input }: MockSecretAction): Fields {
    const was = input.secret_id ? findSecret(input.secret_id, input.project_id ?? "") : undefined;
    const show = (s: Partial<Secret>): Fields => ({
      name: s.name ?? "", description: s.description ?? "", always_ask: s.always_ask ?? false, ...(input.project_id ? {} : shared(s)),
    });
    const { secret_id, project_id, new_value, reason, ...changes } = input;
    return {
      ...(was ? { secret_id, version: Date.parse(was.updated_at), from: show(was) } : {}), ...(project_id ? { project_id } : {}),
      to: show({ ...was, ...changes } as Partial<Secret>), new_value: !was || Boolean(new_value), reason,
    };
  }

  function connectionCard({ input }: MockConnectionAction): Fields {
    const was = input.connection_id ? findConnection(input.connection_id) : undefined;
    const show = (c: Partial<Connection>): Fields => ({
      name: c.name ?? "", description: c.description ?? "", kind: c.kind ?? "mcp", transport: c.transport, command: c.command, args: c.args, url: c.url,
      enabled: c.enabled ?? true, auto_approve_tools: c.auto_approve_tools ?? false, ...shared(c),
    });
    const { connection_id, values = [], remove_values: removed = [], reason, ...changes } = input;
    const kept = [...(was?.env_keys ?? []), ...(was?.header_keys ?? [])].filter((key) => !values.includes(key) && !removed.includes(key));
    const from = was && show(was);
    const to = show({ ...was, ...changes } as Partial<Connection>);
    const moved = from && ["command", "args", "url", "transport"].some((key) => JSON.stringify(from[key]) !== JSON.stringify(to[key]));
    return {
      ...(was ? { connection_id, version: Date.parse(was.updated_at), from } : {}), to, values, kept, removed,
      ...(kept.length && moved ? { redirected: true } : {}), reason,
    };
  }

  return {
    propose(action: MockCredentialAction, id: string, turn: number, approval?: string): AgentAction {
      const input = action.name === "save_secret" ? secretCard(action) : connectionCard(action);
      const typed = action.name === "save_secret" ? (input.new_value ? ["value"] : []) : (input.values as string[]);
      const now = nowIso();
      const project = typeof input.project_id === "string" ? input.project_id : "";
      return {
        id, turn, name: action.name, title: String((input.to as Fields).name), approval: approval ?? "sensitive", sensitive: true, state: "waiting",
        created_at: now, updated_at: now, input, ...(typed.length ? { typed } : {}),
        ...(project ? { project: { id: project, name: name(project), access: "ok" as const } } : {}),
      };
    },
    /** What keeps the person from accepting it, null when it was saved. */
    accept(action: AgentAction, sent: unknown): MockResponse | null {
      const values = (sent && typeof sent === "object" ? sent : {}) as Record<string, string>;
      const want = action.typed ?? [];
      const missing = want.find((key) => !values[key]);
      if (missing) return fail(400, "invalid_input", `invalid input: type the value of ${missing} on the card`);
      if (Object.keys(values).length > want.length) return fail(400, "invalid_input", "invalid input: a value was sent that this card does not ask for");
      const { input } = action;
      const project = typeof input.project_id === "string" ? input.project_id : "";
      const id = String(input.secret_id ?? input.connection_id ?? "");
      if (id) {
        const now = action.name === "save_secret" ? findSecret(id, project) : findConnection(id);
        if (!now) return fail(404, "not_found", `${action.title} is gone`);
        if (Date.parse(now.updated_at) !== input.version) {
          return fail(409, "conflict", `the ${action.name === "save_secret" ? "secret" : "connection"} ${now.name} was changed after the agent proposed this. Nothing was changed. Reject this card and ask the agent again`);
        }
      }
      const { projects, ...to } = input.to as Fields & { projects?: { id: string }[] };
      const body: Fields = { ...to, ...(projects ? { projects: projects.map((entry) => entry.id) } : {}) };
      if (action.name === "save_secret") {
        if (!id) body.shared = !project;
        if (input.new_value) body.value = values.value;
      } else {
        const map = { ...values, ...Object.fromEntries((input.removed as string[]).map((key) => [key, null])) };
        if (Object.keys(map).length) body[to.kind === "mcp" && to.transport !== "stdio" ? "headers" : "env"] = map;
      }
      const path = action.name === "save_secret" ? "/api/secrets" : "/api/connections";
      const answer = call(id ? "PATCH" : "POST", id ? `${path}/${id}` : path, body, project);
      return answer && answer.status < 300 ? null : answer ?? fail(404, "not_found", "not found");
    },
  };
}
