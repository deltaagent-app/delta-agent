import { Switch } from "@astryxdesign/core/Switch";
import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type CSSProperties,
  type ReactNode,
  type RefObject,
} from "react";
import {
  API_BASE,
  createClaudeAccount,
  deleteClaudeAccount,
  errorMessage,
  getAgents,
  getAuthStatus,
  getArchivedAgents,
  getSettings,
  isMockMode,
  listClaudeAccounts,
  setAgentLogin,
  setMockMode,
  type AgentLoginMethod,
  type ClaudeAccount,
  type RuntimeHealth,
  type Settings as SettingsData,
} from "../lib/api";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { useSetup } from "../lib/setup";
import { useTheme, type ThemePreference } from "../lib/theme";
import { toast } from "../hooks/useToasts";
import {
  KNOWN_CAPABILITIES,
  capabilityLabel,
  capabilityTitle,
} from "../components/CapabilityBadges";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { CopyButton } from "../components/CopyButton";
import { AgentBadge } from "../components/AgentBadge";
import { AgentAppsRow, SubscriptionPlans } from "../components/AgentPlatforms";
import { AgentBillingSettings } from "../components/AgentBillingSettings";
import { AgentAccountDefaults } from "../components/AgentAccountDefaults";
import { AgentLoginSettings } from "../components/AgentLoginSettings";
import { AgentNoticeSettings } from "../components/AgentNoticeSettings";
import { OtherModelsSettings } from "../components/OtherModelsSettings";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { Skeleton } from "../components/Skeleton";
import { TemplateManager } from "../components/TemplateManager";
import { ModelPreferenceSettings } from "../components/ModelPreferenceSettings";
import { MODEL_PREFERENCES_SECTION } from "../lib/modelPreferences";
import { AGENT_SCHEDULES_SECTION } from "../lib/agentSchedules";
import { AgentScheduleSettings } from "./agent/Schedules";
import { NotificationSettings } from "../components/NotificationSettings";
import { HerdrProblemCallout } from "../components/HerdrProblem";
import { RestartTag, RuntimeBackendRow, RuntimeSettingsRows, SettingsHistory } from "../components/LiveSettings";
import { HostBuildCallout, HostBuildRow } from "../components/HostBuild";
import { HealthPanel } from "../components/HealthPanel";
import { CredentialSettings } from "../components/Credentials";
import { RegistryLoginSettings } from "../components/RegistryLogins";
import { RunnerSettings } from "../components/RunnerSettings";
import { ModulesPanel } from "../components/ModuleSettings";
import { useModules } from "../lib/modules";
import { ARCHIVED_AGENTS_HREF } from "../lib/namedAgents";
import { useProject } from "../lib/project";
import { DataSettings } from "../components/DataSettings";
import { UpdatesPanel } from "../components/UpdateSettings";
import { VoiceSettings } from "../components/VoiceSettings";
import { claudeAccountName } from "../components/ClaudeAccountField";
import { formatDurationSeconds, formatList } from "../lib/format";
import { useLocation } from "../lib/router";
import { useServerEvents } from "../lib/serverEvents";
import { Button } from "@astryxdesign/core/Button";
import { Collapsible } from "@astryxdesign/core/Collapsible";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { Selector } from "@astryxdesign/core/Selector";
import { PlainButton, TextInput } from "../lib/astryx";
import { ErrorText } from "../components/ErrorText";
import { NewOperatorTokenDialog } from "../components/OperatorToken";
import { PageTitle } from "../components/PageHelp";
import { UsersPanel, YourAccountPanel } from "../components/AccountSettings";
import { isAdmin, useRoleRestriction, useViewer } from "../lib/viewer";

