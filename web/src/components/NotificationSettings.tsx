import { useViewer, canOperate, isAdmin } from "../lib/viewer";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { Switch } from "@astryxdesign/core/Switch";
import { TimeInput, type ISOTimeString } from "@astryxdesign/core/TimeInput";
import {
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";
import {
  ApiError,
  deletePushDevice,
  errorMessage,
  getHeldNotifications,
  getPush,
  QUIET_DAYS,
  releaseHeldNotifications,
  testPushDevice,
  updatePushDevice,
  type DesktopRouting,
  type HeldChannel,
  type HeldNotifications,
  type PushDevice,
  type PersonRef,
  type PushInfo,
  type QuietDay,
  type QuietHours,
  type Settings,
  type SettingValue,
  type WebhookTestResult,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { formatDateTime, formatList, formatRelative, formatResetTime } from "../lib/format";
import { t, tRich } from "../i18n";
import {
  notificationPermission,
  notificationsEnabled,
  notificationsSupported,
  requestNotificationPermission,
  setNotificationsEnabled,
  subscribeNotifications,
} from "../lib/notifications";
import {
  disablePush,
  enablePush,
  pushCoversThisBrowser,
  pushUnavailableReason,
  usePushLocal,
} from "../lib/push";
import { useProject } from "../lib/project";
import { useServerEvents } from "../lib/serverEvents";
import { PlainButton, TextInput } from "../lib/astryx";
import { ConfirmDialog } from "./ConfirmDialog";
import { Icon } from "./Icon";
import { ResetButton, SettingSourceTag, useSettingsWriter } from "./LiveSettings";
import {
  ProjectsField,
  RoutingFields,
  RoutingSummary,
  routingDraft,
  routingErrors,
  routingPatch,
  type RoutingDraft,
} from "./NotificationRouting";
import { SkeletonRows } from "./Skeleton";
import { WebhookDeliveryLog, WebhookDestinationList } from "./WebhookDelivery";
import { ErrorText } from "./ErrorText";
import { MyNotifications } from "./MyNotifications";
import {
  dayName,
  knownTimeZones,
  quietDraft,
  quietDraftError,
  quietSummary,
  sameQuietDraft,
  TIME_PATTERN,
  type QuietDraft,
} from "../lib/quietHours";

/*
 * Settings › Notifications: this browser's push and in-tab alerts, the
 * desktop alerts' routing, every push device, webhook destinations, quiet
 * hours, the link base URL, what is held now, and the delivery log. #notifications opens the panel and #delivery
 * its destinations.
 */

/** How often the held list is read again while the page is visible. */
const HELD_POLL_MS = 30_000;

const REMOTE_GUIDE = "docs/guides/remote.md";

export function NotificationSettings({
  settings,
  onSettings,
}: {
  settings: Settings;
  /** With live settings: quiet hours, the link base and destinations become editable. */
  onSettings?: (settings: Settings) => void;
}): ReactNode {
  const viewer = useViewer();
  const pushApi = useApi((signal) => getPush(signal), []);
  const heldApi = useApi((signal) => getHeldNotifications(signal), [], { pollMs: HELD_POLL_MS });
  const { refresh: refreshPush } = pushApi;
  const { refresh: refreshHeld } = heldApi;
  // Device changes publish settings.updated, and a release changes the log.
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") {
      refreshPush();
      refreshHeld();
    }
  });

  const pushMissing = pushApi.error instanceof ApiError && pushApi.error.status === 404;
  const devices = pushApi.data?.devices ?? [];
  const destinations = settings.webhook_destinations ?? [];
  const editable = settings.editable;
  const quiet = editable?.["notifications.quiet_hours"];
  const publicUrl = editable?.["notifications.public_url"];
  const desktop = editable?.["notifications.desktop"];

  const tag = t("notificationSettings.tag", {
    hasPush: pushApi.data ? "yes" : "no",
    pushCount: devices.length,
    destinationCount: destinations.length,
    quiet: quiet?.value.enabled ? "yes" : "no",
  });

  return (
    <section className="settings-panel" id="notifications" aria-labelledby="settings-notifications">
      <div className="settings-panel__head">
        <h2 className="settings-panel__title" id="settings-notifications" tabIndex={-1}>
          {t("notificationSettings.title")}
        </h2>
        <span className="settings-panel__tag">{tag}</span>
      </div>

      {editable?.["network.offline"]?.value && (
        <p className="settings-empty" role="status">{t("notificationSettings.offline")}</p>
      )}
      <MyNotifications />

      <h3 className="settings-subhead" id="notify-this-device">
        {t("notificationSettings.thisDevice.heading")}
      </h3>
      {pushMissing ? (
        <p className="settings-empty">
          {t("notificationSettings.push.missing")}
        </p>
      ) : (
        <ThisDevice info={pushApi.data} loadError={pushApi.data ? null : pushApi.error} onChanged={refreshPush} />
      )}
      <InTabAlerts serverAllows={settings.notifications !== false} />

      {desktop && onSettings ? (
        <>
          <h3 className="settings-subhead" id="notify-desktop">
            {t("notificationSettings.desktop.heading")}
          </h3>
          <dl className="settings-rows">
            <DesktopAlertsRow
              value={desktop}
              quietEnabled={quiet?.value.enabled ?? false}
              serverAllows={settings.notifications !== false}
              onSettings={onSettings}
            />
          </dl>
        </>
      ) : null}

      {pushMissing ? null : (
        <>
          <h3 className="settings-subhead" id="notify-devices">
            {t("notificationSettings.devices.heading")}
          </h3>
          <PushDevices
            info={pushApi.data}
            loading={pushApi.loading}
            error={pushApi.error}
            onRetry={refreshPush}
            onChanged={refreshPush}
          />
        </>
      )}

      <h3 className="settings-subhead settings-anchor" id="delivery" tabIndex={-1}>
        {t("notificationSettings.destinations.heading")}
      </h3>
      <WebhookDestinationList
        destinations={destinations}
        views={settings.webhook_settings}
        onSettings={onSettings}
      />

      {quiet || publicUrl ? (
        <>
          <h3 className="settings-subhead" id="notify-timing">
            {t("notificationSettings.timing.heading")}
          </h3>
          <dl className="settings-rows">
            {quiet && onSettings ? <QuietHoursRow value={quiet} onSettings={onSettings} /> : null}
            {publicUrl && onSettings ? (
              <PublicUrlRow value={publicUrl} addr={settings.addr} onSettings={onSettings} />
            ) : null}
          </dl>
        </>
      ) : null}

      {heldApi.error instanceof ApiError && heldApi.error.status === 404 ? null : (
        <HeldNow
          held={heldApi.data}
          loading={heldApi.loading}
          error={heldApi.error}
          onRetry={refreshHeld}
          onReleased={refreshHeld}
        />
      )}

      {/* The log spans every project's events; the server refuses it to a
          person limited to some. */}
      {viewer.limited ? null : <WebhookDeliveryLog destinations={destinations} pushDevices={devices} />}

      <p className="settings-note">
        {tRich("notificationSettings.note", {
          editable: onSettings ? "yes" : "no",
          code: (chunks) => <code>{chunks}</code>,
        })}
      </p>
    </section>
  );
}

