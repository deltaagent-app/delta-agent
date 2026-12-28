import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { useEffect, useId, useRef, useState, type FormEvent, type ReactNode } from "react";
import { useApi, type UseApiResult } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import {
  checkOidcProvider,
  deleteMyPasskey,
  deleteOidcClientSecret,
  errorMessage,
  getSignInSettings,
  linkMyOidcIdentity,
  renameMyPasskey,
  resetSettings,
  setOidcClientSecret,
  unlinkMyIdentity,
  updateSignInSettings,
  type OidcCheckResult,
  type OIDCConfig,
  type Passkey,
  type SignInIdentity,
  type SignInMethod,
  type SignInMethods as SignInMethodsInfo,
  type SignInRequire,
  type SignInSettings,
  type User,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { formatDate, formatDateTime, formatList, formatRelative } from "../lib/format";
import { addPasskey, browserPasskeySupport, defaultPasskeyName, passkeyErrorMessage } from "../lib/passkeys";
import { useServerEvents } from "../lib/serverEvents";
import { signInErrorText, type SignInResult } from "../lib/signInResult";
import { useViewer } from "../lib/viewer";
import { t, tRich } from "../i18n";
import { singleSignOnUnavailableText } from "./AuthGate";
import { ConfirmDialog } from "./ConfirmDialog";
import { CopyButton } from "./CopyButton";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { ResetButton, SettingSourceTag } from "./LiveSettings";
import { Skeleton } from "./Skeleton";

/*
 * Passkeys and single sign-on. Settings › Your account lists the
 * signed-in person's passkeys and linked provider identities; Settings ›
 * Users holds the admin's side: the sign-in policy ([auth] require), the
 * OpenID Connect provider ([auth.oidc]) and its write-only client secret.
 */

/** The most passkeys one account holds. */
const MAX_PASSKEYS = 20;

/** How a browser session signed in, for the sessions list. */
export function sessionMethodLabel(method: SignInMethod | undefined): string | null {
  switch (method) {
    case "password":
      return t("signInMethod.password");
    case "password+passkey":
      return t("signInMethod.passwordPasskey");
    case "passkey":
      return t("signInMethod.passkey");
    case "oidc":
      return t("signInMethod.oidc");
    default:
      return null;
  }
}

/** The ways an account signs in, in a few words: "Password, 2 passkeys". */
export function userMethodsSummary(user: User): string {
  const parts: string[] = [];
  if (user.has_password) parts.push(t("users.methods.password"));
  if (user.passkeys) parts.push(t("users.methods.passkeys", { count: user.passkeys }));
  if (user.identities) parts.push(t("users.methods.oidc"));
  return parts.length ? formatList(parts, { type: "unit", style: "short" }) : t("users.methods.none");
}

/** True while a password an admin set still signs in alone. */
export function inRecoveryWindow(user: Pick<User, "recovery_until">, now = Date.now()): boolean {
  if (!user.recovery_until) return false;
  const until = Date.parse(user.recovery_until);
  return !Number.isNaN(until) && until > now;
}

/** A provider's issuer as a person reads it: its host. */
function issuerHost(issuer: string): string {
  try {
    return new URL(issuer).host || issuer;
  } catch {
    return issuer;
  }
}

function currentHost(): string {
  return typeof window === "undefined" ? "" : window.location.hostname;
}

function deleted<T extends { id: string }>(list: T[] | undefined, id: string): T[] {
  return (list ?? []).filter((item) => item.id !== id);
}

/* ── Your account ───────────────────────────────────────────────────────── */

/**
 * A warning while strong sign-in is required and the account has neither a
 * passkey nor a linked identity: its password alone stops working when its
 * recovery window ends, or already has.
 */
export function StrongSignInWarning({ user }: { user: Pick<User, "recovery_until"> }): ReactNode {
  const recovery = inRecoveryWindow(user);
  return (
    <div className="account-banner">
      <Banner
        status="warning"
        title={t("account.strong.title")}
        description={
          recovery
            ? t("account.strong.recovery", { when: formatDateTime(user.recovery_until) })
            : t("account.strong.noRecovery")
        }
      />
    </div>
  );
}

/** Settings › Your account › Passkeys. */
export function MyPasskeys({
  api,
  onChanged,
}: {
  api: UseApiResult<{ passkeys: Passkey[] }>;
  onChanged: () => void;
}): ReactNode {
  const headId = "passkeys";
  const viewer = useViewer();
  const [name, setName] = useState(defaultPasskeyName);
  const [adding, setAdding] = useState(false);
  /** The passkey is added; the browser asks for it once more, for the secrets key. */
  const [confirming, setConfirming] = useState(false);
  const [addError, setAddError] = useState<string | null>(null);
  const [renaming, setRenaming] = useState<Passkey | null>(null);
  const [removing, setRemoving] = useState<Passkey | null>(null);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [removeError, setRemoveError] = useState<string | null>(null);
  const list = api.data?.passkeys ?? null;
  const support = browserPasskeySupport();
  const addressOk = viewer.signInMethods?.passkey ?? false;
  const full = (list?.length ?? 0) >= MAX_PASSKEYS;
  const canAdd = support === "ok" && addressOk && !full;

  const add = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (adding || !canAdd) return;
    const trimmed = name.trim();
    if (!trimmed) return setAddError(t("account.passkeys.error.name"));
    setAdding(true);
    setAddError(null);
    try {
      const passkey = await addPasskey(trimmed, () => setConfirming(true));
      toast.success(
        t(passkey.opens_key ? "account.passkeys.toast.addedKey" : "account.passkeys.toast.added", {
          name: passkey.name,
        }),
      );
      api.setData((current) => ({ passkeys: [...deleted(current?.passkeys, passkey.id), passkey] }));
      api.refresh();
      onChanged();
    } catch (error) {
      setAddError(passkeyErrorMessage(error));
    } finally {
      setAdding(false);
      setConfirming(false);
    }
  };

  const remove = async () => {
    if (!removing || removeBusy) return;
    setRemoveBusy(true);
    setRemoveError(null);
    try {
      await deleteMyPasskey(removing.id);
      toast.success(t("account.passkeys.toast.removed", { name: removing.name }));
      api.setData((current) => ({ passkeys: deleted(current?.passkeys, removing.id) }));
      setRemoving(null);
      api.refresh();
      onChanged();
    } catch (error) {
      // The last way to sign in, or to open the secrets key, stays: the
      // server says so in its own words.
      setRemoveError(errorMessage(error));
    } finally {
      setRemoveBusy(false);
    }
  };

  let unavailable: string | null = null;
  if (!addressOk) unavailable = t("account.passkeys.addressUnavailable", { host: currentHost() });
  else if (support === "insecure") unavailable = t("passkeys.error.insecure");
  else if (support === "unsupported") unavailable = t("account.passkeys.browserUnsupported");

  return (
    <div className="account-block" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId} tabIndex={-1}>
        {t("account.passkeys.title")}
      </h3>
      <p className="settings-toggle-hint">{t("account.passkeys.hint")}</p>
      {api.error && !list ? (
        <div className="field-inline-error" role="status">
          <span>{errorMessage(api.error)}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : list?.length ? (
        <ul className="library-list account-list">
          {list.map((passkey) => (
            <PasskeyRow
              key={passkey.id}
              passkey={passkey}
              onRename={() => setRenaming(passkey)}
              onRemove={() => {
                setRemoveError(null);
                setRemoving(passkey);
              }}
            />
          ))}
        </ul>
      ) : list ? (
        <p className="settings-toggle-hint">{t("account.passkeys.empty")}</p>
      ) : (
        <Skeleton width="50%" height={11} />
      )}
      {unavailable ? (
        <p className="account-note" role="note">
          <Icon name="info" size={13} />
          <span>{unavailable}</span>
        </p>
      ) : full ? (
        <p className="account-note" role="note">
          <Icon name="info" size={13} />
          <span>{t("account.passkeys.full", { max: MAX_PASSKEYS })}</span>
        </p>
      ) : (
        <form className="account-form field-row" onSubmit={add} noValidate>
          <TextInput
            label={t("account.passkeys.name.label")}
            description={t("account.passkeys.name.description")}
            value={name}
            onChange={(value) => {
              setName(value);
              setAddError(null);
            }}
            maxLength={80}
            isDisabled={adding}
            status={addError ? { type: "error", message: addError } : undefined}
          />
          <Button
            label={adding ? t("account.passkeys.adding") : t("account.passkeys.add")}
            variant="ghost"
            type="submit"
            icon={<Icon name="key" size={13} />}
            isLoading={adding}
            isDisabled={adding}
          />
          <p className="form-hint account-form__status account-form__below" role="status">
            {confirming ? t("account.passkeys.confirmKey") : null}
          </p>
        </form>
      )}
      {renaming ? (
        <RenamePasskeyDialog
          passkey={renaming}
          onClose={() => setRenaming(null)}
          onSaved={(saved) => {
            setRenaming(null);
            api.setData((current) => ({
              passkeys: (current?.passkeys ?? []).map((item) => (item.id === saved.id ? saved : item)),
            }));
            api.refresh();
          }}
        />
      ) : null}
      <ConfirmDialog
        open={removing !== null}
        title={t("account.passkeys.confirm.title", { name: removing?.name ?? "" })}
        description={t("account.passkeys.confirm.body")}
        confirmLabel={t("account.passkeys.remove")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={removeBusy}
        error={removeError}
        onConfirm={() => void remove()}
        onClose={() => {
          if (!removeBusy) setRemoving(null);
        }}
      />
    </div>
  );
}

function PasskeyRow({
  passkey,
  onRename,
  onRemove,
}: {
  passkey: Passkey;
  onRename: () => void;
  onRemove: () => void;
}): ReactNode {
  const elsewhere = passkey.rp_id && passkey.rp_id !== currentHost();
  return (
    <li className="library-row account-row">
      <div className="library-row__main">
        <div className="library-row__head">
          <span className="library-row__title">{passkey.name}</span>
          <span
            className="tag-chip"
            title={passkey.backed_up ? t("account.passkeys.syncedTitle") : t("account.passkeys.deviceTitle")}
          >
            {passkey.backed_up ? t("account.passkeys.synced") : t("account.passkeys.device")}
          </span>
          <span
            className="tag-chip"
            title={
              passkey.discoverable
                ? t("account.passkeys.discoverableTitle")
                : t("account.passkeys.secondStepTitle")
            }
          >
            {passkey.discoverable ? t("account.passkeys.discoverable") : t("account.passkeys.secondStep")}
          </span>
          {passkey.opens_key ? (
            <span className="tag-chip" title={t("account.passkeys.opensKeyTitle")}>
              {t("account.passkeys.opensKey")}
            </span>
          ) : null}
        </div>
        <span className="library-row__muted">
          <span title={formatDateTime(passkey.created_at)}>
            {t("account.passkeys.added", { when: formatDate(passkey.created_at, { dateStyle: "medium" }) })}
          </span>
          {" · "}
          {passkey.last_used_at ? (
            <span title={formatDateTime(passkey.last_used_at)}>
              {t("account.passkeys.used", { when: formatRelative(passkey.last_used_at) })}
            </span>
          ) : (
            t("account.passkeys.neverUsed")
          )}
          {elsewhere ? (
            <>
              {" · "}
              {tRich("account.passkeys.at", { host: <span className="mono">{passkey.rp_id}</span> })}
            </>
          ) : null}
        </span>
      </div>
      <div className="library-row__actions">
        <IconButton
          label={t("account.passkeys.renameLabel", { name: passkey.name })}
          icon={<Icon name="edit" size={13} />}
          variant="ghost"
          size="sm"
          className="plain-button task-row__action"
          onClick={onRename}
          tooltip={t("account.passkeys.rename")}
        />
        <IconButton
          label={t("account.passkeys.removeLabel", { name: passkey.name })}
          icon={<Icon name="trash" size={13} />}
          variant="destructive"
          size="sm"
          className="plain-button task-row__action task-row__action--danger"
          onClick={onRemove}
          tooltip={t("account.passkeys.remove")}
        />
      </div>
    </li>
  );
}

function RenamePasskeyDialog({
  passkey,
  onClose,
  onSaved,
}: {
  passkey: Passkey;
  onClose: () => void;
  onSaved: (passkey: Passkey) => void;
}): ReactNode {
  const formId = useId();
  const [name, setName] = useState(passkey.name);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const trimmed = name.trim();
    if (!trimmed) return setError(t("account.passkeys.error.name"));
    if (trimmed === passkey.name) return onClose();
    setBusy(true);
    setError(null);
    try {
      const saved = await renameMyPasskey(passkey.id, trimmed);
      toast.success(t("account.passkeys.toast.renamed", { name: saved.name }));
      onSaved(saved);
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
      title={t("account.passkeys.renameTitle", { name: passkey.name })}
      width={480}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : t("account.passkeys.renameSave")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy}
          />
        </>
      }
    >
      <form id={formId} onSubmit={submit} noValidate>
        <TextInput
          label={t("account.passkeys.name.label")}
          value={name}
          onChange={(value) => {
            setName(value);
            setError(null);
          }}
          maxLength={80}
          hasAutoFocus
          status={error ? { type: "error", message: error } : undefined}
        />
      </form>
    </Dialog>
  );
}

