import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { useEffect, useRef, useState, type FormEvent, type ReactNode, type RefObject } from "react";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { getPlaceOptions, type PlaceOptions, type ProjectPlace, type SandboxState } from "../lib/api";
import { PlainButton } from "../lib/astryx";
import { stateText } from "../lib/sandboxMove";
import { ErrorText } from "./ErrorText";
import { CheckCard } from "./HealthPanel";

/** What the host means at a place: its account, and whether a container holds tasks there too. */
function hostText(options: PlaceOptions | null, remote: boolean): string {
  const where = remote ? "runner" : "server";
  if (options?.containers) return t("runsIn.host.container", { where });
  if (options?.agent_user) return t("runsIn.host.agentUser", { user: options.agent_user });
  return t("runsIn.host.description", { where });
}

/** Brings a choice that is missing into view and gives it the focus. */
export function focusRunsIn(field: RefObject<HTMLElement | null>): void {
  window.setTimeout(() => {
    const radio = field.current?.querySelector<HTMLElement>('input[type="radio"]:not(:disabled):not([aria-disabled="true"])');
    radio?.focus({ preventScroll: true });
    field.current?.scrollIntoView({ block: "nearest" });
  }, 0);
}

/**
 * Where the tasks of a new project run: in the sandbox or on the host. Nothing
 * is chosen beforehand. Where the sandbox cannot start it cannot be chosen, and
 * the finding says why and how to solve it; one that Delta Agent cannot be sure
 * of (a runner that is away) can.
 */
export function RunsInField({ value, onChange, place, missing = false, disabled = false, fieldRef }: {
  value: SandboxState | "";
  onChange: (next: SandboxState | "") => void;
  /** The runner or pool of the project; this machine without one. */
  place?: ProjectPlace;
  /** Somebody tried to go on without a choice. */
  missing?: boolean;
  disabled?: boolean;
  fieldRef?: RefObject<HTMLDivElement | null>;
}): ReactNode {
  const own = useRef<HTMLDivElement>(null);
  const field = fieldRef ?? own;
  const [refused, setRefused] = useState(false);
  // In a form the browser stops the submit first. Its bubble covers the button
  // and says less than the field does, so the field answers instead.
  const onInvalid = (event: FormEvent) => {
    event.preventDefault();
    setRefused(true);
    const first = (event.target as HTMLInputElement).form?.querySelector("input:invalid, textarea:invalid, select:invalid");
    if (first && field.current?.contains(first)) focusRunsIn(field);
  };
  const key = JSON.stringify([place?.runner_id ?? "", Boolean(place?.runner_pool), place?.runner_labels ?? []]);
  const found = useApi((signal) => getPlaceOptions(place ?? {}, signal), [key], { scope: key });
  const options = found.data;
  const remote = Boolean(place?.runner_id || place?.runner_pool);
  const blocked = Boolean(options?.blocked);
  const change = useRef(onChange);
  change.current = onChange;
  // Another machine, where the sandbox cannot start: the choice is open again.
  useEffect(() => {
    if (blocked && value === "sandbox") change.current("");
  }, [blocked, value]);
  const engine = options?.engine;
  return (
    <div className="runs-in" ref={field} onInvalidCapture={onInvalid}>
      <RadioList
        label={t("runsIn.label")}
        description={t("runsIn.description")}
        value={value}
        onChange={(next) => onChange(next as SandboxState)}
        isRequired
        isDisabled={disabled}
        status={(missing || refused) && !value ? { type: "error", message: t("runsIn.missing") } : undefined}
      >
        <RadioListItem
          value="sandbox"
          align="first-line"
          label={stateText("sandbox")}
          description={t("runsIn.sandbox.description")}
          isDisabled={blocked}
        />
        <RadioListItem value="host" align="first-line" label={stateText("host")} description={hostText(options, remote)} />
      </RadioList>
      <div className="runs-in__finding" aria-live="polite">
        {found.error ? (
          <p className="form-hint">
            {t("runsIn.unknown")} <ErrorText error={found.error} />{" "}
            <PlainButton label={t("common.retry")} className="link-button" onClick={found.refresh} />
          </p>
        ) : engine && (blocked || engine.status === "warn") ? (
          <>
            <p className="form-hint">{blocked ? t("runsIn.blocked") : t("runsIn.unsure")}</p>
            {/* As it is, without the fixes the server would carry out: those are in Settings. */}
            <CheckCard
              check={engine.fix ? { ...engine, fix: { ...engine.fix, action: undefined } } : engine}
              busy={false}
              running={false}
              onFix={() => undefined}
              compact
            />
            <PlainButton label={t("health.action.check")} className="link-button" onClick={found.refresh} />
          </>
        ) : null}
      </div>
    </div>
  );
}
