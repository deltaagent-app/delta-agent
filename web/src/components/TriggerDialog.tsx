import { useId, useState, type FormEvent, type ReactNode } from "react";
import {
  createTrigger,
  errorMessage,
  getAgents,
  getSettings,
  getTemplates,
  listAgentAccounts,
  listClaudeAccounts,
  updateTrigger,
  type PermissionMode,
  type Template,
  type Trigger,
  type TriggerAction,
  type TriggerInput,
  type TriggerWithSecret,
} from "../lib/api";
import { automationStartingModel } from "../lib/agentAccounts";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { useProject } from "../lib/project";
import { formatDurationSeconds } from "../lib/format";
import { AgentModelFields } from "./AgentModelFields";
import { InheritedClaudeAccount } from "./ClaudeAccountField";
import { Dialog } from "./Dialog";
import { ErrorText } from "./ErrorText";
import { KeptSettingsSection, PausedReasonNotice } from "./KeptSettings";
import { PermissionModeField, inheritedPermission } from "./PermissionModeField";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { TextArea } from "@astryxdesign/core/TextArea";
import { NumberInput } from "@astryxdesign/core/NumberInput";
import { VStack } from "@astryxdesign/core/VStack";

/** Upper bound the server accepts for min_interval_seconds (30 days). */
const MAX_MIN_INTERVAL_SECONDS = 30 * 24 * 3600;

/**
 * Create or edit a trigger. Creating returns the secret, which the caller
 * shows once; editing never touches it.
 */
