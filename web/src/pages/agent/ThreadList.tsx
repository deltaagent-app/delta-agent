import { useEffect, useId, useLayoutEffect, useRef, useState, type FocusEvent, type MouseEvent, type ReactNode, type RefObject } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Ago } from "../../components/Ago";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { MoreMenu, type MenuAction } from "../../components/SaveAsMenu";
import { useApi } from "../../hooks/useApi";
import { useDebounced } from "../../hooks/useDebounced";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import {
  errorMessage, handleThread, listThreads, markThreadUnread, updateThread, type AgentThread, type ThreadAgent, type ThreadList as ThreadPage, type ThreadReason, type ThreadState,
} from "../../lib/api";
import { threadAgentKey } from "../../lib/agentGroups";
import { TextInput } from "../../lib/astryx";
import { formatDateTime } from "../../lib/format";
import { threadHref } from "../../lib/modes";
import { Link } from "../../lib/router";
import { threadAgentName } from "../../lib/threadAgents";
import { handleable, INBOX_SECTIONS, inboxRows, reasonLamp, rowsShown, steadyRows, type InboxRows } from "../../lib/threadInbox";

const SEARCH_DEBOUNCE_MS = 200;

type ThreadCounts = ThreadPage["needs_you"] | undefined;

function sectionTitle(section: ThreadState): string {
  switch (section) {
    case "needs_you":
      return t("agentInbox.needsYou");
    case "working":
      return t("agentInbox.working");
    case "recent":
      return t("agentInbox.recent");
  }
}

/** Why a thread needs its person, in a few words. */
function reasonText({ reason }: Pick<ThreadReason, "reason">): string {
  switch (reason) {
    case "reply":
      return t("agentInbox.reason.reply");
    case "reply_failed":
      return t("agentInbox.reason.replyFailed");
    case "approval":
      return t("agentInbox.reason.approval");
    case "plan":
      return t("agentInbox.reason.plan");
    case "question":
      return t("agentInbox.reason.question");
    case "permission":
      return t("agentInbox.reason.permission");
    case "spend_limit":
      return t("agentInbox.reason.spendLimit");
    case "input":
      return t("agentInbox.reason.input");
    case "usage_limit":
      return t("agentInbox.reason.usageLimit");
    case "review":
      return t("agentInbox.reason.review");
    case "task_failed":
      return t("agentInbox.reason.taskFailed");
    default:
      // The server can know a reason that this page does not.
      return t("agentInbox.needsYou");
  }
}

/** The reason of a thread that waits, and how many more it has. */
function Why({ thread: { needs_you: needs } }: { thread: AgentThread }): ReactNode {
  // Settled while the person points at the list: the row moves once they leave it.
  if (!needs) return <span className="agent-inbox__why">{t("agentInbox.settled")}</span>;
  return (
    <span className="agent-inbox__why">
      <span className="lamp" data-status={reasonLamp(needs.reason)} data-lit="true" aria-hidden="true" />
      <span>{needs.count > 1 ? t("agentInbox.reasonAndMore", { reason: reasonText(needs), count: needs.count - 1 }) : reasonText(needs)}</span>
    </span>
  );
}

function Row({ thread, section, agent, current, onOpen, actions, onMenu }: {
  thread: AgentThread;
  /** Where it stands; absent in the archive. */
  section?: ThreadState;
  agent?: string;
  current: boolean;
  onOpen: (thread: AgentThread) => void;
  actions: MenuAction[];
  onMenu: (open: boolean) => void;
}): ReactNode {
  const waits = section === "needs_you" ? thread.needs_you?.since : undefined;
  return (
    <li className="agent-inbox__row" data-thread={thread.id} data-menu={actions.length ? "true" : undefined}>
      <Link
        className="agent-threads__link"
        to={threadHref(thread.id)}
        aria-current={current ? "page" : undefined}
        data-unread={thread.unread || undefined}
        onClick={(event: MouseEvent) => {
          // In a new tab or window this page stays as it is.
          if (!event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey) onOpen(thread);
        }}
      >
        <span className="agent-threads__name" title={thread.title}>
          {thread.title}
          {thread.unread ? <span className="sr-only"> ({t("agentChat.unread")})</span> : null}
        </span>
        {section === "needs_you" ? <Why thread={thread} /> : null}
        <span className="agent-inbox__about">
          <span className="agent-inbox__agent">
            {[thread.agent_off ? t("threadAgents.off.short") : "", agent ?? ""].filter(Boolean).join(" · ")}
          </span>
          <span className="agent-threads__time" title={waits ? t("agentInbox.since", { when: formatDateTime(waits) }) : undefined}>
            <Ago iso={waits ?? thread.last_activity_at} />
          </span>
        </span>
      </Link>
      {actions.length ? (
        <span className="agent-inbox__menu">
          <MoreMenu label={t("agentInbox.menu", { title: thread.title })} actions={actions} onOpenChange={onMenu} />
        </span>
      ) : null}
    </li>
  );
}

