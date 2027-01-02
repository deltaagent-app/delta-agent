import { useViewer, isAdmin } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import {
  agentSupportsModel,
  createBakeOff,
  createTask,
  createTemplate,
  errorMessage,
  getAgents,
  getRepos,
  getSettings,
  getTemplates,
  listAgentAccounts,
  listMemories,
  listRubrics,
  listSkills,
  listTasks,
  type AgentAccount,
  type AgentInfo,
  type ArtifactRef,
  type BakeOffContenderInput,
  type Memory,
  type PermissionMode,
  type Skill,
  type TaskSummary,
  type Template,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useSetup } from "../lib/setup";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import { useProject } from "../lib/project";
import { useModules } from "../lib/modules";
import { agentLabel, oneLine, formatTokenCount, repoName, shortId, shortPath } from "../lib/format";
import { MAX_BAKE_OFF_CONTENDERS } from "../lib/bakeOffs";
import { AgentModelFields, agentModelSummary } from "./AgentModelFields";
import { AgentAccountFields } from "./AgentAccountFields";
import {
  accountModelRule,
  accountRefOf,
  agentAccountKey,
  agentAccountLabel,
  agentAccountRef,
  agentAccountRefLabel,
  claudeModelAccountFor,
  defaultAccountForKind,
  findAgentAccount,
  layerAccountSelection,
  layerModelDefaults,
  layerPlatform,
  modelMatchesRule,
  modelRuleProblem,
  modelRuleProblemMessage,
  parseAgentAccountKey,
  platformsForAccount,
  resolvePlatformForAccount,
  startingModel,
  sameAgentAccount,
  taskAgentAccountValue,
  visibleAgentAccounts,
  type AgentAccountRef,
} from "../lib/agentAccounts";
import { ContextSettingsFields, parseAutocompactInput } from "./ContextSettingsFields";
import { ArtifactPicker, ArtifactRefChips } from "./ArtifactPicker";
import { ImageAttachButton, PendingImageStrip, pasteImages, useImageDrop } from "./ImageAttachments";
import { useImageAttachments } from "../hooks/useImageAttachments";
import { CapabilityBadges } from "./CapabilityBadges";
import { Dialog } from "./Dialog";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { KeyHint } from "./KeyHint";
import { PermissionModeField, inheritedPermission } from "./PermissionModeField";
import { TaskSandboxFields } from "./TaskSandboxFields";
import { emptyTaskSandbox, taskSandboxInput } from "../lib/taskSandbox";
import { RunnerField, type RunnerPlacement } from "./RunnerField";
import { Skeleton } from "./Skeleton";
import { StatusPill } from "./StatusPill";
import { TaskContextPickers, taskContextSelection } from "./TaskContextPickers";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import { TextInput } from "../lib/astryx";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

interface TouchedFields {
  title: boolean;
  prompt: boolean;
  repo: boolean;
  /** Agent platform picked by hand; account default and the template's stop applying. */
  agent: boolean;
  /** Model or effort edited by hand; the template's defaults stop applying. */
  model: boolean;
  worktree: boolean;
  /** Account picked by hand; the template's account and platform inference stop applying. */
  account: boolean;
  /** Platform core ticked by hand; the configured default stops applying. */
  core: boolean;
}

interface FieldErrors {
  repo?: string;
  agent?: string;
  prompt?: string;
  account?: string;
  model?: string;
}

/**
 * The unsent brief, kept per project in this browser so Escape, a stray click
 * on the scrim or a reload never costs the human what they typed. Cleared when
 * the task is created or with the dialog's Clear link.
 */
interface NewTaskDraft {
  prompt: string;
  title: string;
  /** Agent platform, only when picked by hand. */
  agent: string;
  /** Account key, only when picked by hand. */
  account: string;
}

function draftKey(projectId: string | undefined): string {
  return `platform.newTaskDraft.${projectId ?? "none"}`;
}

function readDraft(key: string): NewTaskDraft | null {
  try {
    const raw = window.localStorage.getItem(key);
    if (!raw) return null;
    const value = JSON.parse(raw) as Partial<NewTaskDraft> | null;
    if (!value || typeof value !== "object") return null;
    const text = (field: unknown) => (typeof field === "string" ? field : "");
    return {
      prompt: text(value.prompt),
      title: text(value.title),
      agent: text(value.agent),
      account: text(value.account),
    };
  } catch {
    return null;
  }
}

function writeDraft(key: string, draft: NewTaskDraft): void {
  try {
    if (
      !draft.prompt.trim() &&
      !draft.title.trim() &&
      !draft.agent &&
      !draft.account
    ) {
      window.localStorage.removeItem(key);
    } else {
      window.localStorage.setItem(key, JSON.stringify(draft));
    }
  } catch {
    // Storage blocked or full: the draft lives only as long as the dialog.
  }
}

function clearDraft(key: string): void {
  try {
    window.localStorage.removeItem(key);
  } catch {
    // Nothing stored, or storage is blocked.
  }
}

/**
 * An existing branch (or detached worktree) a new task continues instead of
 * branching its own, as the Branches page lists it.
 */
export interface NewTaskBranch {
  /** The repository's main checkout. */
  repo: string;
  /** Empty for a worktree on a detached HEAD. */
  branch: string;
  /** The checkout that has it now, if any. */
  worktree?: string;
  /**
   * The machine the repository is on, where the task runs: "" for this
   * server, else the runner's id.
   */
  runner_id?: string;
  /** The runner's name, for a branch on a runner. */
  runner?: string;
}

