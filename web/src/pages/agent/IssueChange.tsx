import type { ReactNode } from "react";
import { IssueLamp } from "../../components/IssueMarks";
import { Markdown } from "../../components/Markdown";
import { t, tRich } from "../../i18n";
import type { AgentAction, IssueRef } from "../../lib/api";
import { userName } from "../../lib/api";
import { formatList } from "../../lib/format";
import { issueFieldLabel, issueStatusLabel, parsePriority, priorityLabel } from "../../lib/issues";
import { usePeople, useViewer } from "../../lib/viewer";
import { Judgement } from "./Judgement";
import { WorkIssueLink } from "./ProposalDrafts";

/*
 * The changes an agent makes to issues, in the words of the person who has to
 * accept them. Each input is the server's (thread_issue_actions.go): already
 * normalised, with other issues named by their identifiers.
 */

const text = (value: unknown) => (typeof value === "string" ? value : "");
const texts = (value: unknown) => (Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : []);
const subIssues = (action: AgentAction) =>
  (Array.isArray(action.input.sub_issues) ? action.input.sub_issues : []) as Record<string, unknown>[];

export interface ActionWords {
  /** The card's question. */
  ask: string;
  accept: string;
  running: string;
  failed: string;
  rejected: string;
}

/** What to call an action on issues; null for another kind. */
export function issueChangeWords(action: AgentAction): ActionWords | null {
  const { name, title, input } = action;
  switch (name) {
    case "create_issue": {
      const count = subIssues(action).length;
      return {
        ask: count ? t("agentAction.createIssue.askSubs", { count }) : t("agentAction.createIssue.ask"),
        accept: count ? t("agentAction.createIssue.acceptSubs", { count: count + 1 }) : t("agentAction.createIssue.accept"),
        running: t("agentAction.createIssue.running", { title }),
        failed: t("agentAction.createIssue.failed", { title }),
        rejected: t("agentAction.createIssue.rejected", { title }),
      };
    }
    case "update_issue":
      return {
        ask: t("agentAction.updateIssue.ask"),
        accept: t("agentAction.updateIssue.accept"),
        running: t("agentAction.updateIssue.running", { title }),
        failed: t("agentAction.updateIssue.failed", { title }),
        rejected: t("agentAction.updateIssue.rejected", { title }),
      };
    case "comment_issue":
      return {
        ask: t("agentAction.commentIssue.ask"),
        accept: t("agentAction.commentIssue.accept"),
        running: t("agentAction.commentIssue.running", { title }),
        failed: t("agentAction.commentIssue.failed", { title }),
        rejected: t("agentAction.commentIssue.rejected", { title }),
      };
    case "close_issue":
      return {
        ask: t("agentAction.closeIssue.ask"),
        accept: t("agentAction.closeIssue.accept"),
        running: t("agentAction.closeIssue.running", { title }),
        failed: t("agentAction.closeIssue.failed", { title }),
        rejected: t("agentAction.closeIssue.rejected", { title }),
      };
    case "cancel_issue":
      return {
        ask: t("agentAction.cancelIssue.ask"),
        accept: t("agentAction.cancelIssue.accept"),
        running: t("agentAction.cancelIssue.running", { title }),
        failed: t("agentAction.cancelIssue.failed", { title }),
        rejected: t("agentAction.cancelIssue.rejected", { title }),
      };
    case "reopen_issue":
      return {
        ask: t("agentAction.reopenIssue.ask"),
        accept: t("agentAction.reopenIssue.accept"),
        running: t("agentAction.reopenIssue.running", { title }),
        failed: t("agentAction.reopenIssue.failed", { title }),
        rejected: t("agentAction.reopenIssue.rejected", { title }),
      };
    case "save_view":
      return {
        ask: t("agentAction.saveView.ask"),
        accept: t("agentAction.saveView.accept"),
        running: t("agentAction.saveView.running", { title }),
        failed: t("agentAction.saveView.failed", { title }),
        rejected: t("agentAction.saveView.rejected", { title }),
      };
    case "triage_issue": {
      const decision = text(input.decision);
      return {
        ask: t("agentAction.triageIssue.ask", { decision }),
        accept: t("agentAction.triageIssue.accept", { decision }),
        running: t("agentAction.triageIssue.running", { decision, title }),
        failed: t("agentAction.triageIssue.failed", { decision, title }),
        rejected: t("agentAction.triageIssue.rejected", { decision, title }),
      };
    }
  }
  return null;
}

