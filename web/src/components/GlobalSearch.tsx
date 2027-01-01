import { PlainButton } from "../lib/astryx";
import {
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent,
  type ReactNode,
} from "react";
import {
  listTasks,
  listThreads,
  searchAll,
  type SearchLibraryHit,
  type SearchMessageHit,
  type SearchResult,
  type TaskSummary,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useNavigate } from "../lib/router";
import { useMode } from "./ModeSwitch";
import { threadHref } from "../lib/modes";
import { useModules } from "../lib/modules";
import type { ModuleKey } from "../lib/api";
import { formatNumber, formatRelative, shortId, shortPath } from "../lib/format";
import { AgentBadge } from "./AgentBadge";
import { Dialog } from "./Dialog";
import { Icon, type IconName } from "./Icon";
import { KeyHint } from "./KeyHint";
import { QueueHoldChip } from "./QueueHoldChip";
import { Skeleton } from "./Skeleton";
import { StatusPill } from "./StatusPill";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import { t, type MessageKey } from "../i18n";
import { ErrorText } from "./ErrorText";

const RESULT_LIMIT = 20;
const RECENT_LIMIT = 5;
const DEBOUNCE_MS = 180;

type Destination = {
  /** The section's name, read with t() when the palette renders. */
  label: MessageKey;
  title?: string;
  to: string;
  icon: IconName;
  keys?: string[];
  /** Offered only while this module is on in the project. */
  module?: ModuleKey;
};

/** Panel sections, reachable from the palette as well as their g-shortcuts. */
const DESTINATIONS: Destination[] = [
  { label: "nav.dashboard", to: "/work", icon: "dashboard", keys: ["g", "d"] },
  { label: "nav.tasks", to: "/tasks", icon: "tasks", keys: ["g", "t"] },
  { label: "nav.bakeOffs", to: "/bake-offs", icon: "board", keys: ["g", "c"], module: "bake_offs" },
  { label: "nav.issues", to: "/issues", icon: "issues", keys: ["g", "i"], module: "issues" },
  { label: "nav.automations", to: "/automations", icon: "clock", keys: ["g", "m"], module: "automations" },
  { label: "nav.insights", to: "/insights", icon: "insights", keys: ["g", "n"], module: "insights" },
  { label: "nav.library", to: "/library", icon: "library", keys: ["g", "l"], module: "library" },
  { label: "nav.artifacts", to: "/artifacts", icon: "artifacts", keys: ["g", "f"], module: "artifacts" },
  { label: "nav.branches", to: "/branches", icon: "branch", keys: ["g", "b"], module: "git_review" },
  {
    label: "nav.pullRequests",
    to: "/pull-requests",
    icon: "pull-request",
    keys: ["g", "p"],
    module: "git_review",
  },
  { label: "nav.settings", to: "/settings", icon: "settings" },
];

type LibraryKind = "artifact" | "skill" | "memory";

type SearchItem =
  | { kind: "nav"; destination: Destination }
  | { kind: "task"; task: TaskSummary }
  | { kind: "message"; hit: SearchMessageHit }
  | { kind: LibraryKind; hit: SearchLibraryHit };

const LIBRARY_GROUPS: { kind: LibraryKind; label: MessageKey; icon: IconName }[] = [
  { kind: "artifact", label: "nav.artifacts", icon: "artifacts" },
  { kind: "skill", label: "globalSearch.group.skills", icon: "sparkles" },
  { kind: "memory", label: "globalSearch.group.memories", icon: "lightbulb" },
];

/** A message's role, as the palette names it. */
function roleLabel(role: SearchMessageHit["role"]): string {
  return t("globalSearch.message.role", { role });
}

/** A message's kind, as the palette names it. */
function kindLabel(kind: SearchMessageHit["kind"]): string {
  return t("globalSearch.message.kind", { kind });
}