/* ── This device ────────────────────────────────────────────────────────── */

function ThisDevice({
  info,
  loadError,
  onChanged,
}: {
  info: PushInfo | null;
  loadError: unknown;
  onChanged: () => void;
}): ReactNode {
  // Every signed-in person registers their own browsers; without
  // an account it takes the operator role.
  const viewer = useViewer();
  const operates = canOperate(viewer.role) || viewer.user !== null;
  const local = usePushLocal();
  const [busy, setBusy] = useState<"on" | "off" | "test" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<WebhookTestResult | null>(null);
  const device = info?.devices.find((candidate) => candidate.id === local.deviceId) ?? null;
  const subscribed = Boolean(local.endpoint);

  const turnOn = async (current: PushDevice | null) => {
    if (!info || busy) return;
    setBusy("on");
    setError(null);
    setResult(null);
    try {
      const added = await enablePush({ current });
      toast.success(
        added.label
          ? t("notificationSettings.toast.pushOn", { label: added.label })
          : t("notificationSettings.toast.pushOnThisBrowser"),
      );
      onChanged();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(null);
    }
  };

  const turnOff = async () => {
    if (busy) return;
    setBusy("off");
    setError(null);
    setResult(null);
    try {
      await disablePush(local.deviceId);
      toast.success(t("notificationSettings.toast.pushOff"));
      onChanged();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(null);
    }
  };

  const sendTest = async () => {
    if (!device || busy) return;
    setBusy("test");
    setError(null);
    try {
      const outcome = await testPushDevice(device.id);
      setResult(outcome);
      if (outcome.ok) toast.success(t("notificationSettings.toast.testSent"));
      else toast.error(outcome.error ?? t("notificationSettings.toast.testHttp", { status: outcome.status }));
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(null);
    }
  };

  let state: "unavailable" | "blocked" | "checking" | "on" | "renew" | "orphan" | "off";
  if (local.availability !== "available") state = "unavailable";
  else if (local.permission === "denied") state = "blocked";
  else if (local.endpoint === undefined || (!info && !loadError)) state = "checking";
  else if (device && subscribed) state = "on";
  else if (device) state = "renew";
  else if (subscribed && info) state = "orphan";
  else state = "off";

  const copy: Record<typeof state, { title: string; hint: ReactNode }> = {
    unavailable: {
      title: t("notificationSettings.device.unavailable.title"),
      hint: tRich("notificationSettings.device.unavailable.hint", {
        reason: pushUnavailableReason(local.availability),
        path: <code className="code-inline">{REMOTE_GUIDE}</code>,
      }),
    },
    blocked: {
      title: t("notificationSettings.device.blocked.title"),
      hint: t("notificationSettings.device.blocked.hint"),
    },
    checking: {
      title: t("notificationSettings.device.checking.title"),
      hint: t("notificationSettings.device.checking.hint"),
    },
    on: {
      title: device?.label
        ? t("notificationSettings.device.on.title", { label: device.label })
        : t("notificationSettings.device.on.titleThisBrowser"),
      hint: t("notificationSettings.device.on.hint"),
    },
    renew: {
      title: t("notificationSettings.device.renew.title"),
      hint: t("notificationSettings.device.renew.hint"),
    },
    orphan: {
      title: t("notificationSettings.device.orphan.title"),
      hint: t("notificationSettings.device.orphan.hint"),
    },
    off: {
      title: t("notificationSettings.device.off.title"),
      hint: t("notificationSettings.device.off.hint"),
    },
  };

  return (
    <div className="settings-toggle-row push-device-here" data-state={state}>
      <div className="settings-toggle-copy">
        <p className="settings-toggle-title">{copy[state].title}</p>
        <p className="settings-toggle-hint">{copy[state].hint}</p>
        {loadError && !info ? (
          <p className="field-error" role="status">
            {t("notificationSettings.error.readDevices", { error: errorMessage(loadError) })}
          </p>
        ) : null}
        {error ? (
          <p className="field-error" role="alert">
            <ErrorText message={error} />
          </p>
        ) : null}
        {result ? <TestResult result={result} /> : null}
      </div>
      <div className="push-device-here__actions">
        {state === "off" && operates ? (
          <Button
            label={busy === "on" ? t("notificationSettings.device.turningOn") : t("notificationSettings.device.turnOn")}
            variant="primary"
            size="sm"
            icon={<Icon name="bell" size={13} />}
            isDisabled={!info || info.offline || busy !== null}
            aria-busy={busy === "on"}
            onClick={() => void turnOn(null)}
          />
        ) : null}
        {(state === "renew" || state === "orphan") && operates ? (
          <Button
            label={busy === "on" ? t("notificationSettings.device.turningOn") : t("notificationSettings.device.turnOnAgain")}
            variant="primary"
            size="sm"
            isDisabled={!info || info.offline || busy !== null}
            aria-busy={busy === "on"}
            onClick={() => void turnOn(device)}
          />
        ) : null}
        {state === "on" && operates ? (
          <Button
            label={busy === "test" ? t("common.sending") : t("notificationSettings.sendTest")}
            variant="ghost"
            size="sm"
            icon={<Icon name="send" size={12} />}
            isDisabled={info?.offline || busy !== null}
            aria-busy={busy === "test"}
            onClick={() => void sendTest()}
          />
        ) : null}
        {(state === "on" || state === "renew" || state === "orphan") && operates ? (
          <Button
            label={busy === "off" ? t("notificationSettings.device.turningOff") : t("notificationSettings.device.turnOff")}
            variant="ghost"
            size="sm"
            isDisabled={busy !== null}
            aria-busy={busy === "off"}
            onClick={() => void turnOff()}
          />
        ) : null}
      </div>
    </div>
  );
}

