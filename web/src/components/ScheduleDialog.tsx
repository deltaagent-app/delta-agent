import { useState, type FormEvent, type ReactNode } from "react";
import {
  createSchedule,
  errorMessage,
  getAgents,
  getSettings,
  getTemplates,
  listAgentAccounts,
  listClaudeAccounts,
  updateSchedule,
  type PermissionMode,
  type Schedule,
  type ScheduleInput,
  type ScheduleKind,
  type ScheduleMissedRun,
  type Template,
} from "../lib/api";
import { automationStartingModel } from "../lib/agentAccounts";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { useProject } from "../lib/project";
import { scheduleCadenceLabel, scheduleIntervalLabel } from "../lib/format";
import { TIME_PATTERN } from "../lib/quietHours";
import { AgentModelFields } from "./AgentModelFields";
import { InheritedClaudeAccount } from "./ClaudeAccountField";
import { Dialog } from "./Dialog";
import { ErrorText } from "./ErrorText";
import { KeptSettingsSection, PausedReasonNotice } from "./KeptSettings";
import { PermissionModeField, inheritedPermission } from "./PermissionModeField";
import {
  ALL_DAYS,
  CalendarFields,
  MissedRunField,
  SchedulePreviewList,
  useSchedulePreview,
  type Calendar,
} from "./ScheduleCalendar";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { NumberInput } from "@astryxdesign/core/NumberInput";
import { VStack } from "@astryxdesign/core/VStack";

const PRESETS = [
  { value: "15", minutes: 15 },
  { value: "60", minutes: 60 },
  { value: "360", minutes: 360 },
  { value: "1440", minutes: 1440 },
  { value: "10080", minutes: 10080 },
] as const;

function presetLabel(value: (typeof PRESETS)[number]["value"]): string {
  switch (value) {
    case "15":
      return t("scheduleDialog.preset.15m");
    case "60":
      return t("scheduleDialog.preset.1h");
    case "360":
      return t("scheduleDialog.preset.6h");
    case "1440":
      return t("scheduleDialog.preset.daily");
    case "10080":
      return t("scheduleDialog.preset.weekly");
  }
}

function presetFor(minutes: number): string {
  const match = PRESETS.find((preset) => preset.minutes === minutes);
  return match ? match.value : "custom";
}

/** Mirrors the server's cap (maxScheduleTimes). */
const MAX_TIMES = 48;

