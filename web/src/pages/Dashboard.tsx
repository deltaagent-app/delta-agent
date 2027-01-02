import { useViewer, canOperate, isAdmin } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import {
  memo,
  useCallback,
  useId,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
} from "react";
import {
  answerTask,
  errorCode,
  errorDetailFor,
  errorMessage,
  getAgents,
  markTaskDone,
  reorderQueue,
  runtimeName,
  warningText,
  type Dashboard as DashboardData,
  type DashboardRun,
  type RepoWarning,
  type SubtaskSummary,
  type TaskSummary,
} from "../lib/api";
import { useApi, type UseApiResult } from "../hooks/useApi";
import { formatLocale, serverText, t, tRich } from "../i18n";
import { useSetup } from "../lib/setup";
import { toast } from "../hooks/useToasts";
import { useKeyboard } from "../lib/shortcuts";
import { pauseHolding, usePause } from "../lib/pause";
import { BAKE_OFFS_HREF } from "../lib/bakeOffs";
import { useModules } from "../lib/modules";
import { useProject } from "../lib/project";
import { Link } from "../lib/router";
import {
  backgroundSummary,
  formatCost,
  formatDateTime,
  formatDurationSeconds,
  formatRelative,
  secondsBetween,
  shortPath,
  statusLabel,
  truncate,
} from "../lib/format";
import {
  isOpenSubtask,
  openSubtaskCount,
  subtaskBreakdown,
  subtaskLampLit,
  subtaskNoun,
  treeRows,
  type TreeRow,
} from "../lib/subtasks";
import { AgentBadge } from "../components/AgentBadge";
import { Ago, ClockText } from "../components/Ago";
import { CodeQuestionMark } from "../components/CodeQuestion";
import { OutsideSandboxChip, PermissionModeChip } from "../components/PermissionModeField";
import {
  DialogChoices,
  describeChoice,
  dialogAnswer,
  type DialogChoice,
} from "../components/ApprovalBar";
import { BakeOffRow } from "../components/BakeOffRow";
import { BriefBox } from "../components/BriefBox";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { ErrorDetails, ErrorText } from "../components/ErrorText";
import { KeyHint } from "../components/KeyHint";
import { QueueHoldChip } from "../components/QueueHoldChip";
import { SandboxAskChip, SandboxQuestionCards } from "../components/SandboxQuestions";
import { SecretChip } from "../components/SecretChip";
import { HerdrInstallLink, herdrProblem, herdrProblemTitle, UseHostButton } from "../components/HerdrProblem";
import { LineDiagram } from "../components/LineDiagram";
import { Skeleton, SkeletonRows } from "../components/Skeleton";
import { StatusPill } from "../components/StatusPill";
import { SubtaskLamps } from "../components/SubtaskLamps";
import { TreeLines } from "../components/TreeLines";
import { heldTasks, pendingQuestions } from "../lib/sandboxAsk";
import { terminalExcerpt } from "../lib/terminalText";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { PageTitle } from "../components/PageHelp";
import { SampleBriefs } from "../components/SampleBriefs";
import { isSampleProject } from "../lib/sampleBriefs";

function runStats(run: DashboardRun, now: number): string {
  const settled = ["done", "failed", "stopped"].includes(run.status);
  const seconds =
    (settled ? run.duration_seconds : undefined) ??
    secondsBetween(run.started_at, settled ? run.last_activity_at : now, now) ??
    run.duration_seconds;
  const duration = seconds !== undefined ? formatDurationSeconds(seconds) : "—";
  const cost = run.cost_usd ?? 0;
  return cost > 0 ? `${duration} · ${formatCost(cost)}` : duration;
}

const taskHref = (id: string) => `/tasks/${encodeURIComponent(id)}`;

/**
 * Markdown as one line of plain prose: no heading marks, emphasis, code
 * ticks, list or quote markers, and links keep only their text. The server
 * truncates the message, so a fence may be left open.
 */
