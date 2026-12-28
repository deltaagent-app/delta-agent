import type { AgentThread, ThreadNeeds, ThreadReason, ThreadState } from "./api";

/* The inbox at the top of Agent mode (pages/agent/ThreadList.tsx). The server
   decides which state a thread has, why it needs its person and the order of
   the list (internal/orchestrator/thread_state.go); this only lays that out.
   No React and no i18n, so node --test can import it
   (scripts/threadInbox.test.mjs). */

export const INBOX_SECTIONS: readonly ThreadState[] = ["needs_you", "working", "recent"];

export type InboxRows = Record<ThreadState, AgentThread[]>;

/** The threads by section, in the order the server gave them. */
export function inboxRows(threads: readonly AgentThread[]): InboxRows {
  const rows: InboxRows = { needs_you: [], working: [], recent: [] };
  for (const thread of threads) rows[thread.state ?? "recent"].push(thread);
  return rows;
}

/**
 * The rows where they stood, with what is known of each thread now. For while
 * the person points at them: nothing moves, comes or goes, and a thread that
 * is gone keeps what it last said.
 */
export function steadyRows(held: InboxRows, live: readonly AgentThread[]): InboxRows {
  const now = new Map(live.map((thread) => [thread.id, thread]));
  const same = (threads: AgentThread[]) => threads.map((thread) => now.get(thread.id) ?? thread);
  return { needs_you: same(held.needs_you), working: same(held.working), recent: same(held.recent) };
}

/** How many rows a section starts with, so that the agents below stay in reach. */
const FIRST_ROWS: Record<ThreadState, number> = { needs_you: 8, working: 5, recent: 6 };

/** How many rows to show before the rest is asked for: a button for one more would take its place. */
export const rowsShown = (section: ThreadState, count: number): number =>
  count <= FIRST_ROWS[section] + 1 ? count : FIRST_ROWS[section];

/** Everything the thread needs its person for, the longest waiting first. */
export const reasonsOf = (needs: ThreadNeeds | undefined): ThreadReason[] => (needs ? [needs, ...(needs.others ?? [])] : []);

/** The reasons that the person can mark as handled: the server gave each a handle. */
export const handleable = (needs: ThreadNeeds | undefined): (ThreadReason & { handle: string })[] =>
  reasonsOf(needs).filter((reason): reason is ThreadReason & { handle: string } => Boolean(reason.handle));

/** The lamp beside a reason, as the task lists light it. */
export function reasonLamp(reason: ThreadReason["reason"]): "review" | "failed" | "needs_input" {
  if (reason === "review") return "review";
  return reason === "task_failed" || reason === "reply_failed" ? "failed" : "needs_input";
}

/** Reasons that are settled above the message box, not at a place in the conversation. */
export const asksAboveBox = ({ reason }: ThreadReason): boolean =>
  ["question", "permission", "spend_limit", "input", "usage_limit"].includes(reason);