export function ScheduleDialog({
  schedule,
  onClose,
  onSaved,
}: {
  schedule: Schedule | null;
  onClose: () => void;
  onSaved: (schedule: Schedule) => void;
}): ReactNode {
  const editing = Boolean(schedule);
  const templatesApi = useApi((signal) => getTemplates(signal), []);
  const agentsApi = useApi((signal) => getAgents(signal), []);
  const settingsApi = useApi((signal) => getSettings(signal), []);
  const accountsApi = useApi((signal) => listClaudeAccounts(signal), []);
  const agentAccountsApi = useApi((signal) => listAgentAccounts(signal), []);

  const templates = templatesApi.data?.templates ?? [];
  const agents = agentsApi.data?.agents ?? [];
  const worktreesEnabled = settingsApi.data?.worktrees_enabled === true;

  // A calendar schedule stores 0; switching it to an interval starts hourly.
  const initialInterval = schedule?.interval_minutes || 60;
  const [name, setName] = useState(schedule?.name ?? "");
  const [prompt, setPrompt] = useState(schedule?.prompt ?? "");
  const [keptRemoved, setKeptRemoved] = useState(false);
  const [templateId, setTemplateId] = useState(schedule?.template_id ?? "");
  const [agentKind, setAgentKind] = useState(schedule?.agent_kind ?? "");
  const [agentModel, setAgentModel] = useState(schedule?.agent_model ?? "");
  const [agentEffort, setAgentEffort] = useState(schedule?.agent_effort ?? "");
  /**
   * The stored mode, or "" to resolve it on save: the template's, the kept
   * settings', then the project's default for automations.
   */
  const [permissionMode, setPermissionMode] = useState<PermissionMode | "">(
    schedule?.permission_mode ?? "",
  );
  // A new schedule's tasks run in their own worktree unless a source declines.
  const [worktree, setWorktree] = useState(schedule?.worktree ?? true);
  const [enabled, setEnabled] = useState(schedule?.enabled ?? true);
  const [kind, setKind] = useState<ScheduleKind>(schedule?.kind ?? "interval");
  const [calendar, setCalendar] = useState<Calendar>({
    times: schedule?.times?.length ? schedule.times : ["09:00"],
    weekdays: schedule?.weekdays?.length ? schedule.weekdays : ALL_DAYS,
    timezone: schedule?.timezone ?? "",
  });
  const { times, weekdays } = calendar;
  const timezone = calendar.timezone.trim();
  const [missedRun, setMissedRun] = useState<ScheduleMissedRun>(
    schedule?.missed_run ?? "skip",
  );
  const [intervalMinutes, setIntervalMinutes] = useState(initialInterval);
  const [preset, setPreset] = useState(presetFor(initialInterval));
  // NumberInput commits only whole minutes of at least 1, on blur or Enter.
  const [customMinutes, setCustomMinutes] = useState<number | null>(
    presetFor(initialInterval) === "custom" ? initialInterval : null,
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // What it keeps of the named agent it used, until somebody removes that.
  const kept = keptRemoved ? undefined : schedule?.kept_settings;
  const selectedTemplate = templates.find((template) => template.id === templateId);
  const { project } = useProject();
  // The kind each run resolves to, for the flags the permission mode adds.
  const runKind =
    agentKind ||
    selectedTemplate?.agent_kind ||
    kept?.agent_kind ||
    settingsApi.data?.default_agent ||
    "";

  /** Model and effort for a newly chosen agent: its sources', then its account's default. */
  const startModel = (platform: string, template: Template | undefined) => {
    const start = automationStartingModel(platform, agentAccountsApi.data?.accounts, template, kept);
    setAgentModel(start.model);
    setAgentEffort(start.effort);
  };

  const applyTemplate = (nextId: string) => {
    setTemplateId(nextId);
    setError(null);
    const template = templates.find((candidate) => candidate.id === nextId);
    if (!template) return;
    if (!name.trim()) setName(template.name);
    if (!prompt.trim()) setPrompt(template.prompt);
    if (template.agent_kind) {
      setAgentKind(template.agent_kind);
      startModel(template.agent_kind, template);
    }
    if (template.permission_mode) setPermissionMode("");
    setWorktree(template.worktree);
  };

  const choosePreset = (value: string) => {
    setPreset(value);
    setError(null);
    if (value === "custom") return;
    const preset = PRESETS.find((candidate) => candidate.value === value);
    if (preset) {
      setIntervalMinutes(preset.minutes);
      setCustomMinutes(null);
    }
  };

  const resolvedInterval = (): number => {
    if (preset === "custom") return customMinutes ?? Number.NaN;
    return intervalMinutes;
  };

  /** The cadence fields as sent to the server, for save and preview alike. */
  const cadence = (): Pick<
    ScheduleInput,
    "kind" | "interval_minutes" | "times" | "weekdays" | "timezone" | "missed_run"
  > =>
    kind === "calendar"
      ? {
          kind,
          times: times.map((value) => value.trim()).filter(Boolean),
          weekdays,
          timezone,
          missed_run: missedRun,
        }
      : { kind, interval_minutes: resolvedInterval(), missed_run: missedRun };

  // Ask the server when this cadence would run: one rule, the scheduler's.
  const complete =
    kind === "interval" ? resolvedInterval() >= 1 : times.length > 0 && times.every((value) => TIME_PATTERN.test(value));
  const { preview, error: previewError } = useSchedulePreview(
    complete ? { ...cadence(), count: 3, ...(schedule ? { schedule_id: schedule.id } : {}) } : null,
  );
  const previewZone = kind === "calendar" ? (preview?.timezone ?? timezone) : "";

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const trimmedName = name.trim();
    const trimmedPrompt = prompt.trim();
    const interval = resolvedInterval();
    if (!trimmedName) {
      setError(t("scheduleDialog.error.name"));
      return;
    }
    if (!trimmedPrompt) {
      setError(t("scheduleDialog.error.prompt"));
      return;
    }
    if (kind === "interval" && (!Number.isFinite(interval) || interval < 1)) {
      setError(t("scheduleDialog.error.interval"));
      return;
    }
    if (kind === "calendar" && times.some((value) => !TIME_PATTERN.test(value.trim()))) {
      setError(t("scheduleDialog.error.times"));
      return;
    }

    setBusy(true);
    setError(null);
    const input: ScheduleInput = {
      name: trimmedName,
      prompt: trimmedPrompt,
      template_id: templateId,
      agent_kind: agentKind,
      // A model only means something for a named agent kind. Without one, absent
      // takes the default agent's account defaults on creation, and "" clears
      // the stored choice on an edit.
      ...(agentKind || schedule
        ? {
            agent_model: agentKind ? agentModel.trim() : "",
            agent_effort: agentKind ? agentEffort : "",
          }
        : {}),
      // Always sent: "" resolves it (template, kept settings, then the
      // project's default for automations); a mode is stored as picked.
      permission_mode: permissionMode,
      // Absent keeps the stored choice, or the server default, while hidden.
      ...(worktreesEnabled ? { worktree } : {}),
      ...cadence(),
      enabled,
      ...(keptRemoved ? { drop_kept_settings: true } : {}),
    };
    try {
      const saved = schedule
        ? await updateSchedule(schedule.id, input)
        : await createSchedule(input);
      toast.success(
        schedule
          ? t("scheduleDialog.toast.updated", { name: saved.name })
          : t("scheduleDialog.toast.created", { name: saved.name }),
      );
      onSaved(saved);
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={
        schedule
          ? t("scheduleDialog.title.edit", { name: schedule.name })
          : t("scheduleDialog.title.new")
      }
      description={t("scheduleDialog.description")}
      width={760}
      className="schedule-dialog"
      footerNote={
        editing ? t("scheduleDialog.footer.edit") : t("scheduleDialog.footer.new")
      }
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={
              busy
                ? t("common.saving")
                : editing
                  ? t("scheduleDialog.save")
                  : t("scheduleDialog.create")
            }
            variant="primary"
            type="submit"
            form="schedule-form"
            isDisabled={busy}
          />
        </>
      }
    >
      <form id="schedule-form" onSubmit={submit} noValidate>
        <VStack gap={5}>
          {schedule?.paused_reason ? (
            <PausedReasonNotice reason={schedule.paused_reason} subject="schedule" />
          ) : null}
          <section className="form-section">
            <div className="form-section__head">
              <h3 className="form-section__title">{t("scheduleDialog.work.title")}</h3>
              <span className="form-section__hint">
                {t("scheduleDialog.work.hint")}
              </span>
            </div>
            <TextInput
              label={t("common.field.name")}
              isRequired
              hasAutoFocus
              value={name}
              onChange={(value) => {
                setName(value);
                setError(null);
              }}
              placeholder={t("scheduleDialog.name.placeholder")}
              maxLength={100}
              autoComplete="off"
            />
            <TextArea
              label={t("scheduleDialog.prompt")}
              isRequired
              controlClassName="prompt-input"
              value={prompt}
              onChange={(value) => {
                setPrompt(value);
                setError(null);
              }}
              placeholder={t("scheduleDialog.prompt.placeholder")}
              rows={5}
            />
          </section>

          <section className="form-section">
            <div className="form-section__head">
              <h3 className="form-section__title">{t("scheduleDialog.source.title")}</h3>
              <span className="form-section__hint">
                {t("scheduleDialog.source.hint")}
              </span>
            </div>
            <div className="form-grid">
              <Selector
                label={t("scheduleDialog.template.label")}
                description={
                  selectedTemplate
                    ? t("scheduleDialog.template.selected", { name: selectedTemplate.name })
                    : t("scheduleDialog.template.none")
                }
                value={templateId}
                onChange={(value) => applyTemplate(value)}
                options={[
                  { value: "", label: t("scheduleDialog.template.noTemplate") },
                  ...templates.map((template: Template) => ({ value: template.id, label: template.name })),
                ]}
              />
            </div>
          </section>

          {schedule?.kept_settings ? (
            <KeptSettingsSection
              kept={schedule.kept_settings}
              subject="schedule"
              removed={keptRemoved}
              onRemovedChange={(removed) => {
                setKeptRemoved(removed);
                setError(null);
              }}
              disabled={busy}
            />
          ) : null}

          <section className="form-section">
            <div className="form-section__head">
              <h3 className="form-section__title">{t("scheduleDialog.execution.title")}</h3>
              <span className="form-section__hint">{t("scheduleDialog.execution.hint")}</span>
            </div>
            <div className="form-grid">
              <Selector
                label={t("scheduleDialog.cli")}
                value={agentKind}
                onChange={(value) => {
                  if (value !== agentKind) {
                    startModel(value, selectedTemplate);
                  }
                  setAgentKind(value);
                  setError(null);
                }}
                options={[
                  { value: "", label: t("scheduleDialog.cli.default") },
                  ...agents.map((agent) => ({ value: agent.kind, label: agent.installed ? agent.label : t("scheduleDialog.cli.notInstalled", { label: agent.label }), disabled: !agent.installed })),
                ]}
              />
              <div className="form-field">
                <span className="form-label">{t("scheduleDialog.workingDirectory")}</span>
                <p className="form-hint form-hint--fixed">
                  {t("scheduleDialog.workingDirectory.note")}
                </p>
              </div>
            </div>
            <AgentModelFields
              agent={agents.find((agent) => agent.kind === agentKind)}
              projectId={project?.id}
              runnerId={project?.runner_id}
              value={{ model: agentModel, effort: agentEffort }}
              onChange={(next) => {
                setAgentModel(next.model);
                setAgentEffort(next.effort);
                setError(null);
              }}
            />
            <InheritedClaudeAccount
              kind={runKind}
              template={selectedTemplate}
              kept={kept}
              accounts={accountsApi.data?.accounts}
              runs="scheduled"
            />
            <PermissionModeField
              value={permissionMode}
              onChange={(next) => {
                setPermissionMode(next);
                setError(null);
              }}
              inherit={inheritedPermission(
                { template: selectedTemplate, kept, project },
                true,
              )}
              agentKind={runKind}
              unattended
              sandboxed={project?.sandbox}
              disabled={busy}
              note={
                editing
                  ? t("scheduleDialog.permission.noteEdit")
                  : t("scheduleDialog.permission.noteNew")
              }
            />
            <CheckboxInput
              size="sm"
              label={t("scheduleDialog.worktree.label")}
              description={
                worktreesEnabled
                  ? t("scheduleDialog.worktree.on")
                  : t("scheduleDialog.worktree.disabled")
              }
              value={worktreesEnabled && worktree}
              onChange={(checked) => setWorktree(checked)}
              isDisabled={!worktreesEnabled}
              className="checkbox-row"
            />
          </section>

          <section className="form-section">
            <div className="form-section__head">
              <h3 className="form-section__title">{t("scheduleDialog.cadence.title")}</h3>
              <span className="form-section__hint">
                {kind === "calendar"
                  ? times.some((value) => TIME_PATTERN.test(value))
                    ? scheduleCadenceLabel({
                        kind,
                        interval_minutes: 0,
                        times: [...new Set(times.filter((value) => TIME_PATTERN.test(value)))].sort(),
                        weekdays,
                      })
                    : t("scheduleDialog.cadence.chooseTime")
                  : Number.isFinite(resolvedInterval()) && resolvedInterval() >= 1
                    ? scheduleIntervalLabel(resolvedInterval())
                    : t("scheduleDialog.cadence.chooseInterval")}
              </span>
            </div>
            <SegmentedControl
              label={t("scheduleDialog.kind.label")}
              size="sm"
              className="schedule-kind"
              value={kind}
              onChange={(value) => {
                setKind(value === "calendar" ? "calendar" : "interval");
                setError(null);
              }}
            >
              <SegmentedControlItem value="interval" label={t("scheduleDialog.kind.interval")} />
              <SegmentedControlItem value="calendar" label={t("scheduleDialog.kind.calendar")} />
            </SegmentedControl>

            {kind === "interval" ? (
              <>
                <div className="chips" role="group" aria-label={t("scheduleDialog.interval.label")}>
                  {PRESETS.map((item) => (
                    <PlainButton
                      key={item.value}
                      className="chip"
                      data-active={preset === item.value}
                      aria-pressed={preset === item.value}
                      onClick={() => choosePreset(item.value)}
                    >
                      {presetLabel(item.value)}
                    </PlainButton>
                  ))}
                  <PlainButton
                    label={t("scheduleDialog.preset.custom")}
                    className="chip"
                    data-active={preset === "custom"}
                    aria-pressed={preset === "custom"}
                    onClick={() => choosePreset("custom")}
                  />
                </div>
                {preset === "custom" ? (
                  <NumberInput
                    label={t("scheduleDialog.custom.label")}
                    description={t("scheduleDialog.custom.description")}
                    isRequired
                    containerClassName="schedule-custom-interval"
                    value={customMinutes}
                    onChange={(value) => {
                      setCustomMinutes(value);
                      setError(null);
                    }}
                    min={1}
                    isIntegerOnly
                    placeholder="90"
                  />
                ) : null}
              </>
            ) : (
              <CalendarFields
                value={calendar}
                onChange={(next) => {
                  setCalendar(next);
                  setError(null);
                }}
                maxTimes={MAX_TIMES}
                serverZone={preview?.timezone}
              />
            )}

            <MissedRunField
              value={missedRun}
              onChange={setMissedRun}
              hint={
                missedRun === "skip"
                  ? t("scheduleDialog.missed.skip.hint")
                  : t("scheduleDialog.missed.runOnce.hint")
              }
            />

            <SchedulePreviewList
              preview={preview}
              error={previewError}
              zone={previewZone}
              empty={
                kind === "calendar"
                  ? t("scheduleDialog.preview.fillTimes")
                  : t("scheduleDialog.preview.fillInterval")
              }
            />
            <CheckboxInput
              size="sm"
              label={t("scheduleDialog.enabled.label")}
              description={
                enabled ? t("scheduleDialog.enabled.on") : t("scheduleDialog.enabled.off")
              }
              value={enabled}
              onChange={(checked) => setEnabled(checked)}
              className="checkbox-row"
            />
          </section>

          {error ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