export function NewTaskDialog({
  open,
  branch,
  initialPrompt,
  initialArtifacts,
  onClose,
  onCreated,
  onBakeOffCreated,
}: {
  open: boolean;
  /** Continue this branch or worktree (opened from the Branches page). */
  branch?: NewTaskBranch;
  /** Carry a brief typed on the dashboard into the full form. */
  initialPrompt?: string;
  /** Reference these artifacts, e.g. when opened from an artifact's page. */
  initialArtifacts?: ArtifactRef[];
  onClose: () => void;
  onCreated: (taskId: string, autostart: boolean) => void;
  /** A bake-off was created instead of one task. */
  onBakeOffCreated?: (bakeOffId: string) => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const { openSetup } = useSetup();
  // A module that is off leaves its part of the dialog out.
  const modules = useModules();
  const libraryOn = modules.on("library");
  const artifactsOn = modules.on("artifacts");
  const bakeOffsOn = modules.on("bake_offs");
  const reposApi = useApi((signal) => getRepos(signal), [open], { enabled: open });
  const agentsApi = useApi((signal) => getAgents(signal), [open], { enabled: open });
  const settingsApi = useApi((signal) => getSettings(signal), [open], { enabled: open });
  const templatesApi = useApi((signal) => getTemplates(signal), [open], { enabled: open });
  const skillsApi = useApi((signal) => listSkills(false, undefined, signal), [open], {
    enabled: open && libraryOn,
  });
  const memoriesApi = useApi((signal) => listMemories({}, signal), [open], {
    enabled: open && libraryOn,
  });
  const rubricsApi = useApi((signal) => listRubrics(false, undefined, signal), [open], {
    enabled: open && libraryOn,
  });
  const accountsApi = useApi((signal) => listAgentAccounts(signal), [open], {
    enabled: open,
  });

  const { project } = useProject();
  /** Selected agent platform: the account default unless overridden. */
  const [agent, setAgent] = useState("");
  const [agentModel, setAgentModel] = useState("");
  const [agentEffort, setAgentEffort] = useState("");
  const [accountChoice, setAccountChoice] = useState<AgentAccountRef | null>(null);
  const account = accountChoice ?? agentAccountRef("", "");
  const accountKey = agentAccountKey(account);
  const [platformCore, setPlatformCore] = useState(false);
  const [autocompactTokens, setAutocompactTokens] = useState("");
  /** "" follows the template, then the project's default. */
  const [permissionMode, setPermissionMode] = useState<PermissionMode | "">("");
  const [sandbox, setSandbox] = useState(emptyTaskSandbox);
  // Bake-off: the picks above are the first contender; rivals are the others.
  const [bakeOff, setBakeOff] = useState(false);
  const [rivals, setRivals] = useState<RivalConfig[]>([]);
  const [title, setTitle] = useState("");
  const [prompt, setPrompt] = useState("");
  const [artifactRefs, setArtifactRefs] = useState<ArtifactRef[]>([]);
  // Images upload into the project the task is created in.
  const images = useImageAttachments(project?.id);
  const [autostart, setAutostart] = useState(true);
  const [worktree, setWorktree] = useState(false);
  // undefined follows the parent task, then the project; else this server,
  // one runner, or a pool of runners.
  const [placement, setPlacement] = useState<RunnerPlacement | undefined>(undefined);
  const [templateId, setTemplateId] = useState("");
  const [rubricId, setRubricId] = useState("");
  const [skillIds, setSkillIds] = useState<string[]>([]);
  const [memoryIds, setMemoryIds] = useState<string[]>([]);
  const [filledFrom, setFilledFrom] = useState<string | null>(null);
  const [templateName, setTemplateName] = useState("");
  const [saveTemplateOpen, setSaveTemplateOpen] = useState(false);
  const [templateBusy, setTemplateBusy] = useState(false);
  const [templateError, setTemplateError] = useState<string | null>(null);
  const [dependency, setDependency] = useState<TaskSummary | null>(null);
  const [depQuery, setDepQuery] = useState("");
  const [depOpen, setDepOpen] = useState(false);
  const [depResults, setDepResults] = useState<TaskSummary[]>([]);
  const [depLoading, setDepLoading] = useState(false);
  const [depActive, setDepActive] = useState(0);
  const [fieldErrors, setFieldErrors] = useState<FieldErrors>({});
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const imageDrop = useImageDrop(images, open && !busy);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  // True once this opening's draft has been restored, so the save effect never
  // writes the previous opening's leftover state.
  const [draftArmed, setDraftArmed] = useState(false);
  const storageKey = draftKey(project?.id);

  const promptRef = useRef<HTMLTextAreaElement | null>(null);
  const accountRef = useRef<HTMLButtonElement | null>(null);
  const wasOpenRef = useRef(false);
  const restoredAccountRef = useRef<AgentAccountRef | null>(null);
  const accountInitRef = useRef(false);
  const touchedRef = useRef<TouchedFields>({
    title: false,
    prompt: false,
    repo: false,
    agent: false,
    model: false,
    worktree: false,
    account: false,
    core: false,
  });

  const repos = reposApi.data?.repos ?? [];
  const allAgents = agentsApi.data?.agents ?? [];
  const installedAgents = allAgents.filter((item) => item.installed);
  const accounts = accountsApi.data?.accounts;
  const accountsReady = Boolean(accountsApi.data && agentsApi.data);
  const templates = templatesApi.data?.templates ?? [];
  const availableSkills = libraryOn
    ? (skillsApi.data?.skills ?? []).filter((skill) => !skill.archived)
    : [];
  const availableMemories = libraryOn
    ? (memoriesApi.data?.memories ?? []).filter((memory) => !memory.archived)
    : [];
  const availableRubrics = (rubricsApi.data?.rubrics ?? []).filter(
    (rubric) => !rubric.archived,
  );
  const selectedAccount = findAgentAccount(accounts, account);
  const accountMissing = Boolean(accounts && account.kind && !selectedAccount);
  const selectedAgent = allAgents.find((item) => item.kind === agent);
  const modelRule = accountModelRule(agent, account);
  const worktreesEnabled = settingsApi.data?.worktrees_enabled === true;
  // Only a git checkout with a commit can branch a worktree; the server reports it.
  const projectGit = project?.git === true;
  const canWorktree = worktreesEnabled && projectGit;

  useEffect(() => {
    if (open && !wasOpenRef.current) {
      // A brief for a branch is not the project's general draft.
      const draft = branch ? null : readDraft(storageKey);
      const restoredPrompt = initialPrompt?.trim() ? initialPrompt : (draft?.prompt ?? "");
      const restoredAgent = draft?.agent ?? "";
      restoredAccountRef.current = draft?.account ? parseAgentAccountKey(draft.account) : null;
      accountInitRef.current = false;
      setAgent(restoredAgent);
      setAgentModel("");
      setAgentEffort("");
      setAccountChoice(null);
      setPlatformCore(false);
      setAutocompactTokens("");
      setPermissionMode("");
      setSandbox(emptyTaskSandbox);
      setBakeOff(false);
      setRivals([]);
      setTitle(draft?.title ?? "");
      setPrompt(restoredPrompt);
      setDraftArmed(!branch);
      setArtifactRefs(initialArtifacts ?? []);
      images.clear();
      setAutostart(true);
      setWorktree(false);
      setPlacement(undefined);
      setTemplateId("");
      setRubricId("");
      setSkillIds([]);
      setMemoryIds([]);
      setFilledFrom(null);
      setTemplateName("");
      setSaveTemplateOpen(false);
      setTemplateBusy(false);
      setTemplateError(null);
      setDependency(null);
      setDepQuery("");
      setDepOpen(false);
      setDepResults([]);
      setDepLoading(false);
      setFieldErrors({});
      setFormError(null);
      setBusy(false);
      setAdvancedOpen(false);
      touchedRef.current = {
        title: Boolean(draft?.title),
        prompt: Boolean(restoredPrompt),
        repo: false,
        agent: Boolean(restoredAgent),
        model: false,
        worktree: false,
        account: false,
        core: false,
      };
    } else if (!open && wasOpenRef.current) {
      setDraftArmed(false);
    }
    wasOpenRef.current = open;
    // initialPrompt and the draft are read only on the closed → open edge.
  }, [open]);

  // Keep the draft as it is typed. The dialog may close at any moment
  // (Escape, the scrim, a reload); what was typed comes back next time.
  useEffect(() => {
    if (!open || !draftArmed) return;
    const timer = window.setTimeout(() => {
      writeDraft(storageKey, {
        prompt,
        title,
        agent: touchedRef.current.agent ? agent : "",
        account: touchedRef.current.account ? accountKey : "",
      });
    }, 180);
    return () => window.clearTimeout(timer);
  }, [open, draftArmed, storageKey, prompt, title, agent, accountKey]);

  // Open on the restored draft account when it still exists, else the account
  // of the configured default platform, else the first usable account.
  useEffect(() => {
    if (!open) {
      accountInitRef.current = false;
      return;
    }
    if (!accountsReady || accountInitRef.current) return;
    accountInitRef.current = true;
    const list = accounts ?? [];
    const restored = restoredAccountRef.current;
    const restoredAccount = restored ? findAgentAccount(list, restored) : undefined;
    const restoredUsable =
      restoredAccount &&
      platformsForAccount(
        restoredAccount,
        agentAccountRef(restoredAccount.kind, restoredAccount.account),
        allAgents,
      ).length > 0;
    if (restored && restoredUsable) {
      setAccountChoice(restored);
      touchedRef.current.account = true;
      return;
    }
    setAccountChoice(defaultAccountForKind(settingsApi.data?.default_agent, list, allAgents));
    touchedRef.current.account = false;
  }, [open, accountsReady, accounts, allAgents, settingsApi.data?.default_agent]);

  const selectedTemplate = templates.find((item) => item.id === templateId);
  // The platform a template asks for, only when it is installed.
  const layerPlat = layerPlatform(selectedTemplate, allAgents);

  // While neither the account nor the platform is picked by hand, the template
  // chooses the platform, model provider and account.
  useEffect(() => {
    if (!open || !accountsReady || !accountInitRef.current) return;
    const touched = touchedRef.current;
    if (touched.account) return;
    if (!layerPlat) {
      const fallback = defaultAccountForKind(settingsApi.data?.default_agent, accounts ?? [], allAgents);
      if (fallback && !sameAgentAccount(account, fallback)) {
        const rule = accountModelRule(agent, fallback);
        if (modelRuleProblem(rule, agentModel)) {
          touched.model = false;
          setAgentModel("");
          setAgentEffort("");
        }
        setAccountChoice(fallback);
      }
      return;
    }
    if (touched.agent) return;
    const defaults = layerModelDefaults(layerPlat, selectedTemplate, undefined);
    const effectiveModel = touched.model ? agentModel : defaults.model;
    const inferred = layerAccountSelection(layerPlat, selectedTemplate, undefined, effectiveModel);
    if (sameAgentAccount(account, inferred.account)) return;
    const rule = accountModelRule(agent, inferred.account);
    if (modelRuleProblem(rule, agentModel)) {
      touched.model = false;
      setAgentModel("");
      setAgentEffort("");
    }
    setAccountChoice(inferred.account);
  }, [open, accountsReady, layerPlat, selectedTemplate, account, agent, agentModel, accounts, allAgents, settingsApi.data?.default_agent]);

  // The platform follows the account default or the layer's kind unless the
  // person picked one by hand.
  useEffect(() => {
    if (!open || !accountsReady || !accountInitRef.current || !account.kind) return;
    const touched = touchedRef.current;
    const available = platformsForAccount(selectedAccount, account, allAgents);
    let target: string;
    if (touched.agent && agent && available.includes(agent)) {
      target = agent;
    } else if (touched.agent && agent) {
      touched.agent = false;
      target = !touched.account && layerPlat
        ? layerPlat
        : resolvePlatformForAccount(selectedAccount, account, allAgents);
    } else if (!touched.account && layerPlat) {
      target = layerPlat;
    } else {
      target = resolvePlatformForAccount(selectedAccount, account, allAgents);
    }
    if (target === agent) return;
    const rule = accountModelRule(target, account);
    if (modelRuleProblem(rule, agentModel)) {
      touched.model = false;
      setAgentModel("");
      setAgentEffort("");
    }
    setAgent(target);
  }, [open, accountsReady, selectedAccount, account, agent, layerPlat, allAgents, agentModel]);

  // Until the model or effort is edited by hand, follow the template's
  // choice for the selected platform, then the account's default, filtered by
  // what the account accepts.
  useEffect(() => {
    if (!open || !accountsReady || !accountInitRef.current || !account.kind) return;
    if (touchedRef.current.model) return;
    const { model: nextModel, effort: nextEffort } = startingModel(
      agent,
      account,
      selectedAccount,
      selectedTemplate,
      undefined,
    );
    if (agentModel !== nextModel) setAgentModel(nextModel);
    if (agentEffort !== nextEffort) setAgentEffort(nextEffort);
  }, [
    open,
    accountsReady,
    agent,
    account,
    selectedAccount,
    selectedTemplate,
    agentModel,
    agentEffort,
  ]);

  // The Platform core follows [agents] platform_core until ticked by hand.
  const platformCoreDefault = settingsApi.data?.platform_core === true;
  useEffect(() => {
    if (!open || touchedRef.current.core) return;
    setPlatformCore(platformCoreDefault);
  }, [open, platformCoreDefault]);

  // The compaction window field stays empty to follow the Platform default,
  // which its placeholder names.
  const windowPlaceholder = t("contextSettings.window.placeholderDefault", {
    window: formatTokenCount(settingsApi.data?.autocompact_tokens ?? 280000),
  });

  // An untouched rival row follows a config default that loads or changes
  // later, while a row the person ticked keeps its choice.
  useEffect(() => {
    if (!open) return;
    setRivals((current) => {
      const next = current.map((rival) =>
        rival.coreTouched || rival.platformCore === platformCoreDefault
          ? rival
          : { ...rival, platformCore: platformCoreDefault },
      );
      return next.some((rival, index) => rival !== current[index]) ? next : current;
    });
  }, [open, platformCoreDefault]);

  // The worktree follows the template, else a new task runs in its own one,
  // until it is ticked by hand.
  const layerWorktree = selectedTemplate ? selectedTemplate.worktree : true;
  useEffect(() => {
    if (!open || touchedRef.current.worktree) return;
    setWorktree(layerWorktree);
  }, [open, layerWorktree]);

  // The permission mode needs no follow effect: "" is the inherit choice, and
  // its label names what the template or project gives now.
  const permissionInherit = inheritedPermission({
    template: selectedTemplate,
    project,
  });

  useEffect(() => {
    if (!open || !depOpen) return;
    const controller = new AbortController();
    setDepLoading(true);
    const timer = window.setTimeout(() => {
      listTasks({ q: depQuery.trim() || undefined, limit: 8 }, controller.signal)
        .then((response) => {
          if (controller.signal.aborted) return;
          setDepResults(
            response.tasks.filter(
              (task) => task.id !== dependency?.id && task.status !== "done",
            ),
          );
          setDepActive(0);
        })
        .catch(() => {
          if (!controller.signal.aborted) setDepResults([]);
        })
        .finally(() => {
          if (!controller.signal.aborted) setDepLoading(false);
        });
    }, 170);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [open, depOpen, depQuery, dependency?.id]);

  // The selected project owns the working directory. The form never asks for
  // one: a task runs where its project runs.
  const repoPath = branch?.repo || project?.path || "";
  const branchName = branch ? branch.branch || t("newTaskDialog.worktreeNamed", { path: shortPath(branch.worktree ?? "") }) : "";
  // The live-task count is this server's: a runner's folder spelled the same
  // is another checkout.
  const selectedRepoInfo = branch?.runner_id ? undefined : repos.find((repo) => repo.path === repoPath);

  const previewRubric = availableRubrics.find((rubric) => rubric.id === rubricId);
  const { effectiveSkillIds, effectiveMemoryIds } = taskContextSelection(
    undefined,
    repoPath,
    availableMemories,
    skillIds,
    memoryIds,
  );
  const previewSkills = effectiveSkillIds
    .map((id) => availableSkills.find((skill) => skill.id === id))
    .filter((skill): skill is Skill => Boolean(skill));
  const previewMemories = effectiveMemoryIds
    .map((id) => availableMemories.find((memory) => memory.id === id))
    .filter((memory): memory is Memory => Boolean(memory));
  const showKnowledge = availableSkills.length > 0 || availableMemories.length > 0;

  /** Forget the draft and start the brief over. */
  const discardDraft = () => {
    clearDraft(storageKey);
    setPrompt("");
    setTitle("");
    setRubricId("");
    setSkillIds([]);
    setMemoryIds([]);
    setFilledFrom(null);
    setFieldErrors({});
    touchedRef.current = {
      ...touchedRef.current,
      title: false,
      prompt: false,
      agent: false,
      model: false,
      account: false,
      core: false,
    };
    setPlatformCore(settingsApi.data?.platform_core === true);
    setAutocompactTokens("");
    setAgentModel("");
    setAgentEffort("");
    const fallback = defaultAccountForKind(settingsApi.data?.default_agent, accounts ?? [], allAgents);
    setAccountChoice(fallback);
    const fallbackAccount = fallback ? findAgentAccount(accounts, fallback) : undefined;
    setAgent(fallback ? resolvePlatformForAccount(fallbackAccount, fallback, allAgents) : "");
    promptRef.current?.focus();
  };
  const hasDraft = Boolean(prompt.trim() || title.trim());

  const applyTemplate = (template: Template | null) => {
    if (!template) {
      setTemplateId("");
      setFilledFrom(null);
      return;
    }
    setTemplateId(template.id);
    const touched = touchedRef.current;

    if (!touched.title) setTitle(template.name);
    if (!touched.prompt) setPrompt(template.prompt);
    setFieldErrors((errors) => ({ ...errors, agent: undefined }));
    setFilledFrom(t("newTaskDialog.filled.template", { name: template.name }));
  };

  /**
   * Model/effort to send; only for an agent that accepts them. Always sent,
   * "" included: an absent field inherits the template's model, while
   * "" is the agent's own default, which is what "Default" means here.
   */
  const chosenModelFields = (): { agent_model?: string; agent_effort?: string } => {
    if (!agentSupportsModel(selectedAgent)) return {};
    return {
      agent_model: agentModel.trim(),
      agent_effort: agentEffort,
    };
  };

  const chooseAccount = (next: AgentAccountRef) => {
    const touched = touchedRef.current;
    touched.account = true;
    touched.agent = false;
    const nextAccount = findAgentAccount(accounts, next);
    const nextPlatform = resolvePlatformForAccount(nextAccount, next, allAgents);
    const rule = accountModelRule(nextPlatform, next);
    if (modelRuleProblem(rule, agentModel)) {
      touched.model = false;
      setAgentModel("");
      setAgentEffort("");
    }
    setAccountChoice(next);
    setAgent(nextPlatform);
    setFieldErrors((errors) => ({
      ...errors,
      account: undefined,
      agent: undefined,
      model: undefined,
    }));
  };

  const choosePlatform = (next: string) => {
    const touched = touchedRef.current;
    touched.agent = true;
    const rule = accountModelRule(next, account);
    if (modelRuleProblem(rule, agentModel)) {
      touched.model = false;
      setAgentModel("");
      setAgentEffort("");
    }
    setAgent(next);
    setFieldErrors((errors) => ({ ...errors, agent: undefined, model: undefined }));
  };

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;

    const errors: FieldErrors = {};
    if (!repoPath) {
      errors.repo = t("newTaskDialog.error.noRepo");
    }
    if (!account.kind) {
      errors.account = t("newTaskDialog.error.noAccount");
    } else if (accountMissing) {
      errors.account = t("newTaskDialog.error.accountMissing");
    }
    if (!agent) {
      errors.agent = t("newTaskDialog.error.noPlatform");
    }
    const modelProblem = modelRuleProblem(modelRule, agentModel);
    if (modelProblem) {
      errors.model = modelRuleProblemMessage(modelRule, agentModel);
    }
    if (!prompt.trim()) {
      errors.prompt = t("newTaskDialog.error.noPrompt");
    } else if (images.uploading) {
      errors.prompt = t("newTaskDialog.error.imagesUploading");
    } else if (images.failed) {
      errors.prompt = t("newTaskDialog.error.imageFailed");
    }
    setFieldErrors(errors);
    setFormError(null);

    if (errors.repo) return;
    if (errors.account) {
      accountRef.current?.focus();
      return;
    }
    if (errors.agent) return;
    if (errors.model) return;
    if (errors.prompt) {
      promptRef.current?.focus();
      return;
    }

    const windowInput = parseAutocompactInput(autocompactTokens);
    if (windowInput.error) {
      setFormError(windowInput.error);
      return;
    }
    const coreField = touchedRef.current.core ? { platform_core: platformCore } : {};
    const windowField =
      windowInput.tokens !== undefined ? { autocompact_tokens: windowInput.tokens } : {};

    if (bakeOff) {
      const rivalWindows = rivals.map((rival) => parseAutocompactInput(rival.autocompactTokens));
      const badWindow = rivalWindows.find((window) => window.error);
      if (badWindow?.error) {
        setFormError(badWindow.error);
        return;
      }
      for (const [index, rival] of rivals.entries()) {
        const contender = index + 2;
        if (!rival.platform) {
          setFormError(t("newTaskDialog.error.contenderPlatform", { index: contender }));
          return;
        }
        if (!rival.account.kind || (accounts && !findAgentAccount(accounts, rival.account))) {
          setFormError(t("newTaskDialog.error.contenderAccount", { index: contender }));
          return;
        }
        const rule = accountModelRule(rival.platform, rival.account);
        if (modelRuleProblem(rule, rival.model)) {
          setFormError(
            t("newTaskDialog.error.contenderModel", {
              index: contender,
              message: modelRuleProblemMessage(rule, rival.model),
            }),
          );
          return;
        }
      }
      const contenders: BakeOffContenderInput[] = [
        {
          agent_kind: agent,
          ...chosenModelFields(),
          agent_account: taskAgentAccountValue(account),
          ...coreField,
          ...windowField,
        },
        ...rivals.map((rival, index) =>
          rivalInput(rival, allAgents, rivalWindows[index], rival.coreTouched ?? false),
        ),
      ];
      const problem = contenders.some((contender) => !contender.agent_kind)
        ? t("newTaskDialog.error.contenderCli")
        : duplicateContender(contenders, platformCoreDefault);
      if (problem) {
        setFormError(problem);
        return;
      }
      setBusy(true);
      try {
        const created = await createBakeOff({
          title: title.trim() || undefined,
          prompt: prompt.trim(),
          project_id: project?.id,
          repo_path: repoPath,
          skill_ids: skillIds.length ? skillIds : undefined,
          memory_ids: memoryIds.length ? memoryIds : undefined,
          rubric_id: rubricId || undefined,
          depends_on: dependency?.id,
          artifact_ids: artifactRefs.length ? artifactRefs.map((ref) => ref.id) : undefined,
          image_ids: images.ids.length ? images.ids : undefined,
          autostart,
          // One mode for every contender, so they compare under the same rules.
          permission_mode: permissionMode || undefined,
          sandbox: project?.sandbox ? taskSandboxInput(sandbox) : undefined,
          contenders,
        });
        setDraftArmed(false);
        clearDraft(storageKey);
        toast.success(
          t("newTaskDialog.toast.bakeOffCreated", {
            count: created.task_ids.length,
            queued: autostart ? "yes" : "no",
          }),
        );
        if (onBakeOffCreated) onBakeOffCreated(created.id);
        else onCreated(created.task_ids[0], autostart);
      } catch (error) {
        const message = errorMessage(error);
        setFormError(message);
        toast.error(message);
      } finally {
        setBusy(false);
      }
      return;
    }

    setBusy(true);
    try {
      const modelFields = chosenModelFields();
      const task = await createTask({
        title: title.trim() || undefined,
        prompt: prompt.trim(),
        project_id: project?.id,
        repo_path: repoPath,
        agent_kind: agent,
        ...modelFields,
        // Explicit, "" included: the selected account (Claude default or any
        // non-Claude account) must win over the template's pin.
        agent_account: taskAgentAccountValue(account),
        // Absent inherits: template, then the project's default.
        ...(permissionMode ? { permission_mode: permissionMode } : {}),
        sandbox: project?.sandbox ? taskSandboxInput(sandbox) : undefined,
        // Only a hand-ticked core overrides the config default.
        ...coreField,
        ...windowField,
        // Absent follows the parent task, then the project's machine. A
        // branch is one machine's: the task runs where the branch is.
        ...(branch
          ? { runner_id: branch.runner_id ?? "" }
          : placement === undefined
            ? {}
            : placement.runner_pool
              ? { runner_pool: true, runner_labels: placement.runner_labels }
              : { runner_id: placement.runner_id }),
        autostart,
        // Absent lets the server decide where the form cannot offer the choice.
        // A task on an existing branch always runs in that branch's worktree.
        ...(branch
          ? branch.branch
            ? { start_branch: branch.branch }
            : { start_worktree: branch.worktree }
          : canWorktree
            ? { worktree }
            : {}),
        template_id: templateId || undefined,
        skill_ids: skillIds.length ? skillIds : undefined,
        memory_ids: memoryIds.length ? memoryIds : undefined,
        rubric_id: rubricId || undefined,
        depends_on: dependency?.id,
        artifact_ids: artifactRefs.length ? artifactRefs.map((ref) => ref.id) : undefined,
        image_ids: images.ids.length ? images.ids : undefined,
      });
      // The brief became a task: the draft is done.
      setDraftArmed(false);
      if (!branch) clearDraft(storageKey);
      toast.success(
        autostart
          ? dependency
            ? t("newTaskDialog.toast.queuedBehind")
            : t("newTaskDialog.toast.created")
          : t("newTaskDialog.toast.saved"),
      );
      onCreated(task.id, autostart);
    } catch (error) {
      const message = errorMessage(error);
      setFormError(message);
      toast.error(message);
    } finally {
      setBusy(false);
    }
  };

  const saveTemplate = async () => {
    if (templateBusy) return;
    const name = templateName.trim();
    if (!name) {
      setTemplateError(t("newTaskDialog.template.error.name"));
      return;
    }
    if (!prompt.trim()) {
      setTemplateError(t("newTaskDialog.template.error.prompt"));
      return;
    }
    if (!account.kind) {
      setTemplateError(t("newTaskDialog.error.noAccount"));
      return;
    }
    if (accountMissing) {
      setTemplateError(
        t("newTaskDialog.template.error.account", { account: agentAccountRefLabel(account) }),
      );
      return;
    }
    if (!agent) {
      setTemplateError(t("newTaskDialog.error.noPlatform"));
      return;
    }
    const templateModelProblem = modelRuleProblem(modelRule, agentModel);
    if (templateModelProblem) {
      setTemplateError(modelRuleProblemMessage(modelRule, agentModel));
      return;
    }
    setTemplateBusy(true);
    setTemplateError(null);
    try {
      const created = await createTemplate({
        name,
        prompt: prompt.trim(),
        repo_path: repoPath || undefined,
        agent_kind: agent,
        ...chosenModelFields(),
        ...(account.kind === "claude"
          ? { agent_account: taskAgentAccountValue(account) || "default" }
          : {}),
        // Only a mode picked here; the inherit choice keeps the template open.
        ...(permissionMode ? { permission_mode: permissionMode } : {}),
        // Absent keeps the server's default, a worktree, for a project that
        // cannot show the choice here.
        ...(canWorktree ? { worktree } : {}),
      });
      toast.success(t("newTaskDialog.toast.templateSaved", { name: created.name }));
      templatesApi.refresh();
      setTemplateId(created.id);
      setSaveTemplateOpen(false);
      setTemplateName("");
    } catch (error) {
      setTemplateError(errorMessage(error));
    } finally {
      setTemplateBusy(false);
    }
  };

  const onDependencyKeyDown = (event: ReactKeyboardEvent<HTMLInputElement>) => {
    if (event.key === "ArrowDown") {
      event.preventDefault();
      setDepOpen(true);
      setDepActive((current) =>
        depResults.length ? (current + 1) % depResults.length : 0,
      );
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      setDepActive((current) =>
        depResults.length
          ? (current - 1 + depResults.length) % depResults.length
          : 0,
      );
    } else if (event.key === "Enter" && depOpen && depResults[depActive]) {
      event.preventDefault();
      setDependency(depResults[depActive]);
      setDepQuery("");
      setDepOpen(false);
    } else if (event.key === "Escape" && depOpen) {
      event.preventDefault();
      setDepOpen(false);
    }
  };

  const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/i.test(navigator.platform);
  const contextCount = effectiveSkillIds.length + effectiveMemoryIds.length;
  const moreSummary =
    [
      contextCount
        ? t("newTaskDialog.more.context", {
            skills: effectiveSkillIds.length,
            memories: effectiveMemoryIds.length,
          })
        : null,
      previewRubric ? t("newTaskDialog.more.rubric") : null,
      dependency ? t("newTaskDialog.more.after", { id: shortId(dependency.id) }) : null,
      project?.sandbox && taskSandboxInput(sandbox) ? t("newTaskDialog.more.sandbox") : null,
    ]
      .filter(Boolean)
      .join(" · ") ||
    (libraryOn ? t("newTaskDialog.more.emptyLibrary") : t("newTaskDialog.more.empty"));
  const modelSummary = agentModelSummary(agentModel, agentEffort);
  // The one machine the task would run on; "" for this server and for a pool.
  const modelRunner = branch
    ? branch.runner_id
    : placement
      ? placement.runner_id
      : project?.runner_id;
  const accountKind = accountMissing ? "missing" : account.kind ? "other" : "none";
  const accountLabel = selectedAccount
    ? agentAccountLabel(selectedAccount)
    : account.kind
      ? agentAccountRefLabel(account)
      : "";
  const runSummary = repoPath
    ? t("newTaskDialog.summary", {
        agent:
          selectedAgent?.label ??
          (agent ? agentLabel(agent) : t("newTaskDialog.summary.noPlatform")),
        model: modelSummary,
        hasModel: modelSummary ? "yes" : "no",
        account: accountKind,
        accountLabel,
        rivals: bakeOff ? rivals.length : 0,
        repo: repoName(repoPath),
        placement: branch
          ? "branch"
          : bakeOff
            ? "eachWorktree"
            : canWorktree && worktree
              ? "ownWorktree"
              : "none",
        branch: branchName,
      })
    : t("newTaskDialog.summary.noRepo");
  const submitLabel = busy
    ? t("common.creating")
    : bakeOff
      ? autostart
        ? t("newTaskDialog.submit.startBakeOff")
        : t("newTaskDialog.submit.createBakeOff")
      : autostart
        ? t("newTaskDialog.submit.createStart")
        : t("newTaskDialog.submit.create");

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={branch ? t("newTaskDialog.title.branch") : t("newTaskDialog.title")}
      description={
        branch
          ? t("newTaskDialog.description.branch", { branch: branchName })
          : t("newTaskDialog.description")
      }
      width={760}
      className="new-task-dialog"
      footerNote={
        <span className="new-task__summary" title={repoPath || undefined}>
          {runSummary}
        </span>
      }
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={submitLabel}
            variant="primary"
            type="submit"
            form="new-task-form"
            isDisabled={busy}
            aria-busy={busy}
          >
            {submitLabel}
            {busy ? null : <KeyHint>{isMac ? "⌘↵" : "Ctrl ↵"}</KeyHint>}
          </Button>
        </>
      }
    >
      <form id="new-task-form" onSubmit={submit} noValidate>
        <VStack gap={5}>
          <section className="new-task__brief" aria-label={t("newTaskDialog.brief.aria")}>
            <div className="new-task__brief-head">
              <span className="new-task__brief-lead">
                <span className="new-task__brief-label" aria-hidden="true">
                  {t("newTaskDialog.brief.label")}{" "}
                  <span className="form-required">{t("newTaskDialog.brief.required")}</span>
                </span>
                {hasDraft ? (
                  <PlainButton
                    label={t("newTaskDialog.clear")}
                    className="link-button new-task__clear"
                    onClick={discardDraft}
                    isDisabled={busy}
                    tooltip={t("newTaskDialog.clear.tooltip")}
                  />
                ) : null}
              </span>
              {templatesApi.loading && !templatesApi.data ? (
                <Skeleton width={180} height={30} />
              ) : templates.length ? (
                <Selector
                  label={t("newTaskDialog.template.startFrom")}
                  isLabelHidden
                  size="sm"
                  containerClassName="new-task__template"
                  startIcon={<Icon name="edit" size={13} />}
                  value={templateId}
                  onChange={(value) =>
                    applyTemplate(templates.find((item) => item.id === value) ?? null)
                  }
                  isDisabled={busy}
                  options={[
                    { value: "", label: t("newTaskDialog.template.scratch") },
                    ...templates.map((template) => ({ value: template.id, label: template.name })),
                  ]}
                />
              ) : null}
            </div>

            <TextArea
              id="new-task-prompt"
              ref={promptRef}
              label={t("newTaskDialog.brief.label")}
              isLabelHidden
              isRequired
              hasAutoFocus
              controlClassName="new-task__prompt"
              value={prompt}
              onChange={(value) => {
                touchedRef.current.prompt = true;
                setPrompt(value);
                setFieldErrors((errors) => ({ ...errors, prompt: undefined }));
              }}
              onKeyDown={(event) => {
                if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
                  event.preventDefault();
                  (event.currentTarget as HTMLTextAreaElement).form?.requestSubmit();
                }
              }}
              onPaste={(event) => {
                if (!busy) pasteImages(event, images);
              }}
              data-dragging={imageDrop.dragging ? "true" : undefined}
              {...imageDrop.dropProps}
              placeholder={t("newTaskDialog.brief.placeholder")}
              rows={7}
              status={fieldErrors.prompt ? { type: "error", message: fieldErrors.prompt } : undefined}
            />

            <PendingImageStrip className="new-task__images" attachments={images} />

            <div className="artifact-refs-field new-task__refs">
              <ArtifactRefChips
                refs={artifactRefs}
                onRemove={(refId) =>
                  setArtifactRefs((current) => current.filter((ref) => ref.id !== refId))
                }
              />
              {artifactsOn ? (
                <ArtifactPicker
                  selectedIds={artifactRefs.map((ref) => ref.id)}
                  onPick={(ref) => setArtifactRefs((current) => [...current, ref])}
                  onDone={() => promptRef.current?.focus()}
                  projectId={project?.id}
                  disabled={busy}
                />
              ) : null}
              <ImageAttachButton
                attachments={images}
                disabled={busy}
                onDone={() => promptRef.current?.focus()}
              />
            </div>

            {templatesApi.error ? (
              <div className="field-inline-error" role="status">
                <span>{t("newTaskDialog.template.loadError")}</span>
                <PlainButton label={t("common.retry")} className="link-button" onClick={templatesApi.refresh} />
              </div>
            ) : null}

            {filledFrom ? (
              <p className="fill-note">
                <Icon name="check" size={12} />
                {t("newTaskDialog.filled.note", { source: filledFrom })}
              </p>
            ) : null}

            <TextInput
              label={t("common.field.title")}
              isOptional
              value={title}
              onChange={(value) => {
                touchedRef.current.title = true;
                setTitle(value);
              }}
              placeholder={t("newTaskDialog.title.placeholder")}
              maxLength={140}
            />
          </section>

          <section className="new-task__group" aria-labelledby="new-task-who">
            <h3 className="new-task__group-title" id="new-task-who">
              {t("newTaskDialog.who.title")}
            </h3>

            <div className="form-field">
              {agentsApi.loading && !agentsApi.data ? (
                <div className="agent-options" aria-hidden="true">
                  <div className="agent-option-skeleton">
                    <Skeleton width={180} height={30} />
                  </div>
                  <div className="agent-option-skeleton">
                    <Skeleton width={140} height={30} />
                  </div>
                </div>
              ) : installedAgents.length ? (
                <>
                  <AgentAccountFields
                    projectId={project?.id}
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
                  {fieldErrors.agent ? <p className="field-error">{fieldErrors.agent}</p> : null}

                  {selectedAgent ? (
                    <p className="agent-capability-hint">
                      <span className="agent-capability-hint__mode">
                        {selectedAgent.transcripts === "native"
                          ? t("newTaskDialog.cli.nativeTranscript")
                          : t("newTaskDialog.cli.noTranscriptCap")}
                      </span>
                      <CapabilityBadges
                        capabilities={selectedAgent.capabilities}
                        emptyLabel={t("newTaskDialog.cli.baseline")}
                        className="capability-badges--compact"
                      />
                    </p>
                  ) : null}

                  <AgentModelFields
                    paidBy={account}
                    agent={selectedAgent}
                    projectId={project?.id}
                    runnerId={modelRunner}
                    account={claudeModelAccountFor(agent, account, accountMissing)}
                    modelRule={modelRule}
                    fieldError={fieldErrors.model}
                    value={{ model: agentModel, effort: agentEffort }}
                    onChange={(next) => {
                      touchedRef.current.model = true;
                      setAgentModel(next.model);
                      setAgentEffort(next.effort);
                      setFieldErrors((errors) => ({ ...errors, model: undefined }));
                    }}
                    disabled={busy}
                  />

                  {selectedAgent ? (
                    <PermissionModeField
                      value={permissionMode}
                      onChange={setPermissionMode}
                      inherit={permissionInherit}
                      agentKind={agent}
                      sandboxed={project?.sandbox}
                      disabled={busy}
                      isOptional
                      note={bakeOff ? t("newTaskDialog.permission.bakeOffNote") : undefined}
                    />
                  ) : null}

                  {!bakeOff && !branch ? (
                    <RunnerField
                      label={t("newTaskDialog.runner.label")}
                      description={t("newTaskDialog.runner.description")}
                      value={placement}
                      onChange={setPlacement}
                      inheritLabel={t("newTaskDialog.runner.inherit")}
                      disabled={busy}
                    />
                  ) : null}
                </>
              ) : agentsApi.data?.agents.length ? (
                <EmptyState
                  title={t("newTaskDialog.cli.noneInstalled.title")}
                  body={t("newTaskDialog.cli.noneInstalled.body")}
                  action={
                    (admin ? (
                      <Button
                        label={t("newTaskDialog.cli.openSetup")}
                        size="sm"
                        onClick={() => {
                          onClose();
                          openSetup("agents");
                        }}
                      />
                    ) : null)
                  }
                />
              ) : (
                <EmptyState
                  title={t("newTaskDialog.cli.noneAdded.title")}
                  body={t("newTaskDialog.cli.noneAdded.body")}
                  action={
                    (admin ? (
                      <Button
                        label={t("newTaskDialog.cli.setUp")}
                        size="sm"
                        onClick={() => {
                          onClose();
                          openSetup("agents");
                        }}
                      />
                    ) : null)
                  }
                />
              )}

              {agentsApi.error ? (
                <div className="field-inline-error" role="status">
                  <span>{t("newTaskDialog.cli.loadError")}</span>
                  <PlainButton label={t("common.retry")} className="link-button" onClick={agentsApi.refresh} />
                </div>
              ) : null}

              {installedAgents.length && !branch && bakeOffsOn ? (
                <div className="bake-off-pick">
                  <CheckboxInput
                    size="sm"
                    label={t("newTaskDialog.bakeOff.label")}
                    description={t("newTaskDialog.bakeOff.description")}
                    value={bakeOff}
                    onChange={(checked) => {
                      const on = checked;
                      setBakeOff(on);
                      setRivals(
                        on
                          ? [defaultRival(account, agent, accounts, allAgents, platformCoreDefault)]
                          : [],
                      );
                      setFormError(null);
                    }}
                    isDisabled={busy || !accountsReady || !account.kind || !agent}
                    className="checkbox-row"
                  />
                  {bakeOff
                    ? rivals.map((rival, index) => (
                        <RivalFields
                          key={index}
                          index={index + 2}
                          projectId={project?.id}
                          value={rival}
                          agents={allAgents}
                          accounts={accounts}
                          loadError={accountsApi.error}
                          onRetry={accountsApi.refresh}
                          windowPlaceholder={windowPlaceholder}
                          disabled={busy}
                          onChange={(next) =>
                            setRivals((current) =>
                              current.map((item, at) => (at === index ? next : item)),
                            )
                          }
                          onRemove={
                            rivals.length > 1
                              ? () => setRivals((current) => current.filter((_, at) => at !== index))
                              : undefined
                          }
                        />
                      ))
                    : null}
                  {bakeOff && rivals.length + 1 < MAX_BAKE_OFF_CONTENDERS ? (
                    <Button
                      label={t("newTaskDialog.bakeOff.addThird")}
                      variant="ghost"
                      size="sm"
                      icon={<Icon name="plus" size={13} />}
                      isDisabled={busy}
                      className="bake-off-pick__add"
                      onClick={() =>
                        setRivals((current) => [
                          ...current,
                          defaultRival(account, agent, accounts, allAgents, platformCoreDefault),
                        ])
                      }
                    />
                  ) : null}
                </div>
              ) : null}
            </div>
          </section>

          <section className="new-task__group" aria-labelledby="new-task-where">
            <h3 className="new-task__group-title" id="new-task-where">
              {t("newTaskDialog.where.title")}
            </h3>

            <div className="form-field">
              <span className="form-label">{t("newTaskDialog.where.directory")}</span>
              <div className="task-where">
                <Icon name="folder" size={16} />
                <span className="task-where__text">
                  <span className="task-where__project">{project?.name ?? t("newTaskDialog.where.noProject")}</span>
                  <span className="task-where__path mono">{repoPath || t("newTaskDialog.where.noFolder")}</span>
                </span>
                {branch ? (
                  <span className="task-where__note">
                    {branch.runner_id
                      ? t("newTaskDialog.where.itsRepoOn", { runner: branch.runner || branch.runner_id })
                      : t("newTaskDialog.where.itsRepo")}
                  </span>
                ) : project ? (
                  <span className="task-where__note">{t("newTaskDialog.where.fromProject")}</span>
                ) : null}
              </div>
              {branch ? (
                <div className="task-where">
                  <Icon name="branch" size={16} />
                  <span className="task-where__text">
                    <span className="task-where__project mono">
                      {branch.branch || t("newTaskDialog.where.detached")}
                    </span>
                    <span className="task-where__path mono">
                      {branch.worktree ?? t("newTaskDialog.where.noWorktree")}
                    </span>
                  </span>
                  <span className="task-where__note">{t("newTaskDialog.where.continued")}</span>
                </div>
              ) : null}
              {selectedRepoInfo &&
              selectedRepoInfo.running >= (settingsApi.data?.concurrency_warning ?? 2) ? (
                <div className="callout callout--warning new-task__caution">
                  <Icon name="warning" size={15} />
                  <p className="callout__body new-task__caution-text">
                    {t("newTaskDialog.where.caution", { count: selectedRepoInfo.running })}
                  </p>
                </div>
              ) : null}
              {fieldErrors.repo ? <p className="field-error">{fieldErrors.repo}</p> : null}
            </div>

            <div className="new-task__toggles">
              <CheckboxInput
                size="sm"
                label={t("newTaskDialog.worktree.label")}
                description={
                  branch
                    ? branch.worktree
                      ? t("newTaskDialog.worktree.existing")
                      : t("newTaskDialog.worktree.checkout")
                    : bakeOff
                      ? t("newTaskDialog.worktree.bakeOff")
                      : canWorktree
                        ? worktree
                          ? t("newTaskDialog.worktree.fresh")
                          : t("newTaskDialog.worktree.shared")
                        : settingsApi.loading
                          ? t("newTaskDialog.worktree.checking")
                          : !worktreesEnabled
                            ? t("newTaskDialog.worktree.off")
                            : t("newTaskDialog.worktree.notGit")
                }
                value={Boolean(branch) || bakeOff || (canWorktree && worktree)}
                onChange={(checked) => {
                  touchedRef.current.worktree = true;
                  setWorktree(checked);
                }}
                isDisabled={Boolean(branch) || bakeOff || !canWorktree || busy}
                className="checkbox-row"
              />

              <CheckboxInput
                size="sm"
                label={t("newTaskDialog.autostart.label")}
                description={t("newTaskDialog.autostart.description")}
                value={autostart}
                onChange={(checked) => setAutostart(checked)}
                className="checkbox-row"
              />
            </div>
          </section>

          <section className="new-task__more">
            <PlainButton
              className="new-task__more-toggle"
              aria-expanded={advancedOpen}
              aria-controls="new-task-advanced"
              onClick={() => setAdvancedOpen((value) => !value)}
            >
              <Icon name="chevron-right" size={14} className="new-task__more-chevron" />
              <span className="new-task__more-label">{t("newTaskDialog.more.label")}</span>
              <span className="new-task__more-summary">{moreSummary}</span>
            </PlainButton>

            {advancedOpen ? (
              <div className="new-task__advanced" id="new-task-advanced">
                {libraryOn ? (
                  <TaskContextPickers
                    skills={availableSkills}
                    memories={availableMemories}
                    rubrics={availableRubrics}
                    skillIds={skillIds}
                    memoryIds={memoryIds}
                    rubricId={rubricId}
                    repoPath={repoPath}
                    skillsLoading={skillsApi.loading && !skillsApi.data}
                    memoriesLoading={memoriesApi.loading && !memoriesApi.data}
                    rubricsLoading={rubricsApi.loading && !rubricsApi.data}
                    disabled={busy}
                    showKnowledge={showKnowledge}
                    onSkillIdsChange={setSkillIds}
                    onMemoryIdsChange={setMemoryIds}
                    onRubricIdChange={setRubricId}
                    preview={
                      <div className="context-preview">
                        <div className="context-preview__head">
                          <span>{t("newTaskDialog.preview.title")}</span>
                          <span className="context-preview__count">
                            {t("newTaskDialog.preview.count", {
                              skills: effectiveSkillIds.length,
                              memories: effectiveMemoryIds.length,
                              rubric: previewRubric ? "yes" : "no",
                            })}
                          </span>
                        </div>

                        {previewSkills.length || previewMemories.length || previewRubric ? (
                          <>
                            <div className="context-preview__row">
                              <span className="context-preview__label">{t("newTaskDialog.preview.skills")}</span>
                              <span className="context-preview__chips">
                                {previewSkills.length ? (
                                  previewSkills.map((skill) => (
                                    <span className="context-chip" key={skill.id}>
                                      {skill.name}
                                    </span>
                                  ))
                                ) : (
                                  <span className="context-preview__none">{t("newTaskDialog.preview.none")}</span>
                                )}
                              </span>
                            </div>
                            <div className="context-preview__row">
                              <span className="context-preview__label">{t("newTaskDialog.preview.memories")}</span>
                              <span className="context-preview__chips">
                                {previewMemories.length ? (
                                  <>
                                    {previewMemories.slice(0, 8).map((memory) => (
                                      <span
                                        className="context-chip"
                                        key={memory.id}
                                        title={memory.content}
                                      >
                                        {oneLine(memory.content, 54)}
                                      </span>
                                    ))}
                                    {previewMemories.length > 8 ? (
                                      <span className="context-preview__none">
                                        {t("newTaskDialog.preview.more", {
                                          count: previewMemories.length - 8,
                                        })}
                                      </span>
                                    ) : null}
                                  </>
                                ) : (
                                  <span className="context-preview__none">{t("newTaskDialog.preview.none")}</span>
                                )}
                              </span>
                            </div>
                            <div className="context-preview__row">
                              <span className="context-preview__label">{t("newTaskDialog.preview.doneWhen")}</span>
                              <span className="context-preview__chips">
                                {previewRubric ? (
                                  <span
                                    className="context-chip"
                                    title={previewRubric.criteria.join("\n")}
                                  >
                                    {t("newTaskDialog.preview.rubric", {
                                      name: previewRubric.name,
                                      count: previewRubric.criteria.length,
                                    })}
                                  </span>
                                ) : (
                                  <span className="context-preview__none">{t("newTaskDialog.preview.noRubric")}</span>
                                )}
                              </span>
                            </div>
                          </>
                        ) : (
                          <p className="context-preview__empty">
                            {t("newTaskDialog.preview.empty")}
                          </p>
                        )}

                        <p className="context-preview__hint">
                          {t("newTaskDialog.preview.hint")}
                        </p>
                      </div>
                    }
                  />
                ) : null}

                <TaskSandboxFields project={project} value={sandbox} onChange={setSandbox} disabled={busy} />

                <div className="form-field">
                  <span className="form-label">
                    {t("newTaskDialog.context.title")}{" "}
                    <span className="form-optional">{t("newTaskDialog.optional")}</span>
                  </span>
                  <p className="form-hint">
                    {bakeOff
                      ? t("newTaskDialog.context.hintBakeOff")
                      : t("newTaskDialog.context.hint")}
                  </p>
                  <ContextSettingsFields
                    platformCore={platformCore}
                    autocompactTokens={autocompactTokens}
                    onPlatformCoreChange={(checked) => {
                      touchedRef.current.core = true;
                      setPlatformCore(checked);
                    }}
                    onAutocompactTokensChange={(value) => {
                      setAutocompactTokens(value);
                      setFormError(null);
                    }}
                    windowPlaceholder={windowPlaceholder}
                    disabled={busy}
                  />
                </div>

                <div className="form-field">
                  <span className="form-label">
                    {t("newTaskDialog.dependency.label")}{" "}
                    <span className="form-optional">{t("newTaskDialog.optional")}</span>
                  </span>
                  <p className="form-hint">{t("newTaskDialog.dependency.hint")}</p>

                  {dependency ? (
                    <div className="dependency-selected">
                      <StatusPill status={dependency.status} />
                      <span className="dependency-selected__title">{dependency.title}</span>
                      <span className="dependency-selected__id mono">
                        {shortId(dependency.id)}
                      </span>
                      <IconButton
                        label={t("newTaskDialog.dependency.remove")}
                        icon={<Icon name="close" size={12} />}
                        variant="ghost"
                        size="sm"
                        tooltip={t("newTaskDialog.dependency.remove")}
                        onClick={() => setDependency(null)}
                        className="dependency-selected__remove"
                      />
                    </div>
                  ) : (
                    <div className="dependency-picker">
                      <TextInput
                        label={t("newTaskDialog.dependency.field")}
                        isLabelHidden
                        startIcon={<Icon name="search" size={14} />}
                        isLoading={depLoading}
                        role="combobox"
                        value={depQuery}
                        onChange={(value) => {
                          setDepQuery(value);
                          setDepOpen(true);
                        }}
                        onFocus={() => setDepOpen(true)}
                        onBlur={() => {
                          window.setTimeout(() => setDepOpen(false), 140);
                        }}
                        onKeyDown={onDependencyKeyDown}
                        placeholder={t("newTaskDialog.dependency.placeholder")}
                        aria-expanded={depOpen}
                        aria-controls="dependency-options"
                        aria-autocomplete="list"
                        hasSpellCheck={false}
                        autoComplete="off"
                      />

                      {depOpen ? (
                        <div
                          className="dependency-picker__menu"
                          id="dependency-options"
                          role="listbox"
                        >
                          {depResults.length ? (
                            depResults.map((task, index) => (
                              <PlainButton
                                key={task.id}
                                role="option"
                                aria-selected={index === depActive}
                                className="dependency-option"
                                data-active={index === depActive}
                                onMouseEnter={() => setDepActive(index)}
                                onMouseDown={(event) => event.preventDefault()}
                                onClick={() => {
                                  setDependency(task);
                                  setDepQuery("");
                                  setDepOpen(false);
                                }}
                              >
                                <StatusPill status={task.status} />
                                <span className="dependency-option__main">
                                  <span className="dependency-option__title">{task.title}</span>
                                  <span className="dependency-option__meta">
                                    {shortId(task.id)} · {shortPath(task.repo_path)}
                                  </span>
                                </span>
                              </PlainButton>
                            ))
                          ) : (
                            <p className="dependency-picker__empty">
                              {depLoading
                                ? t("newTaskDialog.dependency.searching")
                                : t("newTaskDialog.dependency.none")}
                            </p>
                          )}
                        </div>
                      ) : null}
                    </div>
                  )}
                </div>

                <div className="form-field save-template">
                  <span className="form-label">{t("newTaskDialog.template.save")}</span>
                  {saveTemplateOpen ? (
                    <>
                      <div className="save-template__form">
                        <TextInput
                          id="template-name"
                          label={t("newTaskDialog.template.name")}
                          isLabelHidden
                          size="sm"
                          containerClassName="save-template__field"
                          value={templateName}
                          onChange={(value) => {
                            setTemplateName(value);
                            setTemplateError(null);
                          }}
                          onKeyDown={(event) => {
                            if (event.key === "Enter") {
                              event.preventDefault();
                              void saveTemplate();
                            }
                          }}
                          placeholder={t("newTaskDialog.template.name")}
                          maxLength={120}
                          hasAutoFocus
                          status={templateError ? { type: "error" } : undefined}
                        />
                        <Button
                          label={templateBusy ? t("common.saving") : t("newTaskDialog.template.saveButton")}
                          size="sm"
                          isDisabled={templateBusy}
                          onClick={() => void saveTemplate()}
                        />
                        <Button
                          label={t("common.cancel")}
                          variant="ghost"
                          size="sm"
                          isDisabled={templateBusy}
                          onClick={() => setSaveTemplateOpen(false)}
                        />
                      </div>
                      {templateError ? <p className="field-error"><ErrorText message={templateError} /></p> : null}
                    </>
                  ) : (
                    <div className="save-template__row">
                      <p className="form-hint">
                        {t("newTaskDialog.template.hint")}
                      </p>
                      <Button
                        label={t("newTaskDialog.template.save")}
                        variant="ghost"
                        size="sm"
                        icon={<Icon name="edit" size={12} />}
                        isDisabled={busy}
                        onClick={() => {
                          setSaveTemplateOpen(true);
                          setTemplateError(null);
                          setTemplateName((current) => current || title || "");
                        }}
                      />
                    </div>
                  )}
                </div>
              </div>
            ) : null}
          </section>

          {formError ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={formError} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}