export function Settings({
  onNewTask,
  authRequired = false,
  onRequestSignIn,
  runtime,
  onShowWhatsNew,
  whatsNewUnseen = false,
  hasWhatsNew = false,
}: {
  onNewTask: () => void;
  authRequired?: boolean;
  onRequestSignIn?: () => void;
  /** The live runtime's health, from the dashboard the app polls. */
  runtime?: RuntimeHealth | null;
  /** Opens the running version's release notes dialog. */
  onShowWhatsNew?: () => void;
  /** The running version's notes have not been acknowledged yet. */
  whatsNewUnseen?: boolean;
  /** This build embeds release notes for the running version. */
  hasWhatsNew?: boolean;
}): ReactNode {
  const { openSetup } = useSetup();
  const api = useApi((signal) => getSettings(signal), []);
  const agentsApi = useApi((signal) => getAgents(signal), []);
  const claudeAccountsApi = useApi((signal) => listClaudeAccounts(signal), []);
  const authApi = useApi((signal) => getAuthStatus(signal), []);
  const mock = isMockMode();
  const settings = api.data;
  const apiBase = API_BASE || (typeof window !== "undefined" ? window.location.origin : t("settings.api.sameOrigin"));
  // GET /api/agents lists the configured agents only: what tasks may use.
  const configuredAgents = agentsApi.data?.agents ?? [];
  const claudeConfigured = settings?.allowed_agents.includes("claude") ?? false;
  const worktreeRoot = settings?.worktree_root || (settings ? `${settings.data_dir}/worktrees` : "");
  const authEnabled = authApi.data?.required ?? authRequired;
  const authActive = authEnabled && (authApi.data?.authenticated ?? false);
  const operatorTokenSet = authApi.data?.token_sign_in ?? authEnabled;
  const [tokenDialog, setTokenDialog] = useState(false);

  const [accountMode, setAccountMode] = useState<"dir" | "token">("dir");
  const [accountLabel, setAccountLabel] = useState("");
  const [accountDir, setAccountDir] = useState("");
  const [accountMethod, setAccountMethod] = useState<AgentLoginMethod>("oauth_token");
  const [accountValue, setAccountValue] = useState("");
  const [accountBusy, setAccountBusy] = useState(false);
  const [accountError, setAccountError] = useState<string | null>(null);
  const [accountToDelete, setAccountToDelete] = useState<ClaudeAccount | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const claudeAccounts = claudeAccountsApi.data?.accounts ?? [];
  const additionalClaudeAccounts = claudeAccounts.filter((account) => !account.default);

  const addClaudeAccount = async () => {
    if (accountBusy) return;
    const label = accountLabel.trim();
    const configDir = accountDir.trim();
    if (accountMode === "dir" && !configDir) {
      setAccountError(t("settings.claude.error.dir"));
      return;
    }
    if (accountMode === "token") {
      if (!label) {
        setAccountError(t("settings.claude.error.label"));
        return;
      }
      if (!accountValue.trim()) {
        setAccountError(t("settings.claude.error.token"));
        return;
      }
    }
    setAccountBusy(true);
    setAccountError(null);
    try {
      const account = await createClaudeAccount({
        label,
        config_dir: accountMode === "dir" ? configDir : "",
      });
      if (accountMode === "token") {
        try {
          await setAgentLogin({
            kind: "claude",
            account: account.id,
            method: accountMethod,
            value: accountValue,
          });
        } catch (loginError) {
          // The account only exists to carry this sign-in: remove it again,
          // and show the accounts as they really are if that also fails.
          try {
            await deleteClaudeAccount(account.id);
          } catch {
            claudeAccountsApi.refresh();
          }
          setAccountError(errorMessage(loginError));
          return;
        }
      }
      toast.success(t("settings.claude.toast.added", { label: account.label }));
      setAccountLabel("");
      setAccountDir("");
      setAccountValue("");
      claudeAccountsApi.refresh();
    } catch (error) {
      setAccountError(errorMessage(error));
    } finally {
      setAccountBusy(false);
    }
  };

  const removeClaudeAccount = async () => {
    if (!accountToDelete || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteClaudeAccount(accountToDelete.id);
      toast.success(t("settings.claude.toast.removed", { label: accountToDelete.label }));
      setAccountToDelete(null);
      claudeAccountsApi.refresh();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };
  const restartRequired = new Set(settings?.restart_required ?? []);
  const viewer = useViewer();
  const admin = isAdmin(viewer.role);
  const adminRestriction = useRoleRestriction("admin");
  const liveEditable = admin && Boolean(settings?.editable);

  // Another tab or an API client may change live settings; the stream only
  // says so, and a reconnect may have missed it.
  const { refresh: refreshSettings, setData: setSettings } = api;
  const { refresh: refreshAgents } = agentsApi;
  const { refresh: refreshClaudeAccounts } = claudeAccountsApi;
  // A build can finish after Settings opens. The server inspects the image
  // in the background and caches the CLI versions by image ID.
  const imagePlatforms = agentsApi.data?.platforms?.filter((platform) => platform.container);
  const imagePollMs = !imagePlatforms?.length ? 0 : imagePlatforms.some((p) => !p.version) ? 5_000 : 30_000;
  useEffect(() => {
    if (!imagePollMs) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState !== "hidden") refreshAgents();
    }, imagePollMs);
    return () => window.clearInterval(timer);
  }, [imagePollMs, refreshAgents]);

  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") {
      refreshSettings();
      refreshAgents();
    } else if (event.type === "updates.updated") {
      refreshSettings();
    } else if (event.type === "pause.updated") {
      // Pause, resume and Stop everything land in the settings history.
      refreshSettings();
    }
    if (event.type === "agent_login.updated" || event.type === "resync") {
      // A config-less account's signed_in comes from its held sign-in.
      refreshClaudeAccounts();
    }
  });

  // Connections and shared secrets belong to the Connections module.
  const modules = useModules();
  const connectionsOn = modules.on("connections");
  const { project } = useProject();
  const archivedAgentsApi = useApi((signal) => getArchivedAgents(signal), [project?.id]);
  const archivedAgents = archivedAgentsApi.data?.count ?? 0;
  const sections = sectionList().filter((section) => {
    if (section.id === "account") return Boolean(viewer.user);
    if (["users", "data", "registries", "modules"].includes(section.id) && !admin) return false;
    if (section.id === "users") return Boolean(settings);
    if (!settings) return ["appearance", "data-source", "about"].includes(section.id);
    if (section.id === "modules") return Boolean(settings.editable?.["modules.enabled"] && settings.modules?.length);
    if (section.id === "updates") return Boolean(settings.updates || settings.editable?.["updates.check"]);
    if (section.id === "connections" || section.id === "secrets") return connectionsOn;
    if (section.id === "archived-agents") return archivedAgents > 0;
    return true;
  });
  const activeSection = useActiveSection(sections.map((section) => section.id));

  // The parts of Subscriptions a person or a link has opened.
  const [openParts, setOpenParts] = useState<ReadonlySet<string>>(new Set());
  const setPartOpen = useCallback((part: string, open: boolean) => {
    setOpenParts((current) => {
      if (current.has(part) === open) return current;
      const next = new Set(current);
      if (open) next.add(part);
      else next.delete(part);
      return next;
    });
  }, []);

  // A link such as /settings#secrets opens on that section once it is drawn.
  const { hash } = useLocation();
  const settingsLoaded = Boolean(settings);
  useEffect(() => {
    const named = hash.replace(/^#/, "");
    const id = RENAMED_SECTIONS[named] ?? named;
    if (!id || !settingsLoaded) return;
    const part = SUBSCRIPTION_PARTS[id];
    if (part) setPartOpen(part, true);
    const frame = window.requestAnimationFrame(() => jumpTo(id));
    // Panels above it may still be loading; land again once they settle.
    const settle = window.setTimeout(() => jumpTo(id), 700);
    return () => {
      window.cancelAnimationFrame(frame);
      window.clearTimeout(settle);
    };
  }, [hash, settingsLoaded, setPartOpen]);

  return (
    <section className="page page--settings">
      <header className="page__header">
        <div>
          <PageTitle topic="settings">{t("nav.settings")}</PageTitle>
          <p className="page__subtitle">
            {tRich("settings.subtitle", {
              doctor: <span className="mono">delta-agent doctor</span>,
              path: <span className="mono">~/.config/delta-agent/config.toml</span>,
            })}
          </p>
        </div>
        <div className="page__actions">
          <Button
            label={t("settings.runSetup")}
            variant="ghost"
            size="sm"
            icon={<Icon name="settings" size={13} />}
            isDisabled={!admin}
            tooltip={adminRestriction}
            onClick={() => openSetup("agents")}
          />
          <Button
            label={t("common.refresh")}
            variant="ghost"
            size="sm"
            icon={<Icon name="retry" size={13} />}
            onClick={() => {
              api.refresh();
              agentsApi.refresh();
              claudeAccountsApi.refresh();
              authApi.refresh();
            }}
          />
        </div>
      </header>

      {api.error && settings ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("settings.error.refresh", { error: <ErrorText error={api.error} /> })}</span>
        </div>
      ) : null}

      <div className="settings-layout" data-indexed={sections.length > 1}>
        {sections.length > 1 ? (
          <nav className="settings-index" data-tour="settings" aria-label={t("settings.sections.label")}>
            <ul className="settings-index__list">
              {sections.map((section) => (
                <li key={section.id}>
                  <a
                    className="settings-index__link"
                    href={`#${section.id}`}
                    aria-current={activeSection === section.id ? "location" : undefined}
                    onClick={(event) => {
                      event.preventDefault();
                      jumpTo(section.id);
                    }}
                  >
                    {section.label}
                  </a>
                </li>
              ))}
            </ul>
          </nav>
        ) : null}

        <div className="settings-stack">
          {!settings && api.loading ? (
            <div className="settings-stack" aria-hidden="true">
              {[0, 1, 2].map((index) => (
                <div className="settings-panel settings-panel--skeleton" key={index}>
                  <Skeleton width={96} height={11} />
                  <Skeleton width="60%" height={14} />
                  <Skeleton width="78%" height={11} />
                  <Skeleton width="44%" height={11} />
                </div>
              ))}
            </div>
          ) : null}

          {!settings && api.error ? (
            <EmptyState
              title={t("settings.unavailable.title")}
              body={t("settings.unavailable.body", { error: errorMessage(api.error).replace(/[.!?]$/, "") })}
              action={
                <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
              }
            />
          ) : null}

          {viewer.user ? <YourAccountPanel sectionId="account" /> : null}

          {settings ? (
            <>
              <HealthPanel heading={(title, tag) => <PanelHead id="settings-health" title={title} tag={tag} />} />
              {admin ? <ModulesPanel settings={settings} onSettings={setSettings} /> : null}
              <section className="settings-panel" id="runtime" aria-labelledby="settings-runtime">
                <PanelHead
                  id="settings-runtime"
                  title={t("settings.runtime.title")}
                  tag={
                    settings.runtime_backend === "direct"
                      ? t("settings.runtime.tagHost")
                      : t("settings.runtime.tagHerdr")
                  }
                />
                <HostBuildCallout runtime={runtime} />
                {settings.runtime_backend === "direct" ? null : (
                  <HerdrProblemCallout runtime={runtime} onSettings={setSettings} />
                )}
                <dl className="settings-rows">
                  {admin && settings.editable?.["runtime.backend"] ? (
                    <RuntimeBackendRow settings={settings} onSettings={setSettings} />
                  ) : (
                    <div className="settings-row">
                      <dt>{t("liveSettings.backend.label")}</dt>
                      <dd className="settings-row__stack">
                        <span className="mono">{settings.runtime_backend ?? "herdr"}</span>
                        {restartRequired.has("runtime.backend") ? <RestartTag /> : null}
                      </dd>
                    </div>
                  )}
                  {settings.runtime_backend === "direct" ? (
                    <>
                      <div className="settings-row">
                        <dt>{t("settings.backend.socket")}</dt>
                        <dd className="settings-row__stack">
                          <span className="mono settings-truncate" title={settings.host_socket}>
                            {settings.host_socket}
                          </span>
                          {restartRequired.has("runtime.host_socket") ? <RestartTag /> : null}
                        </dd>
                      </div>
                      <HostBuildRow runtime={runtime} />
                    </>
                  ) : (
                    <>
                      <div className="settings-row">
                        <dt>{t("settings.backend.session")}</dt>
                        <dd className="settings-row__stack">
                          <span className="mono">{settings.herdr_session}</span>
                          {restartRequired.has("herdr.session") ? <RestartTag /> : null}
                        </dd>
                      </div>
                      <div className="settings-row">
                        <dt>{t("settings.backend.attach")}</dt>
                        <dd className="settings-row__stack">
                          <code className="code-inline">
                            herdr session attach {settings.herdr_session}
                          </code>
                          <CopyButton
                            value={`herdr session attach ${settings.herdr_session}`}
                            label={t("settings.backend.copyAttach")}
                          />
                        </dd>
                      </div>
                    </>
                  )}
                  <div className="settings-row">
                    <dt>{t("settings.backend.dataDir")}</dt>
                    <dd className="settings-row__stack">
                      <span className="mono settings-truncate" title={settings.data_dir}>
                        {settings.data_dir}
                      </span>
                      <CopyButton value={settings.data_dir} label={t("settings.backend.copyDataDir")} />
                      {restartRequired.has("storage.data_dir") ? <RestartTag /> : null}
                    </dd>
                  </div>
                  {settings.db_path ? (
                    <div className="settings-row">
                      <dt>{t("dataSettings.rows.database")}</dt>
                      <dd className="settings-row__stack">
                        <span className="mono settings-truncate" title={settings.db_path}>
                          {settings.db_path}
                        </span>
                        <CopyButton value={settings.db_path} label={t("dataSettings.rows.copyDatabase")} />
                      </dd>
                    </div>
                  ) : null}
                </dl>
                <p className="settings-note">
                  {t("settings.backend.note")}
                </p>
              </section>

              <section className="settings-panel" id={SUBSCRIPTIONS_SECTION} aria-labelledby="settings-subscriptions">
                <PanelHead
                  id="settings-subscriptions"
                  title={t("subscriptions.title")}
                  tag={t("subscriptions.tag", { count: settings.editable?.["agents.allowed"]?.value.length ?? settings.allowed_agents.length })}
                />
                <p className="settings-note settings-note--lead">{t("subscriptions.lede")}</p>
                <SubscriptionPlans
                  settings={settings}
                  agents={agentsApi.data?.agents}
                  platforms={agentsApi.data?.platforms}
                  editable={admin}
                  restriction={adminRestriction}
                  onSettings={setSettings}
                  onChanged={refreshAgents}
                />

                <SettingsDisclosure
                  id={MODEL_PREFERENCES_SECTION}
                  title={t("modelPreferences.title")}
                  tag={viewer.accounts ? t("modelPreferences.tag") : undefined}
                  hint={t("modelPreferences.hint")}
                  open={openParts.has(MODEL_PREFERENCES_SECTION)}
                  onOpenChange={(open) => setPartOpen(MODEL_PREFERENCES_SECTION, open)}
                >
                  <ModelPreferenceSettings agents={configuredAgents} />
                </SettingsDisclosure>

                <SettingsDisclosure
                  id={ADVANCED_PART}
                  title={t("subscriptions.advanced.title")}
                  hint={t("subscriptions.advanced.hint")}
                  open={openParts.has(ADVANCED_PART)}
                  onOpenChange={(open) => setPartOpen(ADVANCED_PART, open)}
                >
                  {admin ? <OtherModelsSettings settings={settings} onSettings={setSettings} /> : null}

                  {claudeConfigured ? (
                    <>
                    <h3 className="settings-subhead settings-anchor" id="settings-claude-accounts" tabIndex={-1}>
                      {t("settings.claude.title")}
                    </h3>
                    <p className="settings-note">
                      {tRich("settings.claude.note", {
                        code: (chunks) => <code className="code-inline">{chunks}</code>,
                      })}
                    </p>

                    {claudeAccountsApi.loading && !claudeAccountsApi.data ? (
                      <div className="settings-rows settings-rows--loading" aria-hidden="true">
                        <Skeleton width="58%" height={12} />
                        <Skeleton width="76%" height={11} />
                      </div>
                    ) : claudeAccountsApi.data ? (
                      <dl className="settings-rows">
                        {claudeAccounts.map((account) => (
                          <div className="settings-row" key={account.id}>
                            <dt>
                              {claudeAccountName(account)}
                              {account.default ? (
                                <span className="tag-chip tag-chip--accent">{t("settings.claude.default")}</span>
                              ) : null}
                            </dt>
                            <dd className="settings-row__stack">
                              {account.config_dir ? (
                                <span className="mono settings-truncate" title={account.config_dir}>
                                  {account.config_dir}
                                </span>
                              ) : (
                                <span className="settings-claude-configless">
                                  {t("settings.claude.configLess")}
                                </span>
                              )}
                              <span className="tag-chip">
                                {account.signed_in ? t("settings.claude.signedIn") : t("settings.claude.notSignedIn")}
                              </span>
                              {admin && !account.default ? (
                                <PlainButton
                                  label={t("common.remove")}
                                  className="link-button"
                                  onClick={() => {
                                    setDeleteError(null);
                                    setAccountToDelete(account);
                                  }}
                                />
                              ) : null}
                            </dd>
                          </div>
                        ))}
                      </dl>
                    ) : (
                      <div className="field-inline-error" role="status">
                        <span>{t("settings.claude.error.load")}</span>
                        <PlainButton
                          label={t("common.retry")}
                          className="link-button"
                          onClick={claudeAccountsApi.refresh}
                        />
                      </div>
                    )}

                    {admin ? (
                      <div className="settings-claude-add">
                        <SegmentedControl
                          label={t("settings.claude.mode.label")}
                          size="sm"
                          value={accountMode}
                          isDisabled={accountBusy}
                          onChange={(next) => {
                            setAccountMode(next === "token" ? "token" : "dir");
                            setAccountError(null);
                          }}
                        >
                          <SegmentedControlItem value="dir" label={t("settings.claude.mode.dir")} />
                          <SegmentedControlItem value="token" label={t("settings.claude.mode.token")} />
                        </SegmentedControl>
                        <div
                          className={`settings-account-add field-row${
                            accountMode === "token" ? " settings-account-add--token" : ""
                          }`}
                        >
                          <TextInput
                            label={t("settings.claude.field.label")}
                            isOptional={accountMode === "dir"}
                            isRequired={accountMode === "token"}
                            value={accountLabel}
                            onChange={(value) => {
                              setAccountLabel(value);
                              setAccountError(null);
                            }}
                            placeholder={t("settings.claude.field.labelPlaceholder")}
                            maxLength={60}
                            isDisabled={accountBusy}
                          />
                          {accountMode === "dir" ? (
                            <TextInput
                              label={t("settings.claude.field.dir")}
                              description={t("settings.claude.field.dirDescription")}
                              controlClassName="input--mono"
                              value={accountDir}
                              onChange={(value) => {
                                setAccountDir(value);
                                setAccountError(null);
                              }}
                              placeholder="~/.claude-work"
                              hasSpellCheck={false}
                              autoCapitalize="off"
                              autoComplete="off"
                              isDisabled={accountBusy}
                            />
                          ) : (
                            <>
                              <Selector
                                label={t("settings.claude.field.method")}
                                isRequired
                                value={accountMethod}
                                onChange={(next) => {
                                  setAccountMethod(next === "api_key" ? "api_key" : "oauth_token");
                                  setAccountError(null);
                                }}
                                isDisabled={accountBusy}
                                options={[
                                  { value: "oauth_token", label: t("agentLogins.dialog.tokenLabel") },
                                  { value: "api_key", label: t("agentLogins.dialog.keyLabel") },
                                ]}
                              />
                              <TextInput
                                type="password"
                                label={
                                  accountMethod === "api_key"
                                    ? t("agentLogins.dialog.keyField")
                                    : t("agentLogins.dialog.tokenField")
                                }
                                description={
                                  accountMethod === "api_key"
                                    ? t("settings.claude.field.keyDescription")
                                    : t("settings.claude.field.tokenDescription")
                                }
                                isRequired
                                controlClassName="input--mono"
                                value={accountValue}
                                onChange={(value) => {
                                  setAccountValue(value);
                                  setAccountError(null);
                                }}
                                placeholder={
                                  accountMethod === "api_key" ? "sk-ant-api03-…" : "sk-ant-oat01-…"
                                }
                                autoComplete="off"
                                hasSpellCheck={false}
                                isDisabled={accountBusy}
                              />
                            </>
                          )}
                          <Button
                            label={accountBusy ? t("settings.claude.adding") : t("settings.claude.add")}
                            isDisabled={
                              accountBusy ||
                              (accountMode === "dir"
                                ? !accountDir.trim()
                                : !accountLabel.trim() || !accountValue.trim())
                            }
                            onClick={() => void addClaudeAccount()}
                          />
                        </div>
                      </div>
                    ) : null}
                    {admin && accountError ? (
                      <p className="field-error" role="alert">
                        <ErrorText message={accountError} />
                      </p>
                    ) : null}
                    {additionalClaudeAccounts.length ? (
                      <p className="settings-note">
                        {t("settings.claude.additional", { count: additionalClaudeAccounts.length })}
                      </p>
                    ) : null}
                    </>
                  ) : null}

                  <AgentAccountDefaults
                    editable={admin}
                    restriction={adminRestriction}
                    platforms={agentsApi.data?.platforms}
                    agents={agentsApi.data?.agents}
                    refreshKey={`${settings.allowed_agents.join(",")}|${claudeAccounts
                      .map((account) => `${account.id}:${account.label}`)
                      .join(",")}`}
                  />

                  {admin ? (
                    <>
                      <AgentLoginSettings
                        claudeAccounts={claudeAccounts}
                        refreshKey={`${settings.allowed_agents.join(",")}|${claudeAccounts
                          .map((account) => `${account.id}:${account.label}`)
                          .join(",")}`}
                      />

                      <AgentNoticeSettings />

                      <AgentBillingSettings
                        refreshKey={`${settings.allowed_agents.join(",")}|${claudeAccounts
                          .map((account) => `${account.id}:${account.label}`)
                          .join(",")}`}
                      />
                    </>
                  ) : null}

                  <h3 className="settings-subhead" id="settings-apps">
                    {t("settings.agents.title")}
                  </h3>
                  <dl className="settings-rows">
                    {admin ? (
                      <AgentAppsRow
                        settings={settings}
                        agents={agentsApi.data?.agents}
                        platforms={agentsApi.data?.platforms}
                        onSettings={setSettings}
                        onChanged={refreshAgents}
                      />
                    ) : null}
                    {settings.allowed_agents.length ? (
                      <div className="settings-row">
                        <dt>{t("settings.agents.default")}</dt>
                        <dd>
                          <AgentBadge kind={settings.default_agent} />
                        </dd>
                      </div>
                    ) : null}
                    <div className="settings-row">
                      <dt>{t("settings.agents.sharedCheckout")}</dt>
                      <dd>
                        {tRich("settings.agents.sharedCheckoutValue", {
                          count: settings.concurrency_warning,
                          strong: (chunks) => <strong className="mono">{chunks}</strong>,
                        })}
                      </dd>
                    </div>
                  </dl>

                  <h3 className="settings-subhead" id="settings-capabilities">
                    {t("settings.capabilities.title")}
                  </h3>
                  {agentsApi.loading && !agentsApi.data ? (
                    <div className="capability-matrix capability-matrix--loading" aria-hidden="true">
                      {[0, 1, 2].map((index) => (
                        <Skeleton key={index} width="100%" height={30} />
                      ))}
                    </div>
                  ) : agentsApi.data ? (
                    configuredAgents.length ? (
                      <CapabilityScroll>
                        <div
                          className="capability-matrix"
                          role="table"
                          aria-labelledby="settings-capabilities"
                          style={{ "--capability-count": KNOWN_CAPABILITIES.length } as CSSProperties}
                        >
                          <div className="capability-row capability-row--head" role="row">
                            <span role="columnheader">{t("settings.capabilities.agent")}</span>
                            <span role="columnheader">{t("settings.capabilities.transcript")}</span>
                            {KNOWN_CAPABILITIES.map((capability) => (
                              <span
                                role="columnheader"
                                className="capability-row__cap"
                                key={capability}
                                title={capabilityTitle(capability)}
                              >
                                {capabilityLabel(capability)}
                              </span>
                            ))}
                          </div>
                          {configuredAgents.map((agent) => {
                            const extra = agent.capabilities.filter(
                              (capability) => !KNOWN_CAPABILITIES.includes(capability),
                            );
                            return (
                              <div className="capability-row" role="row" key={agent.kind}>
                                <span className="capability-row__agent" role="rowheader">
                                  <AgentBadge kind={agent.kind} label={agent.label} />
                                  {agent.custom ? (
                                    <span className="capability-row__custom">{t("agentPlatforms.custom.label")}</span>
                                  ) : null}
                                  {extra.length ? (
                                    <span className="capability-row__extra">
                                      {t("settings.capabilities.also", { list: formatList(extra.map(capabilityLabel)) })}
                                    </span>
                                  ) : null}
                                </span>
                                <span role="cell">
                                  <span
                                    className="transcript-badge"
                                    data-mode={agent.transcripts}
                                    title={
                                      agent.transcripts === "native"
                                        ? t("settings.capabilities.transcriptNativeTitle")
                                        : t("settings.capabilities.transcriptNoneTitle")
                                    }
                                  >
                                    {agent.transcripts === "native"
                                      ? t("settings.capabilities.transcriptNative")
                                      : t("settings.capabilities.transcriptNone")}
                                  </span>
                                </span>
                                {KNOWN_CAPABILITIES.map((capability) => {
                                  const on = agent.capabilities.includes(capability);
                                  return (
                                    <span
                                      role="cell"
                                      className="capability-cell"
                                      key={capability}
                                      title={t("settings.capabilities.cellTitle", {
                                        capability: capabilityTitle(capability),
                                        state: on ? "yes" : "no",
                                      })}
                                    >
                                      {on ? (
                                        <Icon name="check" size={16} className="capability-mark" />
                                      ) : (
                                        <span className="capability-mark capability-mark--none" aria-hidden="true">
                                          —
                                        </span>
                                      )}
                                      <span className="sr-only">
                                        {on
                                          ? t("settings.capabilities.supported")
                                          : t("settings.capabilities.notSupported")}
                                      </span>
                                    </span>
                                  );
                                })}
                              </div>
                            );
                          })}
                        </div>
                      </CapabilityScroll>
                    ) : (
                      <p className="settings-empty">
                        {t("settings.capabilities.empty")}
                      </p>
                    )
                  ) : (
                    <div className="field-inline-error" role="status">
                      <span>{t("settings.capabilities.error")}</span>
                      <PlainButton label={t("common.retry")} className="link-button" onClick={agentsApi.refresh} />
                    </div>
                  )}

                  <p className="settings-note">
                    {tRich("settings.agents.note1", {
                      code: (chunks) => <code className="code-inline">{chunks}</code>,
                    })}
                  </p>
                  <p className="settings-note">
                    {t("settings.agents.note2")}
                  </p>
                </SettingsDisclosure>
              </section>

              {connectionsOn ? <CredentialSettings /> : null}

              {admin ? <RegistryLoginSettings sectionId="registries" /> : null}

              <RunnerSettings sectionId="runners" />

              <section className="settings-panel" id="server" aria-labelledby="settings-server">
                <PanelHead
                  id="settings-server"
                  title={t("settings.server.title")}
                  tag={liveEditable ? t("settings.server.tagLive") : t("settings.server.tagStatic")}
                />
                <dl className="settings-rows">
                  {liveEditable ? (
                    <RuntimeSettingsRows settings={settings} onSettings={setSettings} />
                  ) : (
                    <ReadOnlyRuntimeRows settings={settings} />
                  )}
                  {worktreeRoot ? (
                    <div className="settings-row">
                      <dt>{t("settings.runtime.worktreeRoot")}</dt>
                      <dd className="settings-row__stack">
                        <span className="mono settings-truncate" title={worktreeRoot}>
                          {worktreeRoot}
                        </span>
                        <CopyButton value={worktreeRoot} label={t("settings.runtime.copyWorktreeRoot")} />
                        {liveEditable ? <RestartTag /> : null}
                      </dd>
                    </div>
                  ) : null}
                </dl>

                {liveEditable ? (
                  <p className="settings-note">
                    {t("settings.runtime.note")}
                  </p>
                ) : null}
                {admin ? <VoiceSettings /> : null}
                <SettingsHistory events={settings.history ?? []} />
              </section>

              {settings.updates || settings.editable?.["updates.check"] ? (
                <UpdatesPanel
                  settings={settings}
                  onSettings={setSettings}
                  admin={admin}
                  adminRestriction={adminRestriction}
                  whatsNewUnseen={whatsNewUnseen}
                  hasWhatsNew={hasWhatsNew}
                  onShowWhatsNew={() => onShowWhatsNew?.()}
                  onStatus={(next) =>
                    setSettings((current) => (current ? { ...current, updates: next } : current))
                  }
                />
              ) : null}

              {admin ? <DataSettings /> : null}

              <NotificationSettings
                settings={settings}
                onSettings={liveEditable ? setSettings : undefined}
              />

              {admin ? <UsersPanel sectionId="users" /> : null}

              <section className="settings-panel" id="access" aria-labelledby="settings-auth">
                <PanelHead
                  id="settings-auth"
                  title={t("settings.access.title")}
                  tag={authEnabled ? t("settings.access.tagOn") : t("settings.access.tagOff")}
                />

                {authApi.data ? (
                  <dl className="settings-rows">
                    <div className="settings-row">
                      <dt>{t("settings.access.token")}</dt>
                      <dd>
                        <RuntimeState on={operatorTokenSet}>
                          {operatorTokenSet ? t("settings.access.required") : t("settings.access.notRequired")}
                        </RuntimeState>
                      </dd>
                    </div>
                    <div className="settings-row">
                      <dt>{t("settings.access.browser")}</dt>
                      <dd>
                        <RuntimeState on={authActive || !authEnabled}>
                          {authActive
                            ? t("settings.access.signedIn")
                            : authEnabled
                              ? t("settings.access.notSignedIn")
                              : t("settings.access.open")}
                        </RuntimeState>
                        {authEnabled ? (
                          <span className="settings-note-inline">HttpOnly · SameSite=Strict</span>
                        ) : null}
                      </dd>
                    </div>
                    {settings ? <RemoteAccessRows settings={settings} restartRequired={restartRequired} /> : null}
                  </dl>
                ) : authApi.loading ? (
                  <div className="settings-rows settings-rows--loading" aria-hidden="true">
                    <Skeleton width="54%" height={11} />
                    <Skeleton width="72%" height={11} />
                  </div>
                ) : (
                  <div className="field-inline-error" role="status">
                    <span className="error-sentence">{tRich("settings.access.error", { error: <ErrorText error={authApi.error} /> })}</span>
                    <PlainButton label={t("common.retry")} className="link-button" onClick={authApi.refresh} />
                  </div>
                )}

                {authEnabled ? (
                  <div className="settings-auth-actions">
                    <p className="settings-toggle-hint">
                      {t("settings.access.signInHint")}
                    </p>
                    <div className="settings-auth-buttons">
                      <Button
                        label={t("settings.access.signInAgain")}
                        variant={authActive ? "ghost" : "primary"}
                        size="sm"
                        isDisabled={!onRequestSignIn}
                        onClick={onRequestSignIn}
                      />
                      {authActive && viewer.signOut ? (
                        <Button
                          label={t("settings.access.signOut")}
                          variant="secondary"
                          size="sm"
                          onClick={viewer.signOut}
                        />
                      ) : null}
                    </div>
                  </div>
                ) : null}

                {admin && authApi.data ? (
                  <div className="settings-auth-actions">
                    <p className="settings-toggle-hint">
                      {operatorTokenSet
                        ? t("settings.access.newTokenHint")
                        : authEnabled
                          ? t("settings.access.addTokenHint")
                          : t("settings.access.turnOnHint")}
                    </p>
                    <Button
                      label={
                        operatorTokenSet
                          ? t("settings.access.newToken")
                          : authEnabled
                            ? t("settings.access.addToken")
                            : t("settings.access.turnOn")
                      }
                      variant={authEnabled ? "secondary" : "primary"}
                      size="sm"
                      onClick={() => setTokenDialog(true)}
                    />
                  </div>
                ) : null}
                {tokenDialog ? (
                  <NewOperatorTokenDialog
                    replaces={operatorTokenSet}
                    onClose={() => setTokenDialog(false)}
                    onDone={() => {
                      setTokenDialog(false);
                      authApi.refresh();
                      viewer.refresh();
                    }}
                  />
                ) : null}

                <p className="settings-note">
                  {tRich("settings.access.note", {
                    code: (chunks) => <code className="code-inline">{chunks}</code>,
                  })}
                </p>
              </section>

              <section className="settings-panel" id="api" aria-labelledby="settings-api">
                <PanelHead
                  id="settings-api"
                  title={t("settings.api.title")}
                  tag={mock ? t("settings.api.tagMock") : t("settings.api.tagLive")}
                />
                <dl className="settings-rows">
                  <div className="settings-row">
                    <dt>{t("settings.api.baseUrl")}</dt>
                    <dd className="settings-row__stack">
                      <span className="mono settings-truncate" title={apiBase}>
                        {apiBase}
                      </span>
                    </dd>
                  </div>
                  <div className="settings-row">
                    <dt>{t("settings.api.eventStream")}</dt>
                    <dd>
                      <code className="code-inline">/api/events/stream</code>
                    </dd>
                  </div>
                  {settings.addr ? (
                    <div className="settings-row">
                      <dt>{t("settings.api.listen")}</dt>
                      <dd className="settings-row__stack">
                        <span className="mono">{settings.addr}</span>
                        {restartRequired.has("server.addr") ? <RestartTag /> : null}
                      </dd>
                    </div>
                  ) : null}
                  {typeof settings.uptime_seconds === "number" ? (
                    <div className="settings-row">
                      <dt>{t("settings.api.uptime")}</dt>
                      <dd className="tabular">{formatDurationSeconds(settings.uptime_seconds)}</dd>
                    </div>
                  ) : null}
                </dl>
                <p className="settings-note">
                  {tRich("settings.api.note", {
                    code: (chunks) => <code className="code-inline">{chunks}</code>,
                  })}
                </p>
              </section>

              <AgentScheduleSettings
                heading={(title, tag) => (
                  <PanelHead id={`settings-${AGENT_SCHEDULES_SECTION}`} title={title} tag={tag} />
                )}
              />

              <section
                className="settings-panel"
                id="templates"
                aria-labelledby="settings-templates"
              >
                <PanelHead
                  id="settings-templates"
                  title={t("settings.templates.title")}
                  tag={t("settings.templates.tag")}
                />
                <TemplateManager
                  worktreesEnabled={settings.worktrees_enabled === true}
                  claudeAccounts={claudeAccountsApi.data?.accounts}
                  claudeAccountsError={claudeAccountsApi.error}
                  onRetryClaudeAccounts={claudeAccountsApi.refresh}
                  onNewTask={onNewTask}
                />
              </section>

              {archivedAgents ? (
                <section
                  className="settings-panel"
                  id="archived-agents"
                  aria-labelledby="settings-archived-agents"
                >
                  <PanelHead
                    id="settings-archived-agents"
                    title={t("nav.archivedAgents")}
                    tag={t("settings.archivedAgents.tag", { count: archivedAgents })}
                  />
                  <p className="settings-note">{t("settings.archivedAgents.note")}</p>
                  <div className="settings-panel__actions">
                    <Button label={t("settings.archivedAgents.open")} size="sm" href={ARCHIVED_AGENTS_HREF} />
                  </div>
                </section>
              ) : null}
            </>
          ) : null}

          <AppearancePanel />

          <section className="settings-panel" id="data-source" aria-labelledby="settings-mock">
            <PanelHead
              id="settings-mock"
              title={t("settings.dataSource.title")}
              tag={mock ? t("settings.dataSource.tagMock") : t("settings.dataSource.tagLive")}
            />
            <div className="settings-toggle-row">
              <div className="settings-toggle-copy">
                <p className="settings-toggle-title">{t("settings.dataSource.use")}</p>
                <p className="settings-toggle-hint">
                  {t("settings.dataSource.hint")}
                </p>
              </div>
              <Switch
                label={t("settings.dataSource.use")}
                isLabelHidden
                value={mock}
                size="sm"
                onChange={(enabled) => setMockMode(enabled)}
              />
            </div>
            <p className="settings-note">
              {tRich("settings.dataSource.note", {
                code: (chunks) => <code className="code-inline">{chunks}</code>,
              })}
            </p>
          </section>

          <section className="settings-panel" id="about" aria-labelledby="settings-about">
            <PanelHead id="settings-about" title={t("settings.about.title")} />
            <div className="settings-auth-actions">
              <p className="settings-toggle-hint">{t("settings.about.hint")}</p>
              {/* Serve the static file directly, outside the SPA router. */}
              <Button
                label={t("settings.about.notices")}
                size="sm"
                as="a"
                href="/THIRD-PARTY-NOTICES.txt"
                icon={<Icon name="file" size={14} />}
              />
            </div>
          </section>
        </div>
      </div>

      <ConfirmDialog
        open={admin && Boolean(accountToDelete)}
        title={t("settings.claude.confirm.title")}
        description={
          accountToDelete && !accountToDelete.config_dir.trim()
            ? t("settings.claude.confirm.descriptionConfigLess")
            : t("settings.claude.confirm.description")
        }
        confirmLabel={t("settings.claude.confirm.confirm")}
        busyLabel={t("common.removing")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void removeClaudeAccount()}
        onClose={() => {
          if (deleteBusy) return;
          setAccountToDelete(null);
          setDeleteError(null);
        }}
      >
        {accountToDelete ? (
          <p>
            <strong>{accountToDelete.label}</strong>{" "}
            {accountToDelete.config_dir.trim() ? (
              <span className="mono">{accountToDelete.config_dir}</span>
            ) : (
              <span className="settings-claude-configless">
                {t("settings.claude.configLess")}
              </span>
            )}
          </p>
        ) : null}
      </ConfirmDialog>
    </section>
  );
}