function plainText(markdown: string): string {
  return markdown
    .replace(/```[\s\S]*?(?:```|$)/g, " ")
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/^[ \t]*(?:-{3,}|\*{3,}|_{3,})[ \t]*$/gm, " ")
    .replace(/^[ \t]{0,3}#{1,6}[ \t]+/gm, "")
    .replace(/^[ \t]*>[ \t]?/gm, "")
    .replace(/^[ \t]*(?:[-*+]|\d+[.)])[ \t]+(?:\[[ xX]\][ \t]+)?/gm, "")
    .replace(/(\*\*|__)(.+?)\1/g, "$2")
    .replace(/(^|[^\w*])\*(?!\s)([^*\n]+?)\*(?!\w)/g, "$1$2")
    .replace(/(^|[^\w_])_(?!\s)([^_\n]+?)_(?!\w)/g, "$1$2")
    .replace(/~~(.+?)~~/g, "$1")
    .replace(/`+/g, "")
    .replace(/\s+/g, " ")
    .trim();
}

/**
 * The last message as it should read on a card. A terminal-sourced run's last
 * message is a pane capture: strip it to the reply and drop the echoed brief,
 * exactly as the conversation does. Other messages lose their markdown.
 */
function messageExcerpt(run: DashboardRun, max: number): string {
  const raw = run.last_message?.trim() ?? "";
  if (!raw) return "";
  if (run.last_message_kind === "terminal") {
    return terminalExcerpt(raw, run.prompt ? [run.prompt] : [], max);
  }
  if (run.last_message_msg) {
    // A status line Platform wrote, in the panel's language; the server
    // clipped its English, so the wording is clipped here.
    return truncate(plainText(serverText(run.last_message_msg, raw)), max);
  }
  return plainText(raw);
}

/**
 * The agent's report on a review card. A status line ("Turn settled…") is
 * the panel talking, not the agent, so it never stands in for the report.
 */
function reportText(run: DashboardRun): string {
  if (run.last_message_kind === "status") {
    return t("dashboard.report.status");
  }
  return (
    messageExcerpt(run, 300) ||
    t("dashboard.report.empty")
  );
}

/** "Subtask of <parent>", above a subtask's title away from its parent. */
function ParentLine({ run }: { run: DashboardRun }): ReactNode {
  return (
    <span
      className="run__parent"
      title={t("dashboard.parent.delegatedBy", {
        known: run.parent_title ? "yes" : "no",
        parent: run.parent_title,
      })}
    >
      <Icon name="subtask" size={12} />
      <span className="run__parent-title">
        {t("dashboard.parent.subtaskOf", { known: run.parent_title ? "yes" : "no", parent: run.parent_title })}
      </span>
    </span>
  );
}

const RunRow = memo(function RunRow({
  run,
  tree,
}: {
  run: DashboardRun;
  /** Set when the row is drawn as part of a delegation family. */
  tree?: TreeRow<DashboardRun>;
}): ReactNode {
  const depth = tree?.guides.length ?? 0;
  const subtasks = run.subtasks ?? [];
  const open = openSubtaskCount(subtasks);
  const waitsOnSubtasks = run.status === "waiting" && open > 0;
  const background = backgroundSummary(run.background);
  return (
    <Link
      to={taskHref(run.task_id)}
      className="run"
      data-status={run.status}
      data-depth={depth || undefined}
      style={depth ? ({ "--depth": depth } as CSSProperties) : undefined}
      data-dashboard-nav
    >
      {tree ? <TreeLines guides={tree.guides} stem={tree.stem} /> : null}
      <span
        className="lamp run__lamp"
        data-status={run.status}
        data-lit="true"
        aria-hidden="true"
      />
      <span className="run__body">
        {run.parent_id ? (
          depth ? (
            <span className="sr-only">
              {t("dashboard.run.subtaskOfAbove", {
                known: run.parent_title ? "yes" : "no",
                parent: run.parent_title,
              })}
            </span>
          ) : (
            <ParentLine run={run} />
          )
        ) : null}
        <span className="run__title">{run.title}</span>
        <span className="run__latest">
          {run.warning ? (
            <span className="run__warning" title={warningText(run)}>
              <Icon name="warning" size={13} />
              <span className="sr-only">{t("dashboard.run.warning", { warning: warningText(run) })}</span>
            </span>
          ) : null}
          <AgentBadge kind={run.agent_kind} />
          <PermissionModeChip mode={run.permission_mode} sandboxed={run.sandbox_state === "sandbox"} cautionOnly />
          <OutsideSandboxChip state={run.sandbox_state} />
          {run.question ? <CodeQuestionMark /> : null}
          <SecretChip count={run.pending_secret_requests} />
          <SandboxAskChip count={run.pending_sandbox_questions} />
          {run.current_tool ? (
            <span className="tool-chip" title={t("dashboard.run.latestTool", { tool: run.current_tool })}>
              {run.current_tool}
            </span>
          ) : null}
          {run.status === "waiting" ? (
            <span className="run__snippet run__snippet--background">
              {tRich(
                waitsOnSubtasks && background
                  ? "dashboard.run.waitsOnBoth"
                  : waitsOnSubtasks
                    ? "dashboard.run.waitsOnSubtasks"
                    : "dashboard.run.waitsOnBackground",
                {
                  waits: (chunks) => <span className="run__waits">{chunks}</span>,
                  subtasks: (chunks) => <span className="run__waits-on">{chunks}</span>,
                  background: (chunks) => <code className="mono">{chunks}</code>,
                  noun: subtaskNoun(open),
                  work: background || t("dashboard.run.backgroundWork"),
                },
              )}
            </span>
          ) : (
            <span className="run__snippet">
              {messageExcerpt(run, 160) ||
                (run.status === "starting" ? t("dashboard.run.opening") : t("dashboard.run.working"))}
            </span>
          )}
        </span>
        {subtasks.length ? (
          <span className="run__family">
            <SubtaskLamps subtasks={subtasks} />
            <span className="run__family-text">
              {t("dashboard.run.family", {
                noun: subtaskNoun(subtasks.length),
                breakdown: subtaskBreakdown(subtasks),
              })}
            </span>
          </span>
        ) : null}
      </span>
      <span className="run__time">
        <span className="tabular" title={t("dashboard.run.statsTitle")}>
          <ClockText text={(now) => runStats(run, now)} />
        </span>
        <span className="run__when" title={formatDateTime(run.last_activity_at)}>
          <ClockText
            text={(now) =>
              t("dashboard.run.active", { when: formatRelative(run.last_activity_at, now) })
            }
          />
        </span>
        <span className="run__repo mono" title={run.repo_path}>
          {shortPath(run.repo_path)}
        </span>
      </span>
    </Link>
  );
});

const CALL_SUBTASKS_SHOWN = 6;

/**
 * A parent's subtasks on its card: each one a link with its lamp and state,
 * and what is left to hand back.
 */
function CallSubtasks({
  parentId,
  subtasks,
}: {
  parentId: string;
  subtasks: SubtaskSummary[];
}): ReactNode {
  // Open subtasks first, so a long family still shows what is under way.
  const shown = [
    ...subtasks.filter((sub) => isOpenSubtask(sub.status)),
    ...subtasks.filter((sub) => !isOpenSubtask(sub.status)),
  ].slice(0, CALL_SUBTASKS_SHOWN);
  const hidden = subtasks.length - shown.length;
  const unsent = subtasks.filter(
    (sub) => (sub.status === "review" || sub.status === "done") && !sub.handed_back_at,
  ).length;
  return (
    <div className="call__subtasks">
      <p className="call__subtasks-head">
        <span className="call__report-label">{subtaskNoun(subtasks.length)}</span>
        <span className="call__subtasks-summary">
          {subtaskBreakdown(subtasks)}
          {unsent ? ` · ${t("dashboard.subtasks.unsent", { count: unsent })}` : ""}
        </span>
      </p>
      <ul className="call__subtask-list">
        {shown.map((sub) => (
          <li key={sub.id}>
            <Link to={taskHref(sub.id)} className="call__subtask" data-status={sub.status}>
              <span
                className="lamp call__subtask-lamp"
                data-status={sub.status}
                data-lit={subtaskLampLit(sub.status)}
                data-hollow={sub.status === "queued" || sub.status === "done"}
                aria-hidden="true"
              />
              <span className="call__subtask-title">{sub.title}</span>
              <span className="call__subtask-state">
                {sub.handed_back_at
                  ? t("dashboard.subtasks.stateSent", { status: statusLabel(sub.status) })
                  : statusLabel(sub.status)}
              </span>
            </Link>
          </li>
        ))}
      </ul>
      {hidden > 0 ? (
        <Link to={taskHref(parentId)} className="call__subtasks-more">
          {t("dashboard.subtasks.more", { count: hidden })}
        </Link>
      ) : null}
    </div>
  );
}

/** An answer holds this one up: of a dialog, or of its sandbox. */
const isHeld = (run: DashboardRun): boolean => run.status === "needs_input" || Boolean(run.pending_sandbox_questions);

const CallCard = memo(function CallCard({
  run,
  busy,
  onAnswer,
  onDone,
  onChanged,
}: {
  run: DashboardRun;
  busy: "answer" | "done" | null;
  onChanged: () => void;
  onAnswer: (run: DashboardRun, choice: DialogChoice) => Promise<void>;
  onDone: (run: DashboardRun) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const isReview = run.status === "review";
  const pending = busy !== null;
  const asked = pendingQuestions(run, operates);

  return (
    <article className="call" data-status={asked.length ? "needs_input" : run.status}>
      <header className="call__head">
        <StatusPill status={run.status} />
        <AgentBadge kind={run.agent_kind} />
        <PermissionModeChip mode={run.permission_mode} sandboxed={run.sandbox_state === "sandbox"} cautionOnly />
        <OutsideSandboxChip state={run.sandbox_state} />
        {run.question ? <CodeQuestionMark /> : null}
        <span className="call__repo mono" title={run.repo_path}>
          {shortPath(run.repo_path)}
        </span>
        <span className="call__stats tabular" title={t("dashboard.call.statsTitle")}>
          <ClockText text={(now) => runStats(run, now)} />
        </span>
      </header>

      {run.parent_id ? (
        <p className="call__parent">
          <Icon name="subtask" size={13} />
          <span>
            {tRich("dashboard.call.subtaskOf", {
              parent: (
                <Link to={taskHref(run.parent_id)} className="call__parent-link">
                  {run.parent_title || t("dashboard.call.parentFallback")}
                </Link>
              ),
            })}
          </span>
        </p>
      ) : null}

      <Link to={taskHref(run.task_id)} className="call__title" data-dashboard-nav>
        {run.title}
      </Link>

      {asked.length ? <SandboxQuestionCards questions={asked} onChanged={onChanged} /> : null}

      {isReview ? (
        <div className="call__report">
          <p className="call__report-label">{t("dashboard.call.report")}</p>
          <p className="call__report-text">{reportText(run)}</p>
        </div>
      ) : run.dialog ? (
        <div className="call__dialog">
          {run.dialog.question || run.dialog.title ? (
            <p className="call__ask">{run.dialog.question || run.dialog.title}</p>
          ) : null}
          {run.dialog.context ? <pre className="call__prompt">{run.dialog.context}</pre> : null}
          {operates ? (
            <DialogChoices
              dialog={run.dialog}
              busy={pending}
              onAnswer={(choice) => onAnswer(run, choice)}
              compact
            />
          ) : null}
        </div>
      ) : run.status !== "needs_input" ? null : (
        <pre className="call__prompt">
          {run.pending_prompt?.trim() ||
            t("dashboard.call.blocked")}
        </pre>
      )}

      {run.subtasks?.length ? <CallSubtasks parentId={run.task_id} subtasks={run.subtasks} /> : null}

      <footer className="call__foot">
        <span className="call__context">
          <SecretChip count={run.pending_secret_requests} />
          <SandboxAskChip count={run.pending_sandbox_questions} />
          {run.current_tool ? (
            <span className="tool-chip" title={t("dashboard.run.latestTool", { tool: run.current_tool })}>
              {run.current_tool}
            </span>
          ) : null}
          {run.warning ? (
            <span className="warning-badge" title={warningText(run)} tabIndex={0}>
              <Icon name="warning" size={12} />
              {t("dashboard.call.warning")}
            </span>
          ) : null}
          <span className="call__since" title={formatDateTime(run.last_activity_at)}>
            <ClockText
              text={(now) =>
                isReview
                  ? t("dashboard.call.settled", { when: formatRelative(run.last_activity_at, now) })
                  : t("dashboard.call.waiting", { when: formatRelative(run.last_activity_at, now) })
              }
            />
          </span>
        </span>
        <span className="call__actions">
          {isReview ? (
            <>
              <Button href={taskHref(run.task_id)} label={t("dashboard.call.reviewReply")} variant="ghost" size="sm" />
              {operates ? (
                <Button
                  label={t("dashboard.call.markDoneLabel", { title: run.title })}
                  variant="primary"
                  size="sm"
                  icon={<Icon name="check" size={14} />}
                  tooltip={t("dashboard.call.markDoneTooltip")}
                  isDisabled={pending}
                  onClick={() => onDone(run)}
                  aria-busy={busy === "done"}
                >
                  {busy === "done" ? t("dashboard.call.marking") : t("dashboard.call.markDone")}
                </Button>
              ) : null}
            </>
          ) : (
            <Button
              href={taskHref(run.task_id)}
              label={run.dialog || run.status !== "needs_input" ? t("common.open") : t("dashboard.call.openToAnswer")}
              variant="ghost"
              size="sm"
            />
          )}
        </span>
      </footer>
    </article>
  );
});

const QueueRow = memo(function QueueRow({
  task,
  parentTitle,
  dependsOnTitle,
  operates,
  showMove,
  isFirst,
  isLast,
  reordering,
  prevBandDiffers,
  nextBandDiffers,
  onMove,
}: {
  task: TaskSummary;
  parentTitle?: string;
  dependsOnTitle?: string;
  operates: boolean;
  showMove: boolean;
  isFirst: boolean;
  isLast: boolean;
  reordering: boolean;
  prevBandDiffers: boolean;
  nextBandDiffers: boolean;
  onMove: (taskId: string, delta: 1 | -1) => void;
}): ReactNode {
  return (
    <li className="queue__item">
      <Link
        to={taskHref(task.id)}
        className="queue__row"
        data-waiting={Boolean(task.depends_on || task.queue_hold)}
        data-dashboard-nav
        data-queue-id={task.id}
      >
        <span className="queue-chip queue-chip--position">
          #{task.queue_position ?? "–"}
        </span>
        <span className="queue__title">{task.title}</span>
        <span className="queue__meta">
          {task.queue_hold ? <QueueHoldChip hold={task.queue_hold} /> : null}
          {task.subtask_key && task.parent_id ? (
            <span
              className="relation-chip relation-chip--subtask"
              title={t("dashboard.queue.subtaskOf", {
                known: parentTitle ? "yes" : "no",
                parent: parentTitle,
              })}
            >
              <Icon name="subtask" size={12} />
              <span className="relation-chip__text">
                {parentTitle || t("dashboard.queue.anotherTask")}
              </span>
            </span>
          ) : null}
          {task.depends_on ? (
            <span className="relation-chip" title={t("dashboard.queue.waitsFor", { id: task.depends_on })}>
              {dependsOnTitle
                ? t("dashboard.queue.after", { title: dependsOnTitle })
                : t("dashboard.queue.afterEarlier")}
            </span>
          ) : null}
          <SecretChip count={task.pending_secret_requests} />
          <SandboxAskChip count={task.pending_sandbox_questions} />
          {task.warning ? (
            <span className="waiting-chip" title={warningText(task)}>
              {t("dashboard.queue.waiting")}
            </span>
          ) : null}
          <AgentBadge kind={task.agent_kind} />
          <PermissionModeChip mode={task.permission_mode} sandboxed={task.sandbox_state === "sandbox"} cautionOnly />
          <OutsideSandboxChip state={task.sandbox_state} />
          {task.question ? <CodeQuestionMark /> : null}
          <span className="mono queue__repo">{shortPath(task.repo_path)}</span>
        </span>
      </Link>
      {operates && showMove ? (
        <span className="queue__move">
          <IconButton
            label={t("dashboard.queue.moveUp", { title: task.title })}
            icon={<Icon name="chevron-up" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={
              prevBandDiffers
                ? t("dashboard.queue.aheadHigher")
                : t("dashboard.queue.moveUpTip")
            }
            isDisabled={reordering || isFirst}
            onClick={() => onMove(task.id, -1)}
            tabIndex={-1}
            className="queue__move-button"
          />
          <IconButton
            label={t("dashboard.queue.moveDown", { title: task.title })}
            icon={<Icon name="chevron-down" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={
              nextBandDiffers
                ? t("dashboard.queue.behindLower")
                : t("dashboard.queue.moveDownTip")
            }
            isDisabled={reordering || isLast}
            onClick={() => onMove(task.id, 1)}
            tabIndex={-1}
            className="queue__move-button"
          />
        </span>
      ) : null}
    </li>
  );
});

const FinishedRow = memo(function FinishedRow({ run }: { run: DashboardRun }): ReactNode {
  return (
    <li>
      <Link
        to={taskHref(run.task_id)}
        className="finished__row"
        data-status={run.status}
        data-dashboard-nav
      >
        <StatusPill status={run.status} className="finished__status" />
        <span className="finished__title">
          {run.parent_id ? (
            <span
              className="finished__subtask"
              title={t("dashboard.parent.subtaskOf", {
                known: run.parent_title ? "yes" : "no",
                parent: run.parent_title,
              })}
            >
              <Icon name="subtask" size={12} />
              <span className="sr-only">
                {t("dashboard.finished.subtaskOf", {
                  known: run.parent_title ? "yes" : "no",
                  parent: run.parent_title,
                })}
              </span>
            </span>
          ) : null}
          {run.title}
        </span>
        <span className="finished__meta tabular">
          {run.question ? <><CodeQuestionMark chip={false} /> · </> : null}
          <ClockText text={(now) => runStats(run, now)} /> ·{" "}
          <span title={formatDateTime(run.last_activity_at)}>
            <Ago iso={run.last_activity_at} />
          </span>
        </span>
      </Link>
    </li>
  );
});

function ExternalDbWritesBanner({ count, last }: { count: number; last: string }): ReactNode {
  return (
    <div className="banner banner--danger" role="alert">
      <Icon name="warning" size={16} />
      <div className="banner__body">
        <p className="banner__title">{t("dashboard.db.title")}</p>
        <p className="banner__text">
          <ClockText
            text={(now) =>
              t("dashboard.db.body", {
                count,
                when: formatRelative(last, now),
              })
            }
          />
        </p>
      </div>
    </div>
  );
}

/** "2 need input · 1 to review", for the group that waits on you. */
function waitingBreakdown(held: number, review: number): string {
  return [
    held ? t("dashboard.waiting.held", { count: held }) : "",
    review ? t("dashboard.waiting.review", { count: review }) : "",
  ]
    .filter(Boolean)
    .join(" · ");
}

/** "one waiting on subtasks · 2 waiting on background work". */
function waitsPhrase(subtasks: number, background: number): string[] {
  const parts: string[] = [];
  if (subtasks > 0) parts.push(t("dashboard.waits.subtasks", { count: subtasks }));
  if (background > 0) parts.push(t("dashboard.waits.background", { count: background }));
  return parts;
}

/**
 * The board's headline. Its count is the rail's attention badge: needs input
 * plus review, from the same counts.
 */
function headline(
  held: number,
  review: number,
  running: number,
  subtaskWaits: number,
  background: number,
  paused: boolean,
): { title: string; detail?: string } {
  if (held > 0 && review > 0) {
    return {
      title: t("dashboard.headline.waitingOnYou", { count: held + review }),
      detail: waitingBreakdown(held, review),
    };
  }
  if (held > 0) return { title: t("dashboard.headline.needInput", { count: held }) };
  if (review > 0) return { title: t("dashboard.headline.review", { count: review }) };
  if (running > 0 || subtaskWaits > 0 || background > 0) {
    const parts: string[] = [];
    if (running > 0) parts.push(t("dashboard.headline.running", { count: running }));
    parts.push(...waitsPhrase(subtaskWaits, background));
    // A pause holds new work: the line is not clear, even when it is quiet.
    return {
      title: paused
        ? t("dashboard.headline.pausedWith", { parts: parts.join(" · ") })
        : t("dashboard.headline.clearWith", { parts: parts.join(" · ") }),
    };
  }
  return { title: paused ? t("dashboard.headline.paused") : t("dashboard.headline.clear") };
}

type TaskName = { id?: string; title: string };

/**
 * The tasks sharing one checkout, by title: from the warning itself, else
 * from the board, else as a task in another project. Never an id fragment.
 */
function sharingTasks(warning: RepoWarning, titles: Map<string, string>): TaskName[] {
  if (warning.tasks?.length) return warning.tasks;
  const named: TaskName[] = [];
  let unknown = 0;
  for (const id of warning.task_ids) {
    const title = titles.get(id);
    if (title) named.push({ id, title });
    else unknown += 1;
  }
  if (unknown === 1) named.push({ title: t("dashboard.checkouts.otherProject") });
  if (unknown > 1) named.push({ title: t("dashboard.checkouts.otherProjects", { count: unknown }) });
  return named;
}

/** A list of elements in the locale's list style ("a, b and c"). */
function joinList(items: ReactNode[]): ReactNode[] {
  const parts = new Intl.ListFormat(formatLocale(), { type: "conjunction" }).formatToParts(
    items.map((_, index) => String(index)),
  );
  return parts.map((part, index) =>
    part.type === "element" ? (
      <span key={index}>{items[Number(part.value)]}</span>
    ) : (
      <span key={index}>{part.value}</span>
    ),
  );
}

/**
 * Shared-checkout warnings: a caution, not a held agent, so one plain line
 * with a yellow icon that opens to the list.
 */
function CheckoutWarnings({
  warnings,
  titles,
}: {
  warnings: RepoWarning[];
  titles: Map<string, string>;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const listId = useId();
  const summary = t("dashboard.checkouts.summary", { count: warnings.length });

  return (
    <div className="checkouts" data-open={open}>
      <PlainButton
        className="checkouts__toggle"
        aria-expanded={open}
        aria-controls={listId}
        onClick={() => setOpen((value) => !value)}
      >
        <span className="checkouts__icon" aria-hidden="true">
          <Icon name="warning" size={15} />
        </span>
        <span className="checkouts__summary">{summary}</span>
        <span className="checkouts__chevron" aria-hidden="true">
          <Icon name="chevron-down" size={14} />
        </span>
      </PlainButton>
      <div id={listId} className="checkouts__body" hidden={!open}>
        <ul className="checkouts__list">
          {warnings.map((warning) => {
            const tasks = sharingTasks(warning, titles);
            return (
              <li key={warning.repo_path} className="checkouts__item">
                <span className="checkouts__path mono" title={warning.repo_path}>
                  {shortPath(warning.repo_path)}
                </span>
                <span className="checkouts__tasks">
                  {joinList(
                    tasks.map((task, index) => (
                      <span key={task.id ?? `other-${index}`}>
                        {task.id ? <Link to={taskHref(task.id)}>{task.title}</Link> : task.title}
                      </span>
                    )),
                  )}
                </span>
              </li>
            );
          })}
        </ul>
        <p className="checkouts__note">
          {t("dashboard.checkouts.note")}
        </p>
      </div>
    </div>
  );
}

export function Dashboard({
  dashboard: api,
  onNewTask,
}: {
  /** The shell's dashboard read, shared with the rail. */
  dashboard: UseApiResult<DashboardData>;
  onNewTask: (prompt?: string) => void;
}): ReactNode {
  const { openSetup } = useSetup();
  // No clock here: each relative time and running duration reads the shared
  // one (useClock), so the page renders only when its data or state changes.
  const operates = canOperate(useViewer().role);
  const admin = isAdmin(useViewer().role);
  const modules = useModules();
  const bakeOffsOn = modules.on("bake_offs");
  const data = api.data;
  const refresh = api.refresh;
  const setData = api.setData;
  // A herdr that is missing or too old: the banner says what to do about it.
  const problem = herdrProblem(data?.herdr);
  const { project } = useProject();
  // Which agent CLIs tasks may use: none means no task can start, and the
  // board says so before the brief box does.
  const agentsApi = useApi((signal) => getAgents(signal), []);
  const agents = agentsApi.data?.agents;
  const { state: pauseState } = usePause();
  const pausedBy = pauseHolding(pauseState, project?.id);

  const [resolved, setResolved] = useState<Record<string, string>>({});
  const [pending, setPending] = useState<Record<string, "answer" | "done">>({});
  const pendingRef = useRef(pending);
  pendingRef.current = pending;

  const settle = useCallback(
    (taskId: string) =>
      setPending((current) => {
        const next = { ...current };
        delete next[taskId];
        return next;
      }),
    [],
  );

  const answer = useCallback(
    async (run: DashboardRun, choice: DialogChoice) => {
      const dialog = run.dialog;
      if (pendingRef.current[run.task_id] || !dialog) return;
      setPending((current) => ({ ...current, [run.task_id]: "answer" }));
      try {
        const updated = await answerTask(run.task_id, dialogAnswer(dialog, choice));
        // A follow-up question keeps the card; only a closed dialog hides it
        // until the run reports new activity.
        if (updated.status !== "needs_input") {
          setResolved((current) => ({ ...current, [run.task_id]: run.last_activity_at }));
        }
        toast.success(
          t("dashboard.toast.answered", { title: run.title, choice: describeChoice(dialog, choice) }),
        );
      } catch (error) {
        toast.error(
          errorCode(error) === "dialog_changed"
            ? t("dashboard.toast.dialogChanged", { title: run.title })
            : errorMessage(error),
        );
      } finally {
        settle(run.task_id);
        refresh();
      }
    },
    [refresh, settle],
  );

  const markDone = useCallback(
    async (run: DashboardRun) => {
      if (pendingRef.current[run.task_id]) return;
      setPending((current) => ({ ...current, [run.task_id]: "done" }));
      try {
        await markTaskDone(run.task_id);
        setResolved((current) => ({ ...current, [run.task_id]: run.last_activity_at }));
        toast.success(t("dashboard.toast.markedDone", { title: run.title }));
        refresh();
      } catch (error) {
        toast.error(errorMessage(error));
      } finally {
        settle(run.task_id);
      }
    },
    [refresh, settle],
  );

  const move = (delta: 1 | -1) => {
    const links = Array.from(document.querySelectorAll<HTMLAnchorElement>("[data-dashboard-nav]"));
    if (!links.length) return;
    const current = links.findIndex((link) => link === document.activeElement);
    const next =
      current < 0
        ? delta > 0
          ? 0
          : links.length - 1
        : Math.min(links.length - 1, Math.max(0, current + delta));
    links[next].focus();
    links[next].scrollIntoView({ block: "nearest" });
  };

  // Reorder: swap the queued task with its neighbour inside its priority
  // band and send the visible queue's new order. Admission is band first, so
  // a move across bands is refused here with the reason instead of a no-op.
  const [reordering, setReordering] = useState(false);
  const queueRef = useRef<TaskSummary[]>(data?.queued ?? []);
  queueRef.current = data?.queued ?? [];
  const operatesRef = useRef(operates);
  operatesRef.current = operates;
  const reorderingRef = useRef(reordering);
  reorderingRef.current = reordering;

  const focusQueued = (taskId: string) =>
    requestAnimationFrame(() =>
      document
        .querySelector<HTMLElement>(`[data-queue-id="${CSS.escape(taskId)}"]`)
        ?.focus({ preventScroll: false }),
    );
  const moveQueued = useCallback(
    async (taskId: string, delta: 1 | -1) => {
      const queue = queueRef.current;
      const index = queue.findIndex((task) => task.id === taskId);
      const target = index + delta;
      if (!operatesRef.current || reorderingRef.current || index < 0 || target < 0 || target >= queue.length) return;
      if (queueBand(queue[index]) !== queueBand(queue[target])) {
        toast.info(
          t("dashboard.toast.queueBand", {
            band: queueBandLabel(queue[target]),
            direction: delta < 0 ? "ahead" : "behind",
          }),
        );
        return;
      }
      const next = [...queue];
      [next[index], next[target]] = [next[target], next[index]];
      setData((current) =>
        current
          ? {
              ...current,
              queued: next.map((task, slot) => ({
                ...task,
                queue_position: queue[slot].queue_position,
              })),
            }
          : current,
      );
      focusQueued(taskId);
      setReordering(true);
      try {
        await reorderQueue(next.map((task) => task.id));
      } catch (error) {
        toast.error(errorMessage(error));
      } finally {
        setReordering(false);
        refresh();
        focusQueued(taskId);
      }
    },
    [refresh, setData],
  );
  const handleMarkDone = useCallback((run: DashboardRun) => void markDone(run), [markDone]);
  const handleMoveQueued = useCallback(
    (taskId: string, delta: 1 | -1) => void moveQueued(taskId, delta),
    [moveQueued],
  );
  const moveFocusedQueued = (delta: 1 | -1) => {
    const row = document.activeElement?.closest<HTMLElement>("[data-queue-id]");
    if (row?.dataset.queueId) void moveQueued(row.dataset.queueId, delta);
  };

  useKeyboard([
    { keys: "j", handler: (event) => (event.shiftKey ? moveFocusedQueued(1) : move(1)) },
    { keys: "k", handler: (event) => (event.shiftKey ? moveFocusedQueued(-1) : move(-1)) },
  ]);

  const counts = data?.counts;
  const calls = useMemo(() => {
    const visibleNeeds = (data?.needs_input ?? []).filter(
      (run) => resolved[run.task_id] !== run.last_activity_at,
    );
    // Blocked agents first: a held agent burns its slot until someone answers.
    return [
      // A command waits for these, for seconds.
      ...visibleNeeds.filter((run) => run.pending_sandbox_questions),
      ...visibleNeeds.filter((run) => isHeld(run) && !run.pending_sandbox_questions),
      ...visibleNeeds.filter((run) => !isHeld(run)),
    ];
  }, [data?.needs_input, resolved]);
  // The counts, not the visible cards, so the headline, the section count and
  // the rail's attention badge always agree.
  const held = heldTasks(data);
  const toReview = counts?.review ?? 0;
  const waiting = held + toReview;
  const bakeOffs = bakeOffsOn ? (data?.bake_offs ?? []) : [];
  const running = (counts?.running ?? 0) + (counts?.starting ?? 0);
  // A waiting task waits on the subtasks it delegated, or on background work
  // its agent left running; one with both counts as waiting on subtasks.
  const subtaskWaits = (data?.active ?? []).filter(
    (run) => run.status === "waiting" && openSubtaskCount(run.subtasks) > 0,
  ).length;
  const backgroundWaits = Math.max(0, (counts?.waiting ?? 0) - subtaskWaits);
  const activeRows = useMemo(
    () =>
      treeRows(
        data?.active ?? [],
        (run) => run.task_id,
        (run) => run.parent_id,
      ),
    [data?.active],
  );
  const titles = useMemo(() => {
    const allRuns = [
      ...(data?.needs_input ?? []),
      ...(data?.active ?? []),
      ...(data?.recently_done ?? []),
    ];
    return new Map<string, string>([
      ...(data?.queued ?? []).map((task): [string, string] => [task.id, task.title]),
      ...allRuns.map((run): [string, string] => [run.task_id, run.title]),
    ]);
  }, [data?.queued, data?.needs_input, data?.active, data?.recently_done]);
  const head = data
    ? headline(held, toReview, running, subtaskWaits, backgroundWaits, pausedBy !== null)
    : { title: t("nav.dashboard") };

  const subtitlePrefix = data
    ? [head.detail, t("dashboard.subtitle.total", { count: counts?.total ?? 0 })]
        .filter(Boolean)
        .join(" · ")
    : "";

  return (
    <section className="page page--dashboard">
      <header className="board-head">
        {data ? (
          <span
            className="lamp board-head__lamp"
            data-status={held || pausedBy ? "needs_input" : toReview ? "review" : "running"}
            data-lit="true"
            aria-hidden="true"
          />
        ) : null}
        <div className="board-head__text">
          <PageTitle topic="dashboard" className="page__title--display">{head.title}</PageTitle>
          <p className="page__subtitle">
            {data ? (
              <>
                {subtitlePrefix ? `${subtitlePrefix} · ` : null}
                <ClockText
                  text={(now) =>
                    t("dashboard.subtitle.updated", { when: formatRelative(data.generated_at, now) })
                  }
                />
              </>
            ) : (
              t("dashboard.subtitle.connecting")
            )}
          </p>
        </div>
      </header>

      {api.error && data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("dashboard.error.refresh", { error: <ErrorText error={api.error} /> })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {!data && api.loading ? (
        <>
          <div className="line line--loading" aria-hidden="true">
            {Array.from({ length: 8 }, (_, index) => (
              <div className="line__section" key={index}>
                <span className="line__link">
                  <Skeleton width="70%" height={12} />
                  <span className="line__rail">
                    <span className="line__track" />
                  </span>
                </span>
              </div>
            ))}
          </div>
          <div className="board">
            <div className="board__main">
              <div className="panel">
                <SkeletonRows rows={4} height={58} />
              </div>
            </div>
            <div className="board__side">
              <div className="panel">
                <SkeletonRows rows={3} height={44} />
              </div>
            </div>
          </div>
        </>
      ) : null}

      {!data && api.error ? (
        <EmptyState
          title={t("dashboard.error.title")}
          body={errorMessage(api.error)}
          action={
            <span className="empty-state__actions">
              <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
              <ErrorDetails detail={errorDetailFor(errorMessage(api.error))} />
            </span>
          }
        />
      ) : null}

      {!data && !api.loading && !api.error ? (
        <EmptyState
          title={t("dashboard.empty.title")}
          body={t("dashboard.empty.body")}
          action={
            (operates ? <Button label={t("dashboard.empty.newTask")} size="sm" onClick={() => onNewTask()} /> : null)
          }
        />
      ) : null}

      {data ? (
        <>
          {!data.herdr.ok ? (
            <div className="banner banner--danger" role="alert">
              <Icon name="warning" size={16} />
              <div className="banner__body">
                <p className="banner__title">
                  {problem
                    ? herdrProblemTitle(problem)
                    : t("dashboard.runtime.unavailable", { runtime: runtimeName(data.herdr.backend) })}
                </p>
                <p className="banner__text">
                  {(data.herdr.hint ? serverText(data.herdr.hint_msg, data.herdr.hint) : null) ??
                    (data.herdr.error
                      ? t("dashboard.runtime.unreachable")
                      : t("dashboard.runtime.degraded"))}{" "}
                  <Link to="/settings#health">{t("dashboard.runtime.openHealth")}</Link>
                </p>
                {problem ? (
                  <div className="herdr-problem__actions">
                    {admin && problem.switch_to === "direct" ? (
                      <UseHostButton onSwitched={() => api.refresh()} />
                    ) : null}
                    <Button label={t("common.retry")} variant="ghost" size="sm" onClick={api.refresh} />
                    {problem.install_url ? (
                      <HerdrInstallLink url={problem.install_url} update={problem.problem === "protocol"} />
                    ) : null}
                  </div>
                ) : null}
                <ErrorDetails detail={data.herdr.error} />
              </div>
              {problem ? null : (
                <>
                  <Button label={t("common.retry")} variant="ghost" size="sm" onClick={api.refresh} />
                  {admin ? (
                    <Button
                      label={t("dashboard.runtime.fix")}
                      variant="ghost"
                      size="sm"
                      onClick={() => openSetup("runtime")}
                    />
                  ) : null}
                </>
              )}
            </div>
          ) : null}

          {agents && !agents.some((agent) => agent.installed) ? (
            <div className="callout callout--warning dashboard-setup-note" role="note">
              <Icon name="warning" size={16} />
              <div className="callout__body">
                <p className="callout__title">
                  {agents.length
                    ? t("dashboard.setup.noneInstalled.title")
                    : t("dashboard.setup.noneEnabled.title")}
                </p>
                <p className="callout__text">
                  {agents.length
                    ? t("dashboard.setup.noneInstalled.body")
                    : t("dashboard.setup.noneEnabled.body")}
                </p>
              </div>
              {admin ? (
                <Button
                  label={t("dashboard.setup.action")}
                  size="sm"
                  onClick={() => openSetup("agents")}
                />
              ) : null}
            </div>
          ) : null}

          {data.external_db_writes ? (
            <ExternalDbWritesBanner
              count={data.external_db_writes.count}
              last={data.external_db_writes.last}
            />
          ) : null}

          <LineDiagram data={data} />

          {data.repo_warnings.length ? (
            <CheckoutWarnings warnings={data.repo_warnings} titles={titles} />
          ) : null}

          <div className="board">
            <div className="board__main">
              <section className="section board__section" aria-labelledby="needs-title" data-tour="needs-you">
                <div className="section__head">
                  <h2 className="section__title" id="needs-title">
                    <span
                      className="lamp section__lamp"
                      data-status={held ? "needs_input" : toReview ? "review" : "stopped"}
                      data-lit={waiting > 0}
                      aria-hidden="true"
                    />
                    {t("dashboard.waitingOnYou.title")}
                    <span
                      className="section__count"
                      data-tone={waiting ? "attention" : undefined}
                    >
                      {waiting}
                    </span>
                  </h2>
                  <span className="section__meta">
                    {waiting ? waitingBreakdown(held, toReview) : null}
                  </span>
                </div>
                {calls.length ? (
                  <div className="calls">
                    {calls.map((run) => (
                      <CallCard
                        key={run.task_id}
                        run={run}
                        busy={pending[run.task_id] ?? null}
                        onAnswer={answer}
                        onDone={handleMarkDone}
                        onChanged={refresh}
                      />
                    ))}
                  </div>
                ) : (
                  <p className="section__empty">{t("dashboard.waitingOnYou.empty")}</p>
                )}
              </section>

              {bakeOffs.length ? (
                <section className="section board__section" aria-labelledby="bake-offs-title">
                  <div className="section__head">
                    <h2 className="section__title" id="bake-offs-title">
                      <span
                        className="lamp section__lamp"
                        data-status={bakeOffs[0].state === "ready" ? "review" : "running"}
                        data-lit="true"
                        aria-hidden="true"
                      />
                      {t("nav.bakeOffs")}
                      <span className="section__count">{bakeOffs.length}</span>
                    </h2>
                    <span className="section__meta">
                      <Link to={BAKE_OFFS_HREF} className="section__link">
                        {t("dashboard.bakeOffs.all")} <Icon name="chevron-right" size={12} />
                      </Link>
                    </span>
                  </div>
                  <div className="runs panel">
                    {bakeOffs.map((bakeOff) => (
                      <BakeOffRow key={bakeOff.id} bakeOff={bakeOff} dashboardNav />
                    ))}
                  </div>
                </section>
              ) : null}

              <section className="section board__section" aria-labelledby="active-title">
                <div className="section__head">
                  <h2 className="section__title" id="active-title">
                    <span
                      className="lamp section__lamp"
                      data-status="running"
                      data-lit={data.active.length > 0}
                      aria-hidden="true"
                    />
                    {t("dashboard.running.title")}
                    <span className="section__count">{data.active.length}</span>
                  </h2>
                  <span className="section__meta">
                    {waitsPhrase(subtaskWaits, backgroundWaits).join(" · ") || null}
                    <Link to="/tasks" className="section__link">
                      {t("dashboard.running.all")} <Icon name="chevron-right" size={12} />
                    </Link>
                  </span>
                </div>
                {data.active.length ? (
                  <div className="runs panel">
                    {activeRows.map((row) => (
                      <RunRow key={row.item.task_id} run={row.item} tree={row} />
                    ))}
                  </div>
                ) : (
                  <p className="section__empty">{t("dashboard.running.empty")}</p>
                )}
              </section>

              {(data.queued ?? []).length ? (
                <section className="section board__section" aria-labelledby="queued-title">
                  <div className="section__head">
                    <h2 className="section__title" id="queued-title">
                      <span
                        className="lamp section__lamp"
                        data-status="queued"
                        data-hollow={(data.queued ?? []).length > 0}
                        aria-hidden="true"
                      />
                      {t("dashboard.queue.title")}
                      <span className="section__count">{(data.queued ?? []).length}</span>
                    </h2>
                    <span className="section__meta">
                      {pausedBy ? (
                        <span className="queue-paused">
                          <Icon name="pause" size={12} />
                          {t("dashboard.queue.held")}
                        </span>
                      ) : (
                        t("dashboard.queue.meta")
                      )}
                      <Link to="/tasks?status=queued" className="section__link">
                        {t("dashboard.queue.only")} <Icon name="chevron-right" size={12} />
                      </Link>
                    </span>
                  </div>
                  <ol className="queue panel" aria-describedby={operates ? "queue-order-hint" : undefined}>
                    {(data.queued ?? []).map((task, index, queue) => (
                      <QueueRow
                        key={task.id}
                        task={task}
                        parentTitle={task.parent_id ? (task.parent_title || titles.get(task.parent_id)) : undefined}
                        dependsOnTitle={task.depends_on ? titles.get(task.depends_on) : undefined}
                        operates={operates}
                        showMove={queue.length > 1}
                        isFirst={index === 0}
                        isLast={index === queue.length - 1}
                        reordering={reordering}
                        prevBandDiffers={index > 0 && queueBand(queue[index - 1]) !== queueBand(task)}
                        nextBandDiffers={index < queue.length - 1 && queueBand(queue[index + 1]) !== queueBand(task)}
                        onMove={handleMoveQueued}
                      />
                    ))}
                  </ol>
                  {operates ? (
                    <p className="queue__hint" id="queue-order-hint">
                      {t("dashboard.queue.hint")}
                      <span className="queue__hint-keys">
                        {" "}
                        {tRich("dashboard.queue.keys", {
                          shift: <KeyHint>Shift</KeyHint>,
                          j: <KeyHint>J</KeyHint>,
                          k: <KeyHint>K</KeyHint>,
                        })}
                      </span>
                    </p>
                  ) : null}
                </section>
              ) : null}
            </div>

            <aside className="board__side" aria-label={t("dashboard.aside.aria")}>
              {operates ? <BriefBox onOpenForm={onNewTask} /> : null}
              {operates && isSampleProject(project) ? <SampleBriefs onNewTask={onNewTask} /> : null}

              <section className="section board__section" aria-labelledby="done-title">
                <div className="section__head">
                  <h2 className="section__title" id="done-title">
                    <span
                      className="lamp section__lamp"
                      data-status="done"
                      data-hollow={data.recently_done.length > 0}
                      aria-hidden="true"
                    />
                    {t("dashboard.finished.title")}
                  </h2>
                  <span className="section__meta">
                    <Link to="/tasks?status=done" className="section__link">
                      {t("dashboard.finished.all")} <Icon name="chevron-right" size={12} />
                    </Link>
                  </span>
                </div>
                {data.recently_done.length ? (
                  <ul className="finished">
                    {data.recently_done.slice(0, 6).map((run) => (
                      <FinishedRow key={run.task_id} run={run} />
                    ))}
                  </ul>
                ) : (
                  <p className="section__empty">{t("dashboard.finished.empty")}</p>
                )}
              </section>
            </aside>
          </div>
        </>
      ) : null}
    </section>
  );
}

/** Admission band of a queued task, as store.queueOrder: urgent, high, normal, low. */
function queueBand(task: TaskSummary): number {
  switch (task.issue?.priority) {
    case 1:
      return 0;
    case 2:
      return 1;
    case 4:
      return 3;
    default:
      return 2;
  }
}

function queueBandLabel(task: TaskSummary): "urgent" | "high" | "normal" | "low" {
  return (["urgent", "high", "normal", "low"] as const)[queueBand(task)];
}
