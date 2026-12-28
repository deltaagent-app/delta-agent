import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import {
  deleteVoiceKey,
  errorMessage,
  getVoiceSettings,
  resetSettings,
  setVoiceKey,
  testVoiceEndpoint,
  updateVoiceSettings,
  type VoiceConfig,
  type VoiceSettings as VoiceSettingsView,
  type VoiceTestResult,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { formatDateTime, formatNumber, formatRelative } from "../lib/format";
import { useServerEvents } from "../lib/serverEvents";
import {
  sameVoice,
  voiceDraftOf,
  voiceHost,
  voiceKeyNote,
  voicePatchOf,
  voiceTestOutcome,
  voiceTestTone,
  type VoiceDraft,
} from "../lib/voiceSettings";
import { t } from "../i18n";
import { ConfirmDialog } from "./ConfirmDialog";
import { Icon } from "./Icon";
import { ResetButton, SettingSourceTag } from "./LiveSettings";
import { Skeleton } from "./Skeleton";

/*
 * Settings › Server › Dictation (admins): the [voice] endpoint, changed live
 * without a restart; a hosted endpoint's key, sealed and write-only; and a
 * test that sends a second of silence and says what came back, never the
 * URL or the key. Browsers ask for consent again when the destination
 * changes (lib/voice.ts destination).
 */

/** The anchor /settings#voice lands on; delta-agent doctor links to it. */
const VOICE_ANCHOR = "voice";

export function VoiceSettings(): ReactNode {
  const api = useApi((signal) => getVoiceSettings(signal), []);
  const { refresh, setData } = api;
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") refresh();
  });
  const data = api.data;

  return (
    <div className="account-block voice-settings" aria-labelledby={VOICE_ANCHOR}>
      <h3 className="settings-subhead" id={VOICE_ANCHOR} tabIndex={-1}>
        {t("voiceSettings.title")}
      </h3>
      <p className="settings-toggle-hint">{t("voiceSettings.intro")}</p>
      {api.error && !data ? (
        <div className="field-inline-error" role="status">
          <span>{t("voiceSettings.loadError", { error: errorMessage(api.error) })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={refresh} />
        </div>
      ) : !data ? (
        <div className="settings-rows settings-rows--loading" aria-hidden="true">
          <Skeleton width="58%" height={12} />
          <Skeleton width="76%" height={11} />
        </div>
      ) : (
        <>
          <EndpointSettings settings={data} onSettings={setData} />
          <VoiceKeyField settings={data} onSettings={setData} />
        </>
      )}
    </div>
  );
}

/** The endpoint as a reset or a history line names it. */
function endpointName(config: VoiceConfig): string {
  if (!config.transcribe_url) return t("voiceSettings.state.off");
  return config.provider || voiceHost(config.transcribe_url) || t("voiceSettings.state.on");
}

