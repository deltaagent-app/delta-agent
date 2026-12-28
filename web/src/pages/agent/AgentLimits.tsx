import { createContext, useContext, useId, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { NumberInput } from "@astryxdesign/core/NumberInput";
import { Switch } from "@astryxdesign/core/Switch";
import { Icon } from "../../components/Icon";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import { BUILTIN_AGENT, errorMessage, pauseThreadAgent, type AgentAutonomy, type AgentLimitDefaults, type AgentLimits } from "../../lib/api";
import { formatCost } from "../../lib/format";
import { LIMIT_MAX, withLimit, withTurnsUnlimited, type NumberLimit } from "../../lib/threadAgents";

/*
 * How much an agent may do by itself for this person, and the way to stop it
 * at once. The server counts and holds the limits, when an action runs
 * (internal/orchestrator/thread_agent_limits.go); this shows and sets them.
 */

interface AgentControls {
  /** What a limit that is not set means, by level; absent until the list of agents is read. */
  defaults?: AgentLimitDefaults;
  /** An agent was paused or resumed here; "" is the built-in one. */
  onPaused: (agentId: string, paused: boolean) => void;
  /** The settings were opened for the limit on automatic turns: it takes the focus. */
  atTurns?: boolean;
}

export const AgentControlsContext = createContext<AgentControls>({ onPaused: () => {} });

/** The limits that go with a level, each with the number that holds now. */
export function LimitFields({ level, value, onChange, isDisabled }: {
  level: AgentAutonomy;
  value: AgentLimits;
  onChange: (limits: AgentLimits) => void;
  isDisabled?: boolean;
}): ReactNode {
  const titleId = useId();
  const section = useRef<HTMLElement>(null);
  const controls = useContext(AgentControlsContext);
  const defaults = controls.defaults?.[level];
  if (!defaults) return null;
  const field = (key: NumberLimit, label: string, description: string) => ({
    label, description, min: 0, max: LIMIT_MAX[key], isDisabled, isIntegerOnly: true,
    value: value[key] ?? defaults[key],
    onChange: (next: number) => onChange(withLimit(value, defaults, key, next)),
  });
  const cents = value.spend_per_day_cents ?? defaults.spend_per_day_cents;
  return (
    <section ref={section} tabIndex={-1} className="agent-agents__links agent-limits__section" aria-labelledby={titleId}>
      <h3 className="agent-agents__label" id={titleId}>{t("agentLimits.title")}</h3>
      <p className="agent-agents__hint">{t("agentLimits.hint")}</p>
      <div className="field-row agent-limits">
        <NumberInput {...field("tasks_before_asking", t("agentLimits.open"), t("agentLimits.open.hint"))} />
        <NumberInput {...field("tasks_per_day", t("agentLimits.tasks"), t("agentLimits.tasks.hint"))} />
        <NumberInput
          {...field("spend_per_day_cents", t("agentLimits.spend"), t("agentLimits.spend.hint"))}
          isIntegerOnly={false}
          max={Math.floor(LIMIT_MAX.spend_per_day_cents / 100)}
          value={cents / 100}
          formatValue={formatCost}
          onChange={(dollars) => onChange(withLimit(value, defaults, "spend_per_day_cents", Math.round(dollars * 100)))}
        />
        <NumberInput {...field("kept_free_percent", t("agentLimits.kept"), t("agentLimits.kept.hint"))} units="%" />
      </div>
      <div
        className="agent-limits__turns"
        role="group"
        aria-label={t("agentLimits.turns")}
        tabIndex={-1}
        data-autofocus={controls.atTurns || undefined}
      >
        <NumberInput
          {...field("turns_per_day", t("agentLimits.turns"), t("agentLimits.turns.hint"))}
          isDisabled={isDisabled || value.turns_unlimited}
        />
        <Switch
          label={t("agentLimits.unlimited")}
          description={value.turns_unlimited ? t("agentLimits.unlimited.on") : t("agentLimits.unlimited.hint")}
          value={Boolean(value.turns_unlimited)}
          onChange={(on) => onChange(withTurnsUnlimited(value, on))}
          isDisabled={isDisabled}
          width="100%"
        />
      </div>
      {Object.keys(value).length && !isDisabled ? (
        <div>
          <Button
            label={t("agentLimits.reset")}
            size="sm"
            variant="ghost"
            onClick={() => {
              onChange({});
              section.current?.focus(); // the button goes with what it reset
            }}
          />
        </div>
      ) : null}
    </section>
  );
}

/** Pauses or resumes an agent for this person; "" is the built-in one. */
export function usePauseAgent(agentId: string) {
  const { onPaused } = useContext(AgentControlsContext);
  const [busy, setBusy] = useState(false);
  const pause = async (on: boolean) => {
    if (busy) return;
    setBusy(true);
    try {
      onPaused(agentId, (await pauseThreadAgent(agentId || BUILTIN_AGENT, on)).paused);
    } catch (failure) {
      toast.error(errorMessage(failure));
    }
    setBusy(false);
  };
  return { busy, pause };
}

/** At the top of an agent's settings: holds at once, without saving the form. */
export function PauseField({ agentId, paused, writable }: { agentId: string; paused?: boolean; writable: boolean }): ReactNode {
  const { busy, pause } = usePauseAgent(agentId);
  if (!paused && !writable) return null;
  return (
    <div className="agent-notice agent-pause" data-tone={paused ? "paused" : undefined}>
      {paused ? <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" /> : null}
      <p className="agent-notice__text" role="status">{paused ? t("agentPause.on") : t("agentPause.off")}</p>
      {writable ? (
        <span className="agent-notice__actions">
          <Button
            label={paused ? t("agentPause.resume") : t("agentPause.pause")}
            size="sm"
            variant="secondary"
            icon={<Icon name={paused ? "play" : "pause"} size={13} />}
            isLoading={busy}
            onClick={() => void pause(!paused)}
          />
        </span>
      ) : null}
    </div>
  );
}

/** Above the composer of a chat with an agent the person paused; it goes once they resume it. */
export function PausedNotice({ agentId, name, onResumed }: { agentId: string; name: string; onResumed: () => void }): ReactNode {
  const { busy, pause } = usePauseAgent(agentId);
  return (
    <div className="agent-notice" data-tone="paused" role="status">
      <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
      <p className="agent-notice__text">{t("agentPause.chat", { name })}</p>
      <span className="agent-notice__actions">
        <Button
          label={t("agentPause.resume")}
          size="sm"
          variant="secondary"
          icon={<Icon name="play" size={13} />}
          isLoading={busy}
          onClick={() => void pause(false).then(onResumed)}
        />
      </span>
    </div>
  );
}
