import { PlainButton } from "../lib/astryx";
import { Switch } from "@astryxdesign/core/Switch";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { useEffect, useId, useState, type ReactNode } from "react";
import {
  errorMessage,
  resetSettings,
  runtimeName,
  updateSettings,
  type EditableSettingKey,
  type QuietHours,
  type RuntimeBackend,
  type Settings,
  type SettingSource,
  type SettingsPatch,
  type SettingValue,
  type TimelineEvent,
  type WebhookDestination,
} from "../lib/api";
import { formatDateTime, formatList, formatNumber, formatRelative, scheduleWeekdaysLabel } from "../lib/format";
import { t, tRich } from "../i18n";
import { pauseSourcePhrase } from "../lib/pause";
import { accessChangeText, isAccessAction } from "../pages/agent/AccessActions";
import { toast } from "../hooks/useToasts";
import { ConfirmDialog } from "./ConfirmDialog";
import { BackUpNowInline } from "./DataSettings";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";

/*
 * The live-editable part of Settings. Each control writes one override on
 * top of config.toml through PATCH /api/settings and says where its value
 * comes from; a reset drops the override. None of this needs a restart.
 */

/** The display name of a live setting; an unknown key names itself. */
export function settingLabel(key: string): string {
  switch (key) {
    case "queue.max_concurrent":
      return t("liveSettings.setting.maxConcurrent");
    case "queue.max_per_repo":
      return t("liveSettings.setting.maxPerRepo");
    case "git.worktrees":
      return t("liveSettings.setting.worktrees");
    case "network.offline":
      return t("liveSettings.network.offline");
    case "pricing.refresh":
      return t("liveSettings.network.prices");
    case "updates.check":
      return t("liveSettings.setting.updatesCheck");
    case "ui.notifications":
      return t("liveSettings.setting.notifications");
    case "storage.retention_days":
      return t("liveSettings.setting.retention");
    case "storage.trim_tool_output_days":
      return t("liveSettings.setting.trimOutput");
    case "runtime.backend":
      return t("liveSettings.setting.runtimeBackend");
    case "agents.allowed":
      return t("liveSettings.setting.agents");
    case "agents.other_models":
      return t("otherModels.title");
    case "notifications.webhooks":
      return t("liveSettings.setting.webhooks");
    case "notifications.quiet_hours":
      return t("liveSettings.setting.quietHours");
    case "notifications.public_url":
      return t("liveSettings.setting.publicUrl");
    case "auth.require":
      return t("liveSettings.setting.authRequire");
    case "auth.oidc":
      return t("liveSettings.setting.authOidc");
    case "voice":
      return t("liveSettings.setting.voice");
    default:
      return key;
  }
}

/** "on" or "off" as a value shown in a sentence or a button. */
function onOff(on: boolean): string {
  return on ? t("liveSettings.state.on") : t("liveSettings.state.off");
}

/** Quiet hours in a few words: "22:00–07:00, all day Sun (Europe/Amsterdam)". */
export function quietHoursBrief(value: unknown): string {
  const q = (value ?? {}) as Partial<QuietHours>;
  if (!q.enabled) return t("liveSettings.quiet.off");
  const parts: string[] = [];
  if (q.start && q.end) parts.push(t("liveSettings.quiet.range", { start: q.start, end: q.end }));
  if (q.all_day?.length) {
    parts.push(t("liveSettings.quiet.allDay", { days: scheduleWeekdaysLabel(q.all_day) }));
  }
  const brief = formatList(parts, { type: "unit", style: "long" }) || t("liveSettings.quiet.on");
  return q.timezone ? t("liveSettings.quiet.withZone", { brief, zone: q.timezone }) : brief;
}