/** What a finished action did to an issue that was there already; "" when it made the issue. */
export function issueChangeDone({ name, input }: AgentAction): string {
  switch (name) {
    case "update_issue":
      return t("agentAction.updateIssue.done", { fields: formatList(changedFields(input).map(issueFieldLabel)) });
    case "comment_issue":
      return t("agentAction.commentIssue.done");
    case "close_issue":
      return t("agentAction.closeIssue.done");
    case "cancel_issue":
      return t("agentAction.cancelIssue.done");
    case "reopen_issue":
      return t("agentAction.reopenIssue.done", { status: issueStatusLabel(text(input.to) || "backlog") });
    case "triage_issue":
      return t("agentAction.triageIssue.done", {
        decision: text(input.decision), status: issueStatusLabel(text(input.to)), into: text(input.into),
      });
  }
  return "";
}

/** Whether a finished action has more to show than its line says. */
export function issueChangeHasMore(action: AgentAction): boolean {
  return action.name === "update_issue" || action.name === "comment_issue" || subIssues(action).length > 0;
}

/** The fields an update sets, by their names on the timeline. */
function changedFields(input: Record<string, unknown>): string[] {
  const names: [string, string][] = [
    ["title", "title"], ["description", "description"], ["priority", "priority"], ["labels", "labels"], ["assignee", "assignee"], ["status", "status"],
    ["parent", "parent_id"], ["blocked_by", "blocked_by"], ["before", "rank"], ["after", "rank"],
  ];
  return names.filter(([key]) => input[key] !== undefined).map(([, field]) => field);
}

/** How to call whoever an assignee or an assignee filter names. */
function useAssigneeName(): (who: string) => string {
  const people = usePeople();
  const viewerId = useViewer().user?.id;
  return (who) => {
    if (!who || who === "none") return t("issues.assignee.unassigned");
    if (who === "me" || who === viewerId) return t("issues.assignee.you");
    const person = people.find((candidate) => candidate.id === who);
    return person ? userName(person) : who;
  };
}

/** An issue the input names: its title too, while the server sends it. */
function named(action: AgentAction, identifier: string): ReactNode {
  const ref = action.refs?.find((candidate) => candidate.identifier === identifier);
  return ref ? <TheIssue action={action} issue={ref} /> : identifier;
}

function TheIssue({ action, issue }: { action: AgentAction; issue: IssueRef }): ReactNode {
  return (
    <WorkIssueLink projectId={action.project?.id ?? ""} issue={issue} className="agent-filed__link">
      <IssueLamp status={issue.status} />
      <span className="agent-filed__id">{issue.identifier}</span>
      <span className="agent-filed__name">{issue.title}</span>
    </WorkIssueLink>
  );
}

export function Row({ label, children }: { label: string; children: ReactNode }): ReactNode {
  return (
    <div>
      <dt>{label}</dt>
      <dd>{children}</dd>
    </div>
  );
}

function Labels({ labels }: { labels: readonly string[] }): ReactNode {
  return labels.length
    ? labels.map((label) => <span key={label} className="tag-chip">{label}</span>)
    : t("agentAction.none");
}

function Named({ action, identifiers }: { action: AgentAction; identifiers: readonly string[] }): ReactNode {
  return identifiers.length
    ? identifiers.map((identifier) => <span key={identifier} className="agent-change__issue">{named(action, identifier)}</span>)
    : t("agentAction.none");
}

