import { useState, type ReactNode } from "react";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import {
  getWaiting,
  type NotifyTasks,
  type WaitingIssue,
  type WaitingOnMe as WaitingData,
  type WaitingTask,
  type WaitingWhy,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { useNow } from "../hooks/useNow";
import { isWaitingEvent } from "../lib/eventRouting";
import { t, type MessageKey } from "../i18n";
import { formatDateTime, formatNumber, formatRelative, shortPath, truncate } from "../lib/format";
import { issueHref, priorityLabel } from "../lib/issues";
import { askedHost } from "../lib/sandboxAsk";
import { useProject } from "../lib/project";
import { Link } from "../lib/router";
import { AgentBadge } from "../components/AgentBadge";
import { BakeOffRow } from "../components/BakeOffRow";
import { EmptyState } from "../components/EmptyState";
import { ErrorText } from "../components/ErrorText";
import { Icon } from "../components/Icon";
import { IssueLamp, PriorityMark } from "../components/IssueMarks";
import { PageTitle } from "../components/PageHelp";
import { SkeletonRows } from "../components/Skeleton";

/*
 * Waiting on me: what needs the person signed in, in one list.
 * Questions on their tasks, their turns to review, the bake-offs they can
 * compare and the open issues assigned to them. "Their tasks" are the ones they briefed or watch, plus
 * what their Settings › Notifications "tasks" choice adds; the server
 * decides (GET /api/waiting), so the page only draws it. Without an account
 * everyone is the operator and the lists hold everything.
 */

type Scope = "project" | "all";

const WHY_LABEL: Record<WaitingWhy, MessageKey | null> = {
  briefed: "waitingOnMe.why.briefed",
  watching: "waitingOnMe.why.watching",
  unowned: "waitingOnMe.why.unowned",
  all: "waitingOnMe.why.all",
  operator: null,
};

const FOLLOWING: Record<NotifyTasks, MessageKey> = {
  mine: "waitingOnMe.following.mine",
  unowned: "waitingOnMe.following.unowned",
  all: "waitingOnMe.following.all",
};

const taskHref = (id: string) => `/tasks/${encodeURIComponent(id)}`;

/** What a held task asks, or what a settled turn said last, on one line. */
function taskLine(task: WaitingTask): string {
  const question = task.sandbox_questions?.[0];
  if (question) {
    return question.kind === "push"
      ? t("waitingOnMe.sandbox.push", { branch: question.branch ?? "" })
      : t("waitingOnMe.sandbox.host", { host: askedHost(question) });
  }
  const raw =
    task.status === "needs_input"
      ? (task.dialog?.question ?? task.dialog?.title ?? task.pending_prompt ?? task.last_message)
      : task.last_message;
  return truncate((raw ?? "").replace(/\s+/g, " ").trim(), 180);
}

function WhyChip({
  why,
  briefed = "waitingOnMe.why.briefed",
}: {
  why: WaitingWhy;
  /** How to say the person set it going. */
  briefed?: MessageKey;
}): ReactNode {
  const key = why === "briefed" ? briefed : WHY_LABEL[why];
  if (!key) return null;
  return (
    <span className={why === "briefed" ? "tag-chip tag-chip--accent waiting__why" : "tag-chip waiting__why"} data-why={why}>
      {t(key)}
    </span>
  );
}

function TaskRow({
  task,
  now,
  projectName,
}: {
  task: WaitingTask;
  now: number;
  projectName?: string;
}): ReactNode {
  const line = taskLine(task);
  const asks = Boolean(task.pending_sandbox_questions);
  const status = asks ? "needs_input" : task.status;
  return (
    <Link to={`${taskHref(task.task_id)}${asks ? "#approval" : ""}`} className="run" data-status={status}>
      <span className="lamp run__lamp" data-status={status} data-lit="true" aria-hidden="true" />
      <span className="run__body">
        <span className="run__title">{task.title}</span>
        <span className="run__latest">
          <AgentBadge kind={task.agent_kind} />
          <WhyChip why={task.why} />
          {line ? <span className="run__snippet">{line}</span> : null}
        </span>
      </span>
      <span className="run__time">
        <span className="run__when" title={formatDateTime(task.last_activity_at)}>
          {t("dashboard.run.active", { when: formatRelative(task.last_activity_at, now) })}
        </span>
        <span className="run__repo mono" title={task.repo_path}>
          {projectName ?? shortPath(task.repo_path)}
        </span>
      </span>
    </Link>
  );
}

function IssueRow({
  issue,
  now,
  projectName,
}: {
  issue: WaitingIssue;
  now: number;
  projectName?: string;
}): ReactNode {
  return (
    <Link to={issueHref(issue)} className="run" data-status={issue.status}>
      <IssueLamp status={issue.status} className="run__lamp" />
      <span className="run__body">
        <span className="run__title">{issue.title}</span>
        <span className="run__latest">
          <span className="issue-id mono">{issue.identifier}</span>
          <PriorityMark priority={issue.priority} />
          <span className="run__snippet">{priorityLabel(issue.priority)}</span>
        </span>
      </span>
      <span className="run__time">
        <span className="run__when" title={formatDateTime(issue.updated_at)}>
          {t("waitingOnMe.issue.updated", { when: formatRelative(issue.updated_at, now) })}
        </span>
        {projectName ? <span className="run__repo">{projectName}</span> : null}
      </span>
    </Link>
  );
}

function Section({
  id,
  title,
  status,
  count,
  empty,
  children,
}: {
  id: string;
  title: string;
  status: "needs_input" | "review" | "in_progress";
  count: number;
  empty: string;
  children: ReactNode;
}): ReactNode {
  return (
    <section className="section board__section" aria-labelledby={id}>
      <div className="section__head">
        <h2 className="section__title" id={id}>
          <span className="lamp section__lamp" data-status={status} data-lit={count > 0} aria-hidden="true" />
          {title}
          <span className="section__count">{formatNumber(count)}</span>
        </h2>
      </div>
      {count ? <div className="runs panel">{children}</div> : <p className="section__empty">{empty}</p>}
    </section>
  );
}

function Lists({ data, scope }: { data: WaitingData; scope: Scope }): ReactNode {
  const now = useNow(30_000);
  const { projects } = useProject();
  const nameOf = (id: string | undefined) =>
    scope === "all" && id ? (projects.find((project) => project.id === id)?.name ?? undefined) : undefined;
  const bakeOffs = data.bake_offs ?? [];
  if (data.counts.total === 0) {
    return (
      <EmptyState
        title={t("waitingOnMe.clear.title")}
        body={data.personal ? t("waitingOnMe.clear.body") : t("waitingOnMe.clear.bodyOperator")}
      />
    );
  }
  return (
    <>
      <Section
        id="waiting-questions"
        title={t("waitingOnMe.questions.title")}
        status="needs_input"
        count={data.questions.length}
        empty={t("waitingOnMe.questions.empty")}
      >
        {data.questions.map((task) => (
          <TaskRow key={task.task_id} task={task} now={now} projectName={nameOf(task.project_id)} />
        ))}
      </Section>
      <Section
        id="waiting-review"
        title={t("waitingOnMe.review.title")}
        status="review"
        count={data.review.length}
        empty={t("waitingOnMe.review.empty")}
      >
        {data.review.map((task) => (
          <TaskRow key={task.task_id} task={task} now={now} projectName={nameOf(task.project_id)} />
        ))}
      </Section>
      {bakeOffs.length ? (
        <Section
          id="waiting-bake-offs"
          title={t("waitingOnMe.bakeOffs.title")}
          status="review"
          count={bakeOffs.length}
          empty=""
        >
          {bakeOffs.map((bakeOff) => (
            <BakeOffRow
              key={bakeOff.id}
              bakeOff={bakeOff}
              chip={<WhyChip why={bakeOff.why} briefed="waitingOnMe.why.started" />}
              projectName={nameOf(bakeOff.project_id)}
            />
          ))}
        </Section>
      ) : null}
      <Section
        id="waiting-issues"
        title={data.personal ? t("waitingOnMe.issues.title") : t("waitingOnMe.issues.titleOperator")}
        status="in_progress"
        count={data.issues.length}
        empty={t("waitingOnMe.issues.empty")}
      >
        {data.issues.map((issue) => (
          <IssueRow key={issue.id} issue={issue} now={now} projectName={nameOf(issue.project_id)} />
        ))}
      </Section>
    </>
  );
}

export function WaitingOnMe({ pollMs }: { pollMs: number }): ReactNode {
  const { project } = useProject();
  const [scope, setScope] = useState<Scope>("project");
  const projectId = scope === "project" ? (project?.id ?? null) : null;
  const refresh = useEventRefresh(isWaitingEvent);
  const waiting = useApi((signal) => getWaiting(projectId, signal), [refresh, projectId], {
    pollMs,
    scope: projectId ?? "all",
  });
  const data = waiting.data;

  return (
    <section className="page page--waiting">
      <header className="page__header">
        <div>
          <PageTitle topic="waiting-on-me">{t("nav.waitingOnMe")}</PageTitle>
          <p className="page__subtitle">
            {data && !data.personal ? t("waitingOnMe.subtitle.operator") : t("waitingOnMe.subtitle.personal")}
          </p>
          {data?.personal && data.tasks ? (
            <p className="page__subtitle waiting__following">
              {t(FOLLOWING[data.tasks])}{" "}
              <Link to="/settings#notifications" className="section__link">
                {t("waitingOnMe.following.change")} <Icon name="chevron-right" size={12} />
              </Link>
            </p>
          ) : null}
        </div>
        <div className="page__actions">
          <SegmentedControl
            label={t("waitingOnMe.scope.label")}
            size="sm"
            value={scope}
            onChange={(value) => setScope(value === "all" ? "all" : "project")}
          >
            <SegmentedControlItem value="project" label={t("waitingOnMe.scope.project")} />
            <SegmentedControlItem value="all" label={t("waitingOnMe.scope.all")} />
          </SegmentedControl>
        </div>
      </header>
      {waiting.error && !data ? <ErrorText error={waiting.error} /> : null}
      {!data && waiting.loading ? <SkeletonRows /> : null}
      {data ? <Lists data={data} scope={scope} /> : null}
    </section>
  );
}
