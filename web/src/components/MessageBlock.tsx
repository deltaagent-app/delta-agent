import { PersonAvatar } from "./PersonAvatar";
import { PlainButton } from "../lib/astryx";
import { memo, useMemo, useState, type ReactNode } from "react";
import type { Message } from "../lib/api";
import {
  oneLine,
  prettyJson,
  stripAnsi,
  truncate,
  tryParseJson,
} from "../lib/format";
import { serverText, t, type MessageKey } from "../i18n";
import { isChromeOnly, readTerminal, terminalLineCount } from "../lib/terminalText";
import { splitArtifactRefs } from "../lib/artifacts";
import { sameMessage } from "../lib/sameResponse";
import { splitImageRefs } from "../lib/images";
import { markSkillTokens, splitSkillRefs } from "../lib/skills";
import { ArtifactRefChips } from "./ArtifactPicker";
import { ImageThumbs } from "./ImageAttachments";
import { CopyButton } from "./CopyButton";
import { DiffBlock, isUnifiedDiff } from "./DiffBlock";
import { Icon } from "./Icon";
import { Markdown } from "./Markdown";
import { questionsIn } from "../lib/openQuestions";
import { AskedQuestions } from "./OpenQuestions";
import { SkillRefChips } from "./SkillMenu";

/** The one line that says what a tool call is about: its command, path or query. */
export function toolHint(content: string): string {
  const parsed = tryParseJson(content);
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    return oneLine(content, 96);
  }
  const record = parsed as Record<string, unknown>;
  const command = record.command;
  if (typeof command === "string") return oneLine(command, 96);
  if (Array.isArray(command)) return oneLine(command.map(String).join(" "), 96);
  for (const key of ["file_path", "filePath", "path", "query", "pattern", "description"]) {
    const value = record[key];
    if (typeof value === "string" && value) return oneLine(value, 96);
  }
  return oneLine(content, 96);
}

/** The content_msg code of a tool result the server trimmed (internal/orchestrator/trim_output.go). */
const OUTPUT_TRIMMED = "server.message.outputTrimmed";

/** Whether the server cut a tool result down to its first and last kilobyte. */
function isTrimmedOutput(message: Message): boolean {
  return message.kind === "tool_result" && message.content_msg?.code === OUTPUT_TRIMMED;
}

/**
 * Whether a tool result reports a failure. A trimmed result is no longer
 * whole JSON, but it keeps its start, where the error flag the transcript
 * adapters write comes first.
 */
function resultIsError(content: string, trimmed = false): boolean {
  if (trimmed && /^\s*\{\s*"(?:error|is_error|isError)"\s*:\s*true\b/.test(content)) return true;
  const parsed = tryParseJson(content);
  if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
    const record = parsed as Record<string, unknown>;
    if (record.is_error === true || record.isError === true || record.error) return true;
    if (typeof record.exit_code === "number" && record.exit_code !== 0) return true;
  }
  const head = content.trim().toLowerCase();
  return (
    head.startsWith("error:") ||
    head.startsWith("error ") ||
    head.startsWith("traceback") ||
    head.startsWith("fatal:") ||
    head.startsWith("panic:")
  );
}

/** Whether a message is a tool result that reports a failure. */
export function isFailedResult(message: Message): boolean {
  return message.kind === "tool_result" && resultIsError(message.content, isTrimmedOutput(message));
}

function terminalContent(content: string): { text: string; truncated: boolean } {
  const cleaned = stripAnsi(content).replace(/\r\n/g, "\n");
  const lines = cleaned.split("\n");
  const lineLimited = lines.slice(-400).join("\n");
  return {
    text: truncate(lineLimited, 16_000),
    truncated: lines.length > 400 || lineLimited.length > 16_000,
  };
}

/** Human sentences for the failure codes the server records on a task. */
function failureSentence(code: string): string {
  const sentences: Record<string, MessageKey> = {
    agent_start_timeout: "messageBlock.failure.agentStartTimeout",
    agent_exited: "messageBlock.failure.agentExited",
    agent_not_ready: "messageBlock.failure.agentNotReady",
    agent_not_idle: "messageBlock.failure.agentNotIdle",
    agent_pane_busy: "messageBlock.failure.agentPaneBusy",
    agent_prompt_stalled: "messageBlock.failure.agentPromptStalled",
    agent_blocked: "messageBlock.failure.agentBlocked",
    agent_location_unavailable: "messageBlock.failure.agentLocationUnavailable",
    agent_server_lost: "messageBlock.failure.agentServerLost",
    agent_oom_killed: "messageBlock.failure.agentOomKilled",
    pane_lost: "messageBlock.failure.paneLost",
    resume_failed: "messageBlock.failure.resumeFailed",
  };
  return t(Object.hasOwn(sentences, code) ? sentences[code] : "messageBlock.failure.default");
}

