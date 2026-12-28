import type { ReactNode } from "react";
import { t } from "../i18n";
import type { AgentFinish } from "../lib/api";
import { formatDateTime, formatList } from "../lib/format";

/*
 * That an agent on Autopilot finished a task by itself, or what kept it from
 * doing so, and that an agent judged one done and closed it: on the task's
 * page and on its card in a chat. The server decides
 * (internal/orchestrator/thread_finish_action.go, thread_close_action.go) and
 * names the reason or the evidence; this words it.
 */

function reasonText({ reason, what = "", base = "" }: AgentFinish): string {
  switch (reason) {
    case "working":
      return t("agentFinish.reason.working");
    case "compared":
      return t("agentFinish.reason.compared");
    case "subtasks":
      return t("agentFinish.reason.subtasks");
    case "no_checks":
      return t("agentFinish.reason.noChecks");
    case "check_missing":
      return t("agentFinish.reason.checkMissing", { checks: what });
    case "check_failed":
      return t("agentFinish.reason.checkFailed", { checks: what });
    case "check_unproven":
      return t("agentFinish.reason.checkUnproven", { checks: what });
    case "rubric":
      return t("agentFinish.reason.rubric");
    case "no_worktree":
      return t("agentFinish.reason.noWorktree");
    case "uncommitted":
      return t("agentFinish.reason.uncommitted");
    case "base_moved":
      return t("agentFinish.reason.baseMoved", { branch: what || base });
    case "protected":
      return t("agentFinish.reason.protected", { branch: what || base });
    case "merge_refused":
      return t("agentFinish.reason.mergeRefused", { branch: what || base });
    case "changed":
      return t("agentFinish.reason.changed");
    case "stopped":
      return t("agentFinish.reason.stopped");
    case "usage_limit":
      return t("agentFinish.reason.usageLimit");
    default:
      return t("agentFinish.reason.unreadable");
  }
}

/** What became of the work of a task that an agent closed. */
function evidenceText({ evidence, base = "", commit = "" }: AgentFinish): string {
  switch (evidence) {
    case "unchanged":
      return t("agentFinish.closed.unchanged");
    case "request":
      return t("agentFinish.closed.request", { branch: base });
    default:
      return t("agentFinish.closed.merged", { commit: commit.slice(0, 8), branch: base });
  }
}

/** A task that an agent judged done: its words, and what the server found. */
function ClosedNote({ finish, agent }: { finish: AgentFinish; agent: string }): ReactNode {
  const time = formatDateTime(finish.at);
  return (
    <div className="agent-finish" role="note">
      <p>
        {finish.person
          ? t("agentFinish.closed.for", { agent, person: finish.person, time })
          : t("agentFinish.closed", { agent, time })}
        {finish.accepted ? ` ${t("agentFinish.closed.accepted")}` : null}
      </p>
      {finish.judgement ? <p className="agent-finish__words">{t("agentFinish.closed.judgement", { reason: finish.judgement })}</p> : null}
      <p className="agent-finish__more">
        {evidenceText(finish)}
        {finish.criteria ? ` ${t("agentFinish.done.rubric", { count: finish.criteria })}` : null}
        {finish.not_passed?.length ? ` ${t("agentFinish.closed.notPassed", { checks: formatList(finish.not_passed) })}` : null}
        {finish.url && /^https?:/.test(finish.url) ? <>{" "}<a href={finish.url} target="_blank" rel="noreferrer">{t("agentFinish.closed.open")}</a></> : null}
      </p>
    </div>
  );
}

export function AgentFinishNote({ finish }: { finish?: AgentFinish }): ReactNode {
  if (!finish) return null;
  const agent = finish.agent || t("threadAgents.general");
  const commit = finish.commit?.slice(0, 8) ?? "";
  if (finish.state === "closed") return <ClosedNote finish={finish} agent={agent} />;
  if (finish.state === "finished") {
    return (
      <div className="agent-finish" role="note">
        <p>
          {finish.person
            ? t("agentFinish.done.for", { agent, person: finish.person, time: formatDateTime(finish.at) })
            : t("agentFinish.done", { agent, time: formatDateTime(finish.at) })}
        </p>
        <p className="agent-finish__more">
          {t("agentFinish.done.evidence", { checks: formatList(finish.checks ?? []), commit, branch: finish.base ?? "" })}
          {finish.criteria ? ` ${t("agentFinish.done.rubric", { count: finish.criteria })}` : null}
        </p>
      </div>
    );
  }
  return (
    <div className="agent-finish" data-tone="waits" role="note">
      <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
      <div>
        <p>{finish.merged ? t("agentFinish.merged", { agent, commit, branch: finish.base ?? "" }) : t("agentFinish.refused", { agent })}</p>
        <p className="agent-finish__more">{reasonText(finish)}</p>
      </div>
    </div>
  );
}