function EndpointSettings({
  settings,
  onSettings,
}: {
  settings: VoiceSettingsView;
  onSettings: (settings: VoiceSettingsView) => void;
}): ReactNode {
  const formId = useId();
  const saved = settings.endpoint.value;
  const status = settings.status;
  const [draft, setDraft] = useState<VoiceDraft>(() => voiceDraftOf(saved));
  const [busy, setBusy] = useState<"save" | "off" | "reset" | "test" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [confirmOff, setConfirmOff] = useState(false);
  const [confirmReset, setConfirmReset] = useState(false);
  const [result, setResult] = useState<VoiceTestResult | { failed: string } | null>(null);
  const savedKey = JSON.stringify(saved);
  const lastSaved = useRef(savedKey);

  // A save here or in another tab brings the form to what the server holds,
  // and a test of the old endpoint no longer says anything.
  useEffect(() => {
    if (lastSaved.current === savedKey) return;
    lastSaved.current = savedKey;
    setDraft(voiceDraftOf(saved));
    setResult(null);
  }, [savedKey, saved]);

  const next = voicePatchOf(draft);
  const dirty = !sameVoice(next, saved);
  const on = Boolean(saved.transcribe_url);
  const host = status.host || voiceHost(saved.transcribe_url);

  const write = async (config: VoiceConfig, kind: "save" | "off") => {
    if (busy) return;
    setBusy(kind);
    setError(null);
    try {
      onSettings(await updateVoiceSettings(config));
      toast.success(
        kind === "off" || !config.transcribe_url ? t("voiceSettings.toast.off") : t("voiceSettings.toast.saved"),
      );
      setConfirmOff(false);
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(null);
    }
  };

  const reset = async () => {
    if (busy) return;
    setBusy("reset");
    setError(null);
    try {
      await resetSettings(["voice"]);
      onSettings(await getVoiceSettings());
      toast.success(t("voiceSettings.toast.reset"));
      setConfirmReset(false);
    } catch (resetError) {
      setError(errorMessage(resetError));
    } finally {
      setBusy(null);
    }
  };

  const runTest = async () => {
    if (busy) return;
    setBusy("test");
    setResult(null);
    try {
      setResult(await testVoiceEndpoint());
    } catch (testError) {
      setResult({ failed: errorMessage(testError) });
    } finally {
      setBusy(null);
    }
  };

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (!dirty) return;
    void write(next, "save");
  };

  const set = <K extends keyof VoiceDraft>(key: K) => (value: VoiceDraft[K]) => {
    setDraft((current) => ({ ...current, [key]: value }));
    setError(null);
  };

  const held = on && !status.available;

  return (
    <div className="sign-in-settings__group">
      <div className="sign-in-settings__head">
        <h4 className="sign-in-settings__title">{t("voiceSettings.endpoint.title")}</h4>
        <span className="tag-chip" data-state={!on ? "off" : held ? "held" : "on"}>
          {!on ? t("voiceSettings.state.off") : held ? t("voiceSettings.state.held") : t("voiceSettings.state.on")}
        </span>
        {on ? (
          <span className="library-row__muted">
            {status.local ? t("voiceSettings.where.local") : t("voiceSettings.where.hosted", { host })}
          </span>
        ) : null}
        <SettingSourceTag source={settings.endpoint.source} updatedAt={settings.endpoint.updated_at} />
        {settings.endpoint.source === "override" ? (
          <ResetButton
            label={t("voiceSettings.endpoint.title")}
            fileValue={endpointName(settings.endpoint.file_value)}
            disabled={Boolean(busy)}
            onReset={() => {
              setError(null);
              setConfirmReset(true);
            }}
          />
        ) : null}
      </div>
      <p className="settings-toggle-hint">{t("voiceSettings.endpoint.hint")}</p>
      {held ? (
        <p className="account-note" role="note">
          <Icon name="warning" size={13} />
          <span>{t("voiceSettings.heldOffline")}</span>
        </p>
      ) : null}

      <form id={formId} className="sign-in-settings__form" onSubmit={submit} noValidate>
        <VStack gap={4}>
          <TextInput
            label={t("voiceSettings.url.label")}
            description={t("voiceSettings.url.description")}
            value={draft.transcribe_url}
            onChange={set("transcribe_url")}
            placeholder="http://127.0.0.1:8178/v1/audio/transcriptions"
            controlClassName="input--mono"
            autoComplete="off"
            hasSpellCheck={false}
            isDisabled={Boolean(busy)}
          />
          <div className="sign-in-settings__pair field-row">
            <TextInput
              label={t("voiceSettings.provider.label")}
              description={t("voiceSettings.provider.description")}
              value={draft.provider}
              onChange={set("provider")}
              placeholder={voiceHost(draft.transcribe_url.trim()) || undefined}
              maxLength={60}
              isDisabled={Boolean(busy)}
            />
            <TextInput
              label={t("voiceSettings.model.label")}
              description={t("voiceSettings.model.description")}
              value={draft.model}
              onChange={set("model")}
              controlClassName="input--mono"
              autoComplete="off"
              hasSpellCheck={false}
              isDisabled={Boolean(busy)}
            />
          </div>
          <div className="sign-in-settings__pair field-row">
            <TextInput
              label={t("voiceSettings.language.label")}
              description={t("voiceSettings.language.description")}
              value={draft.language}
              onChange={set("language")}
              placeholder="en"
              maxLength={3}
              controlClassName="input--mono"
              autoComplete="off"
              hasSpellCheck={false}
              isDisabled={Boolean(busy)}
            />
          </div>
          {error && !confirmOff && !confirmReset ? (
            <div className="form-error-banner" role="alert">
              {error}
            </div>
          ) : null}
          {on && !status.local ? (
            <p className="account-note" role="note">
              <Icon name="warning" size={13} />
              <span>{t("voiceSettings.test.hostedWarning", { host })}</span>
            </p>
          ) : null}
          <div className="sign-in-settings__actions">
            <Button
              label={busy === "save" ? t("common.saving") : t("voiceSettings.save")}
              variant="primary"
              size="sm"
              type="submit"
              isDisabled={Boolean(busy) || !dirty}
            />
            {dirty ? (
              <Button
                label={t("voiceSettings.discard")}
                variant="ghost"
                size="sm"
                isDisabled={Boolean(busy)}
                onClick={() => {
                  setDraft(voiceDraftOf(saved));
                  setError(null);
                }}
              />
            ) : null}
            {on ? (
              <>
                <Button
                  label={busy === "test" ? t("voiceSettings.testing") : t("voiceSettings.test")}
                  variant="ghost"
                  size="sm"
                  isLoading={busy === "test"}
                  isDisabled={Boolean(busy) || dirty || held}
                  tooltip={dirty ? t("voiceSettings.testSaveFirst") : undefined}
                  onClick={() => void runTest()}
                />
                <Button
                  label={t("voiceSettings.turnOff")}
                  variant="ghost"
                  size="sm"
                  isDisabled={Boolean(busy)}
                  onClick={() => {
                    setError(null);
                    setConfirmOff(true);
                  }}
                />
              </>
            ) : null}
          </div>
          {result ? <TestResultLine result={result} /> : null}
        </VStack>
      </form>

      <ConfirmDialog
        open={confirmOff}
        title={t("voiceSettings.offConfirm.title")}
        description={t("voiceSettings.offConfirm.body")}
        confirmLabel={t("voiceSettings.turnOff")}
        tone="danger"
        busy={busy === "off"}
        error={error}
        onConfirm={() => void write({ ...saved, transcribe_url: "" }, "off")}
        onClose={() => {
          if (busy !== "off") setConfirmOff(false);
        }}
      />
      <ConfirmDialog
        open={confirmReset}
        title={t("voiceSettings.resetConfirm.title")}
        description={t("voiceSettings.resetConfirm.body")}
        confirmLabel={t("voiceSettings.resetConfirm.action")}
        busy={busy === "reset"}
        error={error}
        onConfirm={() => void reset()}
        onClose={() => {
          if (busy !== "reset") setConfirmReset(false);
        }}
      />
    </div>
  );
}

