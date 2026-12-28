import type { ReactNode } from "react";
import { t } from "../i18n";
import type { Task, TaskQuestion } from "../lib/api";
import { Icon } from "./Icon";

/*
 * How a question about the code shows in Work and in an Agent chat: its mark,
 * what its task read, and how it ended. The server decides all of it
 * (internal/orchestrator/question_done.go).
 */

/** Tells a question apart from work in a list, a card or a header. */
export function CodeQuestionMark({ chip = true }: { chip?: boolean }): ReactNode {
  return (
    <span className={chip ? "relation-chip code-question" : "code-question"} title={t("codeQuestion.mark.hint")}>
      <Icon name="help" size={12} />
      {t("codeQuestion.mark")}
    </span>
  );
}

/** What the answer rests on; nothing before the task started. */
function read({ reads, commit, uncommitted }: TaskQuestion): string[] {
  if (!reads) return [];
  return [
    t("codeQuestion.read", { reads, commit: (commit ?? "").slice(0, 8) }),
    ...(uncommitted ? [t("codeQuestion.uncommitted", { reads })] : []),
  ];
}

/** How it ended, or why it waits for a person; nothing while it works. */
function ended({ status, question }: Pick<Task, "status" | "question">): string[] {
  if (status === "done") return [question?.answered ? t("codeQuestion.answered") : t("codeQuestion.closedByPerson")];
  if (status !== "review") return [];
  return [question?.held ? t("codeQuestion.held", { reason: question.held }) : t("codeQuestion.checking")];
}

/** What a question's task read and how it ended, as sentences. */
export function codeQuestionNotes(task: Pick<Task, "status" | "question">): string {
  return task.question ? [...read(task.question), ...ended(task)].join(" ") : "";
}

/** At the top of the page of a question's task. */
export function CodeQuestionNotice({ task }: { task: Task }): ReactNode {
  if (!task.question) return null;
  const held = task.status === "review" && Boolean(task.question.held);
  return (
    <div className="callout" role="note">
      <Icon name={held ? "info" : "help"} size={14} />
      <div className="callout__body">
        <p className="callout__title">{t("codeQuestion.title")}</p>
        <p className="callout__text">{codeQuestionNotes(task) || t("codeQuestion.reads")}</p>
      </div>
    </div>
  );
}
