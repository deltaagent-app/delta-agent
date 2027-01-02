import type { ReactNode, RefObject } from "react";
import { warningText, type Message, type Task } from "../../lib/api";
import { bakeOffHref } from "../../lib/bakeOffs";
import { formatCost, formatNumber, queueHoldDetail, shortPath } from "../../lib/format";
import { t, tRich } from "../../i18n";
import { issueHref } from "../../lib/issues";
import { Link } from "../../lib/router";
import { AgentBadge } from "../../components/AgentBadge";
import { PoolChip, RunnerChip, runnerLabel, useRunners } from "../../components/RunnerField";
import { CodeQuestionMark, CodeQuestionNotice } from "../../components/CodeQuestion";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { IssueLamp } from "../../components/IssueMarks";
import { PageHelp } from "../../components/PageHelp";
import { PanelTabs, Tab } from "../../components/PanelTabs";
import { OutsideSandboxChip, PermissionModeChip } from "../../components/PermissionModeField";
import { ProfileChip } from "../../components/ProfileChip";
import { QueueHoldChip } from "../../components/QueueHoldChip";
import { SaveAsMenu, type MenuAction } from "../../components/SaveAsMenu";
import { StatusPill } from "../../components/StatusPill";
import { TaskWatch } from "../../components/TaskWatch";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton } from "../../lib/astryx";
import { actionCopy, type DetailTab, type HeaderActionKey } from "./actions";

/** Status, queue and spend notes, agent, issue, who started it, bake-off and where it runs. */
export function TaskMetaLine({ task }: { task: Task }): ReactNode {
  return (
    <div className="detail-meta">
      <span className="detail-meta__group">
        <StatusPill status={task.status} />
        <PageHelp topic="task-page" className="page-help--meta" />
        {task.status === "queued" && task.queue_position ? (
          <span className="detail-meta__note" title={t("taskDetail.meta.queuePositionTitle")}>
            {t("taskDetail.queue.position", { position: formatNumber(task.queue_position) })}
          </span>
        ) : null}
        {task.status === "queued" && task.queue_hold ? (
          <QueueHoldChip hold={task.queue_hold} />
        ) : null}
        {task.spend && task.spend.limit_usd !== null && task.spend.subscription ? (
          <span
            className="detail-meta__note"
            title={t("taskDetail.meta.subscriptionTitle")}
          >
            {t("taskDetail.meta.subscription")}
          </span>
        ) : task.spend && task.spend.limit_usd !== null ? (
          <span
            className="detail-meta__note"
            title={t("taskDetail.meta.spendTitle")}
          >
            {tRich("taskDetail.meta.spend", {
              spent: <span className="mono">{formatCost(task.spend.since_reply_usd)}</span>,
              limit: <span className="mono">{formatCost(task.spend.limit_usd)}</span>,
            })}
          </span>
        ) : null}
        {task.warning ? (
          <span
            className="warning-badge"
            title={warningText(task)}
            aria-label={t("taskDetail.meta.warningLabel", { warning: warningText(task) })}
            tabIndex={0}
          >
            <Icon name="warning" size={12} />
            {t("taskDetail.meta.warning")}
          </span>
        ) : null}
      </span>
      <span className="detail-meta__group">
        <AgentBadge kind={task.agent_kind} />
        <PermissionModeChip mode={task.permission_mode} sandboxed={task.sandbox_state === "sandbox"} />
        <OutsideSandboxChip state={task.sandbox_state} />
        {task.profile ? <ProfileChip profile={task.profile} compact /> : null}
        {task.question ? <CodeQuestionMark /> : null}
      </span>
      {task.issue ? (
        <span className="detail-meta__group">
          <Link
            to={issueHref(task.issue)}
            className="issue-chip"
            title={t("taskDetail.meta.issueTitle", {
              identifier: task.issue.identifier,
              title: task.issue.title,
            })}
          >
            <IssueLamp status={task.issue.status} />
            <span className="issue-chip__id mono">{task.issue.identifier}</span>
            <span className="issue-chip__title">{task.issue.title}</span>
          </Link>
        </span>
      ) : null}
      {task.started_by ? (
        <span className="detail-meta__group">
          <Link
            to={`/agent/${encodeURIComponent(task.started_by.thread_id)}`}
            className="issue-chip"
            title={t("taskDetail.meta.startedByTitle")}
          >
            <Icon name="agents" size={12} />
            <span className="issue-chip__title">
              {t("taskDetail.meta.startedBy", { agent: task.started_by.agent || t("threadAgents.general") })}
            </span>
          </Link>
        </span>
      ) : null}
      {task.bake_off_id ? (
        <span className="detail-meta__group">
          <Link
            to={bakeOffHref(task.bake_off_id)}
            className="issue-chip bake-off-chip"
            title={t("taskDetail.meta.bakeOffTitle")}
          >
            <Icon name="board" size={12} />
            <span className="issue-chip__title">{t("taskDetail.meta.bakeOff")}</span>
          </Link>
        </span>
      ) : null}
      <span className="detail-meta__group detail-meta__group--where">
        {task.runner_id ? (
          <RunnerChip runnerId={task.runner_id} />
        ) : task.runner_pool ? (
          <PoolChip labels={task.runner_labels ?? []} />
        ) : null}
        <span className="meta-repo" title={task.repo_path}>
          {shortPath(task.repo_path)}
        </span>
        {task.run?.branch || task.run?.checkout_branch ? (
          <span
            className="detail-meta__branch"
            title={
              task.run.branch
                ? (task.run.worktree_path ?? task.run.branch)
                : t("taskDetail.meta.sharedCheckout", { branch: task.run.checkout_branch })
            }
          >
            <Icon name="branch" size={12} />
            {task.run.branch || task.run.checkout_branch}
          </span>
        ) : null}
      </span>
    </div>
  );
}

