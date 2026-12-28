import { lazy, useEffect, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import {
  checkUpdates,
  errorMessage,
  type Settings,
  type UpdateStatus,
} from "../lib/api";
import { formatDateTime } from "../lib/format";
import { t, tRich } from "../i18n";
import { Dialog } from "./Dialog";
import { CopyButton } from "./CopyButton";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { LazyContent } from "./LazyContent";
import { SwitchSettingRow, useSettingsWriter, type Apply, type Reset } from "./LiveSettings";

const Markdown = lazy(() => import("./Markdown").then(({ Markdown }) => ({ default: Markdown })));

function onOff(on: boolean): string {
  return on ? t("settings.updates.tagOn") : t("settings.updates.tagOff");
}

/**
 * Settings › Updates: the opt-in daily release check, a manual check, the
 * upgrade command and the release notes for the running build. A build that
 * has no manifest URL says the check is unavailable rather than guessing one.
 */
export function UpdatesPanel({
  settings,
  onSettings,
  admin,
  adminRestriction,
  whatsNewUnseen = false,
  hasWhatsNew = false,
  onShowWhatsNew,
  onStatus,
}: {
  settings: Settings;
  onSettings: (settings: Settings) => void;
  admin: boolean;
  adminRestriction?: string;
  whatsNewUnseen?: boolean;
  hasWhatsNew?: boolean;
  onShowWhatsNew: () => void;
  /** Keeps the Settings page's copy of the status in step after a manual check. */
  onStatus?: (status: UpdateStatus) => void;
}): ReactNode {
  const [status, setStatus] = useState<UpdateStatus | undefined>(settings.updates);
  const [checking, setChecking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const writer = useSettingsWriter(onSettings);
  const editable = settings.editable?.["updates.check"];

  // A settings refresh, a switch change or an SSE refresh carries the newer status.
  useEffect(() => {
    if (settings.updates) setStatus(settings.updates);
  }, [settings.updates]);

  const apply: Apply = (patch, label) =>
    writer.apply(Object.keys(patch)[0] ?? "patch", patch, label);
  const reset: Reset = (keys, label) => writer.reset(keys[0] ?? "reset", keys, label);

  const current = status;
  const effectiveOn = current
    ? Boolean(current.check_enabled && !current.offline && current.manifest_configured)
    : Boolean(editable?.value);
  const tag = current?.available
    ? t("settings.updates.tagAvailable")
    : onOff(effectiveOn);

  const checkBlocked = checking || !admin || !current || !current.manifest_configured || current.offline;
  const checkTooltip = !admin
    ? adminRestriction
    : current?.offline
      ? t("settings.updates.offline")
      : current && !current.manifest_configured
        ? t("settings.updates.noManifest")
        : undefined;

  const runCheck = async () => {
    if (checkBlocked) return;
    setChecking(true);
    setError(null);
    try {
      const next = await checkUpdates();
      setStatus(next);
      onStatus?.(next);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setChecking(false);
    }
  };

  return (
    <section className="settings-panel" id="updates" aria-labelledby="settings-updates">
      <div className="settings-panel__head">
        <h2 className="settings-panel__title" id="settings-updates" tabIndex={-1}>
          {t("settings.updates.title")}
        </h2>
        <span className="settings-panel__tag">{tag}</span>
      </div>

      <dl className="settings-rows">
        {admin && editable ? (
          <SwitchSettingRow
            settingKey="updates.check"
            label={t("liveSettings.setting.updatesCheck")}
            hint={t("settings.updates.checkHint")}
            value={editable}
            busy={writer.busy}
            apply={apply}
            reset={reset}
          />
        ) : (
          <div className="settings-row">
            <dt>{t("liveSettings.setting.updatesCheck")}</dt>
            <dd>
              <span className="live-field__state">{onOff(effectiveOn)}</span>
              <p className="live-field__hint">{t("settings.updates.checkHint")}</p>
            </dd>
          </div>
        )}

        {current?.offline ? (
          <div className="settings-row">
            <dt>{t("settings.updates.offlineLabel")}</dt>
            <dd>{t("settings.updates.offline")}</dd>
          </div>
        ) : null}
        {current && !current.manifest_configured ? (
          <div className="settings-row">
            <dt>{t("settings.updates.manifestLabel")}</dt>
            <dd>{t("settings.updates.noManifest")}</dd>
          </div>
        ) : null}

        <div className="settings-row">
          <dt>{t("settings.updates.current")}</dt>
          <dd>
            <span className="mono">{current?.current_version || "—"}</span>
          </dd>
        </div>
        <div className="settings-row">
          <dt>{t("settings.updates.latest")}</dt>
          <dd className="settings-row__stack settings-row__stack--wrap">
            {current?.latest_version ? (
              <>
                <span className="mono">{current.latest_version}</span>
                {current.available ? (
                  <span className="tag-chip tag-chip--accent">{t("settings.updates.available")}</span>
                ) : (
                  <span className="settings-muted">{t("settings.updates.upToDate")}</span>
                )}
                {current.released_at ? (
                  <span className="settings-muted">
                    {t("settings.updates.released", { date: formatDateTime(current.released_at) })}
                  </span>
                ) : null}
                {current.release_url ? (
                  <a
                    className="settings-updates__link"
                    href={current.release_url}
                    target="_blank"
                    rel="noreferrer noopener"
                  >
                    {t("settings.updates.releaseLink")}
                    <Icon name="external" size={11} />
                  </a>
                ) : null}
              </>
            ) : (
              <span className="settings-muted">{t("settings.updates.notChecked")}</span>
            )}
          </dd>
        </div>
        <div className="settings-row">
          <dt>{t("settings.updates.checked")}</dt>
          <dd>
            {current?.checked_at ? (
              <time dateTime={current.checked_at}>{formatDateTime(current.checked_at)}</time>
            ) : (
              <span className="settings-muted">{t("settings.updates.neverChecked")}</span>
            )}
          </dd>
        </div>
        {current?.last_error ? (
          <div className="settings-row">
            <dt>{t("settings.updates.error")}</dt>
            <dd className="settings-updates__error">
              <ErrorText message={current.last_error} />
            </dd>
          </div>
        ) : null}
        <div className="settings-row">
          <dt>{t("settings.updates.upgrade")}</dt>
          <dd className="settings-row__stack settings-row__stack--wrap">
            <code className="code-inline">delta-agent update</code>
            <CopyButton value="delta-agent update" label={t("settings.updates.copyUpgrade")} />
            <span className="settings-updates__hint">{t("settings.updates.upgradeHint")}</span>
          </dd>
        </div>
      </dl>

      <div className="updates-actions">
        <Button
          label={checking ? t("settings.updates.checking") : t("settings.updates.checkNow")}
          variant="secondary"
          size="sm"
          icon={<Icon name="retry" size={13} />}
          isLoading={checking}
          isDisabled={checkBlocked}
          tooltip={checkTooltip}
          onClick={() => void runCheck()}
        />
        {hasWhatsNew ? (
          <span className="updates-actions__whats-new">
            <Button
              label={t("settings.updates.whatsNew")}
              variant="ghost"
              size="sm"
              icon={<Icon name="book" size={13} />}
              onClick={onShowWhatsNew}
            />
            {whatsNewUnseen ? (
              <span className="tag-chip tag-chip--accent">{t("settings.updates.newBadge")}</span>
            ) : null}
          </span>
        ) : null}
      </div>

      {error ? (
        <div className="inline-banner inline-banner--error updates-error" role="alert">
          <Icon name="warning" size={14} />
          <ErrorText message={error} />
        </div>
      ) : null}

      <p className="settings-note">
        {tRich("settings.updates.restartNote", {
          code: (chunks) => <code className="code-inline">{chunks}</code>,
        })}
      </p>
    </section>
  );
}

/** The running version's release notes, shown after an upgrade or from Settings. */
export function WhatsNewDialog({
  open,
  version,
  notes,
  onClose,
}: {
  open: boolean;
  version: string;
  notes: string;
  onClose: () => void;
}): ReactNode {
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("whatsNew.title", { version: version || "—" })}
      description={t("whatsNew.description")}
      width={680}
      purpose="info"
      className="whats-new-dialog"
      footer={
        <Button
          label={t("common.close")}
          variant="primary"
          size="sm"
          onClick={onClose}
        />
      }
    >
      {notes ? (
        <LazyContent pending={<p role="status" className="settings-empty">{t("whatsNew.loading")}</p>}>
          <Markdown content={notes} className="whats-new__notes" />
        </LazyContent>
      ) : (
        <p className="settings-empty">{t("whatsNew.empty")}</p>
      )}
    </Dialog>
  );
}
