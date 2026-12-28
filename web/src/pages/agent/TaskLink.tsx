import type { MouseEvent, ReactNode } from "react";
import { t } from "../../i18n";
import type { AgentAction, AgentTaskRef } from "../../lib/api";
import { useProject } from "../../lib/project";
import { Link } from "../../lib/router";

/** A task in Work, opened in its own project; plain text once that is archived. */
export function TaskLink({ action, task, toRequest = false, children }: {
  action: AgentAction;
  task: AgentTaskRef;
  /** Opens it at what it asks. */
  toRequest?: boolean;
  children: ReactNode;
}): ReactNode {
  const { select, activeProjects } = useProject();
  const project = action.project?.id ?? "";
  if (!activeProjects.some((candidate) => candidate.id === project)) {
    return <span className="agent-filed__link" data-archived="true" title={t("agentAction.task.archived")}>{children}</span>;
  }
  const open = (event: MouseEvent) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    select(project);
  };
  return (
    <Link to={`/tasks/${encodeURIComponent(task.id)}${toRequest ? "#approval" : ""}`} className="agent-filed__link" onClick={open} title={t("agentAction.task.open")}>
      {children}
    </Link>
  );
}
