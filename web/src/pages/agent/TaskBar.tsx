import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { IssueLamp } from "../../components/IssueMarks";
import { StatusPill } from "../../components/StatusPill";
import { useCollapsedGroups } from "../../hooks/useCollapsedGroups";
import { t } from "../../i18n";
import type { Task } from "../../lib/api";
import { PlainButton } from "../../lib/astryx";
import { demoScopedKey } from "../../lib/demo";
import { issueStatusLabel } from "../../lib/issues";
import { userKey } from "../../lib/modes";
import { finishedShown, tasksByTier, type TaskTier } from "../../lib/taskCards";
import { ProjectViewerProvider, useViewer } from "../../lib/viewer";
import { limitTitle } from "./LimitStops";
import { WorkIssueLink } from "./ProposalDrafts";
import { LastReply, TaskBody, TaskCardsProvider, TaskMeta, useTaskCards } from "./TaskCard";
import { TaskLink } from "./TaskLink";
import { useThreadTasks, type ThreadTask } from "./ThreadTasks";
import { RequestBody, requestLine } from "./WaitingRequests";

/*
 * Every task of the thread beside the chat, from the first one its agent
 * started: a list with how each goes, and one of them opened with what its
 * card offers and what it asks. Without room beside the reading column it is
 * a button above the chat that opens the same as a sheet.
 *
 * It adds no way to decide: the body is the card's (TaskCard.tsx), a request
 * the one above the message box (WaitingRequests.tsx).
 */

/** Below this width of the pane (px) the bar would squeeze the reading column. */
const ROOM = 880;
const FOLDED = "bar";

/** Whether the bar fits beside the chat: by the pane, which the thread list also takes room from. */
function useRoom(ref: { current: HTMLElement | null }): boolean {
  const [room, setRoom] = useState(false);
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    const measure = () => setRoom(element.clientWidth >= ROOM);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [ref]);
  return room;
}

function tierLabel(tier: TaskTier): string {
  switch (tier) {
    case "waiting":
      return t("agentTasks.waiting");
    case "active":
      return t("agentTasks.active");
    default:
      return t("agentTasks.finished");
  }
}

/** A row in the list; `asks` also counts a usage limit that is not decided on. */
type Row = ThreadTask & { limit: string };

function TaskRow({ row, project, onOpen }: { row: Row; project: boolean; onOpen: () => void }): ReactNode {
  const about = [project ? row.project : "", row.limit || (row.asks && row.task ? requestLine(row.task) : "")].filter(Boolean).join(" · ");
  return (
    <li>
      <PlainButton className="agent-tasks__row" data-task={row.id} onClick={onOpen}>
        <span className="agent-tasks__name">{row.title}</span>
        <StatusPill status={row.status} className="agent-tasks__status" />
        {about ? <span className="agent-tasks__about">{about}</span> : null}
      </PlainButton>
    </li>
  );
}

/** The issue a task is for, with how that stands. */
function TaskIssue({ task, project }: { task: Task; project: string }): ReactNode {
  if (!task.issue) return null;
  return (
    <p className="agent-tasks__issue">
      <IssueLamp status={task.issue.status} />
      <WorkIssueLink projectId={project} issue={task.issue} className="agent-filed__link">
        <span className="agent-filed__id">{task.issue.identifier}</span>
        <span className="agent-filed__name">{task.issue.title}</span>
      </WorkIssueLink>
      <span className="agent-tasks__issue-state">{issueStatusLabel(task.issue.status)}</span>
    </p>
  );
}

function TaskDetail({ row, titleId, onBack }: { row: Row; titleId: string; onBack: () => void }): ReactNode {
  const { task, carded, status, asks } = row;
  return (
    <>
      <div className="agent-tasks__nav">
        <Button label={t("agentTasks.back")} size="sm" variant="ghost" icon={<Icon name="arrow-left" size={13} />} onClick={onBack} />
        <TaskLink {...carded} toRequest={asks}>{t("agentWaiting.open")}</TaskLink>
      </div>
      <div className="agent-tasks__detail">
        <div className="agent-action__head">
          <span className="lamp" data-status={status} data-lit={status === "done" || status === "stopped" ? undefined : "true"} aria-hidden="true" />
          <h3 className="agent-file__title agent-tasks__title" id={titleId} tabIndex={-1}>{row.title}</h3>
        </div>
        <TaskMeta status={status} task={task} project={row.project} />
        {task ? (
          <ProjectViewerProvider projectId={task.project_id}>
            <TaskIssue task={task} project={carded.action.project?.id ?? ""} />
            {asks ? (
              <div className="agent-tasks__request">
                <RequestBody task={task} carded={carded} advice={row.advice} setTask={row.setTask} refresh={row.refresh} />
              </div>
            ) : null}
            {status === "running" || status === "waiting" ? <LastReply task={task} working /> : null}
            <TaskBody task={task} setTask={row.setTask} refresh={row.refresh} answered={asks} />
          </ProjectViewerProvider>
        ) : row.error ? (
          <p className="agent-task__note" role="alert">
            <ErrorText error={row.error} /> <Button label={t("common.retry")} size="sm" variant="ghost" onClick={row.refresh} />
          </p>
        ) : (
          <p className="agent-task__note" role="status">{t("common.loading")}</p>
        )}
      </div>
    </>
  );
}