/**
 * Settings › Your account › Single sign-on: the provider identities linked
 * to this account, and linking one. result is how a link flow came back.
 */
export function MySingleSignOn({
  oidc,
  api,
  result,
  onChanged,
}: {
  oidc: NonNullable<SignInMethodsInfo["oidc"]>;
  api: UseApiResult<{ identities: SignInIdentity[] }>;
  result: SignInResult;
  onChanged: () => void;
}): ReactNode {
  const headId = "single-sign-on";
  const [linking, setLinking] = useState(false);
  const [linkError, setLinkError] = useState<string | null>(null);
  const [outcome, setOutcome] = useState<SignInResult>(result);
  const [unlinking, setUnlinking] = useState<SignInIdentity | null>(null);
  const [unlinkBusy, setUnlinkBusy] = useState(false);
  const [unlinkError, setUnlinkError] = useState<string | null>(null);
  const list = api.data?.identities ?? null;

  useEffect(() => setOutcome(result), [result]);

  const link = async () => {
    if (linking || !oidc.available) return;
    setLinking(true);
    setLinkError(null);
    setOutcome({});
    try {
      // The provider sends the browser back here with ?sso_linked=1 or
      // ?sign_in_error=; the panel reads either when it loads.
      const { url } = await linkMyOidcIdentity("/settings");
      window.location.assign(url);
    } catch (error) {
      setLinkError(errorMessage(error));
      setLinking(false);
    }
  };

  const unlink = async () => {
    if (!unlinking || unlinkBusy) return;
    setUnlinkBusy(true);
    setUnlinkError(null);
    try {
      await unlinkMyIdentity(unlinking.id);
      toast.success(t("account.sso.toast.unlinked", { label: oidc.label }));
      api.setData((current) => ({ identities: deleted(current?.identities, unlinking.id) }));
      setUnlinking(null);
      api.refresh();
      onChanged();
    } catch (error) {
      setUnlinkError(errorMessage(error));
    } finally {
      setUnlinkBusy(false);
    }
  };

  return (
    <div className="account-block" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId} tabIndex={-1}>
        {t("account.sso.title")}
      </h3>
      <p className="settings-toggle-hint">{t("account.sso.hint", { label: oidc.label })}</p>
      {outcome.linked ? (
        <div className="account-banner">
          <Banner
            status="success"
            title={t("signIn.linked")}
            isDismissable
            dismissLabel={t("common.dismiss")}
            onDismiss={() => setOutcome({})}
          />
        </div>
      ) : outcome.error ? (
        <div className="account-banner">
          <Banner
            status="error"
            title={t("account.sso.linkFailed")}
            description={signInErrorText(outcome.error)}
            isDismissable
            dismissLabel={t("common.dismiss")}
            onDismiss={() => setOutcome({})}
          />
        </div>
      ) : null}
      {api.error && !list ? (
        <div className="field-inline-error" role="status">
          <span>{errorMessage(api.error)}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : list?.length ? (
        <ul className="library-list account-list">
          {list.map((identity) => (
            <li key={identity.id} className="library-row account-row">
              <div className="library-row__main">
                <div className="library-row__head">
                  <span className="library-row__title">{identity.email || issuerHost(identity.issuer)}</span>
                  <span className="tag-chip mono" title={identity.issuer}>
                    {issuerHost(identity.issuer)}
                  </span>
                </div>
                <span className="library-row__muted">
                  <span title={formatDateTime(identity.created_at)}>
                    {t("account.sso.linked", { when: formatDate(identity.created_at, { dateStyle: "medium" }) })}
                  </span>
                  {" · "}
                  {identity.last_used_at ? (
                    <span title={formatDateTime(identity.last_used_at)}>
                      {t("account.sso.used", { when: formatRelative(identity.last_used_at) })}
                    </span>
                  ) : (
                    t("account.sso.neverUsed")
                  )}
                </span>
              </div>
              <div className="library-row__actions">
                <IconButton
                  label={t("account.sso.unlinkLabel", { email: identity.email || identity.issuer })}
                  icon={<Icon name="unlink" size={13} />}
                  variant="destructive"
                  size="sm"
                  className="plain-button task-row__action task-row__action--danger"
                  onClick={() => {
                    setUnlinkError(null);
                    setUnlinking(identity);
                  }}
                  tooltip={t("account.sso.unlink")}
                />
              </div>
            </li>
          ))}
        </ul>
      ) : list ? (
        <p className="settings-toggle-hint">{t("account.sso.empty", { label: oidc.label })}</p>
      ) : (
        <Skeleton width="50%" height={11} />
      )}
      <div className="account-block__actions">
        <Button
          label={
            linking ? t("account.sso.linking", { label: oidc.label }) : t("account.sso.link", { label: oidc.label })
          }
          variant="ghost"
          size="sm"
          icon={<Icon name="link" size={13} />}
          isLoading={linking}
          isDisabled={linking || !oidc.available}
          onClick={() => void link()}
        />
      </div>
      {!oidc.available ? (
        <p className="account-note" role="note">
          <Icon name="warning" size={13} />
          <span>{singleSignOnUnavailableText(oidc.label, oidc.reason)}</span>
        </p>
      ) : null}
      {linkError ? (
        <div className="form-error-banner" role="alert">
          {linkError}
        </div>
      ) : null}
      <ConfirmDialog
        open={unlinking !== null}
        title={t("account.sso.confirm.title", { label: oidc.label })}
        description={t("account.sso.confirm.body", { label: oidc.label })}
        confirmLabel={t("account.sso.unlink")}
        tone="danger"
        busy={unlinkBusy}
        error={unlinkError}
        onConfirm={() => void unlink()}
        onClose={() => {
          if (!unlinkBusy) setUnlinking(null);
        }}
      />
    </div>
  );
}

