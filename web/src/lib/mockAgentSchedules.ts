import type { AgentSchedule, AgentThreadView } from "./api";
import { MAX_AGENT_SCHEDULE_TIMES, MAX_SCHEDULE_QUESTION_BYTES } from "./agentSchedules";
import type { MockMethod, MockResponse } from "./mock";

/*
 * Schedules of private Agent threads in demo mode (/api/threads/schedules
 * and /api/threads/{id}/schedules), in the server's order of checks: owner
 * only (the thread map is the owner's), only known fields, one calendar's
 * rules. The demo asks a question only through Run now: its clock starts
 * nothing on its own.
 */

/** What a calendar resolves to, or why it cannot. */
export type MockCadence =
  | { error: string }
  | Pick<AgentSchedule, "times" | "weekdays" | "timezone" | "missed_run" | "next_run_at">;

type Stored = Omit<AgentSchedule, "thread_title" | "thread_archived" | "last_run" | "stopped">;

const MAX_SCHEDULES = 20;
const MAX_FAILURES = 5;
const FIELDS = new Set(["question", "output", "weekdays", "times", "timezone", "missed_run", "enabled", "notify", "notify_text"]);
const FLAGS = ["enabled", "notify", "notify_text"] as const;

const bytes = (value: string) => new TextEncoder().encode(value).length;