/** The Runtime rows of a server that predates live settings. */
function ReadOnlyRuntimeRows({ settings }: { settings: SettingsData }): ReactNode {
  return (
    <>
      <div className="settings-row">
        <dt>{t("settings.readOnly.queue")}</dt>
        <dd>
          {tRich("settings.readOnly.queueValue", {
            active: settings.max_concurrent ?? 4,
            perRepo: settings.max_per_repo ?? 2,
            activeBold: (chunks) => <strong className="mono">{chunks}</strong>,
            repoBold: (chunks) => <strong className="mono">{chunks}</strong>,
          })}
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("settings.readOnly.worktrees")}</dt>
        <dd>
          <RuntimeState on={settings.worktrees_enabled === true}>
            {settings.worktrees_enabled ? t("settings.readOnly.enabled") : t("settings.readOnly.disabled")}
          </RuntimeState>
          <code className="settings-note-inline">
            [git] worktrees = {settings.worktrees_enabled ? "true" : "false"}
          </code>
        </dd>
      </div>
      <div className="settings-row">
        <dt>{t("settings.readOnly.alerts")}</dt>
        <dd>
          <RuntimeState on={settings.notifications !== false}>
            {settings.notifications !== false ? t("settings.readOnly.enabled") : t("settings.readOnly.disabled")}
          </RuntimeState>
          <code className="settings-note-inline">
            [ui] notifications = {settings.notifications !== false ? "true" : "false"}
          </code>
        </dd>
      </div>
    </>
  );
}