/* ── Sign-in methods (admin) ────────────────────────────────────────────── */

/** The OIDC form as typed: lists are words separated by spaces or commas. */
interface OidcDraft {
  issuer: string;
  client_id: string;
  label: string;
  scopes: string;
  allowed_domains: string;
  allowed_groups: string;
  groups_claim: string;
  accounts: OIDCConfig["accounts"];
  default_role: OIDCConfig["default_role"];
}

function draftOf(config: OIDCConfig): OidcDraft {
  return {
    issuer: config.issuer ?? "",
    client_id: config.client_id ?? "",
    label: config.label ?? "",
    scopes: (config.scopes ?? []).join(" "),
    allowed_domains: (config.allowed_domains ?? []).join(", "),
    allowed_groups: (config.allowed_groups ?? []).join(", "),
    groups_claim: config.groups_claim ?? "",
    accounts: config.accounts === "create" ? "create" : "link",
    default_role: config.default_role === "operator" ? "operator" : "viewer",
  };
}

function words(value: string): string[] {
  return value
    .split(/[\s,]+/)
    .map((word) => word.trim())
    .filter(Boolean);
}

function configOf(draft: OidcDraft): OIDCConfig {
  return {
    issuer: draft.issuer.trim(),
    client_id: draft.client_id.trim(),
    label: draft.label.trim(),
    scopes: words(draft.scopes),
    allowed_domains: words(draft.allowed_domains).map((domain) => domain.replace(/^@/, "").toLowerCase()),
    allowed_groups: words(draft.allowed_groups),
    groups_claim: draft.groups_claim.trim(),
    accounts: draft.accounts,
    default_role: draft.default_role,
  };
}

