import type { Message } from "./api";

/* The questions Codex asks without waiting for the answer: no React, no i18n,
   so node --test can import it (scripts/openQuestions.test.mjs). A question
   that holds the turn is a dialog of the task instead (ApprovalBar). */

/** The Codex tool that asks and returns at once (codex-cli 0.180.0). */
const ASK_TOOL = "request_user_input_async";

export interface OpenQuestion {
  /** The question's place in the conversation: its message and its number there. */
  key: string;
  title: string;
  options: string[];
}

/** The questions a message asks, none for any other message. */
export function questionsIn(message: Message): OpenQuestion[] {
  if (message.kind !== "tool_use" || message.tool_name !== ASK_TOOL) return [];
  let asked: unknown;
  try {
    asked = (JSON.parse(message.content) as { arguments?: { questions?: unknown } } | null)?.arguments?.questions;
  } catch {
    return [];
  }
  if (!Array.isArray(asked)) return [];
  return asked.flatMap((entry: { title?: unknown; options?: unknown } | null, index) => {
    const title = typeof entry?.title === "string" ? entry.title.trim() : "";
    if (!title) return [];
    const options = Array.isArray(entry?.options)
      ? entry.options.filter((option): option is string => typeof option === "string" && option.trim() !== "")
      : [];
    return [{ key: `${message.id}:${index}`, title, options }];
  });
}

/** A subtask's outcome is sent as a message of the person, but answers nothing. */
function isPersonsMessage(message: Message): boolean {
  return message.role === "user" && message.kind === "text" && !message.content.startsWith("## Subtask outcome:");
}

/**
 * The questions of a run nobody has answered: those asked after the last
 * message the person sent. Any message counts as the answer, since the agent
 * reads it as one. runId leaves out what an earlier attempt asked.
 */
export function openQuestions(messages: readonly Message[], runId: string | undefined): OpenQuestion[] {
  const open: OpenQuestion[][] = [];
  for (let index = messages.length - 1; index >= 0; index -= 1) {
    const message = messages[index];
    if (runId && message.run_id !== runId) break;
    if (isPersonsMessage(message)) break;
    const asked = questionsIn(message);
    if (asked.length) open.push(asked);
  }
  return open.reverse().flat();
}

/**
 * The answers as one message, each under the question it answers, the way
 * Codex's own terminal words a reply. "" when nothing is answered.
 */
export function answerMessage(questions: readonly OpenQuestion[], answers: Readonly<Record<string, string>>): string {
  return questions
    .flatMap((question) => {
      const answer = answers[question.key]?.trim();
      if (!answer) return [];
      const quoted = question.title.split("\n").map((line) => `> ${line}`.trimEnd()).join("\n");
      return [`${quoted}\n\n${answer}`];
    })
    .join("\n\n");
}
