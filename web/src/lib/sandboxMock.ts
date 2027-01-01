import type { PermissionMode, SandboxRecipe, SandboxRule } from "./api";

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
      { part: "git", access, shared: "repository" },
      { part: "artifacts", access: "write" },
      { part: "temp", access: "write" },
      ...(agent === "codex"
        ? [{ part: "home", access: "write" }, { part: "sign_in", access: "write", shared: "agent" }]
        : [{ part: "home", access: "write", shared: "tasks" }]),
    ],
    hosts: {
      model: agent === "codex" ? ["api.openai.com", "auth.openai.com", "chatgpt.com"] : ["api.anthropic.com", "platform.claude.com", "claude.ai"],
      list: reads ? [] : ["github.com", "registry.npmjs.org"],
      other: pick(held("refuse"), { want: "ask", now: "refuse" }, held("refuse"), { want: "public", now: "any" }),
    },
    commits: reads ? held("none") : { want: "own_branch", now: "any_branch" },
    push: reads ? held("none") : { want: pick("none", "ask", "none", "own_branch"), now: "agent" },
    api: held(reads ? "read" : "task"),
    ask_secrets: pick(held("none"), held("ask"), { want: "refuse", now: "ask" }, held("ask")),
    tools: { want: pick("read", "allowed_ask", "allowed", "all_but_ask"), now: "agent" },
    credentials: [
      { kind: "sign_in", name: agent },
      { kind: "run_token" },
      ...connections.map((name) => ({ kind: "connection", name })),
    ],
    limits: { cpus: "2", memory_max: "8G", memory_high: "6G" },
  };
}
