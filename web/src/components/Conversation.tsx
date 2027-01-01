import { PersonAvatar } from "./PersonAvatar";
import { PlainButton } from "../lib/astryx";
import {
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from "react";
import { withImageRefsText } from "../lib/images";
import type { Message, MessageRole, Task } from "../lib/api";
import { errorMessage, userName } from "../lib/api";
import { t } from "../i18n";
import { agentLabel, formatClock, formatDateTime, formatNumber } from "../lib/format";
import { AgentBadge } from "./AgentBadge";
import { CopyButton } from "./CopyButton";
import { FailureNotice, MessageBlock, failureCode, statusMentions } from "./MessageBlock";
import { foldSteps, isStep, StepRun, unfold } from "./StepRun";
import { questionsIn } from "../lib/openQuestions";
import { EmptyState } from "./EmptyState";
import { Skeleton } from "./Skeleton";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { usePhone } from "../hooks/usePhone";
import { useUserNames, useViewer } from "../lib/viewer";

type Unit =
  | { kind: "notice"; message: Message }
  | { kind: "group"; role: MessageRole; messages: Message[]; at: string; initial: boolean; actorId: string; actorName: string };

function roleLabelOf(role: MessageRole): string {
  switch (role) {
    case "user":
      return t("conversation.role.user");
    case "assistant":
      return t("conversation.role.assistant");
    case "tool":
      return t("conversation.role.tool");
    case "system":
      return t("conversation.role.system");
  }
}

/** Lamp aspect for the empty-transcript notice, per task state. */
function waitingLamp(status: Task["status"]): {
  lit?: boolean;
  hollow?: boolean;
  flash?: boolean;
} {
  switch (status) {
    case "starting":
      return { lit: true, flash: true };
    case "running":
    case "review":
    case "waiting":
    case "failed":
      return { lit: true };
    case "needs_input":
      return { lit: true, flash: true };
    case "queued":
    case "done":
      return { hollow: true };
    default:
      return {};
  }
}

/**
 * Terminal captures from runs that predate native-only transcripts. The
 * conversation shows what the agent logged; the pane itself lives in herdr and
 * the terminal drawer.
 */
function isTerminalCapture(message: Message): boolean {
  return (
    message.kind === "terminal" ||
    // Written only by servers before native-only transcripts, so never coded.
    (message.kind === "status" && !message.content_msg && message.content === "terminal output reset")
  );
}

/** Messages rendered in the initial window. */
const WINDOW_SIZE = 80;
/** Extra messages revealed per "Load earlier" click. */
const WINDOW_PAGE = 80;
/** Hard cap: the view stays bounded even for very long runs. */
const MAX_WINDOW = 600;

function statusNotice(status: Task["status"]): string | null {
  switch (status) {
    case "queued":
      return t("conversation.status.queued");
    case "starting":
      return t("conversation.status.starting");
    case "running":
      return t("conversation.status.running");
    case "needs_input":
      return t("conversation.status.needsInput");
    case "review":
      return t("conversation.status.review");
    case "waiting":
      return t("conversation.status.waiting");
    case "done":
      return t("conversation.status.done");
    case "failed":
      return t("conversation.status.failed");
    case "stopped":
      return t("conversation.status.stopped");
    default:
      return null;
  }
}

/** folded: tool output joins the agent's own group, whose steps the phone folds (StepRun.tsx). */
function groupUnits(display: Message[], initialId: string, folded: boolean): Unit[] {
  const units: Unit[] = [];
  for (const message of display) {
    const isNotice = message.kind === "status" || message.kind === "error" || message.role === "system";
    if (isNotice) {
      units.push({ kind: "notice", message });
      continue;
    }
    // A question the agent asked without waiting reads as its own words.
    const role = questionsIn(message).length || (folded && isStep(message)) ? "assistant" : message.role;
    const last = units[units.length - 1];
    // Two people writing in turn are two groups, each under its own name. An
    // agent that writes for a person has a name and no id.
    const actorId = message.actor_id ?? "";
    const actorName = message.actor_name ?? "";
    if (last?.kind === "group" && last.role === role && last.actorId === actorId && (actorId || last.actorName === actorName)) {
      last.messages.push(message);
    } else {
      units.push({
        kind: "group",
        role,
        messages: [message],
        at: message.created_at,
        initial: message.id === initialId,
        actorId,
        actorName,
      });
    }
  }
  return units;
}

function prefersReducedMotion(): boolean {
  return window.matchMedia("(prefers-reduced-motion: reduce)").matches;
}

/**
 * The task's transcript. The task page renders on every change to the task
 * and on scroll (the collapsing header); the transcript renders only when its
 * own props change: this task, its messages, or its loading state. Keep
 * onRetry and scrollRef stable.
 */
export const Conversation = memo(function Conversation({
  task,
  messages: allMessages,
  loading,
  error,
  onRetry,
  agentKind,
  focusSeq,
  scrollRef,
}: {
  task: Task;
  messages: Message[];
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  agentKind: string;
  /** Search hit sequence to reveal and scroll to. */
  focusSeq?: number;
  /**
   * The task column's scroller. The header, tabs and transcript share it, so
   * reading never happens in a slot; this component only follows its bottom.
   */
  scrollRef: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const viewer = useViewer();
  const names = useUserNames();
  const phone = usePhone();
  const pinnedRef = useRef(true);
  const [pinned, setPinned] = useState(true);
  const [visibleCount, setVisibleCount] = useState(WINDOW_SIZE);
  const sectionRef = useRef<HTMLElement | null>(null);

  // Anchors the viewport when older messages are inserted above it.
  const pendingAnchorRef = useRef<number | null>(null);
  // Where the reader last was and the layout it was measured in. A scroll
  // event only means the reader left the tail if scrollTop went up while the
  // layout stayed put: content growing or a resize changes the layout, not
  // the reader's position.
  const lastTopRef = useRef(0);
  const lastMetricsRef = useRef({ height: 0, client: 0 });

  const rememberScroll = useCallback((element: HTMLElement) => {
    lastTopRef.current = element.scrollTop;
    lastMetricsRef.current = {
      height: element.scrollHeight,
      client: element.clientHeight,
    };
  }, []);

  const scrollToBottom = useCallback(
    (smooth: boolean) => {
      const element = scrollRef.current;
      if (!element) return;
      if (smooth) {
        element.scrollTo({
          top: element.scrollHeight,
          behavior: prefersReducedMotion() ? "auto" : "smooth",
        });
      } else {
        element.scrollTop = element.scrollHeight;
      }
      rememberScroll(element);
    },
    [rememberScroll, scrollRef],
  );

  // A failed task says why once, at the end. The system's own error lines and
  // status lines that repeat the failure code are dropped; the raw error stays
  // in the rail's Run panel.
  const failure =
    task.status === "failed" && task.error && task.error !== "stopped" ? task.error : "";
  const failedCode = failure ? failureCode(failure) : "";
  const messages = useMemo(
    () =>
      allMessages.filter(
        (message) =>
          !isTerminalCapture(message) &&
          !(
            failedCode &&
            ((message.role === "system" && message.kind === "error") ||
              (message.kind === "status" && statusMentions(message, failedCode)))
          ),
      ),
    [allMessages, failedCode],
  );
  // Only worth a note when the capture was all this run had to show.
  const hiddenTerminal =
    allMessages.length > messages.length &&
    !messages.some((message) => message.role === "assistant");

  const initialId = `initial-${task.id}`;
  const hasUserMessage = useMemo(
    () => messages.some((message) => message.role === "user" && message.kind === "text"),
    [messages],
  );

  const display = useMemo(() => {
    if (hasUserMessage) return messages;
    const initial: Message = {
      id: initialId,
      run_id: task.run?.id ?? "",
      seq: 0,
      role: "user",
      kind: "text",
      // The server appends the image list at delivery; a queued brief shows
      // its images the same way.
      content: withImageRefsText(task.prompt, task.image_refs ?? []),
      partial: false,
      created_at: task.created_at,
    };
    return [initial, ...messages];
  }, [
    hasUserMessage,
    initialId,
    messages,
    task.created_at,
    task.prompt,
    task.image_refs,
    task.run?.id,
  ]);

  // Reset the window when the task or run changes. Retry swaps the run and
  // replaces the message list, so a previously expanded window is not useful.
  useEffect(() => {
    setVisibleCount(WINDOW_SIZE);
    pendingAnchorRef.current = null;
  }, [task.id, task.run?.id]);

  // A new task or run starts at its latest message.
  useLayoutEffect(() => {
    pinnedRef.current = true;
    setPinned(true);
  }, [task.id, task.run?.id]);

  const hiddenCount = Math.max(0, display.length - visibleCount);
  const windowed = hiddenCount > 0;
  const atCap = visibleCount >= MAX_WINDOW;

  const visibleDisplay = useMemo(
    () => (windowed ? display.slice(-visibleCount) : display),
    [display, visibleCount, windowed],
  );

  const focusMessage = useMemo(
    () => (focusSeq ? display.find((message) => message.seq === focusSeq) ?? null : null),
    [display, focusSeq],
  );
  const focusedSeqRef = useRef<number | null>(null);

  // Reveal a searched message that sits outside the initial window.
  useEffect(() => {
    if (!focusSeq) return;
    const index = display.findIndex((message) => message.seq === focusSeq);
    if (index < 0) return;
    const needed = display.length - index;
    if (needed <= visibleCount) return;
    setVisibleCount(Math.min(MAX_WINDOW, Math.ceil(needed / WINDOW_PAGE) * WINDOW_PAGE));
  }, [display, focusSeq, visibleCount]);

  // Scroll once the target is actually in the rendered window.
  useEffect(() => {
    if (!focusMessage || !focusSeq) return;
    if (focusedSeqRef.current === focusSeq) return;
    const frame = window.requestAnimationFrame(() => {
      const element = document.getElementById(`msg-${focusMessage.id}`);
      if (!element) return;
      focusedSeqRef.current = focusSeq;
      pinnedRef.current = false;
      setPinned(false);
      unfold(element);
      element.scrollIntoView({ block: "center" });
      element.classList.add("message-anchor--flash");
      window.setTimeout(() => element.classList.remove("message-anchor--flash"), 1800);
    });
    return () => window.cancelAnimationFrame(frame);
  }, [focusMessage, focusSeq, visibleCount]);

  const units = useMemo(
    () => groupUnits(visibleDisplay, initialId, phone),
    [visibleDisplay, initialId, phone],
  );

  const waiting = messages.length === 0 ? statusNotice(task.status) : null;
  const streaming = useMemo(
    () => display.some((message) => message.partial),
    [display],
  );

  // Follow the tail in a layout effect: the browser never paints the old
  // position, and any scroll event from an earlier update is dispatched
  // against the new layout only after scrollTop already reached the bottom,
  // so it cannot be mistaken for the reader scrolling away.
  useLayoutEffect(() => {
    if (!pinnedRef.current) return;
    scrollToBottom(false);
  }, [display, loading, task.id, task.run?.id, scrollToBottom]);

  // Expanding the window above keeps what the reader is looking at in place.
  useLayoutEffect(() => {
    const element = scrollRef.current;
    if (!element) return;
    const anchor = pendingAnchorRef.current;
    if (anchor === null) return;
    pendingAnchorRef.current = null;
    element.scrollTop += element.scrollHeight - anchor;
    rememberScroll(element);
  });

  // Images, diagrams and the dock can change the layout after render. While
  // the reader is at the tail, keep the latest message in view through those
  // changes too.
  useEffect(() => {
    const element = scrollRef.current;
    if (!element || typeof ResizeObserver === "undefined") return;
    const follow = () => {
      if (!pinnedRef.current) return;
      const bottom = Math.max(0, element.scrollHeight - element.clientHeight);
      if (element.scrollTop >= bottom - 1) {
        rememberScroll(element);
        return;
      }
      element.scrollTop = element.scrollHeight;
      rememberScroll(element);
    };
    const observer = new ResizeObserver(follow);
    observer.observe(element);
    if (sectionRef.current) observer.observe(sectionRef.current);
    // The header and the panels are siblings of the transcript inside the
    // scroller; their height changes move the bottom too.
    for (const child of Array.from(element.children)) observer.observe(child);
    return () => observer.disconnect();
  }, [rememberScroll, scrollRef]);

  useEffect(() => {
    const element = scrollRef.current;
    if (!element) return;
    rememberScroll(element);
    const handleScroll = () => {
      const top = element.scrollTop;
      const previousTop = lastTopRef.current;
      const height = element.scrollHeight;
      const client = element.clientHeight;
      const previous = lastMetricsRef.current;
      const layoutChanged = height !== previous.height || client !== previous.client;
      lastTopRef.current = top;
      lastMetricsRef.current = { height, client };
      const atBottom = height - top - client < 96;
      if (atBottom) {
        if (!pinnedRef.current) {
          pinnedRef.current = true;
          setPinned(true);
        }
        return;
      }
      if (pinnedRef.current && top < previousTop - 1 && !layoutChanged) {
        pinnedRef.current = false;
        setPinned(false);
      }
    };
    // Expanding a collapsed card is the reader choosing to look at it; the
    // resize follower must not pull them back to the tail.
    const handleToggle = (event: Event) => {
      if (!(event.target instanceof HTMLDetailsElement) || !pinnedRef.current) return;
      pinnedRef.current = false;
      setPinned(false);
    };
    element.addEventListener("scroll", handleScroll, { passive: true });
    element.addEventListener("toggle", handleToggle, true);
    return () => {
      element.removeEventListener("scroll", handleScroll);
      element.removeEventListener("toggle", handleToggle, true);
    };
  }, [rememberScroll, scrollRef]);

  const loadEarlier = useCallback(() => {
    const element = scrollRef.current;
    if (!element) return;
    // Only anchor when the transcript is actually scrollable; otherwise let the
    // newly revealed messages occupy the viewport from the top.
    pendingAnchorRef.current =
      element.scrollHeight > element.clientHeight + 4 ? element.scrollHeight : null;
    pinnedRef.current = false;
    setPinned(false);
    setVisibleCount((count) => Math.min(MAX_WINDOW, count + WINDOW_PAGE));
  }, [scrollRef]);

  const jumpToLatest = () => {
    pinnedRef.current = true;
    setPinned(true);
    scrollToBottom(true);
  };

  const showSkeleton = loading && messages.length === 0 && !error;
  const lamp = waitingLamp(task.status);

  return (
    <section
      ref={sectionRef}
      className="conversation"
      aria-label={t("conversation.label")}
      data-agent={agentKind}
    >
      <div
        className="conversation__inner"
        role="log"
        aria-label={t("conversation.log.label")}
        aria-live="polite"
        aria-relevant="additions text"
        aria-busy={loading}
        tabIndex={0}
      >
        {hiddenTerminal ? (
          <div className="conversation-callout" role="note">
            <Icon name="terminal" size={13} />
            <div className="conversation-callout__body">
              <p className="conversation-callout__title">{t("conversation.hidden.title")}</p>
              <p className="conversation-callout__text">
                {t("conversation.hidden.text", { agent: agentLabel(agentKind) })}
              </p>
            </div>
          </div>
        ) : null}

        {error ? (
          <EmptyState
            title={t("conversation.error.title")}
            body={errorMessage(error)}
            action={
              <Button label={t("common.tryAgain")} size="sm" onClick={onRetry} />
            }
          />
        ) : null}

        {task.context && !windowed ? (
          <details className="agent-context">
            <summary className="agent-context__toggle">
              <Icon name="chevron-right" size={12} className="agent-context__chevron" />
              <span className="agent-context__title">{t("conversation.context.title")}</span>
              <span className="agent-context__meta">
                {t("conversation.context.meta", {
                  count: task.context.length,
                  hasProfile: task.profile ? "yes" : "no",
                  profile: task.profile?.name,
                })}
              </span>
            </summary>
            <div className="agent-context__body">
              <div className="agent-context__bar">
                <p className="agent-context__note">
                  {t("conversation.context.note")}
                </p>
                <CopyButton value={task.context} label={t("conversation.context.copy")} />
              </div>
              <pre className="agent-context__text">{task.context}</pre>
            </div>
          </details>
        ) : null}

        {windowed ? (
          <div className="load-earlier">
            <Button
              label={t("conversation.loadEarlier")}
              variant="ghost"
              size="sm"
              tooltip={
                atCap
                  ? t("conversation.loadEarlier.capped", { max: MAX_WINDOW })
                  : t("conversation.loadEarlier.more", { count: Math.min(WINDOW_PAGE, hiddenCount) })
              }
              isDisabled={atCap}
              onClick={loadEarlier}
            />
            <span className="load-earlier__hint">
              {t("conversation.loadEarlier.hint", {
                count: hiddenCount,
                capped: atCap ? "yes" : "no",
                max: MAX_WINDOW,
              })}
            </span>
          </div>
        ) : null}

        {units.map((unit) => {
          if (unit.kind === "notice") {
            return (
              <div className="message-anchor" id={`msg-${unit.message.id}`} key={unit.message.id}>
                <MessageBlock message={unit.message} />
              </div>
            );
          }
          const lastMessage = unit.messages[unit.messages.length - 1];
          // With accounts a person's message names them; the brief names
          // whoever wrote it, and "You" stays for this browser's own.
          const briefBy = unit.initial && !unit.actorId ? task.created_by_user_id ?? "" : "";
          const personId = unit.actorId || briefBy;
          const personName = unit.role === "user"
            ? unit.actorName || names.get(personId) || (personId && personId === viewer.user?.id ? userName(viewer.user) : "")
            : "";
          // An agent of Agent mode wrote it: a message says so itself, and of
          // the brief only the person whose thread that was is told.
          const byAgent = unit.role !== "user" || unit.actorId ? "" : unit.actorName
            || (unit.initial && task.started_by ? task.started_by.agent || t("threadAgents.general") : "");
          const roleLabel = byAgent ||
            (unit.role === "user" && personId && personId !== viewer.user?.id
              ? personName || roleLabelOf(unit.role)
              : roleLabelOf(unit.role));
          return (
            <article
              key={`${unit.role}-${unit.messages[0].id}`}
              className="message-group"
              data-role={unit.role}
              data-streaming={lastMessage.partial ? "true" : undefined}
              aria-label={t("conversation.group.label", {
                who: unit.role === "assistant" ? agentLabel(agentKind) : roleLabel,
              })}
            >
              <header className="message-group__head">
                {unit.role === "assistant" ? (
                  <AgentBadge kind={agentKind} className="message-group__agent" />
                ) : (
                  <span className="message-group__role">
                    {byAgent ? <Icon name="agents" size={12} /> : <PersonAvatar name={personName} />}
                    {roleLabel}
                  </span>
                )}
                {unit.initial ? <span className="message-group__tag">{t("conversation.group.initial")}</span> : null}
                <time
                  className="message-group__time"
                  dateTime={unit.at}
                  title={formatDateTime(unit.at)}
                >
                  {formatClock(unit.at)}
                </time>
                {unit.messages.length > 1 && !phone ? (
                  <span className="message-group__count">{formatNumber(unit.messages.length)}</span>
                ) : null}
                {lastMessage.partial ? (
                  <span className="message-group__live">
                    <span
                      className="lamp"
                      data-status="running"
                      data-lit="true"
                      aria-hidden="true"
                    />
                    {t("conversation.group.writing")}
                  </span>
                ) : null}
              </header>
              <div className="message-group__content">
                {(phone ? foldSteps(unit.messages) : unit.messages.map((message) => [message])).map((part) =>
                  part.length > 1 ? (
                    <StepRun key={part[0].id} messages={part} />
                  ) : (
                    <div className="message-anchor" id={`msg-${part[0].id}`} key={part[0].id}>
                      <MessageBlock message={part[0]} />
                    </div>
                  ),
                )}
              </div>
            </article>
          );
        })}

        {waiting ? (
          <div className="conversation-waiting" data-status={task.status}>
            <span
              className="lamp conversation-waiting__dot"
              data-status={task.status}
              data-lit={lamp.lit ? "true" : undefined}
              data-hollow={lamp.hollow ? "true" : undefined}
              data-flash={lamp.flash ? "true" : undefined}
              aria-hidden="true"
            />
            <span>{waiting}</span>
          </div>
        ) : null}

        {failure ? <FailureNotice error={failure} /> : null}

        {showSkeleton ? (
          <div className="conversation-skeleton" aria-hidden="true">
            <Skeleton width="82%" height={11} />
            <Skeleton width="68%" height={11} />
            <Skeleton width="74%" height={11} />
          </div>
        ) : null}
      </div>

      {!pinned ? (
        <div className="jump-latest-dock">
          <PlainButton
            className="jump-latest"
            onClick={jumpToLatest}
            aria-label={streaming ? t("conversation.jump.streaming") : t("conversation.jump")}
          >
            <Icon name="arrow-down" size={13} />
            <span className="jump-latest__label">
              {streaming ? t("conversation.newOutput") : t("conversation.jump")}
            </span>
          </PlainButton>
        </div>
      ) : null}
    </section>
  );
});
