import { memo, useMemo, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { ChatMessage, ChatMessageBubble, ChatSystemMessage } from "@astryxdesign/core/Chat";
import { Citation } from "@astryxdesign/core/Citation";
import { CopyButton } from "../../components/CopyButton";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { Markdown } from "../../components/Markdown";
import { t } from "../../i18n";
import { reportHref } from "../../lib/agentReports";
import { errorCode, type AgentMessage, type ChatChoice, type ChatRun, type TaskNews, type TurnResearch, type TurnSchedule } from "../../lib/api";
import { choiceProblem } from "../../lib/chatChoice";
import { replySources, suggestedReplies, turnFailure, unasked, wasRead, type ChatTurn, type SendProblem } from "../../lib/agentChat";
import { formatDateTime, formatResetTime, formatRunTime, formatTokenCount } from "../../lib/format";
import { speechText, startReading, stopReading, useCanReadAloud, useReading } from "../../lib/readAloud";
import { Link, useNavigate } from "../../lib/router";
import { taskCardId } from "../../lib/taskCards";
import { RequestAdviceLines } from "./RequestAdvice";
import { AgentActions } from "./AgentActions";
import { UsedNotes } from "./AgentNotes";
import { AgentPlans } from "./PlanOutline";
import { FileReplyAction, ReplyProposals } from "./ProposalDrafts";
import { CitedMarkdown, UsedSources } from "./WorkSources";
import { FileSources } from "./FileInputs";
import { accountFailureText, choiceProblemText, OtherAccounts, RunNote, type ChatModelControl } from "./ChatModel";
import { SuggestedAnswers } from "./SuggestedAnswers";
import { useTaskCards } from "./TaskCard";
import { ResearchNote, researchProgress } from "./WebResearch";

/** What a turn's controls do; the pane owns sending and the composer. */
export interface TurnHandlers {
  /** Ask the same question again as a new turn. */
  retry: (content: string) => void;
  /** Go on from a stopped turn's partial reply, by its turn number. */
  resume: (turn: number) => void;
  /** Put text in the composer to change it before sending. */
  edit: (content: string) => void;
  /** Send a suggested answer as the next message; the composer keeps its draft. */
  answer: (content: string) => void;
  /** Read the thread again, after one of its actions was decided. */
  reload: () => void;
  /** A plan was discarded and its outline is gone. */
  planGone: () => void;
  /** Starts an agent for a project the built-in Agent created; undefined when there is nothing to offer. */
  agentOffer: (projectId: string) => (() => void) | undefined;
}

function Time({ iso }: { iso: string }): ReactNode {
  return <time dateTime={iso} title={formatDateTime(iso)}>{formatDateTime(iso)}</time>;
}

/** Why a turn failed, in words that say what to do next. `run` names the account it was to run on. */
export function FailureText({ code, admin, run }: { code: string | undefined; admin: boolean; run?: ChatRun }): ReactNode {
  // Only a scheduled run records a refused choice: it was skipped.
  const refused = choiceProblem(code);
  if (refused) return t("agentChat.failure.skippedChoice", { reason: choiceProblemText(refused) });
  switch (turnFailure(code)) {
    case "credentials_unavailable":
      return (
        <>
          {run ? accountFailureText("credentials_unavailable", run) : t("agentChat.failure.credentials")}{" "}
          {admin ? <Link to="/settings#agent-platforms">{t("agentChat.failure.credentialsLink")}</Link> : null}
        </>
      );
    case "provider_disabled":
      return (
        <>
          {run?.kind === "codex" ? t("chatModel.failure.codexDisabled") : t("agentChat.failure.disabled")}{" "}
          {admin ? <Link to="/settings#agent-platforms">{t("agentChat.failure.credentialsLink")}</Link> : null}
        </>
      );
    case "isolation_unavailable":
      // Health lists the server log, which names the check that failed.
      return (
        <>
          {run?.kind === "codex" ? t("chatModel.failure.codexIsolation") : t("agentChat.failure.isolation")}{" "}
          {admin ? <Link to="/settings#health">{t("dashboard.runtime.openHealth")}</Link> : null}
        </>
      );
    case "usage_exhausted":
      return run ? accountFailureText("usage_exhausted", run) : t("agentChat.failure.usage");
    case "platform_budget_reached":
      return (
        <>
          {run?.resets_at
            ? t("agentChat.failure.budgetUntil", { time: formatResetTime(run.resets_at) })
            : t("agentChat.failure.budget")}{" "}
          {admin ? <Link to="/platform">{t("agentChat.failure.budgetLink")}</Link> : null}
        </>
      );
    case "automation_budget_reached":
      return (
        <>
          {t("agentChat.failure.automationBudget")}{" "}
          {admin ? <Link to="/platform">{t("agentChat.failure.budgetLink")}</Link> : null}
        </>
      );
    case "provider_failed":
      return run?.kind === "codex" ? t("chatModel.failure.codexFailed") : t("agentChat.failure.provider");
    case "interrupted":
      return t("agentChat.failure.interrupted");
    case "paused":
      return t("agentChat.failure.paused");
    case "agent_paused":
      return t("agentChat.failure.agentPaused");
    case "missed":
      return t("agentChat.failure.missed");
    case "busy":
      return t("agentChat.failure.busy");
    case "account_off":
      return t("agentChat.failure.accountOff");
    case "reports_full":
      return t("agentChat.failure.reportsFull");
    case "agent_off":
      return t("agentChat.failure.agentOff");
    case "unreadable":
      return t("agentReport.failure.unreadable");
    case "too_long":
      return t("agentReport.failure.tooLong");
    default:
      return t("agentChat.failure.unknown");
  }
}

/** What went wrong with a send that never reached the server's turn. */
export function sendProblemText(problem: SendProblem): string {
  switch (problem) {
    case "offline":
      return t("agentChat.send.offline");
    case "paused":
      return t("agentChat.send.paused");
    case "busy":
      return t("agentChat.send.busy");
    case "conflict":
      return t("agentChat.send.conflict");
    case "choice":
      return t("agentChat.send.choice");
    case "invalid":
      return t("agentChat.send.invalid");
    case "missing":
      return t("agentChat.send.missing");
    case "forbidden":
      return t("agentChat.send.forbidden");
    default:
      return t("agentChat.send.other");
  }
}

/** The schedule's mark already names the minute a run on time was asked. */
function ranOnTime({ schedule, created_at }: Pick<AgentMessage, "created_at" | "schedule">): boolean {
  return Boolean(schedule?.due_at) && Date.parse(created_at) - Date.parse(schedule?.due_at ?? "") < 60_000;
}

/** Marks a question a schedule asked: when it was due, and what it stands for. */
function ScheduleMark({ schedule }: { schedule: TurnSchedule }): ReactNode {
  return (
    <span className="agent-msg__schedule">
      <Icon name="clock" size={12} />
      {schedule.due_at ? t("agentChat.schedule.due", { time: formatRunTime(schedule.due_at) }) : t("agentChat.schedule.byHand")}
      {schedule.missed ? ` · ${t("agentChat.schedule.missed", { count: schedule.missed })}` : ""}
    </span>
  );
}

/** What had happened to a task when an automatic turn began. */
function newsText({ event, title }: TaskNews): string {
  switch (event) {
    case "review":
      return t("agentFollowUp.news.review", { title });
    case "failed":
      return t("agentFollowUp.news.failed", { title });
    case "question":
      return t("agentFollowUp.news.question", { title });
    case "answered":
      return t("agentFollowUp.news.answered", { title });
    case "limit":
      return t("agentFollowUp.news.limit", { title });
    case "merged":
      return t("agentFollowUp.news.merged", { title });
    case "checks":
      return t("agentFollowUp.news.checks", { title });
    case "bake_off":
      return t("agentFollowUp.news.bakeOff", { title });
    default:
      return t("agentFollowUp.news.stuck", { title });
  }
}

/** Where an automatic turn is on the page, for the cards that point at it. */
export const turnId = (seq: number) => `agent-turn-${seq}`;

/** In place of a question: nobody typed this turn, news of the agent's tasks started it. */
function FollowUpMark({ seq, tasks = [], at }: { seq: number; tasks?: TaskNews[]; at: string }): ReactNode {
  const navigate = useNavigate();
  const { showRequest } = useTaskCards();
  const show = (task: string) => {
    if (showRequest(task)) return;
    const card = document.getElementById(taskCardId(task));
    // Its card can be among the earlier messages that are not shown.
    if (!card) return navigate(`/tasks/${encodeURIComponent(task)}`);
    card.scrollIntoView({ block: "center" });
    card.focus({ preventScroll: true });
  };
  return (
    <ChatSystemMessage className="agent-auto">
      <div className="agent-auto__body" id={turnId(seq)} tabIndex={-1}>
        <span className="agent-auto__head">
          <Icon name="bell" size={12} />
          <span>{t("agentFollowUp.mark")}</span>
          <Time iso={at} />
        </span>
        {tasks.length ? (
          <ul className="agent-auto__news">
            {tasks.map((task) => (
              <li key={`${task.id}:${task.event}`}>
                <button type="button" className="agent-auto__task" title={t("agentFollowUp.show")} onClick={() => show(task.id)}>
                  {newsText(task)}
                </button>
              </li>
            ))}
          </ul>
        ) : <span>{t("agentFollowUp.news.hidden")}</span>}
      </div>
    </ChatSystemMessage>
  );
}

function UserMessage({
  message,
  writable,
  handlers,
  status,
}: {
  message: Pick<AgentMessage, "content" | "created_at" | "schedule">;
  writable: boolean;
  handlers: TurnHandlers;
  status?: ReactNode;
}): ReactNode {
  return (
    <ChatMessage sender="user">
      <ChatMessageBubble
        metadata={
          <span className="agent-msg__meta">
            {message.schedule ? <ScheduleMark schedule={message.schedule} /> : null}
            {status ?? (message.created_at && !ranOnTime(message) ? <Time iso={message.created_at} /> : null)}
            <span className="agent-msg__actions">
              <CopyButton value={message.content} label={t("agentChat.copyMessage")} />
              {writable ? (
                <IconButton
                  label={t("agentChat.edit")}
                  tooltip={t("agentChat.edit")}
                  variant="ghost"
                  size="sm"
                  icon={<Icon name="edit" size={13} />}
                  onClick={() => handlers.edit(message.content)}
                />
              ) : null}
            </span>
          </span>
        }
      >
        <p className="agent-msg__text">{message.content}</p>
      </ChatMessageBubble>
    </ChatMessage>
  );
}

/** The answer so far, or a lit lamp while the first words are on their way. */
function PendingReply({ name, draft, research }: { name: string; draft?: string; research?: TurnResearch }): ReactNode {
  return (
    <ChatMessage sender="assistant" name={name}>
      <ChatMessageBubble variant="ghost" width="100%">
        {draft ? (
          <Markdown content={draft} streaming className="agent-msg__md" />
        ) : (
          <p className="agent-msg__thinking">
            <span className="lamp" data-status="running" data-lit="true" data-flash="true" aria-hidden="true" />
            <span className="agent-msg__progress">{researchProgress(research)}</span>
          </p>
        )}
      </ChatMessageBubble>
    </ChatMessage>
  );
}

function Sources({ content, research }: { content: string; research?: TurnResearch }): ReactNode {
  const sources = useMemo(() => replySources(content), [content]);
  if (!sources.length) return null;
  return (
    <section className="agent-sources" aria-label={t("agentChat.sources")}>
      <h3 className="agent-sources__title">{t("agentChat.sources")}</h3>
      <ol className="agent-sources__list">
        {sources.map((source, index) => (
          <li key={source.url}>
            <Citation
              number={index + 1}
              variant="label"
              source={{ title: source.title, url: source.url, icon: <Icon name="link" size={12} /> }}
            />
            <span className="agent-sources__host">{source.host}</span>
            {/* With web research on, a link says whether its page was read. */}
            {research && !wasRead(source.url, research) ? (
              <span className="agent-sources__host">{t("webResearch.notOpened")}</span>
            ) : null}
          </li>
        ))}
      </ol>
    </section>
  );
}

function Usage({ opener }: { opener: AgentMessage }): ReactNode {
  const usage = opener.usage;
  const total = (usage?.input_tokens ?? usage?.input ?? 0) + (usage?.output_tokens ?? usage?.output ?? 0);
  if (!usage || !total) return null;
  const tokens = formatTokenCount(total);
  return (
    <span className="agent-msg__usage" title={usage.model || undefined}>
      {t("agentChat.usage", { tokens })}
    </span>
  );
}

/** Reads a reply aloud with a voice of this device, or stops it. Absent without one. */
function ReadAloud({ id, content }: { id: string; content: string }): ReactNode {
  const canRead = useCanReadAloud();
  const reading = useReading() === id;
  if (!canRead) return null;
  const label = reading ? t("agentChat.readStop") : t("agentChat.readAloud");
  return (
    <IconButton
      label={label}
      tooltip={label}
      variant="ghost"
      size="sm"
      aria-pressed={reading}
      icon={<Icon name={reading ? "stop" : "volume"} size={13} />}
      onClick={() => {
        if (reading) stopReading();
        else startReading(id, speechText(content, t("agentChat.readCode")));
      }}
    />
  );
}

function Reply({
  agentName,
  threadId,
  reply,
  opener,
  latest,
  writable,
  busy,
  handlers,
}: {
  agentName: string;
  threadId: string;
  reply: AgentMessage;
  opener: AgentMessage;
  latest: boolean;
  writable: boolean;
  busy: boolean;
  handlers: TurnHandlers;
}): ReactNode {
  const saved = opener.schedule;
  // A stopped reply's last list may be half a menu: it offers nothing to pick.
  const suggestions = useMemo(
    () => (latest && writable && !reply.stopped ? suggestedReplies(reply.content) : []),
    [latest, writable, reply.stopped, reply.content],
  );
  return (
    <ChatMessage sender="assistant" name={agentName}>
      <ChatMessageBubble
        variant="ghost"
        width="100%"
        metadata={
          <span className="agent-msg__meta">
            {reply.stopped ? (
              <span className="agent-msg__stopped">
                <span className="lamp" data-status="stopped" aria-hidden="true" />
                {t("agentChat.stoppedLabel")}
              </span>
            ) : null}
            <Time iso={reply.created_at} />
            <RunNote run={opener.run} />
            <Usage opener={opener} />
            <span className="agent-msg__actions">
              <CopyButton value={reply.content} label={t("agentChat.copyReply")} />
              <ReadAloud id={`reply-${reply.seq}`} content={reply.content} />
              <FileReplyAction reply={reply} writable={writable} />
              {/* Report and triage hand-offs join Copy here. */}
            </span>
          </span>
        }
      >
        <CitedMarkdown content={reply.content} sources={opener.sources} className="agent-msg__md" />
        {saved?.report_id ? (
          <Link to={reportHref(threadId, saved.report_id)} className="agent-msg__report">
            <Icon name="file" size={13} />
            {t("agentChat.schedule.report", { number: saved.revision ?? 1 })}
          </Link>
        ) : null}
        <Sources content={reply.content} research={opener.research} />
        <ResearchNote research={opener.research} />
        <UsedSources sources={opener.sources} />
        <UsedNotes notes={opener.notes} />
        <FileSources content={reply.content} />
        <SuggestedAnswers answers={suggestions} disabled={busy} onSend={handlers.answer} />
        <ReplyProposals reply={reply} writable={writable} />
      </ChatMessageBubble>
    </ChatMessage>
  );
}

/** A turn that ended without a full reply: stopped or failed, with what to do. */
function Unanswered({
  opener,
  partial,
  attempts,
  writable,
  admin,
  handlers,
  model,
}: {
  opener: AgentMessage;
  /** The text streamed before the stop is kept above. */
  partial: boolean;
  attempts: number;
  writable: boolean;
  admin: boolean;
  handlers: TurnHandlers;
  model: ChatModelControl;
}): ReactNode {
  const failed = opener.state === "failed";
  // Never a silent switch: the person picks the account that answers instead.
  const elsewhere = failed && !opener.follow_up && ["usage_exhausted", "credentials_unavailable", "platform_budget_reached"].includes(opener.failure ?? "");
  return (
    <div className="agent-notice" data-tone={failed ? "failed" : "stopped"} data-waits={failed ? "reply_failed" : undefined} role={failed ? "alert" : undefined}>
      <span
        className="lamp"
        data-status={failed ? "failed" : "stopped"}
        data-lit={failed ? "true" : undefined}
        aria-hidden="true"
      />
      <p className="agent-notice__text">
        {failed ? (
          <FailureText code={opener.failure} admin={admin} run={opener.run} />
        ) : partial && writable ? (
          t("agentChat.stoppedPartial")
        ) : (
          t("agentChat.stopped")
        )}
        {attempts > 1 ? <span className="agent-notice__meta"> {t("agentChat.attempts", { count: attempts })}</span> : null}
      </p>
      {writable ? (
        <span className="agent-notice__actions">
          {partial ? (
            <Button
              label={t("agentChat.continue")}
              size="sm"
              variant="secondary"
              icon={<Icon name="play" size={13} />}
              onClick={() => handlers.resume(opener.seq)}
            />
          ) : null}
          {/* Nobody typed an automatic turn's opener: sending it again would put it in the person's mouth. */}
          {opener.follow_up ? null : (
            <Button
              label={t("agentChat.retry")}
              size="sm"
              variant="secondary"
              icon={<Icon name="retry" size={13} />}
              onClick={() => handlers.retry(opener.content)}
            />
          )}
          {elsewhere ? <OtherAccounts control={model} not={opener.run} again onUsed={() => handlers.retry(opener.content)} /> : null}
        </span>
      ) : null}
    </div>
  );
}

/** One question and its answer. Renders again only when its own messages change. */
export const TurnView = memo(function TurnView({
  agentName,
  threadId,
  turn,
  latest,
  writable,
  rejectable = false,
  busy = false,
  admin,
  handlers,
  model,
}: {
  /** What the thread's agent is called. */
  agentName: string;
  threadId: string;
  turn: ChatTurn;
  latest: boolean;
  writable: boolean;
  /** In a thread that is not writable, a waiting change can still be turned down. */
  rejectable?: boolean;
  /** No new message can be sent right now. */
  busy?: boolean;
  admin: boolean;
  handlers: TurnHandlers;
  model: ChatModelControl;
}): ReactNode {
  const { opener, reply, earlier } = turn;
  const settledWithout = opener.state === "failed" || opener.state === "cancelled";
  return (
    <>
      {opener.follow_up
        ? <FollowUpMark seq={opener.seq} tasks={opener.follow_up.tasks} at={opener.created_at} />
        : <UserMessage message={opener} writable={writable} handlers={handlers} />}
      {opener.state === "pending" ? <PendingReply name={agentName} draft={opener.draft} research={opener.research} /> : null}
      {reply ? (
        <Reply agentName={agentName} threadId={threadId} reply={reply} opener={opener} latest={latest} writable={writable} busy={busy} handlers={handlers} />
      ) : null}
      <RequestAdviceLines turns={[...earlier, opener]} />
      <AgentPlans threadId={threadId} turns={[...earlier, opener]} writable={writable || rejectable} rejectOnly={!writable} onChanged={handlers.reload} onGone={handlers.planGone} />
      <AgentActions threadId={threadId} turns={[...earlier, opener]} writable={writable || rejectable} rejectOnly={!writable} onDecided={handlers.reload} agentOffer={handlers.agentOffer} />
      {settledWithout && latest ? (
        <Unanswered
          opener={opener}
          partial={Boolean(reply)}
          attempts={earlier.length + 1}
          writable={writable}
          admin={admin}
          handlers={handlers}
          model={model}
        />
      ) : settledWithout && !reply ? (
        <p className="agent-notice agent-notice--quiet">
          {opener.state !== "failed" ? (
            t("agentChat.stopped")
          ) : unasked(opener) ? (
            // Why a turn nobody typed left no answer stays readable later.
            <FailureText code={opener.failure} admin={admin} run={opener.run} />
          ) : (
            t("agentChat.noReply")
          )}
        </p>
      ) : null}
    </>
  );
});

/** A message the server has not confirmed: on its way, or waiting to be sent again. */
export function OutboxMessage({
  content,
  sending,
  problem,
  error,
  writable,
  handlers,
  model,
  choice,
  onResend,
  onDiscard,
}: {
  content: string;
  sending: boolean;
  problem: SendProblem | null;
  error: unknown;
  writable: boolean;
  handlers: TurnHandlers;
  model: ChatModelControl;
  /** What the thread chose itself. */
  choice?: ChatChoice;
  onResend: () => void;
  onDiscard: () => void;
}): ReactNode {
  const refused = problem === "choice" ? choiceProblem(errorCode(error)) : null;
  return (
    <>
      <UserMessage
        message={{ content, created_at: "" }}
        writable={writable}
        handlers={handlers}
        status={<span className="agent-msg__status">{sending ? t("agentChat.sending") : t("agentChat.notSent")}</span>}
      />
      {sending ? null : (
        <div className="agent-notice" data-tone="failed" role="alert">
          <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
          <p className="agent-notice__text">
            {refused ? choiceProblemText(refused) : problem ? sendProblemText(problem) : t("agentChat.send.unknown")}
            {problem === "other" && error ? <> <ErrorText error={error} /></> : null}
          </p>
          {writable ? (
            <span className="agent-notice__actions">
              <Button
                label={t("agentChat.sendAgain")}
                size="sm"
                variant="secondary"
                icon={<Icon name="retry" size={13} />}
                onClick={onResend}
              />
              {refused ? <OtherAccounts control={model} not={choice} again onUsed={onResend} /> : null}
              <Button label={t("agentChat.discard")} size="sm" variant="ghost" onClick={onDiscard} />
            </span>
          ) : null}
        </div>
      )}
    </>
  );
}