/** The in-tab browser notifications, kept for desktops without push. */
function InTabAlerts({ serverAllows }: { serverAllows: boolean }): ReactNode {
  const on = useSyncExternalStore(subscribeNotifications, notificationsEnabled, notificationsEnabled);
  const [permission, setPermission] = useState(notificationPermission());
  const supported = notificationsSupported();
  const local = usePushLocal();
  const coveredByPush = pushCoversThisBrowser(local);

  useEffect(() => {
    const refresh = () => setPermission(notificationPermission());
    document.addEventListener("visibilitychange", refresh);
    window.addEventListener("focus", refresh);
    return () => {
      document.removeEventListener("visibilitychange", refresh);
      window.removeEventListener("focus", refresh);
    };
  }, []);

  const toggle = async () => {
    if (!supported || !serverAllows) return;
    if (on) {
      setNotificationsEnabled(false);
      return;
    }
    setNotificationsEnabled(true);
    if (notificationPermission() === "default") {
      setPermission(await requestNotificationPermission());
      return;
    }
    setPermission(notificationPermission());
  };

  return (
    <>
      <div className="settings-toggle-row">
        <div className="settings-toggle-copy">
          <p className="settings-toggle-title">{t("notificationSettings.inTab.title")}</p>
          <p className="settings-toggle-hint">
            {t("notificationSettings.inTab.hint", {
              status: !serverAllows
                ? "serverOff"
                : !supported
                  ? "unsupported"
                  : coveredByPush
                    ? "push"
                    : "permission",
              permission: permissionLabel(permission),
            })}
          </p>
        </div>
        <Switch
          label={t("notificationSettings.inTab.title")}
          isLabelHidden
          value={on}
          size="sm"
          isDisabled={!supported || !serverAllows}
          onChange={() => void toggle()}
        />
      </div>
      {on && permission === "denied" ? (
        <p className="settings-warning">
          {t("notificationSettings.inTab.blocked")}
        </p>
      ) : null}
    </>
  );
}

/* ── Desktop alerts ─────────────────────────────────────────────────────── */

const DESKTOP_KEY = "notifications.desktop";

interface DesktopDraft {
  allProjects: boolean;
  projects: string[];
  ignoreQuietHours: boolean;
}

function desktopDraft(value: DesktopRouting): DesktopDraft {
  return {
    allProjects: value.projects.length === 0,
    projects: [...value.projects],
    ignoreQuietHours: value.ignore_quiet_hours,
  };
}

function desktopPatch(draft: DesktopDraft): DesktopRouting {
  return { projects: draft.allProjects ? [] : [...draft.projects], ignore_quiet_hours: draft.ignoreQuietHours };
}

function sameDesktop(a: DesktopRouting, b: DesktopRouting): boolean {
  return a.ignore_quiet_hours === b.ignore_quiet_hours && a.projects.join("\n") === b.projects.join("\n");
}

/**
 * Where the herdr popup and the in-tab alert go: which projects, and whether
 * quiet hours silence them. One server-wide setting, unlike the tab toggle.
 */
