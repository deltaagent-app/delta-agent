import { useViewer, isAdmin, useRoleRestriction } from "../lib/viewer";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Switch } from "@astryxdesign/core/Switch";
import { useId, useState, type FormEvent, type ReactNode } from "react";
import {
  createConnection,
  createMySecret,
  createSecret,
  deleteConnection,
  deleteSecret,
  errorMessage,
  getConnectionCatalog,
  getSecretsKey,
  listConnections,
  listSharedSecrets,
  setProjectConnection,
  unlockSecretsKey,
  updateConnection,
  updateMySecret,
  updateSecret,
  type Connection,
  type ConnectionInput,
  type ConnectionKind,
  type ConnectionTransport,
  type PersonalSecretInput,
  type Project,
  type Secret,
  type SecretInput,
  type SecretsKeyStatus,
  type ShareScope,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { agentLabel, formatDateTime, formatList, formatRelative } from "../lib/format";
import { serverText, t, tRich, type MessageKey } from "../i18n";
import { useProject } from "../lib/project";
import { Link } from "../lib/router";
import { browserPasskeySupport, openKeyWithPasskey, passkeyErrorMessage } from "../lib/passkeys";
import { useServerEvents } from "../lib/serverEvents";
import { CONNECTION_NAME } from "../lib/connectors";
import { ConfirmDialog } from "./ConfirmDialog";
import { ConnectionCatalogDialog } from "./ConnectionCatalog";
import { ConnectionTools } from "./ConnectionTools";
import { Dialog } from "./Dialog";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { ServiceIcon } from "./ServiceIcon";
import { ShareField, shareInput } from "./ShareField";
import { Skeleton } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

/*
 * Connections and secrets, shared by the Connections page (one project's view)
 * and the global settings (where connections and shared secrets are defined
 * and shared with every project or only some). Credential values are
 * write-only everywhere: only their names are shown.
 */

const SECRET_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/;
const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
const HEADER_NAME = /^[A-Za-z0-9!#$%&'*+.^_`|~-]+$/;
const HTTP_URL = /^https?:\/\/\S+$/i;
const ALL_AGENTS = ["claude", "codex", "opencode"];

/** Where the global settings define connections and shared secrets. */
export const SETTINGS_CONNECTIONS = "/settings#connections";
export const SETTINGS_SECRETS = "/settings#secrets";

/** Merges a saved connection into a list kept in name order. */
export function mergeConnection(list: Connection[], next: Connection): Connection[] {
  const known = list.some((item) => item.id === next.id);
  const merged = known ? list.map((item) => (item.id === next.id ? next : item)) : [...list, next];
  return merged.sort((a, b) => a.name.localeCompare(b.name));
}

/**
 * The global settings' half: the secrets key notice, every connection with
 * who it is shared with, and the shared secrets. Fetches its own data.
 */
export function CredentialSettings(): ReactNode {
  const connectionsApi = useApi((signal) => listConnections(signal), []);
  const secretsApi = useApi((signal) => listSharedSecrets(signal), []);
  const keyApi = useApi((signal) => getSecretsKey(signal), []);

  useServerEvents((event) => {
    if (event.type === "connection.updated" || event.type === "resync") connectionsApi.refresh();
    if (event.type === "secret.updated" || event.type === "resync") secretsApi.refresh();
    if (
      event.type === "connection.updated" ||
      event.type === "secret.updated" ||
      event.type === "resync"
    ) {
      keyApi.refresh();
    }
  });

  return (
    <>
      {keyApi.data ? (
        <SecretsKeyNotice
          status={keyApi.data}
          onChanged={(next) => {
            keyApi.setData(next);
            connectionsApi.refresh();
            secretsApi.refresh();
          }}
        />
      ) : null}
      <ConnectionsPanel
        sectionId="connections"
        project={null}
        connections={connectionsApi.data?.connections ?? null}
        loading={connectionsApi.loading}
        error={connectionsApi.error}
        onRetry={connectionsApi.refresh}
        onChanged={(next) =>
          connectionsApi.setData((current) => ({
            connections: mergeConnection(current?.connections ?? [], next),
          }))
        }
        onRemoved={(id) =>
          connectionsApi.setData((current) => ({
            connections: (current?.connections ?? []).filter((item) => item.id !== id),
          }))
        }
      />
      <SharedSecretsPanel
        sectionId="secrets"
        secrets={secretsApi.data?.secrets ?? null}
        loading={secretsApi.loading}
        error={secretsApi.error}
        onRetry={secretsApi.refresh}
        onChanged={secretsApi.refresh}
      />
    </>
  );
}

/* ── Shared pieces ─────────────────────────────────────────────────────── */

function PanelHead({
  id,
  title,
  tag,
  action,
}: {
  id: string;
  title: string;
  tag?: string;
  action?: ReactNode;
}): ReactNode {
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

/* ── Sharing with projects ─────────────────────────────────────────────── */

/** Whether an item shared with scope and projects reaches a project. */
export function sharedWith(
  item: { scope?: ShareScope; projects?: string[] },
  projectId: string,
): boolean {
  return item.scope !== "projects" || (item.projects ?? []).includes(projectId);
}

function projectName(projects: Project[], id: string): string {
  return projects.find((project) => project.id === id)?.name ?? id;
}

/**
 * Who an item is shared with, as a usage row: "All projects", or the projects
 * by name. A connection also names the projects that switched it off.
 */
export function ShareSummary({
  scope,
  projects,
  optedOut = [],
  label,
}: {
  scope?: ShareScope;
  projects?: string[];
  optedOut?: string[];
  /** The row's label; "Shared with" when absent. */
  label?: string;
}): ReactNode {
  const { projects: known } = useProject();
  const listed = scope === "projects" ? (projects ?? []) : [];
  return (
    <>
      <div className="library-usage">
        <span className="library-row__label">{label ?? t("credentials.share.label")}</span>
        {scope !== "projects" ? (
          <span className="tag-chip">{t("credentials.share.allProjects")}</span>
        ) : listed.length ? (
          listed.map((id) => (
            <span className="tag-chip" key={id}>
              {projectName(known, id)}
            </span>
          ))
        ) : (
          <span className="library-usage__none">{t("credentials.share.noProject")}</span>
        )}
      </div>
      {optedOut.length ? (
        <p className="library-row__muted">
          {t("credentials.share.switchedOff", {
            projects: formatList(
              optedOut.map((id) => projectName(known, id)),
              { type: "unit" },
            ),
          })}
        </p>
      ) : null}
    </>
  );
}

function SwitchField({
  label,
  on,
  busy,
  disabled,
  title,
  onToggle,
}: {
  label: string;
  on: boolean;
  busy: boolean;
  disabled: boolean;
  title?: string;
  onToggle: () => void;
}): ReactNode {
  return (
    <div className="connection-switch" title={title}>
      <Switch
        label={label}
        value={on}
        size="sm"
        isLoading={busy}
        isDisabled={disabled}
        onChange={onToggle}
      />
    </div>
  );
}

/** Inline `code` spans in a server note. */
function noteText(note: string): ReactNode {
  return note
    .split("`")
    .map((part, i) => (i % 2 === 1 ? <code key={i}>{part}</code> : part));
}

/**
 * Says when the key that seals every value is not protected from agents
 * (anything on disk opens it), is locked now, or opens with admins'
 * passwords and passkeys alone, which every value is lost with. Silent when protected
 * by the operator's token and open, or before anything is sealed under a
 * protected setup. When the signed-in admin's own password opens a locked
 * key (a key slot), it offers a password field: a browser session that
 * outlived a server restart never signs in again, so this is where that
 * admin opens the key. A passkey of theirs that opens it gets a button.
 * Under accounts without token_sha256 the same field
 * locks the key with the admin's password, below the note that says what
 * that risks.
 */
export function SecretsKeyNotice({
  status,
  onChanged,
}: {
  status: SecretsKeyStatus;
  /** The key opened here, with its new state: refetch what it held back. */
  onChanged?: (status: SecretsKeyStatus) => void;
}): ReactNode {
  const locked = status.state === "locked";
  const passwordsOnly = Boolean(status.passwords_only);
  const unlockable = locked && Boolean(status.own_slot);
  // A passkey answers only at the address it was added at.
  const passkey =
    locked &&
    browserPasskeySupport() === "ok" &&
    (status.own_passkey_hosts ?? []).includes(window.location.hostname);
  const lockable = !locked && Boolean(status.lockable);
  if (status.protected && !locked && !passwordsOnly) return null;
  if (!status.note && !unlockable && !passkey && !lockable) return null;
  const note = status.note ? noteText(serverText(status.note_msg, status.note)) : "";
  let title: string;
  let text: ReactNode;
  if (locked) {
    title = t("credentials.keyNotice.lockedTitle");
    text = tRich("credentials.keyNotice.lockedText", { note });
  } else if (passwordsOnly) {
    title = status.protected
      ? t("credentials.keyNotice.passwordsTitle")
      : t("credentials.keyNotice.passwordsPendingTitle");
    text = note;
  } else {
    title = t("credentials.keyNotice.unprotectedTitle");
    text = tRich("credentials.keyNotice.unprotectedText", { note });
  }
  return (
    <div className="callout callout--warning" role="note">
      <Icon name="warning" size={14} />
      <div className="callout__body">
        <p className="callout__title">{title}</p>
        <p className="callout__text">{text}</p>
        {passkey ? <SecretsKeyPasskey onOpened={onChanged} /> : null}
        {unlockable ? <SecretsKeyUnlock mode="unlock" onOpened={onChanged} /> : null}
        {lockable ? <SecretsKeyUnlock mode={status.protected ? "add" : "lock"} onOpened={onChanged} /> : null}
      </div>
    </div>
  );
}

/** Opens the locked key with a passkey of the signed-in admin that holds a key slot. */
function SecretsKeyPasskey({ onOpened }: { onOpened?: (status: SecretsKeyStatus) => void }): ReactNode {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const unlock = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      const next = await openKeyWithPasskey();
      toast.success(t("credentials.keyNotice.unlock.toast"));
      onOpened?.(next);
    } catch (unlockError) {
      setError(passkeyErrorMessage(unlockError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="secrets-key-unlock">
      <Button
        label={busy ? t("credentials.keyNotice.unlock.busy") : t("credentials.keyNotice.passkey.submit")}
        size="sm"
        icon={<Icon name="key" size={13} />}
        onClick={() => void unlock()}
        isDisabled={busy}
      />
      {error ? (
        <div className="form-error-banner secrets-key-unlock__error" role="alert">
          <ErrorText message={error} />
        </div>
      ) : null}
    </div>
  );
}

/** What the admin's password does to the key in SecretsKeyUnlock. */
type KeyPasswordMode = "unlock" | "lock" | "add";

const KEY_PASSWORD_TEXT: Record<
  KeyPasswordMode,
  { hint: MessageKey; submit: MessageKey; busy: MessageKey; toast: MessageKey }
> = {
  unlock: {
    hint: "credentials.keyNotice.unlock.hint",
    submit: "credentials.keyNotice.unlock.submit",
    busy: "credentials.keyNotice.unlock.busy",
    toast: "credentials.keyNotice.unlock.toast",
  },
  lock: {
    hint: "credentials.keyNotice.lock.hint",
    submit: "credentials.keyNotice.lock.submit",
    busy: "credentials.keyNotice.lock.busy",
    toast: "credentials.keyNotice.lock.toast",
  },
  add: {
    hint: "credentials.keyNotice.add.hint",
    submit: "credentials.keyNotice.add.submit",
    busy: "credentials.keyNotice.add.busy",
    toast: "credentials.keyNotice.add.toast",
  },
};

/**
 * The signed-in admin's password, which opens the locked key through their
 * key slot, or locks the key with it (accounts without token_sha256).
 */
function SecretsKeyUnlock({
  mode,
  onOpened,
}: {
  mode: KeyPasswordMode;
  onOpened?: (status: SecretsKeyStatus) => void;
}): ReactNode {
  const [password, setPassword] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const text = KEY_PASSWORD_TEXT[mode];

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!password) return setError(t("credentials.keyNotice.unlock.needPassword"));
    setBusy(true);
    setError(null);
    try {
      const next = await unlockSecretsKey(password);
      setPassword("");
      toast.success(t(text.toast));
      onOpened?.(next);
    } catch (unlockError) {
      setError(errorMessage(unlockError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="account-form field-row secrets-key-unlock" onSubmit={submit} noValidate>
      <TextInput
        type="password"
        label={t("credentials.keyNotice.unlock.label")}
        description={t(text.hint)}
        value={password}
        onChange={(value) => {
          setPassword(value);
          setError(null);
        }}
        autoComplete="current-password"
        hasSpellCheck={false}
      />
      <Button
        label={busy ? t(text.busy) : t(text.submit)}
        type="submit"
        icon={<Icon name="key" size={13} />}
        isDisabled={busy}
      />
      {error ? (
        <div className="form-error-banner secrets-key-unlock__error account-form__below" role="alert">
          <ErrorText message={error} />
        </div>
      ) : null}
    </form>
  );
}

/**
 * What saving a value does to text stored before it: the server masks it in
 * the background, but cannot reach copies already sent or older backups.
 */
function ScrubNote(): ReactNode {
  return (
    <p className="form-hint">
      {t("credentials.scrubNote")}
    </p>
  );
}

function Locked({ what }: { what: "connection" | "secret" }): ReactNode {
  return (
    <div className="callout callout--warning connections-unreadable" role="note">
      <Icon name="warning" size={14} />
      <div className="callout__body">
        <p className="callout__title">{t("credentials.locked.title")}</p>
        <p className="callout__text">
          {what === "connection"
            ? t("credentials.locked.connection")
            : t("credentials.locked.secret")}
        </p>
      </div>
    </div>
  );
}

function Unreadable({ what }: { what: "connection" | "secret" }): ReactNode {
  return (
    <div className="callout callout--warning connections-unreadable" role="note">
      <Icon name="warning" size={14} />
      <div className="callout__body">
        <p className="callout__title">{t("credentials.unreadable.title")}</p>
        <p className="callout__text">
          {what === "connection"
            ? t("credentials.unreadable.connection")
            : t("credentials.unreadable.secret")}
        </p>
      </div>
    </div>
  );
}

/* ── Connections ───────────────────────────────────────────────────────── */

function kindLabel(connection: Pick<Connection, "kind" | "transport">): string {
  if (connection.kind === "api") return "API";
  return `MCP · ${connection.transport ?? "stdio"}`;
}

function usesHeaders(kind: ConnectionKind, transport: ConnectionTransport): boolean {
  return kind === "mcp" && transport !== "stdio";
}

function connectionTarget(connection: Connection): string {
  if (connection.kind === "mcp" && connection.transport === "stdio") {
    return [connection.command ?? "", ...(connection.args ?? [])].join(" ").trim();
  }
  return connection.url ?? "";
}

/**
 * Every connection. With a project it is that project's view, with a switch
 * to use each one there; without, it is the global settings' list.
 */
export function ConnectionsPanel({
  sectionId,
  project,
  connections,
  loading,
  error,
  onRetry,
  onChanged,
  onRemoved,
}: {
  sectionId?: string;
  project: Project | null;
  connections: Connection[] | null;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  onChanged: (connection: Connection) => void;
  onRemoved: (id: string) => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const titleId = useId();
  const catalogApi = useApi((signal) => getConnectionCatalog(signal), []);
  const [picking, setPicking] = useState(false);
  const [editing, setEditing] = useState<Connection | null | undefined>(undefined);
  const [deleting, setDeleting] = useState<Connection | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  const restriction = useRoleRestriction("admin");
  const toggle = async (connection: Connection, scope: "instance" | "project") => {
    if (busy) return;
    setBusy(`${scope}:${connection.id}`);
    try {
      if (scope === "instance") {
        const saved = await updateConnection(connection.id, { enabled: !connection.enabled });
        onChanged(saved);
        toast.success(
          saved.enabled
            ? t("credentials.toast.connectionOn", { name: saved.name })
            : t("credentials.toast.connectionOff", { name: saved.name }),
        );
      } else if (project) {
        if (!sharedWith(connection, project.id)) return;
        const using = !connection.disabled_projects.includes(project.id);
        const saved = await setProjectConnection(project.id, connection.id, !using);
        onChanged(saved);
        toast.success(
          using
            ? t("credentials.toast.projectOff", { project: project.name, name: saved.name })
            : t("credentials.toast.projectOn", { project: project.name, name: saved.name }),
        );
      }
    } catch (toggleError) {
      toast.error(errorMessage(toggleError));
    } finally {
      setBusy(null);
    }
  };

  const confirmDelete = async () => {
    if (!deleting || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteConnection(deleting.id);
      toast.success(t("credentials.toast.connectionDeleted", { name: deleting.name }));
      onRemoved(deleting.id);
      setDeleting(null);
    } catch (removeError) {
      setDeleteError(errorMessage(removeError));
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <section className="settings-panel connections-panel" id={sectionId} aria-labelledby={titleId} data-tour="connections">
      <PanelHead
        id={titleId}
        title={t("credentials.connections.title")}
        tag={t("credentials.connections.tag")}
        action={
          (admin ? (
            <Button
              label={t("credentials.connection.add")}
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() => setPicking(true)}
            />
          ) : null)
        }
      />
      {project ? (
        <p className="connections-panel__line">
          {tRich(project.sandbox ? "credentials.connections.projectIntroSandbox" : "credentials.connections.projectIntro", {
            project: project.name,
            link: (chunks) => <Link to={SETTINGS_CONNECTIONS}>{chunks}</Link>,
          })}
        </p>
      ) : (
        <p className="connections-panel__line">{t("credentials.connections.globalIntro")}</p>
      )}

      {error && !connections ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">
            {tRich("credentials.connections.unavailable", { error: <ErrorText error={error} /> })}
          </span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
        </div>
      ) : !connections && loading ? (
        <div className="connections-skeleton" aria-hidden="true">
          {[0, 1].map((index) => (
            <Skeleton key={index} width="100%" height={72} />
          ))}
        </div>
      ) : connections?.length ? (
        <ul className="library-list connections-list">
          {connections.map((connection) => {
            const target = connectionTarget(connection);
            const headers = usesHeaders(connection.kind, connection.transport ?? "stdio");
            const keys = headers ? connection.header_keys : connection.env_keys;
            const shared = project ? sharedWith(connection, project.id) : true;
            const projectOn =
              project && shared ? !connection.disabled_projects.includes(project.id) : false;
            const missing = ALL_AGENTS.filter((agent) => !connection.agents.includes(agent));
            const service = connection.template
              ? catalogApi.data?.templates.find((item) => item.id === connection.template)
              : undefined;
            return (
              <li
                className="library-row connection-row"
                key={connection.id}
                data-archived={!connection.enabled || !shared}
              >
                <div className="library-row__main">
                  <div className="library-row__head">
                    <h3 className="library-row__title mono">{connection.name}</h3>
                    {service ? (
                      <span className="tag-chip" title={t("credentials.connection.fromGuide", { service: service.name })}>
                        <ServiceIcon id={service.id} size={12} />
                        {service.name}
                      </span>
                    ) : null}
                    <span className="tag-chip">{kindLabel(connection)}</span>
                    {!connection.enabled ? (
                      <span className="archived-badge">{t("credentials.connection.off")}</span>
                    ) : null}
                    {connection.kind === "mcp" && connection.auto_approve_tools ? (
                      <span
                        className="tag-chip"
                        title={t("credentials.connection.autoApprovedTitle")}
                      >
                        {t("credentials.connection.autoApproved")}
                      </span>
                    ) : null}
                  </div>
                  {connection.description ? (
                    <p className="library-row__body">{connection.description}</p>
                  ) : (
                    <p className="library-row__muted">{t("credentials.connection.noDescription")}</p>
                  )}
                  {target ? (
                    <code className="connection-row__target" title={target}>
                      {target}
                    </code>
                  ) : null}
                  <div className="library-usage">
                    <span className="library-row__label">
                      {headers ? t("credentials.connection.headers") : t("credentials.connection.env")}
                    </span>
                    {keys.length ? (
                      keys.map((key) => (
                        <span className="tag-chip mono" key={key}>
                          {key}
                        </span>
                      ))
                    ) : (
                      <span className="library-usage__none">
                        {headers
                          ? t("credentials.connection.noHeaders")
                          : t("credentials.connection.noEnv")}
                      </span>
                    )}
                  </div>
                  {project ? (
                    shared ? null : (
                      <p className="library-row__muted">
                        {tRich("credentials.connection.notShared", {
                          project: project.name,
                          link: (chunks) => <Link to={SETTINGS_CONNECTIONS}>{chunks}</Link>,
                        })}
                      </p>
                    )
                  ) : (
                    <ShareSummary
                      scope={connection.scope}
                      projects={connection.projects}
                      optedOut={connection.disabled_projects.filter((id) =>
                        sharedWith(connection, id),
                      )}
                    />
                  )}
                  {missing.length ? (
                    <p className="library-row__muted">
                      {t(
                        connection.transport === "sse"
                          ? "credentials.connection.notLoadedSse"
                          : "credentials.connection.notLoaded",
                        { agents: formatList(missing.map(agentLabel), { type: "disjunction" }) },
                      )}
                    </p>
                  ) : null}
                  {project?.sandbox && projectOn ? (
                    <ConnectionTools project={project} connection={connection} />
                  ) : null}
                  {connection.locked ? <Locked what="connection" /> : null}
                  {connection.unreadable ? <Unreadable what="connection" /> : null}
                </div>
                <div className="connection-row__side">
                  <div className="connection-row__switches">
                    <SwitchField
                      label={t("credentials.connection.enabled")}
                      on={connection.enabled}
                      busy={busy === `instance:${connection.id}`}
                      disabled={!admin || busy !== null}
                      title={restriction ?? t("credentials.connection.enabledTitle")}
                      onToggle={() => void toggle(connection, "instance")}
                    />
                    {project ? (
                      <SwitchField
                        label={t("credentials.connection.useIn", { project: project.name })}
                        on={projectOn}
                        busy={busy === `project:${connection.id}`}
                        disabled={!admin || busy !== null || !shared}
                        title={
                          restriction ?? (!shared
                            ? t("credentials.connection.useNotSharedTitle", { project: project.name })
                            : connection.enabled
                              ? t("credentials.connection.useTitle", { project: project.name })
                              : t("credentials.connection.useDisabledTitle", { project: project.name }))
                        }
                        onToggle={() => void toggle(connection, "project")}
                      />
                    ) : null}
                  </div>
                  <div className="library-row__actions">
                    {admin ? (
                      <IconButton
                        label={t("credentials.connection.editLabel", { name: connection.name })}
                        icon={<Icon name="edit" size={13} />}
                        variant="ghost"
                        size="sm"
                        className="plain-button task-row__action"
                        onClick={() => setEditing(connection)}
                        tooltip={t("credentials.connection.edit")}
                      />
                    ) : null}
                    {admin ? (
                      <IconButton
                        label={t("credentials.connection.deleteLabel", { name: connection.name })}
                        icon={<Icon name="trash" size={13} />}
                        variant="destructive"
                        size="sm"
                        className="plain-button task-row__action task-row__action--danger"
                        onClick={() => {
                          setDeleteError(null);
                          setDeleting(connection);
                        }}
                        tooltip={t("credentials.connection.deleteAction")}
                      />
                    ) : null}
                  </div>
                </div>
              </li>
            );
          })}
        </ul>
      ) : (
        <EmptyState
          className="connections-empty"
          title={t("credentials.connections.empty.title")}
          body={t("credentials.connections.empty.body")}
          action={
            (admin ? (
              <Button
                label={t("credentials.connection.add")}
                size="sm"
                icon={<Icon name="plus" size={13} />}
                onClick={() => setPicking(true)}
              />
            ) : null)
          }
        />
      )}

      {picking ? (
        <ConnectionCatalogDialog
          catalog={catalogApi.data}
          loading={catalogApi.loading}
          error={catalogApi.error}
          onRetry={catalogApi.refresh}
          connections={connections ?? []}
          onClose={() => setPicking(false)}
          onCustom={() => {
            setPicking(false);
            setEditing(null);
          }}
          onCreated={(saved) => {
            setPicking(false);
            onChanged(saved);
          }}
        />
      ) : null}

      {editing !== undefined ? (
        <ConnectionDialog
          connection={editing}
          onClose={() => setEditing(undefined)}
          onSaved={(saved) => {
            setEditing(undefined);
            onChanged(saved);
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={
          deleting
            ? t("credentials.connection.deleteTitle", { name: deleting.name })
            : t("credentials.connection.deleteAction")
        }
        description={t("credentials.connection.deleteDescription")}
        confirmLabel={t("credentials.connection.deleteAction")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!deleteBusy) setDeleting(null);
        }}
      />
    </section>
  );
}

/* ── Credential editor ─────────────────────────────────────────────────── */

interface CredentialRow {
  uid: number;
  key: string;
  value: string;
  /** The key already has a value on the server. */
  stored: boolean;
  /** A stored key marked for removal (sent as null). */
  removed: boolean;
}

let credentialSeq = 0;

function storedRows(keys: string[]): CredentialRow[] {
  return keys.map((key) => ({
    uid: (credentialSeq += 1),
    key,
    value: "",
    stored: true,
    removed: false,
  }));
}

function blankRow(): CredentialRow {
  return { uid: (credentialSeq += 1), key: "", value: "", stored: false, removed: false };
}

/**
 * The partial map the API merges: a typed value sets the key, a removed
 * stored key is null, an untouched stored key is left out (kept).
 */
function credentialPatch(
  rows: CredentialRow[],
  what: "variable" | "header",
): { patch?: Record<string, string | null>; error?: string } {
  const patch: Record<string, string | null> = {};
  const seen = new Set<string>();
  const valid = what === "variable" ? ENV_NAME : HEADER_NAME;
  for (const row of rows) {
    const key = row.key.trim();
    if (row.stored) {
      if (row.removed) patch[key] = null;
      else if (row.value) patch[key] = row.value;
      seen.add(what === "header" ? key.toLowerCase() : key);
      continue;
    }
    if (!key && !row.value) continue;
    if (!key) {
      return {
        error:
          what === "variable"
            ? t("credentials.editor.nameVariable")
            : t("credentials.editor.nameHeader"),
      };
    }
    if (!valid.test(key)) {
      return {
        error:
          what === "variable"
            ? t("credentials.editor.invalidVariable", { key })
            : t("credentials.editor.invalidHeader", { key }),
      };
    }
    const folded = what === "header" ? key.toLowerCase() : key;
    if (seen.has(folded)) return { error: t("credentials.editor.twice", { key }) };
    seen.add(folded);
    if (!row.value) return { error: t("credentials.editor.enterValue", { key }) };
    patch[key] = row.value;
  }
  return Object.keys(patch).length ? { patch } : {};
}

function CredentialEditor({
  what,
  rows,
  onChange,
}: {
  what: "variable" | "header";
  rows: CredentialRow[];
  onChange: (rows: CredentialRow[]) => void;
}): ReactNode {
  const hintId = useId();
  const update = (uid: number, patch: Partial<CredentialRow>) =>
    onChange(rows.map((row) => (row.uid === uid ? { ...row, ...patch } : row)));
  return (
    <div className="form-field">
      <span className="form-label">
        {what === "variable" ? t("credentials.editor.environment") : t("credentials.editor.headers")}
      </span>
      <span className="form-hint" id={hintId}>
        {what === "variable"
          ? t("credentials.editor.environmentHint")
          : t("credentials.editor.headersHint")}
      </span>
      <ul className="credential-list">
        {rows.map((row) => (
          <li className="credential-row" key={row.uid} data-removed={row.removed || undefined}>
            {row.stored ? (
              <span className="credential-row__key" title={row.key}>
                <span className="credential-row__name mono">{row.key}</span>
                <span className="credential-row__stored">{t("credentials.editor.stored")}</span>
              </span>
            ) : (
              <TextInput
                label={
                  what === "variable"
                    ? t("credentials.editor.variableName")
                    : t("credentials.editor.headerName")
                }
                isLabelHidden
                controlClassName="input--mono"
                value={row.key}
                onChange={(value) => update(row.uid, { key: value })}
                placeholder={what === "variable" ? "API_TOKEN" : "Authorization"}
                autoComplete="off"
                hasSpellCheck={false}
              />
            )}
            {row.removed ? (
              <span className="credential-row__state">{t("credentials.editor.removedOnSave")}</span>
            ) : (
              <TextInput
                label={
                  row.key
                    ? t("credentials.editor.valueOf", { key: row.key })
                    : what === "variable"
                      ? t("credentials.editor.variableValue")
                      : t("credentials.editor.headerValue")
                }
                isLabelHidden
                type="password"
                controlClassName="input--mono"
                value={row.value}
                onChange={(value) => update(row.uid, { value })}
                placeholder={
                  row.stored
                    ? t("credentials.editor.storedPlaceholder")
                    : t("credentials.editor.valuePlaceholder")
                }
                aria-describedby={hintId}
                autoComplete="new-password"
                hasSpellCheck={false}
              />
            )}
            {row.stored ? (
              <IconButton
                label={
                  row.removed
                    ? t("credentials.editor.keepLabel", { key: row.key })
                    : t("credentials.editor.removeLabel", { key: row.key })
                }
                icon={<Icon name={row.removed ? "retry" : "trash"} size={13} />}
                variant="ghost"
                size="sm"
                className="plain-button task-row__action credential-row__remove"
                onClick={() => update(row.uid, { removed: !row.removed, value: "" })}
                tooltip={row.removed ? t("credentials.editor.keep") : t("credentials.editor.removeOnSave")}
              />
            ) : (
              <IconButton
                label={
                  row.key
                    ? t("credentials.editor.removeLabel", { key: row.key })
                    : what === "variable"
                      ? t("credentials.editor.removeThisVariable")
                      : t("credentials.editor.removeThisHeader")
                }
                icon={<Icon name="close" size={13} />}
                variant="ghost"
                size="sm"
                className="plain-button task-row__action credential-row__remove"
                onClick={() => onChange(rows.filter((candidate) => candidate.uid !== row.uid))}
                tooltip={t("common.remove")}
              />
            )}
          </li>
        ))}
      </ul>
      <div>
        <Button
          label={what === "variable" ? t("credentials.editor.addVariable") : t("credentials.editor.addHeader")}
          variant="ghost"
          size="sm"
          icon={<Icon name="plus" size={13} />}
          onClick={() => onChange([...rows, blankRow()])}
        />
      </div>
    </div>
  );
}

/* ── Connection dialog ─────────────────────────────────────────────────── */

function ConnectionDialog({
  connection,
  onClose,
  onSaved,
}: {
  connection: Connection | null;
  onClose: () => void;
  onSaved: (connection: Connection) => void;
}): ReactNode {
  const formId = useId();
  const [name, setName] = useState(connection?.name ?? "");
  const [description, setDescription] = useState(connection?.description ?? "");
  const [kind, setKind] = useState<ConnectionKind>(connection?.kind ?? "mcp");
  const [transport, setTransport] = useState<ConnectionTransport>(
    connection?.transport ?? "stdio",
  );
  const [command, setCommand] = useState(connection?.command ?? "");
  const [args, setArgs] = useState((connection?.args ?? []).join("\n"));
  const [url, setUrl] = useState(connection?.url ?? "");
  const [enabled, setEnabled] = useState(connection?.enabled ?? true);
  const [autoApprove, setAutoApprove] = useState(connection?.auto_approve_tools ?? false);
  const [scope, setScope] = useState<ShareScope>(connection?.scope ?? "all");
  const [shareProjects, setShareProjects] = useState<string[]>(connection?.projects ?? []);
  const [envRows, setEnvRows] = useState<CredentialRow[]>(() =>
    storedRows(connection?.env_keys ?? []),
  );
  const [headerRows, setHeaderRows] = useState<CredentialRow[]>(() =>
    storedRows(connection?.header_keys ?? []),
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const headers = usesHeaders(kind, transport);
  const stdio = kind === "mcp" && transport === "stdio";
  const dropped = headers
    ? envRows.filter((row) => row.stored).map((row) => row.key)
    : headerRows.filter((row) => row.stored).map((row) => row.key);

  const touch = () => setError(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const trimmedName = name.trim();
    if (!CONNECTION_NAME.test(trimmedName)) {
      return setError(
        t("credentials.dialog.invalidName"),
      );
    }
    if (stdio && !command.trim()) return setError(t("credentials.dialog.needCommand"));
    if (headers && !HTTP_URL.test(url.trim())) {
      return setError(t("credentials.dialog.needUrl", { transport }));
    }
    if (kind === "api" && url.trim() && !HTTP_URL.test(url.trim())) {
      return setError(t("credentials.dialog.badBaseUrl"));
    }
    const credentials = credentialPatch(
      headers ? headerRows : envRows,
      headers ? "header" : "variable",
    );
    if (credentials.error) return setError(credentials.error);
    const share = shareInput(scope, shareProjects);
    if (share.error) return setError(share.error);

    const input: ConnectionInput = {
      name: trimmedName,
      description: description.trim(),
      kind,
      enabled,
      auto_approve_tools: kind === "mcp" && autoApprove,
      ...share.input,
    };
    if (kind === "mcp") input.transport = transport;
    if (stdio) {
      input.command = command.trim();
      input.args = args
        .split("\n")
        .map((line) => line.trim())
        .filter(Boolean);
    } else {
      input.url = url.trim();
    }
    if (credentials.patch) {
      if (headers) input.headers = credentials.patch;
      else input.env = credentials.patch;
    }

    setBusy(true);
    setError(null);
    try {
      const saved = connection
        ? await updateConnection(connection.id, input)
        : await createConnection(input);
      toast.success(
        connection
          ? t("credentials.toast.connectionUpdated", { name: saved.name })
          : t("credentials.toast.connectionAdded", { name: saved.name }),
      );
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
      title={
        connection
          ? t("credentials.connection.editLabel", { name: connection.name })
          : t("credentials.dialog.customTitle")
      }
      description={t("credentials.dialog.description")}
      width={660}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={
              busy
                ? t("common.saving")
                : connection
                  ? t("credentials.dialog.save")
                  : t("credentials.connection.add")
            }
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
          <div className="form-grid">
            <TextInput
              label={t("common.field.name")}
              description={t("credentials.dialog.nameHint")}
              isRequired
              hasAutoFocus
              controlClassName="input--mono"
              value={name}
              onChange={(value) => {
                setName(value);
                touch();
              }}
              placeholder={t("credentials.dialog.namePlaceholder")}
              maxLength={40}
              autoComplete="off"
              hasSpellCheck={false}
            />
            <Selector
              label={t("credentials.dialog.kind")}
              value={kind === "api" ? "api" : transport}
              onChange={(next) => {
                const value = next;
                if (value === "api") setKind("api");
                else {
                  setKind("mcp");
                  setTransport(value as ConnectionTransport);
                }
                touch();
              }}
              options={[
                { value: "stdio", label: t("credentials.dialog.kindStdio") },
                { value: "http", label: t("credentials.dialog.kindHttp") },
                { value: "sse", label: t("credentials.dialog.kindSse") },
                { value: "api", label: t("credentials.dialog.kindApi") },
              ]}
            />
          </div>

          <TextArea
            label={t("common.field.description")}
            description={t("credentials.dialog.descriptionHint")}
            rows={3}
            value={description}
            onChange={(value) => {
              setDescription(value);
              touch();
            }}
            placeholder={t("credentials.dialog.descriptionPlaceholder")}
            htmlMaxLength={2000}
          />

          {stdio ? (
            <>
              <TextInput
                label={t("credentials.dialog.command")}
                isRequired
                controlClassName="input--mono"
                value={command}
                onChange={(value) => {
                  setCommand(value);
                  touch();
                }}
                placeholder="npx"
                autoComplete="off"
                hasSpellCheck={false}
              />
              <TextArea
                label={t("credentials.dialog.arguments")}
                description={t("credentials.dialog.argumentsHint")}
                controlClassName="input--mono"
                rows={3}
                value={args}
                onChange={(value) => {
                  setArgs(value);
                  touch();
                }}
                placeholder={"-y\n@modelcontextprotocol/server-github"}
                hasSpellCheck={false}
              />
            </>
          ) : (
            <TextInput
              label={kind === "api" ? t("credentials.dialog.baseUrl") : t("credentials.dialog.url")}
              description={kind === "api" ? t("credentials.dialog.baseUrlHint") : undefined}
              isRequired={kind !== "api"}
              isOptional={kind === "api"}
              type="url"
              inputMode="url"
              controlClassName="input--mono"
              value={url}
              onChange={(value) => {
                setUrl(value);
                touch();
              }}
              placeholder={kind === "api" ? "https://api.example.com" : "https://mcp.example.com/mcp"}
              autoComplete="off"
              hasSpellCheck={false}
            />
          )}

          {headers ? (
            <CredentialEditor
              what="header"
              rows={headerRows}
              onChange={(rows) => {
                setHeaderRows(rows);
                touch();
              }}
            />
          ) : (
            <CredentialEditor
              what="variable"
              rows={envRows}
              onChange={(rows) => {
                setEnvRows(rows);
                touch();
              }}
            />
          )}

          {connection && dropped.length ? (
            <p className="field-warning" role="note">
              {t(headers ? "credentials.dialog.dropsEnvironment" : "credentials.dialog.dropsHeaders", {
                keys: formatList(dropped, { type: "unit" }),
              })}
            </p>
          ) : null}

          {kind === "mcp" ? (
            <CheckboxInput
              size="sm"
              label={t("credentials.dialog.autoApprove")}
              description={t("credentials.dialog.autoApproveHint")}
              value={autoApprove}
              onChange={(checked) => setAutoApprove(checked)}
              className="checkbox-row"
            />
          ) : null}

          <ShareField
            what="connection"
            scope={scope}
            projects={shareProjects}
            onChange={(nextScope, nextProjects) => {
              setScope(nextScope);
              setShareProjects(nextProjects);
              touch();
            }}
          />

          <CheckboxInput
            size="sm"
            label={t("credentials.connection.enabled")}
            description={t("credentials.dialog.enabledHint")}
            value={enabled}
            onChange={(checked) => setEnabled(checked)}
            className="checkbox-row"
          />

          <ScrubNote />

          {error ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}

/* ── Secrets ───────────────────────────────────────────────────────────── */

export function SecretRow({
  secret,
  note,
  editable,
  onEdit,
  onDelete,
}: {
  secret: Secret;
  /** Extra lines under the description, such as who it is shared with. */
  note?: ReactNode;
  /** Whether this viewer may change it: an admin, unless the caller says (a personal secret is its owner's). */
  editable?: boolean;
  onEdit?: () => void;
  onDelete?: () => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const canEdit = editable ?? admin;
  return (
    <li className="library-row secret-row">
      <div className="library-row__main">
        <div className="library-row__head">
          <h3 className="library-row__title mono">{secret.name}</h3>
          {secret.always_ask ? (
            <span className="tag-chip" title={t("credentials.secret.askFirstTitle")}>
              <Icon name="key" size={11} />
              {t("credentials.secret.askFirst")}
            </span>
          ) : null}
          <span className="library-row__muted" title={formatDateTime(secret.updated_at)}>
            {t("credentials.secret.updated", { time: formatRelative(secret.updated_at) })}
          </span>
        </div>
        {secret.description ? (
          <p className="library-row__body">{secret.description}</p>
        ) : (
          <p className="library-row__muted">
            {t("credentials.secret.noDescription")}
          </p>
        )}
        {note}
        {secret.locked ? <Locked what="secret" /> : null}
        {secret.unreadable ? <Unreadable what="secret" /> : null}
      </div>
      {onEdit || onDelete ? (
        <div className="library-row__actions">
          {onEdit && canEdit ? (
            <IconButton
              label={t("credentials.secret.editLabel", { name: secret.name })}
              icon={<Icon name="edit" size={13} />}
              variant="ghost"
              size="sm"
              className="plain-button task-row__action"
              onClick={onEdit}
              tooltip={t("credentials.secret.edit")}
            />
          ) : null}
          {onDelete && canEdit ? (
            <IconButton
              label={t("credentials.secret.deleteLabel", { name: secret.name })}
              icon={<Icon name="trash" size={13} />}
              variant="destructive"
              size="sm"
              className="plain-button task-row__action task-row__action--danger"
              onClick={onDelete}
              tooltip={t("credentials.secret.deleteAction")}
            />
          ) : null}
        </div>
      ) : null}
    </li>
  );
}

function SecretsLoading({
  what,
  error,
  loading,
  ready,
  onRetry,
}: {
  what: "secrets" | "shared";
  error: unknown;
  loading: boolean;
  ready: boolean;
  onRetry: () => void;
}): ReactNode {
  if (error && !ready) {
    return (
      <div className="inline-banner inline-banner--error" role="status">
        <Icon name="warning" size={14} />
        <span>
          {t(
            what === "secrets"
              ? "credentials.secrets.unavailable"
              : "credentials.secrets.sharedUnavailable",
            { error: errorMessage(error) },
          )}
        </span>
        <PlainButton label={t("common.retry")} className="link-button" onClick={onRetry} />
      </div>
    );
  }
  if (!ready && loading) {
    return (
      <div className="connections-skeleton" aria-hidden="true">
        {[0, 1].map((index) => (
          <Skeleton key={index} width="100%" height={56} />
        ))}
      </div>
    );
  }
  return null;
}

/** Delete with confirmation, shared by both secret lists. */
function useSecretDelete(onChanged: () => void) {
  const [deleting, setDeleting] = useState<Secret | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const confirm = async () => {
    if (!deleting || busy) return;
    setBusy(true);
    setError(null);
    try {
      await deleteSecret(deleting.id);
      toast.success(t("credentials.toast.secretDeleted", { name: deleting.name }));
      setDeleting(null);
      onChanged();
    } catch (removeError) {
      setError(errorMessage(removeError));
    } finally {
      setBusy(false);
    }
  };
  const ask = (secret: Secret) => {
    setError(null);
    setDeleting(secret);
  };
  const dialog = (description: string) => (
    <ConfirmDialog
      open={deleting !== null}
      title={
        deleting
          ? t("credentials.secret.deleteTitle", { name: deleting.name })
          : t("credentials.secret.deleteAction")
      }
      description={description}
      confirmLabel={t("credentials.secret.deleteAction")}
      busyLabel={t("common.deleting")}
      tone="danger"
      busy={busy}
      error={error}
      onConfirm={() => void confirm()}
      onClose={() => {
        if (!busy) setDeleting(null);
      }}
    />
  );
  return { ask, dialog };
}

/**
 * One project's secrets, and below them the shared secrets that reach it,
 * which are edited in the global settings.
 */
export function SecretsPanel({
  project,
  secrets,
  shared,
  loading,
  error,
  onRetry,
  onChanged,
}: {
  project: Project | null;
  secrets: Secret[] | null;
  /** Shared secrets that reach the project, overridden ones included. */
  shared: Secret[] | null;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  onChanged: () => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const titleId = useId();
  const sharedTitleId = useId();
  const [editing, setEditing] = useState<Secret | null | undefined>(undefined);
  const remove = useSecretDelete(onChanged);
  const own = new Set((secrets ?? []).map((secret) => secret.name.toLowerCase()));

  return (
    <section className="settings-panel connections-panel" aria-labelledby={titleId}>
      <PanelHead
        id={titleId}
        title={t("credentials.secrets.title")}
        tag={project ? project.name : t("credentials.secrets.noProjectTag")}
        action={
          project && admin ? (
            <Button
              label={t("credentials.secret.new")}
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() => setEditing(null)}
            />
          ) : null
        }
      />
      <p className="connections-panel__line">
        {tRich("credentials.secrets.projectIntro", {
          link: (chunks) => <Link to={SETTINGS_SECRETS}>{chunks}</Link>,
        })}
      </p>

      {!project ? (
        <EmptyState
          className="connections-empty"
          title={t("credentials.secrets.noProject.title")}
          body={t("credentials.secrets.noProject.body")}
        />
      ) : (
        <>
          <SecretsLoading
            what="secrets"
            error={error}
            loading={loading}
            ready={secrets !== null}
            onRetry={onRetry}
          />
          {secrets?.length ? (
            <ul className="library-list connections-list">
              {secrets.map((secret) => (
                <SecretRow
                  key={secret.id}
                  secret={secret}
                  note={
                    shared?.some((item) => item.name.toLowerCase() === secret.name.toLowerCase()) ? (
                      <p className="library-row__muted">
                        {t("credentials.secrets.overrides")}
                      </p>
                    ) : null
                  }
                  onEdit={() => setEditing(secret)}
                  onDelete={() => remove.ask(secret)}
                />
              ))}
            </ul>
          ) : secrets ? (
            <EmptyState
              className="connections-empty"
              title={t("credentials.secrets.empty.title")}
              body={t("credentials.secrets.empty.body")}
              action={
                (admin ? (
                  <Button
                    label={t("credentials.secret.new")}
                    size="sm"
                    icon={<Icon name="plus" size={13} />}
                    onClick={() => setEditing(null)}
                  />
                ) : null)
              }
            />
          ) : null}

          {shared?.length ? (
            <div className="secrets-shared" role="group" aria-labelledby={sharedTitleId}>
              <h3 className="settings-subhead" id={sharedTitleId}>
                {t("credentials.secrets.sharedWith", { project: project.name })}
              </h3>
              <ul className="library-list connections-list">
                {shared.map((secret) => (
                  <SecretRow
                    key={secret.id}
                    secret={secret}
                    note={
                      <p className="library-row__muted">
                        {tRich(
                          own.has(secret.name.toLowerCase())
                            ? "credentials.secrets.noteOverridden"
                            : secret.scope === "projects"
                              ? "credentials.secrets.noteSome"
                              : "credentials.secrets.noteAll",
                          { link: (chunks) => <Link to={SETTINGS_SECRETS}>{chunks}</Link> },
                        )}
                      </p>
                    }
                  />
                ))}
              </ul>
            </div>
          ) : null}
        </>
      )}

      {editing !== undefined && project ? (
        <SecretDialog
          secret={editing}
          projectName={project.name}
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            onChanged();
          }}
        />
      ) : null}

      {remove.dialog(t("credentials.secrets.deleteDescription"))}
    </section>
  );
}

/** The global settings' shared secrets, each shared with every project or only some. */
export function SharedSecretsPanel({
  sectionId,
  secrets,
  loading,
  error,
  onRetry,
  onChanged,
}: {
  sectionId?: string;
  secrets: Secret[] | null;
  loading: boolean;
  error: unknown;
  onRetry: () => void;
  onChanged: () => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const titleId = useId();
  const [editing, setEditing] = useState<Secret | null | undefined>(undefined);
  const remove = useSecretDelete(onChanged);

  return (
    <section className="settings-panel connections-panel" id={sectionId} aria-labelledby={titleId}>
      <PanelHead
        id={titleId}
        title={t("credentials.secrets.title")}
        tag={t("credentials.secrets.sharedTag")}
        action={
          (admin ? (
            <Button
              label={t("credentials.secret.new")}
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() => setEditing(null)}
            />
          ) : null)
        }
      />
      <p className="connections-panel__line">
        {t("credentials.secrets.sharedIntro")}
      </p>

      <SecretsLoading
        what="shared"
        error={error}
        loading={loading}
        ready={secrets !== null}
        onRetry={onRetry}
      />
      {secrets?.length ? (
        <ul className="library-list connections-list">
          {secrets.map((secret) => (
            <SecretRow
              key={secret.id}
              secret={secret}
              note={<ShareSummary scope={secret.scope} projects={secret.projects} />}
              onEdit={() => setEditing(secret)}
              onDelete={() => remove.ask(secret)}
            />
          ))}
        </ul>
      ) : secrets ? (
        <EmptyState
          className="connections-empty"
          title={t("credentials.secrets.emptyShared.title")}
          body={t("credentials.secrets.emptyShared.body")}
          action={
            (admin ? (
              <Button
                label={t("credentials.secret.new")}
                size="sm"
                icon={<Icon name="plus" size={13} />}
                onClick={() => setEditing(null)}
              />
            ) : null)
          }
        />
      ) : null}

      {editing !== undefined ? (
        <SecretDialog
          secret={editing}
          shared
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            onChanged();
          }}
        />
      ) : null}

      {remove.dialog(t("credentials.secrets.deleteSharedDescription"))}
    </section>
  );
}

/**
 * Adds or edits a project, shared or personal secret. A personal one is
 * saved through /api/me/secrets, picks the projects of its owner's tasks it
 * reaches, and is never "ask first".
 */
export function SecretDialog({
  secret,
  projectName,
  shared = false,
  personal = false,
  onClose,
  onSaved,
}: {
  secret: Secret | null;
  /** The project a project secret belongs to. */
  projectName?: string;
  /** A shared secret of the global settings. */
  shared?: boolean;
  /** The signed-in person's own secret (Settings › Your account). */
  personal?: boolean;
  onClose: () => void;
  onSaved: (secret: Secret) => void;
}): ReactNode {
  const formId = useId();
  const [name, setName] = useState(secret?.name ?? "");
  const [scope, setScope] = useState<ShareScope>(secret?.scope ?? "all");
  const [shareProjects, setShareProjects] = useState<string[]>(secret?.projects ?? []);
  const [description, setDescription] = useState(secret?.description ?? "");
  const [value, setValue] = useState("");
  const [multiline, setMultiline] = useState(false);
  const [alwaysAsk, setAlwaysAsk] = useState(secret?.always_ask ?? false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const trimmedName = name.trim();
    if (!SECRET_NAME.test(trimmedName)) {
      return setError(t("credentials.secretDialog.invalidName"));
    }
    if (!secret && !value) return setError(t("credentials.secretDialog.needValue"));
    let share: { scope: ShareScope; projects?: string[] } | undefined;
    if (shared || personal) {
      const picked = shareInput(scope, shareProjects);
      if (picked.error) return setError(picked.error);
      share = picked.input;
    }
    const save = (): Promise<Secret> => {
      if (personal) {
        const input: PersonalSecretInput = { name: trimmedName, description: description.trim(), ...share };
        if (value) input.value = value;
        return secret ? updateMySecret(secret.id, input) : createMySecret(input);
      }
      const input: SecretInput = {
        name: trimmedName,
        description: description.trim(),
        always_ask: alwaysAsk,
        ...share,
      };
      if (value) input.value = value;
      if (shared && !secret) input.shared = true;
      return secret ? updateSecret(secret.id, input) : createSecret(input);
    };
    setBusy(true);
    setError(null);
    try {
      const saved = await save();
      toast.success(
        secret
          ? t("credentials.toast.secretUpdated", { name: saved.name })
          : t("credentials.toast.secretAdded", { name: saved.name }),
      );
      onSaved(saved);
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  const valueProps = {
    label: t("credentials.secretDialog.value"),
    description: t(
      secret ? "credentials.secretDialog.valueHintEdit" : "credentials.secretDialog.valueHintNew",
      { multiline: multiline ? "yes" : "no" },
    ),
    isRequired: !secret,
    controlClassName: "input--mono",
    value,
    onChange: (next: string) => {
      setValue(next);
      setError(null);
    },
    placeholder: secret ? t("credentials.secretDialog.keepPlaceholder") : "",
    hasSpellCheck: false,
  };

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={
        secret
          ? t("credentials.secret.editLabel", { name: secret.name })
          : personal
            ? t("account.secrets.dialog.titleNew")
            : shared
              ? t("credentials.secretDialog.newShared")
              : t("credentials.secret.new")
      }
      description={
        personal
          ? t("account.secrets.dialog.description")
          : shared
            ? t("credentials.secretDialog.sharedDescription")
            : projectName
              ? t("credentials.secretDialog.projectDescription", { project: projectName })
              : t("credentials.secretDialog.thisProjectDescription")
      }
      width={600}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={
              busy
                ? t("common.saving")
                : secret
                  ? t("credentials.secretDialog.save")
                  : t("credentials.secretDialog.add")
            }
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
          <TextInput
            label={t("common.field.name")}
            description={t("credentials.secretDialog.nameHint")}
            isRequired
            hasAutoFocus
            controlClassName="input--mono"
            value={name}
            onChange={(value) => {
              setName(value);
              setError(null);
            }}
            placeholder="STAGING_DATABASE_URL"
            maxLength={64}
            autoComplete="off"
            hasSpellCheck={false}
          />

          <TextArea
            label={t("common.field.description")}
            description={
              personal
                ? t("account.secrets.dialog.descriptionHint")
                : t("credentials.secretDialog.descriptionHint")
            }
            rows={3}
            value={description}
            onChange={(value) => {
              setDescription(value);
              setError(null);
            }}
            placeholder={t("credentials.secretDialog.descriptionPlaceholder")}
            htmlMaxLength={2000}
          />

          <div className="form-field">
            {multiline ? (
              <TextArea rows={5} {...valueProps} />
            ) : (
              <TextInput type="password" autoComplete="new-password" {...valueProps} />
            )}
            <CheckboxInput
              size="sm"
              label={t("credentials.secretDialog.multiline")}
              value={multiline}
              onChange={(checked) => setMultiline(checked)}
            />
          </div>

          {shared || personal ? (
            <ShareField
              what={personal ? "personal secret" : "secret"}
              scope={scope}
              projects={shareProjects}
              onChange={(nextScope, nextProjects) => {
                setScope(nextScope);
                setShareProjects(nextProjects);
                setError(null);
              }}
            />
          ) : null}

          {personal ? null : (
            <CheckboxInput
              size="sm"
              label={t("credentials.secretDialog.alwaysAsk")}
              description={t("credentials.secretDialog.alwaysAskHint")}
              value={alwaysAsk}
              onChange={(checked) => setAlwaysAsk(checked)}
              className="checkbox-row"
            />
          )}

          <ScrubNote />

          {error ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
