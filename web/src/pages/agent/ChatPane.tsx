import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import {
  ChatComposer,
  ChatComposerDrawer,
  ChatComposerInput,
  ChatLayout,
  ChatMessageList,
  type ChatComposerInputHandle,
  type ChatComposerStatus,
} from "@astryxdesign/core/Chat";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { MoreMenu } from "../../components/SaveAsMenu";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { t } from "../../i18n";
import {
  ApiError,
  createThread,
  errorMessage,
  getThread,
  markThreadUnread,
  setThreadSources,
  stopThreadTurn,
  updateThread,
  type AgentThread,
  type AgentThreadView,
  type BuiltinAgent,
  type ChatChoice,
  type ThreadAgent,
} from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import {
  MAX_MESSAGE_BYTES,
  byteLength,
  chatTurns,
  sendProblem,
  sentHistory,
  threadTitle,
  type SendProblem,
} from "../../lib/agentChat";
import { formatList } from "../../lib/format";
import { oneAtATime } from "../../lib/oneAtATime";
import { clearOutbox, forgetThread, landedOpener, outboxState, sendMessage, useSends } from "../../lib/agentSend";
import { changesPlan, planIssues } from "../../lib/agentPlans";
import { advisedTasks, settlesAdvice } from "../../lib/requestAdvice";
import { cardActions } from "../../lib/taskCards";
import { mergeChecks, type MergeCheck } from "../../lib/taskRequest";
import { threadHref, type ModeSession } from "../../lib/modes";
import { usePause, usePauseActions } from "../../lib/pause";
import { useNavigate } from "../../lib/router";
import type { StreamStatus } from "../../hooks/useEventStream";
import { toast } from "../../hooks/useToasts";
import { appendDictation } from "../../lib/voice";
import { useStopReadingOnLeave } from "../../lib/readAloud";
import { linkedProjects, openProjects, startingSources } from "../../lib/threadAgents";
import { InboxBack } from "./InboxBack";
import { OutboxMessage, turnId, TurnView, type TurnHandlers } from "./ChatTurn";
import { ActivityDialog } from "./AgentActivity";
import { PausedNotice, usePauseAgent } from "./AgentLimits";
import { ThreadNotesProvider } from "./AgentNotes";
import { TaskBar } from "./TaskBar";
import { TaskCardsProvider } from "./TaskCard";
import { useDeleteThread } from "./DeleteThread";
import { useGoToWaiting } from "./useGoToWaiting";
import { useMarkRead } from "./useMarkRead";
import { DictationButton, DictationConsent, DictationStrip, useDictation } from "./Dictation";
import { ProposalProvider, ThreadFiled } from "./ProposalDrafts";
import { forgetFilings } from "./proposalStore";
import { agentScope } from "./ThreadAgents";
import { MAX_SOURCE_PROJECTS } from "../../lib/workSources";
import { attachSources, usePersonZone, useWorkSources, type PendingSources } from "./WorkSources";
import { choiceErrorText, useChatModel } from "./ChatModel";
import { WaitingRequests, type WaitingRequestsHandle } from "./WaitingRequests";
import { ThreadTasksProvider } from "./ThreadTasks";
import { usePhone } from "../../hooks/usePhone";
import { useWebResearch } from "./WebResearch";
import { ThreadFilesProvider, useFileInputs } from "./FileInputs";
import { ReportsDialog } from "./ReportList";
import { SchedulesDialog } from "./Schedules";
import { AgentOffNotice, InstructionsNotice } from "./SharedAgent";

/** Turns shown at once; older ones wait behind "Show earlier". */
const TURN_WINDOW = 40;
/** Polling while a reply streams and the event stream is down. */
const STREAM_FALLBACK_POLL_MS = 1_500;

/** Where each thread was scrolled to, for the way back (this tab only). */
const scrollMemory = new Map<string, { top: number; atBottom: boolean }>();

export interface Starter {
  key: "ask" | "brainstorm" | "report" | "analyse";
  icon: "help" | "lightbulb" | "checklist" | "insights";
}

const STARTERS: Starter[] = [
  { key: "ask", icon: "help" },
  { key: "brainstorm", icon: "lightbulb" },
  { key: "report", icon: "checklist" },
  { key: "analyse", icon: "insights" },
];

function starterLabel(key: Starter["key"]): string {
  switch (key) {
    case "ask":
      return t("agentChat.starter.ask");
    case "brainstorm":
      return t("agentChat.starter.brainstorm");
    case "report":
      return t("agentChat.starter.report");
    default:
      return t("agentChat.starter.analyse");
  }
}

function starterText(key: Starter["key"]): string {
  switch (key) {
    case "ask":
      return "";
    case "brainstorm":
      return t("agentChat.starter.brainstormText");
    case "report":
      return t("agentChat.starter.reportText");
    default:
      return t("agentChat.starter.analyseText");
  }
}

/** Names a start page lists before it only counts. */
const LEDE_NAMES = 4;

/** What a new chat with one of the person's agents can work on. */
function startLede(agent: ThreadAgent): string {
  const { name } = agent;
  const open = openProjects(agent);
  if (!agent.projects.length) return t("threadAgents.start.none", { name });
  if (!open.length) return t("threadAgents.start.unavailable", { name });
  if (open.length > MAX_SOURCE_PROJECTS) return t("threadAgents.start.many", { name, count: open.length, max: MAX_SOURCE_PROJECTS });
  if (open.length > LEDE_NAMES) return t("threadAgents.start.count", { name, count: open.length });
  return t("threadAgents.start.linked", { name, projects: formatList(open.map((project) => project.name ?? project.id), { type: "conjunction" }) });
}