/** A field that changes: what it holds now, where the card knows that, and what it becomes. */
export function Becomes({ now, children }: { now?: ReactNode; children: ReactNode }): ReactNode {
  if (now === undefined) return children;
  return tRich("agentAction.becomes", {
    now: <span className="agent-change__now">{now}</span>,
    next: <span className="agent-change__next">{children}</span>,
  });
}

function UpdateBody({ action }: { action: AgentAction }): ReactNode {
  const { input, now } = action;
  const assignee = useAssigneeName();
  const was = (field: string, show: (value: unknown) => ReactNode) => (now && field in now ? show(now[field]) : undefined);
  const priority = (value: unknown) => priorityLabel(typeof value === "number" ? value : parsePriority(text(value)));
  const place = text(input.before) || text(input.after);
  return (
    <>
      {action.issue ? <p className="agent-change__target"><TheIssue action={action} issue={action.issue} /></p> : null}
      <dl className="agent-action__input agent-change__fields">
        {input.title !== undefined ? (
          <Row label={t("agentAction.field.title")}><Becomes now={was("title", text)}>{text(input.title)}</Becomes></Row>
        ) : null}
        {input.priority !== undefined ? (
          <Row label={t("agentAction.field.priority")}><Becomes now={was("priority", priority)}>{priority(input.priority)}</Becomes></Row>
        ) : null}
        {input.status !== undefined ? (
          <Row label={t("agentAction.field.status")}>
            <Becomes now={was("status", (value) => issueStatusLabel(text(value)))}>{issueStatusLabel(text(input.status))}</Becomes>
          </Row>
        ) : null}
        {input.labels !== undefined ? (
          <Row label={t("agentAction.field.labels")}>
            <Becomes now={was("labels", (value) => <Labels labels={texts(value)} />)}><Labels labels={texts(input.labels)} /></Becomes>
          </Row>
        ) : null}
        {input.assignee !== undefined ? (
          <Row label={t("agentAction.field.assignee")}>
            <Becomes now={was("assignee", (value) => assignee(text(value)))}>{assignee(text(input.assignee))}</Becomes>
          </Row>
        ) : null}
        {input.parent !== undefined ? (
          <Row label={t("agentAction.field.parent")}>
            <Becomes now={was("parent_id", (value) => text(value) || t("agentAction.none"))}>
              {text(input.parent) ? named(action, text(input.parent)) : t("agentAction.none")}
            </Becomes>
          </Row>
        ) : null}
        {input.blocked_by !== undefined ? (
          <Row label={t("agentAction.field.blockers")}>
            <Becomes now={was("blocked_by", (value) => formatList(texts(value)) || t("agentAction.none"))}>
              <Named action={action} identifiers={texts(input.blocked_by)} />
            </Becomes>
          </Row>
        ) : null}
        {place ? (
          <Row label={t("agentAction.field.order")}>
            {tRich(input.before ? "agentAction.order.before" : "agentAction.order.after", { issue: named(action, place) })}
          </Row>
        ) : null}
        {input.description !== undefined ? (
          <Row label={t("agentAction.field.description")}>
            {text(input.description)
              ? <Markdown content={text(input.description)} className="agent-file__shared-text" />
              : t("agentAction.none")}
            {text(now?.description) ? (
              <details className="agent-change__more">
                <summary>{t("agentAction.descriptionNow")}</summary>
                <Markdown content={text(now?.description)} className="agent-file__shared-text" />
              </details>
            ) : null}
          </Row>
        ) : null}
      </dl>
    </>
  );
}

