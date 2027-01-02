import { useViewer, canOperate } from "../lib/viewer";
import { useState, type FormEvent, type ReactNode } from "react";
import {
  deleteTemplate,
  errorMessage,
  getAgents,
  getTemplates,
  updateTemplate,
  type ClaudeAccount,
  type PermissionMode,
  type Template,
} from "../lib/api";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { shortId, shortPath } from "../lib/format";
import { useProject } from "../lib/project";
import { AgentModelFields, agentModelSummary } from "./AgentModelFields";
import {
  ClaudeAccountField,
  claudeAccountDefaultStatus,
  claudeAccountId,
  claudeAccountPin,
  runsOnClaudeAccount,
} from "./ClaudeAccountField";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { PermissionModeField, PermissionModeName } from "./PermissionModeField";
import { SkeletonRows } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import { ErrorText } from "./ErrorText";

interface Draft {
  name: string;
  prompt: string;
  repo_path: string;
  agent_kind: string;
  agent_model: string;
  agent_effort: string;
  /** null leaves the layer unpinned; "default" explicitly pins Default. */
  agent_account: string | null;
  worktree: boolean;
  /** "" inherits the project's default. */
  permission_mode: PermissionMode | "";
}

function draftFrom(template: Template): Draft {
  return {
    name: template.name,
    prompt: template.prompt,
    repo_path: template.repo_path ?? "",
    agent_kind: template.agent_kind ?? "",
    agent_model: template.agent_model ?? "",
    agent_effort: template.agent_effort ?? "",
    agent_account: claudeAccountPin(template.agent_account),
    worktree: template.worktree,
    permission_mode: template.permission_mode ?? "",
  };
}