/** On/off as words with a check, never a lamp: lamps are for task state. */
/** [server] public_url and tls: where other devices reach Platform. */
function RemoteAccessRows({
  settings,
  restartRequired,
}: {
  settings: SettingsData;
  restartRequired: Set<string>;
}): ReactNode {
  const url = settings.public_url ?? "";
  const https =
    settings.tls === "acme"
      ? t("settings.access.https.acme", { addr: settings.https_addr ?? "" })
      : settings.tls === "files"
        ? t("settings.access.https.files", { addr: settings.https_addr ?? "" })
        : url.startsWith("https://")
          ? t("settings.access.https.proxy")
          : t("settings.access.https.none");
  return (
    <>
      <div className="settings-row">
        <dt>{t("settings.access.remote")}</dt>
        <dd>
          <RuntimeState on={url !== ""}>
            {url ? <span className="mono">{url}</span> : t("settings.access.remoteOff")}
          </RuntimeState>
          <code className="settings-note-inline">[server] public_url</code>
          {restartRequired.has("server.public_url") ? (
            <span className="settings-note-inline">
              <RestartTag />
            </span>
          ) : null}
        </dd>
      </div>
      {url ? (
        <div className="settings-row">
          <dt>{t("settings.access.https")}</dt>
          <dd>
            <RuntimeState on={settings.tls === "acme" || settings.tls === "files" || url.startsWith("https://")}>
              {https}
            </RuntimeState>
            <code className="settings-note-inline">[server] tls = {JSON.stringify(settings.tls ?? "")}</code>
          </dd>
        </div>
      ) : null}
    </>
  );
}