function sameConfig(a: OIDCConfig, b: OIDCConfig): boolean {
  return JSON.stringify(configOf(draftOf(a))) === JSON.stringify(configOf(draftOf(b)));
}

function requireName(value: SignInRequire): string {
  return value === "strong" ? t("signInSettings.require.strong") : t("signInSettings.require.any");
}

/**
 * Settings › Users › Sign-in methods: the policy, the single sign-on
 * provider and its client secret. users is the account list, to say who
 * strong sign-in would leave with only a recovery password.
 */
export function SignInMethodsSettings({ users }: { users: User[] | null }): ReactNode {
  const headId = "sign-in-methods";
  const api = useApi((signal) => getSignInSettings(signal), []);
  const { refresh, setData } = api;
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") refresh();
  });
  const data = api.data;

  return (
    <div className="account-block sign-in-settings" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId} tabIndex={-1}>
        {t("signInSettings.title")}
      </h3>
      <p className="settings-toggle-hint">{t("signInSettings.intro")}</p>
      {api.error && !data ? (
        <div className="field-inline-error" role="status">
          <span>{t("signInSettings.loadError", { error: errorMessage(api.error) })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={refresh} />
        </div>
      ) : !data ? (
        <div className="settings-rows settings-rows--loading" aria-hidden="true">
          <Skeleton width="58%" height={12} />
          <Skeleton width="76%" height={11} />
        </div>
      ) : (
        <>
          {!data.passkeys ? (
            <p className="account-note" role="note">
              <Icon name="info" size={13} />
              <span>{t("signInSettings.passkeysUnavailable", { host: currentHost() })}</span>
            </p>
          ) : null}
          <RequireField settings={data} users={users} onSettings={setData} />
          <OidcSettings settings={data} onSettings={setData} />
        </>
      )}
    </div>
  );
}

