import { Switch } from "@astryxdesign/core/Switch";
import { useState, type ReactNode } from "react";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { listAgentLogins, type Settings } from "../lib/api";
import { PlainButton } from "../lib/astryx";
import { useServerEvents } from "../lib/serverEvents";
import { AgentLoginDialog } from "./AgentLoginSettings";
import { Icon } from "./Icon";
import { useSettingsWriter } from "./LiveSettings";

const KEY = "agents.other_models";

/** The apps that can run another subscription's models. */
const APPS = [
  { kind: "claude", app: "Claude Code" },
  { kind: "codex", app: "Codex" },
];

/*
 * Settings › Subscriptions › Advanced › Other models. Each app offers its own
 * plan's models; a switch per app adds those of OpenCode Go, which run on the
 * API key Delta Agent holds for that plan. Switching one on without a key asks
 * for the key first. Switching it off keeps the key: tasks that already name
 * such a model go on using it.
 */
export function OtherModelsSettings({
  settings,
  onSettings,
}: {
  settings: Settings;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const writer = useSettingsWriter(onSettings);
  const apps = APPS.filter(({ kind }) => settings.allowed_agents.includes(kind));
  const logins = useApi((signal) => listAgentLogins(signal), [settings.allowed_agents.join(",")]);
  const { refresh } = logins;
  useServerEvents((event) => {
    if (event.type === "agent_login.updated" || event.type === "resync") refresh();
  });
  // The app to switch on once the key is stored; "" only stores it.
  const [asking, setAsking] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const setting = settings.editable?.[KEY];
  if (!setting || !apps.length) return null;

  // OpenCode Go's key is the row other agents use.
  const login = logins.data?.accounts.find((entry) => entry.used_by?.length);
  const plan = login?.label ?? "OpenCode Go";
  const held = Boolean(login?.method);

  const save = async (kind: string, on: boolean) => {
    const app = APPS.find((entry) => entry.kind === kind)?.app ?? kind;
    setError(
      await writer.apply(
        KEY,
        { [KEY]: on ? [...setting.value, kind] : setting.value.filter((entry) => entry !== kind) },
        on ? t("otherModels.toast.on", { app, plan }) : t("otherModels.toast.off", { app }),
      ),
    );
  };

  return (
    <div id="other-models" className="settings-anchor">
      <h3 className="settings-subhead">{t("otherModels.title")}</h3>
      <p className="settings-note">{t("otherModels.note", { plan })}</p>
      <p className="settings-note">{t("otherModels.limits", { plan })}</p>
      {apps.map(({ kind, app }) => {
        const on = setting.value.includes(kind);
        return (
          <div className="settings-toggle-row" key={kind}>
            <div className="settings-toggle-copy">
              <p className="settings-toggle-title">{t("otherModels.row.title", { app })}</p>
              <p className="settings-toggle-hint" id={`other-models-${kind}`}>
                {on ? t("otherModels.row.on", { app, plan }) : t("otherModels.row.off", { app })}
              </p>
              {on && login && !held ? (
                <p className="agent-login__warning" role="note">
                  <Icon name="warning" size={12} />
                  <span>
                    {t("otherModels.keyMissing", { plan })}{" "}
                    <PlainButton
                      label={t("otherModels.storeKey")}
                      className="link-button"
                      onClick={() => setAsking("")}
                    />
                  </span>
                </p>
              ) : null}
            </div>
            <Switch
              label={t("otherModels.row.title", { app })}
              isLabelHidden
              value={on}
              aria-describedby={`other-models-${kind}`}
              isDisabled={writer.busy !== null || (!on && !login)}
              onChange={(next) => {
                setError(null);
                if (next && !held) setAsking(kind);
                else void save(kind, next);
              }}
            />
          </div>
        );
      })}
      {logins.error && !logins.data ? (
        <div className="field-inline-error" role="status">
          <span>{t("agentLogins.loadError")}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={refresh} />
        </div>
      ) : null}
      {error ? (
        <p className="field-error" role="alert">
          {error}
        </p>
      ) : null}

      {asking !== null && login ? (
        <AgentLoginDialog
          login={login}
          note={t("otherModels.limits", { plan })}
          onClose={() => setAsking(null)}
          onSaved={() => {
            const kind = asking;
            setAsking(null);
            refresh();
            if (kind) void save(kind, true);
          }}
        />
      ) : null}
    </div>
  );
}