function RuntimeState({ on, children }: { on: boolean; children: ReactNode }): ReactNode {
  return (
    <span className="runtime-state" data-on={on}>
      {on ? (
        <Icon name="check" size={14} className="runtime-state__mark" />
      ) : (
        <span className="runtime-state__mark runtime-state__mark--off" aria-hidden="true">
          —
        </span>
      )}
      {children}
    </span>
  );
}

/**
 * The matrix's sideways scroller. When the matrix is wider than the panel the
 * hidden side gets a fade and a line of text says so; the region takes focus
 * so the arrow keys can scroll it.
 */
function CapabilityScroll({ children }: { children: ReactNode }): ReactNode {
  const ref = useRef<HTMLDivElement | null>(null);
  const more = useScrollCue(ref);
  const overflowing = more.start || more.end;
  return (
    <>
      <div className="capability-frame" data-more-start={more.start} data-more-end={more.end}>
        <div
          ref={ref}
          className="capability-scroll"
          tabIndex={overflowing ? 0 : undefined}
          role={overflowing ? "region" : undefined}
          aria-label={overflowing ? t("settings.capabilities.scrollLabel") : undefined}
        >
          {children}
        </div>
      </div>
      {overflowing ? (
        <p className="capability-scroll__cue" aria-hidden="true">
          {t("settings.capabilities.scrollCue")}
          <Icon name="arrow-right" size={12} className="capability-scroll__cue-icon" />
        </p>
      ) : null}
    </>
  );
}

