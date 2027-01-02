import type { Dashboard, SandboxQuestion } from "./api";

/** host:port, with an IPv6 address in brackets. */
export const askedHost = ({ host = "", port }: Pick<SandboxQuestion, "host" | "port">): string =>
  `${host.includes(":") ? `[${host}]` : host}:${port ?? ""}`;

/** What a question is about, in a few characters. */
export function askedSubject(question: SandboxQuestion): string {
  switch (question.kind) {
    case "push": return `${question.branch ?? ""} @ ${(question.commit ?? "").slice(0, 8)}`;
    case "tool": return `${question.connection ?? ""}: ${question.tool ?? ""}`;
    case "connection": return question.connection ?? "";
  }
  return askedHost(question);
}

/** The questions that still wait, oldest first: that one holds its command the longest. */
export const waitingQuestions = (questions: readonly SandboxQuestion[] | undefined): SandboxQuestion[] =>
  (questions ?? [])
    .filter(({ status }) => status === "pending")
    .sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at));

/**
 * The questions of a task that its operator can answer. One of a run that
 * ended waits for nobody, and then the server counts none.
 */
export const pendingQuestions = (
  { sandbox_questions, pending_sandbox_questions }: { sandbox_questions?: SandboxQuestion[]; pending_sandbox_questions?: number },
  operates: boolean,
): SandboxQuestion[] => (operates && pending_sandbox_questions ? waitingQuestions(sandbox_questions) : []);

/** The tasks that an answer holds up: a blocked agent, or a working one whose sandbox asks something. */
export const heldTasks = (dashboard: Pick<Dashboard, "counts" | "sandbox_questions"> | null | undefined): number =>
  (dashboard?.counts.needs_input ?? 0) + (dashboard?.sandbox_questions ?? 0);