/** What a test found, in a line; never the endpoint's URL or key. */
function TestResultLine({ result }: { result: VoiceTestResult | { failed: string } }): ReactNode {
  if ("failed" in result) {
    return (
      <p className="sign-in-settings__check" data-ok="false" role="status">
        <Icon name="warning" size={13} />
        <span>{t("voiceSettings.result.failed", { error: result.failed })}</span>
      </p>
    );
  }
  const outcome = voiceTestOutcome(result);
  const error = result.error ?? "";
  const took = formatNumber(result.took_ms / 1000, { style: "unit", unit: "second", maximumFractionDigits: 1 });
  let text: string;
  switch (outcome) {
    case "ok":
      text = t("voiceSettings.result.ok", { took, local: result.local ? "yes" : "no" });
      break;
    case "keyUnchecked":
      text = t("voiceSettings.result.keyUnchecked", { error });
      break;
    case "notSent":
      text = t("voiceSettings.result.notSent", { error });
      break;
    case "refused":
      text = t("voiceSettings.result.refused", { error });
      break;
    default:
      text = t("voiceSettings.result.unreachable", { error });
  }
  return (
    <p className="sign-in-settings__check" data-ok={voiceTestTone(outcome)} role="status">
      <Icon name={outcome === "ok" ? "check" : "warning"} size={13} />
      <span>{text}</span>
    </p>
  );
}

