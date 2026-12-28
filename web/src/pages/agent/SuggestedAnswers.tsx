import type { ReactNode } from "react";
import { t } from "../../i18n";

/** The answers a reply offers: one press sends one. */
export function SuggestedAnswers({ answers, disabled, onSend }: {
  answers: readonly string[];
  /** While the send button would not send either. */
  disabled: boolean;
  onSend: (answer: string) => void;
}): ReactNode {
  if (!answers.length) return null;
  return (
    <div className="agent-suggestions" data-waits="reply" role="group" aria-label={t("agentChat.suggestions")}>
      {answers.map((answer) => (
        <button key={answer} type="button" className="agent-suggestion" disabled={disabled} onClick={() => onSend(answer)}>
          {answer}
        </button>
      ))}
    </div>
  );
}
