import type { AgentAction, AgentMessage, AgentTaskRef, AgentThreadView } from "./api";

/*
 * Threads that show the inbox of Agent mode (pages/agent/ThreadList.tsx).
 * Why a thread needs its person is never set here: the demo works it out from
 * the messages and tasks, as the server does (mockThreadState.ts).
 */

/** How many threads `?threads=many` serves. */
export const MANY_THREADS = 200;

const minutesAgo = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();

function thread(id: string, title: string, minutes: number, question: string, answer: string | null, more: { agent?: string; opener?: Partial<AgentMessage> } = {}): AgentThreadView {
  const at = minutesAgo(minutes);
  const messages: AgentMessage[] = [
    { seq: 1, turn: 1, role: "user", client_id: `${id}-1`, content: question, state: "completed", created_at: at, ...more.opener },
    ...(answer === null ? [] : [{ seq: 2, turn: 1, role: "assistant" as const, content: answer, created_at: at }]),
  ];
  return { id, title, archived: false, research: false, ...(more.agent ? { agent_id: more.agent } : {}), created_at: at, updated_at: at, last_activity_at: at, messages };
}

const starts = (id: string, project: { id: string; name: string }, task: AgentTaskRef, minutes: number): { actions: AgentAction[] } => ({
  actions: [{
    id: `act_${id}`, turn: 1, name: "start_task", state: "done", title: task.title, input: { project_id: project.id, title: task.title },
    project: { ...project, access: "ok" }, tasks: [task], created_at: minutesAgo(minutes), updated_at: minutesAgo(minutes),
  }],
});

/** A question with answers to pick, which the person has not answered. */
export const seedAskingThread = (agent?: string): AgentThreadView => thread(
  "thr_demo_asking", "Agenda for Monday", 95, "Prepare the agenda for Monday.",
  "I have three topics that fit in an hour. Which one goes first?\n\n- The release date\n- The open bugs\n- The new onboarding",
  { agent },
);

/** What the demo starts with besides: a reply that failed, and a thread whose task works. */
export function seedInboxThreads(agents: { failed: string; working: string }, project: { id: string; name: string }, running: AgentTaskRef): AgentThreadView[] {
  return [
    thread("thr_demo_failed", "Shorter welcome mail", 170, "Make the welcome mail half as long.", null, { agent: agents.failed, opener: { state: "failed", failure: "provider_failed" } }),
    thread("thr_demo_working", "Structured logs", 55, "Start on the structured logs.", "The task runs. I tell you here when it is ready.", {
      agent: agents.working, opener: starts("demo_working", project, running, 55),
    }),
  ];
}

const TOPICS = ["Release checklist", "Slow search page", "Error texts", "Weekly numbers", "New colours for charts", "Import of old orders", "Questions about sign-in", "Notes on accessibility"];

/** Threads that wait for these tasks, one each, and recent ones up to `count`. */
export function seedManyThreads(count: number, project: { id: string; name: string }, tasks: readonly AgentTaskRef[], agents: readonly string[]): AgentThreadView[] {
  const asking = tasks.map((task, index) => thread(`thr_many_task_${index + 1}`, task.title, 60, "Start on this.", "The task runs.", { opener: starts(`many_task_${index + 1}`, project, task, 60) }));
  return [
    ...asking,
    ...Array.from({ length: Math.max(0, count - asking.length) }, (_, index) => {
      const topic = TOPICS[index % TOPICS.length];
      return thread(`thr_many_${index + 1}`, `${topic}, part ${Math.floor(index / TOPICS.length) + 1}`, 240 + index * 170, `What is left for: ${topic}?`, "Nothing is open. The last step was finished and checked.", { agent: agents[index % agents.length] });
    }),
  ];
}