/**
 * The pinned action bar above the scroller: back, terminal, stop, watch, more
 * and the primary action stay in view while scrolling. Once the header scrolls
 * away it also carries the task title and status. A phone has PhoneBar.tsx.
 */
export function TaskActionBar({
  task,
  messages,
  collapsed,
  onTitleClick,
  terminalOpen,
  onToggleTerminal,
  terminalButtonRef,
  stopVisible,
  stopBusy,
  actionsDisabled,
  onStop,
  menuActions,
  primary,
}: {
  task: Task;
  messages: Message[];
  collapsed: boolean;
  onTitleClick: () => void;
  terminalOpen: boolean;
  onToggleTerminal: () => void;
  terminalButtonRef: RefObject<HTMLButtonElement | null>;
  stopVisible: boolean;
  stopBusy: boolean;
  actionsDisabled: boolean;
  onStop: () => void;
  menuActions: MenuAction[];
  primary: ReactNode;
}): ReactNode {
  const stop = actionCopy("stop");
  return (
    <div className="task-action-bar">
      <div className="task-action-bar__inner">
        <div className="task-bar__lead">
          <Link
            to="/tasks"
            className="detail-back"
            aria-label={t("taskDetail.backToTasks")}
            title={t("taskDetail.backToTasks")}
          >
            <Icon name="arrow-left" size={15} />
          </Link>
          {collapsed ? (
            <div className="task-bar__context">
              <PlainButton
                className="task-bar__title"
                onClick={onTitleClick}
                tooltip={t("taskDetail.bar.titleTooltip", { title: task.title })}
              >
                {task.title}
              </PlainButton>
              <StatusPill status={task.status} className="task-bar__status" />
            </div>
          ) : null}
        </div>
        <div className="task-header__actions">
          <Button
            ref={terminalButtonRef}
            label={t("taskDetail.terminal.label")}
            variant="ghost"
            size="sm"
            className="detail-action"
            icon={<Icon name="terminal" size={14} />}
            onClick={onToggleTerminal}
            isDisabled={!task.run && !terminalOpen}
            aria-pressed={terminalOpen}
            aria-controls={terminalOpen ? "terminal-drawer" : undefined}
            tooltip={
              !task.run
                ? t("taskDetail.terminal.noPane")
                : terminalOpen
                  ? t("taskDetail.terminal.hide")
                  : t("taskDetail.terminal.show")
            }
          >
            <span className="detail-action__label">{t("taskDetail.terminal.label")}</span>
          </Button>
          {stopVisible ? (
            <Button
              label={stopBusy ? stop.busy : stop.label}
              variant="destructive"
              size="sm"
              className="detail-action"
              icon={<Icon name="stop" size={12} />}
              onClick={onStop}
              isDisabled={actionsDisabled}
              tooltip={stop.hint}
            >
              <span className="detail-action__label">
                {stopBusy ? stop.busy : stop.label}
              </span>
            </Button>
          ) : null}
          <TaskWatch taskId={task.id} />
          <SaveAsMenu task={task} messages={messages} actions={menuActions} />
          {primary}
        </div>
      </div>
    </div>
  );
}