/**
 * The rows to draw. While the person points at the list or has a menu open,
 * each row stays where it is and only its text follows; what changed comes
 * once they leave it, type somewhere else or leave the window. What they do
 * from a row's menu shows at once.
 */
function useSteadyRows(threads: readonly AgentThread[], view: string, list: RefObject<HTMLElement | null>) {
  const [pointed, setPointed] = useState(false);
  const [menu, setMenu] = useState(false);
  const [own, setOwn] = useState(false);
  const [held, setHeld] = useState(() => ({ threads, view, rows: inboxRows(threads) }));
  const steady = pointed || menu;
  let rows: InboxRows = held.rows;
  if (held.threads !== threads || held.view !== view) {
    if (!steady || own || held.view !== view) {
      // Adjusting state while rendering: React renders again before committing.
      rows = inboxRows(threads);
      setHeld({ threads, view, rows });
      if (own) setOwn(false);
    } else rows = steadyRows(held.rows, threads);
  }
  useEffect(() => {
    if (!pointed) return;
    const leave = () => setPointed(false);
    const type = (event: KeyboardEvent) => {
      if (!(event.target instanceof Node && list.current?.contains(event.target))) leave();
    };
    window.addEventListener("blur", leave);
    document.addEventListener("keydown", type, true);
    return () => {
      window.removeEventListener("blur", leave);
      document.removeEventListener("keydown", type, true);
    };
  }, [pointed, list]);
  return {
    rows,
    setMenu,
    /** The next list is the answer to what the person just did. */
    showNext: () => setOwn(true),
    pointer: { onPointerEnter: () => setPointed(true), onPointerMove: () => setPointed(true), onPointerLeave: () => setPointed(false) },
  };
}

/**
 * Keeps keyboard focus on a thread whose row moves to another section: that is
 * a new row to the page. Without the thread, focus goes to the first row left.
 */
function useRowFocus(list: RefObject<HTMLElement | null>) {
  const held = useRef<{ element: Element; thread: string; inMenu: boolean } | null>(null);
  useLayoutEffect(() => {
    const last = held.current;
    if (!last || last.element.isConnected) return;
    const active = document.activeElement;
    if (active && active !== document.body) return;
    const row = list.current?.querySelector(`[data-thread="${CSS.escape(last.thread)}"]`);
    const target = (last.inMenu ? row?.querySelector<HTMLElement>("button") : null) ?? row?.querySelector<HTMLElement>("a") ?? list.current?.querySelector<HTMLElement>("a");
    held.current = null;
    target?.focus({ preventScroll: true });
  });
  return {
    onFocus: ({ target }: FocusEvent) => {
      const thread = target.closest("[data-thread]")?.getAttribute("data-thread");
      held.current = thread ? { element: target, thread, inMenu: !target.matches("a") } : null;
    },
    onBlur: ({ relatedTarget }: FocusEvent) => {
      if (relatedTarget) held.current = null;
    },
  };
}

/**
 * The inbox: the threads of every agent, those that need the person first,
 * then those that work, then the others. The server says which is which and
 * in what order. Above it a new chat and the search over titles and messages,
 * under it the agents. Used as the wide sidebar and, on a phone, as the page
 * Agent mode opens on.
 */