/** Whether a horizontal scroller has hidden content before or after its view. */
function useScrollCue(ref: RefObject<HTMLElement | null>): { start: boolean; end: boolean } {
  const [state, setState] = useState({ start: false, end: false });
  useEffect(() => {
    const element = ref.current;
    if (!element) return;
    const update = () => {
      const max = element.scrollWidth - element.clientWidth;
      const next = { start: element.scrollLeft > 1, end: max - element.scrollLeft > 1 };
      setState((current) =>
        current.start === next.start && current.end === next.end ? current : next,
      );
    };
    update();
    element.addEventListener("scroll", update, { passive: true });
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(update);
    observer?.observe(element);
    if (element.firstElementChild) observer?.observe(element.firstElementChild);
    return () => {
      element.removeEventListener("scroll", update);
      observer?.disconnect();
    };
  }, [ref]);
  return state;
}

function PanelHead({ id, title, tag }: { id: string; title: string; tag?: string }): ReactNode {
  return (
    <div className="settings-panel__head">
      <h2 className="settings-panel__title" id={id} tabIndex={-1}>
        {title}
      </h2>
      {tag ? <span className="settings-panel__tag">{tag}</span> : null}
    </div>
  );
}

/** A part of a panel that stays closed until someone wants it. */
function SettingsDisclosure({
  id,
  title,
  tag,
  hint,
  open,
  onOpenChange,
  children,
}: {
  id: string;
  title: string;
  tag?: string;
  /** What is inside, while it is closed. */
  hint: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  children: ReactNode;
}): ReactNode {
  return (
    <Collapsible
      id={id}
      className="settings-disclosure"
      chevronPosition="start"
      isOpen={open}
      onOpenChange={onOpenChange}
      trigger={
        <span className="settings-disclosure__head">
          <span className="settings-disclosure__title">
            {title}
            {tag ? <span className="settings-panel__tag">{tag}</span> : null}
          </span>
          <span className="settings-disclosure__hint">{hint}</span>
        </span>
      }
    >
      {children}
    </Collapsible>
  );
}

