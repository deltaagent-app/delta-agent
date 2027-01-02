import type { PermissionMode, Project, SandboxInput, SandboxRecipe, SandboxRule, SandboxView, TaskSandbox } from "./api";

const held = (rule: string): SandboxRule => ({ want: rule, now: rule });

/** The recipe the server makes for a mode (internal/orchestrator/sandbox_recipe.go). */
export function mockSandboxRecipe(mode: PermissionMode, agent: string, connections: string[] = []): SandboxRecipe {
  const column = mode === "edit" || mode === "cli" ? "ask" : mode;
  const reads = column === "read_only";
  const access = reads ? "read" : "write";
  const pick = <T,>(read: T, ask: T, sandbox: T, full: T): T =>
    reads ? read : column === "ask" ? ask : column === "sandbox" ? sandbox : full;
  return {
    version: 1,
    mode: column,
    ...(mode === column ? {} : { task_mode: mode }),
    mounts: [
      { part: "workspace", access },
      { part: "git", access },
      { part: "artifacts", access: "write" },
      { part: "temp", access: "write" },
      ...(agent === "codex"
        ? [{ part: "home", access: "write" }, { part: "sign_in", access: "write", shared: "agent" }]
        : [{ part: "home", access: "write", shared: "agent" }]),
    ],
    hosts: {
      model: agent === "codex" ? ["api.openai.com", "auth.openai.com", "chatgpt.com"] : ["api.anthropic.com", "platform.claude.com", "claude.ai"],
      list: reads ? [] : ["github.com", "registry.npmjs.org", "db.internal:5432"],
      other: pick(held("refuse"), held("ask"), held("refuse"), held("public")),
    },
    commits: reads ? held("none") : held("own_branch"),
    push: held(pick("none", "ask", "none", "own_branch")),
    api: held(reads ? "read" : "task"),
    ask_secrets: pick(held("none"), held("ask"), held("refuse"), held("ask")),
    tools: { want: pick("read", "allowed_ask", "allowed", "all_but_ask"), now: "agent" },
    ...(agent === "opencode" ? {} : { web_search: pick({ want: "none", now: "agent" }, held("provider"), { want: "none", now: "agent" }, held("provider")) }),
    credentials: [
      { kind: "sign_in", name: agent },
      { kind: "run_token" },
      ...connections.map((name) => ({ kind: "connection", name })),
    ],
    limits: { cpus: "2", memory_max: "12G", memory_high: "9G" },
    from: {
      hosts: reads ? {} : { "github.com": "server", "registry.npmjs.org": "server", "db.internal:5432": "project" },
      cpus: "server",
      memory: "project",
    },
  };
}

/** The same recipe in a project on a direct network. */
export function mockDirectRecipe(mode: PermissionMode, agent: string): SandboxRecipe {
  const recipe = mockSandboxRecipe(mode, agent);
  return { ...recipe, network: "direct", hosts: { ...recipe.hosts, other: { want: recipe.hosts.other.want, now: "any" } } };
}

const server = { hosts: ["github.com", "registry.npmjs.org"], cpus: "2", memory: "8G" };

/** What GET /api/projects/{id}/sandbox answers. */
export function mockSandboxView(project: Project): SandboxView {
  const settings = project.sandbox_settings ?? { hosts: [] };
  return {
    enabled: Boolean(project.sandbox),
    settings,
    server,
    maximum: { cpus: "8", memory: "24G" },
    effective: {
      hosts: [...new Set([...server.hosts, ...settings.hosts])],
      cpus: settings.cpus || server.cpus,
      memory: settings.memory || server.memory,
      ...(settings.network ? { network: settings.network } : {}),
    },
  };
}

/** What a person's PATCH /api/tasks/{id} leaves of a task's sandbox (taskSandbox on the server). */
export function mockTaskSandbox(saved: TaskSandbox | undefined, input: SandboxInput): TaskSandbox | undefined {
  const next: TaskSandbox = { ...saved };
  if (input.all_hosts) next.only_hosts = undefined;
  if (input.hosts) {
    const gone = (next.hosts ?? []).filter((host) => !input.hosts?.includes(host));
    if (next.only_hosts) {
      next.only_hosts = [...new Set([...next.only_hosts.filter((host) => !gone.includes(host)), ...input.hosts])];
    }
    next.hosts = input.hosts.length ? input.hosts : undefined;
  }
  if (input.only_hosts) next.only_hosts = input.only_hosts;
  if (input.cpus !== undefined) Object.assign(next, { cpus: input.cpus || undefined, max_cpus: undefined });
  if (input.memory !== undefined) Object.assign(next, { memory: input.memory || undefined, max_memory: undefined });
  return Object.values(next).some((value) => value !== undefined) ? next : undefined;
}
