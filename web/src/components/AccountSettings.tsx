import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { useEffect, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import {
  changeMyPassword,
  createMyToken,
  createUser,
  deleteMySecret,
  deleteUser,
  endMyOtherSessions,
  endMySession,
  errorMessage,
  getMe,
  listMyIdentities,
  listMyPasskeys,
  listMySecrets,
  listMySessions,
  listMyTokens,
  listUsers,
  revokeMyToken,
  updateMe,
  updateUser,
  userName,
  type CreatedUserToken,
  type ProjectGrant,
  type Secret,
  type User,
  type UserRole,
  type UserSession,
  type UserToken,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { browserTimeZone, formatDateTime, formatRelative } from "../lib/format";
import { knownTimeZones, validTimeZone } from "../lib/quietHours";
import { TIME_ZONE_SECTION } from "../lib/timeZone";
import { useNavigate } from "../lib/router";
import { useServerEvents } from "../lib/serverEvents";
import { clearSignInResult, pendingSignInResult, signInErrorText } from "../lib/signInResult";
import { useProject } from "../lib/project";
import { capGrants } from "../lib/projectAccess";
import { canOperate, useViewer } from "../lib/viewer";
import { t } from "../i18n";
import { ConfirmDialog } from "./ConfirmDialog";
import { CopyButton } from "./CopyButton";
import { SecretDialog, SecretRow, ShareSummary } from "./Credentials";
import { Dialog } from "./Dialog";
import { EmptyState } from "./EmptyState";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { ProjectAccessField, projectAccessSummary } from "./ProjectAccessField";
import { Skeleton } from "./Skeleton";
import {
  inRecoveryWindow,
  MyPasskeys,
  MySingleSignOn,
  sessionMethodLabel,
  SignInMethodsSettings,
  StrongSignInWarning,
  userMethodsSummary,
} from "./SignInMethods";

/*
 * User accounts in Settings: "Your account" for whoever signed in
 * with one (name, password, devices, personal API tokens, and for an
 * operator or admin their personal secrets), and "Users" for
 * an admin. Without accounts, Users offers to create the first admin, which
 * switches sign-in on for everyone.
 */

/** The shortest password the server accepts. */
const MIN_PASSWORD = 10;

export function roleLabel(role: UserRole): string {
  switch (role) {
    case "admin":
      return t("users.role.admin");
    case "operator":
      return t("users.role.operator");
    case "viewer":
      return t("users.role.viewer");
  }
}

export function roleDescription(role: UserRole): string {
  switch (role) {
    case "admin":
      return t("users.role.admin.description");
    case "operator":
      return t("users.role.operator.description");
    case "viewer":
      return t("users.role.viewer.description");
  }
}

function roleOptions() {
  return (["admin", "operator", "viewer"] as const).map((role) => ({
    value: role,
    label: roleLabel(role),
    description: roleDescription(role),
  }));
}

/** Checks a new password and its repeat; returns the error to show. */
function passwordProblem(password: string, again: string): string | null {
  if ([...password].length < MIN_PASSWORD) return t("users.error.passwordShort", { min: MIN_PASSWORD });
  if (password !== again) return t("users.error.passwordMismatch");
  return null;
}

function PanelHead({ id, title, tag, action }: { id: string; title: string; tag?: string; action?: ReactNode }): ReactNode {
  return (
    <div className="settings-panel__head connections-panel__head">
      <h2 className="settings-panel__title" id={id} tabIndex={-1}>
        {title}
      </h2>
      {tag ? <span className="settings-panel__tag">{tag}</span> : null}
      {action ? <span className="connections-panel__action">{action}</span> : null}
    </div>
  );
}

/* ── Your account ───────────────────────────────────────────────────────── */

export function YourAccountPanel({ sectionId }: { sectionId: string }): ReactNode {
  const titleId = useId();
  const viewer = useViewer();
  const navigate = useNavigate();
  const { projects } = useProject();
  const projectNames = new Map(projects.map((p) => [p.id, p.name]));
  const [name, setName] = useState(viewer.user?.display_name ?? "");
  const [nameBusy, setNameBusy] = useState(false);
  const [nameError, setNameError] = useState<string | null>(null);

  // Sign-in methods: GET /api/me carries the recovery window, the
  // lists say what the account holds. Older servers have none of it.
  const methods = viewer.signInMethods;
  const oidc = methods?.oidc ?? null;
  const me = useApi((signal) => getMe(signal), []);
  const passkeys = useApi((signal) => listMyPasskeys(signal), [Boolean(methods)], { enabled: Boolean(methods) });
  const identities = useApi((signal) => listMyIdentities(signal), [Boolean(oidc)], { enabled: Boolean(oidc) });
  const { refresh: refreshMe } = me;
  const { refresh: refreshPasskeys } = passkeys;
  const { refresh: refreshIdentities } = identities;
  useServerEvents((event) => {
    if (event.type === "users.updated" || event.type === "resync") {
      refreshMe();
      if (methods) refreshPasskeys();
      if (oidc) refreshIdentities();
    }
  });

  // A link flow comes back to /settings with ?sso_linked=1 or
  // ?sign_in_error= (main.tsx took them from the address bar): say it in
  // the single sign-on section and land there.
  const [ssoResult] = useState(pendingSignInResult);
  const handled = useRef(false);
  useEffect(() => {
    if (handled.current || (!ssoResult.error && !ssoResult.linked)) return;
    handled.current = true;
    clearSignInResult();
    if (oidc) navigate("/settings#single-sign-on", { replace: true });
    else if (ssoResult.error) toast.error(signInErrorText(ssoResult.error));
    else toast.success(t("signIn.linked"));
  }, [ssoResult, oidc, navigate]);

  const user = me.data ?? viewer.user;
  if (!user) return null;
  const strongWarning =
    viewer.signInRequire === "strong" &&
    passkeys.data !== null &&
    passkeys.data.passkeys.length === 0 &&
    (!oidc || (identities.data !== null && identities.data.identities.length === 0));
  const methodsChanged = () => {
    refreshMe();
    viewer.refresh();
  };

  const saveName = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (nameBusy) return;
    setNameBusy(true);
    setNameError(null);
    try {
      me.setData(await updateMe({ display_name: name.trim() }));
      toast.success(t("account.toast.renamed"));
      viewer.refresh();
    } catch (error) {
      setNameError(errorMessage(error));
    } finally {
      setNameBusy(false);
    }
  };

  return (
    <section className="settings-panel" id={sectionId} aria-labelledby={titleId}>
      <PanelHead
        id={titleId}
        title={t("account.title")}
        tag={roleLabel(user.role)}
        action={
          viewer.signOut ? (
            <Button label={t("account.signOut")} variant="ghost" size="sm" onClick={viewer.signOut} />
          ) : undefined
        }
      />
      {strongWarning ? <StrongSignInWarning user={user} /> : null}
      <dl className="settings-rows">
        <div className="settings-row">
          <dt>{t("account.username")}</dt>
          <dd className="mono">{user.username}</dd>
        </div>
        {user.email ? (
          <div className="settings-row">
            <dt>{t("account.email")}</dt>
            <dd className="mono">{user.email}</dd>
          </div>
        ) : null}
        <div className="settings-row">
          <dt>{t("account.role")}</dt>
          <dd>{roleDescription(user.role)}</dd>
        </div>
        {viewer.limited ? (
          <div className="settings-row">
            <dt>{t("account.projects")}</dt>
            <dd>{projectAccessSummary(user.all_projects, user.projects, projectNames)}</dd>
          </div>
        ) : null}
      </dl>

      <form className="account-form field-row" onSubmit={saveName} noValidate>
        <TextInput
          label={t("account.displayName.label")}
          description={t("account.displayName.description")}
          value={name}
          onChange={(value) => {
            setName(value);
            setNameError(null);
          }}
          maxLength={80}
          placeholder={user.username}
          status={nameError ? { type: "error", message: nameError } : undefined}
        />
        <Button
          label={nameBusy ? t("common.saving") : t("account.displayName.save")}
          variant="ghost"
          type="submit"
          isDisabled={nameBusy || name.trim() === user.display_name}
        />
      </form>

      <MyTimeZone user={user} onSaved={(next) => { me.setData(next); viewer.refresh(); }} />

      {user.has_password ? (
        <ChangePassword strong={viewer.signInRequire === "strong"} recovery={inRecoveryWindow(user) ? user.recovery_until : undefined} />
      ) : (
        <NoPassword />
      )}
      {methods ? <MyPasskeys api={passkeys} onChanged={methodsChanged} /> : null}
      {oidc ? <MySingleSignOn oidc={oidc} api={identities} result={ssoResult} onChanged={methodsChanged} /> : null}
      <MySessions />
      <MyTokens />
      {canOperate(user.role) ? <MySecrets /> : null}
    </section>
  );
}

/**
 * The person's own timezone: Agent Work sources count their days and
 * Insights its weeks in it. Empty follows this browser's zone.
 */
function MyTimeZone({ user, onSaved }: { user: User; onSaved: (next: User) => void }): ReactNode {
  const listId = useId();
  const saved = user.timezone ?? "";
  const browser = browserTimeZone();
  const zones = useMemo(knownTimeZones, []);
  const [zone, setZone] = useState(saved);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const save = async (next: string) => {
    if (busy) return;
    if (next && !validTimeZone(next)) return setError(t("account.timeZone.error.unknown", { zone: next }));
    setBusy(true);
    setError(null);
    try {
      const updated = await updateMe({ timezone: next });
      setZone(updated.timezone ?? "");
      onSaved(updated);
      toast.success(updated.timezone ? t("account.timeZone.toast.set", { zone: updated.timezone }) : t("account.timeZone.toast.browser"));
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="account-block" aria-labelledby={TIME_ZONE_SECTION}>
      <h3 className="settings-subhead" id={TIME_ZONE_SECTION} tabIndex={-1}>
        {t("account.timeZone.title")}
      </h3>
      <p className="settings-toggle-hint">
        {saved
          ? t("account.timeZone.own", { zone: saved })
          : t("account.timeZone.browser", { zone: browser || "UTC" })}
      </p>
      <form
        className="account-form field-row"
        onSubmit={(event) => {
          event.preventDefault();
          void save(zone.trim());
        }}
        noValidate
      >
        <TextInput
          label={t("account.timeZone.label")}
          description={t("account.timeZone.description")}
          list={listId}
          controlClassName="input--mono"
          value={zone}
          onChange={(value) => {
            setZone(value);
            setError(null);
          }}
          placeholder={t("account.timeZone.placeholder", { zone: browser || "UTC" })}
          autoComplete="off"
          hasSpellCheck={false}
          isDisabled={busy}
          status={error ? { type: "error", message: error } : undefined}
        />
        <datalist id={listId}>
          {zones.map((name) => (
            <option key={name} value={name} />
          ))}
        </datalist>
        <Button
          label={busy ? t("common.saving") : t("account.timeZone.save")}
          variant="ghost"
          type="submit"
          isDisabled={busy || zone.trim() === saved}
        />
        {saved ? (
          <Button
            label={t("account.timeZone.followBrowser")}
            variant="ghost"
            isDisabled={busy}
            onClick={() => void save("")}
          />
        ) : null}
      </form>
    </div>
  );
}

/** An account single sign-on made has no password until an admin sets one. */
function NoPassword(): ReactNode {
  const headId = useId();
  return (
    <div className="account-block" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId}>
        {t("account.password.title")}
      </h3>
      <p className="settings-toggle-hint">{t("account.password.none")}</p>
    </div>
  );
}

function ChangePassword({ strong, recovery }: { strong: boolean; recovery?: string }): ReactNode {
  const headId = useId();
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const [again, setAgain] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const problem = !current ? t("account.password.error.current") : passwordProblem(next, again);
    if (problem) return setError(problem);
    setBusy(true);
    setError(null);
    try {
      await changeMyPassword(current, next);
      toast.success(t("account.password.toast"));
      setCurrent("");
      setNext("");
      setAgain("");
    } catch (changeError) {
      setError(errorMessage(changeError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="account-block" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId}>
        {t("account.password.title")}
      </h3>
      <p className="settings-toggle-hint">{t("account.password.hint")}</p>
      {strong ? (
        <p className="settings-toggle-hint">
          {recovery
            ? t("account.password.strongRecovery", { when: formatDateTime(recovery) })
            : t("account.password.strong")}
        </p>
      ) : null}
      <form className="account-form account-form--stack" onSubmit={submit} noValidate>
        <TextInput
          type="password"
          label={t("account.password.current")}
          value={current}
          onChange={(value) => {
            setCurrent(value);
            setError(null);
          }}
          autoComplete="current-password"
        />
        <TextInput
          type="password"
          label={t("account.password.new")}
          description={t("account.password.newDescription", { min: MIN_PASSWORD })}
          value={next}
          onChange={(value) => {
            setNext(value);
            setError(null);
          }}
          autoComplete="new-password"
        />
        <TextInput
          type="password"
          label={t("account.password.again")}
          value={again}
          onChange={(value) => {
            setAgain(value);
            setError(null);
          }}
          autoComplete="new-password"
        />
        {error ? (
          <div className="form-error-banner" role="alert">
            {error}
          </div>
        ) : null}
        <div>
          <Button
            label={busy ? t("common.saving") : t("account.password.submit")}
            variant="ghost"
            size="sm"
            type="submit"
            isDisabled={busy}
          />
        </div>
      </form>
    </div>
  );
}

function MySessions(): ReactNode {
  const headId = useId();
  const sessions = useApi((signal) => listMySessions(signal), []);
  const [busy, setBusy] = useState(false);
  const list = sessions.data?.sessions ?? null;
  const others = list?.filter((s) => !s.current).length ?? 0;

  const end = async (session: UserSession) => {
    try {
      await endMySession(session.id);
      toast.success(t("account.sessions.toast.ended"));
      sessions.refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };
  const endOthers = async () => {
    if (busy) return;
    setBusy(true);
    try {
      const { ended } = await endMyOtherSessions();
      toast.success(t("account.sessions.toast.endedOthers", { count: ended }));
      sessions.refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="account-block" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId}>
        {t("account.sessions.title")}
      </h3>
      {sessions.error && !list ? (
        <p className="settings-toggle-hint" role="status">
          {errorMessage(sessions.error)}
        </p>
      ) : !list ? (
        <Skeleton width="60%" height={11} />
      ) : (
        <ul className="library-list account-list">
          {list.map((session) => (
            <li key={session.id} className="library-row account-row">
              <div className="library-row__main">
                <div className="library-row__head">
                  <span className="library-row__title">{session.user_agent || t("account.sessions.unknownDevice")}</span>
                  {session.current ? <span className="tag-chip">{t("account.sessions.current")}</span> : null}
                  {sessionMethodLabel(session.method) ? (
                    <span className="tag-chip" title={t("account.sessions.methodTitle")}>
                      {sessionMethodLabel(session.method)}
                    </span>
                  ) : null}
                </div>
                <span className="library-row__muted" title={formatDateTime(session.last_seen_at)}>
                  {t("account.sessions.seen", {
                    when: formatRelative(session.last_seen_at),
                    since: formatRelative(session.created_at),
                  })}
                </span>
              </div>
              {!session.current ? (
                <div className="library-row__actions">
                  <Button label={t("account.sessions.end")} variant="ghost" size="sm" onClick={() => void end(session)} />
                </div>
              ) : null}
            </li>
          ))}
        </ul>
      )}
      {others > 0 ? (
        <div className="account-block__actions">
          <Button
            label={busy ? t("confirmDialog.working") : t("account.sessions.endOthers")}
            variant="ghost"
            size="sm"
            isDisabled={busy}
            onClick={() => void endOthers()}
          />
        </div>
      ) : null}
    </div>
  );
}

function tokenExpiryOptions() {
  return [
    { value: "0", label: t("account.tokens.expiry.never") },
    { value: "30", label: t("account.tokens.expiry.days", { count: 30 }) },
    { value: "90", label: t("account.tokens.expiry.days", { count: 90 }) },
    { value: "365", label: t("account.tokens.expiry.days", { count: 365 }) },
  ];
}

function MyTokens(): ReactNode {
  const headId = useId();
  const tokens = useApi((signal) => listMyTokens(signal), []);
  const [name, setName] = useState("");
  const [expiry, setExpiry] = useState("90");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [created, setCreated] = useState<CreatedUserToken | null>(null);
  const [revoking, setRevoking] = useState<UserToken | null>(null);
  const [revokeBusy, setRevokeBusy] = useState(false);
  const [revokeError, setRevokeError] = useState<string | null>(null);
  const list = tokens.data?.tokens ?? null;

  const create = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!name.trim()) return setError(t("account.tokens.error.name"));
    setBusy(true);
    setError(null);
    try {
      const token = await createMyToken({ name: name.trim(), expires_in_days: Number(expiry) });
      setCreated(token);
      setName("");
      tokens.refresh();
    } catch (createError) {
      setError(errorMessage(createError));
    } finally {
      setBusy(false);
    }
  };

  const revoke = async () => {
    if (!revoking || revokeBusy) return;
    setRevokeBusy(true);
    setRevokeError(null);
    try {
      await revokeMyToken(revoking.id);
      toast.success(t("account.tokens.toast.revoked", { name: revoking.name }));
      setRevoking(null);
      tokens.refresh();
    } catch (error) {
      setRevokeError(errorMessage(error));
    } finally {
      setRevokeBusy(false);
    }
  };

  return (
    <div className="account-block" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId}>
        {t("account.tokens.title")}
      </h3>
      <p className="settings-toggle-hint">{t("account.tokens.hint")}</p>
      {created ? (
        <div className="callout account-token-callout" role="status">
          <Icon name="key" size={14} />
          <div className="callout__body">
            <p className="callout__title">{t("account.tokens.created.title", { name: created.name })}</p>
            <p className="callout__text">{t("account.tokens.created.body")}</p>
            <p className="account-token">
              <code className="code-inline mono">{created.token}</code>
              <CopyButton value={created.token} />
            </p>
            <PlainButton label={t("account.tokens.created.dismiss")} className="link-button" onClick={() => setCreated(null)} />
          </div>
        </div>
      ) : null}
      {list?.length ? (
        <ul className="library-list account-list">
          {list.map((token) => (
            <li key={token.id} className="library-row account-row">
              <div className="library-row__main">
                <div className="library-row__head">
                  <span className="library-row__title">{token.name}</span>
                  <span className="tag-chip mono">{token.prefix}…</span>
                </div>
                <span className="library-row__muted">
                  {token.last_used_at
                    ? t("account.tokens.used", { when: formatRelative(token.last_used_at) })
                    : t("account.tokens.neverUsed")}
                  {" · "}
                  {token.expires_at
                    ? t("account.tokens.expires", { when: formatDateTime(token.expires_at) })
                    : t("account.tokens.noExpiry")}
                </span>
              </div>
              <div className="library-row__actions">
                <IconButton
                  label={t("account.tokens.revokeLabel", { name: token.name })}
                  icon={<Icon name="trash" size={13} />}
                  variant="destructive"
                  size="sm"
                  className="plain-button task-row__action task-row__action--danger"
                  onClick={() => {
                    setRevokeError(null);
                    setRevoking(token);
                  }}
                  tooltip={t("account.tokens.revoke")}
                />
              </div>
            </li>
          ))}
        </ul>
      ) : list ? (
        <p className="settings-toggle-hint">{t("account.tokens.empty")}</p>
      ) : (
        <Skeleton width="50%" height={11} />
      )}
      <form className="account-form field-row" onSubmit={create} noValidate>
        <TextInput
          label={t("account.tokens.name.label")}
          value={name}
          onChange={(value) => {
            setName(value);
            setError(null);
          }}
          maxLength={80}
          placeholder={t("account.tokens.name.placeholder")}
          status={error ? { type: "error", message: error } : undefined}
        />
        <Selector
          label={t("account.tokens.expiry.label")}
          value={expiry}
          options={tokenExpiryOptions()}
          onChange={(value) => setExpiry(String(value))}
        />
        <Button
          label={busy ? t("common.saving") : t("account.tokens.create")}
          variant="ghost"
          type="submit"
          isDisabled={busy}
        />
      </form>
      <ConfirmDialog
        open={revoking !== null}
        title={t("account.tokens.confirm.title", { name: revoking?.name ?? "" })}
        description={t("account.tokens.confirm.body")}
        confirmLabel={t("account.tokens.revoke")}
        tone="danger"
        busy={revokeBusy}
        error={revokeError}
        onConfirm={() => void revoke()}
        onClose={() => setRevoking(null)}
      />
    </div>
  );
}

