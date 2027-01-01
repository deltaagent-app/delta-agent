import { useId, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { toast } from "../hooks/useToasts";
import { t, tRich } from "../i18n";
import { answerSandboxQuestion, errorMessage, type SandboxAnswer, type SandboxQuestion } from "../lib/api";
import { formatDateTime, formatRelative } from "../lib/format";
import { askedHost } from "../lib/sandboxAsk";
import { isAdmin, useViewer } from "../lib/viewer";
import { Icon } from "./Icon";

/*
 * What a sandboxed task asks: a host nobody listed, or a push of its branch.
 * The host, the reason and what the agent was doing are text that nobody
 * checked, so they show as plain text in a mono face, never as markup or a link.
 */

function answeredText(question: SandboxQuestion, notified: boolean): string {
  if (question.kind === "push") {
    if (question.status === "denied") return t("sandboxAsk.toast.pushRefused", { branch: question.branch ?? "" });
    return question.outcome
      ? t("sandboxAsk.toast.pushFailed", { branch: question.branch ?? "", reason: question.outcome })
      : t("sandboxAsk.toast.pushed", { branch: question.branch ?? "" });
  }
  const host = askedHost(question);
  if (question.status === "denied") return t("sandboxAsk.toast.refused", { host });
  return notified ? t("sandboxAsk.toast.open", { host }) : t("sandboxAsk.toast.openLater", { host });
}

/** Text of the agent's, in a well of its own; it scrolls by keyboard too. */
function Untrusted({ label, text }: { label: string; text?: string }): ReactNode {
  if (!text) return null;
  return (
    <>
      <p className="sandbox-ask__line">{label}</p>
      <p className="secret-request__reason" tabIndex={0} aria-label={label}>{text}</p>
    </>
  );
}

function Question({ question, busy, onAnswer }: {
  question: SandboxQuestion;
  busy: SandboxAnswer | null;
  onAnswer: (answer: SandboxAnswer, byKeyboard: boolean) => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const titleId = useId();
  const push = question.kind === "push";
  const choice = (answer: SandboxAnswer, label: string, icon?: "check" | "close") => (
    <Button
      label={busy === answer ? t("common.sending") : label}
      size="sm"
      icon={icon ? <Icon name={icon} size={13} /> : undefined}
      isDisabled={busy !== null}
      onClick={(event) => onAnswer(answer, event.detail === 0)}
    />
  );
  return (
    <div className="secret-request sandbox-ask" role="group" aria-labelledby={titleId} tabIndex={-1} data-question={question.id}>
      <div className="secret-request__head">
        <Icon name={push ? "branch" : "globe"} size={14} />
        <p className="secret-request__title" id={titleId}>
          {push
            ? tRich("sandboxAsk.push.title", { branch: <bdi className="mono secret-request__name">{question.branch}</bdi> })
            : tRich("sandboxAsk.host.title", { host: <bdi className="mono secret-request__name">{askedHost(question)}</bdi> })}
        </p>
        <span className="secret-request__when" title={formatDateTime(question.created_at)}>
          {formatRelative(question.created_at)}
        </span>
      </div>
      {question.private ? (
        <p className="sandbox-ask__private">
          <Icon name="warning" size={13} />
          <span>
            {question.own_machine
              ? t("sandboxAsk.host.own", { address: question.address ?? "" })
              : t("sandboxAsk.host.private", { address: question.address ?? "" })}
          </span>
        </p>
      ) : null}
      {push ? (
        <p className="sandbox-ask__line">
          {t("sandboxAsk.push.what", { commit: (question.commit ?? "").slice(0, 8), count: question.commits ?? 0 })}
        </p>
      ) : null}
      <Untrusted label={t("sandboxAsk.reason.label")} text={question.reason} />
      <Untrusted label={t("sandboxAsk.doing.label")} text={question.doing} />
      <div className="secret-request__actions">
        {choice("task", push ? t("sandboxAsk.push.yes") : t("sandboxAsk.forTask"), "check")}
        {!push && admin ? choice("project", t("sandboxAsk.forProject")) : null}
        {choice("no", t("sandboxAsk.no"), "close")}
        <span className="secret-request__note">{push ? t("sandboxAsk.push.note") : t("sandboxAsk.host.note")}</span>
      </div>
    </div>
  );
}

/**
 * Where the keyboard goes on once a question is answered, as its buttons go
 * with it: the next question, else the message box or title of the task's page,
 * else the next card of the dashboard.
 */
function nextFocus(root: HTMLElement | null, answered: string): HTMLElement | null {
  const find = (within: ParentNode | null | undefined, selector: string) =>
    [...(within?.querySelectorAll<HTMLElement>(selector) ?? [])];
  const open = (group: HTMLElement) => group.dataset.question !== answered;
  const card = root?.closest(".call");
  return find(root, "[data-question]").find(open)
    ?? find(root?.closest(".task-dock"), "textarea:not(:disabled)")[0]
    ?? (root?.closest(".task-dock") ? find(document, ".task-header__title")[0] : undefined)
    ?? (card ? find(document, ".call [data-question], [data-dashboard-nav]").find((item) => !card.contains(item)) : undefined)
    ?? null;
}

/** The given questions, each with its answers. */
export function SandboxQuestionCards({ questions, onChanged }: {
  questions: SandboxQuestion[];
  onChanged: () => void;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const [busy, setBusy] = useState<{ id: string; answer: SandboxAnswer } | null>(null);
  const answer = async (question: SandboxQuestion, given: SandboxAnswer, byKeyboard: boolean) => {
    if (busy) return;
    setBusy({ id: question.id, answer: given });
    try {
      const result = await answerSandboxQuestion(question.id, given);
      const text = answeredText(result.question, result.notified);
      if (result.question.status === "allowed" && result.question.outcome) toast.error(text);
      else toast.success(text);
      if (byKeyboard) nextFocus(root.current, question.id)?.focus();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
      onChanged();
    }
  };
  return (
    <div className="sandbox-asks" ref={root}>
      {questions.map((question) => (
        <Question
          key={question.id}
          question={question}
          busy={busy?.id === question.id ? busy.answer : null}
          onAnswer={(given, byKeyboard) => void answer(question, given, byKeyboard)}
        />
      ))}
    </div>
  );
}

/** The same above a message box: the agent waits on the person here as it does on a dialog. */
export function SandboxAsk({ questions, onChanged }: {
  questions: SandboxQuestion[];
  onChanged: () => void;
}): ReactNode {
  return (
    <>
      {/* Here before the first question, so that a screen reader hears it arrive. */}
      <p className="sr-only" role="status">
        {questions.length ? t("sandboxAsk.announce", { count: questions.length }) : ""}
      </p>
      {questions.length ? (
        <section className="secret-consent" aria-label={t("sandboxAsk.label")}>
          <SandboxQuestionCards questions={questions} onChanged={onChanged} />
        </section>
      ) : null}
    </>
  );
}

/** On a task in a list: its sandbox asks something. Renders nothing at zero. */
export function SandboxAskChip({ count }: { count?: number }): ReactNode {
  if (!count) return null;
  return (
    <span className="waiting-chip" title={t("sandboxAsk.chip.title", { count })}>
      <Icon name="globe" size={11} />
      {t("sandboxAsk.chip.label")}
    </span>
  );
}

/** What became of a question, as a sentence part. */
export function sandboxAnswerText({ kind, status, scope, outcome }: SandboxQuestion): string {
  switch (status) {
    case "pending": return t("sandboxAsk.status.pending");
    case "denied": return t("sandboxAsk.status.denied");
    case "allowed":
      if (kind === "push") return outcome ? t("sandboxAsk.status.notPushed", { reason: outcome }) : t("sandboxAsk.status.pushed");
      return scope === "project" ? t("sandboxAsk.status.project") : t("sandboxAsk.status.task");
  }
  return status;
}
