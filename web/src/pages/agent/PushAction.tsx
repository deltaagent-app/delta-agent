import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { Markdown } from "../../components/Markdown";
import { t } from "../../i18n";
import type { ActionRequest, AgentAction } from "../../lib/api";
import { providerOfRequestURL } from "../../lib/requestProvider";
import type { ActionWords } from "./IssueChange";

/*
 * An agent that has the branch of a task pushed and a pull or merge request
 * opened for it. The server does the work and wrote down what goes out
 * (`input.shown`, internal/orchestrator/thread_push_action.go): the card shows
 * that, and a push that would send anything else asks again.
 */

/** What goes out, as the server read it. */
interface Shown {
  branch?: string;
  target?: string;
  /** The host with the repository's path on it. */
  host?: string;
  provider?: string;
  count?: number;
  commits?: { commit: string; subject: string }[];
  /** The open request that gets the commits. */
  request?: string;
  draft?: boolean;
  conflicts?: boolean;
}

const text = (value: unknown) => (typeof value === "string" ? value : "");
const shownBy = ({ input }: AgentAction): Shown => (input.shown ?? {}) as Shown;

/** What to call a push. A card that has a reason why it went wrong offers another try. */
export function pushWords(action: AgentAction): ActionWords {
  const { title } = action;
  const { request, provider = "" } = shownBy(action);
  return {
    ask: request ? t("agentAction.pushTask.ask.update", { provider }) : t("agentAction.pushTask.ask", { provider }),
    accept: action.error ? t("agentAction.pushTask.again") : t("agentAction.pushTask.accept"),
    running: t("agentAction.pushTask.running", { title }),
    failed: t("agentAction.pushTask.failed", { title }),
    rejected: t("agentAction.pushTask.rejected", { title }),
  };
}

/** The page of a request on its Git host. */
export function RequestLink({ url }: { url: string }): ReactNode {
  if (!/^https?:\/\//i.test(url)) return null;
  return (
    <a className="agent-request" href={url} target="_blank" rel="noreferrer noopener">
      <Icon name="external" size={12} />
      <span>{t("taskDetail.request.label", { provider: providerOfRequestURL(url) ?? "" })}</span>
      <span className="agent-request__url mono">{url.replace(/^https?:\/\//i, "")}</span>
    </a>
  );
}

/** The newest commits that go out, or went. */
function Commits({ commits = [], count = 0 }: Shown): ReactNode {
  return commits.length ? (
    <ul className="agent-request__commits">
      {commits.map(({ commit, subject }) => <li key={commit}><span className="mono">{commit}</span> {subject}</li>)}
      {count > commits.length ? <li>{t("agentAction.pushTask.commits.more", { count: count - commits.length })}</li> : null}
    </ul>
  ) : null;
}

/** Everything a push sends out: accepting covers exactly this. */
export function AskedPush({ action }: { action: AgentAction }): ReactNode {
  const shown = shownBy(action);
  const { count = 0, request } = shown;
  const rows: [string, ReactNode][] = [
    [t("agentAction.pushTask.branch"), <span className="mono">{shown.branch}</span>],
    [t("agentAction.pushTask.target"), <span className="mono">{shown.target}</span>],
    [t("agentAction.pushTask.host"), <span className="mono">{shown.host}</span>],
    [t("agentAction.pushTask.kind"), request ? <RequestLink url={request} /> : shown.draft ? t("agentAction.pushTask.kind.draft") : t("agentAction.pushTask.kind.ready")],
    // An open request keeps its own title and description.
    ...(request ? [] : [[t("agentAction.pushTask.title"), text(action.input.title)] as [string, ReactNode]]),
  ];
  return (
    <>
      <dl className="agent-action__input agent-change__fields">
        {rows.map(([label, value]) => (
          <div key={label}>
            <dt>{label}</dt>
            <dd>{value}</dd>
          </div>
        ))}
        <div>
          <dt>{t("agentAction.pushTask.commits")}</dt>
          <dd>
            {t("agentAction.pushTask.commits.count", { count })}
            <Commits {...shown} />
          </dd>
        </div>
      </dl>
      {!request && text(action.input.description) ? <Markdown content={text(action.input.description)} className="agent-file__shared-text" /> : null}
      {shown.conflicts ? <p className="agent-action__error">{t("agentAction.pushTask.conflicts", { target: shown.target ?? "" })}</p> : null}
      <p className="agent-file__hint agent-request__means">{t("agentAction.pushTask.means")}</p>
    </>
  );
}

/** Where a push went, and what it sent: with the person's permission nobody saw that before. */
export function PushedRequest({ action, request }: { action: AgentAction; request: ActionRequest }): ReactNode {
  const { url, existing, commits = 0, target_branch: target = "", draft, conflicts } = request;
  return (
    <>
      <p className="agent-action__line"><RequestLink url={url} /></p>
      <p className="agent-action__line">
        {existing
          ? t("agentAction.pushTask.result.update", { count: commits, draft: draft ? "yes" : "no" })
          : t("agentAction.pushTask.result", { count: commits, target, draft: draft ? "yes" : "no" })}
        {conflicts ? <> {t("agentAction.pushTask.conflicts", { target })}</> : null}
      </p>
      <SentPush action={action} request={request} />
    </>
  );
}

/** The branch and the commits that went out, and the words of a request that was opened. */
function SentPush({ action, request }: { action: AgentAction; request: ActionRequest }): ReactNode {
  const shown = shownBy(action);
  const { existing } = request;
  const title = text(action.input.title), description = text(action.input.description);
  const rows: [string, ReactNode][] = [
    [t("agentAction.pushTask.branch"), <span className="mono">{request.branch ?? shown.branch}</span>],
    [t("agentAction.pushTask.target"), <span className="mono">{request.target_branch ?? shown.target}</span>],
    ...(shown.host ? [[t("agentAction.pushTask.host"), <span className="mono">{shown.host}</span>] as [string, ReactNode]] : []),
    ...(shown.commits?.length ? [[t("agentAction.pushTask.commits"), <Commits {...shown} />] as [string, ReactNode]] : []),
    ...(!existing && title ? [[t("agentAction.pushTask.title"), title] as [string, ReactNode]] : []),
  ];
  return (
    <details className="agent-change__more agent-change__done">
      <summary>{t("agentAction.pushTask.show")}</summary>
      <div className="agent-file__shared-body">
        <dl className="agent-action__input agent-change__fields">
          {rows.map(([label, value]) => (
            <div key={label}>
              <dt>{label}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
        {existing ? <p className="agent-file__hint">{t("agentAction.pushTask.kept")}</p>
          : description ? <Markdown content={description} className="agent-file__shared-text" /> : null}
      </div>
    </details>
  );
}