/** Where a library hit opens: the artifact page, or its Library tab. */
function libraryPath(kind: LibraryKind, id: string): string {
  if (kind === "artifact") return `/artifacts/${encodeURIComponent(id)}`;
  const tab = kind === "skill" ? "skills" : "memories";
  return `/library?tab=${tab}&open=${encodeURIComponent(id)}`;
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** Highlight query tokens as plain text nodes; never injects HTML. */
function Highlighted({ text, query }: { text: string; query: string }): ReactNode {
  const tokens = useMemo(
    () =>
      Array.from(
        new Set(
          query
            .trim()
            .split(/\s+/)
            .filter(Boolean)
            .map((token) => token.toLowerCase()),
        ),
      ),
    [query],
  );
  if (!tokens.length || !text) return text;

  const pattern = new RegExp(`(${tokens.map(escapeRegExp).join("|")})`, "gi");
  const parts = text.split(pattern);
  return (
    <>
      {parts.map((part, index) =>
        tokens.includes(part.toLowerCase()) ? (
          <mark className="search-mark" key={`${index}-${part}`}>
            {part}
          </mark>
        ) : (
          <span key={`${index}-${part}`}>{part}</span>
        ),
      )}
    </>
  );
}

function itemId(index: number): string {
  return `global-search-option-${index}`;
}

export function GlobalSearch({
  open,
  onClose,
}: {
  open: boolean;
  onClose: () => void;
}): ReactNode {
  const navigate = useNavigate();
  const { scope, agent, work } = useMode();
  const projectSearch = scope === "work";
  const scopeLabel = scope === "agent" ? t("agentHome.search") : t("mode.switchAgent");
  const [query, setQuery] = useState("");
  const [debounced, setDebounced] = useState("");
  const [active, setActive] = useState(0);
  const settledRef = useRef<string | null>(null);

  const live = query.trim();
  const trimmed = debounced.trim();
  const api = useApi(
    async (signal): Promise<SearchResult> => {
      try {
        const data = await searchAll(trimmed, RESULT_LIMIT, signal);
        settledRef.current = trimmed;
        return data;
      } catch (error) {
        if (!signal.aborted) settledRef.current = trimmed;
        throw error;
      }
    },
    [trimmed],
    { enabled: open && projectSearch && trimmed.length > 0 },
  );
  const recentApi = useApi((signal) => listTasks({ limit: RECENT_LIMIT }, signal), [open], {
    enabled: open && projectSearch,
  });

  useEffect(() => {
    if (!open) return;
    settledRef.current = null;
    setQuery("");
    setDebounced("");
    setActive(0);
  }, [open]);

  useEffect(() => {
    const timer = window.setTimeout(() => setDebounced(query), DEBOUNCE_MS);
    return () => window.clearTimeout(timer);
  }, [query]);

  const searching = live.length > 0;
  const result = searching && trimmed && settledRef.current === trimmed ? api.data : null;
  const pending = projectSearch && searching && trimmed.length > 0 && settledRef.current !== trimmed;

  const threads = useApi((signal) => listThreads({ q: trimmed }, signal), [trimmed], {
    enabled: open && scope === "agent",
    scope: trimmed,
  });
  const modules = useModules();
  const offered = DESTINATIONS.filter((item) => !item.module || modules.on(item.module));
  const offeredKey = offered.map((item) => item.to).join("|");
  const destinations = useMemo(() => {
    const list: Destination[] = projectSearch
      ? DESTINATIONS.filter((item) => offeredKey.split("|").includes(item.to))
      : [];
    if (scope === "agent") {
      list.push({ label: "mode.switchWork", to: work, icon: "dashboard" });
    } else {
      list.push({ label: "mode.switchAgent", to: agent, icon: "comment" });
    }
    const matches = list.filter((item) => t(item.label).toLowerCase().includes(live.toLowerCase()));
    if (scope === "agent" && live === trimmed) {
      for (const thread of threads.data?.threads.slice(0, RESULT_LIMIT) ?? []) {
        matches.push({ label: "agentHome.threads", title: thread.title, to: threadHref(thread.id), icon: "comment" });
      }
    }
    return matches;
  }, [live, trimmed, offeredKey, projectSearch, scope, work, agent, threads.data]);
  const recent = searching ? [] : (recentApi.data?.tasks ?? []).slice(0, RECENT_LIMIT);
  const tasks = searching ? (result?.tasks ?? []) : recent;
  const messages = searching ? (result?.messages ?? []) : [];
  // Artifacts, skills and memories are found only while their module is on.
  const artifactsOn = modules.on("artifacts");
  const libraryOn = modules.on("library");
  const library = useMemo(
    () =>
      LIBRARY_GROUPS.filter((group) => (group.kind === "artifact" ? artifactsOn : libraryOn)).map((group) => ({
        ...group,
        hits:
          (searching
            ? group.kind === "artifact"
              ? result?.artifacts
              : group.kind === "skill"
                ? result?.skills
                : result?.memories
            : undefined) ?? [],
      })),
    [result, searching, artifactsOn, libraryOn],
  );

  const items: SearchItem[] = useMemo(
    () => [
      ...destinations.map<SearchItem>((destination) => ({ kind: "nav", destination })),
      ...tasks.map<SearchItem>((task) => ({ kind: "task", task })),
      ...library.flatMap((group) =>
        group.hits.map<SearchItem>((hit) => ({ kind: group.kind, hit })),
      ),
      ...messages.map<SearchItem>((hit) => ({ kind: "message", hit })),
    ],
    [destinations, tasks, library, messages],
  );

  useEffect(() => {
    setActive(0);
  }, [result, live]);

  useEffect(() => {
    if (!open) return;
    const element = document.getElementById(itemId(active));
    element?.scrollIntoView({ block: "nearest" });
  }, [active, open]);

  const openItem = (item: SearchItem | undefined) => {
    if (!item) return;
    if (item.kind === "nav") {
      navigate(item.destination.to);
    } else if (item.kind === "task") {
      navigate(`/tasks/${encodeURIComponent(item.task.id)}`);
    } else if (item.kind !== "message") {
      navigate(libraryPath(item.kind, item.hit.id));
    } else {
      const { hit } = item;
      navigate(
        `/tasks/${encodeURIComponent(hit.task_id)}?seq=${hit.seq}#msg-${encodeURIComponent(
          hit.message_id,
        )}`,
      );
    }
    onClose();
  };

  const onKeyDown = (event: ReactKeyboardEvent<HTMLInputElement>) => {
    if (event.key === "ArrowDown") {
      event.preventDefault();
      setActive((current) => (items.length ? (current + 1) % items.length : 0));
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      setActive((current) =>
        items.length ? (current - 1 + items.length) % items.length : 0,
      );
    } else if (event.key === "Enter") {
      event.preventDefault();
      openItem(items[active] ?? items[0]);
    }
  };

  const retry = () => {
    settledRef.current = null;
    api.refresh();
  };

  const libraryTotal = library.reduce((sum, group) => sum + group.hits.length, 0);
  const searchTotal = (result?.tasks.length ?? 0) + (result?.messages.length ?? 0) + libraryTotal;
  const taskOffset = destinations.length;
  // Option index of each library group's first hit: groups follow the tasks.
  const libraryOffsets: number[] = [];
  let nextOffset = taskOffset + tasks.length;
  for (const group of library) {
    libraryOffsets.push(nextOffset);
    nextOffset += group.hits.length;
  }
  const messageOffset = taskOffset + tasks.length + libraryTotal;

  const optionProps = (index: number) => ({
    id: itemId(index),
    tabIndex: -1,
    role: "option",
    "aria-selected": active === index,
    "data-active": String(active === index),
    onMouseDown: (event: MouseEvent<HTMLButtonElement>) => event.preventDefault(),
    onMouseMove: () => {
      if (active !== index) setActive(index);
    },
  });

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("globalSearch.title")}
      description={projectSearch ? t("globalSearch.description") : scopeLabel}
      width={720}
      className="search-dialog"
      bleed
    >
      <div className="search-palette">
        <div className="search-palette__field">
          <Icon name="search" size={18} />
          <TextInput
            label={projectSearch ? t("globalSearch.input.label") : scopeLabel}
            isLabelHidden
            size="lg"
            hasAutoFocus
            hasClear
            containerClassName="search-palette__input"
            controlClassName="search-palette__control"
            value={query}
            onChange={(value) => setQuery(value)}
            onKeyDown={onKeyDown}
            placeholder={projectSearch ? t("globalSearch.input.placeholder") : scopeLabel}
            role="combobox"
            aria-controls="global-search-results"
            aria-expanded={items.length > 0}
            aria-autocomplete="list"
            aria-activedescendant={items.length > 0 ? itemId(active) : undefined}
            hasSpellCheck={false}
            autoComplete="off"
            autoCapitalize="none"
          />
          <PlainButton
            className="search-palette__close"
            onClick={onClose}
            aria-label={t("globalSearch.close.label")}
            tooltip={t("globalSearch.close.tooltip")}
          >
            <KeyHint>esc</KeyHint>
            <Icon name="close" size={18} className="search-palette__x" />
          </PlainButton>
        </div>

        <div
          className="search-palette__body"
          id="global-search-results"
          role="listbox"
          aria-label={t("globalSearch.results")}
        >
          {destinations.length ? (
            <div role="group" aria-label={t("globalSearch.group.goTo")} className="search-group">
              <p className="search-group__title" aria-hidden="true">
                {t("globalSearch.group.goTo")}
              </p>
              {destinations.map((destination, index) => (
                <PlainButton
                  key={destination.to}
                  {...optionProps(index)}
                  className="search-result search-result--nav"
                  onClick={() => openItem({ kind: "nav", destination })}
                >
                  <span className="search-result__icon" aria-hidden="true">
                    <Icon name={destination.icon} size={15} />
                  </span>
                  <span className="search-result__title">
                    <Highlighted text={destination.title ?? t(destination.label)} query={live} />
                  </span>
                  <span className="search-result__keys" aria-hidden="true">
                    {destination.keys?.map((key) => <KeyHint key={key}>{key}</KeyHint>)}
                  </span>
                </PlainButton>
              ))}
            </div>
          ) : null}

          {threads.error ? <p role="alert"><ErrorText error={threads.error} /></p> : null}
          {!projectSearch && !destinations.length && !threads.error && !threads.loading && live === trimmed ? (
            <p className="search-palette__status" role="status">{t("globalSearch.empty", { query: live })}</p>
          ) : null}
          {searching && pending ? (
            <div className="search-palette__status" role="status">
              <span className="search-palette__spinner" aria-hidden="true" />
              {t("globalSearch.searching", { query: trimmed })}
            </div>
          ) : null}

          {searching && !pending && api.error ? (
            <div className="search-palette__error callout callout--warning" role="alert">
              <Icon name="warning" size={15} />
              <div className="callout__body">
                <p className="callout__title">{t("globalSearch.error.title")}</p>
                <p className="callout__text"><ErrorText error={api.error} /></p>
              </div>
              <Button label={t("common.retry")} variant="ghost" size="sm" onClick={retry} />
            </div>
          ) : null}

          {searching && !pending && !api.error && result && searchTotal === 0 ? (
            <div className="search-palette__status search-palette__status--empty" role="status">
              {t("globalSearch.empty", { query: trimmed })}
            </div>
          ) : null}

          {tasks.length && (!searching || !pending) ? (
            <div
              role="group"
              aria-label={searching ? t("nav.tasks") : t("globalSearch.group.recent")}
              className="search-group"
            >
              <p className="search-group__title" aria-hidden="true">
                {searching ? t("nav.tasks") : t("globalSearch.group.recent")}
                <span className="search-group__count">{formatNumber(tasks.length)}</span>
              </p>
              {tasks.map((task, offset) => {
                const index = taskOffset + offset;
                return (
                  <PlainButton
                    key={task.id}
                    {...optionProps(index)}
                    className="search-result"
                    onClick={() => openItem({ kind: "task", task })}
                  >
                    <StatusPill status={task.status} className="search-result__status" />
                    <span className="search-result__main">
                      <span className="search-result__title">
                        <Highlighted text={task.title} query={trimmed} />
                      </span>
                      <span className="search-result__meta">
                        <span className="search-result__repo" title={task.repo_path}>
                          {shortPath(task.repo_path)}
                        </span>
                        {task.queue_position ? (
                          <span className="queue-chip">
                            {t("globalSearch.task.queuePosition", { position: task.queue_position })}
                          </span>
                        ) : null}
                        {task.status === "queued" && task.queue_hold ? (
                          <QueueHoldChip hold={task.queue_hold} compact />
                        ) : null}
                        {task.parent_id ? (
                          <span className="relation-chip">
                            {t("globalSearch.task.parent", { id: shortId(task.parent_id) })}
                          </span>
                        ) : null}
                        {task.depends_on ? (
                          <span className="relation-chip">
                            {t("globalSearch.task.after", { id: shortId(task.depends_on) })}
                          </span>
                        ) : null}
                        {!searching ? <span>{formatRelative(task.updated_at)}</span> : null}
                      </span>
                    </span>
                    <AgentBadge kind={task.agent_kind} className="search-result__agent" />
                  </PlainButton>
                );
              })}
            </div>
          ) : null}

          {!searching && recentApi.loading && !recentApi.data ? (
            <div className="search-palette__skeletons" aria-hidden="true">
              <Skeleton width="68%" height={12} />
              <Skeleton width="52%" height={12} />
            </div>
          ) : null}

          {!pending
            ? library.map((group, groupIndex) =>
                group.hits.length ? (
                  <div
                    key={group.kind}
                    role="group"
                    aria-label={t(group.label)}
                    className="search-group"
                  >
                    <p className="search-group__title" aria-hidden="true">
                      {t(group.label)}{" "}
                      <span className="search-group__count">{formatNumber(group.hits.length)}</span>
                    </p>
                    {group.hits.map((hit, offset) => {
                      const index = libraryOffsets[groupIndex] + offset;
                      return (
                        <PlainButton
                          key={`${group.kind}-${hit.id}`}
                          {...optionProps(index)}
                          className="search-result search-result--library"
                          onClick={() => openItem({ kind: group.kind, hit })}
                        >
                          <span className="search-result__icon" aria-hidden="true">
                            <Icon name={group.icon} size={15} />
                          </span>
                          <span className="search-result__main">
                            <span className="search-result__title">
                              <Highlighted text={hit.title || shortId(hit.id)} query={trimmed} />
                            </span>
                            {hit.snippet && hit.snippet !== hit.title ? (
                              <span className="search-result__snippet">
                                <Highlighted text={hit.snippet} query={trimmed} />
                              </span>
                            ) : null}
                            <span className="search-result__meta">
                              {hit.type ? <span>{hit.type}</span> : null}
                              {hit.category ? <span>{hit.category}</span> : null}
                              <span>{formatRelative(hit.updated_at)}</span>
                            </span>
                          </span>
                          <KeyHint className="search-result__enter">↵</KeyHint>
                        </PlainButton>
                      );
                    })}
                  </div>
                ) : null,
              )
            : null}

          {messages.length && !pending ? (
            <div role="group" aria-label={t("globalSearch.group.messages")} className="search-group">
              <p className="search-group__title" aria-hidden="true">
                {t("globalSearch.group.messages")}{" "}
                <span className="search-group__count">{formatNumber(messages.length)}</span>
              </p>
              {messages.map((hit, offset) => {
                const index = messageOffset + offset;
                return (
                  <PlainButton
                    key={`${hit.task_id}-${hit.message_id}`}
                    {...optionProps(index)}
                    className="search-result search-result--message"
                    onClick={() => openItem({ kind: "message", hit })}
                  >
                    <span className="search-result__role" data-role={hit.role}>
                      {roleLabel(hit.role)}
                    </span>
                    <span className="search-result__main">
                      <span className="search-result__snippet">
                        <Highlighted text={hit.snippet} query={trimmed} />
                      </span>
                      <span className="search-result__meta">
                        <span className="search-result__repo">{shortId(hit.task_id)}</span>
                        <span>{kindLabel(hit.kind)}</span>
                        <span>{t("globalSearch.message.seq", { seq: hit.seq })}</span>
                        <span>{formatRelative(hit.created_at)}</span>
                      </span>
                    </span>
                    <KeyHint className="search-result__enter">↵</KeyHint>
                  </PlainButton>
                );
              })}
            </div>
          ) : null}

          {searching && pending && !result ? (
            <div className="search-palette__skeletons" aria-hidden="true">
              <Skeleton width="72%" height={12} />
              <Skeleton width="54%" height={12} />
              <Skeleton width="64%" height={12} />
            </div>
          ) : null}
        </div>

        <footer className="search-palette__foot">
          <span className="search-palette__hints">
            <span>
              <KeyHint>↑</KeyHint>
              <KeyHint>↓</KeyHint> {t("globalSearch.hint.move")}
            </span>
            <span>
              <KeyHint>↵</KeyHint> {t("globalSearch.hint.open")}
            </span>
            <span>
              <KeyHint>esc</KeyHint> {t("globalSearch.hint.close")}
            </span>
          </span>
          <span className="search-palette__count" aria-live="polite">
            {!projectSearch ? scopeLabel : searching
              ? result && !pending
                ? t("globalSearch.count", { count: searchTotal })
                : ""
              : t("globalSearch.scope")}
          </span>
        </footer>
      </div>
    </Dialog>
  );
}