function RequireField({
  settings,
  users,
  onSettings,
}: {
  settings: SignInSettings;
  users: User[] | null;
  onSettings: (settings: SignInSettings) => void;
}): ReactNode {
  const viewer = useViewer();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<SignInRequire | "reset" | null>(null);
  const value = settings.require;
  const without = (users ?? []).filter((user) => !user.disabled_at && !user.passkeys && !user.identities);
  const youWithout = without.some((user) => user.id === viewer.user?.id);

  const save = async (next: SignInRequire | "reset") => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      if (next === "reset") {
        await resetSettings(["auth.require"]);
        onSettings(await getSignInSettings());
        toast.success(t("signInSettings.require.toast.reset"));
      } else {
        onSettings(await updateSignInSettings({ require: next }));
        toast.success(t("signInSettings.require.toast.saved", { value: requireName(next) }));
      }
      setConfirm(null);
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  // Strong sign-in, or a reset that lands on it, is asked for first.
  const ask = (next: SignInRequire | "reset") => {
    setError(null);
    const lands = next === "reset" ? value.file_value : next;
    if (lands === "strong" && value.value !== "strong") setConfirm(next);
    else void save(next);
  };

  return (
    <div className="sign-in-settings__group">
      <RadioList
        label={t("signInSettings.require.label")}
        value={value.value}
        isDisabled={busy}
        onChange={(next) => {
          const chosen: SignInRequire = next === "strong" ? "strong" : "any";
          if (chosen !== value.value) ask(chosen);
        }}
      >
        <RadioListItem
          value="any"
          align="first-line"
          label={t("signInSettings.require.any")}
          description={t("signInSettings.require.anyDescription")}
        />
        <RadioListItem
          value="strong"
          align="first-line"
          label={t("signInSettings.require.strong")}
          description={t("signInSettings.require.strongDescription")}
        />
      </RadioList>
      <div className="settings-row__stack settings-row__stack--wrap sign-in-settings__source">
        <SettingSourceTag source={value.source} updatedAt={value.updated_at} />
        {value.source === "override" ? (
          <ResetButton
            label={t("signInSettings.require.label")}
            fileValue={requireName(value.file_value)}
            disabled={busy}
            onReset={() => ask("reset")}
          />
        ) : null}
      </div>
      {error && !confirm ? (
        <div className="form-error-banner" role="alert">
          {error}
        </div>
      ) : null}
      <ConfirmDialog
        open={confirm !== null}
        title={t("signInSettings.require.confirm.title")}
        description={t("signInSettings.require.confirm.body")}
        confirmLabel={t("signInSettings.require.confirm.action")}
        busy={busy}
        error={error}
        onConfirm={() => {
          if (confirm) void save(confirm);
        }}
        onClose={() => {
          if (!busy) setConfirm(null);
        }}
      >
        {without.length ? (
          <p className="settings-toggle-hint">
            {youWithout
              ? t("signInSettings.require.confirm.you")
              : t("signInSettings.require.confirm.without", { count: without.length })}
          </p>
        ) : null}
      </ConfirmDialog>
    </div>
  );
}

