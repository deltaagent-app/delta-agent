import { useEffect, useId, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { Dialog } from "../../components/Dialog";
import { t } from "../../i18n";
import { errorMessage, setThreadAgentLevel, type AgentOff, type AgentThread, type ThreadAgent } from "../../lib/api";
import { formatList } from "../../lib/format";
import { AgentActivityField } from "./AgentActivity";
import { AutonomyFields } from "./AgentAutonomy";
import { PauseField } from "./AgentLimits";
import { AgentNotesField, useThreadNotes } from "./AgentNotes";
import { SharedModelDefault } from "./ChatModel";
import { projectLabel } from "./ThreadAgents";

/* Agents that somebody else shares: what a person sees of one, how far it
   goes for them, and what a thread says once its agent is out of reach. Who
   may use an agent is the server's to decide
   (internal/orchestrator/thread_agent_access.go). */

/** Why a thread is read-only. */
export function agentOffText(thread: Pick<AgentThread, "agent_name">, off: AgentOff): string {
  const name = thread.agent_name || t("threadAgents.off.unnamed");
  switch (off) {
    case "not_shared":
      return t("threadAgents.off.notShared", { name });
    case "no_access":
      return t("threadAgents.off.noAccess", { name });
    case "owner_off":
      return t("threadAgents.off.ownerOff", { name });
    default:
      return t("threadAgents.off.deleted", { name });
  }
}

/** Stands where the composer was in a thread whose agent is out of reach. */
export function AgentOffNotice({ thread, off, writable, onDelete }: {
  thread: AgentThread;
  off: AgentOff;
  writable: boolean;
  /** Asks whether to delete the thread. */
  onDelete: () => void;
}): ReactNode {
  const notes = useThreadNotes();
  return (
    <div className="agent-notice" data-tone="stopped" role="status">
      <span className="lamp" data-status="stopped" aria-hidden="true" />
      <p className="agent-notice__text">{agentOffText(thread, off)}</p>
      <span className="agent-notice__actions">
        {/* A deleted agent took its notes along. */}
        {notes && off !== "deleted" ? <Button label={t("agentNotes.open")} size="sm" variant="secondary" aria-haspopup="dialog" onClick={notes.open} /> : null}
        {writable ? <Button label={t("agentChat.delete")} size="sm" variant="secondary" aria-haspopup="dialog" onClick={onDelete} /> : null}
      </span>
    </div>
  );
}

/** What changed in words: the text, and what that did to the person's level. */
function changedText(agent: ThreadAgent): string {
  return agent.autopilot_ended
    ? t("threadAgents.changed.autopilot", { name: agent.name })
    : t("threadAgents.changed.text", { name: agent.name });
}

/** In a chat with someone else's agent, until the person has seen its new instructions. */
export function InstructionsNotice({ agent, onRead }: { agent: ThreadAgent; onRead: (agent: ThreadAgent) => void }): ReactNode {
  if (!agent.owner || !agent.instructions_changed) return null;
  return (
    <div className="agent-notice agent-links-notice" data-tone="paused" role="status">
      <p className="agent-notice__text">{changedText(agent)}</p>
      <span className="agent-notice__actions">
        <Button label={t("threadAgents.changed.read")} size="sm" variant="secondary" aria-haspopup="dialog" onClick={() => onRead(agent)} />
      </span>
    </div>
  );
}

/** Someone else's agent: all a person sees of it, and their own level, limits and pause for it. */
export function SharedAgentDialog({ agent, writable, onClose, onSaved, onStale }: {
  agent: ThreadAgent;
  writable: boolean;
  onClose: () => void;
  onSaved: (agent: ThreadAgent) => void;
  /** The instructions changed while the dialog was open. */
  onStale: () => void;
}): ReactNode {
  const formId = useId();
  const [autonomy, setAutonomy] = useState(agent.autonomy);
  const [limits, setLimits] = useState(agent.limits);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // A level is chosen for the text on screen: other text starts it over.
  useEffect(() => setAutonomy(agent.autonomy), [agent.autonomy, agent.instructions_version]);
  const save = async (level: Partial<Pick<ThreadAgent, "autonomy" | "limits">>, done: (saved: ThreadAgent) => void) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      done(await setThreadAgentLevel(agent.id, { ...level, instructions_version: agent.instructions_version }));
    } catch (failure) {
      setError(errorMessage(failure));
      onStale();
    }
    setBusy(false);
  };
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void save({ autonomy, limits }, (saved) => {
      onSaved(saved);
      onClose();
    });
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title={agent.name}
      description={t("threadAgents.shared.description", { owner: agent.owner ?? "" })}
      footer={writable ? (
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button label={busy ? t("common.saving") : t("common.save")} variant="primary" type="submit" form={formId} isDisabled={busy} />
        </>
      ) : <Button label={t("common.close")} variant="ghost" onClick={onClose} />}
    >
      <form id={formId} onSubmit={submit} noValidate>
        <VStack gap={5}>
          <PauseField agentId={agent.id} paused={agent.paused} writable={writable} />
          {agent.instructions_changed ? (
            <Banner
              status="warning"
              title={changedText(agent)}
              endContent={writable ? (
                <Button label={t("threadAgents.changed.seen")} size="sm" variant="secondary" isDisabled={busy} onClick={() => void save({}, onSaved)} />
              ) : undefined}
            />
          ) : null}
          <div className="agent-agents__links">
            <h3 className="agent-agents__label">{t("threadAgents.instructions")}</h3>
            {agent.instructions
              // Focusable, so the keyboard scrolls a long text.
              ? <p className="agent-agents__instructions" tabIndex={0} role="group" aria-label={t("threadAgents.instructions")}>{agent.instructions}</p>
              : <p>{t("threadAgents.shared.noInstructions")}</p>}
          </div>
          <div className="agent-agents__links">
            <h3 className="agent-agents__label">{t("threadAgents.shared.projects")}</h3>
            <p>{formatList(agent.projects.map(projectLabel), { type: "conjunction" })}</p>
            <p className="agent-agents__hint">{t("threadAgents.shared.projects.hint")}</p>
          </div>
          <AutonomyFields value={autonomy} onChange={setAutonomy} limits={limits} onLimitsChange={setLimits} projectIds={agent.projects.map(({ id }) => id)} isDisabled={busy || !writable} />
          <p className="agent-agents__hint">{t("threadAgents.shared.level.hint")}</p>
          <SharedModelDefault agent={agent} />
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </form>
      <AgentActivityField agent={agent} writable={writable} onLeave={onClose} />
      <AgentNotesField agent={{ id: agent.id, name: agent.name, linked: agent.projects.map(({ id }) => id) }} writable={writable} onLeave={onClose} />
    </Dialog>
  );
}