function DesktopAlertsRow({
  value,
  quietEnabled,
  serverAllows,
  onSettings,
}: {
  value: SettingValue<DesktopRouting>;
  quietEnabled: boolean;
  serverAllows: boolean;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const id = useId();
  const writer = useSettingsWriter(onSettings);
  const { projects } = useProject();
  const stored = value.value;
  const [draft, setDraft] = useState<DesktopDraft>(() => desktopDraft(stored));
  const [touched, setTouched] = useState(false);
  const [showErrors, setShowErrors] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);

  // A change from elsewhere replaces an untouched draft.
  const storedKey = JSON.stringify(stored);
  useEffect(() => {
    if (!touched) setDraft(desktopDraft(stored));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [storedKey, touched]);

  const next = desktopPatch(draft);
  const dirty = !sameDesktop(next, stored);
  const projectsError =
    !draft.allProjects && draft.projects.length === 0 ? t("notificationRouting.error.projects") : undefined;
  const saving = writer.busy === DESKTOP_KEY;
  const edit = (patch: Partial<DesktopDraft>) => {
    setDraft((current) => ({ ...current, ...patch }));
    setTouched(true);
    setServerError(null);
  };
  const revert = () => {
    setDraft(desktopDraft(stored));
    setTouched(false);
    setShowErrors(false);
    setServerError(null);
  };
  const submit = async () => {
    setShowErrors(true);
    if (!dirty || projectsError || writer.busy) return;
    const error = await writer.apply(DESKTOP_KEY, { [DESKTOP_KEY]: next }, t("notificationSettings.desktop.toast.saved"));
    setServerError(error);
    if (!error) {
      setTouched(false);
      setShowErrors(false);
    }
  };
  const reset = async () => {
    const error = await writer.reset(DESKTOP_KEY, [DESKTOP_KEY], t("notificationSettings.desktop.toast.reset"));
    setServerError(error);
    if (!error) setTouched(false);
  };

  const name = (projectId: string) => projects.find((project) => project.id === projectId)?.name ?? projectId;
  const scope = stored.projects.length === 0 ? "all" : "some";
  const quietMode = stored.ignore_quiet_hours ? "also" : quietEnabled ? "silent" : "off";
  const fileScope = value.file_value.projects.length === 0 ? "all" : "some";

  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{t("notificationSettings.desktop.label")}</dt>
      <dd>
        <div className="live-field">
          <span className="live-field__state" id={`${id}-summary`}>
            {t("notificationSettings.desktop.summary", {
              scope,
              projects: formatList(stored.projects.map(name)),
              quiet: quietMode,
            })}
          </span>
          <span className="live-field__source">
            <SettingSourceTag source={value.source} updatedAt={value.updated_at} />
            {value.source === "override" ? (
              <ResetButton
                label={t("notificationSettings.desktop.resetLabel")}
                fileValue={t("notificationSettings.desktop.fileValue", {
                  scope: fileScope,
                  quiet: value.file_value.ignore_quiet_hours ? "also" : "silent",
                })}
                disabled={writer.busy !== null}
                onReset={() => void reset()}
              />
            ) : null}
          </span>
        </div>
        <p className="live-field__hint">
          {t("notificationSettings.desktop.hint", { serverAllows: serverAllows ? "yes" : "no" })}
        </p>

        <form
          className="quiet-form"
          aria-labelledby={`${id}-label`}
          noValidate
          onSubmit={(event) => {
            event.preventDefault();
            void submit();
          }}
          onKeyDown={(event) => {
            if (event.key === "Escape" && dirty && !saving) {
              event.preventDefault();
              event.stopPropagation();
              revert();
            }
          }}
        >
          <ProjectsField
            allProjects={draft.allProjects}
            projects={draft.projects}
            disabled={saving}
            error={showErrors ? projectsError : undefined}
            onChange={(patch) => edit(patch)}
          />
          <CheckboxInput
            label={t("notificationSettings.desktop.duringQuiet.label")}
            description={t("notificationSettings.desktop.duringQuiet.description")}
            value={draft.ignoreQuietHours}
            isDisabled={saving}
            onChange={(checked) => edit({ ignoreQuietHours: checked })}
          />
          {dirty ? (
            <div className="live-field__actions">
              <Button
                label={saving ? t("common.saving") : t("notificationSettings.apply")}
                variant="primary"
                size="sm"
                type="submit"
                isDisabled={writer.busy !== null}
                aria-busy={saving}
              />
              <Button label={t("common.cancel")} variant="ghost" size="sm" isDisabled={saving} onClick={revert} />
            </div>
          ) : null}
        </form>
        {serverError ? (
          <p className="field-error live-field__error" role="alert">
            {serverError}
          </p>
        ) : null}
      </dd>
    </div>
  );
}

function permissionLabel(permission: NotificationPermission | "unsupported"): string {
  switch (permission) {
    case "granted":
      return t("notificationSettings.permission.granted");
    case "denied":
      return t("notificationSettings.permission.denied");
    case "default":
      return t("notificationSettings.permission.default");
    default:
      return t("notificationSettings.permission.unsupported");
  }
}

function TestResult({ result }: { result: WebhookTestResult }): ReactNode {
  return (
    <p className="webhook-result" data-ok={result.ok} role="status">
      <Icon name={result.ok ? "check" : "warning"} size={14} className="webhook-result__icon" />
      <span className="webhook-result__label">{result.ok ? t("notificationSettings.result.sent") : t("notificationSettings.result.failed")}</span>
      <span className="webhook-result__status mono">{t("notificationSettings.result.status", { status: result.status || "—" })}</span>
      {result.error ? <span className="webhook-result__error">{result.error}</span> : null}
    </p>
  );
}

/* ── Push devices ───────────────────────────────────────────────────────── */

/**
 * Whose a push device is: "Yours", the person's name, or "Shared"
 * for one registered before accounts or with the operator token, which
 * keeps getting every alert.
 */
function OwnerChip({ owner, mine }: { owner?: PersonRef | null; mine?: boolean }): ReactNode {
  if (!owner) {
    return (
      <span className="tag-chip" title={t("notificationSettings.owner.sharedTitle")}>
        {t("notificationSettings.owner.shared")}
      </span>
    );
  }
  return (
    <span className={mine ? "tag-chip tag-chip--accent" : "tag-chip"}>
      {mine ? t("notificationSettings.owner.yours") : owner.name}
    </span>
  );
}