function OidcSettings({
  settings,
  onSettings,
}: {
  settings: SignInSettings;
  onSettings: (settings: SignInSettings) => void;
}): ReactNode {
  const formId = useId();
  const saved = settings.oidc.value;
  const [draft, setDraft] = useState<OidcDraft>(() => draftOf(saved));
  const [busy, setBusy] = useState<"save" | "off" | "reset" | "check" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [confirmOff, setConfirmOff] = useState(false);
  const [confirmReset, setConfirmReset] = useState(false);
  const [check, setCheck] = useState<OidcCheckResult | null>(null);
  const savedKey = JSON.stringify(saved);
  const lastSaved = useRef(savedKey);

  // A save here or in another tab brings the form to what the server holds.
  useEffect(() => {
    if (lastSaved.current === savedKey) return;
    lastSaved.current = savedKey;
    setDraft(draftOf(saved));
    setCheck(null);
  }, [savedKey, saved]);

  const next = configOf(draft);
  const dirty = !sameConfig(next, saved);
  const on = Boolean(saved.issuer);
  const status = settings.oidc_status;

  const write = async (config: OIDCConfig, kind: "save" | "off") => {
    if (busy) return;
    if (kind === "save" && config.issuer && !config.client_id) {
      return setError(t("signInSettings.oidc.error.clientId"));
    }
    setBusy(kind);
    setError(null);
    try {
      onSettings(await updateSignInSettings({ oidc: config }));
      toast.success(kind === "off" ? t("signInSettings.oidc.toast.off") : t("signInSettings.oidc.toast.saved"));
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
      await resetSettings(["auth.oidc"]);
      onSettings(await getSignInSettings());
      toast.success(t("signInSettings.oidc.toast.reset"));
      setConfirmReset(false);
    } catch (resetError) {
      setError(errorMessage(resetError));
    } finally {
      setBusy(null);
    }
  };

  const runCheck = async () => {
    if (busy) return;
    setBusy("check");
    setCheck(null);
    try {
      setCheck(await checkOidcProvider());
    } catch (checkError) {
      setCheck({ ok: false, error: errorMessage(checkError) });
    } finally {
      setBusy(null);
    }
  };

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    void write(next, "save");
  };

  const set = <K extends keyof OidcDraft>(key: K) => (value: OidcDraft[K]) => {
    setDraft((current) => ({ ...current, [key]: value }));
    setError(null);
  };

  return (
    <div className="sign-in-settings__group">
      <div className="sign-in-settings__head">
        <h4 className="sign-in-settings__title">{t("signInSettings.oidc.title")}</h4>
        <span className="tag-chip" data-state={!on ? "off" : status.available ? "on" : "held"}>
          {!on
            ? t("signInSettings.oidc.state.off")
            : status.available
              ? t("signInSettings.oidc.state.on")
              : t("signInSettings.oidc.state.held")}
        </span>
        <SettingSourceTag source={settings.oidc.source} updatedAt={settings.oidc.updated_at} />
        {settings.oidc.source === "override" ? (
          <ResetButton
            label={t("signInSettings.oidc.title")}
            fileValue={
              settings.oidc.file_value.issuer
                ? issuerHost(settings.oidc.file_value.issuer)
                : t("signInSettings.oidc.state.off")
            }
            disabled={Boolean(busy)}
            onReset={() => setConfirmReset(true)}
          />
        ) : null}
      </div>
      <p className="settings-toggle-hint">{t("signInSettings.oidc.hint")}</p>
      {on && !status.available ? (
        <p className="account-note" role="note">
          <Icon name="warning" size={13} />
          <span>
            {status.reason === "secrets_locked"
              ? t("signInSettings.oidc.secretsLocked")
              : status.reason === "secret_unreadable"
                ? t("signInSettings.oidc.secretUnreadable")
                : status.reason === "network_offline"
                  ? t("error.network_offline")
                  : t("signInSettings.oidc.unavailable")}
          </span>
        </p>
      ) : null}

      <form id={formId} className="sign-in-settings__form" onSubmit={submit} noValidate>
        <VStack gap={4}>
          <TextInput
            label={t("signInSettings.oidc.issuer.label")}
            description={t("signInSettings.oidc.issuer.description")}
            value={draft.issuer}
            onChange={set("issuer")}
            placeholder="https://id.example.com"
            controlClassName="input--mono"
            autoComplete="off"
            hasSpellCheck={false}
            isDisabled={Boolean(busy)}
          />
          <div className="sign-in-settings__pair field-row">
            <TextInput
              label={t("signInSettings.oidc.clientId.label")}
              value={draft.client_id}
              onChange={set("client_id")}
              controlClassName="input--mono"
              autoComplete="off"
              hasSpellCheck={false}
              isDisabled={Boolean(busy)}
            />
            <TextInput
              label={t("signInSettings.oidc.label.label")}
              description={t("signInSettings.oidc.label.description")}
              value={draft.label}
              onChange={set("label")}
              placeholder={draft.issuer ? issuerHost(draft.issuer) : undefined}
              maxLength={40}
              isDisabled={Boolean(busy)}
            />
          </div>
          <TextInput
            label={t("signInSettings.oidc.scopes.label")}
            description={t("signInSettings.oidc.scopes.description")}
            value={draft.scopes}
            onChange={set("scopes")}
            placeholder="openid email profile"
            controlClassName="input--mono"
            autoComplete="off"
            hasSpellCheck={false}
            isDisabled={Boolean(busy)}
          />
          <TextInput
            label={t("signInSettings.oidc.domains.label")}
            description={t("signInSettings.oidc.domains.description")}
            value={draft.allowed_domains}
            onChange={set("allowed_domains")}
            placeholder="example.com"
            controlClassName="input--mono"
            autoComplete="off"
            hasSpellCheck={false}
            isDisabled={Boolean(busy)}
          />
          <div className="sign-in-settings__pair field-row">
            <TextInput
              label={t("signInSettings.oidc.groups.label")}
              description={t("signInSettings.oidc.groups.description")}
              value={draft.allowed_groups}
              onChange={set("allowed_groups")}
              controlClassName="input--mono"
              autoComplete="off"
              hasSpellCheck={false}
              isDisabled={Boolean(busy)}
            />
            <TextInput
              label={t("signInSettings.oidc.groupsClaim.label")}
              description={t("signInSettings.oidc.groupsClaim.description")}
              value={draft.groups_claim}
              onChange={set("groups_claim")}
              placeholder="groups"
              controlClassName="input--mono"
              autoComplete="off"
              hasSpellCheck={false}
              isDisabled={Boolean(busy)}
            />
          </div>
          <div className="sign-in-settings__pair field-row">
            <Selector
              label={t("signInSettings.oidc.accounts.label")}
              value={draft.accounts}
              options={[
                {
                  value: "link",
                  label: t("signInSettings.oidc.accounts.link"),
                  description: t("signInSettings.oidc.accounts.linkDescription"),
                },
                {
                  value: "create",
                  label: t("signInSettings.oidc.accounts.create"),
                  description: t("signInSettings.oidc.accounts.createDescription"),
                },
              ]}
              isDisabled={Boolean(busy)}
              onChange={(value) => set("accounts")(String(value) === "create" ? "create" : "link")}
            />
            <Selector
              label={t("signInSettings.oidc.role.label")}
              description={t("signInSettings.oidc.role.description")}
              value={draft.default_role}
              options={[
                { value: "viewer", label: t("users.role.viewer"), description: t("users.role.viewer.description") },
                {
                  value: "operator",
                  label: t("users.role.operator"),
                  description: t("users.role.operator.description"),
                },
              ]}
              isDisabled={Boolean(busy) || draft.accounts !== "create"}
              onChange={(value) => set("default_role")(String(value) === "operator" ? "operator" : "viewer")}
            />
          </div>
          <div className="sign-in-settings__redirect">
            <span className="sign-in-settings__redirect-label">{t("signInSettings.oidc.redirect.label")}</span>
            <span className="account-token">
              <code className="code-inline mono">{settings.redirect_uri}</code>
              <CopyButton value={settings.redirect_uri} label={t("signInSettings.oidc.redirect.copy")} />
            </span>
            <span className="settings-toggle-hint">{t("signInSettings.oidc.redirect.hint")}</span>
          </div>
          {error && !confirmOff && !confirmReset ? (
            <div className="form-error-banner" role="alert">
              {error}
            </div>
          ) : null}
          <div className="sign-in-settings__actions">
            <Button
              label={busy === "save" ? t("common.saving") : t("signInSettings.oidc.save")}
              variant="primary"
              size="sm"
              type="submit"
              isDisabled={Boolean(busy) || !dirty}
            />
            {dirty ? (
              <Button
                label={t("signInSettings.oidc.discard")}
                variant="ghost"
                size="sm"
                isDisabled={Boolean(busy)}
                onClick={() => {
                  setDraft(draftOf(saved));
                  setError(null);
                }}
              />
            ) : null}
            {on ? (
              <>
                <Button
                  label={busy === "check" ? t("signInSettings.oidc.checking") : t("signInSettings.oidc.check")}
                  variant="ghost"
                  size="sm"
                  isLoading={busy === "check"}
                  isDisabled={Boolean(busy) || dirty || status.reason === "network_offline"}
                  tooltip={dirty ? t("signInSettings.oidc.checkSaveFirst") : undefined}
                  onClick={() => void runCheck()}
                />
                <Button
                  label={t("signInSettings.oidc.turnOff")}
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
          {check ? (
            <p className="sign-in-settings__check" data-ok={check.ok} role="status">
              <Icon name={check.ok ? "check" : "warning"} size={13} />
              <span>
                {check.ok
                  ? tRich("signInSettings.oidc.checkOk", {
                      issuer: <span className="mono">{check.issuer ?? saved.issuer}</span>,
                      endpoint: <span className="mono">{check.authorization_endpoint ?? ""}</span>,
                    })
                  : t("signInSettings.oidc.checkFailed", { error: check.error ?? "" })}
              </span>
            </p>
          ) : null}
        </VStack>
      </form>

      <ClientSecretField settings={settings} onSettings={onSettings} />

      <ConfirmDialog
        open={confirmOff}
        title={t("signInSettings.oidc.offConfirm.title")}
        description={t("signInSettings.oidc.offConfirm.body")}
        confirmLabel={t("signInSettings.oidc.turnOff")}
        tone="danger"
        busy={busy === "off"}
        error={error}
        onConfirm={() => void write({ ...configOf(draftOf(saved)), issuer: "" }, "off")}
        onClose={() => {
          if (busy !== "off") setConfirmOff(false);
        }}
      />
      <ConfirmDialog
        open={confirmReset}
        title={t("signInSettings.oidc.resetConfirm.title")}
        description={t("signInSettings.oidc.resetConfirm.body")}
        confirmLabel={t("signInSettings.oidc.resetConfirm.action")}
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

/** The provider's client secret: write-only, set, replaced or removed. */
function ClientSecretField({
  settings,
  onSettings,
}: {
  settings: SignInSettings;
  onSettings: (settings: SignInSettings) => void;
}): ReactNode {
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [confirmRemove, setConfirmRemove] = useState(false);
  const secret = settings.client_secret;

  const save = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!value.trim()) return setError(t("signInSettings.secret.error.empty"));
    setBusy(true);
    setError(null);
    try {
      onSettings(await setOidcClientSecret(value));
      setValue("");
      toast.success(t("signInSettings.secret.toast.saved"));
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
      onSettings(await deleteOidcClientSecret());
      toast.success(t("signInSettings.secret.toast.removed"));
      setConfirmRemove(false);
    } catch (removeError) {
      setError(errorMessage(removeError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="sign-in-settings__secret">
      <div className="sign-in-settings__head">
        <h4 className="sign-in-settings__title">{t("signInSettings.secret.title")}</h4>
        <span className={secret.set ? "tag-chip tag-chip--accent" : "tag-chip"}>
          {secret.set ? <Icon name="key" size={11} /> : null}
          {secret.set ? t("signInSettings.secret.set") : t("signInSettings.secret.notSet")}
        </span>
        {secret.set && secret.updated_at ? (
          <span className="library-row__muted" title={formatDateTime(secret.updated_at)}>
            {t("signInSettings.secret.updated", { when: formatRelative(secret.updated_at) })}
          </span>
        ) : null}
        {secret.set ? (
          <PlainButton
            className="link-button"
            isDisabled={busy}
            onClick={() => {
              setError(null);
              setConfirmRemove(true);
            }}
          >
            {t("signInSettings.secret.remove")}
          </PlainButton>
        ) : null}
      </div>
      <p className="settings-toggle-hint">
        {secret.set ? t("signInSettings.secret.hintSet") : t("signInSettings.secret.hintPublic")}
      </p>
      {secret.locked ? (
        <p className="account-note" role="note">
          <Icon name="warning" size={13} />
          <span>{t("signInSettings.secret.locked")}</span>
        </p>
      ) : null}
      <form className="account-form field-row" onSubmit={save} noValidate>
        <TextInput
          type="password"
          label={secret.set ? t("signInSettings.secret.replaceLabel") : t("signInSettings.secret.label")}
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
          label={busy && !confirmRemove ? t("common.saving") : secret.set ? t("signInSettings.secret.replace") : t("signInSettings.secret.save")}
          variant="ghost"
          type="submit"
          isDisabled={busy}
        />
      </form>
      <ConfirmDialog
        open={confirmRemove}
        title={t("signInSettings.secret.confirm.title")}
        description={t("signInSettings.secret.confirm.body")}
        confirmLabel={t("signInSettings.secret.remove")}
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