/** One more contender of a bake-off: the first is the dialog's own picks. */
interface RivalConfig {
  account: AgentAccountRef;
  platform: string;
  model: string;
  effort: string;
  platformCore: boolean;
  /** The person ticked the core; an untouched row follows the config. */
  coreTouched?: boolean;
  /** Empty follows the Platform default, and so does 0. */
  autocompactTokens: string;
}

/** A second contender: another account or platform when there is one. */
function defaultRival(
  currentAccount: AgentAccountRef,
  currentPlatform: string,
  accounts: AgentAccount[] | undefined,
  agents: AgentInfo[],
  platformCore: boolean,
): RivalConfig {
  const currentRef = agentAccountRef(currentAccount.kind, currentAccount.account);
  const visible = visibleAgentAccounts(accounts ?? [], agents);
  const other = visible.find((account) => !sameAgentAccount(accountRefOf(account), currentRef));
  const ref = other
    ? agentAccountRef(other.kind, other.account)
    : visible[0]
      ? agentAccountRef(visible[0].kind, visible[0].account)
      : currentRef;
  const account = findAgentAccount(accounts, ref);
  let platform = resolvePlatformForAccount(account, ref, agents);
  if (sameAgentAccount(ref, currentRef) && platform === currentPlatform) {
    const alternatives = platformsForAccount(account, ref, agents).filter(
      (kind) => kind !== currentPlatform,
    );
    if (alternatives[0]) platform = alternatives[0];
  }
  if (!platform && sameAgentAccount(ref, currentRef)) platform = currentPlatform;
  return {
    account: ref,
    platform,
    ...startingModel(platform, ref, account, undefined, undefined),
    platformCore,
    autocompactTokens: "",
  };
}

