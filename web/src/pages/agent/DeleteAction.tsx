import type { ReactNode } from "react";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import {
  deleteItems, isDeleteAction, isDeleteList,
  type DeletedBranch, type DeleteItem, type DeleteProjectInput, type DeleteRef,
} from "../../lib/deleteActions";
import { formatList, statusLabel } from "../../lib/format";
import { issueStatusLabel } from "../../lib/issues";
import type { ActionWords } from "./IssueChange";

/*
 * The cards of delete_tasks, delete_issues and delete_project: what goes, what
 * stays, and which commits are not merged, as the server found it, with the
 * agent's reason marked as its own words
 * (internal/orchestrator/thread_delete_actions.go). A person can take items
 * off a list, and nothing else.
 */

const nameOf = ({ name, title }: DeleteRef) => name || title;

/** The words of the action; undefined for any other. */
export function deleteActionWords(action: AgentAction): ActionWords | undefined {
  if (!isDeleteAction(action)) return undefined;
  const { name: kind, title } = action;
  const count = deleteItems(action.input).length;
  return {
    ask: t("agentAction.delete.ask", { kind, count, title }),
    accept: t("agentAction.delete.accept"),
    running: t("agentAction.delete.running", { kind, title }),
    failed: t("agentAction.delete.failed"),
    rejected: t("agentAction.delete.rejected", { kind, title }),
  };
}

function branchText({ name, base = "", state, commits = 0 }: DeletedBranch): string {
  return t("agentAction.delete.branch", { state, branch: name || "none", base, commits });
}

/** One fact; `warns` for work that may be lost sight of. */
function Fact({ warns, children }: { warns?: boolean; children: ReactNode }): ReactNode {
  return (
    <li className="agent-delete__fact" data-warns={warns || undefined}>
      {warns ? <Icon name="warning" size={12} /> : null}
      <span>{children}</span>
    </li>
  );
}

function Branches({ list }: { list: DeletedBranch[] }): ReactNode {
  return list.map((branch) => (
    <Fact key={`${branch.name} ${branch.base} ${branch.state}`} warns={branch.state === "unmerged" || branch.state === "unknown" || branch.dirty}>
      {branchText(branch)}
      {branch.worktree ? <> {t("agentAction.delete.worktree", { path: branch.worktree, dirty: branch.dirty ? "yes" : "no" })}</> : null}
    </Fact>
  ));
}

function Facts({ item }: { item: DeleteItem }): ReactNode {
  const { comments = 0, sub_issues: subs = [], tasks = [], external, branches = [], unread_tasks: unread = 0 } = item;
  const open = tasks.filter((task) => task.open);
  if (!comments && !subs.length && !tasks.length && !external && !branches.length) return null;
  return (
    <ul className="agent-delete__facts">
      {comments ? <Fact>{t("agentAction.delete.comments", { count: comments })}</Fact> : null}
      {subs.length ? <Fact>{t("agentAction.delete.subIssues", { count: subs.length, issues: formatList(subs.map(nameOf)) })}</Fact> : null}
      {tasks.length ? <Fact>{t("agentAction.delete.tasks", { count: tasks.length, tasks: formatList(tasks.map(nameOf)) })}</Fact> : null}
      {open.length ? <Fact>{t("agentAction.delete.openTasks", { count: open.length, total: tasks.length })}</Fact> : null}
      {external ? <Fact>{t("agentAction.delete.external", { key: external })}</Fact> : null}
      <Branches list={branches} />
      {unread ? <Fact warns>{t("agentAction.delete.unread", { count: unread })}</Fact> : null}
    </ul>
  );
}

function Item({ kind, item, kept, onKeep }: { kind: string; item: DeleteItem; kept: boolean; onKeep?: (keep: boolean) => void }): ReactNode {
  const label = item.name ? `${item.name} ${item.title}` : item.title;
  return (
    <li className="agent-delete__item" data-left-out={kept ? undefined : true}>
      {onKeep ? (
        <CheckboxInput size="sm" label={label} value={kept} onChange={onKeep} className="checkbox-row" />
      ) : <span className="agent-delete__name">{label}</span>}
      <span className="agent-delete__status">
        {kept ? (kind === "delete_issues" ? issueStatusLabel(item.status) : statusLabel(item.status)) : t("agentAction.delete.stays")}
      </span>
      {kept ? <Facts item={item} /> : null}
    </li>
  );
}

function Row({ label, children }: { label: string; children: ReactNode }): ReactNode {
  return <div><dt>{label}</dt><dd>{children}</dd></div>;
}

function Reason({ input }: { input: Record<string, unknown> }): ReactNode {
  const reason = typeof input.reason === "string" ? input.reason : "";
  return reason ? <Row label={t("agentAction.ownWords")}><q>{reason}</q></Row> : null;
}

