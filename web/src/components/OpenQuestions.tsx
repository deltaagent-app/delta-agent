import { useMemo, useState, type ReactNode } from "react";
import type { Message, TaskStatus } from "../lib/api";
import { t } from "../i18n";
import { answerMessage, openQuestions, type OpenQuestion } from "../lib/openQuestions";
import { PlainButton, TextInput } from "../lib/astryx";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";

/** The questions the person chose to leave, for as long as the app is open. */
const skipped = new Set<string>();

/** The task states in which a message, and so an answer, can be sent. */
function canSend(status: TaskStatus): boolean {
  return status === "review" || status === "waiting";
}

/**
 * The questions Codex asked and went on without, above the composer until the
 * person's next message or until they are skipped. The answers go out as an
 * ordinary message, so they wait for the end of the turn as any message does;
 * they can be picked before that.
 */
export function OpenQuestions({
  messages,
  runId,
  status,
  agentName,
  onSend,
}: {
  messages: Message[];
  runId: string | undefined;
  status: TaskStatus;
  agentName: string;
  onSend: (text: string) => Promise<boolean>;
}): ReactNode {
  const [, setSkips] = useState(0);
  const [picked, setPicked] = useState<Record<string, string>>({});
  const [typed, setTyped] = useState<Record<string, string>>({});
  const [sending, setSending] = useState(false);
  const asked = useMemo(() => openQuestions(messages, runId), [messages, runId]);
  const questions = asked.filter((question) => !skipped.has(question.key));
  if (!questions.length || !(canSend(status) || status === "running")) return null;

  // Typed text wins over a picked option: it was written for this question.
  const answers = Object.fromEntries(
    questions.map(({ key }) => [key, typed[key]?.trim() || picked[key] || ""]),
  );
  const text = answerMessage(questions, answers);
  const ready = canSend(status);

  const send = async () => {
    if (!text || !ready || sending) return;
    setSending(true);
    try {
      await onSend(text);
    } finally {
      setSending(false);
    }
  };
  const skip = () => {
    for (const { key } of questions) skipped.add(key);
    setSkips((count) => count + 1);
  };

  return (
    <details className="open-questions" open>
      <summary className="open-questions__head">
        <Icon name="help" size={13} />
        <span className="open-questions__title">
          {t("openQuestions.title", { agent: agentName, count: questions.length })}
        </span>
        <span className="open-questions__hint">
          {ready ? t("openQuestions.hint.ready") : t("openQuestions.hint.running", { agent: agentName })}
        </span>
      </summary>
      <form
        className="open-questions__form"
        onSubmit={(event) => {
          event.preventDefault();
          void send();
        }}
      >
        {questions.map((question) => (
          <fieldset key={question.key} className="open-questions__item" disabled={sending}>
            <legend className="open-questions__question">{question.title}</legend>
            {question.options.length ? (
              <div className="open-questions__options">
                {question.options.map((option, index) => {
                  const on = !typed[question.key]?.trim() && picked[question.key] === option;
                  return (
                    <PlainButton
                      key={`${index}-${option}`}
                      className="open-questions__option"
                      aria-pressed={on}
                      isDisabled={sending}
                      onClick={() => {
                        setPicked((current) => ({ ...current, [question.key]: on ? "" : option }));
                        setTyped((current) => ({ ...current, [question.key]: "" }));
                      }}
                    >
                      {on ? <Icon name="check" size={12} /> : null}
                      <span>{option}</span>
                    </PlainButton>
                  );
                })}
              </div>
            ) : null}
            <TextInput
              label={t("openQuestions.input.label", { question: question.title })}
              isLabelHidden
              size="sm"
              value={typed[question.key] ?? ""}
              onChange={(value) => setTyped((current) => ({ ...current, [question.key]: value }))}
              placeholder={
                question.options.length ? t("openQuestions.input.other") : t("openQuestions.input.placeholder")
              }
              autoComplete="off"
              isDisabled={sending}
            />
          </fieldset>
        ))}
        <div className="open-questions__actions">
          <Button label={t("openQuestions.skip")} variant="ghost" size="sm" isDisabled={sending} onClick={skip} />
          <Button
            label={sending ? t("common.sending") : t("openQuestions.send")}
            variant="primary"
            size="sm"
            type="submit"
            icon={<Icon name="send" size={13} />}
            isDisabled={!text || !ready || sending}
            aria-busy={sending || undefined}
          />
        </div>
      </form>
    </details>
  );
}

/** The questions as they stand in the conversation, with what was offered. */
export function AskedQuestions({ questions }: { questions: OpenQuestion[] }): ReactNode {
  return (
    <div className="asked-questions">
      <p className="asked-questions__label">
        {t("openQuestions.asked", { count: questions.length })}
      </p>
      {questions.map((question) => (
        <div key={question.key} className="asked-questions__item">
          <p className="asked-questions__question">{question.title}</p>
          {question.options.length ? (
            <ul className="asked-questions__options">
              {question.options.map((option, index) => (
                <li key={`${index}-${option}`}>{option}</li>
              ))}
            </ul>
          ) : null}
        </div>
      ))}
    </div>
  );
}
