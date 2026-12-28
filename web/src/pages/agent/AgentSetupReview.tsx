import { useId, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { agentModelSummary } from "../../components/AgentModelFields";
import { Dialog } from "../../components/Dialog";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import { MAX_AGENT_PURPOSE } from "../../lib/agentSetup";
import { updateThreadAgentSetup, type ThreadAgentSetup, type ProposedAgent } from "../../lib/api";
import { TextInput } from "../../lib/astryx";
import { choicePatch } from "../../lib/chatChoice";
import { formatList } from "../../lib/format";
import { MAX_AGENT_INSTRUCTION_BYTES, MAX_AGENT_NAME } from "../../lib/threadAgents";
import { AutonomyFields, levelLabel } from "./AgentAutonomy";
import { setupProblemText } from "./AgentSetupProblem";
import { AgentModelDefault } from "./ChatModel";

/* The proposed agents of a project's setup (AgentSetup.tsx), and the form
   that changes one before it is created. */

/** A model the person cannot use, or not for free, became no preference. */
function droppedText({ dropped_model: model = "", dropped_reason: reason }: ProposedAgent): string {
  switch (reason) {
    case "per_turn":
      return t("agentSetup.dropped.perTurn", { model });
    case "blocked":
      return t("agentSetup.dropped.blocked", { model });
    default:
      return t("agentSetup.dropped.unavailable", { model });
  }
}

export function AgentReview({ agents, left, failures, disabled, onLeave, onEdit }: {
  agents: readonly ProposedAgent[];
  /** The ones not to create. */
  left: ReadonlySet<string>;
  /** Why the last approval did not create one. */
  failures: ReadonlyMap<string, string>;
  disabled: boolean;
  onLeave: (id: string, out: boolean) => void;
  onEdit: (id: string) => void;
}): ReactNode {
  return (
    <ul className="agent-setup__agents">
      {agents.map((agent) => {
        const failure = failures.get(agent.id);
        const model = agentModelSummary(agent.choice?.model, agent.choice?.effort);
        return (
          <li key={agent.id} className="agent-setup__agent" data-state={agent.state}>
            <div className="agent-setup__agent-head">
              {agent.state === "proposed" ? (
                <>
                  <CheckboxInput label={agent.name} value={!left.has(agent.id)} onChange={(on) => onLeave(agent.id, !on)} isDisabled={disabled} />
                  <Button label={t("common.edit")} aria-label={t("agentSetup.edit", { name: agent.name })} aria-haspopup="dialog" size="sm" variant="ghost" isDisabled={disabled} onClick={() => onEdit(agent.id)} />
                </>
              ) : (
                <>
                  <span className="agent-setup__made">
                    <Icon name={agent.state === "created" ? "check" : "trash"} size={13} />
                    {agent.name}
                  </span>
                  <span className="agent-setup__note">{t(agent.state === "created" ? "agentSetup.state.created" : "agentSetup.state.deleted")}</span>
                </>
              )}
            </div>
            {agent.purpose ? <p>{agent.purpose}</p> : null}
            {agent.reason ? <p className="agent-setup__reason">{t("agentSetup.reason", { reason: agent.reason })}</p> : null}
            <p className="agent-setup__note">
              {t("agentSetup.facts", { level: levelLabel(agent.autonomy), model: model || t("agentSetup.noModel") })}
            </p>
            {agent.dropped_model ? <p className="agent-setup__note">{droppedText(agent)}</p> : null}
            {failure ? <p className="agent-setup__failure" role="alert">{t("agentSetup.notCreated", { reason: failure })}</p> : null}
            {agent.instructions ? (
              <Collapsible
                chevronPosition="start"
                trigger={<span className="agent-setup__toggle">{t("threadAgents.instructions")}</span>}
                defaultIsOpen={false}
              >
                <p className="agent-setup__instructions">{agent.instructions}</p>
              </Collapsible>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}

/** What of the repository went with the proposal. */
export function FilesRead({ setup }: { setup: ThreadAgentSetup }): ReactNode {
  if (!setup.files.length && !setup.listed) return null;
  const files = setup.files.map((file) => (file.truncated ? t("agentSetup.files.start", { path: file.path }) : file.path));
  return (
    <p className="agent-setup__note">
      {files.length ? t("agentSetup.files", { files: formatList(files) }) : t("agentSetup.files.none")}{" "}
      {t("agentSetup.files.listed", { count: setup.listed })}
    </p>
  );
}

/** Changes one proposed agent. The server checks it as it will when it is created. */
export function ProposedAgentDialog({ projectId, revision, agent, onClose, onSaved }: {
  projectId: string;
  /** The proposal the agent is in. */
  revision: number;
  agent: ProposedAgent;
  onClose: () => void;
  onSaved: (setup: ThreadAgentSetup) => void;
}): ReactNode {
  const formId = useId();
  const [name, setName] = useState(agent.name);
  const [purpose, setPurpose] = useState(agent.purpose);
  const [instructions, setInstructions] = useState(agent.instructions);
  const [autonomy, setAutonomy] = useState(agent.autonomy);
  const [limits, setLimits] = useState(agent.limits);
  const [choice, setChoice] = useState(agent.choice);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The purpose becomes the first line of the instructions.
  const tooLong = new TextEncoder().encode(`${purpose.trim()}\n\n${instructions.trim()}`.trim()).length > MAX_AGENT_INSTRUCTION_BYTES;
  const invalid = !name.trim() || tooLong || [...purpose.trim()].length > MAX_AGENT_PURPOSE;
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy || invalid) return;
    setBusy(true);
    setError(null);
    try {
      onSaved(await updateThreadAgentSetup(projectId, {
        revision, agent: { id: agent.id, name, purpose, instructions, autonomy, limits, choice: choicePatch(choice) },
      }));
    } catch (failure) {
      setError(setupProblemText(failure));
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("agentSetup.edit", { name: agent.name })}
      description={t("agentSetup.edit.description")}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button label={busy ? t("common.saving") : t("common.save")} variant="primary" type="submit" form={formId} isDisabled={busy || invalid} />
        </>
      }
    >
      <form id={formId} onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={5}>
          <TextInput label={t("threadAgents.name")} value={name} onChange={setName} maxLength={MAX_AGENT_NAME} isDisabled={busy} hasAutoFocus />
          <TextArea
            label={t("agentSetup.purpose")}
            description={t("agentSetup.purpose.hint")}
            isOptional
            rows={2}
            maxLength={MAX_AGENT_PURPOSE}
            value={purpose}
            onChange={setPurpose}
            isDisabled={busy}
          />
          <TextArea
            label={t("threadAgents.instructions")}
            description={t("threadAgents.instructions.hint")}
            isOptional
            rows={6}
            value={instructions}
            onChange={setInstructions}
            isDisabled={busy}
            status={tooLong ? { type: "error", message: t("threadAgents.instructions.tooLong") } : undefined}
          />
          <AutonomyFields value={autonomy} onChange={setAutonomy} limits={limits} onLimitsChange={setLimits} projectIds={[projectId]} isDisabled={busy} />
          <AgentModelDefault agentId="" value={choice} onChange={setChoice} disabled={busy} />
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </form>
    </Dialog>
  );
}
