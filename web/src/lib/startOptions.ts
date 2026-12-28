import type { AgentAction, StartOptions } from "./api";

/*
 * The options of a task an agent starts, as its card shows and changes them
 * (internal/orchestrator/thread_task_options.go has the rules).
 */

const text = (value: unknown) => (typeof value === "string" ? value.trim() : "");
const list = (value: unknown) => (Array.isArray(value) ? value.map(text).filter(Boolean) : []);

/** Without what asks for nothing. */
export function cleanOptions(from: { [key in keyof StartOptions]?: unknown }): StartOptions {
  const out: StartOptions = {};
  for (const key of ["template", "rubric", "depends_on", "start_branch", "runner"] as const) {
    const value = text(from[key]);
    if (value) out[key] = value;
  }
  for (const key of ["skills", "memories"] as const) {
    const ids = list(from[key]);
    if (ids.length) out[key] = ids;
  }
  if (typeof from.worktree === "boolean") out.worktree = from.worktree;
  return out;
}

export const optionsOf = (action: Pick<AgentAction, "input">): StartOptions =>
  cleanOptions((action.input.options ?? {}) as Record<string, unknown>);

/** Where a runner option puts the task; undefined leaves it to the project. */
export function placementOfRunner(runner = ""): { runner_id: string; runner_pool: boolean; runner_labels: string[] } | undefined {
  if (!runner) return undefined;
  const [kind, labels = ""] = runner.split(":");
  if (kind === "any") return { runner_id: "", runner_pool: true, runner_labels: labels.split(",").map(text).filter(Boolean) };
  return { runner_id: runner === "server" ? "" : runner, runner_pool: false, runner_labels: [] };
}

export function runnerOfPlacement(placement: ReturnType<typeof placementOfRunner>): string {
  if (!placement) return "";
  if (placement.runner_pool) return ["any", placement.runner_labels.join(",")].filter(Boolean).join(":");
  return placement.runner_id || "server";
}