export function TemplateManager({
  worktreesEnabled,
  claudeAccounts: accounts,
  claudeAccountsError,
  onRetryClaudeAccounts,
  onNewTask,
}: {
  worktreesEnabled: boolean;
  /**
   * Settings' own list, so removing an account there flags the templates
   * that pin it at once. undefined while loading or after a failure.
   */
  claudeAccounts: ClaudeAccount[] | undefined;
  claudeAccountsError?: unknown;
  onRetryClaudeAccounts?: () => void;
  onNewTask: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const api = useApi((signal) => getTemplates(signal), []);
  const agentsApi = useApi((signal) => getAgents(signal), []);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [draft, setDraft] = useState<Draft>({
    name: "",
    prompt: "",
    repo_path: "",
    agent_kind: "",
    agent_model: "",
    agent_effort: "",
    agent_account: null,
    worktree: false,
    permission_mode: "",
  });
  const [busy, setBusy] = useState(false);
  const [editError, setEditError] = useState<string | null>(null);
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null);
  const [deleteBusy, setDeleteBusy] = useState<string | null>(null);

  const templates = api.data?.templates ?? [];
  const agentOptions = agentsApi.data?.agents ?? [];
  const { project } = useProject();
  // Claude Code, or OpenCode on a Claude Agent model, runs on an account.
  const draftOnClaudeAccount = runsOnClaudeAccount(draft.agent_kind, draft.agent_model);
  const draftAccount = claudeAccountDefaultStatus(
    draftOnClaudeAccount ? draft.agent_account : null,
    accounts,
  );

  const startEdit = (template: Template) => {
    setEditingId(template.id);
    setDraft(draftFrom(template));
    setEditError(null);
    setConfirmDelete(null);
  };

  const cancelEdit = () => {
    setEditingId(null);
    setEditError(null);
  };

  const save = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!editingId || busy) return;
    if (!draft.name.trim()) {
      setEditError(t("templateManager.error.name"));
      return;
    }
    if (!draft.prompt.trim()) {
      setEditError(t("templateManager.error.prompt"));
      return;
    }
    if (draftAccount.state === "missing") {
      // The server revalidates the stored account on every save.
      setEditError(t("templateManager.error.accountMissing", { id: draftAccount.id }));
      return;
    }
    setBusy(true);
    setEditError(null);
    try {
      const updated = await updateTemplate(editingId, {
        name: draft.name.trim(),
        prompt: draft.prompt.trim(),
        repo_path: draft.repo_path.trim(),
        agent_kind: draft.agent_kind.trim(),
        // A model only means something for a set platform; "" clears it.
        agent_model: draft.agent_kind ? draft.agent_model.trim() : "",
        agent_effort: draft.agent_kind ? draft.agent_effort : "",
        // Always sent: "" leaves this layer unpinned, "default" pins the
        // implicit account, and a kind or model off a Claude account clears
        // the pin.
        agent_account: draftOnClaudeAccount ? (draft.agent_account ?? "") : "",
        worktree: draft.worktree,
        // Always sent: "" clears the template's mode so its tasks inherit.
        permission_mode: draft.permission_mode,
      });
      toast.success(t("templateManager.toast.updated", { name: updated.name }));
      setEditingId(null);
      api.refresh();
    } catch (error) {
      setEditError(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (template: Template) => {
    if (deleteBusy) return;
    setDeleteBusy(template.id);
    try {
      await deleteTemplate(template.id);
      toast.success(t("templateManager.toast.deleted", { name: template.name }));
      setConfirmDelete(null);
      if (editingId === template.id) setEditingId(null);
      api.refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setDeleteBusy(null);
    }
  };

  return (
    <div className="template-manager">
      <div className="template-manager__head">
        <p className="settings-note settings-note--inline">
          {tRich("templateManager.intro", {
            strong: (chunks) => <strong>{chunks}</strong>,
          })}
        </p>
        {operates ? (
          <Button
            label={t("templateManager.createFromTask")}
            variant="ghost"
            size="sm"
            icon={<Icon name="plus" size={13} />}
            onClick={onNewTask}
          />
        ) : null}
      </div>

      {api.error && api.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("templateManager.error.refresh", { error: <ErrorText error={api.error} /> })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {!api.data && api.loading ? (
        <div className="template-list">
          <SkeletonRows rows={3} height={44} />
        </div>
      ) : null}

      {!api.data && api.error ? (
        <EmptyState
          title={t("templateManager.unavailable")}
          body={errorMessage(api.error)}
          action={
            <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
          }
        />
      ) : null}

      {api.data && templates.length === 0 ? (
        <EmptyState
          title={t("templateManager.empty.title")}
          body={t("templateManager.empty.body")}
          action={
            (operates ? <Button label={t("templateManager.newTask")} size="sm" onClick={onNewTask} /> : null)
          }
        />
      ) : null}

      {templates.length ? (
        <ul className="template-list">
          {templates.map((template) => {
            const editing = editingId === template.id;
            return (
              <li className="template-row" key={template.id} data-editing={editing}>
                {editing ? (
                  <form className="template-editor" onSubmit={save}>
                    <div className="template-editor__grid field-row">
                      <TextInput
                        label={t("common.field.name")}
                        value={draft.name}
                        onChange={(value) => setDraft((current) => ({ ...current, name: value }))}
                        maxLength={120}
                        hasAutoFocus
                      />
                      <TextInput
                        label={t("templateManager.field.repository")}
                        controlClassName="repo-custom-input"
                        value={draft.repo_path}
                        onChange={(value) => setDraft((current) => ({ ...current, repo_path: value }))}
                        placeholder={t("templateManager.anyRepository")}
                        hasSpellCheck={false}
                      />
                      <Selector
                        label={t("templateManager.field.agentPlatform")}
                        value={draft.agent_kind}
                        onChange={(value) => setDraft((current) => ({
                            ...current,
                            agent_kind: value,
                            // A model from another agent would be rejected.
                            ...(value === current.agent_kind
                              ? {}
                              : {
                                  agent_model: "",
                                  agent_effort: "",
                                  agent_account: null,
                                }),
                          }))}
                        options={[
                          { value: "", label: t("templateManager.defaultAgent") },
                          ...agentOptions.map((agent) => ({
                            value: agent.kind,
                            label: agent.installed
                              ? agent.label
                              : t("templateManager.agentNotInstalled", { label: agent.label }),
                          })),
                        ]}
                      />
                      <CheckboxInput
                        size="sm"
                        label={t("templateManager.field.worktree")}
                        description={worktreesEnabled
                              ? t("templateManager.field.worktreeOn")
                              : t("templateManager.field.worktreeOff")}
                        value={draft.worktree}
                        isDisabled={!worktreesEnabled}
                        onChange={(checked) => setDraft((current) => ({
                            ...current,
                            worktree: checked,
                          }))}
                        className="checkbox-row template-editor__worktree"
                      />
                    </div>
                    <AgentModelFields
                      paidBy={draftOnClaudeAccount ? { kind: "claude", account: claudeAccountId(draft.agent_account) } : undefined}
                      agent={agentOptions.find((agent) => agent.kind === draft.agent_kind)}
                      account={
                        draft.agent_kind === "claude" && draftAccount.state !== "missing"
                          ? claudeAccountId(draft.agent_account)
                          : undefined
                      }
                      value={{ model: draft.agent_model, effort: draft.agent_effort }}
                      onChange={(next) =>
                        setDraft((current) => ({
                          ...current,
                          agent_model: next.model,
                          agent_effort: next.effort,
                        }))
                      }
                    />
                    {draftOnClaudeAccount ? (
                      <ClaudeAccountField
                        value={draft.agent_account}
                        accounts={accounts}
                        loadError={claudeAccountsError}
                        onRetry={onRetryClaudeAccounts}
                        onChange={(next) => {
                          setDraft((current) => ({
                            ...current,
                            agent_account: claudeAccountPin(next),
                          }));
                          setEditError(null);
                        }}
                        disabled={busy}
                        optional
                        allowInherit
                        srLabel={t("templateManager.account.srLabel")}
                        hint={
                          draftAccount.state === "known"
                            ? draftAccount.account.config_dir.trim()
                              ? t("templateManager.account.hintKnown", {
                                  label: draftAccount.account.label,
                                  dir: draftAccount.account.config_dir,
                                })
                              : t("templateManager.account.hintKnownConfigLess", {
                                  label: draftAccount.account.label,
                                })
                            : draftAccount.state === "default"
                              ? t("templateManager.account.hintDefault")
                              : draftAccount.state === "inherit"
                                ? t("templateManager.account.hintInherit")
                                : undefined
                        }
                        missingNote={t("templateManager.account.missingNote")}
                      />
                    ) : null}
                    <PermissionModeField
                      value={draft.permission_mode}
                      onChange={(next) =>
                        setDraft((current) => ({ ...current, permission_mode: next }))
                      }
                      inherit={{
                        source: t("templateManager.permission.inherit"),
                        mode: project?.permission_mode,
                      }}
                      agentKind={draft.agent_kind || undefined}
                      sandboxed={project?.sandbox}
                      disabled={busy}
                      isOptional
                    />
                    <TextArea
                      label={t("templateManager.field.prompt")}
                      controlClassName="template-editor__prompt"
                      value={draft.prompt}
                      onChange={(value) => setDraft((current) => ({ ...current, prompt: value }))}
                      rows={6}
                    />
                    {editError ? (
                      <div className="form-error-banner" role="alert">
                        <ErrorText message={editError} />
                      </div>
                    ) : null}
                    <div className="template-editor__actions">
                      <Button label={t("common.cancel")} variant="ghost" size="sm" onClick={cancelEdit} />
                      <Button
                        label={busy ? t("common.saving") : t("templateManager.save")}
                        variant="primary"
                        size="sm"
                        type="submit"
                        isDisabled={busy}
                      />
                    </div>
                  </form>
                ) : (
                  <>
                    <div className="template-row__main">
                      <div className="template-row__title">
                        <span>{template.name}</span>
                        <span className="template-row__id mono">{shortId(template.id, 6)}</span>
                      </div>
                      <div className="template-row__meta">
                        <span title={template.repo_path || t("templateManager.anyRepository")}>
                          {template.repo_path ? shortPath(template.repo_path) : t("templateManager.anyRepository")}
                        </span>
                        <span>
                          {template.agent_kind || t("templateManager.row.defaultAgent")}
                          {template.agent_kind &&
                          agentModelSummary(template.agent_model, template.agent_effort)
                            ? ` · ${agentModelSummary(template.agent_model, template.agent_effort)}`
                            : ""}
                        </span>
                        <TemplateAccount template={template} accounts={accounts} />
                        {template.worktree ? (
                          <span className="template-badge">
                            <Icon name="branch" size={10} />
                            {t("templateManager.row.worktree")}
                          </span>
                        ) : null}
                        {template.permission_mode ? (
                          <span className="template-badge">
                            <Icon
                              name={template.permission_mode === "full" ? "warning" : "key"}
                              size={10}
                            />
                            <PermissionModeName mode={template.permission_mode} sandboxed={project?.sandbox} />
                          </span>
                        ) : null}
                        <span>{t("templateManager.row.lines", { count: template.prompt.split("\n").filter(Boolean).length })}</span>
                      </div>
                      <p className="template-row__prompt">{template.prompt}</p>
                    </div>
                    <div className="template-row__actions">
                      {confirmDelete === template.id ? (
                        <>
                          <span className="template-row__confirm">{t("templateManager.row.confirmDelete")}</span>
                          <Button
                            label={deleteBusy === template.id ? t("common.deleting") : t("common.delete")}
                            variant="destructive"
                            size="sm"
                            isDisabled={deleteBusy === template.id}
                            onClick={() => void remove(template)}
                          />
                          <Button
                            label={t("common.cancel")}
                            variant="ghost"
                            size="sm"
                            onClick={() => setConfirmDelete(null)}
                          />
                        </>
                      ) : (
                        <>
                          {operates ? (
                            <IconButton
                              label={t("templateManager.row.edit", { name: template.name })}
                              icon={<Icon name="edit" size={13} />}
                              variant="ghost"
                              size="sm"
                              tooltip={t("templateManager.row.editTooltip")}
                              onClick={() => startEdit(template)}
                              className="template-row__action"
                            />
                          ) : null}
                          {operates ? (
                            <IconButton
                              label={t("templateManager.row.delete", { name: template.name })}
                              icon={<Icon name="trash" size={13} />}
                              variant="ghost"
                              size="sm"
                              tooltip={t("templateManager.row.deleteTooltip")}
                              onClick={() => setConfirmDelete(template.id)}
                              className="template-row__action"
                            />
                          ) : null}
                        </>
                      )}
                    </div>
                  </>
                )}
              </li>
            );
          })}
        </ul>
      ) : null}
    </div>
  );
}

/** The account a template pins, on its row; a removed one is flagged. */
function TemplateAccount({
  template,
  accounts,
}: {
  template: Template;
  accounts: ClaudeAccount[] | undefined;
}): ReactNode {
  if (!runsOnClaudeAccount(template.agent_kind, template.agent_model)) return null;
  const pin = claudeAccountPin(template.agent_account);
  if (!pin) return null;
  const status = claudeAccountDefaultStatus(pin, accounts);
  if (status.state === "missing") {
    return (
      <span
        className="template-badge template-badge--warning"
        title={t("templateManager.row.accountMissingTitle", { id: status.id })}
      >
        <Icon name="warning" size={10} />
        {t("templateManager.row.accountMissing")}
      </span>
    );
  }
  if (status.state === "default") {
    return (
      <span
        className="template-badge"
        title={status.account?.config_dir ?? t("templateManager.row.defaultAccountTitle")}
      >
        {t("templateManager.row.defaultAccount")}
      </span>
    );
  }
  return (
    <span
      className="template-badge"
      title={
        status.state === "known"
          ? status.account.config_dir.trim() || t("templateManager.account.titleConfigLess")
          : pin
      }
    >
      {t("templateManager.row.account", { name: status.state === "known" ? status.account.label : pin })}
    </span>
  );
}