export function ThreadList({
  currentId,
  writable,
  pollMs,
  onNewChat,
  onOpen,
  agents,
  agentId,
  filter,
  onFilter,
  deleted,
  children,
}: {
  currentId?: string;
  writable: boolean;
  pollMs: number;
  onNewChat: () => void;
  /** Called when a thread's link is followed here. */
  onOpen: (thread: AgentThread) => void;
  agents: readonly ThreadAgent[];
  /** The agent a new chat is with. */
  agentId: string;
  /** The agent the list shows the threads of; null for all of them. */
  filter: string | null;
  onFilter: (agent: string | null) => void;
  /** Changes when the person deleted a thread, so the list reads again without the event stream. */
  deleted: number;
  /** The agents, below the threads: given how many of each one's threads need
   *  the person, and how to filter the list to one. */
  children?: (needs: Readonly<Record<string, number>> | undefined, select: (agent: string) => void) => ReactNode;
}): ReactNode {
  const ids = useId();
  const [query, setQuery] = useState("");
  const search = useDebounced(query.trim(), SEARCH_DEBOUNCE_MS);
  const [archived, setArchived] = useState(false);
  const refresh = useEventRefresh((event) => event.type === "thread.updated");
  const threads = useApi(
    (signal) => listThreads({ archived, q: search || undefined, agent: filter === null ? undefined : threadAgentKey(filter) }, signal),
    [refresh, archived, search, deleted],
    { pollMs: pollMs ? pollMs * 3 : 0, scope: `${archived ? "archived" : "active"}:${filter === null ? "" : threadAgentKey(filter)}` },
  );
  // The counts are about every thread, so they stay while another filter loads.
  const counts = useRef<ThreadCounts>(undefined);
  if (threads.data) counts.current = threads.data.needs_you;
  // Choosing an agent takes the person to the filter it sets, above the list,
  // which can be out of sight from the agents below it.
  const clear = useRef<HTMLButtonElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const filtering = useRef(false);
  useLayoutEffect(() => {
    if (!filtering.current) return;
    filtering.current = false;
    (clear.current ?? heading.current)?.focus();
  }, [filter]);
  const select = (next: string | null) => {
    filtering.current = true;
    onFilter(next === filter ? null : next);
  };
  const others = filter === null ? 0 : threads.data?.needs_you.other_agents ?? 0;
  const [none] = useState<AgentThread[]>([]);
  const list = useRef<HTMLElement>(null);
  const { rows, setMenu, showNext, pointer } = useSteadyRows(threads.data?.threads ?? none, `${archived} ${filter} ${search}`, list);
  const focus = useRowFocus(list);

  // Which sections show all their threads. The first one revealed takes the
  // focus of the button that goes.
  const [whole, setWhole] = useState<ReadonlySet<ThreadState>>(new Set());
  const revealed = useRef<string | null>(null);
  useLayoutEffect(() => {
    if (!revealed.current) return;
    list.current?.querySelector<HTMLElement>(`[data-thread="${CSS.escape(revealed.current)}"] a`)?.focus();
    revealed.current = null;
  }, [whole]);

  const nameOf = (thread: AgentThread) => threadAgentName(thread, agents) || (thread.agent_id ? undefined : t("threadAgents.general"));
  const change = async (run: () => Promise<AgentThread>, done: (thread: AgentThread) => string) => {
    try {
      toast.success(done(await run()));
      showNext();
    } catch (error) {
      toast.error(errorMessage(error));
    }
    // Also when it was refused: the row may be old.
    threads.refresh();
  };
  const actionsOf = (thread: AgentThread): MenuAction[] => {
    if (!writable) return [];
    const { id } = thread;
    const handles = archived ? [] : handleable(thread.needs_you);
    return [
      // One for each failure and unanswered reply: nobody marks what they were not shown.
      ...handles.map((reason): MenuAction => ({
        key: `handled:${reason.handle}`,
        label: t("agentInbox.markHandled"),
        hint: reason.task ? t("agentInbox.reasonOfTask", { reason: reasonText(reason), task: reason.task.title }) : reasonText(reason),
        icon: "check",
        onSelect: () => void change(
          () => handleThread(id, reason.handle),
          ({ needs_you: left }) => (left ? t("agentInbox.handledStill", { reason: reasonText(left) }) : t("agentInbox.handled")),
        ),
      })),
      ...(thread.unread || archived ? [] : [{
        key: "unread", label: t("agentChat.markUnread"), icon: "inbox" as const,
        onSelect: () => void change(() => markThreadUnread(id), () => t("agentChat.unreadToast")),
      }]),
      {
        key: "archive", label: archived ? t("agentChat.restore") : t("agentChat.archive"), icon: "archive",
        onSelect: () => void change(
          () => updateThread(id, { archived: !archived }),
          () => (archived ? t("agentChat.restoredToast") : t("agentChat.archivedToast")),
        ),
      },
    ];
  };
  const row = (thread: AgentThread, section?: ThreadState) => (
    <Row
      key={thread.id}
      thread={thread}
      section={section}
      agent={nameOf(thread)}
      current={thread.id === currentId}
      onOpen={onOpen}
      actions={actionsOf(thread)}
      onMenu={setMenu}
    />
  );
  const sections = INBOX_SECTIONS.filter((section) => rows[section].length > 0);
  const settled = !threads.loading && query.trim() === search && !threads.error;
  const agentName = threadAgentName({ agent_id: (filter ?? agentId) || undefined }, agents);
  const filterName = filter === null ? undefined : threadAgentName({ agent_id: filter || undefined }, agents) || t("threadAgents.general");
  const newChat = agentName === undefined ? t("agentChat.newChat") : t("agentInbox.newChat", { agent: agentName || t("threadAgents.general") });
  return (
    <div className="agent-threads">
      {writable ? (
        <Button
          label={newChat}
          variant="secondary"
          icon={<Icon name="plus" size={14} />}
          onClick={onNewChat}
          className="agent-threads__new"
        >
          <span className="agent-threads__new-label" title={newChat}>{newChat}</span>
        </Button>
      ) : null}
      <TextInput
        label={t("agentChat.searchThreads")}
        isLabelHidden
        type="search"
        value={query}
        onChange={setQuery}
        placeholder={t("agentChat.searchThreads")}
        startIcon={<Icon name="search" size={14} />}
      />
      <div className="agent-threads__head">
        <h2 className="section__title" id={`${ids}-title`} ref={heading} tabIndex={-1}>
          {archived ? t("agentChat.archived") : t("agentHome.threads")}
        </h2>
        <button
          type="button"
          className="agent-threads__toggle"
          aria-pressed={archived}
          onClick={() => setArchived((value) => !value)}
        >
          {archived ? t("agentChat.showActive") : t("agentChat.showArchived")}
        </button>
      </div>
      <div role="status">
        {filterName === undefined ? null : (
          <div className="agent-inbox__filter">
            <p>{t("agentInbox.filter", { agent: filterName })}</p>
            <button ref={clear} type="button" className="agent-threads__toggle" onClick={() => select(null)}>
              {t("agentInbox.filter.clear")}
            </button>
            {others ? <p className="agent-inbox__others">{t("agentInbox.filter.others", { count: others })}</p> : null}
          </div>
        )}
      </div>
      {threads.error ? (
        <p role="alert" className="agent-threads__status"><ErrorText error={threads.error} /></p>
      ) : null}
      {settled && sections.length === 0 ? (
        <div className="agent-threads__status" role="status">
          <p>{search ? t("agentChat.noMatches", { query: search }) : archived ? t("agentChat.noArchived") : filterName === undefined ? t("agentHome.empty") : t("agentInbox.filter.empty", { agent: filterName })}</p>
          {search || archived || filter !== null ? null : <p>{writable ? t("agentInbox.empty") : t("agentInbox.empty.readOnly")}</p>}
        </div>
      ) : null}
      {settled && sections.length > 0 && !search && !archived && !rows.needs_you.length && !others ? (
        <p className="agent-threads__status agent-inbox__calm">{t("agentInbox.calm")}</p>
      ) : null}
      <nav ref={list} className="agent-inbox" aria-labelledby={`${ids}-title`} hidden={!sections.length} {...pointer} {...focus}>
        {archived ? (
          <ul className="agent-threads__list">
            {/* What state an archived thread has says little: the newest first. */}
            {sections.flatMap((section) => rows[section]).sort((a, b) => b.last_activity_at.localeCompare(a.last_activity_at)).map((thread) => row(thread))}
          </ul>
        ) : sections.map((section) => {
          const all = rows[section];
          const shown = search || whole.has(section) ? all.length : rowsShown(section, all.length);
          return (
            <section key={section} className="agent-inbox__section" data-section={section} aria-labelledby={`${ids}-${section}`}>
              <h3 className="agent-inbox__title" id={`${ids}-${section}`}>
                {section === "working" ? <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" /> : null}
                <span>{sectionTitle(section)}</span>
                {section === "needs_you" ? (
                  <span className="agent-inbox__count">
                    <span aria-hidden="true">{all.length}</span>
                    <span className="sr-only">{t("agentInbox.count", { count: all.length })}</span>
                  </span>
                ) : null}
              </h3>
              <ul className="agent-threads__list">{all.slice(0, shown).map((thread) => row(thread, section))}</ul>
              {shown < all.length ? (
                <button
                  type="button"
                  className="agent-threads__toggle agent-inbox__more"
                  onClick={() => {
                    revealed.current = all[shown].id;
                    setWhole((sections) => new Set(sections).add(section));
                  }}
                >
                  {t("agentInbox.more", { count: all.length - shown })}
                </button>
              ) : null}
            </section>
          );
        })}
      </nav>
      {children?.(counts.current?.agents, select)}
    </div>
  );
}