/** Where a value comes from. Never a lamp colour: a source is not a state. */
export function SettingSourceTag({
  source,
  updatedAt,
}: {
  source: SettingSource;
  updatedAt?: string;
}): ReactNode {
  const override = source === "override";
  return (
    <span
      className="setting-source"
      data-source={source}
      title={
        override
          ? t("liveSettings.source.changedTitle", {
              hasDate: updatedAt ? "yes" : "no",
              date: updatedAt ? formatDateTime(updatedAt) : "",
            })
          : t("liveSettings.source.fileTitle")
      }
    >
      {override ? t("liveSettings.source.changed") : t("liveSettings.source.file")}
    </span>
  );
}

/** Marks a read-only value the server reads only at start-up. */
export function RestartTag(): ReactNode {
  return (
    <span className="restart-tag" title={t("liveSettings.restart.hint")}>
      {t("liveSettings.restart.label")}
    </span>
  );
}

export type Apply = (patch: SettingsPatch, label: string) => Promise<string | null>;
export type Reset = (keys: string[], label: string) => Promise<string | null>;

/** PATCH and reset plumbing shared by the runtime rows and the destinations. */
export function useSettingsWriter(onSettings: (settings: Settings) => void): {
  busy: string | null;
  apply: (key: string, patch: SettingsPatch, label: string) => Promise<string | null>;
  reset: (key: string, keys: string[], label: string) => Promise<string | null>;
} {
  const [busy, setBusy] = useState<string | null>(null);
  const run = async (key: string, write: () => Promise<Settings>, label: string) => {
    if (busy) return t("liveSettings.error.busy");
    setBusy(key);
    try {
      onSettings(await write());
      toast.success(label);
      return null;
    } catch (error) {
      return errorMessage(error);
    } finally {
      setBusy(null);
    }
  };
  return {
    busy,
    apply: (key, patch, label) => run(key, () => updateSettings(patch), label),
    reset: (key, keys, label) => run(key, () => resetSettings(keys), label),
  };
}

