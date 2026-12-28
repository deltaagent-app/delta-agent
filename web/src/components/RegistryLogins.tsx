import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { VStack } from "@astryxdesign/core/VStack";
import { useId, useState, type FormEvent, type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import {
  createRegistryLogin,
  deleteRegistryLogin,
  errorMessage,
  listRegistryLogins,
  updateRegistryLogin,
  type RegistryLogin,
  type RegistryLoginInput,
  type ShareScope,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { formatDateTime, formatRelative } from "../lib/format";
import { t, tRich } from "../i18n";
import { useServerEvents } from "../lib/serverEvents";
import { ConfirmDialog } from "./ConfirmDialog";
import { ShareSummary } from "./Credentials";
import { Dialog } from "./Dialog";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { ShareField, shareInput } from "./ShareField";
import { Skeleton } from "./Skeleton";

/*
 * Registry logins of the global settings: a username and password (or token)
 * per container registry, which the server uses to download a project's
 * private devcontainer features. The password is write-only: it is never
 * shown, never reaches an agent, and goes only to the registry it is for.
 */

/** A registry as a feature reference names it: a host with a dot or a port. */
const REGISTRY_HOST = /^[a-z0-9-]+(?:\.[a-z0-9-]+)*(?::[0-9]{1,5})?$/;

/** The registry as the server stores it, or null when it is not one. */
function registryHost(input: string): string | null {
  const host = input
    .trim()
    .toLowerCase()
    .replace(/^https:\/\//, "")
    .replace(/\/$/, "");
  return REGISTRY_HOST.test(host) && /[.:]/.test(host) ? host : null;
}

export function RegistryLoginSettings({ sectionId }: { sectionId?: string }): ReactNode {
  const titleId = useId();
  const logins = useApi((signal) => listRegistryLogins(signal), []);
  const [editing, setEditing] = useState<RegistryLogin | null | undefined>(undefined);
  const [deleting, setDeleting] = useState<RegistryLogin | null>(null);
  const [busy, setBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);

  useServerEvents((event) => {
    if (event.type === "registry_login.updated" || event.type === "resync") logins.refresh();
  });

  const list = logins.data?.registry_logins ?? null;

  const confirmDelete = async () => {
    if (!deleting || busy) return;
    setBusy(true);
    setDeleteError(null);
    try {
      await deleteRegistryLogin(deleting.id);
      toast.success(t("registryLogins.toast.deleted", { registry: deleting.registry }));
      setDeleting(null);
      logins.refresh();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const addButton = (
    <Button
      label={t("registryLogins.new")}
      size="sm"
      icon={<Icon name="plus" size={13} />}
      onClick={() => setEditing(null)}
    />
  );

  return (
    <section className="settings-panel connections-panel" id={sectionId} aria-labelledby={titleId}>
      <div className="settings-panel__head connections-panel__head">
        <h2 className="settings-panel__title" id={titleId} tabIndex={-1}>
          {t("registryLogins.title")}
        </h2>
        <span className="settings-panel__tag">{t("registryLogins.tag")}</span>
        <span className="connections-panel__action">{addButton}</span>
      </div>
      <p className="connections-panel__line">
        {tRich("registryLogins.intro", {
          code: (chunks) => <code>{chunks}</code>,
        })}
      </p>

      {logins.error && !list ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span>{t("registryLogins.error.load", { error: errorMessage(logins.error) })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={logins.refresh} />
        </div>
      ) : null}
      {!list && logins.loading ? (
        <div className="connections-skeleton" aria-hidden="true">
          <Skeleton width="100%" height={56} />
        </div>
      ) : null}

      {list?.length ? (
        <ul className="library-list connections-list">
          {list.map((login) => (
            <RegistryLoginRow
              key={login.id}
              login={login}
              onEdit={() => setEditing(login)}
              onDelete={() => {
                setDeleteError(null);
                setDeleting(login);
              }}
            />
          ))}
        </ul>
      ) : list ? (
        <EmptyState
          className="connections-empty"
          title={t("registryLogins.empty.title")}
          body={t("registryLogins.empty.body")}
          action={addButton}
        />
      ) : null}

      {editing !== undefined ? (
        <RegistryLoginDialog
          login={editing}
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            logins.refresh();
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={
          deleting
            ? t("registryLogins.confirm.title", { registry: deleting.registry })
            : t("registryLogins.confirm.titleFallback")
        }
        description={t("registryLogins.confirm.description")}
        confirmLabel={t("registryLogins.confirm.confirm")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={busy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!busy) setDeleting(null);
        }}
      />
    </section>
  );
}

function RegistryLoginRow({
  login,
  onEdit,
  onDelete,
}: {
  login: RegistryLogin;
  onEdit: () => void;
  onDelete: () => void;
}): ReactNode {
  return (
    <li className="library-row secret-row">
      <div className="library-row__main">
        <div className="library-row__head">
          <h3 className="library-row__title mono">{login.registry}</h3>
          <span className="tag-chip" title={t("registryLogins.row.usernameTitle")}>
            <Icon name="key" size={11} />
            {login.username}
          </span>
          <span className="library-row__muted" title={formatDateTime(login.updated_at)}>
            {t("registryLogins.row.updated", { when: formatRelative(login.updated_at) })}
          </span>
        </div>
        <ShareSummary scope={login.scope} projects={login.projects} />
        {login.locked ? (
          <div className="callout callout--warning connections-unreadable" role="note">
            <Icon name="warning" size={14} />
            <div className="callout__body">
              <p className="callout__title">{t("registryLogins.row.locked.title")}</p>
              <p className="callout__text">
                {t("registryLogins.row.locked.body")}
              </p>
            </div>
          </div>
        ) : null}
        {login.unreadable ? (
          <div className="callout callout--warning connections-unreadable" role="note">
            <Icon name="warning" size={14} />
            <div className="callout__body">
              <p className="callout__title">{t("registryLogins.row.unreadable.title")}</p>
              <p className="callout__text">
                {t("registryLogins.row.unreadable.body")}
              </p>
            </div>
          </div>
        ) : null}
      </div>
      <div className="library-row__actions">
        <IconButton
          label={t("registryLogins.row.editLabel", { registry: login.registry })}
          icon={<Icon name="edit" size={13} />}
          variant="ghost"
          size="sm"
          className="plain-button task-row__action"
          onClick={onEdit}
          tooltip={t("registryLogins.row.editTooltip")}
        />
        <IconButton
          label={t("registryLogins.row.deleteLabel", { registry: login.registry })}
          icon={<Icon name="trash" size={13} />}
          variant="destructive"
          size="sm"
          className="plain-button task-row__action task-row__action--danger"
          onClick={onDelete}
          tooltip={t("registryLogins.row.deleteTooltip")}
        />
      </div>
    </li>
  );
}

function RegistryLoginDialog({
  login,
  onClose,
  onSaved,
}: {
  login: RegistryLogin | null;
  onClose: () => void;
  onSaved: (login: RegistryLogin) => void;
}): ReactNode {
  const formId = useId();
  const [registry, setRegistry] = useState(login?.registry ?? "");
  const [username, setUsername] = useState(login?.username ?? "");
  const [password, setPassword] = useState("");
  const [scope, setScope] = useState<ShareScope>(login?.scope ?? "all");
  const [projects, setProjects] = useState<string[]>(login?.projects ?? []);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const host = registryHost(registry);
    if (!host) {
      return setError(t("registryLogins.error.registry"));
    }
    const user = username.trim();
    if (!user) return setError(t("registryLogins.error.username"));
    if (user.includes(":")) return setError(t("registryLogins.error.colon"));
    if (!login && !password.trim()) return setError(t("registryLogins.error.password"));
    const share = shareInput(scope, projects);
    if (share.error) return setError(share.error);
    const input: RegistryLoginInput = { registry: host, username: user, ...share.input };
    if (password.trim()) input.password = password;
    setBusy(true);
    setError(null);
    try {
      const saved = login
        ? await updateRegistryLogin(login.id, input)
        : await createRegistryLogin(input);
      toast.success(
        login
          ? t("registryLogins.toast.updated", { registry: saved.registry })
          : t("registryLogins.toast.added", { registry: saved.registry }),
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
        login
          ? t("registryLogins.dialog.titleEdit", { registry: login.registry })
          : t("registryLogins.dialog.titleNew")
      }
      description={t("registryLogins.dialog.description")}
      width={600}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : login ? t("registryLogins.dialog.save") : t("registryLogins.dialog.add")}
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
            label={t("registryLogins.field.registry.label")}
            description={t("registryLogins.field.registry.description")}
            isRequired
            hasAutoFocus
            controlClassName="input--mono"
            value={registry}
            onChange={(value) => {
              setRegistry(value);
              setError(null);
            }}
            placeholder="ghcr.io"
            maxLength={255}
            autoComplete="off"
            hasSpellCheck={false}
          />
          <TextInput
            label={t("registryLogins.field.username.label")}
            description={t("registryLogins.field.username.description")}
            isRequired
            controlClassName="input--mono"
            value={username}
            onChange={(value) => {
              setUsername(value);
              setError(null);
            }}
            maxLength={256}
            autoComplete="off"
            hasSpellCheck={false}
          />
          <TextInput
            type="password"
            label={t("registryLogins.field.password.label")}
            description={
              login
                ? t("registryLogins.field.password.descriptionEdit")
                : t("registryLogins.field.password.descriptionNew")
            }
            isRequired={!login}
            controlClassName="input--mono"
            value={password}
            onChange={(value) => {
              setPassword(value);
              setError(null);
            }}
            placeholder={login ? t("registryLogins.field.password.placeholderEdit") : ""}
            autoComplete="new-password"
            hasSpellCheck={false}
          />
          <ShareField
            what="registry login"
            scope={scope}
            projects={projects}
            onChange={(nextScope, nextProjects) => {
              setScope(nextScope);
              setProjects(nextProjects);
              setError(null);
            }}
          />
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