/**
 * The signed-in person's personal secrets: values only their own
 * tasks read, in every project or the ones they pick, used there instead of
 * a project or shared secret of the same name. Nobody else lists them, an
 * admin included; values are write-only like every secret's.
 */
function MySecrets(): ReactNode {
  const headId = useId();
  const secrets = useApi((signal) => listMySecrets(signal), []);
  const [editing, setEditing] = useState<Secret | null | undefined>(undefined);
  const [deleting, setDeleting] = useState<Secret | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const list = secrets.data?.secrets ?? null;

  useServerEvents((event) => {
    if (event.type === "secret.updated" || event.type === "resync") secrets.refresh();
  });

  const remove = async () => {
    if (!deleting || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteMySecret(deleting.id);
      toast.success(t("credentials.toast.secretDeleted", { name: deleting.name }));
      setDeleting(null);
      secrets.refresh();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <div className="account-block" aria-labelledby={headId}>
      <h3 className="settings-subhead" id={headId}>
        {t("account.secrets.title")}
      </h3>
      <p className="settings-toggle-hint">{t("account.secrets.hint")}</p>
      {secrets.error && !list ? (
        <p className="settings-toggle-hint" role="status">
          <ErrorText error={secrets.error} />
        </p>
      ) : list?.length ? (
        <ul className="library-list account-list">
          {list.map((secret) => (
            <SecretRow
              key={secret.id}
              secret={secret}
              editable
              note={
                <ShareSummary
                  scope={secret.scope}
                  projects={secret.projects}
                  label={t("shareField.personal.label")}
                />
              }
              onEdit={() => setEditing(secret)}
              onDelete={() => {
                setDeleteError(null);
                setDeleting(secret);
              }}
            />
          ))}
        </ul>
      ) : list ? (
        <p className="settings-toggle-hint">{t("account.secrets.empty")}</p>
      ) : (
        <Skeleton width="50%" height={11} />
      )}
      <div className="account-block__actions">
        <Button
          label={t("credentials.secret.new")}
          variant="ghost"
          size="sm"
          icon={<Icon name="plus" size={13} />}
          onClick={() => setEditing(null)}
        />
      </div>
      {editing !== undefined ? (
        <SecretDialog
          secret={editing}
          personal
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            secrets.refresh();
          }}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        title={
          deleting
            ? t("credentials.secret.deleteTitle", { name: deleting.name })
            : t("credentials.secret.deleteAction")
        }
        description={t("account.secrets.confirm.body")}
        confirmLabel={t("credentials.secret.deleteAction")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void remove()}
        onClose={() => {
          if (!deleteBusy) setDeleting(null);
        }}
      />
    </div>
  );
}

/* ── Users (admin) ──────────────────────────────────────────────────────── */

export function UsersPanel({ sectionId }: { sectionId: string }): ReactNode {
  const titleId = useId();
  const viewer = useViewer();
  const users = useApi((signal) => listUsers(signal), [viewer.accounts]);
  const [editing, setEditing] = useState<User | null | undefined>(undefined);
  const [deleting, setDeleting] = useState<User | null>(null);
  const [busy, setBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  useServerEvents((event) => {
    if (event.type === "users.updated" || event.type === "resync") users.refresh();
  });

  const list = users.data?.users ?? null;
  const { projects } = useProject();
  const projectNames = new Map(projects.map((p) => [p.id, p.name]));

  const confirmDelete = async () => {
    if (!deleting || busy) return;
    setBusy(true);
    setDeleteError(null);
    try {
      await deleteUser(deleting.id);
      toast.success(t("users.toast.deleted", { name: userName(deleting) }));
      setDeleting(null);
      users.refresh();
      if (deleting.id === viewer.user?.id) viewer.refresh();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  if (!viewer.accounts) {
    return (
      <section className="settings-panel" id={sectionId} aria-labelledby={titleId}>
        <PanelHead id={titleId} title={t("users.title")} tag={t("users.tagOff")} />
        <p className="connections-panel__line">{t("users.off.intro")}</p>
        <FirstAdminForm onCreated={viewer.refresh} />
      </section>
    );
  }

  const addButton = (
    <Button
      label={t("users.add")}
      variant="primary"
      size="sm"
      icon={<Icon name="plus" size={13} />}
      onClick={() => setEditing(null)}
    />
  );

  return (
    <section className="settings-panel connections-panel" id={sectionId} aria-labelledby={titleId}>
      <PanelHead id={titleId} title={t("users.title")} tag={t("users.tagOn", { count: list?.length ?? 0 })} action={addButton} />
      <p className="connections-panel__line">{t("users.intro")}</p>
      {users.error && !list ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span>{t("users.error.load", { error: errorMessage(users.error) })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={users.refresh} />
        </div>
      ) : null}
      {!list && users.loading ? <Skeleton width="100%" height={56} /> : null}
      {list?.length ? (
        <ul className="library-list connections-list">
          {list.map((user) => (
            <li key={user.id} className="library-row account-row" data-disabled={Boolean(user.disabled_at)}>
              <div className="library-row__main">
                <div className="library-row__head">
                  <h3 className="library-row__title">{userName(user)}</h3>
                  <span className="library-row__muted mono">@{user.username}</span>
                  <span className="tag-chip" data-role={user.role}>
                    {roleLabel(user.role)}
                  </span>
                  {user.disabled_at ? <span className="tag-chip">{t("users.row.disabled")}</span> : null}
                  {user.id === viewer.user?.id ? <span className="tag-chip">{t("users.row.you")}</span> : null}
                  {inRecoveryWindow(user) ? (
                    <span className="tag-chip" title={t("users.row.recoveryTitle")}>
                      {t("users.row.recovery", { when: formatDateTime(user.recovery_until) })}
                    </span>
                  ) : null}
                </div>
                <span className="library-row__muted">
                  {user.email ? (
                    <>
                      <span className="mono">{user.email}</span>
                      {" · "}
                    </>
                  ) : null}
                  {userMethodsSummary(user)}
                  {" · "}
                  {user.last_seen_at
                    ? t("users.row.seen", { when: formatRelative(user.last_seen_at) })
                    : t("users.row.neverSeen")}
                </span>
                {user.role !== "admin" && user.all_projects === false ? (
                  <span className="library-row__muted">
                    {t("users.row.projects", {
                      list: projectAccessSummary(user.all_projects, user.projects, projectNames),
                    })}
                  </span>
                ) : null}
              </div>
              <div className="library-row__actions">
                <IconButton
                  label={t("users.row.editLabel", { name: userName(user) })}
                  icon={<Icon name="edit" size={13} />}
                  variant="ghost"
                  size="sm"
                  className="plain-button task-row__action"
                  onClick={() => setEditing(user)}
                  tooltip={t("users.row.edit")}
                />
                <IconButton
                  label={t("users.row.deleteLabel", { name: userName(user) })}
                  icon={<Icon name="trash" size={13} />}
                  variant="destructive"
                  size="sm"
                  className="plain-button task-row__action task-row__action--danger"
                  onClick={() => {
                    setDeleteError(null);
                    setDeleting(user);
                  }}
                  tooltip={t("users.row.delete")}
                />
              </div>
            </li>
          ))}
        </ul>
      ) : list ? (
        <EmptyState title={t("users.empty.title")} body={t("users.empty.body")} action={addButton} />
      ) : null}
      {list ? <SignInMethodsSettings users={list} /> : null}
      {editing !== undefined ? (
        <UserDialog
          user={editing}
          onClose={() => setEditing(undefined)}
          onSaved={(saved) => {
            setEditing(undefined);
            users.refresh();
            if (saved.id === viewer.user?.id) viewer.refresh();
          }}
        />
      ) : null}
      <ConfirmDialog
        open={deleting !== null}
        title={t("users.confirm.title", { name: deleting ? userName(deleting) : "" })}
        description={t("users.confirm.body")}
        confirmLabel={t("users.row.delete")}
        tone="danger"
        busy={busy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => setDeleting(null)}
      />
    </section>
  );
}

function FirstAdminForm({ onCreated }: { onCreated: () => void }): ReactNode {
  const [username, setUsername] = useState("");
  const [display, setDisplay] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [again, setAgain] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!username.trim()) return setError(t("users.error.username"));
    const problem = passwordProblem(password, again);
    if (problem) return setError(problem);
    setBusy(true);
    setError(null);
    try {
      const user = await createUser({
        username: username.trim(),
        display_name: display.trim(),
        ...(email.trim() ? { email: email.trim() } : {}),
        role: "admin",
        password,
      });
      toast.success(t("users.toast.firstAdmin", { name: userName(user) }));
      onCreated();
    } catch (createError) {
      setError(errorMessage(createError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="account-form account-form--stack" onSubmit={submit} noValidate>
      <h3 className="settings-subhead">{t("users.off.formTitle")}</h3>
      <TextInput
        label={t("users.field.username.label")}
        description={t("users.field.username.description")}
        value={username}
        onChange={(value) => {
          setUsername(value);
          setError(null);
        }}
        maxLength={40}
        autoComplete="username"
        hasSpellCheck={false}
        controlClassName="input--mono"
      />
      <TextInput
        label={t("users.field.displayName.label")}
        value={display}
        onChange={setDisplay}
        maxLength={80}
      />
      <TextInput
        type="email"
        label={t("users.field.email.label")}
        description={t("users.field.email.description")}
        value={email}
        onChange={(value) => {
          setEmail(value);
          setError(null);
        }}
        maxLength={254}
        autoComplete="email"
        hasSpellCheck={false}
      />
      <TextInput
        type="password"
        label={t("users.field.password.label")}
        description={t("users.field.password.description", { min: MIN_PASSWORD })}
        value={password}
        onChange={(value) => {
          setPassword(value);
          setError(null);
        }}
        autoComplete="new-password"
      />
      <TextInput
        type="password"
        label={t("account.password.again")}
        value={again}
        onChange={(value) => {
          setAgain(value);
          setError(null);
        }}
        autoComplete="new-password"
      />
      <p className="settings-toggle-hint">{t("users.off.warning")}</p>
      <p className="settings-toggle-hint">{t("users.off.secretsKey")}</p>
      {error ? (
        <div className="form-error-banner" role="alert">
          {error}
        </div>
      ) : null}
      <div>
        <Button
          label={busy ? t("common.saving") : t("users.off.submit")}
          variant="primary"
          size="sm"
          type="submit"
          isDisabled={busy}
        />
      </div>
    </form>
  );
}

function UserDialog({
  user,
  onClose,
  onSaved,
}: {
  user: User | null;
  onClose: () => void;
  onSaved: (user: User) => void;
}): ReactNode {
  const formId = useId();
  const [username, setUsername] = useState(user?.username ?? "");
  const [display, setDisplay] = useState(user?.display_name ?? "");
  const [email, setEmail] = useState(user?.email ?? "");
  const [role, setRole] = useState<UserRole>(user?.role ?? "operator");
  const [allProjects, setAllProjects] = useState(user?.all_projects !== false);
  const [grants, setGrants] = useState<ProjectGrant[]>(user?.projects ?? []);
  const [disabled, setDisabled] = useState(Boolean(user?.disabled_at));
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!user && !username.trim()) return setError(t("users.error.username"));
    // A new account may have no password: it signs in through single sign-on.
    if (password && [...password].length < MIN_PASSWORD) {
      return setError(t("users.error.passwordShort", { min: MIN_PASSWORD }));
    }
    const limited = role !== "admin" && !allProjects;
    if (limited && !grants.length) return setError(t("projectAccess.pickOne"));
    // An admin always has every project: the server gives it on promotion.
    const access =
      role === "admin" ? {} : limited ? { all_projects: false, projects: grants } : { all_projects: true };
    setBusy(true);
    setError(null);
    try {
      const saved = user
        ? await updateUser(user.id, {
            display_name: display.trim(),
            ...(email.trim() !== (user.email ?? "") ? { email: email.trim() } : {}),
            role,
            disabled,
            ...access,
            ...(password ? { password } : {}),
          })
        : await createUser({
            username: username.trim(),
            display_name: display.trim(),
            ...(email.trim() ? { email: email.trim() } : {}),
            role,
            ...(password ? { password } : {}),
            ...access,
          });
      toast.success(user ? t("users.toast.updated", { name: userName(saved) }) : t("users.toast.added", { name: userName(saved) }));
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
      title={user ? t("users.dialog.titleEdit", { name: userName(user) }) : t("users.dialog.titleNew")}
      description={t("users.dialog.description")}
      width={560}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : user ? t("users.dialog.save") : t("users.dialog.add")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy}
          />
        </>
      }
    >
      <form id={formId} onSubmit={submit} noValidate>
        <VStack gap={5}>
          {user ? null : (
            <TextInput
              label={t("users.field.username.label")}
              description={t("users.field.username.description")}
              isRequired
              hasAutoFocus
              controlClassName="input--mono"
              value={username}
              onChange={(value) => {
                setUsername(value);
                setError(null);
              }}
              maxLength={40}
              autoComplete="off"
              hasSpellCheck={false}
            />
          )}
          <TextInput
            label={t("users.field.displayName.label")}
            value={display}
            onChange={setDisplay}
            maxLength={80}
            hasAutoFocus={Boolean(user)}
          />
          <TextInput
            type="email"
            label={t("users.field.email.label")}
            description={t("users.field.email.description")}
            value={email}
            onChange={(value) => {
              setEmail(value);
              setError(null);
            }}
            maxLength={254}
            autoComplete="off"
            hasSpellCheck={false}
          />
          <Selector
            label={t("users.field.role.label")}
            value={role}
            options={roleOptions()}
            onChange={(value) => {
              const next = String(value) as UserRole;
              setRole(next);
              setGrants((current) => capGrants(current, next));
              setError(null);
            }}
          />
          {role === "admin" ? (
            <p className="settings-toggle-hint">{t("projectAccess.admin")}</p>
          ) : (
            <ProjectAccessField
              role={role}
              allProjects={allProjects}
              grants={grants}
              onChange={(nextAll, nextGrants) => {
                setAllProjects(nextAll);
                setGrants(nextGrants);
                setError(null);
              }}
            />
          )}
          <TextInput
            type="password"
            label={user ? t("users.field.newPassword.label") : t("users.field.password.label")}
            description={
              user
                ? user.has_password
                  ? t("users.field.newPassword.description")
                  : t("users.field.newPassword.descriptionNone", { min: MIN_PASSWORD })
                : t("users.field.password.descriptionOptional", { min: MIN_PASSWORD })
            }
            isOptional={!user}
            value={password}
            onChange={(value) => {
              setPassword(value);
              setError(null);
            }}
            autoComplete="new-password"
          />
          {user ? (
            <CheckboxInput
              size="sm"
              label={t("users.field.disabled.label")}
              description={t("users.field.disabled.description")}
              value={disabled}
              onChange={(checked) => setDisabled(checked)}
              className="checkbox-row"
            />
          ) : null}
          {error ? (
            <div className="form-error-banner" role="alert">
              {error}
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