function PushDevices({
  info,
  loading,
  error,
  onRetry,
  onChanged,
}: {
  info: PushInfo | null;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  onChanged: () => void;
}): ReactNode {
  const viewer = useViewer();
  // A signed-in person manages their own devices and an admin every one;
  // without an account the operator manages them all.
  const manages = (device: PushDevice) =>
    viewer.user ? Boolean(device.mine) || isAdmin(viewer.role) : canOperate(viewer.role);
  const local = usePushLocal();
  const [editing, setEditing] = useState<string | null>(null);
  const [testing, setTesting] = useState<string | null>(null);
  const [results, setResults] = useState<Record<string, WebhookTestResult | string>>({});
  const [removing, setRemoving] = useState<PushDevice | null>(null);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [removeError, setRemoveError] = useState<string | null>(null);
  const now = Date.now();

  if (!info) {
    if (loading) return <SkeletonRows rows={2} height={44} />;
    return (
      <div className="field-inline-error" role="status">
        <span className="error-sentence">
          {tRich("notificationSettings.error.loadDevices", { error: <ErrorText error={error} /> })}
        </span>
        <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
      </div>
    );
  }
  const devices = info.devices;

  const sendTest = async (device: PushDevice) => {
    if (testing) return;
    setTesting(device.id);
    try {
      const result = await testPushDevice(device.id);
      setResults((prev) => ({ ...prev, [device.id]: result }));
      if (result.ok) toast.success(t("notificationSettings.toast.testSentTo", { label: device.label }));
      else toast.error(result.error ?? t("notificationSettings.toast.testToFailed", { label: device.label, status: result.status }));
    } catch (failure) {
      const message = errorMessage(failure);
      setResults((prev) => ({ ...prev, [device.id]: message }));
      toast.error(message);
    } finally {
      setTesting(null);
      onChanged();
    }
  };

  const confirmRemove = async () => {
    if (!removing || removeBusy) return;
    setRemoveBusy(true);
    setRemoveError(null);
    try {
      // This browser's own device also drops its subscription.
      if (removing.id === local.deviceId) await disablePush(removing.id);
      else await deletePushDevice(removing.id);
      toast.success(
        removing.label
          ? t("notificationSettings.toast.removed", { label: removing.label })
          : t("notificationSettings.toast.removedUnnamed"),
      );
      if (editing === removing.id) setEditing(null);
      setRemoving(null);
      onChanged();
    } catch (failure) {
      setRemoveError(errorMessage(failure));
    } finally {
      setRemoveBusy(false);
    }
  };

  return (
    <>
      {devices.length === 0 ? (
        <p className="settings-empty">
          {t("notificationSettings.devices.empty")}
        </p>
      ) : (
        <ul className="webhook-dests" aria-label={t("notificationSettings.devices.heading")}>
          {devices.map((device) => {
            const here = device.id === local.deviceId;
            const result = results[device.id];
            const label = device.label || t("notificationSettings.devices.unnamed");
            const operates = manages(device);
            return (
              <li className="webhook-dest push-device" key={device.id}>
                <div className="webhook-dest__head">
                  <span className="webhook-dest__name">{label}</span>
                  {here ? <span className="tag-chip tag-chip--accent">{t("notificationSettings.devices.thisBrowser")}</span> : null}
                  {viewer.accounts ? <OwnerChip owner={device.owner} mine={device.mine} /> : null}
                  <span className="webhook-dest__actions">
                    {operates ? (
                      <Button
                        label={t("notificationSettings.devices.testLabel", { label })}
                        variant="ghost"
                        size="sm"
                        icon={<Icon name="send" size={12} />}
                        isDisabled={info?.offline || testing !== null}
                        aria-busy={testing === device.id}
                        onClick={() => void sendTest(device)}
                      >
                        {testing === device.id ? t("common.sending") : t("notificationSettings.sendTest")}
                      </Button>
                    ) : null}
                    {operates ? (
                      <Button
                        label={t("notificationSettings.devices.editLabel", { label })}
                        variant="ghost"
                        size="sm"
                        icon={<Icon name="edit" size={12} />}
                        aria-expanded={editing === device.id}
                        onClick={() => setEditing(editing === device.id ? null : device.id)}
                      >
                        {t("common.edit")}
                      </Button>
                    ) : null}
                    {operates ? (
                      <Button
                        label={t("notificationSettings.devices.removeLabel", { label })}
                        variant="destructive"
                        size="sm"
                        icon={<Icon name="trash" size={12} />}
                        onClick={() => {
                          setRemoveError(null);
                          setRemoving(device);
                        }}
                      >
                        {t("common.remove")}
                      </Button>
                    ) : null}
                  </span>
                </div>
                <div className="webhook-dest__meta">
                  <span className="mono settings-truncate webhook-dest__endpoint" title={device.endpoint}>
                    {device.endpoint}
                  </span>
                  {device.origin ? (
                    <span className="push-device__origin" title={t("notificationSettings.devices.originTitle")}>
                      {tRich("notificationSettings.devices.origin", {
                        origin: <span className="mono">{device.origin}</span>,
                      })}
                    </span>
                  ) : null}
                </div>
                <div className="webhook-dest__meta">
                  <RoutingSummary routing={device} />
                </div>
                <p className="push-device__status">
                  {device.last_success_at ? (
                    <span title={formatDateTime(device.last_success_at)}>
                      {t("notificationSettings.devices.lastDelivered", {
                        when: formatRelative(device.last_success_at, now),
                      })}
                    </span>
                  ) : (
                    <span>{t("notificationSettings.devices.neverDelivered")}</span>
                  )}
                  <span title={formatDateTime(device.created_at)}>
                    · {t("notificationSettings.devices.added", { when: formatRelative(device.created_at, now) })}
                  </span>
                </p>
                {device.last_error ? (
                  <p className="push-device__error" role="status">
                    <Icon name="warning" size={13} className="push-device__error-icon" />
                    <span>
                      {device.last_error}
                      {device.last_error_at ? (
                        <time dateTime={device.last_error_at} title={formatDateTime(device.last_error_at)}>
                          {" "}
                          ({formatRelative(device.last_error_at, now)})
                        </time>
                      ) : null}
                    </span>
                  </p>
                ) : null}
                {editing === device.id ? (
                  <PushDeviceForm
                    device={device}
                    onSaved={() => {
                      setEditing(null);
                      onChanged();
                    }}
                    onCancel={() => setEditing(null)}
                  />
                ) : null}
                {typeof result === "string" ? (
                  <p className="webhook-result" data-ok="false" role="status">
                    <Icon name="warning" size={14} className="webhook-result__icon" />
                    <span className="webhook-result__error">{result}</span>
                  </p>
                ) : result ? (
                  <TestResult result={result} />
                ) : null}
              </li>
            );
          })}
        </ul>
      )}

      <ConfirmDialog
        open={Boolean(removing)}
        title={
          removing?.label
            ? t("notificationSettings.devices.confirm.title", { label: removing.label })
            : t("notificationSettings.devices.confirm.titleUnnamed")
        }
        description={
          removing?.id === local.deviceId
            ? t("notificationSettings.devices.confirm.descriptionHere")
            : t("notificationSettings.devices.confirm.description")
        }
        confirmLabel={t("notificationSettings.devices.confirm.button")}
        busyLabel={t("common.removing")}
        tone="danger"
        busy={removeBusy}
        error={removeError}
        onConfirm={() => void confirmRemove()}
        onClose={() => {
          if (removeBusy) return;
          setRemoving(null);
          setRemoveError(null);
        }}
      />
    </>
  );
}