/** A hosted endpoint's key: write-only, sealed for the saved endpoint, replaced or removed. */
function VoiceKeyField({
  settings,
  onSettings,
}: {
  settings: VoiceSettingsView;
  onSettings: (settings: VoiceSettingsView) => void;
}): ReactNode {
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [confirmRemove, setConfirmRemove] = useState(false);
  const key = settings.key;
  const note = voiceKeyNote(key);
  const endpointHost = settings.status.host || voiceHost(settings.endpoint.value.transcribe_url);
  const noEndpoint = !settings.endpoint.value.transcribe_url;

  const save = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!value.trim()) return setError(t("voiceSettings.key.error.empty"));
    setBusy(true);
    setError(null);
    try {
      onSettings(await setVoiceKey(value));
      setValue("");
      toast.success(t("voiceSettings.key.toast.saved"));
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  const remove = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      onSettings(await deleteVoiceKey());
      toast.success(t("voiceSettings.key.toast.removed"));
      setConfirmRemove(false);
    } catch (removeError) {
      setError(errorMessage(removeError));
    } finally {
      setBusy(false);
    }
  };

  const warning = note === "locked" || note === "unreadable" || note === "otherEndpoint";
  let hint: string;
  switch (note) {
    case "locked":
      hint = t("voiceSettings.key.locked");
      break;
    case "unreadable":
      hint = t("voiceSettings.key.unreadable");
      break;
    case "otherEndpoint":
      hint = t("voiceSettings.key.otherEndpoint", { host: key.host ?? "", file: key.file ? "yes" : "no" });
      break;
    case "sealed":
      hint = t("voiceSettings.key.sealed", { host: key.host || endpointHost });
      break;
    case "file":
      hint = t("voiceSettings.key.file");
      break;
    default:
      hint = t("voiceSettings.key.none");
  }

  return (
    <div className="sign-in-settings__secret">
      <div className="sign-in-settings__head">
        <h4 className="sign-in-settings__title">{t("voiceSettings.key.title")}</h4>
        <span className={key.set ? "tag-chip tag-chip--accent" : "tag-chip"}>
          {key.set ? <Icon name="key" size={11} /> : null}
          {key.set ? t("voiceSettings.key.set") : key.file ? t("voiceSettings.key.fromFile") : t("voiceSettings.key.notSet")}
        </span>
        {key.set && key.updated_at ? (
          <span className="library-row__muted" title={formatDateTime(key.updated_at)}>
            {t("voiceSettings.key.updated", { when: formatRelative(key.updated_at) })}
          </span>
        ) : null}
        {key.set ? (
          <PlainButton
            className="link-button"
            isDisabled={busy}
            onClick={() => {
              setError(null);
              setConfirmRemove(true);
            }}
          >
            {t("voiceSettings.key.remove")}
          </PlainButton>
        ) : null}
      </div>
      {warning ? (
        <p className="account-note" role="note">
          <Icon name="warning" size={13} />
          <span>{hint}</span>
        </p>
      ) : (
        <p className="settings-toggle-hint">{hint}</p>
      )}
      {noEndpoint ? (
        <p className="settings-toggle-hint">{t("voiceSettings.key.endpointFirst")}</p>
      ) : (
        <form className="account-form field-row" onSubmit={save} noValidate>
          <TextInput
            type="password"
            label={
              key.set
                ? t("voiceSettings.key.replaceLabel", { host: endpointHost })
                : t("voiceSettings.key.label", { host: endpointHost })
            }
            value={value}
            onChange={(next) => {
              setValue(next);
              setError(null);
            }}
            autoComplete="off"
            hasSpellCheck={false}
            controlClassName="input--mono"
            isDisabled={busy}
            status={error && !confirmRemove ? { type: "error", message: error } : undefined}
          />
          <Button
            label={
              busy && !confirmRemove
                ? t("common.saving")
                : key.set
                  ? t("voiceSettings.key.replace")
                  : t("voiceSettings.key.save")
            }
            variant="ghost"
            type="submit"
            isDisabled={busy}
          />
        </form>
      )}
      <ConfirmDialog
        open={confirmRemove}
        title={t("voiceSettings.key.confirm.title")}
        description={t("voiceSettings.key.confirm.body", { file: key.file ? "yes" : "no" })}
        confirmLabel={t("voiceSettings.key.remove")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={busy}
        error={error}
        onConfirm={() => void remove()}
        onClose={() => {
          if (!busy) setConfirmRemove(false);
        }}
      />
    </div>
  );
}