function Facts({ input, action }: { input: Record<string, unknown>; action?: AgentAction }): ReactNode {
  const priority = parsePriority(text(input.priority));
  const labels = texts(input.labels);
  const after = Array.isArray(input.blocked_by) ? input.blocked_by.filter((n) => typeof n === "number") : [];
  if (!action && !priority && !labels.length && !after.length) return null;
  return (
    <p className="agent-action__facts">
      {action ? <span>{t("agentAction.status", { status: issueStatusLabel(text(input.status) || "triage") })}</span> : null}
      {priority ? <span>{t("agentAction.priority", { priority: priorityLabel(priority) })}</span> : null}
      {after.length ? <span>{t("agentAction.waitsFor", { count: after.length, steps: formatList(after.map(String)) })}</span> : null}
      {labels.map((label) => <span key={label} className="tag-chip">{label}</span>)}
    </p>
  );
}

function CreateBody({ action }: { action: AgentAction }): ReactNode {
  const { input } = action;
  const subs = subIssues(action);
  const parent = text(input.parent);
  const blockers = texts(input.blocked_by);
  return (
    <>
      <p className="agent-file__shared-title">{text(input.title) || action.title}</p>
      {text(input.description) ? <Markdown content={text(input.description)} className="agent-file__shared-text" /> : null}
      <Facts input={input} action={action} />
      {parent || blockers.length ? (
        <dl className="agent-action__input agent-change__fields">
          {parent ? <Row label={t("agentAction.field.parent")}>{named(action, parent)}</Row> : null}
          {blockers.length ? <Row label={t("agentAction.field.blockers")}><Named action={action} identifiers={blockers} /></Row> : null}
        </dl>
      ) : null}
      {subs.length ? <SubIssueList subs={subs} /> : null}
    </>
  );
}

function SubIssueList({ subs }: { subs: readonly Record<string, unknown>[] }): ReactNode {
  return (
    <>
      <p className="agent-change__subs-title">{t("agentAction.subIssues", { count: subs.length })}</p>
      <ol className="agent-change__subs">
        {subs.map((sub, index) => (
          <li key={index}>
            {text(sub.description) ? (
              <details className="agent-change__more">
                <summary>{text(sub.title)}</summary>
                <Markdown content={text(sub.description)} className="agent-file__shared-text" />
              </details>
            ) : text(sub.title)}
            <Facts input={sub} />
          </li>
        ))}
      </ol>
    </>
  );
}

function TriageBody({ action }: { action: AgentAction }): ReactNode {
  const { input, issue } = action;
  const into = text(input.into);
  return (
    <>
      {issue ? <p className="agent-change__target"><TheIssue action={action} issue={issue} /></p> : <p className="agent-file__shared-title">{action.title}</p>}
      {into ? (
        <dl className="agent-action__input agent-change__fields">
          <Row label={t("agentAction.field.into")}>{named(action, into)}</Row>
        </dl>
      ) : null}
      <p className="agent-file__shared-text">
        {t("agentAction.triageIssue.means", { decision: text(input.decision), status: issueStatusLabel(text(input.to)), into })}
      </p>
    </>
  );
}

/**
 * Cancelling or reopening: the reason, and what the card was told stays as it
 * is (thread_issue_status.go).
 */
function StatusBody({ action }: { action: AgentAction }): ReactNode {
  const { input, issue, now } = action;
  const tasks = texts(now?.open_tasks);
  const subs = texts(now?.open_sub_issues);
  const waiting = texts(now?.waiting_issues);
  return (
    <>
      {issue ? <p className="agent-change__target"><TheIssue action={action} issue={issue} /></p> : <p className="agent-file__shared-title">{action.title}</p>}
      <Judgement input={input} />
      {tasks.length || subs.length || waiting.length ? (
        <dl className="agent-action__input agent-change__fields">
          {tasks.length ? <Row label={t("agentAction.field.openTasks")}>{formatList(tasks)}</Row> : null}
          {subs.length ? <Row label={t("agentAction.field.openSubIssues")}><Named action={action} identifiers={subs} /></Row> : null}
          {waiting.length ? <Row label={t("agentAction.field.waitingIssues")}><Named action={action} identifiers={waiting} /></Row> : null}
        </dl>
      ) : null}
      <p className="agent-file__hint">
        {action.name === "cancel_issue"
          ? t("agentAction.cancelIssue.means")
          : t("agentAction.reopenIssue.means", { status: issueStatusLabel(text(input.to) || "backlog") })}
      </p>
    </>
  );
}

