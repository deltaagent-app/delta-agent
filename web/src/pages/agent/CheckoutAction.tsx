import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { Becomes, Row, type ActionWords } from "./IssueChange";

/*
 * What an agent does with the main checkout of a project: pull, switch the
 * branch, and clean up what is merged (internal/orchestrator/
 * thread_checkout_actions.go). The server does the work and wrote down what
 * changes (`input.shown`): the card shows that, and asks again when it is
 * something else by the time the person accepts.
 */

/** The repository a card is about. */
interface Place {
  repo: string;
  /** The machine it is on, when that is not the server. */
  runner?: string;
}

interface Move extends Place {
  /** The branch checked out now; absent when there is none. */
  branch?: string;
  /** The branch to switch to. */
  into?: string;
  from: string;
  to: string;
  upstream?: string;
  count?: number;
  /** The newest of the commits a pull brings. */
  commits?: { commit: string; subject: string }[];
  /** The default branch, when a pull is of another one. */
  default_branch?: string;
}

interface Item {
  /** Absent for a worktree on no branch. */
  branch?: string;
  commit: string;
  worktree?: string;
  tasks?: string[];
  /** Why an earlier try left it. */
  left?: string;
}

interface Cleanup extends Place {
  base: string;
  items: Item[];
  more?: number;
  removed?: Item[];
}

const NAMES = ["pull_branch", "switch_branch", "clean_up_branches"];
const shownOf = <Shown,>({ input }: AgentAction) => input.shown as Shown | undefined;
const text = (value: unknown) => (typeof value === "string" ? value : "");
const short = (commit: string) => commit.slice(0, 8);

export const isCheckoutAction = ({ name }: AgentAction) => NAMES.includes(name);

/** Its texts belong to a project that the reader cannot open now. */
export const checkoutActionHidden = (action: AgentAction) => isCheckoutAction(action) && !action.project?.name && !action.title;

/** What to call an action on the main checkout; undefined for another kind. title is the name of its folder. */
export function checkoutActionWords(action: AgentAction): ActionWords | undefined {
  const { name, title, input } = action;
  switch (name) {
    case "pull_branch":
      return {
        ask: t("agentAction.pullBranch.ask", { branch: shownOf<Move>(action)?.branch ?? title }),
        accept: t("agentAction.pullBranch.accept"),
        running: t("agentAction.pullBranch.running", { title }),
        failed: t("agentAction.pullBranch.failed", { title }),
        rejected: t("agentAction.pullBranch.rejected", { title }),
      };
    case "switch_branch": {
      const branch = text(input.branch);
      return {
        ask: t("agentAction.switchBranch.ask", { branch }),
        accept: t("agentAction.switchBranch.accept"),
        running: t("agentAction.switchBranch.running", { title, branch }),
        failed: t("agentAction.switchBranch.failed", { title, branch }),
        rejected: t("agentAction.switchBranch.rejected", { title, branch }),
      };
    }
    case "clean_up_branches":
      return {
        ask: t("agentAction.cleanUpBranches.ask", { count: shownOf<Cleanup>(action)?.items.length ?? 0 }),
        accept: t("agentAction.cleanUpBranches.accept"),
        running: t("agentAction.cleanUpBranches.running", { title }),
        failed: t("agentAction.cleanUpBranches.failed", { title }),
        rejected: t("agentAction.cleanUpBranches.rejected", { title }),
      };
    default:
      return undefined;
  }
}

function Folder({ place: { repo, runner } }: { place: Place }): ReactNode {
  return (
    <Row label={t("agentAction.checkout.folder")}>
      <span className="mono">{repo}</span>
      {runner ? <> {t("agentAction.checkout.runner", { runner })}</> : null}
    </Row>
  );
}

const Code = ({ children }: { children: string }): ReactNode => <span className="mono">{children}</span>;