/**
 * A status line in the panel's language: the catalogue's wording of its
 * code, or the English a row written before the wording field existed (or by an older server)
 * carries.
 */
export function statusText(message: Message): string {
  return serverText(message.content_msg, message.content);
}

/**
 * Whether a status line repeats a failure code. A line with a code names it
 * only in its values (an error, a reason); an older line is read as English.
 */
export function statusMentions(message: Message, code: string): boolean {
  if (!code) return false;
  if (message.content_msg) {
    return Object.values(message.content_msg.params ?? {}).some((value) => String(value).includes(code));
  }
  return message.content.includes(code);
}

/** Whether a status line is an approval a project's rule answered. */
function isRuleAnswer(message: Message): boolean {
  return message.content_msg
    ? message.content_msg.code === "server.status.answeredByRule"
    : message.content.startsWith("Answered by rule:");
}

/**
 * Splits a task error into its machine code and the server's own detail.
 * The server stores a reason code, optionally followed by ": detail".
 */
export function failureCode(error: string | undefined): string {
  if (!error) return "";
  const head = error.split(":", 1)[0].trim();
  return /^[a-z][a-z0-9_]*$/.test(head) ? head : error.trim();
}

/** One human sentence for a failure, and the code to show beside it. */
export function describeFailure(error: string): { sentence: string; code: string } {
  const code = failureCode(error);
  return { sentence: failureSentence(code), code };
}

/** Why the run failed, said once, at the end of the conversation. */
export function FailureNotice({ error }: { error: string }): ReactNode {
  const { sentence, code } = describeFailure(error);
  return (
    <div className="conversation-notice conversation-notice--failure" data-tone="error" role="alert">
      <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
      <span className="conversation-notice__text">
        {sentence} <code className="conversation-notice__code">{code}</code>
      </span>
    </div>
  );
}

function Notice({
  tone,
  label,
  actorName,
  content,
}: {
  tone: "status" | "error";
  label: string;
  actorName?: string;
  content: string;
}): ReactNode {
  // Errors in the history are notes; the live failure is announced once by
  // FailureNotice, and new messages already reach the log's live region.
  return (
    <div className="conversation-notice" data-tone={tone} role="note">
      {tone === "error" ? (
        <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
      ) : null}
      <span className="conversation-notice__label person-name">
        {actorName ? <PersonAvatar name={actorName} /> : null}
        {label}
      </span>
      <span className="conversation-notice__text">{content}</span>
    </div>
  );
}

function ToolUse({ message }: { message: Message }): ReactNode {
  const pretty = prettyJson(message.content);
  return (
    <details className="tool-card" data-kind="tool-use">
      <summary className="tool-card__summary">
        <Icon name="chevron-right" size={12} className="tool-card__chevron" />
        <span className="tool-card__kind">{t("messageBlock.tool.kind")}</span>
        <span className="tool-card__name">{message.tool_name ?? t("messageBlock.tool.fallbackName")}</span>
        <span className="tool-card__hint">{toolHint(message.content)}</span>
      </summary>
      <div className="tool-card__body">
        <div className="tool-card__body-head">
          <span>{t("messageBlock.tool.input")}</span>
          <CopyButton value={pretty} label={t("messageBlock.tool.copyInput")} />
        </div>
        <pre className="tool-card__code">{pretty}</pre>
      </div>
    </details>
  );
}

function ToolResult({ message }: { message: Message }): ReactNode {
  const trimmed = isTrimmedOutput(message);
  const isError = isFailedResult(message);
  const pretty = prettyJson(message.content);
  const hint = oneLine(message.content, 92);
  const trimNote = trimmed ? serverText(message.content_msg, t("messageBlock.result.trimmed")) : "";
  return (
    <details className="tool-card" data-kind="tool-result" data-error={isError} open={isError}>
      <summary className="tool-card__summary">
        <Icon name="chevron-right" size={12} className="tool-card__chevron" />
        <span className="tool-card__kind">{t("messageBlock.result.kind")}</span>
        {isError ? (
          <span className="tool-card__error-badge">
            <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
            {t("messageBlock.result.error")}
          </span>
        ) : null}
        <span className="tool-card__hint">{hint}</span>
        {trimmed ? (
          <span className="tool-card__tag" title={trimNote}>
            {t("messageBlock.result.trimmedTag")}
          </span>
        ) : null}
      </summary>
      <div className="tool-card__body">
        <div className="tool-card__body-head">
          <span>{t("messageBlock.result.output")}</span>
          <CopyButton value={pretty} label={t("messageBlock.result.copy")} />
        </div>
        {trimmed ? <p className="tool-card__note">{trimNote}</p> : null}
        <pre className={`tool-card__code ${isError ? "is-error" : ""}`}>{pretty}</pre>
      </div>
    </details>
  );
}