/** The view to save: its name and everything it keeps. */
function ViewBody({ action }: { action: AgentAction }): ReactNode {
  const { input } = action;
  const assignee = useAssigneeName();
  const statuses = texts(input.status).map(issueStatusLabel);
  const priorities = texts(input.priority).map((word) => priorityLabel(parsePriority(word)));
  const labels = texts(input.labels);
  const assignees = texts(input.assignee).map(assignee);
  const board = input.layout === "board";
  return (
    <dl className="agent-action__input agent-change__fields">
      <Row label={t("agentAction.field.name")}>{text(input.name) || action.title}</Row>
      <Row label={t("issues.layout.label")}>{board ? t("issues.layout.board") : t("issues.layout.list")}</Row>
      {!board && input.group_by ? <Row label={t("issues.groupBy.label")}>{groupName(text(input.group_by))}</Row> : null}
      {statuses.length ? <Row label={t("agentAction.field.status")}>{formatList(statuses)}</Row> : null}
      {priorities.length ? <Row label={t("agentAction.field.priority")}>{formatList(priorities)}</Row> : null}
      {labels.length ? <Row label={t("agentAction.field.labels")}><Labels labels={labels} /></Row> : null}
      {assignees.length ? <Row label={t("agentAction.field.assignee")}>{formatList(assignees)}</Row> : null}
      {text(input.query) ? <Row label={t("agentAction.field.search")}>{text(input.query)}</Row> : null}
      {input.show_closed === true ? <Row label={t("agentAction.field.closed")}>{t("agentAction.field.closedShown")}</Row> : null}
    </dl>
  );
}

function groupName(groupBy: string): string {
  switch (groupBy) {
    case "priority": return t("issues.groupBy.priority");
    case "assignee": return t("issues.groupBy.assignee");
    case "label": return t("issueDetail.field.labels");
    case "none": return t("issues.groupBy.none");
  }
  return t("issues.groupBy.status");
}

/** Everything an action on issues asks for; null for another kind. */
export function IssueChange({ action }: { action: AgentAction }): ReactNode {
  switch (action.name) {
    case "create_issue":
      return <CreateBody action={action} />;
    case "update_issue":
      return <UpdateBody action={action} />;
    case "comment_issue":
      return (
        <>
          {action.issue ? <p className="agent-change__target"><TheIssue action={action} issue={action.issue} /></p> : null}
          <Markdown content={text(action.input.comment)} className="agent-file__shared-text" />
        </>
      );
    case "close_issue":
      return (
        <>
          {action.issue ? <p className="agent-change__target"><TheIssue action={action} issue={action.issue} /></p> : <p className="agent-file__shared-title">{action.title}</p>}
          <Judgement input={action.input} />
          <p className="agent-file__hint">{t("agentAction.closeIssue.means")}</p>
        </>
      );
    case "cancel_issue":
    case "reopen_issue":
      return <StatusBody action={action} />;
    case "save_view":
      return <ViewBody action={action} />;
    case "triage_issue":
      return <TriageBody action={action} />;
  }
  return null;
}

/** Under the line of a finished action: what it set, wrote or made. */
export function IssueChangeMore({ action }: { action: AgentAction }): ReactNode {
  // The line above names the issue; the fields hold these values since.
  const made = { ...action, issue: undefined };
  return (
    <details className="agent-change__more agent-change__done">
      <summary>{t("agentAction.showChange")}</summary>
      <div className="agent-file__shared-body">
        {action.name === "create_issue" ? <SubIssueList subs={subIssues(action)} /> : <IssueChange action={made} />}
      </div>
    </details>
  );
}