function rivalInput(
  rival: RivalConfig,
  agents: AgentInfo[],
  window: { tokens?: number },
  coreTouched: boolean,
): BakeOffContenderInput {
  const info = agents.find((item) => item.kind === rival.platform);
  return {
    agent_kind: rival.platform,
    ...(agentSupportsModel(info) ? { agent_model: rival.model.trim(), agent_effort: rival.effort } : {}),
    // Explicit, "" included: the chosen account must win over inherited pins.
    agent_account: taskAgentAccountValue(rival.account),
    ...(coreTouched ? { platform_core: rival.platformCore } : {}),
    ...(window.tokens !== undefined ? { autocompact_tokens: window.tokens } : {}),
  };
}

/** The server refuses two identical configurations; say so before sending. */
function duplicateContender(
  contenders: BakeOffContenderInput[],
  defaultCore: boolean,
): string | null {
  const seen = new Map<string, number>();
  for (const [index, contender] of contenders.entries()) {
    const key = [
      contender.agent_kind,
      contender.agent_model ?? "",
      contender.agent_effort ?? "",
      contender.agent_account ?? "",
      contender.platform_core ?? defaultCore,
      contender.autocompact_tokens || "default",
    ].join("\u0000");
    const previous = seen.get(key);
    if (previous !== undefined) {
      return t("newTaskDialog.error.contenderDuplicate", { first: previous + 1, second: index + 1 });
    }
    seen.set(key, index);
  }
  return null;
}