/**
 * The header that scrolls away: title, meta and notices. On a phone only the
 * notices: the title stays above the scroller and the meta line is in Details.
 */
export function TaskHeader({
  task,
  error,
  onRetry,
  sentinelRef,
  usageLimited,
  phone,
  onSwitch,
}: {
  task: Task;
  error: unknown;
  onRetry: () => void;
  sentinelRef: RefObject<HTMLDivElement | null>;
  /** The task hit a usage limit and has not finished. */
  usageLimited: boolean;
  phone: boolean;
  /** Open the switch picker; absent for a task that cannot switch yet. */
  onSwitch?: () => void;
}): ReactNode {
  return (
    <header className="task-header">
      <div className="task-header__inner">
        {phone ? null : (
          <>
            <h1 className="task-header__title" tabIndex={-1}>
              {task.title}
            </h1>
            <TaskMetaLine task={task} />
          </>
        )}

        <CodeQuestionNotice task={task} />

        {usageLimited ? (
          <div className="callout callout--warning usage-limited-notice" role="status">
            <Icon name="warning" size={14} />
            <div className="callout__body">
              <p className="callout__title">{t("taskDetail.usageLimited.title")}</p>
              <p className="callout__text">
                {task.status === "starting"
                  ? t("taskDetail.usageLimited.starting")
                  : t("taskDetail.usageLimited.text")}
              </p>
            </div>
            {onSwitch ? (
              <Button
                label={t("taskDetail.usageLimited.switch")}
                variant="secondary"
                size="sm"
                className="usage-limited-notice__action"
                icon={<Icon name="retry" size={13} />}
                onClick={onSwitch}
              />
            ) : null}
          </div>
        ) : null}

        {error && task ? (
          <div className="inline-banner inline-banner--error detail-error" role="status">
            <Icon name="warning" size={14} />
            <span className="error-sentence">{tRich("taskDetail.error.refresh", { error: <ErrorText error={error} /> })}</span>
            <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
          </div>
        ) : null}
      </div>
      <div ref={sentinelRef} className="task-header__sentinel" aria-hidden="true" />
    </header>
  );
}