/**
 * Agent output captured from a terminal pane.
 *
 * It reads as the agent's reply: the TUI frame, the input box, the echoed
 * prompt, spinners and the status footer are removed, and the rest is reflowed
 * into paragraphs. What the pane says about itself (model, elapsed time,
 * checkout, context usage) becomes metadata under the message, in a smaller,
 * quieter register, so the reply itself is all that reads as message text. The
 * exact snapshot stays one click away.
 */
export function AgentOutput({
  messages,
  echo,
}: {
  messages: Message[];
  /** Text the reader already sees as their own message; never repeated here. */
  echo?: string[];
}): ReactNode {
  const raw = useMemo(
    () =>
      messages
        .map((message) => message.content.trim())
        .filter(Boolean)
        .join("\n"),
    [messages],
  );
  const reading = useMemo(() => readTerminal(raw, { echo }), [raw, echo]);
  const { text, truncated } = terminalContent(raw);
  const lines = terminalLineCount(raw);
  const [open, setOpen] = useState(false);

  return (
    <div className="agent-output" data-open={open}>
      {isChromeOnly(reading.body) ? (
        <p className="agent-output__empty">
          {t("messageBlock.output.chromeOnly")}
        </p>
      ) : (
        <div className="agent-output__body">
          {reading.body.map((segment, index) => (
            <p
              key={`${index}-${segment.kind}`}
              className={
                segment.kind === "paragraph" ? "agent-output__p" : "agent-output__line"
              }
            >
              {segment.text}
            </p>
          ))}
        </div>
      )}

      {reading.meta.length ? (
        <ul className="agent-output__meta" aria-label={t("messageBlock.output.metaLabel")}>
          {reading.meta.map((item) => (
            <li className="agent-output__meta-item" key={`${item.label}-${item.text}`}>
              <span className="agent-output__meta-label">{item.label}</span>
              <span className="agent-output__meta-value">{item.text}</span>
            </li>
          ))}
        </ul>
      ) : null}

      <div className="agent-output__foot">
        <PlainButton
          className="agent-output__toggle"
          aria-expanded={open}
          onClick={() => setOpen((value) => !value)}
        >
          <Icon name="chevron-right" size={12} className="agent-output__chevron" />
          {open ? t("messageBlock.output.hide") : t("messageBlock.output.show")}
        </PlainButton>
        <span className="agent-output__meta-line">
          {t("messageBlock.output.lines", { count: lines })}
        </span>
        <CopyButton value={text} label={t("messageBlock.output.copy")} />
      </div>

      {open ? (
        <div className="agent-output__raw-wrap">
          <pre className="agent-output__raw">{text}</pre>
          {truncated ? (
            <p className="agent-output__raw-note">
              {t("messageBlock.output.truncated")}
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

function toolDiffContent(content: string): string | null {
  if (isUnifiedDiff(content)) return content;
  const parsed = tryParseJson(content);
  if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
    const record = parsed as Record<string, unknown>;
    for (const key of ["patch", "diff", "unified_diff"]) {
      const value = record[key];
      if (typeof value === "string" && isUnifiedDiff(value)) return value;
    }
  }
  return null;
}

function ThinkingBlock({ content }: { content: string }): ReactNode {
  const lineCount = content.split("\n").length;
  return (
    <details className="thinking-block">
      <summary className="thinking-block__summary">
        <Icon name="chevron-right" size={12} className="thinking-block__chevron" />
        <span>{t("messageBlock.thinking")}</span>
        <span className="thinking-block__meta">
          {t("messageBlock.thinking.lines", { count: lineCount })}
        </span>
      </summary>
      <div className="thinking-block__body">{content}</div>
    </details>
  );
}

function MessageBody({ message }: { message: Message }): ReactNode {
  if (message.kind === "thinking") {
    return <ThinkingBlock content={message.content} />;
  }
  if (message.kind === "tool_use") {
    const asked = questionsIn(message);
    if (asked.length) return <AskedQuestions questions={asked} />;
    const diff = toolDiffContent(message.content);
    if (diff) {
      return <DiffBlock content={diff} toolName={message.tool_name} collapsed />;
    }
    return <ToolUse message={message} />;
  }
  if (message.kind === "tool_result") {
    return <ToolResult message={message} />;
  }
  if (message.kind === "terminal") {
    return <AgentOutput messages={[message]} />;
  }
  if (message.kind === "diff") {
    return <DiffBlock content={message.content} />;
  }
  if (message.kind === "status") {
    // An approval a project's rule answered says so in its label;
    // one a person's action wrote names them.
    const label = isRuleAnswer(message) ? t("messageBlock.notice.rule") : t("messageBlock.notice.status");
    return (
      <Notice
        tone="status"
        label={message.actor_name ? t("messageBlock.notice.by", { label, name: message.actor_name }) : label}
        actorName={message.actor_name}
        content={statusText(message)}
      />
    );
  }
  if (message.kind === "error") {
    return <Notice tone="error" label={t("messageBlock.notice.error")} content={message.content} />;
  }
  if (message.role === "user") {
    return <UserText message={message} />;
  }
  if (message.role === "system") {
    return <Notice tone="status" label={t("messageBlock.notice.system")} content={message.content} />;
  }
  return <Markdown content={message.content} streaming={message.partial} />;
}

/** True for a message the human sent with POST /api/tasks/{id}/handback. */
export function isHandbackMessage(content: string): boolean {
  return content.startsWith("## Subtask outcome:");
}

/**
 * A user message. The lists Platform appends render as chips: requested
 * skills (their /name tokens marked in the text), referenced artifacts (as
 * links) and attached images (as thumbnails). They are appended in that
 * order, so they are split off in reverse.
 */
function UserText({ message }: { message: Message }): ReactNode {
  const { parts, skills, refs, images } = useMemo(() => {
    const attached = splitImageRefs(message.content);
    const artifacts = splitArtifactRefs(attached.text);
    const requested = splitSkillRefs(artifacts.text);
    return {
      parts: markSkillTokens(requested.text, requested.skills),
      skills: requested.skills,
      refs: artifacts.refs,
      images: attached.images,
    };
  }, [message.content]);
  // A subtask handback is composed Markdown with a fixed heading; it reads
  // as a document, marked so it is not mistaken for something the human typed.
  if (isHandbackMessage(message.content)) {
    return (
      <div className="message-text message-text--user message-text--handback">
        <span className="handback-badge">
          <Icon name="send" size={11} />
          {t("messageBlock.handback.badge")}
        </span>
        <Markdown content={parts.map((part) => part.text).join("")} />
        {refs.length ? <ArtifactRefChips className="message-text__refs" refs={refs} /> : null}
        {images.length ? <ImageThumbs className="message-text__images" images={images} /> : null}
      </div>
    );
  }
  return (
    <div
      className={`message-text message-text--user ${message.partial ? "message-text--partial" : ""}`.trim()}
    >
      {parts.map((part, index) =>
        part.skill ? (
          <span key={index} className="skill-token" title={`${part.skill.label} → ${part.skill.file}`}>
            {part.text}
          </span>
        ) : (
          part.text
        ),
      )}
      {skills.length ? <SkillRefChips className="message-text__refs" skills={skills} /> : null}
      {refs.length ? <ArtifactRefChips className="message-text__refs" refs={refs} /> : null}
      {images.length ? <ImageThumbs className="message-text__images" images={images} /> : null}
    </div>
  );
}

/**
 * One message of a conversation. It renders again only when the message
 * itself changed, so a new message, a task update or the page's clock leaves
 * the others (and their Markdown) alone.
 */
export const MessageBlock = memo(function MessageBlock({ message }: { message: Message }): ReactNode {
  const body = <MessageBody message={message} />;
  if (!message.partial) return body;
  // Text messages place the caret at the end of the rendered content; other
  // kinds get it after the block so streaming tool output stays legible.
  if (message.role === "assistant" && message.kind === "text") return body;
  if (message.role === "user") return body;
  return (
    <div className="message-partial" data-streaming="true">
      {body}
      <span className="stream-caret" aria-hidden="true" />
    </div>
  );
}, (previous, next) => sameMessage(previous.message, next.message));
