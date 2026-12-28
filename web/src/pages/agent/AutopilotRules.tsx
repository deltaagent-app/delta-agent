import { useId, type ReactNode } from "react";
import { t } from "../../i18n";
import { formatList } from "../../lib/format";
import { useProject } from "../../lib/project";
import { protectedBranches } from "../../lib/protectedBranches";

/**
 * What an agent on Autopilot may finish without the person, where they switch
 * it on: the conditions of the server
 * (internal/orchestrator/thread_finish_action.go), what these do not cover,
 * and the branches it stays away from in the projects it works in.
 */
export function AutopilotRules({ projectIds }: {
  /** The projects the agent is linked to; absent for one that reaches them all. */
  projectIds?: readonly string[];
}): ReactNode {
  const titleId = useId();
  const { activeProjects } = useProject();
  const { guarded, open } = protectedBranches(activeProjects, projectIds);
  return (
    <section className="agent-agents__links autopilot-rules" aria-labelledby={titleId}>
      <h3 className="agent-agents__label" id={titleId}>{t("autopilotRules.title")}</h3>
      <p className="agent-agents__hint">{t("autopilotRules.intro")}</p>
      <ul className="autopilot-rules__list">
        <li>{t("autopilotRules.settled")}</li>
        <li>{t("autopilotRules.checks")}</li>
        <li>{t("autopilotRules.rubric")}</li>
        <li>{t("autopilotRules.branch")}</li>
        <li>{t("autopilotRules.read")}</li>
      </ul>
      <p className="agent-agents__hint">{t("autopilotRules.else")}</p>
      <p className="agent-agents__hint"><strong>{t("autopilotRules.limits.label")}</strong> {t("autopilotRules.limits")}</p>
      {guarded.length || open.length ? (
        <>
          <h4 className="agent-agents__label">{t("autopilotRules.branches")}</h4>
          <ul className="autopilot-rules__list">
            {guarded.map(({ id, name, branches }) => (
              <li key={id}>{t("autopilotRules.branches.protected", { project: name, branches: formatList(branches) })}</li>
            ))}
            {open.length ? <li>{t("autopilotRules.branches.none", { projects: formatList(open) })}</li> : null}
          </ul>
          <p className="agent-agents__hint">{t("autopilotRules.branches.where")}</p>
        </>
      ) : null}
    </section>
  );
}