const KINDS = ["issues", "comments", "views", "roles", "skills", "memories", "templates", "rubrics", "schedules", "triggers", "checks", "artifacts", "secrets", "dialog_rules", "members"];

/** What goes with a project. A kind this version does not know is named as it is. */
function contentLines(contents: Record<string, number>): string[] {
  const known = KINDS.filter((kind) => contents[kind]);
  const other = Object.keys(contents).filter((kind) => kind !== "open_issues" && !KINDS.includes(kind));
  return [...known, ...other].map((kind) => t("agentAction.delete.contents", { kind, count: contents[kind], open: kind === "issues" ? contents.open_issues ?? 0 : 0 }));
}

function AskedDeleteProject({ input }: { input: Record<string, unknown> }): ReactNode {
  const { contents = {}, folder, runner = "", pool, branches = [], more_branches: more = 0, unread } = input as unknown as DeleteProjectInput;
  return (
    <div className="agent-file__shared-body">
      <dl className="agent-action__input agent-change__fields">
        <Row label={t("agentAction.delete.goes")}>
          <ul className="agent-delete__facts">
            {contentLines(contents).map((line) => <Fact key={line}>{line}</Fact>)}
            <Fact>{t("agentAction.delete.projectSettings")}</Fact>
          </ul>
        </Row>
        <Row label={t("agentAction.delete.remains")}>
          <ul className="agent-delete__facts">
            {folder ? <Fact>{t("agentAction.delete.folder", { path: folder, where: pool ? "pool" : runner ? "runner" : "here", runner })}</Fact> : null}
            <Branches list={branches} />
            {more ? <Fact warns>{t("agentAction.delete.moreBranches", { count: more })}</Fact> : null}
            {unread ? <Fact warns>{t("agentAction.delete.unreadProject")}</Fact> : null}
          </ul>
        </Row>
        <Reason input={input} />
      </dl>
      <p className="agent-file__hint agent-request__means">{t("agentAction.delete.forGood")}</p>
    </div>
  );
}

/** Everything the card deletes. `onLeave` lets the person take items off a list. */
export function AskedDelete({ action, leftOut = [], onLeave }: {
  action: AgentAction;
  leftOut?: readonly string[];
  onLeave?: (ids: string[]) => void;
}): ReactNode {
  const { name, input } = action;
  if (!isDeleteList(action)) return <AskedDeleteProject input={input} />;
  const items = deleteItems(input);
  const choose = onLeave && items.length > 1
    ? (id: string) => (keep: boolean) => onLeave(keep ? leftOut.filter((other) => other !== id) : [...leftOut, id])
    : undefined;
  const none = items.length > 0 && items.every(({ id }) => leftOut.includes(id));
  return (
    <div className="agent-file__shared-body">
      <dl className="agent-action__input agent-change__fields">
        <Row label={t("agentAction.delete.goes")}>
          <ul className="agent-delete">
            {items.map((item) => <Item key={item.id} kind={name} item={item} kept={!leftOut.includes(item.id)} onKeep={choose?.(item.id)} />)}
          </ul>
        </Row>
        <Row label={t("agentAction.delete.remains")}>{t("agentAction.delete.remains.what", { kind: name })}</Row>
        <Reason input={input} />
      </dl>
      {choose ? <p className="agent-file__hint" role="status">{none ? t("agentAction.delete.nothingLeft") : t("agentAction.delete.leaveOut")}</p> : null}
      <p className="agent-file__hint agent-request__means">{t("agentAction.delete.forGood")}</p>
    </div>
  );
}

/** What was deleted, as one line that opens; there is nothing left to link to. */
export function MadeDelete({ action, project }: { action: AgentAction; project: string }): ReactNode {
  const { name, input, title } = action;
  const items = deleteItems(input);
  const leftOut = Array.isArray(input.left_out) ? (input.left_out as DeleteRef[]) : [];
  const names = (list: DeleteRef[]) => formatList(list.map((ref) => (ref.name ? `${ref.name} ${ref.title}` : ref.title)));
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="trash" size={12} />
        <span className="agent-action__line">{t("agentAction.delete.done", { kind: name, count: items.length, title, project })}</span>
      </p>
      <details className="agent-change__more agent-change__done">
        <summary>{t("agentAction.showChange")}</summary>
        <div className="agent-file__shared-body">
          <dl className="agent-action__input agent-change__fields">
            <Row label={t("agentAction.delete.gone")}>
              {isDeleteList(action) ? names(items) : (
                <ul className="agent-delete__facts">
                  {contentLines((input.contents ?? {}) as Record<string, number>).map((line) => <Fact key={line}>{line}</Fact>)}
                  <Fact>{t("agentAction.delete.projectSettings")}</Fact>
                </ul>
              )}
            </Row>
            {leftOut.length ? <Row label={t("agentAction.delete.leftOut")}>{names(leftOut)}</Row> : null}
            <Reason input={input} />
          </dl>
        </div>
      </details>
    </>
  );
}