const SUBSCRIPTIONS_SECTION = "subscriptions";
const ADVANCED_PART = "advanced";

/** Old section anchors, kept so a saved link still lands. */
const RENAMED_SECTIONS: Record<string, string> = {
  herdr: "runtime",
  agents: SUBSCRIPTIONS_SECTION,
  "agent-platforms": SUBSCRIPTIONS_SECTION,
};

/** The collapsed part of Subscriptions each anchor sits in; a link to it opens the part. */
const SUBSCRIPTION_PARTS: Record<string, string> = {
  [MODEL_PREFERENCES_SECTION]: MODEL_PREFERENCES_SECTION,
  [ADVANCED_PART]: ADVANCED_PART,
  "other-models": ADVANCED_PART,
  "settings-claude-accounts": ADVANCED_PART,
  "account-defaults": ADVANCED_PART,
  "sign-ins": ADVANCED_PART,
  "agent-warnings": ADVANCED_PART,
  billing: ADVANCED_PART,
};

function sectionList(): { id: string; label: string }[] {
  return [
    { id: "account", label: t("account.title") },
    { id: "health", label: t("settings.section.health") },
    { id: "modules", label: t("moduleSettings.title") },
    { id: "runtime", label: t("settings.runtime.title") },
    { id: SUBSCRIPTIONS_SECTION, label: t("subscriptions.title") },
    { id: "connections", label: t("nav.connections") },
    { id: "secrets", label: t("settings.section.secrets") },
    { id: "registries", label: t("registryLogins.title") },
    { id: "runners", label: t("runners.title") },
    { id: "server", label: t("settings.server.title") },
    { id: "updates", label: t("settings.updates.title") },
    { id: "data", label: t("dataSettings.title") },
    { id: "notifications", label: t("settings.section.notifications") },
    { id: "users", label: t("users.title") },
    { id: "access", label: t("settings.access.title") },
    { id: "api", label: t("settings.api.title") },
    { id: AGENT_SCHEDULES_SECTION, label: t("agentSchedule.settings.title") },
    { id: "templates", label: t("settings.templates.title") },
    { id: "archived-agents", label: t("nav.archivedAgents") },
    { id: "appearance", label: t("settings.appearance.title") },
    { id: "data-source", label: t("settings.dataSource.title") },
    { id: "about", label: t("settings.about.title") },
  ];
}

