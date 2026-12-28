import { useEffect, useRef, useState, type MouseEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CloneProgress } from "../../components/CloneRepository";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import { ApiError, getCloneJob, type AgentAction, type CloneJob } from "../../lib/api";
import { useProject } from "../../lib/project";
import { Link } from "../../lib/router";

/*
 * The card of create_project: a project from a new folder, a folder that is
 * there, or a clone (internal/orchestrator/thread_project_actions.go).
 * AgentActions.tsx holds what every action's card shares.
 */

const text = (value: unknown) => (typeof value === "string" ? value : "");

/** The words of create_project; undefined for any other action. */
export function projectActionWords({ name, title, input }: AgentAction) {
  if (name !== "create_project") return undefined;
  const start = input.start === "clone" ? "clone" : input.start === "existing_folder" ? "folder" : "new";
  return {
    ask: t("agentAction.createProject.ask", { start }),
    accept: t("agentAction.createProject.accept", { start }),
    running: t("agentAction.createProject.running", { start, title }),
    failed: t("agentAction.createProject.failed", { title }),
    rejected: t("agentAction.createProject.rejected", { title }),
  };
}

/** What the project will be, in full: accepting covers exactly this. */
export function AskedProject({ title, input }: { title: string; input: Record<string, unknown> }): ReactNode {
  const clone = input.start === "clone";
  const facts: [string, ReactNode][] = [[t("agentAction.createProject.location"), <span className="mono">{text(input.folder)}</span>]];
  if (clone) {
    facts.push([t("agentAction.createProject.address"), <span className="mono">{text(input.url)}</span>]);
    if (text(input.branch)) facts.push([t("agentAction.createProject.branch"), <span className="mono">{text(input.branch)}</span>]);
    facts.push([
      t("cloneRepository.signIn.label"),
      text(input.connection)
        ? t("cloneRepository.signIn.connection", { name: text(input.connection) })
        : t("cloneRepository.signIn.git"),
    ]);
  }
  return (
    <div className="agent-file__shared-body">
      <p className="agent-file__shared-title">{text(input.name) || title}</p>
      {text(input.description) ? <p className="agent-action__description">{text(input.description)}</p> : null}
      <dl className="agent-action__input">
        {facts.map(([label, value]) => (
          <div key={label}>
            <dt>{label}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
      {input.unlinked === true ? <p className="agent-file__hint">{t("agentAction.createProject.unlinked")}</p> : null}
    </div>
  );
}

const POLL_MS = 1000;

/**
 * A clone under way: git's progress and Stop clone. The clone is the
 * server's, so leaving the page does not stop it, unlike New project's own.
 */
export function RunningClone({ job: id, running, onStop, onChanged }: {
  job: string;
  /** The line above the progress. */
  running: string;
  /** Stops it; absent for someone who may not. */
  onStop?: () => Promise<unknown>;
  /** Reads the thread again: the clone ended, or was stopped. */
  onChanged: () => void;
}): ReactNode {
  const [job, setJob] = useState<CloneJob | null>(null);
  const [stopping, setStopping] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const changed = useRef(onChanged);
  changed.current = onChanged;
  useEffect(() => {
    if (!id) return;
    const controller = new AbortController();
    let timer = 0;
    const poll = async () => {
      let over = false;
      try {
        const next = await getCloneJob(id, controller.signal);
        over = next.state !== "running";
        if (!over) setJob(next);
      } catch (failure) {
        // A refusal or a job the server no longer has is final; a dropped connection is not.
        over = failure instanceof ApiError && failure.status >= 400 && failure.status < 500;
      }
      if (controller.signal.aborted) return;
      if (over) changed.current();
      else timer = window.setTimeout(() => void poll(), POLL_MS);
    };
    void poll();
    return () => {
      controller.abort();
      window.clearTimeout(timer);
    };
  }, [id]);
  const stop = async (how: () => Promise<unknown>) => {
    setStopping(true);
    setError(null);
    try {
      await how();
      onChanged();
    } catch (failure) {
      // It ended first: the thread shows how.
      if (failure instanceof ApiError && failure.status === 409) onChanged();
      else setError(failure);
      setStopping(false);
    }
  };
  return (
    <div className="agent-action__clone">
      <p className="agent-filed__item">
        <span className="lamp" data-status="running" data-lit="true" aria-hidden="true" />
        <span className="agent-action__line">{running}</span>
        {onStop ? (
          <Button label={t("projectDialog.clone.stop")} size="sm" variant="secondary" isLoading={stopping} isDisabled={stopping} onClick={() => void stop(onStop)} />
        ) : null}
      </p>
      {job ? <CloneProgress job={job} /> : null}
      {error ? <p className="agent-action__error" role="alert"><ErrorText error={error} /></p> : null}
    </div>
  );
}

/** A project an agent created: a link to it in Work, and the way to its own agents when onSetUpAgents offers one. */
export function MadeProject({ project, unlinked, onSetUpAgents }: {
  project: NonNullable<AgentAction["project"]>;
  /** The thread's agent is someone else's and got no link to it. */
  unlinked: boolean;
  onSetUpAgents?: () => void;
}): ReactNode {
  const { projects, reload, select } = useProject();
  const known = projects.some((candidate) => candidate.id === project.id);
  const archived = project.access === "archived";
  // The list follows events a few seconds apart; the link needs it now.
  useEffect(() => {
    if (!known) void reload().catch(() => undefined);
  }, [known, reload]);
  const name = <span className="agent-filed__name">{project.name ?? project.id}</span>;
  const open = (event: MouseEvent) => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    select(project.id);
  };
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="folder" size={12} />
        <span className="agent-filed__main">
          {archived || !known ? (
            <span className="agent-filed__link" data-archived={archived ? "true" : undefined}>{name}</span>
          ) : (
            <Link to="/work" className="agent-filed__link" onClick={open} title={t("agentAction.createProject.open")}>{name}</Link>
          )}
        </span>
        <span className="agent-filed__state">
          {archived ? t("agentAction.createProject.archived") : t("agentAction.createProject.done")}
        </span>
      </p>
      {unlinked ? <p className="agent-file__hint">{t("agentAction.createProject.unlinked")}</p> : null}
      {onSetUpAgents && !archived ? (
        <p className="agent-action__next">
          <span>{t("agentAction.createProject.newAgent")}</span>
          <Button label={t("threadAgents.setUp")} size="sm" variant="secondary" onClick={onSetUpAgents} />
        </p>
      ) : null}
    </>
  );
}
