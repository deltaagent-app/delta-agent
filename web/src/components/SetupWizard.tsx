import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { Switch } from "@astryxdesign/core/Switch";
import { TextArea } from "@astryxdesign/core/TextArea";
import {
  createProject,
  createSampleProject,
  createTask,
  errorMessage,
  getSettings,
  getSetup,
  updateProject,
  updateSettings,
  type ModuleKey,
  type PermissionMode,
  type Project,
  type SandboxState,
  type RuntimeBackend,
  type SetupAccess,
  type SetupAgent,
  type SetupStatus,
  type Settings,
  type TaskStatus,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { useViewer } from "../lib/viewer";
import { NewOperatorTokenDialog } from "./OperatorToken";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { useProject } from "../lib/project";
import { useNavigate } from "../lib/router";
import { moduleDescription, moduleLabel } from "../lib/modules";
import { serverText, t, tRich } from "../i18n";
import { formatDate } from "../lib/format";
import {
  SETUP_STEPS,
  useSetup,
  type SetupStep,
} from "../lib/setup";
import { enterDemo } from "../lib/demo";
import {
  isSampleProject,
  SAMPLE_BRIEFS,
  sampleBrief,
  sampleBriefText,
  type SampleBriefKey,
} from "../lib/sampleBriefs";
import { AgentBadge } from "./AgentBadge";
import { CopyButton } from "./CopyButton";
import { FolderBrowser } from "./FolderBrowser";
import {
  CloneEnded,
  CloneFields,
  CloneProgress,
  EMPTY_CLONE,
  cloneInput,
  repoFolder,
  useCloneJob,
  type CloneDraft,
} from "./CloneRepository";
import { HerdrInstallLink } from "./HerdrProblem";
import { Icon } from "./Icon";
import { PermissionModeField } from "./PermissionModeField";
import { RunsInField, focusRunsIn } from "./RunsInField";
import { Skeleton } from "./Skeleton";
import { StatusPill } from "./StatusPill";

/** The first task's title. */
export function firstTaskTitle(): string {
  return t("setupWizard.task.firstTitle");
}

/** The first task's brief: it reads and explains, and changes nothing. */
export function firstTaskBrief(): string {
  return t("setupWizard.task.firstBrief");
}

/**
 * First-run setup. It opens by itself while there is no project and
 * stays open until it is finished or closed; Settings and the dashboard open
 * it again at a step. Each step checks something live and explains in place
 * what blocks the first task: no agent CLI, a CLI that is not signed in, a
 * runtime that does not answer, an open API.
 */
export function SetupWizard(): ReactNode {
  const setup = useSetup();
  const { projects, activeProjects, error: projectsError } = useProject();
  const navigate = useNavigate();
  const hasProject = activeProjects.length > 0;

  // The first setup is the one that finds no project, not even an archived
  // one. It stays the first once it made one, also across a reload.
  const first = projects.length === 0 && !projectsError;
  const { updateSetup } = setup;
  useEffect(() => {
    // The guide and tour this browser keeps may be of an earlier installation.
    if (first) updateSetup({ initial: true, tour: undefined, guideTaskId: undefined });
    // Only what the wizard finds decides, never the state itself: another tab
    // that finishes setup starts the tour, while this one may still list no
    // project. updateSetup is new on every render.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [first]);

  const statusApi = useApi((signal) => getSetup(false, signal), []);
  const settingsApi = useApi((signal) => getSettings(signal), []);
  const [rechecking, setRechecking] = useState(false);
  // One check at a time: coming back to the page by clicking its button asks
  // for two, and both take the answer of the first.
  const checkRef = useRef<Promise<SetupStatus> | null>(null);
  const check = async () => {
    checkRef.current ??= getSetup(true).finally(() => {
      checkRef.current = null;
    });
    statusApi.setData(await checkRef.current);
  };
  const recheck = async () => {
    if (rechecking) return false;
    setRechecking(true);
    try {
      await check();
      return true;
    } catch (error) {
      toast.error(t("setupWizard.error.recheck", { error: errorMessage(error) }));
      return false;
    } finally {
      setRechecking(false);
    }
  };

  const index = Math.max(
    0,
    SETUP_STEPS.findIndex((step) => step.key === setup.step),
  );
  const step = SETUP_STEPS[index];

  // Installing and signing in happen in a terminal, so coming back from it
  // checks again. A check that fails keeps what the page shows.
  const checkOnReturn = useRef<(() => void) | null>(null);
  checkOnReturn.current =
    (step.key === "agents" || step.key === "task") && statusApi.data?.agents.some(agentNeeds)
      ? () => void check().catch(() => undefined)
      : null;
  useEffect(() => {
    const onReturn = () => {
      if (document.visibilityState === "visible") checkOnReturn.current?.();
    };
    document.addEventListener("visibilitychange", onReturn);
    window.addEventListener("focus", onReturn);
    return () => {
      document.removeEventListener("visibilitychange", onReturn);
      window.removeEventListener("focus", onReturn);
    };
  }, []);

  const go = (key: SetupStep) => setup.updateSetup({ step: key });
  const next = () => {
    const following = SETUP_STEPS[index + 1];
    if (following) go(following.key);
  };
  const back = index > 0 ? () => go(SETUP_STEPS[index - 1].key) : undefined;
  const finish = (to = "/work") => {
    // A toast of the last step would cover the tour's buttons.
    toast.clear();
    setup.closeSetup();
    navigate(to, { replace: true });
  };

  // A new step moves focus to its heading, so a keyboard or screen reader
  // user lands on what changed.
  const headingRef = useRef<HTMLHeadingElement>(null);
  const shownStep = useRef(step.key);
  useEffect(() => {
    if (shownStep.current === step.key) return;
    shownStep.current = step.key;
    headingRef.current?.focus({ preventScroll: false });
  }, [step.key]);

  const shared: StepProps = {
    status: statusApi.data,
    statusError: statusApi.data ? null : statusApi.error,
    statusLoading: statusApi.loading && !statusApi.data,
    recheck,
    rechecking,
    settings: settingsApi.data,
    onSettings: settingsApi.setData,
    next,
    back,
    go,
    finish,
  };

  return (
    <main className="main-content wizard" id="main" tabIndex={-1}>
      <div className="wizard__panel">
        <header className="wizard__head">
          <img src="/icon.svg" width="40" height="40" alt="" />
          <div className="wizard__heading">
            <p className="wizard__label engraved">{t("setupWizard.label")}</p>
            <p className="wizard__progress">
              {t("setupWizard.progress", { step: index + 1, total: SETUP_STEPS.length })}
            </p>
          </div>
          {hasProject ? (
            <Button
              label={t("setupWizard.close")}
              variant="ghost"
              size="sm"
              icon={<Icon name="close" size={14} />}
              onClick={() => finish()}
            />
          ) : null}
        </header>

        <div className="wizard__body">
          <nav className="wizard__steps" aria-label={t("setupWizard.steps")}>
            <ol>
              {SETUP_STEPS.map((item, i) => (
                <li key={item.key}>
                  <PlainButton
                    className="wizard__step-link"
                    data-state={i < index ? "past" : i === index ? "current" : "next"}
                    aria-current={i === index ? "step" : undefined}
                    onClick={() => go(item.key)}
                  >
                    <span className="wizard__step-number" aria-hidden="true">
                      {i + 1}
                    </span>
                    <span className="wizard__step-label">{t(item.label)}</span>
                  </PlainButton>
                </li>
              ))}
            </ol>
          </nav>

          <section className="wizard__step" aria-labelledby="wizard-step-title">
            <h1 className="wizard__title" id="wizard-step-title" tabIndex={-1} ref={headingRef}>
              {t(step.title)}
            </h1>
            {step.key === "agents" ? <AgentsStep {...shared} /> : null}
            {step.key === "runtime" ? <RuntimeStep {...shared} /> : null}
            {step.key === "security" ? <SecurityStep {...shared} /> : null}
            {step.key === "modules" ? <ModulesStep {...shared} /> : null}
            {step.key === "project" ? <ProjectStep {...shared} /> : null}
            {step.key === "task" ? <FirstTaskStep {...shared} /> : null}
          </section>
        </div>
      </div>
    </main>
  );
}

interface StepProps {
  status: SetupStatus | null;
  statusError: unknown;
  statusLoading: boolean;
  /** Asks the CLIs again; false when that failed, which it has then said. */
  recheck: () => Promise<boolean>;
  rechecking: boolean;
  settings: Settings | null;
  onSettings: (settings: Settings) => void;
  next: () => void;
  back?: () => void;
  go: (step: SetupStep) => void;
  finish: (to?: string) => void;
}

/* ── Shared pieces ──────────────────────────────────────────────────────── */

function StepActions({
  back,
  children,
}: {
  back?: () => void;
  children: ReactNode;
}): ReactNode {
  return (
    <div className="wizard__actions">
      {back ? (
        <Button
          label={t("common.back")}
          variant="ghost"
          icon={<Icon name="arrow-left" size={14} />}
          onClick={back}
        />
      ) : null}
      <span className="wizard__actions-end">{children}</span>
    </div>
  );
}

type FactTone = "ok" | "caution" | "info";

/** One finding: an icon for its tone and a sentence. Never a lamp colour. */
function Fact({ tone, children }: { tone: FactTone; children: ReactNode }): ReactNode {
  return (
    <li className="wizard-fact" data-tone={tone}>
      <Icon name={tone === "ok" ? "check" : tone === "caution" ? "warning" : "info"} size={14} />
      <span>{children}</span>
    </li>
  );
}

/** A command to run in a terminal, with a copy button; label names the button. */
function Command({ command, label }: { command: string; label: string }): ReactNode {
  return (
    <span className="wizard-command">
      <code className="code-inline">{command}</code>
      <CopyButton value={command} label={label} />
    </span>
  );
}

function Caution({ title, children }: { title: string; children?: ReactNode }): ReactNode {
  return (
    <div className="callout callout--warning wizard-callout" role="note">
      <Icon name="warning" size={16} />
      <div className="callout__body">
        <p className="callout__title">{title}</p>
        {children ? <div className="callout__text">{children}</div> : null}
      </div>
    </div>
  );
}

/** Where other devices reach Platform: [server] public_url and tls. */
function RemoteAccessFacts({ access }: { access: SetupAccess }): ReactNode {
  const url = access.public_url ?? "";
  const command = "delta-agent config set server.public_url=https://…";
  return (
    <>
      <h2 className="wizard__subhead">{t("setupWizard.security.remote")}</h2>
      {url ? (
        <ul className="wizard-facts">
          <Fact tone="ok">
            {tRich("setupWizard.security.remote.at", { url: <span className="mono">{url}</span> })}
          </Fact>
          {access.tls === "acme" ? (
            <Fact tone="ok">{t("setupWizard.security.remote.acme")}</Fact>
          ) : access.tls === "files" ? (
            <Fact tone="ok">{t("setupWizard.security.remote.files")}</Fact>
          ) : url.startsWith("https://") ? (
            <Fact tone="info">{t("setupWizard.security.remote.proxy")}</Fact>
          ) : (
            <Fact tone="caution">{t("setupWizard.security.remote.plain")}</Fact>
          )}
        </ul>
      ) : (
        <p className="wizard__note">
          {tRich("setupWizard.security.remote.off", {
            command: <Command command={command} label={t("setupWizard.security.remote.copy")} />,
            guide: <span className="mono">docs/guides/remote.md</span>,
          })}
        </p>
      )}
    </>
  );
}

function StatusLoading({ error, onRetry }: { error: unknown; onRetry: () => void }): ReactNode {
  if (error) {
    return (
      <div className="field-inline-error" role="status">
        <span>{t("setupWizard.error.checks", { error: errorMessage(error) })}</span>
        <PlainButton label={t("common.tryAgain")} className="link-button" onClick={onRetry} />
      </div>
    );
  }
  return (
    <div className="wizard-loading" role="status">
      <span className="sr-only">{t("setupWizard.checking")}</span>
      {[0, 1, 2].map((key) => (
        <Skeleton key={key} width="100%" height={64} />
      ))}
    </div>
  );
}

function CheckAgain({ busy, onClick }: { busy: boolean; onClick: () => void }): ReactNode {
  return (
    <Button
      label={busy ? t("setupWizard.checkAgain.busy") : t("setupWizard.checkAgain.label")}
      variant="ghost"
      size="sm"
      icon={<Icon name="retry" size={13} />}
      isDisabled={busy}
      aria-busy={busy}
      onClick={onClick}
    />
  );
}

/** What a person still does in a terminal before tasks can use this CLI. */
function agentNeeds(agent: SetupAgent): "install" | "sign_in" | null {
  if (!agent.installed) return "install";
  return agent.sign_in.state === "signed_in" ? null : "sign_in";
}

/**
 * Check again beside the command it follows, with what the check found. It
 * stays enabled while it checks, so it keeps the keyboard focus.
 */
function AgentCheck({
  agent,
  busy,
  checkedAt,
  onCheck,
}: {
  agent: SetupAgent;
  busy: boolean;
  checkedAt: string | undefined;
  onCheck: () => Promise<boolean>;
}): ReactNode {
  const needs = agentNeeds(agent);
  // What was missing when the button was pressed: the answer is about that.
  const [asked, setAsked] = useState<"install" | "sign_in" | null>(null);
  const [checking, setChecking] = useState(false);
  const press = async () => {
    if (checking || busy) return;
    setChecking(true);
    setAsked((await onCheck()) ? needs : null);
    setChecking(false);
  };
  const time = formatDate(checkedAt, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  return (
    <div className="wizard-check">
      <Button
        label={t("setupWizard.agent.check", { agent: agent.label })}
        variant="secondary"
        size="sm"
        icon={<Icon name="retry" size={13} />}
        aria-busy={checking}
        onClick={() => void press()}
      >
        {checking ? t("setupWizard.checkAgain.busy") : t("setupWizard.checkAgain.label")}
      </Button>
      <span className="wizard-check__result" role="status">
        {checking || !asked || asked !== needs
          ? null
          : needs === "install"
            ? t("setupWizard.agent.stillMissing", { time })
            : agent.sign_in.state === "signed_out"
              ? t("setupWizard.agent.stillSignedOut", { time })
              : t("setupWizard.agent.stillUnknown", { time })}
      </span>
    </div>
  );
}

function sameSet(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((value) => b.includes(value));
}

/* ── 1. Agents ──────────────────────────────────────────────────────────── */

function AgentsStep(props: StepProps): ReactNode {
  const { status, settings, onSettings, next, back, recheck, rechecking } = props;
  const agents = status?.agents ?? [];
  const editable = settings?.editable?.["agents.allowed"];
  const configured = editable?.value ?? settings?.allowed_agents ?? [];
  const builtin = new Set(agents.map((agent) => agent.kind));
  // Nothing configured yet: offer every CLI that is installed and signed in.
  const suggested = configured.length
    ? agents.filter((agent) => configured.includes(agent.kind)).map((agent) => agent.kind)
    : agents
        .filter((agent) => agent.installed && agent.sign_in.state === "signed_in")
        .map((agent) => agent.kind);
  const [picked, setPicked] = useState<string[] | null>(null);
  const chosen = picked ?? suggested;
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const toggle = (kind: string, on: boolean) => {
    setError(null);
    setPicked((current) => {
      const base = current ?? suggested;
      return on ? [...base.filter((k) => k !== kind), kind] : base.filter((k) => k !== kind);
    });
  };

  const save = async () => {
    if (saving) return;
    const wanted = [
      ...agents.filter((agent) => chosen.includes(agent.kind)).map((agent) => agent.kind),
      // Kinds this step does not list stay as they are.
      ...configured.filter((kind) => !builtin.has(kind)),
    ];
    if (!editable || sameSet(wanted, configured)) {
      next();
      return;
    }
    setSaving(true);
    setError(null);
    try {
      onSettings(await updateSettings({ "agents.allowed": wanted }));
      setPicked(null);
      toast.success(t("setupWizard.agents.enabled", { count: chosen.length }));
      next();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setSaving(false);
    }
  };

  const isolationNote =
    status?.isolation === "container"
      ? t("setupWizard.agents.container")
      : status?.isolation === "agent_user"
        ? status.agent_user
          ? t("setupWizard.agents.agentUser", { user: status.agent_user })
          : t("setupWizard.agents.agentUserUnnamed")
        : null;
  const installedCount = agents.filter((agent) => agent.installed).length;

  return (
    <>
      <p className="wizard__lede">{t("setupWizard.agents.lede")}</p>
      {isolationNote ? <p className="wizard__note">{isolationNote}</p> : null}

      {!status ? (
        <StatusLoading error={props.statusError} onRetry={() => void recheck()} />
      ) : (
        <ul className="wizard-agents" aria-label={t("setupWizard.agents.list")}>
          {agents.map((agent) => (
            <AgentRow
              key={agent.kind}
              agent={agent}
              checked={chosen.includes(agent.kind)}
              disabled={saving || !editable}
              onChange={(on) => toggle(agent.kind, on)}
              checking={rechecking}
              checkedAt={status.checked_at}
              onCheck={recheck}
            />
          ))}
        </ul>
      )}

      {status && installedCount === 0 ? (
        <Caution title={t("setupWizard.agents.noneInstalled.title")}>
          {t("setupWizard.agents.noneInstalled.body")}
        </Caution>
      ) : null}
      {status && editable && chosen.length === 0 && installedCount > 0 ? (
        <Caution title={t("setupWizard.agents.noneChosen.title")}>
          {t("setupWizard.agents.noneChosen.body")}
        </Caution>
      ) : null}
      {settings && !editable ? (
        <p className="wizard__note">{t("setupWizard.agents.configured")}</p>
      ) : null}
      {error ? (
        <p className="field-error" role="alert">
          {t("setupWizard.error.save", { error })}
        </p>
      ) : null}
      <p className="wizard__note wizard__note--prose">
        {tRich("setupWizard.agents.demo", {
          link: (
            <PlainButton
              label={t("setupWizard.agents.demoLink")}
              className="link-button"
              onClick={enterDemo}
            />
          ),
        })}
      </p>

      <StepActions back={back}>
        <CheckAgain busy={rechecking} onClick={() => void recheck()} />
        <Button
          label={
            saving
              ? t("common.saving")
              : chosen.length
                ? t("setupWizard.agents.enable")
                : t("common.continue")
          }
          variant="primary"
          isDisabled={saving || !status}
          aria-busy={saving}
          onClick={() => void save()}
        />
      </StepActions>
    </>
  );
}

function AgentRow({
  agent,
  checked,
  disabled,
  onChange,
  checking,
  checkedAt,
  onCheck,
}: {
  agent: SetupAgent;
  checked: boolean;
  disabled: boolean;
  onChange: (checked: boolean) => void;
  checking: boolean;
  checkedAt: string | undefined;
  onCheck: () => Promise<boolean>;
}): ReactNode {
  const signIn = agent.sign_in;
  const needs = agentNeeds(agent);
  // Once nothing is missing the button goes; focus it held moves to the choice
  // it opened up.
  const rowRef = useRef<HTMLLIElement>(null);
  const pressed = useRef(false);
  useEffect(() => {
    if (needs || !pressed.current) return;
    pressed.current = false;
    if (document.activeElement === document.body) {
      rowRef.current?.querySelector<HTMLInputElement>("input")?.focus();
    }
  }, [needs]);
  const signInDetail = signIn.detail
    ? serverText(signIn.detail_msg, signIn.detail).replace(/\.$/, "")
    : "";
  const signInCommand = (
    <Command
      command={agent.login_command}
      label={t("setupWizard.agent.copySignIn", { agent: agent.label })}
    />
  );
  return (
    <li className="wizard-agent" data-chosen={checked} ref={rowRef}>
      <div className="wizard-agent__head">
        <AgentBadge kind={agent.kind} label={agent.label} />
        {agent.path ? (
          <span className="wizard-agent__path mono" title={agent.path}>
            {agent.path}
          </span>
        ) : null}
        <CheckboxInput
          size="sm"
          label={t("setupWizard.agent.use", { agent: agent.label })}
          value={checked}
          isDisabled={disabled || !agent.installed}
          disabledMessage={agent.installed ? undefined : t("setupWizard.agent.notInstalledReason", { agent: agent.label })}
          onChange={(value) => onChange(value)}
          className="wizard-agent__use"
        />
      </div>
      <ul className="wizard-facts">
        {!agent.installed ? (
          <Fact tone="caution">
            {t("setupWizard.agent.notInstalled")}
            {agent.install ? (
              <>
                {" "}
                {tRich("setupWizard.agent.install", {
                  command: (
                    <Command
                      command={agent.install.command}
                      label={t("setupWizard.agent.copyInstall", { agent: agent.label })}
                    />
                  ),
                  guide: (chunks) => (
                    <a href={agent.install?.docs} target="_blank" rel="noreferrer">
                      {chunks}
                    </a>
                  ),
                })}
              </>
            ) : null}
          </Fact>
        ) : (
          <VersionFact agent={agent} />
        )}
        {agent.installed ? (
          signIn.state === "signed_in" ? (
            <Fact tone="ok">
              {signIn.method
                ? t("setupWizard.agent.signedInWith", { method: serverText(signIn.method_msg, signIn.method) })
                : t("setupWizard.agent.signedIn")}
            </Fact>
          ) : signIn.state === "signed_out" ? (
            <Fact tone="caution">
              {signInDetail
                ? tRich("setupWizard.agent.signedOutDetail", { detail: signInDetail, command: signInCommand })
                : tRich("setupWizard.agent.signedOut", { command: signInCommand })}
            </Fact>
          ) : (
            <Fact tone="info">
              {signInDetail
                ? tRich("setupWizard.agent.signInUnknownDetail", {
                    detail: signInDetail,
                    command: signInCommand,
                  })
                : tRich("setupWizard.agent.signInUnknown", { command: signInCommand })}
            </Fact>
          )
        ) : null}
      </ul>
      {needs ? (
        <AgentCheck
          agent={agent}
          busy={checking}
          checkedAt={checkedAt}
          onCheck={() => {
            pressed.current = true;
            return onCheck();
          }}
        />
      ) : null}
    </li>
  );
}

function VersionFact({ agent }: { agent: SetupAgent }): ReactNode {
  if (!agent.version) {
    return (
      <Fact tone="info">
        {agent.version_note
          ? serverText(agent.version_note_msg, agent.version_note)
          : t("setupWizard.version.unknown")}
      </Fact>
    );
  }
  const version = <span className="mono">{agent.version}</span>;
  switch (agent.compat) {
    case "ok":
      return <Fact tone="ok">{tRich("setupWizard.version.ok", { version })}</Fact>;
    case "old":
      return (
        <Fact tone="caution">{tRich("setupWizard.version.old", { version, min: agent.range.min })}</Fact>
      );
    case "new":
      return (
        <Fact tone="info">
          {tRich("setupWizard.version.new", { version, verified: agent.range.verified })}
        </Fact>
      );
    default:
      return <Fact tone="info">{tRich("setupWizard.version.plain", { version })}</Fact>;
  }
}

/* ── 2. Runtime ─────────────────────────────────────────────────────────── */


function RuntimeStep(props: StepProps): ReactNode {
  const { status, onSettings, next, back, recheck, rechecking } = props;
  const runtime = status?.runtime;
  const [choice, setChoice] = useState<RuntimeBackend | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const current = runtime?.backend ?? "herdr";
  const selected = choice ?? runtime?.recommended ?? current;
  const herdr = runtime?.herdr;
  const health = runtime?.health;

  const switchBackend = async () => {
    if (saving) return;
    setSaving(true);
    setError(null);
    try {
      onSettings(await updateSettings({ "runtime.backend": selected }));
      toast.success(t("setupWizard.runtime.switched", { backend: selected }));
      setChoice(null);
      await recheck();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setSaving(false);
    }
  };

  const herdrDescription = herdr
    ? herdr.installed
      ? herdr.version
        ? t("setupWizard.runtime.herdr.foundVersion", {
            version: herdr.version,
            path: herdr.path,
            min: herdr.min_version,
            protocol: herdr.protocol,
          })
        : t("setupWizard.runtime.herdr.found", {
            path: herdr.path,
            min: herdr.min_version,
            protocol: herdr.protocol,
          })
      : t("setupWizard.runtime.herdr.missing", { min: herdr.min_version, protocol: herdr.protocol })
    : "";

  return (
    <>
      <p className="wizard__lede">{t("setupWizard.runtime.lede")}</p>

      {!runtime ? (
        <StatusLoading error={props.statusError} onRetry={() => void recheck()} />
      ) : (
        <>
          <ul className="wizard-facts wizard-facts--lead">
            {health?.ok ? (
              <Fact tone="ok">
                {health.version
                  ? health.protocol
                    ? tRich("setupWizard.runtime.answersProtocol", {
                        backend: current,
                        version: <span className="mono">{health.version}</span>,
                        protocol: health.protocol,
                      })
                    : tRich("setupWizard.runtime.answersVersion", {
                        backend: current,
                        version: <span className="mono">{health.version}</span>,
                      })
                  : t("setupWizard.runtime.answers", { backend: current })}
              </Fact>
            ) : (
              <Fact tone="caution">
                {health?.error && !health.problem
                  ? tRich("setupWizard.runtime.silentError", {
                      backend: current,
                      error: <span className="mono wizard-error-text">{health.error}</span>,
                    })
                  : t("setupWizard.runtime.silent", { backend: current })}
              </Fact>
            )}
          </ul>

          <RadioList
            label={t("setupWizard.runtime.choice")}
            value={selected}
            onChange={(value) => {
              setChoice(value as RuntimeBackend);
              setError(null);
            }}
            isDisabled={saving}
          >
            <RadioListItem
              value="direct"
              label={
                <span className="wizard-option__label">
                  {t("setupWizard.runtime.direct.label")}
                  {runtime.recommended === "direct" ? (
                    <span className="tag-chip">{t("setupWizard.runtime.recommended")}</span>
                  ) : null}
                  {current === "direct" ? <span className="tag-chip">{t("setupWizard.runtime.current")}</span> : null}
                </span>
              }
              description={
                runtime.host_supported
                  ? t("setupWizard.runtime.direct.description")
                  : t("setupWizard.runtime.direct.unsupported")
              }
              isDisabled={!runtime.host_supported}
            />
            <RadioListItem
              value="herdr"
              label={
                <span className="wizard-option__label">
                  herdr
                  {runtime.recommended === "herdr" ? (
                    <span className="tag-chip">{t("setupWizard.runtime.recommended")}</span>
                  ) : null}
                  {current === "herdr" ? <span className="tag-chip">{t("setupWizard.runtime.current")}</span> : null}
                </span>
              }
              description={`${t("setupWizard.runtime.herdr.adds")} ${herdrDescription}`}
            />
          </RadioList>
          <p className="wizard__note">{serverText(runtime.reason_msg, runtime.reason)}</p>
          {selected === "herdr" && herdr && !herdr.installed ? (
            <Caution title={t("setupWizard.runtime.herdr.missingTitle")}>
              {tRich("setupWizard.runtime.herdr.missingBody", {
                min: herdr.min_version,
                binary: <span className="mono">{herdr.binary}</span>,
              })}{" "}
              {herdr.install_url ? <HerdrInstallLink url={herdr.install_url} /> : null}
            </Caution>
          ) : null}
          {selected === "herdr" && herdr?.installed && herdr.compat === "old" ? (
            <Caution title={t("herdrProblem.title.old", { version: herdr.version ?? "" })}>
              {t("setupWizard.runtime.herdr.oldBody", { min: herdr.min_version })}{" "}
              {herdr.install_url ? <HerdrInstallLink url={herdr.install_url} update /> : null}
            </Caution>
          ) : null}
          {selected === "herdr" && herdr?.installed && herdr.compat === "new" ? (
            <p className="wizard__note">
              {t("setupWizard.runtime.herdr.newer", {
                version: herdr.version ?? "",
                verified: herdr.verified_version ?? "",
              })}
            </p>
          ) : null}
          {selected === "herdr" ? (
            <p className="wizard__note wizard__note--prose">
              {tRich("setupWizard.runtime.herdr.hooks", {
                code: (chunks) => <code className="code-inline">{chunks}</code>,
              })}
            </p>
          ) : null}
        </>
      )}

      {error ? (
        <p className="field-error" role="alert">
          {t("setupWizard.error.switch", { error })}
        </p>
      ) : null}

      <StepActions back={back}>
        <CheckAgain busy={rechecking} onClick={() => void recheck()} />
        {runtime && selected !== current ? (
          <Button
            label={saving ? t("setupWizard.runtime.switching") : t("setupWizard.runtime.use", { backend: selected })}
            variant="primary"
            isDisabled={saving}
            aria-busy={saving}
            onClick={() => void switchBackend()}
          />
        ) : (
          <Button label={t("common.continue")} variant="primary" isDisabled={!runtime} onClick={next} />
        )}
      </StepActions>
    </>
  );
}

/* ── 3. Security ────────────────────────────────────────────────────────── */

function SecurityStep(props: StepProps): ReactNode {
  const { status, settings, onSettings, next, back } = props;
  const { project, reload } = useProject();
  const access = status?.access;
  const worktrees = settings?.editable?.["git.worktrees"];
  const [worktreesOn, setWorktreesOn] = useState<boolean | null>(null);
  const [mode, setMode] = useState<PermissionMode | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [tokenDialog, setTokenDialog] = useState(false);
  const viewer = useViewer();
  const storedMode = project?.permission_mode ?? "cli";
  const chosenMode = mode ?? storedMode;
  const chosenWorktrees = worktreesOn ?? worktrees?.value ?? settings?.worktrees_enabled ?? true;

  const save = async () => {
    if (saving) return;
    setSaving(true);
    setError(null);
    try {
      if (worktrees && worktreesOn !== null && worktreesOn !== worktrees.value) {
        onSettings(await updateSettings({ "git.worktrees": worktreesOn }));
      }
      if (project && mode && mode !== storedMode) {
        await updateProject(project.id, { permission_mode: mode });
        await reload();
      }
      setMode(null);
      setWorktreesOn(null);
      next();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setSaving(false);
    }
  };

  return (
    <>
      <p className="wizard__lede">{t("setupWizard.security.lede")}</p>

      <h2 className="wizard__subhead">{t("setupWizard.security.api")}</h2>
      {!access ? (
        <StatusLoading error={props.statusError} onRetry={() => void props.recheck()} />
      ) : access.auth === "off" ? (
        <>
          <Caution
            title={
              access.loopback
                ? t("setupWizard.security.open.loopbackTitle")
                : t("setupWizard.security.open.networkTitle", { addr: access.addr })
            }
          >
            {access.loopback
              ? t("setupWizard.security.open.loopbackBody")
              : t("setupWizard.security.open.networkBody")}
          </Caution>
          <div className="wizard__how">
            <Button
              label={t("setupWizard.security.turnOn")}
              variant="secondary"
              onClick={() => setTokenDialog(true)}
            />
          </div>
          {tokenDialog ? (
            <NewOperatorTokenDialog
              replaces={false}
              onClose={() => setTokenDialog(false)}
              onDone={() => {
                setTokenDialog(false);
                viewer.refresh();
                void props.recheck();
              }}
            />
          ) : null}
        </>
      ) : (
        <ul className="wizard-facts">
          <Fact tone="ok">{t("setupWizard.security.token.on")}</Fact>
          {access.auth === "token" ? (
            <Fact tone="caution">
              {tRich("setupWizard.security.token.plain", {
                setting: <span className="mono">token_sha256</span>,
              })}
            </Fact>
          ) : (
            <Fact tone="ok">{t("setupWizard.security.token.hashed")}</Fact>
          )}
        </ul>
      )}

      {access ? <RemoteAccessFacts access={access} /> : null}

      {/* What a mode means depends on sandbox or host, so a project that is still to come gets it there. */}
      {project ? (
        <>
          <h2 className="wizard__subhead">{t("setupWizard.security.permissions")}</h2>
          <PermissionModeField
            label={t("setupWizard.security.permissions.labelProject", { project: project.name })}
            value={chosenMode}
            onChange={(next) => {
              if (next) setMode(next);
            }}
            sandboxed={project.sandbox}
            disabled={saving}
            note={t("setupWizard.security.permissions.noteProject")}
          />
        </>
      ) : null}

      <h2 className="wizard__subhead">{t("setupWizard.security.worktrees")}</h2>
      {worktrees ? (
        <Switch
          label={t("setupWizard.security.worktrees.label")}
          description={t("setupWizard.security.worktrees.description")}
          value={chosenWorktrees}
          isDisabled={saving}
          onChange={(value) => setWorktreesOn(value)}
        />
      ) : (
        <p className="wizard__note">
          {t("setupWizard.security.worktrees.configured", { state: chosenWorktrees ? "on" : "off" })}
        </p>
      )}

      {error ? (
        <p className="field-error" role="alert">
          {t("setupWizard.error.save", { error })}
        </p>
      ) : null}

      <StepActions back={back}>
        <Button
          label={saving ? t("common.saving") : t("common.continue")}
          variant="primary"
          isDisabled={saving}
          aria-busy={saving}
          onClick={() => void save()}
        />
      </StepActions>
    </>
  );
}

/* ── 4. Modules ─────────────────────────────────────────────────────────── */

function ModulesStep(props: StepProps): ReactNode {
  const { settings, onSettings, next, back } = props;
  const catalog = settings?.modules ?? [];
  const current = settings?.editable?.["modules.enabled"]?.value;
  const [picked, setPicked] = useState<ModuleKey[] | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const chosen = picked ?? current ?? [];

  const save = async () => {
    if (saving) return;
    if (picked === null || current === undefined || sameSet(picked, current)) {
      next();
      return;
    }
    setSaving(true);
    setError(null);
    try {
      // Catalogue order keeps the stored list tidy.
      const keys = catalog.map((module) => module.key).filter((key) => chosen.includes(key));
      onSettings(await updateSettings({ "modules.enabled": keys }));
      setPicked(null);
      next();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setSaving(false);
    }
  };

  return (
    <>
      <p className="wizard__lede">{t("setupWizard.modules.lede")}</p>
      {!settings ? (
        <StatusLoading error={null} onRetry={() => undefined} />
      ) : catalog.length && current ? (
        <CheckboxList
          label={t("setupWizard.modules.list")}
          isLabelHidden
          density="compact"
          value={chosen}
          isDisabled={saving}
          onChange={(values) => setPicked(values as ModuleKey[])}
        >
          {catalog.map((module) => (
            <CheckboxListItem
              key={module.key}
              value={module.key}
              label={moduleLabel(module.key)}
              aria-label={moduleLabel(module.key)}
              align="first-line"
              description={<span className="wizard-module__description">{moduleDescription(module)}</span>}
            />
          ))}
        </CheckboxList>
      ) : (
        <p className="wizard__note">{t("setupWizard.modules.fixed")}</p>
      )}
      {error ? (
        <p className="field-error" role="alert">
          {t("setupWizard.error.modules", { error })}
        </p>
      ) : null}
      <StepActions back={back}>
        <Button
          label={saving ? t("common.saving") : t("common.continue")}
          variant="primary"
          isDisabled={saving}
          aria-busy={saving}
          onClick={() => void save()}
        />
      </StepActions>
    </>
  );
}

/* ── 5. Project ─────────────────────────────────────────────────────────── */

type ProjectSource = "folder" | "clone" | "sample";

function ProjectStep(props: StepProps): ReactNode {
  const { next, back } = props;
  const setup = useSetup();
  const { activeProjects, project, select, reload } = useProject();
  const formId = useId();
  const [creating, setCreating] = useState(activeProjects.length === 0);
  const [source, setSource] = useState<ProjectSource>("folder");
  const [path, setPath] = useState("");
  const [name, setName] = useState("");
  const [draft, setDraft] = useState<CloneDraft>(EMPTY_CLONE);
  const [browsing, setBrowsing] = useState<"path" | "parent" | null>(null);
  const [busy, setBusy] = useState<"clone" | "create" | "sample" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [runsIn, setRunsIn] = useState<SandboxState | "">("");
  const [missing, setMissing] = useState(false);
  const runsInRef = useRef<HTMLDivElement>(null);
  const permissionMode = setup.permissionMode ?? "cli";
  const clone = useCloneJob();
  const updateDraft = useCallback((update: (current: CloneDraft) => CloneDraft) => {
    setDraft(update);
    setError(null);
  }, []);

  const suggestedFolder = repoFolder(draft.url);
  const created = async (project: Project) => {
    await reload();
    select(project.id);
    setup.updateSetup({ projectId: project.id });
    toast.success(t("setupWizard.project.toast.created", { name: project.name }));
    setCreating(false);
    next();
  };

  const createSample = async (place: SandboxState) => {
    setBusy("sample");
    try {
      await created(
        await createSampleProject({ runs_in: place, permission_mode: permissionMode }),
      );
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(null);
    }
  };

  const create = async () => {
    if (busy) return;
    setError(null);
    if (source === "clone" && !draft.url.trim()) {
      setError(t("setupWizard.project.error.url"));
      return;
    }
    if (source === "folder" && !path.trim()) {
      setError(t("setupWizard.project.error.folder"));
      setBrowsing("path");
      return;
    }
    setMissing(!runsIn);
    if (!runsIn) {
      focusRunsIn(runsInRef);
      return;
    }
    if (source === "sample") {
      await createSample(runsIn);
      return;
    }
    let target = path.trim();
    let suggestedName = target.split("/").filter(Boolean).pop() ?? "";
    if (source === "clone") {
      setBusy("clone");
      try {
        const cloned = await clone.run(cloneInput(draft, runsIn));
        target = cloned.path;
        suggestedName = cloned.name;
        // A retry after a failed create reuses the clone.
        setSource("folder");
        setPath(cloned.path);
        clone.reset();
        toast.success(t("setupWizard.project.toast.cloned", { path: cloned.path }));
      } catch (failure) {
        if (!(failure instanceof CloneEnded && failure.canceled)) setError(errorMessage(failure));
        setBusy(null);
        return;
      }
    }
    setBusy("create");
    try {
      await created(
        await createProject({
          name: name.trim() || suggestedName || undefined,
          path: target,
          runs_in: runsIn,
          permission_mode: permissionMode,
        }),
      );
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(null);
    }
  };

  if (!creating && project) {
    return (
      <>
        <p className="wizard__lede">
          {setup.projectId === project.id
            ? t("setupWizard.project.ready")
            : t("setupWizard.project.selected")}
        </p>
        <ProjectCard project={project} />
        {activeProjects.length > 1 ? (
          <p className="wizard__note">{t("setupWizard.project.switchNote")}</p>
        ) : null}
        <StepActions back={back}>
          <Button label={t("setupWizard.project.another")} variant="ghost" onClick={() => setCreating(true)} />
          <Button label={t("common.continue")} variant="primary" onClick={next} />
        </StepActions>
      </>
    );
  }

  return (
    <>
      <p className="wizard__lede">{t("setupWizard.project.lede")}</p>
      <form
        id={formId}
        className="wizard-form"
        onSubmit={(event) => {
          event.preventDefault();
          void create();
        }}
      >
        <SegmentedControl
          label={t("setupWizard.project.source")}
          value={source}
          isDisabled={busy !== null}
          onChange={(value) => {
            setSource(value as ProjectSource);
            setError(null);
          }}
        >
          <SegmentedControlItem value="folder" label={t("setupWizard.project.source.folder")} />
          <SegmentedControlItem value="clone" label={t("setupWizard.project.source.clone")} />
          <SegmentedControlItem value="sample" label={t("setupWizard.project.source.sample")} />
        </SegmentedControl>

        {source === "sample" ? (
          <SampleExplainer />
        ) : source === "folder" ? (
          <div className="form-field">
            <span className="form-label">{t("setupWizard.project.path.label")}</span>
            <PlainButton
              className="project-form__path"
              onClick={() => setBrowsing("path")}
              tooltip={t("setupWizard.project.path.choose")}
              isDisabled={busy !== null}
            >
              <Icon name="folder" size={16} />
              <span className={`mono ${path ? "" : "project-form__path--empty"}`}>
                {path || t("setupWizard.project.path.none")}
              </span>
              <span className="project-form__browse">{t("setupWizard.project.browse")}</span>
            </PlainButton>
            <p className="form-hint">{t("setupWizard.project.path.hint")}</p>
          </div>
        ) : (
          <CloneFields
            value={draft}
            onChange={updateDraft}
            onBrowse={() => setBrowsing("parent")}
            disabled={busy !== null}
            hasAutoFocus
          />
        )}

        {source !== "sample" ? (
          <TextInput
            label={t("setupWizard.project.name.label")}
            isOptional
            value={name}
            onChange={(value) => setName(value)}
            placeholder={
              source === "folder"
                ? path.split("/").filter(Boolean).pop() || "atlas-api"
                : draft.folder.trim() || suggestedFolder || "atlas-api"
            }
            autoComplete="off"
            isDisabled={busy !== null}
          />
        ) : null}
        <RunsInField
          value={runsIn}
          onChange={(next) => {
            setRunsIn(next);
            setError(null);
          }}
          missing={missing}
          disabled={busy !== null}
          fieldRef={runsInRef}
        />
        {runsIn ? (
          <PermissionModeField
            label={t("setupWizard.security.permissions.label")}
            value={permissionMode}
            onChange={(next) => {
              if (next) setup.updateSetup({ permissionMode: next });
            }}
            sandboxed={runsIn === "sandbox"}
            disabled={busy !== null}
            note={t("setupWizard.security.permissions.note")}
          />
        ) : null}
        {busy === "clone" && clone.job ? (
          <>
            <CloneProgress job={clone.job} />
            <p className="wizard__note">{t("setupWizard.project.cloning")}</p>
          </>
        ) : null}
        {error ? (
          <p className="form-error-banner" role="alert">
            {error}
          </p>
        ) : null}
      </form>

      <StepActions back={back}>
        {busy === "clone" && clone.running ? (
          <Button
            label={t("setupWizard.project.stopClone")}
            variant="ghost"
            onClick={() => void clone.cancel().catch(() => undefined)}
          />
        ) : null}
        {project ? (
          <Button
            label={t("setupWizard.project.keep")}
            variant="ghost"
            isDisabled={busy !== null}
            onClick={() => {
              setCreating(false);
              setError(null);
            }}
          />
        ) : null}
        <Button
          label={
            busy === "clone"
              ? t("setupWizard.project.submit.cloning")
              : busy === "create" || busy === "sample"
                ? t("common.creating")
                : !runsIn
                  ? t("runsIn.submit")
                  : source === "clone"
                  ? t("setupWizard.project.submit.clone")
                  : source === "sample"
                    ? t("setupWizard.project.submit.sample")
                    : t("setupWizard.project.submit.create")
          }
          variant="primary"
          type="submit"
          form={formId}
          isDisabled={busy !== null}
          aria-busy={busy !== null}
        />
      </StepActions>

      {browsing !== null ? (
        <FolderBrowser
          open
          title={
            browsing === "parent"
              ? t("setupWizard.project.browser.parentTitle")
              : t("setupWizard.project.browser.pathTitle")
          }
          description={
            browsing === "parent"
              ? t("setupWizard.project.browser.parentDescription")
              : t("setupWizard.project.browser.pathDescription")
          }
          initialPath={browsing === "parent" ? draft.parent : path}
          onCancel={() => setBrowsing(null)}
          onChoose={(chosen) => {
            if (browsing === "parent") {
              updateDraft((current) => ({ ...current, parent: chosen }));
            } else {
              setPath(chosen);
            }
            setBrowsing(null);
          }}
        />
      ) : null}
    </>
  );
}

/** What the sample project is, where it goes and what it is for. */
function SampleExplainer(): ReactNode {
  return (
    <div className="wizard-sample">
      <p className="wizard__note">{t("setupWizard.project.sample.lede")}</p>
      <ul className="wizard-facts">
        <Fact tone="info">{t("setupWizard.project.sample.where")}</Fact>
        <Fact tone="info">{t("setupWizard.project.sample.what")}</Fact>
        <Fact tone="info">{t("setupWizard.project.sample.needs")}</Fact>
      </ul>
    </div>
  );
}

function ProjectCard({ project }: { project: Project }): ReactNode {
  return (
    <div className="wizard-project">
      <Icon name="folder" size={18} />
      <div>
        <p className="wizard-project__name">{project.name}</p>
        <p className="wizard-project__path mono">{project.path}</p>
      </div>
    </div>
  );
}

/* ── 6. First task ──────────────────────────────────────────────────────── */

/** What each status of the first task means, read at render. */
function lifecycle(): { status: TaskStatus; text: string }[] {
  return [
    { status: "running", text: t("setupWizard.task.lifecycle.running") },
    { status: "needs_input", text: t("setupWizard.task.lifecycle.needsInput") },
    { status: "review", text: t("setupWizard.task.lifecycle.review") },
    { status: "done", text: t("setupWizard.task.lifecycle.done") },
  ];
}

function FirstTaskStep(props: StepProps): ReactNode {
  const setup = useSetup();
  const { status, settings, back, go, finish, recheck, rechecking } = props;
  const { project } = useProject();
  const navigate = useNavigate();
  // The settings answer the agents step saved is newer than the checks.
  const allowed = settings?.allowed_agents;
  const enabled = (status?.agents ?? []).filter((agent) =>
    allowed ? allowed.includes(agent.kind) && agent.installed : agent.configured && agent.installed,
  );
  const preferred = enabled.find((agent) => agent.sign_in.state === "signed_in") ?? enabled[0];
  const [kind, setKind] = useState<string | null>(null);
  // A sample project suggests its practice briefs instead of the reading one.
  const sample = isSampleProject(project);
  const [briefKey, setBriefKey] = useState<SampleBriefKey>("fix");
  const [brief, setBrief] = useState(() =>
    sample ? sampleBriefText(sampleBrief("fix")).prompt : firstTaskBrief(),
  );
  const projectId = project?.id;
  const seenProject = useRef(projectId);
  useEffect(() => {
    if (seenProject.current === projectId) return;
    seenProject.current = projectId;
    setBrief(sample ? sampleBriefText(sampleBrief(briefKey)).prompt : firstTaskBrief());
    // Only a change of project resets the brief; the key is read as it is.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [projectId, sample]);
  const chooseBrief = (key: SampleBriefKey) => {
    setBriefKey(key);
    setBrief(sampleBriefText(sampleBrief(key)).prompt);
  };
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const agentKind = kind && enabled.some((agent) => agent.kind === kind) ? kind : preferred?.kind;
  const agent = enabled.find((item) => item.kind === agentKind);
  const runtime = status?.runtime;

  const start = async () => {
    if (busy || !project || !agentKind) return;
    setBusy(true);
    setError(null);
    const chosen = sample ? sampleBrief(briefKey) : null;
    const text = chosen ? sampleBriefText(chosen) : null;
    try {
      const task = await createTask({
        title: text ? text.title : firstTaskTitle(),
        prompt: brief.trim() || (text ? text.prompt : firstTaskBrief()),
        project_id: project.id,
        repo_path: project.path,
        agent_kind: agentKind,
        autostart: true,
        // The reading brief needs no branch of its own; a sample brief that
        // changes code gets one, to show the review and the merge.
        worktree: chosen ? chosen.worktree : false,
      });
      setup.updateSetup({ guideTaskId: task.id, guideHidden: false });
      toast.clear();
      setup.closeSetup();
      navigate(`/tasks/${encodeURIComponent(task.id)}`);
    } catch (failure) {
      setError(errorMessage(failure));
      setBusy(false);
    }
  };

  const blocked = !project ? "project" : !agentKind ? "agents" : null;

  return (
    <>
      <p className="wizard__lede">
        {project
          ? tRich(sample ? "setupWizard.task.ledeSample" : "setupWizard.task.ledeProject", {
              project: <strong>{project.name}</strong>,
            })
          : t("setupWizard.task.lede")}
      </p>

      {blocked === "project" ? (
        <Caution title={t("setupWizard.task.noProject")}>
          <PlainButton
            label={t("setupWizard.task.noProjectAction")}
            className="link-button"
            onClick={() => go("project")}
          />
        </Caution>
      ) : null}
      {blocked === "agents" ? (
        <Caution
          title={
            allowed?.length ? t("setupWizard.task.noneInstalled") : t("setupWizard.task.noneEnabled")
          }
        >
          <PlainButton
            label={t("setupWizard.task.chooseAgent")}
            className="link-button"
            onClick={() => go("agents")}
          />
        </Caution>
      ) : null}

      {!blocked ? (
        <div className="wizard-form">
          {enabled.length > 1 ? (
            <SegmentedControl
              label={t("setupWizard.task.agent")}
              value={agentKind ?? ""}
              isDisabled={busy}
              onChange={(value) => setKind(value)}
            >
              {enabled.map((item) => (
                <SegmentedControlItem key={item.kind} value={item.kind} label={item.label} />
              ))}
            </SegmentedControl>
          ) : agent ? (
            <p className="wizard__note">
              {tRich("setupWizard.task.agentTakes", {
                agent: <AgentBadge kind={agent.kind} label={agent.label} />,
              })}
            </p>
          ) : null}
          {sample ? (
            <RadioList
              label={t("setupWizard.task.sampleChoice")}
              value={briefKey}
              onChange={(value) => chooseBrief(value as SampleBriefKey)}
              isDisabled={busy}
            >
              {SAMPLE_BRIEFS.map((item) => {
                const text = sampleBriefText(item);
                return (
                  <RadioListItem
                    key={item.key}
                    value={item.key}
                    label={text.title}
                    description={text.shows}
                  />
                );
              })}
            </RadioList>
          ) : null}
          <TextArea
            label={t("setupWizard.task.brief")}
            rows={sample ? 5 : 4}
            value={brief}
            isDisabled={busy}
            onChange={(value) => setBrief(value)}
          />
        </div>
      ) : null}

      {agent && agent.sign_in.state === "signed_out" ? (
        <Caution title={t("setupWizard.task.signedOut.title", { agent: agent.label })}>
          {tRich("setupWizard.task.signedOut.body", {
            command: (
              <Command
                command={agent.login_command}
                label={t("setupWizard.agent.copySignIn", { agent: agent.label })}
              />
            ),
          })}
          <AgentCheck
            key={agent.kind}
            agent={agent}
            busy={rechecking}
            checkedAt={status?.checked_at}
            onCheck={recheck}
          />
        </Caution>
      ) : null}
      {runtime && !runtime.health.ok ? (
        <Caution title={t("setupWizard.task.runtime.title", { backend: runtime.backend })}>
          {t("setupWizard.task.runtime.body")}{" "}
          <PlainButton
            label={t("setupWizard.task.runtime.action")}
            className="link-button"
            onClick={() => go("runtime")}
          />
        </Caution>
      ) : null}

      <h2 className="wizard__subhead">{t("setupWizard.task.next")}</h2>
      <ol className="wizard-lifecycle">
        {lifecycle().map((stage) => (
          <li key={stage.status}>
            <StatusPill status={stage.status} className="wizard-lifecycle__pill" />
            <span>{stage.text}</span>
          </li>
        ))}
      </ol>
      <p className="wizard__note">{t("setupWizard.task.guide")}</p>

      {error ? (
        <p className="field-error" role="alert">
          {t("setupWizard.error.start", { error })}
        </p>
      ) : null}

      <StepActions back={back}>
        <CheckAgain busy={rechecking} onClick={() => void recheck()} />
        {project ? (
          <Button
            label={t("setupWizard.task.finish")}
            variant="ghost"
            isDisabled={busy}
            onClick={() => finish()}
          />
        ) : null}
        <Button
          label={busy ? t("common.starting") : t("setupWizard.task.start")}
          variant="primary"
          isDisabled={busy || blocked !== null}
          aria-busy={busy}
          onClick={() => void start()}
        />
      </StepActions>
    </>
  );
}