/**
 * Why news of the agent's tasks does not start a turn now; "" for a reason
 * that passes in a moment, or that a pause above the composer already says.
 */
function heldText(held: string | undefined): string {
  switch (held) {
    case undefined:
    case "":
    case "paused":
    case "agent_paused":
    case "busy":
      return "";
    case "in_a_row":
      return t("agentFollowUp.held.inARow");
    case "loop":
      return t("agentFollowUp.held.loop");
    case "day":
      return t("agentFollowUp.held.day");
    case "off":
      return t("agentFollowUp.held.off");
    case "usage_exhausted":
      return t("agentFollowUp.held.usage");
    case "automation_budget_reached":
    case "platform_budget_reached":
      return t("agentFollowUp.held.budget");
    default:
      return t("agentFollowUp.held.other");
  }
}

/** The reasons that the limit on automatic turns ends, in the agent's settings. */
const TURN_LIMITS: readonly string[] = ["in_a_row", "day", "off"];

const finePointer = () =>
  typeof window !== "undefined" && window.matchMedia?.("(pointer: fine)").matches === true;

/**
 * One conversation: its messages, the composer and what stands in the way of
 * a reply (a pause, a lost connection, a failed send). Without an ID it is
 * the new-chat screen; the first message creates the thread.
 */
export function ChatPane({
  id,
  session,
  save,
  pollMs,
  streamStatus,
  writable,
  admin,
  canResume,
  onBack,
  focusSignal,
  arrival,
  agents,
  agentId,
  builtin,
  onAgent,
  onSetUpProject,
  onViewAgent,
  onChangeTurns,
  onDeleted,
  notice,
}: {
  id?: string;
  session: ModeSession;
  save: () => void;
  pollMs: number;
  streamStatus: StreamStatus;
  writable: boolean;
  admin: boolean;
  canResume: boolean;
  /** To the inbox, on a narrow screen. */
  onBack: () => void;
  /** Changes when the composer should take focus (New chat). */
  focusSignal: number;
  /** Changes when the thread is opened from the inbox, to go to what waits in it; 0 when it was not. */
  arrival: number;
  agents: readonly ThreadAgent[];
  /** The agent a new chat is with; a thread keeps the one it started with. */
  agentId: string;
  /** What the person set for the built-in agent. */
  builtin: BuiltinAgent;
  /** Reports the opened thread's agent, "" for the built-in one. */
  onAgent: (id: string) => void;
  /** Starts the first agent of a project the built-in Agent created. */
  onSetUpProject: (projectId: string) => void;
  /** Opens the dialog of an agent, for its instructions. */
  onViewAgent: (agent: ThreadAgent) => void;
  /** Opens an agent's settings, "" for the built-in one, at its limit on automatic turns. */
  onChangeTurns: (agentId: string) => void;
  /** The person deleted this thread; a new chat takes its place. */
  onDeleted: () => void;
  /** Shown under the header until it is answered. */
  notice?: ReactNode;
}): ReactNode {
  const navigate = useNavigate();
  const sends = useSends();
  const live = streamStatus === "open";
  /** What the plans here show of Work. */
  const planned = useRef<ReadonlySet<string>>(new Set());
  /** The tasks with a recommendation for a request that was open. */
  const advised = useRef<ReadonlySet<string>>(new Set());
  const refresh = useEventRefresh(
    // Changed accounts can put the tasks here out of the person's reach.
    (event) => (event.type === "thread.updated"
      ? !event.thread_id || event.thread_id === id
      : event.type === "users.updated" || changesPlan(event, planned.current) || settlesAdvice(event, advised.current)),
    60,
    250,
  );
  const [streaming, setStreaming] = useState(false);
  const thread = useApi((signal) => getThread(id!, signal), [id, refresh], {
    enabled: !!id,
    pollMs: streaming && !live ? STREAM_FALLBACK_POLL_MS : pollMs,
  });
  const missing = thread.error instanceof ApiError && thread.error.status === 404;
  const current: AgentThreadView | null = missing ? null : thread.data;
  useMarkRead(current?.id === id ? current : null, writable);

  const threadAgent = id ? (current ? current.agent_id ?? "" : undefined) : agentId;
  const agent = agents.find((candidate) => candidate.id === threadAgent);
  // Set while the thread is read-only because its agent is out of reach. The
  // agent chosen for new chats then stays what it was.
  const off = current?.agent_off;
  const agentName = agent?.name ?? current?.agent_name ?? t("threadAgents.general");
  const agentPaused = !off && Boolean(threadAgent ? agent?.paused : threadAgent === "" && builtin.paused);
  const pausing = usePauseAgent(threadAgent ?? "");
  const linked = useMemo(() => linkedProjects(threadAgent, agents), [threadAgent, agents]);
  useEffect(() => {
    if (id && threadAgent !== undefined && !off) onAgent(threadAgent);
  }, [id, threadAgent, off, onAgent]);

  // What this tab still holds of a thread goes with it.
  const forget = useCallback((gone: string) => {
    forgetThread(session, save, gone);
    forgetFilings(gone);
    scrollMemory.delete(gone);
  }, [session, save]);
  const removal = useDeleteThread(current, (gone, here) => {
    forget(gone);
    if (!here) return;
    navigate("/agent", { replace: true });
    onDeleted();
  });
  // A thread that is gone (deleted elsewhere, or a stale link) returns to a new chat.
  useEffect(() => {
    if (!missing || !id || removal.busy) return;
    forget(id);
    navigate("/agent", { replace: true });
    toast.info(t("agentChat.gone"));
  }, [missing, id, removal.busy, forget, navigate]);

  const messages = useMemo(() => {
    const list = current?.messages ?? [];
    const landed = id ? landedOpener(id, list) : null;
    return landed ? [...list, landed] : list;
    // `sends` changes when a send lands; landedOpener reads that store.
  }, [current, id, sends]);
  const turns = useMemo(() => chatTurns(messages), [messages]);
  planned.current = useMemo(() => planIssues(messages), [messages]);
  advised.current = useMemo(() => advisedTasks(messages), [messages]);
  // The same object while the cards are: a streaming reply reads the thread often.
  const cards = JSON.stringify(cardActions(messages));
  const checks = JSON.stringify(mergeChecks(messages));
  const goesOnByNothing = Boolean(current?.archived || current?.follow_up?.held);
  const showTurn = useRef<(seq: number) => void>(() => {});
  const requests = useRef<WaitingRequestsHandle>(null);
  const taskCards = useMemo(() => ({
    cards: JSON.parse(cards) as Record<string, string>,
    pollMs,
    showRequest: (task: string) => requests.current?.show(task) ?? false,
    checks: JSON.parse(checks) as Record<string, MergeCheck>,
    held: goesOnByNothing,
    showTurn: (seq: number) => showTurn.current(seq),
  }), [cards, pollMs, checks, goesOnByNothing]);
  const outbox = id ? outboxState(session, id, messages) : null;
  const last = turns.at(-1);
  const pendingTurn = last?.opener.state === "pending" ? last.opener : null;
  const isStreaming = Boolean(pendingTurn) || outbox?.kind === "sending";
  useEffect(() => setStreaming(isStreaming), [isStreaming]);

  // Composer -----------------------------------------------------------------
  const draftKey = id ?? "";
  const [draft, setDraft] = useState(session.drafts[draftKey] ?? "");
  const [status, setStatus] = useState<ChatComposerStatus | null>(null);
  const [creating, setCreating] = useState(false);
  // Work sources picked before the first message creates the thread.
  // An agent starts with the projects linked to it.
  const { zone } = usePersonZone();
  const [pendingSources, setPendingSources] = useState<PendingSources | null>(() => (id ? null : startingSources(agent, zone)));
  // A phone's composer keeps all its keys in the one row under the text.
  const phone = usePhone();
  const sources = useWorkSources({
    threadId: id,
    view: current?.sources,
    pending: pendingSources,
    onPending: setPendingSources,
    onSaved: thread.refresh,
    disabled: creating || (id !== undefined && !current),
    linked,
  });
  const { setData } = thread;
  const merge = useCallback((updated: AgentThread) => setData((held) => (held ? { ...held, ...updated } : held)), [setData]);
  // The Claude account, model and effort: the thread's own, else its agent's.
  const [pendingChoice, setPendingChoice] = useState<ChatChoice>();
  const model = useChatModel({
    threadId: id,
    agentId: threadAgent,
    agentName: agent?.name ?? t("threadAgents.general"),
    fallback: agent ? agent.choice : builtin.choice,
    choice: id ? current?.choice : pendingChoice,
    onPending: setPendingChoice,
    onSaved: merge,
    settledTurns: messages.filter((message) => message.state && message.state !== "pending").length,
    enabled: writable && !off && !current?.archived,
    disabled: creating || (id !== undefined && !current),
  });
  // Web research, off until the person turns it on for this thread.
  const [pendingResearch, setPendingResearch] = useState(false);
  const research = useWebResearch({
    threadId: id,
    on: id ? Boolean(current?.research) : pendingResearch,
    onPending: setPendingResearch,
    onSaved: merge,
    disabled: creating || (id !== undefined && !current),
  });
  // A message waits for a changed switch or model that is still being saved.
  const researchSettled = research.settled;
  const modelSettled = model.settled;
  const settled = useCallback(async () => (await researchSettled()) && modelSettled(), [researchSettled, modelSettled]);
  // The thread carries its Work sources, web research and model before the
  // first turn reads them. The server attaches the agent's linked projects itself,
  // so a person who took them all off has to say so.
  const applyPending = useCallback(
    async (created: string) => {
      if (pendingSources?.projects.length) await attachSources(created, pendingSources);
      else if (startingSources(agent, zone)) await setThreadSources(created, [], { preset: "last_7_days", timezone: zone });
      if (pendingResearch || pendingChoice) {
        await updateThread(created, { ...(pendingResearch ? { research: true } : {}), ...(pendingChoice ? { choice: pendingChoice } : {}) });
      }
    },
    [pendingSources, pendingResearch, pendingChoice, agent, zone],
  );
  const inputRef = useRef<ChatComposerInputHandle>(null);
  const edit = useCallback(
    (value: string) => {
      setDraft(value);
      if (value) session.drafts[draftKey] = value;
      else delete session.drafts[draftKey];
      save();
    },
    [draftKey, session, save],
  );
  // The composer takes focus once new text has rendered, so the caret lands
  // after it. The control that asked (a suggestion, Edit) lets go at once:
  // an Enter pressed in that frame must not press it a second time.
  const focusComposer = useCallback(() => {
    const active = document.activeElement;
    if (active instanceof HTMLElement && !active.isContentEditable) active.blur();
    window.requestAnimationFrame(() => inputRef.current?.focus());
  }, []);
  useEffect(() => {
    if (!writable) return;
    const active = document.activeElement;
    if (focusSignal || ((!active || active === document.body) && finePointer())) focusComposer();
  }, [focusSignal, focusComposer, writable]);

  // Dictated text joins the draft to be edited; only Send sends it.
  const draftRef = useRef(draft);
  draftRef.current = draft;
  const dictation = useDictation({
    enabled: writable,
    onText: (text) => {
      edit(appendDictation(draftRef.current, text));
      focusComposer();
    },
    onProblem: setStatus,
  });
  const dictating = dictation.phase !== "idle" && dictation.phase !== "consent";
  useStopReadingOnLeave();

  const report = useCallback(
    (error: unknown, threadId: string) => {
      const problem = sendProblem(error);
      if (problem === "missing") {
        clearOutbox(session, save, threadId);
        navigate("/agent", { replace: true });
        return;
      }
      if (problem === "conflict") thread.refresh();
    },
    [session, save, navigate, thread],
  );

  const deliver = useCallback(
    (threadId: string, content: string, clientId?: string, continueTurn?: number) => {
      setStatus(null);
      return sendMessage(session, save, threadId, content, clientId, continueTurn).then(
        () => {
          if (threadId === id) thread.refresh();
        },
        (error) => report(error, threadId),
      );
    },
    [session, save, id, thread, report],
  );

  // Private files: attaching one in a new chat starts the thread and keeps the draft.
  const fileInputs = useFileInputs({
    id,
    agentId,
    refresh,
    enabled: writable && !current?.archived && !off,
    onStatus: setStatus,
    onCreated: (created) => {
      if (session.drafts[""]) session.drafts[created] = session.drafts[""];
      delete session.drafts[""];
      save();
      applyPending(created).catch((error) => toast.error(choiceErrorText(error))).finally(() => navigate(threadHref(created)));
    },
  });

  const tooLong = byteLength(draft) > MAX_MESSAGE_BYTES;
  // A clicked answer can wait for a model or research save before it is on the wire.
  const [answering, setAnswering] = useState(false);
  const answerOnce = useMemo(() => oneAtATime(setAnswering), []);
  const blocked = isStreaming || creating || answering;
  const submit = useCallback(
    (content: string) => {
      if (byteLength(content) > MAX_MESSAGE_BYTES) {
        // The composer clears itself on submit; keep the words.
        window.setTimeout(() => edit(content));
        setStatus({ type: "error", message: t("agentChat.tooLong") });
        return;
      }
      if (blocked) {
        window.setTimeout(() => edit(content));
        return;
      }
      if (id) {
        void settled().then((saved) => {
          if (saved) deliver(id, content);
          else edit(content);
        });
        return;
      }
      setCreating(true);
      setStatus(null);
      createThread(threadTitle(content) || t("agentChat.untitled"), agentId).then(
        (created) => {
          delete session.drafts[""];
          void applyPending(created.id).then(
            () => deliver(created.id, content),
            (error) => {
              session.drafts[created.id] = content;
              save();
              toast.error(choiceErrorText(error));
            },
          ).finally(() => navigate(threadHref(created.id)));
        },
        (error) => {
          setCreating(false);
          edit(content);
          setStatus({ type: "error", message: errorMessage(error) });
        },
      );
    },
    [blocked, id, agentId, deliver, edit, session, save, navigate, applyPending, settled],
  );

  // The "wait for the reply" warning ends with the reply.
  useEffect(() => {
    if (!isStreaming) setStatus((value) => (value?.type === "warning" ? null : value));
  }, [isStreaming]);


  const [stopping, setStopping] = useState(false);
  const stop = useCallback(() => {
    if (!id || !pendingTurn || stopping) return;
    setStopping(true);
    stopThreadTurn(id, pendingTurn.turn).then(
      () => thread.refresh(),
      (error) => {
        // A reply that finished first cannot be stopped; the read shows it.
        if (error instanceof ApiError && error.status === 409) thread.refresh();
        else setStatus({ type: "error", message: errorMessage(error) });
      },
    ).finally(() => setStopping(false));
  }, [id, pendingTurn, stopping, thread]);

  // Enter never sends while a reply is still on its way; Esc stops it.
  const onKeyDown = useCallback(
    (event: KeyboardEvent<HTMLDivElement>) => {
      if (event.key === "Escape" && pendingTurn && !event.nativeEvent.isComposing) {
        event.preventDefault();
        stop();
        return;
      }
      if (event.key === "Enter" && !event.shiftKey && blocked) {
        event.preventDefault();
        setStatus({ type: "warning", message: t("agentChat.waitForReply") });
      }
    },
    [blocked, pendingTurn, stop],
  );

  // Kept out of the handlers' dependencies: a new one would render every turn again.
  const setUpProject = useRef(onSetUpProject);
  setUpProject.current = onSetUpProject;
  const handlers: TurnHandlers = useMemo(
    () => ({
      retry: (content) => {
        if (!id || blocked) return;
        void settled().then((saved) => void (saved && deliver(id, content)));
        // The pressed button goes with its notice; Esc in the composer stops the new reply.
        if (finePointer()) focusComposer();
      },
      resume: (turn) => {
        if (!id || blocked) return;
        void settled().then((saved) => void (saved && deliver(id, t("agentChat.continueMessage"), undefined, turn)));
        if (finePointer()) focusComposer();
      },
      edit: (content) => {
        edit(content);
        focusComposer();
      },
      answer: (content) => {
        if (!id || blocked) return;
        answerOnce(async () => {
          if (await settled()) await deliver(id, content);
        });
        // The buttons go with the send; a phone's keyboard stays down.
        if (finePointer()) focusComposer();
      },
      reload: thread.refresh,
      // The outline went with the button that was pressed.
      planGone: () => {
        if (finePointer()) focusComposer();
      },
      // An agent of the person's own is linked to what it creates. The
      // built-in one and someone else's are not, so such a project may have
      // no agent yet.
      agentOffer: (projectId) =>
        (threadAgent === "" || agents.some((other) => other.id === threadAgent && other.owner))
        && !agents.some((other) => other.projects.some((project) => project.id === projectId))
          ? () => setUpProject.current(projectId)
          : undefined,
    }),
    [id, blocked, deliver, edit, focusComposer, answerOnce, settled, thread.refresh, threadAgent, agents],
  );

  // Scroll -------------------------------------------------------------------
  const layoutRef = useRef<HTMLDivElement>(null);
  const restored = useRef(false);
  useLayoutEffect(() => {
    if (!id || restored.current || !current) return;
    restored.current = true;
    const saved = scrollMemory.get(id);
    if (!saved || saved.atBottom || (arrival && current.needs_you)) return;
    // The layout first jumps to the newest message once the thread has
    // filled it. Moving back up after that jump reads, to the layout, as the
    // reader scrolling up: it stops following until they return to the end.
    const element = layoutRef.current;
    if (!element) return;
    const atEnd = () => element.scrollHeight - element.scrollTop - element.clientHeight < 2;
    // Restore once the jump has happened and the height has held still for
    // two frames, so a late resize does not follow it with another jump.
    let lastHeight = -1;
    let still = 0;
    let frames = 0;
    const settle = () => {
      if (!element.isConnected || ++frames > 60) return;
      still = element.scrollHeight === lastHeight ? still + 1 : 0;
      lastHeight = element.scrollHeight;
      if (still < 2 || !atEnd()) {
        window.requestAnimationFrame(settle);
        return;
      }
      element.scrollTop = Math.min(saved.top, element.scrollHeight - element.clientHeight - 1);
    };
    const onScroll = () => {
      if (element.scrollHeight <= element.clientHeight || !atEnd()) return;
      element.removeEventListener("scroll", onScroll);
      window.clearTimeout(giveUp);
      window.requestAnimationFrame(settle);
    };
    element.addEventListener("scroll", onScroll, { passive: true });
    // A reader who scrolls first, or a fill that never comes, ends the wait.
    const giveUp = window.setTimeout(() => element.removeEventListener("scroll", onScroll), 2_000);
    // Not cleaned up by a newer read of the thread: the wait runs once.
  }, [id, current, arrival]);
  useEffect(() => {
    const element = layoutRef.current;
    if (!id || !element) return;
    const remember = () => {
      const atBottom = element.scrollHeight - element.scrollTop - element.clientHeight < 48;
      scrollMemory.set(id, { top: element.scrollTop, atBottom });
    };
    element.addEventListener("scroll", remember, { passive: true });
    return () => element.removeEventListener("scroll", remember);
  }, [id, current !== null]);

  // The layout follows new messages, not what grows above the composer: a
  // request that comes up would cover the newest one. Requests get the height
  // that the composer leaves (--agent-room, agent-proposals.css).
  const dockRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const element = layoutRef.current;
    const docked = dockRef.current;
    if (!id || !element || !docked) return;
    let height = docked.offsetHeight;
    let atEnd = scrollMemory.get(id)?.atBottom ?? true;
    const onScroll = () => {
      // A scroll event while the dock changes is the browser's, not the reader's.
      if (docked.offsetHeight !== height) return;
      atEnd = element.scrollHeight - element.scrollTop - element.clientHeight < 48;
    };
    const observer = new ResizeObserver(() => {
      const requests = docked.querySelector<HTMLElement>(".agent-waiting")?.offsetHeight ?? 0;
      docked.style.setProperty("--agent-room", `${element.clientHeight - (docked.offsetHeight - requests)}px`);
      height = docked.offsetHeight;
      if (atEnd) element.scrollTop = element.scrollHeight;
    });
    element.addEventListener("scroll", onScroll, { passive: true });
    observer.observe(docked);
    observer.observe(element);
    return () => {
      element.removeEventListener("scroll", onScroll);
      observer.disconnect();
    };
  }, [id]);

  const [shown, setShown] = useState(TURN_WINDOW);
  const hidden = Math.max(0, turns.length - shown);
  const visible = hidden ? turns.slice(hidden) : turns;
  // Revealing earlier exchanges keeps the reader where they were. Focus
  // moves to the message that was oldest before (the button may be gone),
  // so the revealed ones sit just above it.
  const revealFrom = useRef<{ bottom: number; first: HTMLElement | null } | null>(null);
  const showEarlier = () => {
    const element = layoutRef.current;
    if (element) {
      revealFrom.current = {
        bottom: element.scrollHeight - element.scrollTop,
        first: element.querySelector<HTMLElement>("article"),
      };
    }
    setShown((value) => value + TURN_WINDOW);
  };
  // A card can point at a turn that is not drawn yet.
  const goTo = useRef<number | null>(null);
  const atTurn = (seq: number) => {
    const turn = document.getElementById(turnId(seq));
    turn?.scrollIntoView({ block: "start" });
    turn?.focus({ preventScroll: true });
    return turn !== null;
  };
  showTurn.current = (seq) => {
    if (atTurn(seq)) return;
    goTo.current = seq;
    setShown(turns.length);
  };
  useLayoutEffect(() => {
    if (goTo.current !== null) atTurn(goTo.current);
    goTo.current = null;
  }, [shown]);
  useLayoutEffect(() => {
    const element = layoutRef.current;
    const from = revealFrom.current;
    if (!from || !element) return;
    revealFrom.current = null;
    element.scrollTop = element.scrollHeight - from.bottom;
    if (from.first?.isConnected) {
      from.first.tabIndex = -1;
      from.first.focus({ preventScroll: true });
    }
  }, [shown]);
  useGoToWaiting({
    arrival, ready: current !== null, needs: current?.needs_you, layout: layoutRef, requests, revealAll: () => setShown((value) => Math.max(value, turns.length)),
  });

  // Header -------------------------------------------------------------------
  const [renaming, setRenaming] = useState(false);
  const [reportsOpen, setReportsOpen] = useState(false);
  const [activityOpen, setActivityOpen] = useState(false);
  const [schedulesOpen, setSchedulesOpen] = useState(false);
  const [name, setName] = useState("");
  const [saving, setSaving] = useState(false);
  const titleRef = useRef<HTMLHeadingElement>(null);
  // Leaving the rename form puts focus back on the title, which now shows
  // the name; the form's input is gone, so focus would otherwise drop to
  // the page.
  const refocusTitle = useRef(false);
  const endRename = useCallback(() => {
    refocusTitle.current = true;
    setRenaming(false);
  }, []);
  useEffect(() => {
    if (renaming || !refocusTitle.current) return;
    refocusTitle.current = false;
    titleRef.current?.focus();
  }, [renaming]);
  const rename = async () => {
    const next = name.trim();
    if (!id || !current || !next || next === current.title) {
      endRename();
      return;
    }
    setSaving(true);
    try {
      const updated = await updateThread(id, { title: next });
      thread.setData({ ...current, ...updated });
      endRename();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };
  const markUnread = async () => {
    if (!id) return;
    try {
      merge(await markThreadUnread(id));
      toast.success(t("agentChat.unreadToast"));
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };

  const setArchived = async (archived: boolean) => {
    if (!id || !current) return;
    setSaving(true);
    try {
      const updated = await updateThread(id, { archived });
      thread.setData({ ...current, ...updated });
      toast.success(archived ? t("agentChat.archivedToast") : t("agentChat.restoredToast"));
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setSaving(false);
    }
  };

  // Notices ------------------------------------------------------------------
  const { state: pause } = usePause();
  const pauseActions = usePauseActions();
  const paused = pause?.global ?? null;
  const archived = Boolean(current?.archived);
  const canWrite = writable && !archived && !off;
  const connectionLost = streamStatus === "reconnecting" || streamStatus === "offline";

  const notices: ReactNode[] = [];
  if (paused) {
    notices.push(
      <div key="paused" className="agent-notice" data-tone="paused" role="status">
        <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
        <p className="agent-notice__text">{t("agentChat.paused")}</p>
        {canResume ? (
          <span className="agent-notice__actions">
            <Button
              label={t("agentChat.resume")}
              size="sm"
              variant="secondary"
              icon={<Icon name="play" size={13} />}
              isDisabled={pauseActions.busy !== null}
              onClick={() => void pauseActions.resume({})}
            />
          </span>
        ) : null}
      </div>,
    );
  }
  if (agentPaused) notices.push(<PausedNotice key="agent-paused" agentId={threadAgent ?? ""} name={agentName} onResumed={focusComposer} />);
  const held = heldText(current?.follow_up?.held);
  if (held) {
    notices.push(
      <div key="held" className="agent-notice" data-tone="stopped" role="status">
        <span className="lamp" data-status="stopped" aria-hidden="true" />
        <p className="agent-notice__text">{held}</p>
        {writable && !off && TURN_LIMITS.includes(current?.follow_up?.held ?? "") ? (
          <span className="agent-notice__actions">
            <Button
              label={t("agentFollowUp.held.change")}
              size="sm"
              variant="secondary"
              aria-haspopup="dialog"
              onClick={() => onChangeTurns(threadAgent ?? "")}
            />
          </span>
        ) : null}
      </div>,
    );
  }
  // An unsent message already says what is wrong with the choice.
  if (model.notice && !outbox) notices.push(model.notice);
  if (connectionLost) {
    notices.push(
      <div key="connection" className="agent-notice" data-tone="stopped" role="status">
        <span className="lamp" data-status="stopped" aria-hidden="true" />
        <p className="agent-notice__text">
          {isStreaming ? t("agentChat.reconnectingReply") : t("agentChat.reconnecting")}
        </p>
        {id ? (
          <span className="agent-notice__actions">
            <Button label={t("agentChat.checkNow")} size="sm" variant="ghost" onClick={thread.refresh} />
          </span>
        ) : null}
      </div>,
    );
  }

  const composerStatus: ChatComposerStatus | undefined =
    status ?? (tooLong ? { type: "error", message: t("agentChat.tooLong") } : undefined);

  const outboxProblem: SendProblem | null =
    outbox?.kind === "failed" ? (outbox.error === undefined ? null : sendProblem(outbox.error)) : null;

  const composer = current && off ? (
    <AgentOffNotice thread={current} off={off} writable={writable} onDelete={removal.ask} />
  ) : !writable ? (
    <p className="agent-pane__readonly">{t("agentChat.readOnly")}</p>
  ) : archived ? (
    <div className="agent-notice" data-tone="stopped">
      <p className="agent-notice__text">{t("agentChat.archivedNotice")}</p>
      <span className="agent-notice__actions">
        <Button
          label={t("agentChat.restore")}
          size="sm"
          variant="secondary"
          isDisabled={saving}
          onClick={() => void setArchived(false)}
        />
        <Button label={t("agentChat.delete")} size="sm" variant="ghost" aria-haspopup="dialog" onClick={removal.ask} />
      </span>
    </div>
  ) : (
    <div className="agent-composer" {...fileInputs.dropProps}>
      {notices}
      {sources.dialog}
      {model.dialog}
      <ChatComposer
        value={draft}
        onChange={edit}
        onSubmit={submit}
        onStop={stop}
        isStopShown={Boolean(pendingTurn)}
        isDisabled={creating || (id !== undefined && !current && !thread.error)}
        placeholder={id ? t("agentChat.replyPlaceholder") : t("agentChat.placeholder")}
        status={composerStatus}
        density="compact"
        headerActions={phone ? undefined : fileInputs.attach}
        drawer={
          sources.drawer || research.drawer || fileInputs.drawer ? (
            <>
              {research.drawer ? <ChatComposerDrawer>{research.drawer}</ChatComposerDrawer> : null}
              {sources.drawer ? <ChatComposerDrawer>{sources.drawer}</ChatComposerDrawer> : null}
              {fileInputs.drawer}
            </>
          ) : undefined
        }
        input={
          <ChatComposerInput
            handleRef={inputRef}
            label={t("agentChat.message")}
            onKeyDown={onKeyDown}
            pasteAsToken={false}
            maxRows={10}
          />
        }
        sendActions={<DictationButton dictation={dictation} />}
        footerActions={
          <>
            <DictationStrip dictation={dictation} />
            {dictating ? null : (
              <>
                {phone ? fileInputs.attach : null}
                {sources.button}
                {research.button}
                {model.button}
                <span className="agent-composer__hint">{isStreaming ? t("agentChat.stopHint") : t("agentChat.sendHint")}</span>
              </>
            )}
          </>
        }
      />
      <DictationConsent dictation={dictation} />
    </div>
  );

  // Above whatever stands in the composer's place: a task also waits in a
  // thread that takes no message.
  const dock = id ? (
    <div ref={dockRef} className="agent-dock">
      <WaitingRequests
        ref={requests}
        thread={id}
        pollMs={pollMs}
        onEmptied={() => {
          if (canWrite && finePointer()) focusComposer();
          else titleRef.current?.focus();
        }}
      />
      {composer}
    </div>
  ) : composer;

  // Body ---------------------------------------------------------------------
  const empty = id ? (
    thread.loading ? <p className="agent-pane__loading" role="status">{t("common.loading")}</p> : null
  ) : (
    <div className="agent-start">
      <h1 className="agent-start__title" tabIndex={-1}>{t("agentChat.startTitle")}</h1>
      {agent ? (
        <>
          <p className="agent-start__lede">{startLede(agent)}</p>
          {agent.owner ? (
            <div className="agent-start__shared">
              <span>{t("threadAgents.start.shared", { owner: agent.owner })}</span>
              <Button label={t("threadAgents.start.read")} size="sm" variant="secondary" aria-haspopup="dialog" onClick={() => onViewAgent(agent)} />
            </div>
          ) : null}
        </>
      ) : (
        <p className="agent-start__lede">{t("agentChat.startLede")}</p>
      )}
      {writable ? (
        <div className="agent-start__starters" role="group" aria-label={t("agentChat.starters")}>
          {STARTERS.map((starter) => (
            <button
              key={starter.key}
              type="button"
              className="agent-starter"
              onClick={() => {
                const text = starterText(starter.key);
                if (text) edit(`${text} `);
                focusComposer();
              }}
            >
              <Icon name={starter.icon} size={16} />
              <span>{starterLabel(starter.key)}</span>
            </button>
          ))}
        </div>
      ) : null}
      <p className="agent-start__privacy">{t("agentChat.privacy")}</p>
    </div>
  );

  return (
    <section className="agent-pane" aria-labelledby={id ? "agent-thread-title" : undefined}>
      <header className="agent-pane__head">
        <InboxBack thread={id} onBack={onBack} />
        {id && renaming ? (
          <form
            className="agent-pane__rename"
            onSubmit={(event) => {
              event.preventDefault();
              void rename();
            }}
          >
            <TextInput
              label={t("agentChat.rename")}
              isLabelHidden
              size="sm"
              value={name}
              onChange={setName}
              maxLength={128}
              hasAutoFocus
              isDisabled={saving}
              onKeyDown={(event) => {
                if (event.key === "Escape") {
                  event.preventDefault();
                  endRename();
                }
              }}
            />
            <Button type="submit" label={t("common.save")} size="sm" variant="secondary" isDisabled={saving || !name.trim()} />
            <Button label={t("common.cancel")} size="sm" variant="ghost" onClick={endRename} />
          </form>
        ) : (
          <h1 id="agent-thread-title" className="agent-pane__title" ref={titleRef} tabIndex={-1}>
            {id ? current?.title ?? (thread.loading ? t("common.loading") : t("mode.agent")) : t("agentChat.newChat")}
          </h1>
        )}
        {agent && !renaming ? (
          <span className="tag-chip agent-pane__agent" title={`${agent.name} · ${agentScope(agent)}`}>
            {agent.projects.length ? <Icon name="folder" size={12} /> : null}
            <span>{agent.name}</span>
          </span>
        ) : off && current?.agent_name && !renaming ? (
          <span className="tag-chip agent-pane__agent" title={current.agent_name}><span>{current.agent_name}</span></span>
        ) : null}
        {id && current && writable && !renaming ? (
          <span className="agent-pane__tools">
            <IconButton
              label={t("agentReport.list.open")}
              tooltip={t("agentReport.list.open")}
              variant="ghost"
              size="sm"
              icon={<Icon name="file" size={15} />}
              aria-haspopup="dialog"
              onClick={() => setReportsOpen(true)}
            />
            <IconButton
              label={t("agentSchedule.open")}
              tooltip={t("agentSchedule.open")}
              variant="ghost"
              size="sm"
              icon={<Icon name="clock" size={15} />}
              aria-haspopup="dialog"
              onClick={() => setSchedulesOpen(true)}
            />
            <IconButton
              label={archived ? t("agentChat.restore") : t("agentChat.archive")}
              tooltip={archived ? t("agentChat.restore") : t("agentChat.archive")}
              variant="ghost"
              size="sm"
              icon={<Icon name="archive" size={15} />}
              isDisabled={saving}
              onClick={() => void setArchived(!archived)}
            />
            {/* Four controls: a fifth leaves the title no room on a phone. */}
            <MoreMenu
              actions={[
                {
                  key: "rename",
                  label: t("agentChat.rename"),
                  icon: "edit",
                  onSelect: () => {
                    setName(current.title);
                    setRenaming(true);
                  },
                },
                ...(writable ? [{ key: "unread", label: t("agentChat.markUnread"), icon: "inbox" as const, onSelect: () => void markUnread() }] : []),
                ...(off === "deleted" ? [] : [{
                  key: "activity", label: t("agentActivity.open"), icon: "checklist" as const, onSelect: () => setActivityOpen(true),
                }]),
                ...(off ? [] : [{
                  key: "pause", label: agentPaused ? t("agentPause.resume") : t("agentPause.pause"), icon: agentPaused ? "play" as const : "pause" as const,
                  disabled: pausing.busy, onSelect: () => void pausing.pause(!agentPaused),
                }]),
                { key: "delete", label: t("agentChat.delete"), icon: "trash", tone: "danger", onSelect: removal.ask },
              ]}
            />
          </span>
        ) : null}
      </header>
      {notice}
      {agent ? <InstructionsNotice agent={agent} onRead={onViewAgent} /> : null}
      {id && thread.error && !missing ? (
        <div className="agent-notice agent-pane__error" data-tone="failed" role="alert">
          <span className="lamp" data-status="failed" data-lit="true" aria-hidden="true" />
          <p className="agent-notice__text"><ErrorText error={thread.error} /></p>
          <span className="agent-notice__actions">
            <Button label={t("common.retry")} size="sm" variant="secondary" onClick={thread.refresh} />
          </span>
        </div>
      ) : null}
      <ThreadNotesProvider thread={current} agents={agents} writable={writable}>
      <ThreadFilesProvider value={fileInputs.context}>
      <TaskCardsProvider value={taskCards}>
      <ThreadTasksProvider messages={messages} needs={current?.needs_you} pollMs={pollMs} onLost={thread.refresh}>
      <TaskBar>
      <ChatLayout ref={layoutRef} className="agent-pane__layout" composer={dock} density="compact" emptyState={empty}>
        {id && (turns.length || outbox) ? (
          <ChatMessageList
            className="agent-pane__list"
            isStreaming={isStreaming}
            aria-label={t("agentChat.messages")}
          >
            {hidden ? (
              <div className="agent-pane__earlier">
                <Button
                  label={t("agentChat.showEarlier", { count: hidden })}
                  size="sm"
                  variant="ghost"
                  onClick={showEarlier}
                />
              </div>
            ) : null}
            <ProposalProvider threadId={id} linked={linked} messages={messages}>
              {visible.map((turn, index) => (
                <TurnView
                  key={turn.opener.seq}
                  agentName={agentName}
                  threadId={id}
                  turn={turn}
                  latest={!outbox && index === visible.length - 1}
                  writable={canWrite}
                  rejectable={writable && !archived}
                  busy={blocked && index === visible.length - 1}
                  admin={admin}
                  handlers={handlers}
                  model={model.control}
                />
              ))}
              <ThreadFiled />
            </ProposalProvider>
            {outbox ? (
              <OutboxMessage
                content={outbox.content}
                sending={outbox.kind === "sending"}
                problem={outboxProblem}
                error={outbox.kind === "failed" ? outbox.error : undefined}
                writable={writable}
                model={model.control}
                choice={current?.choice}
                handlers={{
                  ...handlers,
                  edit: (content) => {
                    clearOutbox(session, save, id, outbox.client_id);
                    handlers.edit(content);
                  },
                }}
                onResend={() => deliver(id, outbox.content, outbox.client_id, outbox.continue_turn)}
                onDiscard={() => clearOutbox(session, save, id, outbox.client_id)}
              />
            ) : null}
          </ChatMessageList>
        ) : null}
      </ChatLayout>
      </TaskBar>
      </ThreadTasksProvider>
      </TaskCardsProvider>
      </ThreadFilesProvider>
      </ThreadNotesProvider>
      {fileInputs.dialog}
      {removal.dialog}
      {id && current ? (
        <ReportsDialog
          threadId={id}
          open={reportsOpen}
          onClose={() => setReportsOpen(false)}
          canCreate={canWrite}
          answered={sentHistory(messages).length > 0}
        />
      ) : null}
      {activityOpen && current ? (
        <ActivityDialog agent={{ id: threadAgent ?? "", name: agentName }} writable={writable} onClose={() => setActivityOpen(false)} />
      ) : null}
      {id && current ? (
        <SchedulesDialog
          threadId={id}
          sources={current.sources ?? null}
          research={current.research}
          open={schedulesOpen}
          onClose={() => setSchedulesOpen(false)}
          editable={writable}
          archived={archived}
          readOnly={Boolean(off)}
        />
      ) : null}
    </section>
  );
}