/** The sticky tab bar under the header. */
export function TaskBar({
  wide,
  tab,
  onTabChange,
  messageCount,
  changesTracked,
}: {
  wide: boolean;
  tab: DetailTab;
  onTabChange: (tab: DetailTab) => void;
  messageCount: number;
  changesTracked: boolean;
}): ReactNode {
  const tabs: { key: DetailTab; label: string }[] = [
    { key: "conversation", label: t("taskDetail.tabs.conversation") },
    { key: "changes", label: t("taskDetail.tabs.changes") },
    ...(wide ? [] : [{ key: "details" as const, label: t("taskDetail.tabs.details") }]),
  ];
  return (
    <div className="task-bar">
      <div className="task-bar__inner">
        <PanelTabs
          label={t("taskDetail.tabs.label")}
          className="detail-tabs"
          data-tour="task-tabs"
          value={tab}
          onChange={(value) => onTabChange(value as DetailTab)}
        >
          {tabs.map((entry) => (
            <Tab
              key={entry.key}
              value={entry.key}
              id={`tab-${entry.key}`}
              panelId={`panel-${entry.key}`}
              label={entry.label}
              endContent={
                entry.key === "conversation" ? (
                  <span className="detail-tab__count">{formatNumber(messageCount)}</span>
                ) : entry.key === "changes" && changesTracked ? (
                  <span
                    className="detail-tab__dot"
                    role="img"
                    aria-label={t("taskDetail.tabs.changesTracked")}
                  />
                ) : undefined
              }
            />
          ))}
        </PanelTabs>
      </div>
    </div>
  );
}

/**
 * The one lit button for the task's state: the action the signaller most
 * likely takes next.
 */
export function PrimaryAction({
  actionKey,
  task,
  busy,
  disabled,
  rubricOpen,
  rubricSigned,
  rubricTotal,
  checksPending,
  bar = false,
  onRun,
}: {
  actionKey: HeaderActionKey;
  task: Task;
  /** This action's request is running. */
  busy: boolean;
  disabled: boolean;
  rubricOpen: number;
  rubricSigned: number;
  rubricTotal: number;
  /** A project check fails or has not finished. */
  checksPending: boolean;
  /** As an item of the phone's bar: the icon over its short name. */
  bar?: boolean;
  onRun: () => void;
}): ReactNode {
  const copy = actionCopy(actionKey);
  // A hold on a remote runner names it in the tooltip.
  const holdRunner = task.queue_hold?.runner;
  const runners = useRunners(Boolean(holdRunner));
  // Mark done with criteria open is a plain plate that says so; it turns into
  // the proceed face once every criterion is signed off.
  const doneWithOpen = actionKey === "done" && rubricOpen > 0;
  // A failing or unfinished check unlights Mark done too; it still asks
  // rather than refuses (checks never gate done on the server).
  const doneWithChecks = actionKey === "done" && !doneWithOpen && checksPending;
  // A held task waits for its account's reset; starting it is the exception,
  // so the button is not lit and asks first.
  const heldStart = actionKey === "start" && Boolean(task.queue_hold);
  const lit = !doneWithOpen && !doneWithChecks && !heldStart;
  const label = busy
    ? copy.busy
    : doneWithOpen
      ? t("taskDetail.action.done.withOpen", { count: rubricOpen })
      : heldStart
        ? t("taskDetail.startAnyway.confirm")
        : copy.label;
  const tooltip = doneWithOpen
    ? t("taskDetail.rubric.signedOff", { signed: rubricSigned, total: rubricTotal })
    : heldStart && task.queue_hold
      ? queueHoldDetail(task.queue_hold, holdRunner ? runnerLabel(runners, holdRunner) : undefined)
      : copy.hint;
  if (bar) {
    return (
      <Button
        label={label}
        variant="ghost"
        className="plain-button tabbar__item task-tabbar__primary"
        data-lit={lit ? "true" : undefined}
        onClick={onRun}
        isDisabled={disabled}
        tooltip={tooltip}
      >
        <span className="tabbar__icon">
          <Icon name={copy.icon} size={20} />
        </span>
        <span className="tabbar__label">{busy ? copy.busy : copy.label}</span>
      </Button>
    );
  }
  return (
    <Button
      label={label}
      variant={lit ? "primary" : "secondary"}
      size="sm"
      className="detail-primary"
      icon={<Icon name={copy.icon} size={13} />}
      onClick={onRun}
      isDisabled={disabled}
      tooltip={tooltip}
    >
      <span className="detail-primary__label">{label}</span>
    </Button>
  );
}
