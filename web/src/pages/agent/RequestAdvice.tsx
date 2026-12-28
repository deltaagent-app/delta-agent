import type { ReactNode } from "react";
import { t } from "../../i18n";
import type { AgentMessage, RequestAdvice } from "../../lib/api";
import { useThreadTasks } from "./ThreadTasks";

/*
 * What the thread's agent recommends for a permission request. It stands under
 * the request and its answers, as the agent's words in plain text. It picks,
 * focuses and sends nothing: the person answers above it as they always do.
 */

export function RequestAdviceNote({ advice }: { advice: RequestAdvice }): ReactNode {
  return (
    <aside className="agent-advice" aria-label={t("agentAdvice.label")}>
      <dl className="agent-action__input agent-change__fields">
        <div>
          <dt>{t("agentAdvice.label")}</dt>
          <dd>{t("agentAdvice.option", { option: advice.label })}</dd>
        </div>
        <div>
          <dt>{t("agentAction.ownWords")}</dt>
          <dd><q>{advice.reason}</q></dd>
        </div>
      </dl>
      <p className="agent-file__hint">{t("agentAdvice.hint")}</p>
    </aside>
  );
}

/** One line at its turn for each recommendation: where it stands, or how its request ended. */
export function RequestAdviceLines({ turns }: { turns: readonly AgentMessage[] }): ReactNode {
  const { tasks } = useThreadTasks();
  const lines = turns.flatMap(({ advice }) => advice ?? []);
  if (!lines.length) return null;
  return (
    <ul className="agent-advice__lines">
      {lines.map((advice) => {
        const followed = tasks.find(({ id }) => id === advice.task_id);
        // What is on screen now is newer than the thread as it was read.
        const over = advice.state === "open" && followed?.task && followed.task.dialog?.request_id !== advice.request_id;
        return (
          <li key={advice.id}>
            {t("agentAdvice.line", {
              option: advice.label,
              task: followed?.title ?? "",
              named: followed ? "yes" : "no",
              state: over ? "closed" : advice.state === "answered" && advice.by_rule ? "rule" : advice.state,
              answer: advice.answer ?? "",
              hasAnswer: advice.answer ? "yes" : "no",
            })}
          </li>
        );
      })}
    </ul>
  );
}
