import type { AgentAction, AgentTaskRef, BakeOffView } from "./api";
import type { MockResponse } from "./mock";

/*
 * What a demo agent does with bake-offs, following the server
 * (internal/orchestrator/thread_bake_off_actions.go): the card of a new one
 * names what runs each contender, and which result to keep is a card on every
 * level.
 */

const NAMES = ["create_bake_off", "keep_bake_off"] as const;

/** An action on a bake-off that a demo reply asks for. */
export interface MockBakeOffAction {
  name: (typeof NAMES)[number];
  input: Record<string, unknown>;
}

export const isBakeOffAction = (action: { name: string }): action is MockBakeOffAction => (NAMES as readonly string[]).includes(action.name);

interface Named {
  subscription?: string;
  model?: string;
  effort?: string;
}

/** What these actions need from the rest of the mock. */
export interface AgentBakeOffs {
  /** A bake-off of the project that is ready to compare, and a contender to keep. */
  ready(projectId: string): { id: string; task: string } | undefined;
  view(id: string): BakeOffView | undefined;
  create(projectId: string, input: Record<string, unknown>): Promise<MockResponse>;
  keep(id: string, input: Record<string, unknown>): MockResponse;
}

const text = (value: unknown) => (typeof value === "string" ? value.trim() : "");
const contendersOf = (input: Record<string, unknown>) => (Array.isArray(input.contenders) ? (input.contenders as Named[]) : []);
const kindOf = (model = "") => (/gpt|codex/i.test(model) ? "codex" : "claude");

export function createBakeOffActionsMock(deps: AgentBakeOffs) {
  const shown = (view: BakeOffView) => view.contenders.map((contender) => ({
    task_id: contender.task_id,
    name: contender.label,
    ...(contender.task ? { status: contender.task.status } : {}),
    changed_files: contender.diff?.files.length ?? 0,
    additions: contender.diff?.additions ?? 0,
    deletions: contender.diff?.deletions ?? 0,
  }));
  const tasksOf = (view: BakeOffView): AgentTaskRef[] =>
    view.contenders.flatMap(({ task }) => (task ? [{ id: task.id, title: task.title, status: task.status }] : []));

  /** The action's title, what its card shows, and the tasks it names. */
  function describe({ name, input }: MockBakeOffAction): Pick<AgentAction, "title" | "tasks" | "input"> {
    if (name === "create_bake_off") {
      const runs = contendersOf(input).map(({ subscription, model, effort }) => ({
        agent_kind: kindOf(model),
        agent_model: model ?? "",
        agent_effort: effort ?? "medium",
        subscription: subscription ?? (kindOf(model) === "codex" ? "Codex" : "Claude"),
        model_name: model ?? "",
      }));
      return { title: text(input.title), input: { ...input, runs } };
    }
    const view = deps.view(text(input.bake_off_id));
    return view
      ? { title: view.title, tasks: tasksOf(view), input: { ...input, shown: shown(view) } }
      : { title: text(input.bake_off_id), input };
  }

  /** Starting follows the agent's level; which result to keep is always asked. */
  const approval = ({ name }: MockBakeOffAction, level: string, rests: string | undefined) =>
    rests === "untrusted" ? rests : name === "keep_bake_off" ? "bake_off_choice" : rests ?? (level === "ask" ? "ask_first" : undefined);

  /**
   * Carries out an action; the refusal when it cannot. Starting takes a moment:
   * the action runs, and settled is called once it is over.
   */
  function carryOut(action: AgentAction, projectId: string, nowIso: () => string, settled: () => void): MockResponse | null {
    const { input } = action;
    const settle = (became: Partial<AgentAction>) => Object.assign(action, became, { updated_at: nowIso() });
    delete action.error;
    if (action.name === "keep_bake_off") {
      const id = text(input.bake_off_id);
      const view = deps.view(id);
      if (view && JSON.stringify(shown(view)) !== JSON.stringify(input.shown)) {
        settle({ input: { ...input, shown: shown(view) }, tasks: tasksOf(view), error: "the contenders have changed since you were asked: look at them again" });
        return null;
      }
      const response = deps.keep(id, { task_id: input.task_id, close: input.close, merge: input.merge });
      if (response.status >= 300) return response;
      settle({ state: "done" });
      return null;
    }
    settle({ state: "running" });
    void deps.create(projectId, {
      title: input.title,
      prompt: input.brief,
      contenders: contendersOf(input).map(({ model, effort }) => ({ agent_kind: kindOf(model), agent_model: model, agent_effort: effort })),
    }).then((response) => {
      if (response.status === 201) {
        const view = response.body as BakeOffView;
        settle({ state: "done", input: { ...action.input, bake_off_id: view.id }, tasks: tasksOf(view) });
      } else settle({ state: "failed", error: (response.body as { error?: { message?: string } }).error?.message });
      settled();
    });
    return null;
  }

  return { describe, approval, carryOut, ready: deps.ready };
}