/** The Runtime panel's editable rows: queue limits, worktrees, alerts, retention, the tool output trim. */
export function RuntimeSettingsRows({
  settings,
  onSettings,
}: {
  settings: Settings;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const writer = useSettingsWriter(onSettings);
  const editable = settings.editable;
  const [retentionConfirm, setRetentionConfirm] = useState<{
    days: number;
    reset: boolean;
  } | null>(null);
  const [retentionError, setRetentionError] = useState<string | null>(null);
  const [trimConfirm, setTrimConfirm] = useState<{ days: number; reset: boolean } | null>(null);
  const [trimError, setTrimError] = useState<string | null>(null);

  if (!editable) return null;

  const apply: Apply = (patch, label) =>
    writer.apply(Object.keys(patch)[0] ?? "patch", patch, label);
  const reset: Reset = (keys, label) => writer.reset(keys[0] ?? "reset", keys, label);

  const offline = editable["network.offline"];
  const prices = editable["pricing.refresh"];
  const retention = editable["storage.retention_days"];
  /* Turning retention on or shortening it deletes tasks now: ask first. */
  const deletesMore = (days: number) =>
    days > 0 && (retention.value === 0 || days < retention.value);

  const confirmRetention = async () => {
    if (!retentionConfirm) return;
    const { days, reset: isReset } = retentionConfirm;
    const error = isReset
      ? await reset(["storage.retention_days"], t("liveSettings.retention.toastReset", { days }))
      : await apply({ "storage.retention_days": days }, t("liveSettings.retention.toastNow", { days }));
    if (error) {
      setRetentionError(error);
      return;
    }
    setRetentionConfirm(null);
    setRetentionError(null);
  };

  // Older servers have no trim setting.
  const trim = editable["storage.trim_tool_output_days"];
  /* Turning the trim on or shortening it cuts stored output now: ask first. */
  const trimsMore = (days: number) =>
    trim !== undefined && days > 0 && (trim.value === 0 || days < trim.value);

  const confirmTrim = async () => {
    if (!trimConfirm) return;
    const { days, reset: isReset } = trimConfirm;
    const error = isReset
      ? await reset(["storage.trim_tool_output_days"], t("liveSettings.trim.toastReset", { days }))
      : await apply({ "storage.trim_tool_output_days": days }, t("liveSettings.trim.toastNow", { days }));
    if (error) {
      setTrimError(error);
      return;
    }
    setTrimConfirm(null);
    setTrimError(null);
  };

  return (
    <>
      <NumberSettingRow
        settingKey="queue.max_concurrent"
        label={t("liveSettings.row.activeRuns")}
        unit={t("liveSettings.row.activeRunsUnit")}
        min={1}
        value={editable["queue.max_concurrent"]}
        busy={writer.busy}
        apply={apply}
        reset={reset}
      />
      <NumberSettingRow
        settingKey="queue.max_per_repo"
        label={t("liveSettings.row.perRepo")}
        unit={t("liveSettings.row.perRepoUnit")}
        min={1}
        value={editable["queue.max_per_repo"]}
        busy={writer.busy}
        apply={apply}
        reset={reset}
      />
      <SwitchSettingRow
        settingKey="git.worktrees"
        label={t("liveSettings.row.worktrees")}
        hint={t("liveSettings.row.worktreesHint")}
        value={editable["git.worktrees"]}
        busy={writer.busy}
        apply={apply}
        reset={reset}
      />
      <SwitchSettingRow
        settingKey="ui.notifications"
        label={t("liveSettings.row.alerts")}
        hint={t("liveSettings.row.alertsHint")}
        value={editable["ui.notifications"]}
        busy={writer.busy}
        apply={apply}
        reset={reset}
      />
      {offline && (
        <SwitchSettingRow
          settingKey="network.offline"
          label={t("liveSettings.network.offline")}
          hint={offline.file_value ? t("liveSettings.network.locked") : t("liveSettings.network.hint")}
          value={offline}
          busy={writer.busy}
          disabled={offline.file_value}
          apply={apply}
          reset={reset}
        />
      )}
      {prices && (
        <SwitchSettingRow
          settingKey="pricing.refresh"
          label={t("liveSettings.network.prices")}
          hint={offline?.value ? t("liveSettings.network.cached") : t("liveSettings.network.pricesHint")}
          value={prices}
          busy={writer.busy}
          disabled={offline?.value}
          apply={apply}
          reset={reset}
        />
      )}
      <NumberSettingRow
        settingKey="storage.retention_days"
        label={t("liveSettings.row.retention")}
        unit={t("liveSettings.row.retentionUnit")}
        min={0}
        value={retention}
        busy={writer.busy}
        apply={(patch, label) => {
          const days = patch["storage.retention_days"] ?? 0;
          if (deletesMore(days)) {
            setRetentionError(null);
            setRetentionConfirm({ days, reset: false });
            return Promise.resolve(null);
          }
          return apply(patch, label);
        }}
        reset={(keys, label) => {
          if (deletesMore(retention.file_value)) {
            setRetentionError(null);
            setRetentionConfirm({ days: retention.file_value, reset: true });
            return Promise.resolve(null);
          }
          return reset(keys, label);
        }}
      />

      <ConfirmDialog
        open={Boolean(retentionConfirm)}
        title={t("liveSettings.retention.confirmTitle", { days: retentionConfirm?.days ?? 0 })}
        description={t("liveSettings.retention.confirmDescription")}
        confirmLabel={t("liveSettings.retention.confirmButton")}
        busyLabel={t("liveSettings.retention.confirmBusy")}
        tone="danger"
        busy={writer.busy === "storage.retention_days"}
        error={retentionError}
        onConfirm={() => void confirmRetention()}
        onClose={() => {
          if (writer.busy) return;
          setRetentionConfirm(null);
          setRetentionError(null);
        }}
      >
        <p>
          {t("liveSettings.retention.undo")}
        </p>
        <BackUpNowInline />
      </ConfirmDialog>

      {trim ? (
        <NumberSettingRow
          settingKey="storage.trim_tool_output_days"
          label={t("liveSettings.row.trimOutput")}
          unit={t("liveSettings.row.trimOutputUnit")}
          min={0}
          value={trim}
          busy={writer.busy}
          apply={(patch, label) => {
            const days = patch["storage.trim_tool_output_days"] ?? 0;
            if (trimsMore(days)) {
              setTrimError(null);
              setTrimConfirm({ days, reset: false });
              return Promise.resolve(null);
            }
            return apply(patch, label);
          }}
          reset={(keys, label) => {
            if (trimsMore(trim.file_value)) {
              setTrimError(null);
              setTrimConfirm({ days: trim.file_value, reset: true });
              return Promise.resolve(null);
            }
            return reset(keys, label);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={Boolean(trimConfirm)}
        title={t("liveSettings.trim.confirmTitle", { days: trimConfirm?.days ?? 0 })}
        description={t("liveSettings.trim.confirmDescription")}
        confirmLabel={t("liveSettings.trim.confirmButton")}
        busyLabel={t("liveSettings.trim.confirmBusy")}
        tone="danger"
        busy={writer.busy === "storage.trim_tool_output_days"}
        error={trimError}
        onConfirm={() => void confirmTrim()}
        onClose={() => {
          if (writer.busy) return;
          setTrimConfirm(null);
          setTrimError(null);
        }}
      >
        <p>{t("liveSettings.trim.undo")}</p>
        <BackUpNowInline />
      </ConfirmDialog>
    </>
  );
}

/** The runtime backend selector. Switching is live, but only while no task
 *  is active: the server refuses with a conflict and the dialog shows why. */
export function RuntimeBackendRow({
  settings,
  onSettings,
}: {
  settings: Settings;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const writer = useSettingsWriter(onSettings);
  const editable = settings.editable?.["runtime.backend"];
  const [confirm, setConfirm] = useState<{ backend: RuntimeBackend; reset: boolean } | null>(null);
  const [error, setError] = useState<string | null>(null);
  if (!editable) return null;
  const current = editable.value;
  const choose = (value: string) => {
    if (writer.busy || value === current) return;
    setError(null);
    setConfirm({ backend: value as RuntimeBackend, reset: false });
  };
  const askReset = () => {
    if (writer.busy || editable.file_value === current) return;
    setError(null);
    setConfirm({ backend: editable.file_value, reset: true });
  };
  const apply = async () => {
    if (!confirm) return;
    const target = confirm.backend;
    const message =
      confirm.reset
        ? t("liveSettings.backend.toastReset", { name: runtimeName(target) })
        : t("liveSettings.backend.toastSwitched", { name: runtimeName(target) });
    const failure = confirm.reset
      ? await writer.reset("runtime.backend", ["runtime.backend"], message)
      : await writer.apply("runtime.backend", { "runtime.backend": target }, message);
    if (failure) {
      setError(failure);
      return;
    }
    setConfirm(null);
    setError(null);
  };

  return (
    <>
      <div className="settings-row">
        <dt>{t("liveSettings.backend.label")}</dt>
        <dd className="settings-row__stack settings-row__stack--wrap">
          <SegmentedControl
            label={t("liveSettings.setting.runtimeBackend")}
            value={current}
            isDisabled={Boolean(writer.busy)}
            onChange={choose}
          >
            <SegmentedControlItem value="herdr" label="herdr" />
            <SegmentedControlItem value="direct" label={t("liveSettings.backend.terminalHost")} />
          </SegmentedControl>
          <SettingSourceTag source={editable.source} updatedAt={editable.updated_at} />
          {editable.source === "override" ? (
            <ResetButton
              label={t("liveSettings.backend.resetLabel")}
              fileValue={runtimeName(editable.file_value)}
              disabled={Boolean(writer.busy)}
              onReset={askReset}
            />
          ) : null}
        </dd>
      </div>
      <ConfirmDialog
        open={Boolean(confirm)}
        title={
          confirm?.reset
            ? t("liveSettings.backend.resetTitle", { name: runtimeName(confirm.backend) })
            : t("liveSettings.backend.switchTitle", { name: runtimeName(confirm?.backend ?? current) })
        }
        description={t("liveSettings.backend.description")}
        confirmLabel={
          confirm?.reset ? t("liveSettings.backend.confirmReset") : t("liveSettings.backend.confirmSwitch")
        }
        busyLabel={t("liveSettings.backend.busy")}
        busy={writer.busy === "runtime.backend"}
        error={error}
        onConfirm={() => void apply()}
        onClose={() => {
          if (writer.busy) return;
          setConfirm(null);
          setError(null);
        }}
      >
        <p>
          {tRich("liveSettings.backend.note", {
            code: (chunks) => <code className="code-inline">{chunks}</code>,
          })}
        </p>
      </ConfirmDialog>
    </>
  );
}

export function ResetButton({
  label,
  fileValue,
  disabled,
  onReset,
}: {
  label: string;
  fileValue: string;
  disabled: boolean;
  onReset: () => void;
}): ReactNode {
  return (
    <PlainButton
      className="link-button setting-reset"
      isDisabled={disabled}
      onClick={onReset}
      aria-label={t("liveSettings.reset.aria", { label, value: fileValue })}
      tooltip={t("liveSettings.reset.tooltip", { value: fileValue })}
    >
      {t("liveSettings.reset.label", { value: fileValue })}
    </PlainButton>
  );
}

function NumberSettingRow({
  settingKey,
  label,
  unit,
  min,
  value,
  busy,
  apply,
  reset,
}: {
  settingKey: EditableSettingKey;
  label: string;
  unit: string;
  min: number;
  value: SettingValue<number>;
  busy: string | null;
  apply: Apply;
  reset: Reset;
}): ReactNode {
  const id = useId();
  const [draft, setDraft] = useState(String(value.value));
  const [serverError, setServerError] = useState<string | null>(null);
  const [touched, setTouched] = useState(false);

  // A change from elsewhere (another tab, an SSE refetch) replaces an
  // untouched draft.
  useEffect(() => {
    if (!touched) setDraft(String(value.value));
  }, [value.value, touched]);

  const trimmed = draft.trim();
  const parsed = /^\d+$/.test(trimmed) ? Number(trimmed) : Number.NaN;
  const localError =
    trimmed === ""
      ? t("liveSettings.number.enter")
      : !Number.isInteger(parsed)
        ? t("liveSettings.number.whole")
        : parsed < min
          ? t("liveSettings.number.min", { min })
          : null;
  const dirty = trimmed !== String(value.value);
  const error = dirty ? localError ?? serverError : serverError;
  const saving = busy === settingKey;

  const revert = () => {
    setDraft(String(value.value));
    setTouched(false);
    setServerError(null);
  };

  const submit = async () => {
    if (!dirty || localError || busy) return;
    const message = await apply(
      { [settingKey]: parsed } as SettingsPatch,
      t("liveSettings.number.toastNow", { setting: settingLabel(settingKey), value: formatNumber(parsed) }),
    );
    setServerError(message);
    if (!message) setTouched(false);
  };

  return (
    <div className="settings-row settings-row--live">
      <dt>
        <label htmlFor={id}>{label}</label>
      </dt>
      <dd>
        <form
          className="live-field"
          onSubmit={(event) => {
            event.preventDefault();
            void submit();
          }}
        >
          {/* A TextInput, not NumberInput: NumberInput reports only on blur
              or Enter, and Apply/Cancel must appear while the number is
              being typed. The row's own <dt> label stays visible. */}
          <TextInput
            id={id}
            label={label}
            isLabelHidden
            size="sm"
            containerClassName="live-field__number"
            controlClassName="input--mono"
            inputMode="numeric"
            autoComplete="off"
            value={draft}
            status={error ? { type: "error" } : undefined}
            aria-describedby={`${id}-unit${error ? ` ${id}-error` : ""}`}
            isDisabled={saving}
            onChange={(next) => {
              setDraft(next);
              setTouched(true);
              setServerError(null);
            }}
            onKeyDown={(event) => {
              if (event.key === "Escape" && dirty) {
                event.preventDefault();
                event.stopPropagation();
                revert();
              }
            }}
          />
          <span className="live-field__unit" id={`${id}-unit`}>
            {unit}
          </span>
          {dirty ? (
            <span className="live-field__actions">
              <Button
                label={saving ? t("common.saving") : t("liveSettings.apply")}
                variant="primary"
                size="sm"
                type="submit"
                isDisabled={Boolean(localError) || busy !== null}
                aria-busy={saving}
              />
              <Button label={t("common.cancel")} variant="ghost" size="sm" isDisabled={saving} onClick={revert} />
            </span>
          ) : (
            <span className="live-field__source">
              <SettingSourceTag source={value.source} updatedAt={value.updated_at} />
              {value.source === "override" ? (
                <ResetButton
                  label={label}
                  fileValue={formatNumber(value.file_value)}
                  disabled={busy !== null}
                  onReset={() =>
                    void reset(
                      [settingKey],
                      t("liveSettings.number.toastReset", {
                        setting: settingLabel(settingKey),
                        value: formatNumber(value.file_value),
                      }),
                    ).then(setServerError)
                  }
                />
              ) : null}
            </span>
          )}
        </form>
        {error ? (
          <p className="field-error live-field__error" id={`${id}-error`} role="alert">
            {error}
          </p>
        ) : null}
      </dd>
    </div>
  );
}

export function SwitchSettingRow({
  disabled = false,
  settingKey,
  label,
  hint,
  value,
  busy,
  apply,
  reset,
}: {
  settingKey: EditableSettingKey;
  label: string;
  hint: string;
  disabled?: boolean;
  value: SettingValue<boolean>;
  busy: string | null;
  apply: Apply;
  reset: Reset;
}): ReactNode {
  const id = useId();
  const [error, setError] = useState<string | null>(null);
  const on = value.value;
  const saving = busy === settingKey;
  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{label}</dt>
      <dd>
        <div className="live-field">
          <Switch
            label={label}
            isLabelHidden
            value={on}
            size="sm"
            aria-labelledby={`${id}-label`}
            aria-describedby={`${id}-hint`}
            isLoading={saving}
            isDisabled={disabled || busy !== null}
            onChange={(next) =>
              void apply(
                { [settingKey]: next } as SettingsPatch,
                t("liveSettings.switch.toast", { setting: settingLabel(settingKey), state: next ? "on" : "off" }),
              ).then(setError)
            }
          />
          <span className="live-field__state">{onOff(on)}</span>
          <span className="live-field__source">
            <SettingSourceTag source={value.source} updatedAt={value.updated_at} />
            {value.source === "override" ? (
              <ResetButton
                label={label}
                fileValue={onOff(value.file_value)}
                disabled={disabled || busy !== null}
                onReset={() =>
                  void reset(
                    [settingKey],
                    t("liveSettings.switch.toastReset", {
                      setting: settingLabel(settingKey),
                      state: value.file_value ? "on" : "off",
                    }),
                  ).then(setError)
                }
              />
            ) : null}
          </span>
        </div>
        <p className="live-field__hint" id={`${id}-hint`}>
          {hint}
        </p>
        {error ? (
          <p className="field-error live-field__error" role="alert">
            {error}
          </p>
        ) : null}
      </dd>
    </div>
  );
}

/** The latest settings.changed and platform pause events, newest first. */
export function SettingsHistory({ events }: { events: TimelineEvent[] }): ReactNode {
  if (events.length === 0) return null;
  return (
    <details className="settings-history">
      <summary className="settings-history__summary">
        {t("liveSettings.history.title")} <span className="settings-history__count">{events.length}</span>
      </summary>
      <ol className="settings-history__list">
        {events.map((event) => (
          <li className="settings-history__item" key={event.id}>
            <span className="settings-history__what">{describeChange(event)}</span>
            <time
              className="settings-history__when"
              dateTime={event.created_at}
              title={formatDateTime(event.created_at)}
            >
              {formatRelative(event.created_at)}
            </time>
          </li>
        ))}
      </ol>
    </details>
  );
}

/** platform.paused, platform.resumed and platform.stopped. */
function describePause(type: string, p: Record<string, unknown>): string {
  const name = typeof p.project_name === "string" && p.project_name ? p.project_name : "";
  const source = typeof p.source === "string" && p.source !== "ui" ? pauseSourcePhrase(p.source) : "";
  const details: string[] = [];
  if (type === "platform.stopped") {
    const stopped = typeof p.stopped === "number" ? p.stopped : 0;
    const failed = typeof p.failed === "number" ? p.failed : 0;
    details.push(t("liveSettings.history.tasksStopped", { count: stopped }));
    if (failed > 0) details.push(t("liveSettings.history.tasksFailed", { count: failed }));
  }
  const reason = typeof p.reason === "string" ? p.reason.trim() : "";
  if (reason) details.push(reason);
  return t("liveSettings.history.pause", {
    verb: type === "platform.paused" ? "paused" : type === "platform.resumed" ? "resumed" : "stopped",
    scope: name ? "named" : p.project_id ? "project" : "all",
    name,
    hasSource: source ? "yes" : "no",
    source,
    hasDetails: details.length ? "yes" : "no",
    details: formatList(details, { type: "unit", style: "long" }),
  });
}

/** A step of a sensitive change an agent proposed (internal/store/agent_protected.go). */
function describeAgentAction(event: TimelineEvent, p: Record<string, unknown>): string {
  const change = (p.change ?? {}) as Record<string, unknown>;
  const list = (value: unknown) => (typeof value === "string" ? value : Array.isArray(value) && value.length ? formatList(value.map(String)) : t("agentAction.protected.none"));
  const error = typeof p.error === "string" ? p.error : "";
  const deleted = Array.isArray(change.delete) ? (change.delete as { name?: string; title?: string }[]) : [];
  const name = typeof p.action === "string" ? p.action : "";
  const changed = deleted.length
    ? formatList(deleted.map(({ name, title }) => name || title || ""))
    : isAccessAction({ name })
    ? formatList(accessChangeText(name, change))
    : change.from !== undefined ? t("liveSettings.history.change", { from: list(change.from), to: list(change.to) }) : "";
  return t("liveSettings.history.agentAction", {
    step: event.type.slice("agent_action.".length),
    action: name,
    target: typeof change.target === "string" ? change.target : "",
    project: typeof p.project_name === "string" ? p.project_name : "",
    name: typeof change.name === "string" ? change.name : "",
    who: event.actor_name || "none",
    hasChange: changed ? "yes" : "no",
    change: changed,
    hasError: error ? "yes" : "no",
    error,
  });
}

function describeChange(event: TimelineEvent): string {
  const p = (event.payload ?? {}) as Record<string, unknown>;
  if (event.type.startsWith("platform.")) return describePause(event.type, p);
  if (event.type.startsWith("agent_action.")) return describeAgentAction(event, p);
  const key = typeof p.key === "string" ? p.key : "";
  const action = typeof p.action === "string" ? p.action : "set";
  const prefix = "notifications.webhooks.";
  if (key.startsWith(prefix)) {
    const name = key.slice(prefix.length);
    const from = p.from as WebhookDestination | null | undefined;
    const to = p.to as WebhookDestination | null | undefined;
    if (action === "add") return t("liveSettings.history.destAdded", { name });
    if (action === "remove") return t("liveSettings.history.destRemoved", { name });
    if (action === "reset") {
      return to
        ? t("liveSettings.history.destReset", { name })
        : t("liveSettings.history.destDeleted", { name });
    }
    const parts: string[] = [];
    if (p.url_changed) parts.push(t("liveSettings.history.part.url"));
    if (from && to && from.format !== to.format) {
      parts.push(t("liveSettings.history.part.format", { format: to.format }));
    }
    if (from && to && from.events.join() !== to.events.join()) {
      parts.push(t("liveSettings.history.part.events", { events: formatList(to.events) }));
    }
    if (from && to && (from.projects ?? []).join() !== (to.projects ?? []).join()) {
      parts.push(
        to.projects?.length
          ? t("liveSettings.history.part.projects", { count: to.projects.length })
          : t("liveSettings.history.part.allProjects"),
      );
    }
    if (from && to && (from.digest ?? "") !== (to.digest ?? "")) {
      parts.push(
        to.digest
          ? t("liveSettings.history.part.digest", { digest: to.digest })
          : t("liveSettings.history.part.noDigest"),
      );
    }
    if (from && to && Boolean(from.ignore_quiet_hours) !== Boolean(to.ignore_quiet_hours)) {
      parts.push(
        to.ignore_quiet_hours
          ? t("liveSettings.history.part.sendsQuiet")
          : t("liveSettings.history.part.holdsQuiet"),
      );
    }
    return t("liveSettings.history.destChanged", {
      name,
      hasParts: parts.length ? "yes" : "no",
      parts: formatList(parts, { type: "unit", style: "long" }),
    });
  }
  const label = key ? settingLabel(key) : key;
  const changed = (from: string, to: string) => {
    const change = t("liveSettings.history.change", { from, to });
    return action === "reset"
      ? t("liveSettings.history.changeReset", { label, change })
      : t("liveSettings.history.changeSet", { label, change });
  };
  if (key === "notifications.quiet_hours") {
    return changed(quietHoursBrief(p.from), quietHoursBrief(p.to));
  }
  if (key === "notifications.public_url") {
    const url = (value: unknown) =>
      typeof value === "string" && value ? value : t("liveSettings.history.serverAddress");
    return changed(url(p.from), url(p.to));
  }
  if (key === "auth.require") {
    const policy = (value: unknown) =>
      value === "strong" ? t("signInSettings.require.strong") : t("signInSettings.require.any");
    return changed(policy(p.from), policy(p.to));
  }
  if (key === "auth.oidc") {
    // The provider by its issuer's host; the rest of the form is not history.
    const provider = (value: unknown) => {
      const issuer = (value as { issuer?: unknown } | null)?.issuer;
      if (typeof issuer !== "string" || !issuer) return t("signInSettings.oidc.state.off");
      try {
        return new URL(issuer).host || issuer;
      } catch {
        return issuer;
      }
    };
    return changed(provider(p.from), provider(p.to));
  }
  if (key === "voice") {
    // The server records the endpoint's host, never its path or query.
    const endpoint = (value: unknown) => {
      const v = (value ?? {}) as { host?: unknown; provider?: unknown; model?: unknown; language?: unknown };
      if (typeof v.host !== "string" || !v.host) return t("voiceSettings.state.off");
      const name =
        typeof v.provider === "string" && v.provider
          ? t("liveSettings.history.voiceEndpoint", { provider: v.provider, host: v.host })
          : v.host;
      const extra = [v.model, v.language].filter((part): part is string => typeof part === "string" && part !== "");
      return formatList([name, ...extra], { type: "unit", style: "narrow" });
    };
    return changed(endpoint(p.from), endpoint(p.to));
  }
  const show = (value: unknown) =>
    Array.isArray(value)
      ? value.length
        ? value.join(", ")
        : t("liveSettings.history.none")
      : typeof value === "boolean"
        ? onOff(value)
        : value && typeof value === "object"
          ? // A setting this build does not know the shape of: name it, never "[object Object]".
            String(
              (value as { label?: unknown; name?: unknown }).label ??
                (value as { name?: unknown }).name ??
                t("liveSettings.history.unknownShape"),
            )
          : String(value ?? "—");
  return changed(show(p.from), show(p.to));
}