/** The list, or the task opened from it. */
function TaskList({ tiers }: { tiers: Record<TaskTier, Row[]> }): ReactNode {
  const { open, setOpen } = useThreadTasks();
  const titleId = useId();
  const listId = useId();
  const root = useRef<HTMLDivElement>(null);
  const [all, setAll] = useState(false);
  const rows = [...tiers.waiting, ...tiers.active, ...tiers.finished];
  const opened = rows.find(({ id }) => id === open);
  const several = new Set(rows.map(({ carded }) => carded.action.project?.id)).size > 1;

  // Into the task and back to its row: focus goes along. What stood in the
  // chat stays where it was, for nothing there moves.
  const moved = useRef<string | null>(null);
  const go = (task: string | null) => {
    moved.current = task ?? open;
    setOpen(task);
  };
  // A pressed button goes with the state it was for; focus stays in here.
  const held = useRef(false);
  useEffect(() => {
    const element = root.current;
    if (!element) return;
    const heading = () => element.querySelector<HTMLElement>("h3[tabindex]");
    if (moved.current) {
      const target = opened ? heading() : element.querySelector<HTMLElement>(`[data-task="${CSS.escape(moved.current)}"]`);
      moved.current = null;
      (target ?? element).focus({ preventScroll: Boolean(opened) });
    } else if (held.current && (!document.activeElement || document.activeElement === document.body)) {
      (heading() ?? element).focus({ preventScroll: true });
    }
  });

  return (
    <div
      ref={root}
      className="agent-tasks__body"
      tabIndex={-1}
      role={opened ? "region" : undefined}
      aria-labelledby={opened ? titleId : undefined}
      onFocus={() => { held.current = true; }}
      onBlur={(event) => {
        // Focus that moved elsewhere is the person's; one that vanished with its button is not.
        if (event.relatedTarget && !root.current?.contains(event.relatedTarget)) held.current = false;
      }}
    >
      {opened ? <TaskDetail key={opened.id} row={opened} titleId={titleId} onBack={() => go(null)} /> : (
        <div className="agent-tasks__list">
          {(["waiting", "active", "finished"] as const).map((tier) => {
            const tasks = tiers[tier];
            if (!tasks.length) return null;
            const shown = tier === "finished" && !all ? finishedShown(tasks.length) : tasks.length;
            return (
              <section key={tier} aria-labelledby={`${listId}-${tier}`}>
                <h3 className="agent-tasks__tier" id={`${listId}-${tier}`} data-tier={tier}>{tierLabel(tier)}</h3>
                <ul>
                  {tasks.slice(0, shown).map((row) => <TaskRow key={row.id} row={row} project={several} onOpen={() => go(row.id)} />)}
                </ul>
                {shown < tasks.length ? (
                  <Button
                    className="agent-tasks__more"
                    label={t("agentTasks.more", { count: tasks.length - shown })}
                    size="sm"
                    variant="ghost"
                    onClick={() => {
                      moved.current = tasks[shown].id;
                      setAll(true);
                    }}
                  />
                ) : null}
              </section>
            );
          })}
        </div>
      )}
    </div>
  );
}

