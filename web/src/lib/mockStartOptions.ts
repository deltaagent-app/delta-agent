import type { Memory, Rubric, Runner, Skill, StartOptions, Task, Template } from "./api";
import type { MockResponse } from "./mock";
import { cleanOptions, placementOfRunner } from "./startOptions";

/*
 * The options of a task a demo agent starts, following the server
 * (internal/orchestrator/thread_task_options.go): the same refusals, the names
 * its card shows, and the fields of the start they become.
 */

export interface StartLibrary {
  fail(status: number, code: string, message: string): MockResponse;
  templates(): readonly Template[];
  rubrics(): readonly Rubric[];
  skills(): readonly Skill[];
  memories(): readonly Memory[];
  runners(): readonly Runner[];
  task(id: string): Task | undefined;
}

const KEYS: readonly string[] = ["template", "rubric", "skills", "memories", "depends_on", "worktree", "start_branch", "runner"];
const LISTS: readonly string[] = ["skills", "memories"];
const usable = <T extends { id: string; archived?: boolean }>(items: readonly T[], id: string) => items.find((item) => item.id === id && !item.archived);

export function createStartOptionsMock(deps: StartLibrary) {
  const invalid = (why: string) => deps.fail(400, "invalid_input", why);
  const placed = (options: StartOptions) => placementOfRunner(options.runner);

  /** What each id is called; undefined for one that is gone. */
  function named(options: StartOptions): [kind: string, id: string, name: string | undefined][] {
    const runner = placed(options)?.runner_id;
    return [
      ...(options.template ? [["template", options.template, usable(deps.templates(), options.template)?.name] as [string, string, string | undefined]] : []),
      ...(options.rubric ? [["rubric", options.rubric, usable(deps.rubrics(), options.rubric)?.name] as [string, string, string | undefined]] : []),
      ...(options.skills ?? []).map((id): [string, string, string | undefined] => ["skill", id, usable(deps.skills(), id)?.name]),
      ...(options.memories ?? []).map((id): [string, string, string | undefined] => ["memory", id, usable(deps.memories(), id)?.content.replace(/\s+/g, " ").slice(0, 120)]),
      ...(options.depends_on ? [["dependency", options.depends_on, deps.task(options.depends_on)?.title] as [string, string, string | undefined]] : []),
      ...(runner ? [["runner", runner, usable(deps.runners(), runner)?.name] as [string, string, string | undefined]] : []),
    ];
  }

  return {
    /** Why a task cannot have these options; null when it can. */
    refuse(given: unknown): MockResponse | null {
      if (given == null) return null;
      if (typeof given !== "object" || Array.isArray(given)) return invalid("options is an object");
      for (const [key, value] of Object.entries(given)) {
        if (!KEYS.includes(key)) return invalid(`unknown field "${key}"`);
        const fits = key === "worktree" ? typeof value === "boolean"
          : LISTS.includes(key) ? Array.isArray(value) && value.every((id) => typeof id === "string") : typeof value === "string";
        if (!fits) return invalid(`${key} has the wrong type`);
      }
      const options = cleanOptions(given);
      const gone = named(options).find(([, , name]) => name === undefined);
      if (gone) return invalid(`${gone[0]} ${gone[1]} not found`);
      if (options.start_branch && options.worktree === false) {
        return invalid("a task goes on with a branch only in a worktree; leave out worktree or start_branch");
      }
      if (options.start_branch && placed(options)?.runner_pool) {
        return invalid("a branch is on one machine; name that runner, or server, instead of any runner");
      }
      const seen = new Set<string>();
      for (let next = options.depends_on; next; next = deps.task(next)?.depends_on ?? undefined) {
        if (seen.has(next)) return invalid(`${next} waits for itself through the tasks it depends on, so this task would never start`);
        seen.add(next);
      }
      return null;
    },

    names: (options: StartOptions): Record<string, string> =>
      Object.fromEntries(named(options).flatMap(([, id, name]) => (name === undefined ? [] : [[id, name]]))),

    /** The fields of POST /api/tasks; the template's text goes before the brief. */
    fields(options: StartOptions, prompt: string | undefined): Record<string, unknown> {
      const before = options.template ? usable(deps.templates(), options.template)?.prompt : undefined;
      return {
        prompt: before && prompt ? `${before}\n\n${prompt}` : prompt,
        ...(options.template ? { template_id: options.template } : {}),
        ...(options.rubric ? { rubric_id: options.rubric } : {}),
        ...(options.skills ? { skill_ids: options.skills } : {}),
        ...(options.memories ? { memory_ids: options.memories } : {}),
        ...(options.depends_on ? { depends_on: options.depends_on } : {}),
        ...(options.worktree === undefined ? {} : { worktree: options.worktree }),
        ...(options.start_branch ? { start_branch: options.start_branch } : {}),
        ...placed(options),
      };
    },
  };
}