function themeChoices(): { value: ThemePreference; label: string }[] {
  return [
    { value: "system", label: t("settings.appearance.system") },
    { value: "light", label: t("settings.appearance.light") },
    { value: "dark", label: t("settings.appearance.dark") },
  ];
}

function AppearancePanel(): ReactNode {
  const theme = useTheme();
  return (
    <section className="settings-panel" id="appearance" aria-labelledby="settings-appearance">
      <PanelHead
        id="settings-appearance"
        title={t("settings.appearance.title")}
        tag={
          theme.preference === "system"
            ? t("settings.appearance.tagSystem", { resolved: theme.resolved })
            : theme.resolved === "dark"
              ? t("settings.appearance.dark")
              : t("settings.appearance.light")
        }
      />
      <div className="settings-toggle-row">
        <div className="settings-toggle-copy">
          <p className="settings-toggle-title">{t("settings.appearance.theme")}</p>
          <p className="settings-toggle-hint">
            {t("settings.appearance.hint")}
          </p>
        </div>
        <SegmentedControl
          label={t("settings.appearance.theme")}
          value={theme.preference}
          onChange={(value) => {
            const choice = themeChoices().find((item) => item.value === value);
            if (choice) theme.setPreference(choice.value);
          }}
        >
          {themeChoices().map((choice) => (
            <SegmentedControlItem
              key={choice.value}
              value={choice.value}
              label={choice.label}
              icon={
                <Icon
                  name={choice.value === "light" ? "sun" : choice.value === "dark" ? "moon" : "settings"}
                  size={14}
                />
              }
            />
          ))}
        </SegmentedControl>
      </div>
    </section>
  );
}

function prefersReducedMotion(): boolean {
  return (
    typeof window !== "undefined" &&
    window.matchMedia?.("(prefers-reduced-motion: reduce)").matches === true
  );
}

/**
 * Scroll a panel into view and move focus to its heading. A focusable
 * subsection heading (#delivery inside Notifications) is its own target.
 */
function jumpTo(id: string): void {
  const panel = document.getElementById(id);
  if (!panel) return;
  panel.scrollIntoView({ behavior: prefersReducedMotion() ? "auto" : "smooth", block: "start" });
  const heading = panel.matches(".settings-subhead[tabindex]")
    ? panel
    : panel.querySelector<HTMLElement>(".settings-panel__title");
  heading?.focus({ preventScroll: true });
}

/** The panel whose top most recently crossed the upper third of the viewport. */
function useActiveSection(ids: string[]): string | null {
  const [active, setActive] = useState<string | null>(null);
  const key = ids.join("|");

  useEffect(() => {
    if (typeof IntersectionObserver === "undefined") return;
    const panels = key
      .split("|")
      .map((id) => document.getElementById(id))
      .filter((element): element is HTMLElement => Boolean(element));
    if (!panels.length) return;

    const visible = new Map<string, number>();
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.isIntersecting) visible.set(entry.target.id, entry.boundingClientRect.top);
          else visible.delete(entry.target.id);
        }
        const first = panels.find((panel) => visible.has(panel.id));
        if (first) setActive(first.id);
      },
      { rootMargin: "-80px 0px -55% 0px", threshold: 0 },
    );
    panels.forEach((panel) => observer.observe(panel));
    return () => observer.disconnect();
  }, [key]);

  return active;
}