function RivalFields({
  index,
  projectId,
  value,
  agents,
  accounts,
  loadError,
  onRetry,
  windowPlaceholder,
  disabled,
  onChange,
  onRemove,
}: {
  index: number;
  projectId?: string;
  value: RivalConfig;
  agents: AgentInfo[];
  accounts: AgentAccount[] | undefined;
  loadError?: unknown;
  onRetry?: () => void;
  windowPlaceholder: string;
  disabled: boolean;
  onChange: (next: RivalConfig) => void;
  onRemove?: () => void;
}): ReactNode {
  const info = agents.find((item) => item.kind === value.platform);
  const selectedAccount = findAgentAccount(accounts, value.account);
  const accountMissing = Boolean(accounts && value.account.kind && !selectedAccount);
  const rule = accountModelRule(value.platform, value.account);
  // A model picked by hand stays while the new choice accepts it; one that is
  // only the old account's default gives way to the new account's.
  const modelFor = (
    platform: string,
    ref: AgentAccountRef,
    account: AgentAccount | undefined,
  ): { model: string; effort: string } => {
    const before = startingModel(value.platform, value.account, selectedAccount, undefined, undefined);
    const picked = value.model !== before.model || value.effort !== before.effort;
    if (picked && modelMatchesRule(accountModelRule(platform, ref), value.model)) {
      return { model: value.model, effort: value.effort };
    }
    return startingModel(platform, ref, account, undefined, undefined);
  };
  const changeAccount = (next: AgentAccountRef) => {
    const nextAccount = findAgentAccount(accounts, next);
    const platform = resolvePlatformForAccount(nextAccount, next, agents);
    onChange({ ...value, account: next, platform, ...modelFor(platform, next, nextAccount) });
  };
  const changePlatform = (next: string) => {
    onChange({ ...value, platform: next, ...modelFor(next, value.account, selectedAccount) });
  };
  return (
    <fieldset className="bake-off-pick__rival">
      <legend className="bake-off-pick__legend">
        {t("newTaskDialog.contender", { index })}
        {onRemove ? (
          <PlainButton label={t("common.remove")} className="link-button" onClick={onRemove} isDisabled={disabled} />
        ) : null}
      </legend>
      <AgentAccountFields
        projectId={projectId}
        accounts={accounts}
        agents={agents}
        account={value.account}
        platform={value.platform}
        onAccountChange={changeAccount}
        onPlatformChange={changePlatform}
        disabled={disabled}
        loadError={loadError}
        onRetry={onRetry}
        labelHidden
      />
      <AgentModelFields
        paidBy={value.account}
        agent={info}
        projectId={projectId}
        account={claudeModelAccountFor(value.platform, value.account, accountMissing)}
        modelRule={rule}
        value={{ model: value.model, effort: value.effort }}
        onChange={(next) => onChange({ ...value, model: next.model, effort: next.effort })}
        disabled={disabled}
      />
      <ContextSettingsFields
        platformCore={value.platformCore}
        autocompactTokens={value.autocompactTokens}
        onPlatformCoreChange={(checked) =>
          onChange({ ...value, platformCore: checked, coreTouched: true })
        }
        onAutocompactTokensChange={(next) => onChange({ ...value, autocompactTokens: next })}
        windowPlaceholder={windowPlaceholder}
        disabled={disabled}
      />
    </fieldset>
  );
}
