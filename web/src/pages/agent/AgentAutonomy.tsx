import { useId, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { Dialog } from "../../components/Dialog";
import { t } from "../../i18n";
import { errorMessage, updateBuiltinAgent, type AgentAutonomy, type AgentLimits, type BuiltinAgent } from "../../lib/api";
import { choicePatch, sameChoice } from "../../lib/chatChoice";
import { AUTONOMY_LEVELS } from "../../lib/threadAgents";
import { AgentActivityField } from "./AgentActivity";
import { LimitFields, PauseField } from "./AgentLimits";
import { AgentNotesField } from "./AgentNotes";
import { AutopilotRules } from "./AutopilotRules";
import { AgentModelDefault } from "./ChatModel";
import { ClosingFields, closingOf } from "./CloseTasks";

/* How far an agent goes in Work without asking. The server decides what each
   level allows (internal/orchestrator/thread_actions.go); this names it. */

export function levelLabel(level: AgentAutonomy): string {
  switch (level) {
    case "ask":
      return t("agentAutonomy.ask");
    case "autopilot":
      return t("agentAutonomy.autopilot");
    default:
      return t("agentAutonomy.manage");
  }
}

function levelHint(level: AgentAutonomy): string {
  switch (level) {
    case "ask":
      return t("agentAutonomy.ask.hint");
    case "autopilot":
      return t("agentAutonomy.autopilot.hint");
    default:
      return t("agentAutonomy.manage.hint");
  }
}

/** The level, and how much the agent may do by itself before it asks. */
export function AutonomyFields({
  value,
  onChange,
  limits,
  onLimitsChange,
  projectIds,
  isDisabled,
}: {
  value: AgentAutonomy;
  onChange: (level: AgentAutonomy) => void;
  limits: AgentLimits;
  onLimitsChange: (limits: AgentLimits) => void;
  /** The projects the agent is linked to; absent for the built-in Agent, which reaches them all. */
  projectIds?: readonly string[];
  isDisabled?: boolean;
}): ReactNode {
  return (
    <>
      <Selector
        label={t("agentAutonomy.label")}
        description={levelHint(value)}
        value={value}
        onChange={(next) => onChange(next as AgentAutonomy)}
        isDisabled={isDisabled}
        options={AUTONOMY_LEVELS.map((level) => ({ value: level, label: levelLabel(level) }))}
      />
      {value === "autopilot" ? <AutopilotRules projectIds={projectIds} /> : null}
      <LimitFields level={value} value={limits} onChange={onLimitsChange} isDisabled={isDisabled} />
    </>
  );
}

/** The built-in Agent's settings: its level and limits, what its chats start on, its notes and what it did, for this person alone. */
export function BuiltinAgentDialog({
  builtin,
  onClose,
  onSaved,
}: {
  builtin: BuiltinAgent;
  onClose: () => void;
  onSaved: (builtin: BuiltinAgent) => void;
}): ReactNode {
  const formId = useId();
  const [autonomy, setAutonomy] = useState(builtin.autonomy);
  const [limits, setLimits] = useState(builtin.limits);
  const [closes, setCloses] = useState(closingOf(builtin));
  const [choice, setChoice] = useState(builtin.choice);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      onSaved(await updateBuiltinAgent({ autonomy, limits, ...closes, ...(sameChoice(choice, builtin.choice) ? {} : { choice: choicePatch(choice) }) }));
    } catch (failure) {
      setError(errorMessage(failure));
      setBusy(false);
    }
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("threadAgents.general")}
      description={t("agentAutonomy.builtin.description")}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button label={busy ? t("common.saving") : t("common.save")} variant="primary" type="submit" form={formId} isDisabled={busy} />
        </>
      }
    >
      <form id={formId} onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={5}>
          <PauseField agentId="" paused={builtin.paused} writable />
          <AutonomyFields value={autonomy} onChange={setAutonomy} limits={limits} onLimitsChange={setLimits} isDisabled={busy} />
          <ClosingFields value={closes} onChange={setCloses} isDisabled={busy} />
          <AgentModelDefault agentId="" value={choice} onChange={setChoice} disabled={busy} />
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </form>
      <AgentActivityField agent={{ id: "", name: t("threadAgents.general") }} writable onLeave={onClose} />
      <AgentNotesField agent={{ id: "", name: t("threadAgents.general"), linked: "all" }} writable onLeave={onClose} />
    </Dialog>
  );
}