function MoveBody({ shown }: { shown: Move }): ReactNode {
  const { branch, into, from, to, upstream, count = 0, commits = [], default_branch: other } = shown;
  const now = branch ? <Code>{branch}</Code> : t("agentAction.checkout.detached");
  return (
    <>
      <dl className="agent-action__input agent-change__fields">
        <Folder place={shown} />
        <Row label={t("agentAction.checkout.branch")}>{into ? <Becomes now={now}><Code>{into}</Code></Becomes> : now}</Row>
        <Row label={t("agentAction.checkout.commit")}><Becomes now={<Code>{short(from)}</Code>}><Code>{short(to)}</Code></Becomes></Row>
        {upstream ? <Row label={t("agentAction.pullBranch.upstream")}><Code>{upstream}</Code></Row> : null}
        {into ? null : (
          <Row label={t("agentAction.pullBranch.commits")}>
            {t("agentAction.pullBranch.commits.count", { count })}
            {commits.length ? (
              <ul className="agent-request__commits">
                {commits.map(({ commit, subject }) => <li key={commit}><Code>{short(commit)}</Code> {subject}</li>)}
                {count > commits.length ? <li>{t("agentAction.pushTask.commits.more", { count: count - commits.length })}</li> : null}
              </ul>
            ) : null}
          </Row>
        )}
      </dl>
      {other ? <p className="agent-file__hint">{t("agentAction.pullBranch.notDefault", { branch: other })}</p> : null}
    </>
  );
}

function Items({ items }: { items: readonly Item[] }): ReactNode {
  return (
    <ul className="agent-cleanup">
      {items.map(({ branch, commit, worktree, tasks = [], left }) => (
        <li key={branch ?? worktree}>
          {branch ? <Code>{branch}</Code> : t("agentAction.cleanUpBranches.noBranch")} <Code>{short(commit)}</Code>
          {worktree ? <p className="agent-cleanup__fact">{t("agentAction.cleanUpBranches.worktree")} <Code>{worktree}</Code></p> : null}
          {tasks.map((task) => <p key={task} className="agent-cleanup__fact">{t("agentAction.cleanUpBranches.task", { task })}</p>)}
          {left ? <p className="agent-action__error">{t("agentAction.cleanUpBranches.left", { reason: left })}</p> : null}
        </li>
      ))}
    </ul>
  );
}

function CleanupBody({ shown }: { shown: Cleanup }): ReactNode {
  const { base, items, more = 0, removed = [] } = shown;
  return (
    <>
      <dl className="agent-action__input agent-change__fields">
        <Folder place={shown} />
        <Row label={t("agentAction.cleanUpBranches.base")}><Code>{base}</Code></Row>
        <Row label={t("agentAction.cleanUpBranches.items")}><Items items={items} /></Row>
        {removed.length ? <Row label={t("agentAction.cleanUpBranches.removed")}><Items items={removed} /></Row> : null}
      </dl>
      {more ? <p className="agent-file__hint">{t("agentAction.cleanUpBranches.more", { count: more })}</p> : null}
    </>
  );
}

function Body({ action }: { action: AgentAction }): ReactNode {
  if (!action.input.shown) return <p className="agent-file__shared-title">{action.title}</p>;
  return action.name === "clean_up_branches"
    ? <CleanupBody shown={action.input.shown as Cleanup} />
    : <MoveBody shown={action.input.shown as Move} />;
}

function means(action: AgentAction): string {
  switch (action.name) {
    case "pull_branch":
      return t("agentAction.pullBranch.means");
    case "switch_branch":
      return t("agentAction.switchBranch.means");
    default:
      return t("agentAction.cleanUpBranches.means", { base: shownOf<Cleanup>(action)?.base ?? "" });
  }
}

/** Everything the action changes: accepting covers exactly this. */
export function AskedCheckout({ action }: { action: AgentAction }): ReactNode {
  return (
    <div className="agent-file__shared-body">
      <Body action={action} />
      <p className="agent-file__hint agent-request__means">{means(action)}</p>
    </div>
  );
}

function doneLine(action: AgentAction, project: string): string {
  if (action.name === "clean_up_branches") {
    const { items = [], removed = [] } = shownOf<Cleanup>(action) ?? {};
    return t("agentAction.cleanUpBranches.done", { count: items.length + removed.length, project });
  }
  const { branch = "", into, to = "", count = 0 } = shownOf<Move>(action) ?? {};
  return into
    ? t("agentAction.switchBranch.done", { branch: into, project })
    : t("agentAction.pullBranch.done", { count, branch, project, commit: short(to) });
}

/** What was moved or removed, as one line that opens. */
export function MadeCheckout({ action, project }: { action: AgentAction; project: string }): ReactNode {
  return (
    <>
      <p className="agent-filed__item">
        <Icon name={action.name === "clean_up_branches" ? "trash" : "branch"} size={12} />
        <span className="agent-action__line">{doneLine(action, project)}</span>
      </p>
      <details className="agent-change__more agent-change__done">
        <summary>{t("agentAction.showChange")}</summary>
        <div className="agent-file__shared-body"><Body action={action} /></div>
      </details>
    </>
  );
}