function PushDeviceForm({
  device,
  onSaved,
  onCancel,
}: {
  device: PushDevice;
  onSaved: () => void;
  onCancel: () => void;
}): ReactNode {
  const [label, setLabel] = useState(device.label);
  const [routing, setRouting] = useState<RoutingDraft>(() => routingDraft(device));
  const [attempted, setAttempted] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const first = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    first.current?.focus();
  }, []);

  const problems = routingErrors(routing);
  const labelError = label.trim() ? null : t("notificationSettings.devices.form.nameRequired");
  const invalid = Boolean(labelError || problems.events || problems.projects);

  const submit = async () => {
    setAttempted(true);
    if (invalid || busy) return;
    setBusy(true);
    setError(null);
    try {
      await updatePushDevice(device.id, { label: label.trim(), ...routingPatch(routing) });
      toast.success(t("notificationSettings.devices.form.saved", { label: label.trim() }));
      onSaved();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      className="dest-form"
      aria-label={t("notificationSettings.devices.editLabel", { label: device.label })}
      noValidate
      onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}
      onKeyDown={(event) => {
        if (event.key === "Escape" && !busy) {
          event.preventDefault();
          event.stopPropagation();
          onCancel();
        }
      }}
    >
      <TextInput
        ref={first}
        label={t("common.field.name")}
        value={label}
        maxLength={80}
        autoComplete="off"
        placeholder={t("notificationSettings.devices.form.placeholder")}
        status={attempted && labelError ? { type: "error", message: labelError } : undefined}
        onChange={(value) => setLabel(value)}
      />
      <RoutingFields value={routing} onChange={setRouting} showErrors={attempted} disabled={busy} />
      {error ? (
        <p className="field-error" role="alert">
          <ErrorText message={error} />
        </p>
      ) : null}
      <div className="dest-form__actions">
        <Button
          label={busy ? t("common.saving") : t("common.save")}
          variant="primary"
          size="sm"
          type="submit"
          isDisabled={busy}
          aria-busy={busy}
        />
        <Button label={t("common.cancel")} variant="ghost" size="sm" isDisabled={busy} onClick={onCancel} />
      </div>
    </form>
  );
}

/* ── Quiet hours ────────────────────────────────────────────────────────── */

const QUIET_KEY = "notifications.quiet_hours";

function QuietHoursRow({
  value,
  onSettings,
}: {
  value: SettingValue<QuietHours>;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const id = useId();
  const writer = useSettingsWriter(onSettings);
  const stored = value.value;
  const [draft, setDraft] = useState<QuietDraft>(() => quietDraft(stored));
  const [touched, setTouched] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);
  const zones = useMemo(knownTimeZones, []);

  // A change from elsewhere replaces an untouched draft.
  const storedKey = JSON.stringify(stored);
  useEffect(() => {
    if (!touched) setDraft(quietDraft(stored));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [storedKey, touched]);

  const dirty = !sameQuietDraft(draft, quietDraft(stored));
  const localError = dirty ? quietDraftError(draft, stored.enabled) : null;
  const saving = writer.busy === QUIET_KEY;
  const edit = (patch: Partial<QuietDraft>) => {
    setDraft((current) => ({ ...current, ...patch }));
    setTouched(true);
    setServerError(null);
  };
  const revert = () => {
    setDraft(quietDraft(stored));
    setTouched(false);
    setServerError(null);
  };

  const toQuiet = (enabled: boolean, from: QuietDraft): QuietHours => ({
    enabled,
    start: from.start,
    end: from.end,
    all_day: QUIET_DAYS.filter((day) => from.allDay.includes(day)),
    timezone: from.timezone.trim(),
  });

  const toggle = async (enabled: boolean) => {
    // Switching on with unsaved times saves them too.
    const from = dirty ? draft : quietDraft(stored);
    const problem = quietDraftError(from, enabled);
    if (problem) {
      setServerError(problem);
      return;
    }
    const error = await writer.apply(
      QUIET_KEY,
      { [QUIET_KEY]: toQuiet(enabled, from) },
      enabled ? t("notificationSettings.quiet.toast.on") : t("notificationSettings.quiet.toast.off"),
    );
    setServerError(error);
    if (!error) setTouched(false);
  };

  const submit = async () => {
    if (!dirty || localError || writer.busy) return;
    const error = await writer.apply(QUIET_KEY, { [QUIET_KEY]: toQuiet(stored.enabled, draft) }, t("notificationSettings.quiet.toast.saved"));
    setServerError(error);
    if (!error) setTouched(false);
  };

  const reset = async () => {
    const error = await writer.reset(QUIET_KEY, [QUIET_KEY], t("notificationSettings.quiet.toast.reset"));
    setServerError(error);
    if (!error) setTouched(false);
  };

  const error = localError ?? serverError;

  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{t("notificationSettings.quiet.label")}</dt>
      <dd>
        <div className="live-field">
          <Switch
            label={t("notificationSettings.quiet.label")}
            isLabelHidden
            value={stored.enabled}
            size="sm"
            aria-labelledby={`${id}-label`}
            aria-describedby={`${id}-summary`}
            isLoading={saving}
            isDisabled={writer.busy !== null}
            onChange={(next) => void toggle(next)}
          />
          <span className="live-field__state">{stored.enabled ? t("notificationSettings.quiet.on") : t("notificationSettings.quiet.off")}</span>
          <span className="live-field__source">
            <SettingSourceTag source={value.source} updatedAt={value.updated_at} />
            {value.source === "override" ? (
              <ResetButton
                label={t("notificationSettings.quiet.resetLabel")}
                fileValue={
                  value.file_value.enabled
                    ? t("notificationSettings.quiet.fileHours")
                    : t("notificationSettings.quiet.fileOff")
                }
                disabled={writer.busy !== null}
                onReset={() => void reset()}
              />
            ) : null}
          </span>
        </div>
        <p className="live-field__hint" id={`${id}-summary`}>
          {quietSummary(stored)}
        </p>

        <form
          className="quiet-form"
          aria-label={t("notificationSettings.quiet.label")}
          noValidate
          onSubmit={(event) => {
            event.preventDefault();
            void submit();
          }}
          onKeyDown={(event) => {
            if (event.key === "Escape" && dirty && !saving) {
              event.preventDefault();
              event.stopPropagation();
              revert();
            }
          }}
        >
          <div className="quiet-form__times">
            <TimeInput
              label={t("notificationSettings.quiet.from")}
              hourFormat="24h"
              width={132}
              hasClear
              isDisabled={saving}
              value={TIME_PATTERN.test(draft.start) ? (draft.start as ISOTimeString) : undefined}
              onChange={(next) => edit({ start: next ? next.slice(0, 5) : "" })}
            />
            <TimeInput
              label={t("notificationSettings.quiet.until")}
              hourFormat="24h"
              width={132}
              hasClear
              isDisabled={saving}
              value={TIME_PATTERN.test(draft.end) ? (draft.end as ISOTimeString) : undefined}
              onChange={(next) => edit({ end: next ? next.slice(0, 5) : "" })}
            />
            <TextInput
              label={t("notificationSettings.quiet.zone")}
              isOptional
              list={`${id}-zones`}
              containerClassName="quiet-form__zone"
              controlClassName="input--mono"
              value={draft.timezone}
              isDisabled={saving}
              placeholder={t("notificationSettings.quiet.zonePlaceholder")}
              autoComplete="off"
              hasSpellCheck={false}
              onChange={(next) => edit({ timezone: next })}
            />
            <datalist id={`${id}-zones`}>
              {zones.map((zone) => (
                <option key={zone} value={zone} />
              ))}
            </datalist>
          </div>
          <CheckboxList
            label={t("notificationSettings.quiet.allDay.label")}
            description={t("notificationSettings.quiet.allDay.description")}
            density="compact"
            controlClassName="quiet-form__days"
            value={draft.allDay}
            isDisabled={saving}
            onChange={(days) => edit({ allDay: days as QuietDay[] })}
          >
            {QUIET_DAYS.map((day) => (
              <CheckboxListItem key={day} value={day} label={dayName(day, "short")} aria-label={dayName(day)} />
            ))}
          </CheckboxList>
          {dirty ? (
            <div className="live-field__actions">
              <Button
                label={saving ? t("common.saving") : t("notificationSettings.apply")}
                variant="primary"
                size="sm"
                type="submit"
                isDisabled={Boolean(localError) || writer.busy !== null}
                aria-busy={saving}
              />
              <Button label={t("common.cancel")} variant="ghost" size="sm" isDisabled={saving} onClick={revert} />
            </div>
          ) : null}
        </form>
        {error ? (
          <p className="field-error live-field__error" role="alert">
            {error}
          </p>
        ) : null}
      </dd>
    </div>
  );
}

