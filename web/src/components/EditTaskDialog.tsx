import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import {
  errorMessage,
  getAgents,
  getProfile,
  getSettings,
  getTemplates,
  listAgentAccounts,
  listMemories,
  listRubrics,
  listSkills,
  updateTask,
  type PermissionMode,
  type Task,
  type UpdateTaskInput,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { t, tRich } from "../i18n";
import {
  accountModelRule,
  accountSupportsPlatform,
  claudeModelAccountFor,
  findAgentAccount,
  modelMatchesRule,
  modelRuleProblem,
  modelRuleProblemMessage,
  resolvePlatformForAccount,
  startingModel,
  sameAgentAccount,
  taskAgentAccountValue,
  taskPlanAccount,
  type AgentAccountRef,
} from "../lib/agentAccounts";
import { keptFromAgent } from "../lib/namedAgents";
import { useProject } from "../lib/project";
import { taskSandboxChange, taskSandboxDraft, type TaskSandboxDraft } from "../lib/taskSandbox";
import { AgentModelFields } from "./AgentModelFields";
import { AgentAccountFields } from "./AgentAccountFields";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { KeptSettingsSection } from "./KeptSettings";
import { KeyHint } from "./KeyHint";
import { PermissionModeField } from "./PermissionModeField";
import { TaskContextPickers } from "./TaskContextPickers";
import { TaskSandboxFields } from "./TaskSandboxFields";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";

const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/i.test(navigator.platform);

interface Draft {
  title: string;
  prompt: string;
  /** Take off what the task has from an archived agent. */
  keptRemoved: boolean;
  account: AgentAccountRef;
  platform: string;
  agentModel: string;
  agentEffort: string;
  permissionMode: PermissionMode | "";
  sandbox: TaskSandboxDraft;
  skillIds: string[];
  memoryIds: string[];
  rubricId: string;
  dependsOn: string;
  autostart: boolean;
  worktree: boolean;
}

interface TouchedAgentFields {
  platform: boolean;
  model: boolean;
  account: boolean;
}

interface AgentErrors {
  account?: string;
  platform?: string;
  model?: string;
}

function draftOf(task: Task): Draft {
  return {
    title: task.title,
    prompt: task.prompt,
    keptRemoved: false,
    account: taskPlanAccount(task),
    platform: task.agent_kind,
    agentModel: task.agent_model ?? "",
    agentEffort: task.agent_effort ?? "",
    permissionMode: task.permission_mode ?? "",
    sandbox: taskSandboxDraft(task.sandbox),
    skillIds: [...(task.context_inputs?.skill_ids ?? [])],
    memoryIds: [...(task.context_inputs?.memory_ids ?? [])],
    rubricId: task.rubric_id ?? "",
    dependsOn: task.depends_on ?? "",
    autostart: task.auto_start === true,
    worktree: task.worktree === true,
  };
}

function sameStringList(left: string[], right: string[]): boolean {
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

/** The fields that changed, in the PATCH /api/tasks/{id} shape. */
function patchOf(
  task: Task,
  draft: Draft,
  queued: boolean,
  sandboxed: boolean,
  touched: TouchedAgentFields,
): UpdateTaskInput {
  const before = draftOf(task);
  const patch: UpdateTaskInput = {};
  if (draft.title.trim() !== before.title) patch.title = draft.title.trim();
  if (!queued) return patch;
  if (draft.prompt.trim() !== before.prompt) patch.prompt = draft.prompt.trim();
  if (draft.keptRemoved) patch.profile_id = "";
  const platformChanged = draft.platform !== before.platform;
  const accountChanged = !sameAgentAccount(draft.account, before.account);
  const modelChanged =
    draft.agentModel !== before.agentModel || draft.agentEffort !== before.agentEffort;
  if (platformChanged) patch.agent_kind = draft.platform;
  // Send the model/effort that the form now shows whenever the agent choice or
  // a hand edit changed; otherwise an account switch could keep a model that
  // belongs to another account. A hand edit reverted to the stored value is
  // not a change.
  if (platformChanged || accountChanged || modelChanged) {
    patch.agent_model = draft.agentModel;
    patch.agent_effort = draft.agentEffort;
  }
  // An explicit account is sent for a hand pick or a platform switch, never
  // for unrelated edits: a missing stored Claude account keeps its config dir.
  if (platformChanged || accountChanged || touched.account) {
    patch.agent_account = taskAgentAccountValue(draft.account);
  }
  if (draft.permissionMode && draft.permissionMode !== before.permissionMode) {
    patch.permission_mode = draft.permissionMode;
  }
  const sandbox = sandboxed ? taskSandboxChange(task.sandbox, draft.sandbox) : undefined;
  if (sandbox) patch.sandbox = sandbox;
  if (!sameStringList(draft.skillIds, before.skillIds)) patch.skill_ids = draft.skillIds;
  if (!sameStringList(draft.memoryIds, before.memoryIds)) patch.memory_ids = draft.memoryIds;
  if (draft.rubricId !== before.rubricId) patch.rubric_id = draft.rubricId;
  if (draft.dependsOn.trim() !== before.dependsOn) patch.depends_on = draft.dependsOn.trim();
  if (draft.autostart !== before.autostart) patch.autostart = draft.autostart;
  if (draft.worktree !== before.worktree) patch.worktree = draft.worktree;
  return patch;
}

/**
 * Edits a queued task before the queue admits it: brief, title, account,
 * platform, model, permission mode, sandbox hosts and limits, skills,
 * memories, rubric, dependency, autostart and worktree, and whether it keeps
 * the settings of the archived
 * agent it was made with. Any other task can only be renamed; its
 * brief has already been delivered.
 */
export function EditTaskDialog({
  open,
  task,
  onClose,
  onSaved,
}: {
  open: boolean;
  task: Task;
  onClose: () => void;
  onSaved: (task: Task) => void;
}): ReactNode {
  const queued = task.status === "queued";
  const { projects } = useProject();
  const project = projects.find((item) => item.id === task.project_id);
  const [draft, setDraft] = useState<Draft>(() => draftOf(task));
  const [agentErrors, setAgentErrors] = useState<AgentErrors>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const touchedRef = useRef<TouchedAgentFields>({ platform: false, model: false, account: false });
  const accountRef = useRef<HTMLButtonElement | null>(null);

  // A fresh draft each time the dialog opens, from the task as it is now.
  useEffect(() => {
    if (open) {
      setDraft(draftOf(task));
      touchedRef.current = { platform: false, model: false, account: false };
      setAgentErrors({});
      setError(null);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const enabled = open && queued;
  const agentsApi = useApi((signal) => getAgents(signal), [enabled], { enabled });
  const settingsApi = useApi((signal) => getSettings(signal), [enabled], { enabled });
  const templatesApi = useApi((signal) => getTemplates(signal), [enabled, task.template_id], {
    enabled: enabled && Boolean(task.template_id),
  });
  // A task briefed before the upgrade names its agent; a schedule's or
  // trigger's carries the settings themselves.
  const ownKept = task.context_inputs?.kept;
  const agentId = ownKept ? undefined : task.profile_id;
  const agentApi = useApi((signal) => getProfile(agentId ?? "", signal), [enabled, agentId], {
    enabled: enabled && Boolean(agentId),
  });
  const skillsApi = useApi((signal) => listSkills(true, undefined, signal), [enabled], {
    enabled,
  });
  const memoriesApi = useApi((signal) => listMemories({ include_archived: true }, signal), [enabled], {
    enabled,
  });
  const rubricsApi = useApi((signal) => listRubrics(true, undefined, signal), [enabled], {
    enabled,
  });
  const accountsApi = useApi((signal) => listAgentAccounts(signal), [enabled], { enabled });

  const allAgents = agentsApi.data?.agents ?? [];
  const selectedAgent = allAgents.find((item) => item.kind === draft.platform);
  const accounts = accountsApi.data?.accounts;
  const selectedAccount = findAgentAccount(accounts, draft.account);
  const accountMissing = Boolean(accounts && draft.account.kind && !selectedAccount);
  const storedKept = ownKept ?? (agentApi.data ? keptFromAgent(agentApi.data) : undefined);
  const kept = draft.keptRemoved ? undefined : storedKept;
  const selectedTemplate = (templatesApi.data?.templates ?? []).find(
    (template) => template.id === task.template_id,
  );
  const skills = (skillsApi.data?.skills ?? []).filter(
    (skill) => !skill.archived || draft.skillIds.includes(skill.id),
  );
  const memories = (memoriesApi.data?.memories ?? []).filter(
    (memory) => !memory.archived || draft.memoryIds.includes(memory.id),
  );
  const rubrics = (rubricsApi.data?.rubrics ?? []).filter(
    (rubric) => !rubric.archived || draft.rubricId === rubric.id,
  );
  const storedConfigDir = task.agent_config_dir?.trim();
  const worktreesEnabled = settingsApi.data?.worktrees_enabled === true;
  const modelRule = accountModelRule(draft.platform, draft.account);
  // Keep the existing task's platform selectable even when uninstalled, but
  // only while it is one the selected account can run on.
  const platformInclude = [task.agent_kind, draft.platform].filter(
    (kind, index, all) =>
      Boolean(kind) && all.indexOf(kind) === index && accountSupportsPlatform(selectedAccount, draft.account, kind),
  );
  const patch = patchOf(task, draft, queued, project?.sandbox === true, touchedRef.current);
  const dirty = Object.keys(patch).length > 0;
  const set = (next: Partial<Draft>) => setDraft((current) => ({ ...current, ...next }));
  const setKeptRemoved = (keptRemoved: boolean) => {
    setDraft((current) => {
      const own = storedKept?.rubric_id ?? "";
      const next: Draft = {
        ...current,
        keptRemoved,
        // A rubric that came with the settings goes and comes back with them.
        rubricId: current.rubricId === (keptRemoved ? own : "") ? (keptRemoved ? "" : own) : current.rubricId,
      };
      // After a platform switch, an untouched model follows what still counts.
      if (current.platform === task.agent_kind || touchedRef.current.model) return next;
      const start = startingModel(
        current.platform,
        current.account,
        findAgentAccount(accounts, current.account),
        selectedTemplate,
        keptRemoved ? undefined : storedKept,
      );
      return { ...next, agentModel: start.model, agentEffort: start.effort };
    });
  };

  const reconcileModel = (
    current: Draft,
    nextPlatform: string,
    nextAccount: AgentAccountRef,
  ): { agentModel: string; agentEffort: string } => {
    const rule = accountModelRule(nextPlatform, nextAccount);
    const unset = !current.agentModel && !current.agentEffort;
    if (!unset && modelMatchesRule(rule, current.agentModel)) {
      return { agentModel: current.agentModel, agentEffort: current.agentEffort };
    }
    const start = startingModel(
      nextPlatform,
      nextAccount,
      findAgentAccount(accounts, nextAccount),
      selectedTemplate,
      kept,
    );
    return { agentModel: start.model, agentEffort: start.effort };
  };

  const chooseAccount = (next: AgentAccountRef) => {
    touchedRef.current.account = true;
    touchedRef.current.model = false;
    const nextAccount = findAgentAccount(accounts, next);
    const nextPlatform = resolvePlatformForAccount(nextAccount, next, allAgents);
    setDraft((current) => ({
      ...current,
      account: next,
      platform: nextPlatform,
      ...reconcileModel(current, nextPlatform, next),
    }));
    setAgentErrors({});
  };

  const choosePlatform = (next: string) => {
    touchedRef.current.platform = true;
    touchedRef.current.model = false;
    setDraft((current) => ({
      ...current,
      platform: next,
      ...reconcileModel(current, next, current.account),
    }));
    setAgentErrors({});
  };

  const submit = async (event?: FormEvent) => {
    event?.preventDefault();
    if (busy) return;
    if (!draft.title.trim()) {
      setError(t("editTaskDialog.error.title"));
      return;
    }
    if (queued && !draft.prompt.trim()) {
      setError(t("editTaskDialog.error.brief"));
      return;
    }
    if (queued) {
      const errors: AgentErrors = {};
      const platformChanged = draft.platform !== task.agent_kind;
      const accountChanged = !sameAgentAccount(draft.account, draftOf(task).account);
      if (!draft.platform) errors.platform = t("editTaskDialog.error.noPlatform");
      if (accountMissing && (touchedRef.current.account || touchedRef.current.platform || platformChanged)) {
        errors.account = t("editTaskDialog.error.accountMissing");
      }
      if (
        touchedRef.current.account ||
        touchedRef.current.platform ||
        touchedRef.current.model ||
        platformChanged ||
        accountChanged
      ) {
        if (modelRuleProblem(modelRule, draft.agentModel)) {
          errors.model = modelRuleProblemMessage(modelRule, draft.agentModel);
        }
      }
      setAgentErrors(errors);
      if (Object.keys(errors).length) {
        if (errors.account) accountRef.current?.focus();
        return;
      }
    }
    if (!dirty) {
      onClose();
      return;
    }
    setBusy(true);
    setError(null);
    try {
      onSaved(await updateTask(task.id, patch));
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  const submitOnModEnter = (event: KeyboardEvent) => {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      void submit();
    }
  };

  const saveLabel = busy
    ? t("common.saving")
    : queued
      ? t("editTaskDialog.save")
      : t("editTaskDialog.rename");

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={queued ? t("editTaskDialog.title.edit") : t("editTaskDialog.title.rename")}
      description={
        queued
          ? t(task.question ? "editTaskDialog.description.question" : "editTaskDialog.description.edit")
          : t("editTaskDialog.description.rename")
      }
      width={queued ? 760 : 480}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={saveLabel}
            variant="primary"
            type="submit"
            form="edit-task-form"
            isDisabled={busy || !dirty}
          >
            {saveLabel}
            {busy ? null : <KeyHint>{isMac ? "⌘↵" : "Ctrl ↵"}</KeyHint>}
          </Button>
        </>
      }
    >
      <form id="edit-task-form" onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={4}>
          <TextInput
            label={t("common.field.title")}
            value={draft.title}
            onChange={(value) => set({ title: value })}
            onKeyDown={submitOnModEnter}
            maxLength={140}
            hasAutoFocus={!queued}
            aria-invalid={!draft.title.trim()}
          />

          {queued ? (
            <>
              <TextArea
                label={t("editTaskDialog.brief.label")}
                controlClassName="prompt-input"
                value={draft.prompt}
                onChange={(value) => set({ prompt: value })}
                onKeyDown={submitOnModEnter}
                rows={7}
                hasAutoFocus
                aria-invalid={!draft.prompt.trim()}
              />

              <TextInput
                label={t("editTaskDialog.waitsFor.label")}
                isOptional
                controlClassName="input--mono"
                value={draft.dependsOn}
                onChange={(value) => set({ dependsOn: value })}
                onKeyDown={submitOnModEnter}
                placeholder={t("editTaskDialog.waitsFor.placeholder")}
                hasSpellCheck={false}
              />

              {storedKept ? (
                <KeptSettingsSection
                  kept={storedKept}
                  subject="task"
                  removed={draft.keptRemoved}
                  onRemovedChange={setKeptRemoved}
                  disabled={busy}
                />
              ) : null}

              <AgentAccountFields
                projectId={task.project_id}
                accounts={accounts}
                agents={allAgents}
                account={draft.account}
                platform={draft.platform}
                onAccountChange={chooseAccount}
                onPlatformChange={choosePlatform}
                disabled={busy}
                loadError={accountsApi.error}
                onRetry={accountsApi.refresh}
                accountRef={accountRef}
                fieldError={agentErrors.account}
                platformInclude={platformInclude}
                missingNote={
                  storedConfigDir
                    ? tRich("editTaskDialog.missingAccount", {
                        hasDir: "yes",
                        dir: <span className="mono">{storedConfigDir}</span>,
                      })
                    : t("editTaskDialog.missingAccount.configLess")
                }
              />
              {agentErrors.platform ? <p className="field-error">{agentErrors.platform}</p> : null}

              <AgentModelFields
                paidBy={draft.account}
                agent={selectedAgent}
                projectId={task.project_id}
                runnerId={task.runner_id}
                account={claudeModelAccountFor(draft.platform, draft.account, accountMissing)}
                modelRule={modelRule}
                fieldError={agentErrors.model}
                value={{ model: draft.agentModel, effort: draft.agentEffort }}
                onChange={(next) => {
                  touchedRef.current.model = true;
                  set({ agentModel: next.model, agentEffort: next.effort });
                  setAgentErrors((errors) => ({ ...errors, model: undefined }));
                }}
                disabled={busy}
              />

              {task.question ? (
                <p className="edit-task__question">{t("editTaskDialog.question")}</p>
              ) : (
                <PermissionModeField
                  value={draft.permissionMode}
                  onChange={(permissionMode) => set({ permissionMode })}
                  agentKind={draft.platform}
                  sandboxed={project?.sandbox}
                  disabled={busy}
                />
              )}

              <TaskSandboxFields
                project={project}
                saved={task.sandbox}
                value={draft.sandbox}
                onChange={(sandbox) => set({ sandbox })}
                disabled={busy}
              />

              {task.question ? null : (
                <TaskContextPickers
                  skills={skills}
                  memories={memories}
                  rubrics={rubrics}
                  skillIds={draft.skillIds}
                  memoryIds={draft.memoryIds}
                  rubricId={draft.rubricId}
                  kept={kept}
                  repoPath={task.repo_path}
                  skillsLoading={skillsApi.loading && !skillsApi.data}
                  memoriesLoading={memoriesApi.loading && !memoriesApi.data}
                  rubricsLoading={rubricsApi.loading && !rubricsApi.data}
                  disabled={busy}
                  onSkillIdsChange={(skillIds) => set({ skillIds })}
                  onMemoryIdsChange={(memoryIds) => set({ memoryIds })}
                  onRubricIdChange={(rubricId) => set({ rubricId })}
                />
              )}

              <div className="edit-task__toggles">
                <CheckboxInput
                  size="sm"
                  label={t("editTaskDialog.autostart.label")}
                  description={t("editTaskDialog.autostart.description")}
                  value={draft.autostart}
                  onChange={(checked) => set({ autostart: checked })}
                  isDisabled={busy}
                  className="checkbox-row"
                />
                {task.question ? null : (
                  <CheckboxInput
                    size="sm"
                    label={t("editTaskDialog.worktree.label")}
                    description={
                      worktreesEnabled
                        ? t("editTaskDialog.worktree.on")
                        : t("editTaskDialog.worktree.off")
                    }
                    value={worktreesEnabled && draft.worktree}
                    onChange={(checked) => set({ worktree: checked })}
                    isDisabled={!worktreesEnabled || busy}
                    className="checkbox-row"
                  />
                )}
              </div>
            </>
          ) : null}

          {error ? (
            <div className="form-error-banner" role="alert">
              <Icon name="warning" size={14} />
              {error}
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