/** Lays the thread's tasks beside the chat, or above it as a button when there is no room. */
export function TaskBar({ children }: { children: ReactNode }): ReactNode {
  const { user } = useViewer();
  const { tasks, limits, isWaitedOut, needed, setOpen, setShown } = useThreadTasks();
  const cards = useTaskCards();
  const titleId = useId();
  const pane = useRef<HTMLDivElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const room = useRoom(pane);
  const folded = useCollapsedGroups(userKey(demoScopedKey("platform.agentTasks"), user?.id));
  const isFolded = folded.collapsed.has(FOLDED);
  const [sheet, setSheet] = useState(false);

  const tiers = useMemo(() => {
    const stops = new Map(limits.filter((group) => !isWaitedOut(group)).flatMap(({ stop, tasks: stopped }) => stopped.map(({ id }) => [id, limitTitle(stop)] as const)));
    const rows = tasks.map((task): Row => ({ ...task, limit: stops.get(task.id) ?? "" }));
    const byTier = tasksByTier(rows.map(({ id, status, asks, limit }) => ({ id, status, asks: asks || Boolean(limit) })), needed);
    const row = ({ id }: { id: string }) => rows.find((candidate) => candidate.id === id) as Row;
    return { waiting: byTier.waiting.map(row), active: byTier.active.map(row), finished: byTier.finished.map(row) };
  }, [tasks, limits, isWaitedOut, needed]);

  const any = tasks.length > 0;
  const inSheet = !room && sheet;
  const isShown = any && (room ? !isFolded : sheet);
  // Before the paint, so a request never has two forms on screen.
  useLayoutEffect(() => setShown(isShown), [isShown, setShown]);
  // Room came back, or the last task went: the sheet has no place any more.
  useEffect(() => {
    if (room || !any) setSheet(false);
  }, [room, any]);

  const closeSheet = () => {
    setSheet(false);
    setOpen(null);
  };
  const refocus = useRef(false);
  const fold = () => {
    refocus.current = true;
    folded.toggle(FOLDED);
  };
  useEffect(() => {
    if (!refocus.current) return;
    refocus.current = false;
    toggle.current?.focus();
  }, [isFolded]);

  // The chat and what is above the message box lie behind the sheet.
  const inBar = useMemo(() => {
    const { showRequest, showTurn } = cards;
    if (!inSheet) return cards;
    const leave = (go: () => void) => {
      setSheet(false);
      setOpen(null);
      window.requestAnimationFrame(() => window.requestAnimationFrame(go));
    };
    return {
      ...cards,
      showRequest: (task: string) => {
        leave(() => showRequest(task));
        return true;
      },
      showTurn: (seq: number) => leave(() => showTurn(seq)),
    };
  }, [cards, inSheet, setOpen]);

  const waiting = tiers.waiting.length;
  const mark = waiting ? <span className="agent-tasks__mark" aria-hidden="true">{waiting}</span> : null;
  const says = t("agentTasks.count", { count: tasks.length, waiting });
  const list = <TaskCardsProvider value={inBar}><TaskList tiers={tiers} /></TaskCardsProvider>;

  return (
    <div ref={pane} className="agent-pane__body" data-tasks={!any ? undefined : !room ? "button" : isFolded ? "folded" : "open"}>
      {any && !room ? (
        <PlainButton className="agent-tasks-button" aria-haspopup="dialog" onClick={() => setSheet(true)}>
          <Icon name="tasks" size={14} />
          <span>{t("agentTasks.some", { count: tasks.length })}</span>
          {waiting ? <span className="agent-tasks__mark">{t("agentTasks.wait", { count: waiting })}</span> : null}
        </PlainButton>
      ) : null}
      {children}
      {any && room ? (
        <aside className="agent-tasks" data-folded={isFolded || undefined} aria-labelledby={isFolded ? undefined : titleId} aria-label={isFolded ? t("agentTasks.title") : undefined}>
          {isFolded ? (
            <PlainButton ref={toggle} className="agent-tasks__unfold" aria-expanded={false} aria-label={t("agentTasks.unfold", { tasks: says })} tooltip={says} onClick={fold}>
              <Icon name="tasks" size={16} />
              <span className="agent-tasks__count" aria-hidden="true">{tasks.length}</span>
              {mark}
            </PlainButton>
          ) : (
            <>
              <div className="agent-tasks__head">
                <h2 className="agent-tasks__heading" id={titleId}>{t("agentTasks.title")}</h2>
                <span className="agent-tasks__count">{tasks.length}</span>
                <IconButton
                  ref={toggle}
                  label={t("agentTasks.fold")}
                  tooltip={t("agentTasks.fold")}
                  variant="ghost"
                  size="sm"
                  aria-expanded
                  icon={<Icon name="chevron-right" size={14} />}
                  onClick={fold}
                />
              </div>
              {list}
            </>
          )}
        </aside>
      ) : null}
      <Dialog open={any && inSheet} onClose={closeSheet} title={t("agentTasks.title")} purpose="info" bleed width={560} className="agent-tasks-sheet">
        {list}
      </Dialog>
    </div>
  );
}
