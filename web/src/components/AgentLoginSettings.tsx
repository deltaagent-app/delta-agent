import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { useId, useState, type FormEvent, type ReactNode } from "react";
import { t, tRich } from "../i18n";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import {
  deleteAgentLogin,
  errorMessage,
  listAgentLogins,
  setAgentLogin,
  setClaudeAccountFolder,
  type AgentLogin,
  type AgentLoginRuntime,
  type ClaudeAccount,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { formatDate, formatDateTime, formatRelative } from "../lib/format";
import { useServerEvents } from "../lib/serverEvents";
import { AgentBadge } from "./AgentBadge";
import { ConfirmDialog } from "./ConfirmDialog";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";

/*
 * Settings › Subscriptions › Advanced › Sign-ins and API keys. Platform can hold an
 * Anthropic API key for a Claude account and give it to every run of that
 * account, on this machine, in a container or as the agent user, the API key of
 * an OpenCode model provider (Mistral, Google) for every OpenCode run, and
 * OpenCode Go's API key for Claude Code and Codex runs on Go's models. Without
 * one, each runtime signs in on its own. The credential is write-only: the
 * server never returns it.
 *
 * An older version also stored a token from `claude setup-token`. Its row says
 * when the server deletes it and how to sign the account in instead.
 */

function accountKey(login: AgentLogin): string {
  return `${login.kind}:${login.account}`;
}

/** An OpenCode model provider's key ("mistral", "google"), not OpenCode's own sign-in. */
function isProviderKey(login: AgentLogin): boolean {
  return login.kind === "opencode" && login.account !== "";
}

/** A key other agents' runs use (OpenCode Go's, for Claude Code and Codex). */
function isOtherAgentsKey(login: AgentLogin): boolean {
  return (login.used_by?.length ?? 0) > 0;
}

/**
 * A Claude account added without a config directory runs only on the sign-in
 * Delta Agent holds. Its account list entry is authoritative; without one, a
 * local-files runtime with no `where` says the same.
 */
function isConfigLessClaude(
  login: AgentLogin,
  claudeAccounts: ClaudeAccount[] | undefined,
): boolean {
  if (login.kind !== "claude" || login.account === "default") return false;
  const account = claudeAccounts?.find((candidate) => candidate.id === login.account);
  if (account) return account.config_dir.trim() === "";
  return login.runtimes.some(
    (runtime) => runtime.source === "files" && !(runtime.where ?? "").trim(),
  );
}

function accountLabel(login: AgentLogin): string {
  if (login.kind === "claude") return `Claude · ${login.label}`;
  if (isProviderKey(login) && !isOtherAgentsKey(login)) return `OpenCode · ${login.label}`;
  return login.label;
}

function runtimeName(runtime: AgentLoginRuntime["runtime"]): string {
  switch (runtime) {
    case "container":
      return t("agentLogins.runtime.container");
    case "agent_user":
      return t("agentLogins.runtime.agentUser");
    default:
      return t("agentLogins.runtime.host");
  }
}

/** One runtime's line: where a run of the account signs in there. */
function RuntimeLine({
  login,
  runtime,
  configLess,
}: {
  login: AgentLogin;
  runtime: AgentLoginRuntime;
  configLess: boolean;
}): ReactNode {
  const name = runtime.active
    ? t("agentLogins.runtime.active", { runtime: runtimeName(runtime.runtime) })
    : runtimeName(runtime.runtime);
  const where = <code className="code-inline agent-login__where">{runtime.where ?? ""}</code>;
  // OpenCode's own credential for the provider wins over the held key.
  const ok = runtime.signed_in && !runtime.overridden;
  let text: ReactNode;
  if (runtime.source === "platform" && runtime.overridden) {
    text = tRich("agentLogins.source.platformOverridden", {
      runtime: name,
      provider: login.label,
      where,
      command: <code className="code-inline">{`opencode auth logout ${login.account}`}</code>,
    });
  } else if (runtime.source === "platform") {
    text = runtime.signed_in
      ? t("agentLogins.source.platform", { runtime: name })
      : t("agentLogins.source.platformClosed", { runtime: name });
  } else if (configLess && !(runtime.where ?? "").trim()) {
    text = t("agentLogins.source.configLess", { runtime: name });
  } else if (!runtime.signed_in) {
    text = tRich("agentLogins.source.filesMissing", { runtime: name, where });
  } else if (runtime.shared) {
    text = tRich("agentLogins.source.filesShared", { runtime: name, where });
  } else {
    text = tRich("agentLogins.source.files", { runtime: name, where });
  }
  return (
    <li
      className="agent-login__runtime"
      data-tone={ok ? "ok" : "caution"}
      data-active={runtime.active ? "true" : "false"}
    >
      <Icon name={ok ? "check" : "warning"} size={12} />
      <span>{text}</span>
    </li>
  );
}

/** A day in the reader's own form: 1 Feb 2027. */
function day(iso: string): string {
  return formatDate(iso, { day: "numeric", month: "short", year: "numeric" });
}

/**
 * What to do about a stored Claude token, or one the server has deleted:
 * remove it when Claude Code is signed in itself, else how to sign it in.
 */
function TokenNotice({
  login,
  onRemove,
  onFolder,
}: {
  login: AgentLogin;
  onRemove: () => void;
  onFolder: () => void;
}): ReactNode {
  const held = login.method === "oauth_token";
  if (!held && !login.token_removed_at) return null;
  const label = accountLabel(login);
  const active = login.runtimes.filter((runtime) => runtime.active);
  const ready = held && active.length > 0 && active.every((runtime) => runtime.own_sign_in);
  const command = active.find((runtime) => runtime.login_command && !runtime.own_sign_in)?.login_command;
  return (
    <div className="agent-login__warning" role="note">
      <Icon name="warning" size={12} />
      <div className="agent-login__steps">
        <span>
          {held
            ? login.token_retires_at
              ? t("agentLogins.token.ends", { date: day(login.token_retires_at) })
              : t("agentLogins.token.endsSoon")
            : t("agentLogins.token.removed", { date: day(login.token_removed_at ?? "") })}
        </span>
        <span>
          {ready
            ? t("agentLogins.token.ready")
            : command
              ? tRich("agentLogins.token.command", { command: <code className="code-inline">{command}</code> })
              : t("agentLogins.token.folder")}
        </span>
        {ready ? (
          <PlainButton
            aria-label={t("agentLogins.action.removeTokenFor", { account: label })}
            className="link-button"
            onClick={onRemove}
          >
            {t("agentLogins.action.removeToken")}
          </PlainButton>
        ) : !command && login.no_folder ? (
          <FolderLink label={label} onFolder={onFolder} />
        ) : null}
      </div>
    </div>
  );
}

function FolderLink({ label, onFolder }: { label: string; onFolder: () => void }): ReactNode {
  return (
    <PlainButton
      aria-label={t("agentLogins.action.folderFor", { account: label })}
      className="link-button"
      onClick={onFolder}
    >
      {t("agentLogins.action.folder")}
    </PlainButton>
  );
}

function LoginRow({
  login,
  claudeAccounts,
  onStore,
  onRemove,
  onFolder,
}: {
  login: AgentLogin;
  claudeAccounts: ClaudeAccount[] | undefined;
  onStore: () => void;
  onRemove: () => void;
  onFolder: () => void;
}): ReactNode {
  const label = accountLabel(login);
  const configLess = isConfigLessClaude(login, claudeAccounts);
  const held = login.method
    ? login.method === "api_key"
      ? t("agentLogins.status.heldKey")
      : t("agentLogins.status.heldToken")
    : configLess
      ? t("agentLogins.status.required")
      : t("agentLogins.status.none");
  return (
    <div className="settings-row">
      <dt>
        <AgentBadge kind={login.kind} label={label} />
      </dt>
      <dd className="agent-login">
        <div className="settings-row__stack settings-row__stack--wrap">
          <span className={login.method ? "tag-chip tag-chip--accent" : "tag-chip"}>
            {login.method ? <Icon name="key" size={11} /> : null}
            {held}
          </span>
          {login.method && login.updated_at ? (
            <span className="agent-login__muted" title={formatDateTime(login.updated_at)}>
              {t("agentLogins.updated", { when: formatRelative(login.updated_at) })}
            </span>
          ) : null}
          {login.methods.length ? (
            <span className="agent-login__actions">
              <PlainButton
                aria-label={
                  login.method
                    ? t("agentLogins.action.replaceFor", { account: label })
                    : t("agentLogins.action.storeFor", { account: label })
                }
                className="link-button"
                onClick={onStore}
              >
                {login.method ? t("agentLogins.action.replace") : t("agentLogins.action.store")}
              </PlainButton>
              {login.method ? (
                <PlainButton
                  aria-label={t("agentLogins.action.removeFor", { account: label })}
                  className="link-button"
                  onClick={onRemove}
                >
                  {t("agentLogins.action.remove")}
                </PlainButton>
              ) : null}
            </span>
          ) : null}
        </div>
        {isOtherAgentsKey(login) ? (
          <p className="agent-login__muted">
            {login.method
              ? t("agentLogins.otherAgents.held", { provider: login.label })
              : t("agentLogins.otherAgents.none", { provider: login.label })}
          </p>
        ) : null}
        {login.runtimes.length ? (
          <ul className="agent-login__runtimes">
            {login.runtimes.map((runtime) => (
              <RuntimeLine
                key={runtime.runtime}
                login={login}
                runtime={runtime}
                configLess={configLess}
              />
            ))}
          </ul>
        ) : null}
        <TokenNotice login={login} onRemove={onRemove} onFolder={onFolder} />
        {configLess && !login.method && !login.token_removed_at ? (
          <div className="agent-login__warning" role="note">
            <Icon name="warning" size={12} />
            <div className="agent-login__steps">
              <span>{t("agentLogins.configLessWarning")}</span>
              <FolderLink label={label} onFolder={onFolder} />
            </div>
          </div>
        ) : null}
        {login.locked ? (
          <p className="agent-login__warning" role="note">
            <Icon name="warning" size={12} />
            {t("agentLogins.locked")}
          </p>
        ) : null}
        {login.unreadable ? (
          <p className="agent-login__warning" role="note">
            <Icon name="warning" size={12} />
            {t("agentLogins.unreadable")}
          </p>
        ) : null}
        {!login.methods.length ? (
          <p className="agent-login__muted">{t("agentLogins.notHeldYet", { agent: label })}</p>
        ) : null}
      </dd>
    </div>
  );
}

/** The hint under the key field: who uses the key from when on. */
function storeHint(login: AgentLogin, otherAgents: boolean, provider: boolean): string {
  if (otherAgents) {
    return login.method
      ? t("agentLogins.dialog.otherAgentsReplaceHint", { provider: login.label })
      : t("agentLogins.dialog.otherAgentsStoreHint", { provider: login.label });
  }
  if (provider) {
    return login.method ? t("agentLogins.dialog.providerReplaceHint") : t("agentLogins.dialog.providerStoreHint");
  }
  return login.method ? t("agentLogins.dialog.replaceHint") : t("agentLogins.dialog.storeHint");
}

export function AgentLoginDialog({
  login,
  note,
  onClose,
  onSaved,
}: {
  login: AgentLogin;
  /** What to know before storing it, when it is asked for something else. */
  note?: ReactNode;
  onClose: () => void;
  onSaved: () => void;
}): ReactNode {
  const formId = useId();
  const label = accountLabel(login);
  const provider = isProviderKey(login);
  const otherAgents = isOtherAgentsKey(login);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!value.trim()) {
      setError(t("agentLogins.error.keyRequired"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await setAgentLogin({ kind: login.kind, account: login.account, method: "api_key", value });
      toast.success(t("agentLogins.toast.stored", { account: label }));
      onSaved();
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
      title={t("agentLogins.dialog.title", { account: label })}
      description={
        otherAgents
          ? t("agentLogins.dialog.otherAgentsDescription", { provider: login.label })
          : provider
            ? t("agentLogins.dialog.providerDescription", { provider: login.label })
            : t("agentLogins.dialog.description")
      }
      width={600}
      footer={
        <>
          <Button label={t("agentLogins.dialog.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("agentLogins.dialog.storing") : t("agentLogins.dialog.store")}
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
          {note ? <p className="agent-login__muted">{note}</p> : null}
          {provider ? (
            <p className="agent-login__muted">
              {login.account === "mistral"
                ? t("agentLogins.dialog.mistralKeyDescription")
                : login.account === "google"
                  ? t("agentLogins.dialog.googleKeyDescription")
                  : login.account === "opencode-go"
                    ? t("agentLogins.dialog.goKeyDescription")
                    : t("agentLogins.dialog.providerKeyDescription", { provider: login.label })}
            </p>
          ) : (
            <p className="agent-login__muted">{t("agentLogins.dialog.keyDescription")}</p>
          )}
          <TextInput
            type="password"
            label={
              provider
                ? t("agentLogins.dialog.providerKeyField", { provider: login.label })
                : t("agentLogins.dialog.keyLabel")
            }
            description={storeHint(login, otherAgents, provider)}
            isRequired
            hasAutoFocus
            controlClassName="input--mono"
            value={value}
            onChange={(next) => {
              setValue(next);
              setError(null);
            }}
            placeholder={provider ? undefined : "sk-ant-api03-…"}
            autoComplete="off"
            hasSpellCheck={false}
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

/** Gives a Claude account without a config directory the folder Claude Code is signed in to for it. */
function FolderDialog({
  login,
  onClose,
  onSaved,
}: {
  login: AgentLogin;
  onClose: () => void;
  onSaved: () => void;
}): ReactNode {
  const formId = useId();
  const label = accountLabel(login);
  const [dir, setDir] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    if (!dir.trim()) {
      setError(t("agentLogins.folder.required"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await setClaudeAccountFolder(login.account, dir.trim());
      toast.success(t("agentLogins.toast.folder", { account: label }));
      onSaved();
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
      title={t("agentLogins.folder.title", { account: label })}
      description={t("agentLogins.folder.description")}
      width={600}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : t("agentLogins.folder.save")}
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
          <p className="agent-login__muted">
            {tRich("agentLogins.folder.step", {
              command: <code className="code-inline">CLAUDE_CONFIG_DIR=~/.claude-work claude</code>,
              exit: <code className="code-inline">/exit</code>,
            })}
          </p>
          <TextInput
            label={t("settings.claude.field.dir")}
            isRequired
            hasAutoFocus
            controlClassName="input--mono"
            value={dir}
            onChange={(next) => {
              setDir(next);
              setError(null);
            }}
            placeholder="~/.claude-work"
            autoCapitalize="off"
            autoComplete="off"
            hasSpellCheck={false}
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

/**
 * Where each agent account's runs sign in, and the sign-in Platform holds
 * for it. refreshKey changes when the accounts or agents do.
 */
export function AgentLoginSettings({
  refreshKey,
  claudeAccounts,
  onAccountsChanged,
}: {
  refreshKey: string;
  claudeAccounts?: ClaudeAccount[];
  /** A Claude account got its config directory here. */
  onAccountsChanged?: () => void;
}): ReactNode {
  const logins = useApi((signal) => listAgentLogins(signal), [refreshKey]);
  const { refresh } = logins;
  const [editing, setEditing] = useState<AgentLogin | null>(null);
  const [removing, setRemoving] = useState<AgentLogin | null>(null);
  const [foldering, setFoldering] = useState<AgentLogin | null>(null);
  const [busy, setBusy] = useState(false);
  const [removeError, setRemoveError] = useState<string | null>(null);
  useServerEvents((event) => {
    if (event.type === "agent_login.updated" || event.type === "settings.updated" || event.type === "resync") {
      refresh();
    }
  });
  const accounts = logins.data?.accounts ?? [];

  const confirmRemove = async () => {
    if (!removing || busy) return;
    setBusy(true);
    setRemoveError(null);
    try {
      await deleteAgentLogin(removing.kind, removing.account);
      toast.success(t("agentLogins.toast.removed", { account: accountLabel(removing) }));
      setRemoving(null);
      refresh();
    } catch (error) {
      setRemoveError(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div id="sign-ins" className="settings-anchor">
      <h3 className="settings-subhead" id="settings-sign-ins">
        {t("agentLogins.title")}
      </h3>
      <p className="settings-note">{t("agentLogins.note")}</p>
      {logins.loading && !logins.data ? (
        <div className="settings-rows settings-rows--loading" aria-hidden="true">
          <Skeleton width="58%" height={12} />
          <Skeleton width="76%" height={11} />
        </div>
      ) : logins.data ? (
        accounts.length ? (
          <dl className="settings-rows">
            {accounts.map((login) => (
              <LoginRow
                key={accountKey(login)}
                login={login}
                claudeAccounts={claudeAccounts}
                onStore={() => setEditing(login)}
                onFolder={() => setFoldering(login)}
                onRemove={() => {
                  setRemoveError(null);
                  setRemoving(login);
                }}
              />
            ))}
          </dl>
        ) : (
          <p className="settings-empty">{t("agentLogins.empty")}</p>
        )
      ) : (
        <div className="field-inline-error" role="status">
          <span>{t("agentLogins.loadError")}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={refresh} />
        </div>
      )}

      {editing ? (
        <AgentLoginDialog
          login={editing}
          onClose={() => setEditing(null)}
          onSaved={() => {
            setEditing(null);
            refresh();
          }}
        />
      ) : null}

      {foldering ? (
        <FolderDialog
          login={foldering}
          onClose={() => setFoldering(null)}
          onSaved={() => {
            setFoldering(null);
            refresh();
            onAccountsChanged?.();
          }}
        />
      ) : null}

      <ConfirmDialog
        open={removing !== null}
        title={t("agentLogins.remove.title", { account: removing ? accountLabel(removing) : "" })}
        description={
          removing && isConfigLessClaude(removing, claudeAccounts)
            ? t("agentLogins.remove.configLessDescription")
            : removing && isOtherAgentsKey(removing)
              ? t("agentLogins.remove.otherAgentsDescription", { provider: removing.label })
              : t("agentLogins.remove.description")
        }
        confirmLabel={t("agentLogins.remove.confirm")}
        busyLabel={t("agentLogins.remove.busy")}
        tone="danger"
        busy={busy}
        error={removeError}
        onConfirm={() => void confirmRemove()}
        onClose={() => {
          if (!busy) setRemoving(null);
        }}
      />
    </div>
  );
}