/* ── Link base URL ──────────────────────────────────────────────────────── */

const PUBLIC_URL_KEY = "notifications.public_url";

function isLoopbackHost(hostname: string): boolean {
  const host = hostname.replace(/^\[|\]$/g, "");
  return host === "localhost" || host.endsWith(".localhost") || host === "::1" || /^127\./.test(host);
}

function publicUrlError(value: string): string | null {
  if (!value) return null;
  let parsed: URL;
  try {
    parsed = new URL(value);
  } catch {
    return t("notificationSettings.url.error.invalid");
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return t("notificationSettings.url.error.scheme");
  if ((parsed.pathname && parsed.pathname !== "/") || parsed.search || parsed.hash) {
    return t("notificationSettings.url.error.origin");
  }
  return null;
}

function PublicUrlRow({
  value,
  addr,
  onSettings,
}: {
  value: SettingValue<string>;
  addr?: string;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const id = useId();
  const writer = useSettingsWriter(onSettings);
  const [draft, setDraft] = useState(value.value);
  const [touched, setTouched] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);
  const fallback = addr ? `http://${addr}` : t("notificationSettings.url.fallback", { open: "<", close: ">" });
  const origin = typeof window === "undefined" ? "" : window.location.origin;
  const offerOrigin =
    typeof window !== "undefined" && !isLoopbackHost(window.location.hostname) && value.value !== origin;

  useEffect(() => {
    if (!touched) setDraft(value.value);
  }, [value.value, touched]);

  const trimmed = draft.trim().replace(/\/+$/, "");
  const dirty = trimmed !== value.value;
  const localError = dirty ? publicUrlError(trimmed) : null;
  const error = localError ?? serverError;
  const saving = writer.busy === PUBLIC_URL_KEY;

  const save = async (next: string) => {
    const message = await writer.apply(
      PUBLIC_URL_KEY,
      { [PUBLIC_URL_KEY]: next },
      t("notificationSettings.url.toast.saved", { url: next || fallback }),
    );
    setServerError(message);
    if (!message) setTouched(false);
  };
  const revert = () => {
    setDraft(value.value);
    setTouched(false);
    setServerError(null);
  };

  return (
    <div className="settings-row settings-row--live">
      <dt>
        <label htmlFor={id}>{t("notificationSettings.url.label")}</label>
      </dt>
      <dd>
        <form
          className="live-field"
          onSubmit={(event) => {
            event.preventDefault();
            if (dirty && !localError && !writer.busy) void save(trimmed);
          }}
        >
          <TextInput
            id={id}
            label={t("notificationSettings.url.label")}
            isLabelHidden
            size="sm"
            containerClassName="public-url__field"
            controlClassName="input--mono"
            type="url"
            value={draft}
            placeholder={fallback}
            autoComplete="off"
            autoCapitalize="off"
            hasSpellCheck={false}
            isDisabled={saving}
            status={error ? { type: "error" } : undefined}
            aria-describedby={`${id}-hint${error ? ` ${id}-error` : ""}`}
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
          {dirty ? (
            <span className="live-field__actions">
              <Button
                label={saving ? t("common.saving") : t("notificationSettings.apply")}
                variant="primary"
                size="sm"
                type="submit"
                isDisabled={Boolean(localError) || writer.busy !== null}
                aria-busy={saving}
              />
              <Button label={t("common.cancel")} variant="ghost" size="sm" isDisabled={saving} onClick={revert} />
            </span>
          ) : (
            <span className="live-field__source">
              <SettingSourceTag source={value.source} updatedAt={value.updated_at} />
              {value.source === "override" ? (
                <ResetButton
                  label={t("notificationSettings.url.resetLabel")}
                  fileValue={value.file_value || fallback}
                  disabled={writer.busy !== null}
                  onReset={() =>
                    void writer
                      .reset(PUBLIC_URL_KEY, [PUBLIC_URL_KEY], t("notificationSettings.url.toast.reset"))
                      .then(setServerError)
                  }
                />
              ) : null}
            </span>
          )}
        </form>
        {offerOrigin && !dirty ? (
          <PlainButton
            className="link-button public-url__use"
            isDisabled={writer.busy !== null}
            onClick={() => void save(origin)}
          >
            {t("notificationSettings.url.use", { origin })}
          </PlainButton>
        ) : null}
        <p className="live-field__hint" id={`${id}-hint`}>
          {tRich("notificationSettings.url.hint", { fallback: <span className="mono">{fallback}</span> })}
        </p>
        {error ? (
          <p className="field-error live-field__error" id={`${id}-error`} role="alert">
            {error}
          </p>
        ) : null}
      </dd>
    </div>
  );
}

/* ── Held now ───────────────────────────────────────────────────────────── */

function HeldNow({
  held,
  loading,
  error,
  onRetry,
  onReleased,
}: {
  held: HeldNotifications | null;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  onReleased: () => void;
}): ReactNode {
  const viewer = useViewer();
  const operates = canOperate(viewer.role);
  const [busy, setBusy] = useState<string | null>(null);
  const now = Date.now();
  const channels = held?.held ?? [];

  const release = async (channel: HeldChannel | null) => {
    if (busy) return;
    setBusy(channel?.channel ?? "*");
    try {
      const { released } = await releaseHeldNotifications(channel?.channel);
      toast.success(
        channel
          ? t("notificationSettings.held.toast.sentTo", { count: released, label: channel.label })
          : t("notificationSettings.held.toast.sent", { count: released }),
      );
    } catch (failure) {
      toast.error(errorMessage(failure));
    } finally {
      setBusy(null);
      onReleased();
    }
  };

  const quiet = held?.quiet;
  return (
    <div className="held-now" aria-labelledby="notify-held">
      <div className="held-now__bar">
        <h3 className="settings-subhead held-now__title" id="notify-held">
          {t("notificationSettings.held.heading")}
        </h3>
        {quiet ? (
          <span className="held-now__quiet" data-quiet={quiet.active}>
            {quiet.active
              ? quiet.until
                ? t("notificationSettings.held.quietUntil", { time: formatResetTime(quiet.until, now) })
                : t("notificationSettings.held.quietNow")
              : t("notificationSettings.held.notQuiet")}
          </span>
        ) : null}
        {channels.length > 1 && operates ? (
          <Button
            label={busy === "*" ? t("common.sending") : t("notificationSettings.held.sendAll")}
            variant="ghost"
            size="sm"
            icon={<Icon name="send" size={12} />}
            isDisabled={busy !== null}
            aria-busy={busy === "*"}
            className="held-now__all"
            onClick={() => void release(null)}
          />
        ) : null}
      </div>
      {!held ? (
        loading ? (
          <SkeletonRows rows={2} height={30} />
        ) : (
          <div className="field-inline-error" role="status">
            <span className="error-sentence">
              {tRich("notificationSettings.held.error", { error: <ErrorText error={error} /> })}
            </span>
            <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
          </div>
        )
      ) : channels.length === 0 ? (
        <p className="settings-empty">
          {t("notificationSettings.held.empty")}
        </p>
      ) : (
        <ul className="held-list" aria-label={t("notificationSettings.held.listLabel")}>
          {channels.map((channel) => (
            <li className="held-list__row" key={channel.channel}>
              <span className="held-list__what">
                <span className={channel.kind === "push" ? "held-list__name" : "held-list__name mono"}>
                  {channel.label || channel.channel}
                </span>
                <span className="tag-chip">{channel.kind === "push" ? "push" : "webhook"}</span>
                {channel.owner ? <OwnerChip owner={channel.owner} mine={channel.owner.id === viewer.user?.id} /> : null}
              </span>
              <span className="held-list__count">
                {t("notificationSettings.held.count", { count: channel.count })}
                <span className="held-list__since" title={formatDateTime(channel.since)}>
                  {" "}
                  {t("notificationSettings.held.since", { when: formatRelative(channel.since, now) })}
                </span>
              </span>
              <span className="held-list__release">
                {channel.reason === "quiet_hours" ? t("notificationSettings.held.reason.quiet") : t("notificationSettings.held.reason.digest")} ·{" "}
                {channel.release_at ? (
                  <time dateTime={channel.release_at} title={formatDateTime(channel.release_at)}>
                    {t("notificationSettings.held.goesOut", { time: formatResetTime(channel.release_at, now) })}
                  </time>
                ) : (
                  t("notificationSettings.held.goesOutLater")
                )}
              </span>
              {operates ? (
                <Button
                  label={t("notificationSettings.held.sendLabel", { channel: channel.label || channel.channel })}
                  variant="ghost"
                  size="sm"
                  isDisabled={busy !== null}
                  aria-busy={busy === channel.channel}
                  className="held-list__send"
                  onClick={() => void release(channel)}
                >
                  {busy === channel.channel ? t("common.sending") : t("notificationSettings.held.sendNow")}
                </Button>
              ) : null}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