export function TriggerDialog({
  trigger,
  onClose,
  onSaved,
}: {
  trigger: Trigger | null;
  onClose: () => void;
  onSaved: (trigger: Trigger, created?: TriggerWithSecret) => void;
}): ReactNode {
  const editing = Boolean(trigger);
  const templatesApi = useApi((signal) => getTemplates(signal), []);
  const agentsApi = useApi((signal) => getAgents(signal), []);
  const settingsApi = useApi((signal) => getSettings(signal), []);
  const accountsApi = useApi((signal) => listClaudeAccounts(signal), []);
  const agentAccountsApi = useApi((signal) => listAgentAccounts(signal), []);

  const templates = templatesApi.data?.templates ?? [];
  const agents = agentsApi.data?.agents ?? [];
  const worktreesEnabled = settingsApi.data?.worktrees_enabled === true;

  const [name, setName] = useState(trigger?.name ?? "");
  const [action, setAction] = useState<TriggerAction>(trigger?.action ?? "task");
  const [prompt, setPrompt] = useState(trigger?.prompt ?? "");
  const [keptRemoved, setKeptRemoved] = useState(false);
  const [templateId, setTemplateId] = useState(trigger?.template_id ?? "");
  const [agentKind, setAgentKind] = useState(trigger?.agent_kind ?? "");
  const [agentModel, setAgentModel] = useState(trigger?.agent_model ?? "");
  const [agentEffort, setAgentEffort] = useState(trigger?.agent_effort ?? "");
  /**
   * The stored mode, or "" to resolve it on save: the template's, the kept
   * settings', then the project's default for automations.
   */
  const [permissionMode, setPermissionMode] = useState<PermissionMode | "">(
    trigger?.permission_mode ?? "",
  );
  // A new trigger's tasks run in their own worktree unless a source declines.
  const [worktree, setWorktree] = useState(trigger?.worktree ?? true);
  const [enabled, setEnabled] = useState(trigger?.enabled ?? true);
  const [skipWhileActive, setSkipWhileActive] = useState(trigger?.skip_while_active ?? true);
  // NumberInput commits only whole seconds within its bounds, on blur or Enter.
  const [minInterval, setMinInterval] = useState(trigger?.min_interval_seconds ?? 0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // What it keeps of the named agent it used, until somebody removes that.
  const kept = keptRemoved ? undefined : trigger?.kept_settings;
  const selectedTemplate = templates.find((template) => template.id === templateId);
  const { project } = useProject();
  // The kind each run resolves to, for the flags the permission mode adds.
  const runKind =
    agentKind ||
    selectedTemplate?.agent_kind ||
    kept?.agent_kind ||
    settingsApi.data?.default_agent ||
    "";
  const promptHint = useId();
  const intervalValue = minInterval;
  const intervalValid =
    Number.isInteger(intervalValue) &&
    intervalValue >= 0 &&
    intervalValue <= MAX_MIN_INTERVAL_SECONDS;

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

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const trimmedName = name.trim();
    const trimmedPrompt = prompt.trim();
    if (!trimmedName) {
      setError(t("triggerDialog.error.name"));
      return;
    }
    if (!trimmedPrompt) {
      setError(t("triggerDialog.error.prompt"));
      return;
    }
    if (!intervalValid) {
      setError(t("triggerDialog.error.interval"));
      return;
    }

    setBusy(true);
    setError(null);
    const input: TriggerInput = {
      name: trimmedName,
      action,
      prompt: trimmedPrompt,
      template_id: templateId,
      agent_kind: agentKind,
      // A model only means something for a named agent. Without one, absent
      // takes the default agent's account defaults on creation, and "" clears
      // the stored choice on an edit.
      ...(agentKind || trigger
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
      enabled,
      skip_while_active: skipWhileActive,
      min_interval_seconds: intervalValue,
      ...(keptRemoved ? { drop_kept_settings: true } : {}),
    };
    try {
      if (trigger) {
        const saved = await updateTrigger(trigger.id, input);
        toast.success(t("triggerDialog.toast.updated", { name: saved.name }));
        onSaved(saved);
      } else {
        const created = await createTrigger(input);
        onSaved(created, created);
      }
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
        trigger
          ? t("triggerDialog.title.edit", { name: trigger.name })
          : t("triggerDialog.title.new")
      }
      description={t("triggerDialog.description")}
      width={760}
      className="schedule-dialog trigger-dialog"
      footerNote={
        editing ? t("triggerDialog.footer.edit") : t("triggerDialog.footer.new")
      }
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={
              busy
                ? t("common.saving")
                : editing
                  ? t("triggerDialog.save")
                  : t("triggerDialog.create")
            }
            variant="primary"
            type="submit"
            form="trigger-form"
            isDisabled={busy}
          />
        </>
      }
    >
      <form id="trigger-form" onSubmit={submit} noValidate>
        <VStack gap={5}>
          {trigger?.paused_reason ? (
            <PausedReasonNotice reason={trigger.paused_reason} subject="trigger" />
          ) : null}
          <section className="form-section">
            <div className="form-section__head">
              <h3 className="form-section__title">{t("triggerDialog.work.title")}</h3>
              <span className="form-section__hint">
                {action === "issue"
                  ? t("triggerDialog.work.hint.issue")
                  : t("triggerDialog.work.hint.task")}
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
              placeholder={t("triggerDialog.name.placeholder")}
              maxLength={100}
              autoComplete="off"
            />
            <div className="form-field">
              <span className="form-label" id="trigger-action-label">
                {t("triggerDialog.action.label")}
              </span>
              <SegmentedControl
                label={t("triggerDialog.action.label")}
                aria-labelledby="trigger-action-label"
                size="sm"
                value={action}
                onChange={(value) => setAction(value === "issue" ? "issue" : "task")}
              >
                <SegmentedControlItem value="task" label={t("triggerDialog.action.task")} />
                <SegmentedControlItem value="issue" label={t("triggerDialog.action.issue")} />
              </SegmentedControl>
              <span className="form-hint">
                {action === "issue"
                  ? t("triggerDialog.action.issue.hint")
                  : t("triggerDialog.action.task.hint")}
              </span>
            </div>
            <div className="form-field">
              <TextArea
                label={t("triggerDialog.prompt")}
                isRequired
                controlClassName="prompt-input"
                value={prompt}
                onChange={(value) => {
                  setPrompt(value);
                  setError(null);
                }}
                placeholder={t("triggerDialog.prompt.placeholder", {
                  pipeline: "{{payload.pipeline.id}}",
                  ref: "{{payload.ref}}",
                })}
                rows={5}
                aria-describedby={promptHint}
              />
              {/* A sibling hint, not the field's description: the placeholders keep their code face. */}
              <span className="form-hint" id={promptHint}>
                {tRich("triggerDialog.prompt.hint", {
                  field: <code>{"{{payload.path.to.field}}"}</code>,
                  body: <code>{"{{payload}}"}</code>,
                })}
              </span>
            </div>
          </section>

          <section className="form-section">
            <div className="form-section__head">
              <h3 className="form-section__title">{t("triggerDialog.source.title")}</h3>
              <span className="form-section__hint">
                {t("triggerDialog.source.hint")}
              </span>
            </div>
            <div className="form-grid">
              <Selector
                label={t("triggerDialog.template.label")}
                description={
                  selectedTemplate
                    ? t("triggerDialog.template.selected", { name: selectedTemplate.name })
                    : t("triggerDialog.template.none")
                }
                value={templateId}
                onChange={(value) => applyTemplate(value)}
                options={[
                  { value: "", label: t("triggerDialog.template.noTemplate") },
                  ...templates.map((template: Template) => ({ value: template.id, label: template.name })),
                ]}
              />
            </div>
          </section>

          {trigger?.kept_settings ? (
            <KeptSettingsSection
              kept={trigger.kept_settings}
              subject="trigger"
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
              <h3 className="form-section__title">{t("triggerDialog.execution.title")}</h3>
              <span className="form-section__hint">
                {action === "issue"
                  ? t("triggerDialog.execution.hint.issue")
                  : t("triggerDialog.execution.hint.task")}
              </span>
            </div>
            <div className="form-grid">
              <Selector
                label={t("triggerDialog.agent")}
                value={agentKind}
                onChange={(value) => {
                  if (value !== agentKind) {
                    startModel(value, selectedTemplate);
                  }
                  setAgentKind(value);
                  setError(null);
                }}
                options={[
                  { value: "", label: t("triggerDialog.agent.default") },
                  ...agents.map((agent) => ({ value: agent.kind, label: agent.installed ? agent.label : t("triggerDialog.agent.notInstalled", { label: agent.label }), disabled: !agent.installed })),
                ]}
              />
              <div className="form-field">
                <span className="form-label">{t("triggerDialog.workingDirectory")}</span>
                <p className="form-hint form-hint--fixed">
                  {t("triggerDialog.workingDirectory.note")}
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
              runs="triggered"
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
                  ? t("triggerDialog.permission.noteEdit")
                  : t("triggerDialog.permission.noteNew")
              }
            />
            <CheckboxInput
              size="sm"
              label={t("triggerDialog.worktree.label")}
              description={
                worktreesEnabled
                  ? t("triggerDialog.worktree.on")
                  : t("triggerDialog.worktree.disabled")
              }
              value={worktreesEnabled && worktree}
              onChange={(checked) => setWorktree(checked)}
              isDisabled={!worktreesEnabled}
              className="checkbox-row"
            />
          </section>

          <section className="form-section">
            <div className="form-section__head">
              <h3 className="form-section__title">{t("triggerDialog.guards.title")}</h3>
              <span className="form-section__hint">
                {t("triggerDialog.guards.hint")}
              </span>
            </div>
            <CheckboxInput
              size="sm"
              label={t("triggerDialog.enabled.label")}
              description={
                enabled
                  ? action === "issue"
                    ? t("triggerDialog.enabled.on.issue")
                    : t("triggerDialog.enabled.on.task")
                  : t("triggerDialog.enabled.off")
              }
              value={enabled}
              onChange={(checked) => setEnabled(checked)}
              className="checkbox-row"
            />
            <CheckboxInput
              size="sm"
              label={
                action === "issue"
                  ? t("triggerDialog.skip.label.issue")
                  : t("triggerDialog.skip.label.task")
              }
              description={
                action === "issue"
                  ? skipWhileActive
                    ? t("triggerDialog.skip.on.issue")
                    : t("triggerDialog.skip.off.issue")
                  : skipWhileActive
                    ? t("triggerDialog.skip.on.task")
                    : t("triggerDialog.skip.off.task")
              }
              value={skipWhileActive}
              onChange={(checked) => setSkipWhileActive(checked)}
              className="checkbox-row"
            />
            <NumberInput
              label={t("triggerDialog.interval.label")}
              description={
                intervalValid && intervalValue > 0
                  ? t("triggerDialog.interval.on", {
                      duration: formatDurationSeconds(intervalValue),
                    })
                  : t("triggerDialog.interval.off")
              }
              containerClassName="trigger-dialog__interval"
              value={minInterval}
              onChange={(value) => {
                setMinInterval(value);
                setError(null);
              }}
              min={0}
              max={MAX_MIN_INTERVAL_SECONDS}
              isIntegerOnly
              placeholder="0"
              status={intervalValid ? undefined : { type: "error" }}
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
