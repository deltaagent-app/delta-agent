import { useEffect, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import {
  errorMessage,
  getAgents,
  getSettings,
  listAgentAccounts,
  agentSupportsEffort,
  agentSupportsModel,
  startIssue,
  type IssueDetail,
  type PermissionMode,
  type StartIssueInput,
  type Task,
} from "../lib/api";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { useProject } from "../lib/project";
import {
  accountModelRule,
  agentAccountRef,
  agentAccountRefLabel,
  claudeModelAccountFor,
  defaultAccountForKind,
  findAgentAccount,
  modelRuleProblem,
  modelRuleProblemMessage,
  platformsForAccount,
  resolvePlatformForAccount,
  startingModel,
  taskAgentAccountValue,
  type AgentAccountRef,
} from "../lib/agentAccounts";
import { AgentAccountFields } from "./AgentAccountFields";
import { AgentModelFields } from "./AgentModelFields";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { KeyHint } from "./KeyHint";
import { PermissionModeField, inheritedPermission } from "./PermissionModeField";
import { TaskSandboxFields } from "./TaskSandboxFields";
import { emptyTaskSandbox, taskSandboxInput } from "../lib/taskSandbox";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { VStack } from "@astryxdesign/core/VStack";

interface IssueErrors {
  account?: string;
  model?: string;
}

/**
 * Start an issue: brief an agent with it. The task goes through the normal
 * create path (queue, context, worktree) and carries the issue.
 */
export function StartIssueDialog({
  open,
  issue,
  onClose,
  onStarted,
}: {
  open: boolean;
  issue: IssueDetail;
  onClose: () => void;
  onStarted: (task: Task) => void;
}): ReactNode {
  const agentsApi = useApi((signal) => getAgents(signal), [open], { enabled: open });
  const settingsApi = useApi((signal) => getSettings(signal), [open], { enabled: open });
  const accountsApi = useApi((signal) => listAgentAccounts(signal), [open], {
    enabled: open,
  });

  /** Agent platform: the account's default unless overridden. */
  const [agent, setAgent] = useState("");
  const [accountChoice, setAccountChoice] = useState<AgentAccountRef | null>(null);
  const account = accountChoice ?? agentAccountRef("", "");
  const platformTouchedRef = useRef(false);
  const accountInitRef = useRef(false);
  const accountRef = useRef<HTMLButtonElement | null>(null);
  /** Model and effort for the task: "" is the agent CLI's own default. */
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  /** Edited by hand; the account's default stops applying. */
  const modelTouchedRef = useRef(false);
  /** "" follows the project's default. */
  const [permissionMode, setPermissionMode] = useState<PermissionMode | "">("");
  const [sandbox, setSandbox] = useState(emptyTaskSandbox);
  const [brief, setBrief] = useState("");
  const [fieldErrors, setFieldErrors] = useState<IssueErrors>({});
  const [autostart, setAutostart] = useState(true);
  const [worktree, setWorktree] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const allAgents = agentsApi.data?.agents ?? [];
  const accounts = accountsApi.data?.accounts;
  const accountsReady = Boolean(accountsApi.data && agentsApi.data);
  const worktreesEnabled = settingsApi.data?.worktrees_enabled === true;
  // Only a git checkout with a commit can branch a worktree; the server reports it.
  const { project } = useProject();
  const canWorktree = worktreesEnabled && project?.git === true;

  useEffect(() => {
    if (!open) return;
    setBrief(issue.description.trim() || issue.title);
    setAutostart(true);
    setError(null);
    setFieldErrors({});
    setAgent("");
    setAccountChoice(null);
    platformTouchedRef.current = false;
    accountInitRef.current = false;
    setModel("");
    setEffort("");
    modelTouchedRef.current = false;
    setPermissionMode("");
    setSandbox(emptyTaskSandbox);
    // Reset when the dialog opens for this issue.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, issue.id]);

  // A new task runs in its own worktree where the project can branch one.
  useEffect(() => {
    setWorktree(canWorktree);
  }, [canWorktree]);

  const selectedAccount = findAgentAccount(accounts, account);
  const accountMissing = Boolean(accounts && account.kind && !selectedAccount);
  const selectedAgent = allAgents.find((item) => item.kind === agent);
  const modelRule = accountModelRule(agent, account);

  // Start on the account of the configured default platform, else the first
  // usable account.
  useEffect(() => {
    if (!open) {
      accountInitRef.current = false;
      return;
    }
    if (!accountsReady || accountInitRef.current) return;
    accountInitRef.current = true;
    setAccountChoice(defaultAccountForKind(settingsApi.data?.default_agent, accounts ?? [], allAgents));
  }, [open, accountsReady, accounts, allAgents, settingsApi.data?.default_agent]);

  // The platform follows the account's default unless picked by hand.
  useEffect(() => {
    if (!open || !accountsReady || !accountInitRef.current || !account.kind) return;
    const available = platformsForAccount(selectedAccount, account, allAgents);
    let target: string;
    if (platformTouchedRef.current && agent && available.includes(agent)) {
      target = agent;
    } else if (platformTouchedRef.current && agent) {
      platformTouchedRef.current = false;
      target = resolvePlatformForAccount(selectedAccount, account, allAgents);
    } else {
      target = resolvePlatformForAccount(selectedAccount, account, allAgents);
    }
    if (target === agent) return;
    const rule = accountModelRule(target, account);
    if (modelRuleProblem(rule, model)) {
      modelTouchedRef.current = false;
      setModel("");
      setEffort("");
    }
    setAgent(target);
  }, [open, accountsReady, selectedAccount, account, agent, allAgents, model]);

  // Until edited by hand, model and effort follow the account's default,
  // filtered by what the account accepts.
  useEffect(() => {
    if (!open || !accountsReady || !accountInitRef.current || !account.kind) return;
    if (modelTouchedRef.current) return;
    const { model: nextModel, effort: nextEffort } = startingModel(
      agent,
      account,
      selectedAccount,
      undefined,
      undefined,
    );
    if (model !== nextModel) setModel(nextModel);
    if (effort !== nextEffort) setEffort(nextEffort);
  }, [open, accountsReady, agent, account, selectedAccount, model, effort]);

  const chooseAccount = (next: AgentAccountRef) => {
    platformTouchedRef.current = false;
    const nextAccount = findAgentAccount(accounts, next);
    const nextPlatform = resolvePlatformForAccount(nextAccount, next, allAgents);
    const rule = accountModelRule(nextPlatform, next);
    if (modelRuleProblem(rule, model)) {
      modelTouchedRef.current = false;
      setModel("");
      setEffort("");
    }
    setAccountChoice(next);
    setAgent(nextPlatform);
    setFieldErrors({});
    setError(null);
  };

  const choosePlatform = (next: string) => {
    platformTouchedRef.current = true;
    const rule = accountModelRule(next, account);
    if (modelRuleProblem(rule, model)) {
      modelTouchedRef.current = false;
      setModel("");
      setEffort("");
    }
    setAgent(next);
    setFieldErrors((errors) => ({ ...errors, model: undefined }));
    setError(null);
  };

  const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/i.test(navigator.platform);

  const submit = async () => {
    if (busy) return;
    if (!brief.trim()) {
      setError(t("startIssueDialog.error.noBrief"));
      return;
    }
    const errors: IssueErrors = {};
    if (!account.kind) {
      errors.account = t("startIssueDialog.error.noAccount");
    } else if (accountMissing) {
      errors.account = t("startIssueDialog.error.accountMissing", {
        account: agentAccountRefLabel(account),
      });
    }
    if (!agent) {
      setError(t("startIssueDialog.error.noPlatform"));
    } else {
      setError(null);
    }
    if (modelRuleProblem(modelRule, model)) {
      errors.model = modelRuleProblemMessage(modelRule, model);
    }
    setFieldErrors(errors);
    if (errors.account) {
      accountRef.current?.focus();
      return;
    }
    if (!agent || errors.model) return;
    setBusy(true);
    setError(null);
    const input: StartIssueInput = {
      prompt: brief,
      autostart,
      // Absent lets the server decide where the form cannot offer the choice.
      ...(canWorktree ? { worktree } : {}),
    };
    // Explicit whenever known, so the chosen account and platform win over
    // any defaults the server would otherwise resolve.
    input.agent_kind = agent;
    input.agent_account = taskAgentAccountValue(account);
    if (agentSupportsModel(selectedAgent)) input.agent_model = model.trim();
    if (agentSupportsEffort(selectedAgent)) input.agent_effort = effort;
    // Absent inherits the project's default.
    if (permissionMode) input.permission_mode = permissionMode;
    if (project?.sandbox) input.sandbox = taskSandboxInput(sandbox);
    try {
      const result = await startIssue(issue.id, input);
      onStarted(result.task);
    } catch (startError) {
      setError(errorMessage(startError));
    } finally {
      setBusy(false);
    }
  };

  const onKeyDown = (event: KeyboardEvent) => {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      void submit();
    }
  };

  // Triage waits for a person's accept; review and closed ones are finished.
  const openSubIssues = issue.children.filter((child) =>
    ["backlog", "todo", "in_progress"].includes(child.status),
  ).length;

  const submitLabel = busy
    ? t("common.starting")
    : autostart
      ? t("startIssueDialog.start")
      : t("startIssueDialog.queue");

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={t("startIssueDialog.title", { identifier: issue.identifier })}
      description={
        openSubIssues
          ? t("startIssueDialog.descriptionSubIssues", { count: openSubIssues })
          : t("startIssueDialog.description")
      }
      width={600}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={submitLabel}
            variant="primary"
            type="submit"
            form="start-issue-form"
            isDisabled={busy || !agent}
            aria-busy={busy}
          >
            {submitLabel}
            {busy ? null : <KeyHint>{isMac ? "⌘↵" : "Ctrl ↵"}</KeyHint>}
          </Button>
        </>
      }
    >
      <form
        id="start-issue-form"
        onSubmit={(event) => {
          event.preventDefault();
          void submit();
        }}
        onKeyDown={onKeyDown}
      >
        <VStack gap={4}>
          <AgentAccountFields
            projectId={issue.project_id}
            accounts={accounts}
            agents={allAgents}
            account={account}
            platform={agent}
            onAccountChange={chooseAccount}
            onPlatformChange={choosePlatform}
            disabled={busy}
            loadError={accountsApi.error}
            onRetry={accountsApi.refresh}
            accountRef={accountRef}
            fieldError={fieldErrors.account}
          />

          <AgentModelFields
            paidBy={account}
            agent={selectedAgent}
            projectId={issue.project_id}
            runnerId={project?.runner_id}
            account={claudeModelAccountFor(agent, account, accountMissing)}
            modelRule={modelRule}
            fieldError={fieldErrors.model}
            value={{ model, effort }}
            onChange={(next) => {
              modelTouchedRef.current = true;
              setModel(next.model);
              setEffort(next.effort);
              setFieldErrors((errors) => ({ ...errors, model: undefined }));
            }}
            disabled={busy}
          />

          {agent ? (
            <PermissionModeField
              value={permissionMode}
              onChange={setPermissionMode}
              inherit={inheritedPermission({ project })}
              agentKind={agent}
              sandboxed={project?.sandbox}
              disabled={busy}
              isOptional
            />
          ) : null}

          <TextArea
            label={t("startIssueDialog.brief.label")}
            description={t("startIssueDialog.brief.description", { identifier: issue.identifier })}
            controlClassName="prompt-input start-issue__brief"
            hasAutoFocus
            rows={8}
            value={brief}
            onChange={(value) => setBrief(value)}
            isDisabled={busy}
          />

          <TaskSandboxFields project={project} value={sandbox} onChange={setSandbox} disabled={busy} />

          <div className="start-issue__toggles">
            <CheckboxInput
              size="sm"
              label={t("startIssueDialog.worktree.label")}
              description={
                canWorktree
                  ? worktree
                    ? t("startIssueDialog.worktree.on")
                    : t("startIssueDialog.worktree.off")
                  : worktreesEnabled
                    ? t("startIssueDialog.worktree.notGit")
                    : t("startIssueDialog.worktree.disabled")
              }
              value={canWorktree && worktree}
              onChange={(checked) => setWorktree(checked)}
              isDisabled={!canWorktree || busy}
              className="checkbox-row"
            />
            <CheckboxInput
              size="sm"
              label={t("startIssueDialog.autostart.label")}
              description={t("startIssueDialog.autostart.description")}
              value={autostart}
              onChange={(checked) => setAutostart(checked)}
              isDisabled={busy}
              className="checkbox-row"
            />
          </div>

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
