import { useId, useState, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { Dialog } from "../../components/Dialog";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { t } from "../../i18n";
import { BUILTIN_AGENT, errorMessage, getAgentActivity, type AgentActivity, type AgentActivityEntry } from "../../lib/api";
import { formatDateTime } from "../../lib/format";
import { threadHref } from "../../lib/modes";
import { Link } from "../../lib/router";
import { actionWords, SettledAction } from "./AgentActions";

/*
 * What an agent did in Work for this person and what it wanted to do, over
 * all their threads with it. It is no record of its own: the server reads the
 * actions of the threads (internal/orchestrator/thread_agent_activity.go), so
 * a line goes when its thread does.
 */

/** Whose activity a view is about; "" is the built-in Agent. */
interface ActivityOf {
  id: string;
  name: string;
}

/** Who let it happen, and why the agent asked. */
function approvalText({ state, approval, limit, sensitive, decided_at, decided_by }: AgentActivityEntry): string {
  if (!approval) return t("agentActivity.byItself");
  return [
    t("agentActivity.decision", { state }),
    decided_at ? t("agentActivity.decidedAt", { time: formatDateTime(decided_at), named: decided_by ? "yes" : "no", name: decided_by ?? "" }) : "",
    t("agentActivity.asked", { reason: approval }),
    limit && limit !== approval ? t("agentActivity.asked", { reason: limit }) : "",
    sensitive && approval !== "sensitive" ? t("agentActivity.asked", { reason: "sensitive" }) : "",
  ].filter(Boolean).join(" · ");
}

function Entry({ entry, writable, onChanged, onLeave }: {
  entry: AgentActivityEntry;
  writable: boolean;
  onChanged: () => void;
  onLeave: () => void;
}): ReactNode {
  const { state, hidden } = entry;
  // A note says itself what became of it.
  const stays = state === "done" && !hidden && !entry.can_undo && !entry.undone_at && entry.name !== "save_note";
  return (
    <li className="agent-activity__entry">
      <p className="agent-activity__head">
        <span className="agent-activity__kind">{t("agentActivity.kind", { action: entry.name })}</span>
        <time dateTime={entry.created_at}>{formatDateTime(entry.created_at)}</time>
      </p>
      {hidden ? (
        <p className="agent-action__line">{t("agentActivity.hidden", { access: entry.project?.access ?? "" })}</p>
      ) : state === "waiting" ? (
        <p className="agent-filed__item">
          <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
          <span className="agent-action__line">{actionWords(entry).ask} {entry.title}</span>
        </p>
      ) : (
        <SettledAction threadId={entry.thread_id} action={entry} writable={writable} onChanged={onChanged} />
      )}
      {entry.automatic ? <p className="agent-activity__why">{t("agentActivity.why.automatic")}</p> : null}
      {entry.why ? <p className="agent-activity__why">{t(entry.scheduled ? "agentActivity.why.scheduled" : "agentActivity.why", { text: entry.why })}</p> : null}
      <p className="agent-activity__meta">
        <span>{approvalText(entry)}</span>
        <Link to={threadHref(entry.thread_id)} onClick={onLeave}>{t("agentNotes.thread")}</Link>
      </p>
      {stays ? <p className="agent-activity__meta">{t("agentActivity.noUndo", { action: entry.name })}</p> : null}
    </li>
  );
}

/** Reads the first pages again as one, so what is shown never has a gap. */
async function readPages(agent: string, project: string, pages: number, signal: AbortSignal): Promise<AgentActivity> {
  const read = (before?: string) => getAgentActivity(agent, { ...(project ? { project } : {}), before }, signal);
  let all = await read();
  for (let page = 1; page < pages && all.next; page++) {
    const older = await read(all.next);
    all = { ...older, entries: [...all.entries, ...older.entries] };
  }
  return all;
}

export function ActivityDialog({ agent, writable, onClose, onLeave = onClose }: {
  agent: ActivityOf;
  writable: boolean;
  onClose: () => void;
  /** Opens a thread instead: also closes the dialog this one was opened from. */
  onLeave?: () => void;
}): ReactNode {
  const headId = useId();
  const key = agent.id || BUILTIN_AGENT;
  const [project, setProject] = useState("");
  const [pages, setPages] = useState(1);
  const changed = useEventRefresh((event) => event.type === "thread.updated", 500, 2_000);
  const { data, error, refresh, refreshing } = useApi((signal) => readPages(key, project, pages, signal), [key, project, pages, changed]);
  const entries = data?.entries ?? [];
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("agentActivity.title", { name: agent.name })}
      description={t("agentActivity.description")}
      footer={<Button label={t("common.close")} variant="ghost" onClick={onClose} />}
    >
      <VStack gap={4}>
        {data?.projects.length || project ? (
          <Selector
            label={t("agentActivity.project")}
            value={project}
            onChange={(next) => {
              setProject(next);
              setPages(1);
            }}
            options={[
              { value: "", label: t("agentActivity.project.all") },
              ...(data?.projects ?? []).map(({ id, name }) => ({ value: id, label: name ?? id })),
            ]}
          />
        ) : null}
        {error ? <Banner status="error" title={errorMessage(error)} endContent={<Button label={t("common.retry")} size="sm" variant="secondary" onClick={refresh} />} /> : null}
        {data ? (
          <section aria-labelledby={headId} aria-busy={refreshing}>
            <h3 className="sr-only" id={headId}>{t("agentActivity.list")}</h3>
            {entries.length ? (
              <ul className="agent-activity">
                {entries.map((entry) => (
                  <Entry key={entry.id} entry={entry} writable={writable} onChanged={refresh} onLeave={onLeave} />
                ))}
              </ul>
            ) : (
              <p className="agent-agents__hint">{project ? t("agentActivity.empty.project") : t("agentActivity.empty")}</p>
            )}
            {data.next ? (
              <Button label={t("agentActivity.older")} size="sm" variant="ghost" isLoading={refreshing} onClick={() => setPages((held) => held + 1)} />
            ) : null}
          </section>
        ) : error ? null : <p className="agent-agents__hint">{t("common.loading")}</p>}
      </VStack>
    </Dialog>
  );
}

/** The way to the activity from an agent's own settings. */
export function AgentActivityField({ agent: { id, name }, writable, onLeave }: { agent: ActivityOf; writable: boolean; onLeave: () => void }): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <>
      <div className="agent-agents__links agent-notes__field">
        <h3 className="agent-agents__label">{t("agentActivity.list")}</h3>
        <p className="agent-agents__hint">{t("agentActivity.field.hint")}</p>
        <div>
          <Button label={t("agentActivity.open")} size="sm" variant="secondary" aria-haspopup="dialog" onClick={() => setOpen(true)} />
        </div>
      </div>
      {open ? <ActivityDialog agent={{ id, name }} writable={writable} onClose={() => setOpen(false)} onLeave={onLeave} /> : null}
    </>
  );
}