export function createAgentSchedulesMock(deps: {
  makeId(prefix: string): string;
  nowIso(): string;
  emit(thread: string): void;
  fail(status: number, code: string, message: string): MockResponse;
  /** The person's timezone, a new schedule's default. */
  zone(): string;
  /** The scheduler's calendar rules, and the first run from now. */
  cadence(fields: Pick<AgentSchedule, "times" | "weekdays" | "timezone" | "missed_run">): MockCadence;
  /** Schedules an owner's thread starts with. */
  seed?(thread: AgentThreadView): Stored[];
}) {
  /** thread id → its schedules, oldest first */
  const byThread = new Map<string, Stored[]>();
  const ok = (body: unknown, status = 200) => ({ status, body: structuredClone(body) });
  const missing = () => deps.fail(404, "not_found", "Schedule not found.");
  const invalid = (message: string) => deps.fail(400, "invalid_input", message);

  function of(thread: AgentThreadView): Stored[] {
    let list = byThread.get(thread.id);
    if (!list) {
      list = deps.seed?.(thread) ?? [];
      byThread.set(thread.id, list);
    }
    return list;
  }

  /** The schedule as the server returns it: with its thread, and its newest run read from the thread. */
  function view(schedule: Stored, thread: AgentThreadView): AgentSchedule {
    const last = thread.messages.filter((message) => message.schedule?.schedule_id === schedule.id).at(-1);
    return {
      ...schedule,
      thread_title: thread.title,
      ...(thread.archived ? { thread_archived: true } : {}),
      ...(!schedule.enabled && schedule.failures >= MAX_FAILURES ? { stopped: true } : {}),
      ...(last?.schedule
        ? { last_run: { ...last.schedule, turn: last.seq, state: last.state ?? "completed", ...(last.failure ? { failure: last.failure } : {}), ...(last.run ? { run: last.run } : {}), at: last.created_at } }
        : {}),
    };
  }

  /** Applies a request's fields, checks the whole and decides the next run. */
  function apply(before: Stored, input: Record<string, unknown>): Stored | MockResponse {
    const strict = () => deps.fail(400, "invalid_json", `Only ${[...FIELDS].join(", ")} are accepted.`);
    if (Object.keys(input).some((key) => !FIELDS.has(key))) return strict();
    if (FLAGS.some((key) => input[key] != null && typeof input[key] !== "boolean")) return strict();
    if ([input.times, input.weekdays].some((list) => list != null && (!Array.isArray(list) || list.some((item) => typeof item !== "string")))) return strict();
    if ([input.question, input.output, input.timezone, input.missed_run].some((text) => text != null && typeof text !== "string")) return strict();
    const given = Object.fromEntries(Object.entries(input).filter(([, value]) => value != null));
    const next = { ...before, ...given } as Stored;
    next.question = next.question.trim();
    if (!next.question || bytes(next.question) > MAX_SCHEDULE_QUESTION_BYTES) return invalid(`question must be 1 to ${MAX_SCHEDULE_QUESTION_BYTES} bytes`);
    if (next.output !== "reply" && next.output !== "report") return invalid('output must be "reply" or "report"');
    const cadence = deps.cadence(next);
    if ("error" in cadence) return invalid(cadence.error);
    if (cadence.times.length > MAX_AGENT_SCHEDULE_TIMES) return invalid(`a schedule takes at most ${MAX_AGENT_SCHEDULE_TIMES} times of day`);
    const moved = JSON.stringify([before.times, before.weekdays, before.timezone]) !==
      JSON.stringify([cadence.times, cadence.weekdays, cadence.timezone]);
    const resumed = next.enabled && !before.enabled;
    if (resumed) next.failures = 0;
    const { next_run_at, ...fields } = cadence;
    Object.assign(next, fields);
    if (moved || !next.next_run_at || (resumed && next.next_run_at <= deps.nowIso())) next.next_run_at = next_run_at;
    next.updated_at = deps.nowIso();
    return next;
  }

  /** GET /api/threads/schedules: every thread of the owner. */
  function all(threads: Iterable<AgentThreadView>): MockResponse {
    const list = [...threads].flatMap((thread) => of(thread).map((schedule) => view(schedule, thread)));
    return ok({ schedules: list.sort((a, b) => a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id)) });
  }

  /** /api/threads/{id}/schedules[/{schedule}[/run]] for the thread's owner. */
  function route(
    threads: ReadonlyMap<string, AgentThreadView>,
    thread: AgentThreadView,
    method: MockMethod,
    id: string | undefined,
    sub: string | undefined,
    input: Record<string, unknown>,
    run: (schedule: AgentSchedule) => MockResponse | null,
  ): MockResponse {
    const list = of(thread);
    if (!id) {
      if (method === "GET") return ok({ schedules: list.map((schedule) => view(schedule, thread)) });
      if (method !== "POST") return missing();
      const now = deps.nowIso();
      const made = apply({
        id: deps.makeId("ags"), thread_id: thread.id, question: "", output: "report", weekdays: [], times: [],
        timezone: deps.zone(), missed_run: "run_once", enabled: true, notify: true, notify_text: false,
        failures: 0, next_run_at: "", created_at: now, updated_at: now,
      }, input);
      if ("status" in made) return made;
      if (thread.archived) return deps.fail(409, "illegal_transition", "Thread or turn has changed.");
      const count = [...threads.values()].reduce((sum, other) => sum + of(other).length, 0);
      if (count >= MAX_SCHEDULES) {
        return deps.fail(409, "illegal_transition", `you have ${MAX_SCHEDULES} schedules, the most there can be: delete one first`);
      }
      list.push(made);
      deps.emit(thread.id);
      return ok(view(made, thread), 201);
    }
    const at = list.findIndex((schedule) => schedule.id === id);
    if (at < 0) return missing();
    if (sub === "run" && method === "POST") {
      const refused = run(view(list[at], thread));
      return refused ?? ok(view(list[at], thread));
    }
    if (sub) return missing();
    if (method === "DELETE") {
      list.splice(at, 1);
      deps.emit(thread.id);
      return ok({ id, deleted: true });
    }
    if (method !== "PATCH") return missing();
    if (!Object.values(input).some((value) => value != null)) return invalid("name at least one field to change");
    const next = apply(list[at], input);
    if ("status" in next) return next;
    list[at] = next;
    deps.emit(thread.id);
    return ok(view(next, thread));
  }

  return {
    route,
    all,
    /** A run saved this report, which the next one adds a revision to. */
    reported(thread: string, id: string, report: string) {
      const schedule = byThread.get(thread)?.find((candidate) => candidate.id === id);
      if (schedule) schedule.report_id = report;
    },
    /** The thread was deleted: its schedules go with it. */
    drop(thread: string) {
      byThread.delete(thread);
    },
  };
}
