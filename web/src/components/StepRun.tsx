import type { ReactNode } from "react";
import type { Message } from "../lib/api";
import { t } from "../i18n";
import { questionsIn } from "../lib/openQuestions";
import { Icon } from "./Icon";
import { isFailedResult, MessageBlock, toolHint } from "./MessageBlock";

/** What an agent does between its texts: tool calls, their output and its thinking. */
export function isStep(message: Message): boolean {
  if (message.kind === "tool_use") return !questionsIn(message).length;
  return message.kind === "tool_result" || message.kind === "thinking";
}

/** A group's messages in order, with each row of two or more steps taken together. */
export function foldSteps(messages: Message[]): Message[][] {
  const parts: Message[][] = [];
  for (const message of messages) {
    const last = parts[parts.length - 1];
    if (last && isStep(message) && isStep(last[0])) last.push(message);
    else parts.push([message]);
  }
  return parts;
}

/** Opens what an element is folded in, so that it can be scrolled to. */
export function unfold(element: HTMLElement): void {
  for (let fold = element.parentElement?.closest("details"); fold; fold = fold.parentElement?.closest("details")) {
    fold.open = true;
  }
}

/**
 * A row of steps as one line on a phone: how many there are, and the latest
 * tool call, which is what a working agent is doing now. Opened, it shows the
 * same cards a wider screen shows.
 */
export function StepRun({ messages }: { messages: Message[] }): ReactNode {
  const calls = messages.filter((message) => message.kind === "tool_use");
  const latest = calls[calls.length - 1];
  const failed = messages.filter(isFailedResult).length;
  return (
    <details className="step-run">
      <summary className="step-run__summary">
        <Icon name="chevron-right" size={12} className="step-run__chevron" />
        <span className="step-run__count">
          {calls.length
            ? t("stepRun.calls", { count: calls.length })
            : t("stepRun.steps", { count: messages.length })}
        </span>
        {latest ? (
          <span className="step-run__latest">
            {latest.tool_name ?? t("messageBlock.tool.fallbackName")} {toolHint(latest.content)}
          </span>
        ) : null}
        {failed ? <span className="step-run__failed">{t("stepRun.failed", { count: failed })}</span> : null}
      </summary>
      <div className="step-run__body">
        {messages.map((message) => (
          <div className="message-anchor" id={`msg-${message.id}`} key={message.id}>
            <MessageBlock message={message} />
          </div>
        ))}
      </div>
    </details>
  );
}
