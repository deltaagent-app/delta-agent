import { PlainButton } from "../lib/astryx";
import { useId, useState, type ReactNode } from "react";
import type { AgentInfo, AgentPlatform, Settings } from "../lib/api";
import { agentLabel, formatList } from "../lib/format";
import { t } from "../i18n";
import { testedRange } from "../lib/agentVersion";
import { AgentBadge } from "./AgentBadge";
import { Icon } from "./Icon";
import { ConfirmDialog } from "./ConfirmDialog";
import { SettingSourceTag, useSettingsWriter } from "./LiveSettings";
import { Button } from "@astryxdesign/core/Button";

const KEY = "agents.allowed";

/** The subscriptions, each named as its maker sells it, by the app it runs in. */
const PLANS: { kind: string; name: string }[] = [
  { kind: "claude", name: "Claude" },
  { kind: "codex", name: "ChatGPT" },
  { kind: "agy", name: "Google AI" },
  { kind: "opencode", name: "OpenCode" },
];

interface PlatformProps {
  settings: Settings;
  /** GET /api/agents: the configured agents, for a custom kind's PATH state. */
  agents?: AgentInfo[];
  /** GET /api/agents platforms; undefined on an older server or while loading. */
  platforms?: AgentPlatform[];
  onSettings: (settings: Settings) => void;
  /** A platform was added or removed: refetch what depends on the list. */
  onChanged: () => void;
}

/** What Settings knows of the agent platforms, by kind. */
function platformLookup({ settings, agents, platforms }: Pick<PlatformProps, "settings" | "agents" | "platforms">) {
  const setting = settings.editable?.[KEY];
  const configured = setting?.value ?? settings.allowed_agents;
  const platformOf = (kind: string) => platforms?.find((platform) => platform.kind === kind);
  const agentOf = (kind: string) => agents?.find((agent) => agent.kind === kind);
  return {
    setting,
    configured,
    // Custom kinds come from [[agents.custom]]: configured by definition.
    custom: settings.allowed_agents.filter((kind) => !configured.includes(kind)),
    platformOf,
    label: (kind: string) => platformOf(kind)?.label ?? agentOf(kind)?.label ?? agentLabel(kind),
    installed: (kind: string): boolean | undefined => platformOf(kind)?.installed ?? agentOf(kind)?.installed,
  };
}

/*
 * Settings › Subscriptions: the plans tasks may use, each with the app it
 * runs in. Nothing is added because its app happens to be installed: a plan
 * is added here (or its app listed in config.toml's [agents] allowed), and
 * only added plans run tasks and show their usage in the top bar. Each change
 * is a live settings override.
 */
export function SubscriptionPlans({
  editable,
  restriction,
  onSettings,
  onChanged,
  ...known
}: PlatformProps & {
  editable: boolean;
  /** Why this person cannot change the plans. */
  restriction?: string;
}): ReactNode {
  const writer = useSettingsWriter(onSettings);
  const { setting, configured, platformOf, label, installed } = platformLookup(known);
  const [error, setError] = useState<string | null>(null);
  const [toRemove, setToRemove] = useState<string | null>(null);
  const [removeError, setRemoveError] = useState<string | null>(null);

  const plans = [
    ...PLANS,
    // A kind only config.toml names has no plan of its own.
    ...configured
      .filter((kind) => !PLANS.some((plan) => plan.kind === kind))
      .map((kind) => ({ kind, name: label(kind) })),
  ];
  const nameOf = (kind: string) => plans.find((plan) => plan.kind === kind)?.name ?? label(kind);
  const saving = writer.busy === KEY;

  const add = async (kind: string) => {
    if (writer.busy) return;
    const message = await writer.apply(
      KEY,
      { [KEY]: [...configured, kind] },
      t("subscriptions.toast.added", { plan: nameOf(kind) }),
    );
    setError(message);
    if (!message) onChanged();
  };

  const remove = async () => {
    if (!toRemove || writer.busy) return;
    const message = await writer.apply(
      KEY,
      { [KEY]: configured.filter((kind) => kind !== toRemove) },
      t("subscriptions.toast.removed", { plan: nameOf(toRemove) }),
    );
    setRemoveError(message);
    if (message) return;
    setToRemove(null);
    onChanged();
  };

  return (
    <>
      {configured.length ? null : <p className="settings-warning">{t("subscriptions.empty")}</p>}
      <ul className="plan-list">
        {plans.map(({ kind, name }) => {
          const added = configured.includes(kind);
          return (
            <li className="plan" key={kind} data-added={added}>
              <div className="plan__copy">
                <AgentBadge kind={kind} label={name} className="plan__name" />
                <p className="plan__app">
                  {installed(kind) === false
                    ? t("subscriptions.plan.notInstalled", { app: label(kind) })
                    : t("subscriptions.plan.app", { app: label(kind) })}
                </p>
              </div>
              {added ? (
                <span className="plan__state">
                  <Icon name="check" size={13} />
                  {t("subscriptions.plan.added")}
                </span>
              ) : null}
              {!setting ? null : added ? (
                <Button
                  label={t("common.remove")}
                  aria-label={t("subscriptions.plan.removeAria", { plan: name })}
                  variant="ghost"
                  size="sm"
                  isDisabled={!editable || writer.busy !== null}
                  tooltip={restriction}
                  onClick={() => {
                    setRemoveError(null);
                    setToRemove(kind);
                  }}
                />
              ) : (
                <Button
                  label={t("subscriptions.plan.add")}
                  aria-label={t("subscriptions.plan.addAria", { plan: name })}
                  variant="secondary"
                  size="sm"
                  isDisabled={!editable || writer.busy !== null}
                  tooltip={restriction}
                  onClick={() => void add(kind)}
                />
              )}
              {added ? <PlatformCompat platform={platformOf(kind)} /> : null}
            </li>
          );
        })}
      </ul>
      {error ? (
        <p className="field-error" role="alert">
          {error}
        </p>
      ) : null}

      <ConfirmDialog
        open={Boolean(toRemove)}
        title={t("subscriptions.confirm.title", { plan: toRemove ? nameOf(toRemove) : "" })}
        description={t("subscriptions.confirm.description", { app: toRemove ? label(toRemove) : "" })}
        confirmLabel={t("subscriptions.confirm.confirm")}
        busyLabel={t("common.removing")}
        tone="danger"
        busy={saving}
        error={removeError}
        onConfirm={() => void remove()}
        onClose={() => {
          if (saving) return;
          setToRemove(null);
          setRemoveError(null);
        }}
      />
    </>
  );
}

/**
 * Settings › Subscriptions › Advanced: the apps the added plans run in, with
 * their versions, the custom agents of config.toml and where the list comes
 * from.
 */
export function AgentAppsRow({ onSettings, onChanged, ...known }: PlatformProps): ReactNode {
  const id = useId();
  const writer = useSettingsWriter(onSettings);
  const { setting, configured, custom, platformOf, label, installed } = platformLookup(known);
  const [error, setError] = useState<string | null>(null);
  const fileValue = setting?.file_value ?? [];

  const reset = async () => {
    const message = await writer.reset(KEY, [KEY], t("agentPlatforms.toast.reset"));
    setError(message);
    if (!message) onChanged();
  };

  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{t("agentPlatforms.label")}</dt>
      <dd>
        {configured.length + custom.length > 0 ? (
          <ul className="agent-platforms" aria-labelledby={`${id}-label`}>
            {configured.map((kind) => (
              <PlatformItem
                key={kind}
                kind={kind}
                label={label(kind)}
                installed={installed(kind)}
                platform={platformOf(kind)}
              />
            ))}
            {custom.map((kind) => (
              <PlatformItem
                key={kind}
                kind={kind}
                label={label(kind)}
                installed={installed(kind)}
                action={
                  <span className="tag-chip" title={t("agentPlatforms.custom.title")}>
                    {t("agentPlatforms.custom.label")}
                  </span>
                }
              />
            ))}
          </ul>
        ) : (
          <p className="agent-platforms__empty">{t("agentPlatforms.empty")}</p>
        )}

        {setting ? (
          <div className="agent-platforms__controls">
            <span className="live-field__source">
              <SettingSourceTag source={setting.source} updatedAt={setting.updated_at} />
              {setting.source === "override" ? (
                <PlainButton
                  className="link-button setting-reset"
                  isDisabled={writer.busy !== null}
                  onClick={() => void reset()}
                  tooltip={t("agentPlatforms.reset.tooltip", {
                    hasList: fileValue.length ? "yes" : "no",
                    list: formatList(fileValue),
                  })}
                  aria-label={t("agentPlatforms.reset.aria", {
                    hasList: fileValue.length ? "yes" : "no",
                    list: formatList(fileValue.map(label)),
                  })}
                >
                  {t("agentPlatforms.reset.label", {
                    hasList: fileValue.length ? "yes" : "no",
                    list: formatList(fileValue.map(label)),
                  })}
                </PlainButton>
              ) : null}
            </span>
          </div>
        ) : null}
        {error ? (
          <p className="field-error live-field__error" role="alert">
            {error}
          </p>
        ) : null}
      </dd>
    </div>
  );
}

function PlatformItem({
  kind,
  label,
  installed,
  platform,
  action,
}: {
  kind: string;
  label: string;
  installed: boolean | undefined;
  /** The built-in platform's version and tested range; absent for a custom agent. */
  platform?: AgentPlatform;
  action?: ReactNode;
}): ReactNode {
  const tested = testedRange(platform?.tested);
  const untested = platform?.compat === "new" || platform?.compat === "old";
  return (
    <li className="agent-platform">
      <AgentBadge kind={kind} label={label} />
      {platform?.container ? (
        <span className="tag-chip">{t("agentPlatforms.installed.container")}</span>
      ) : installed === undefined ? null : (
        <span
          className="tag-chip"
          data-installed={installed}
          title={
            installed
              ? t("agentPlatforms.installed.titleYes")
              : t("agentPlatforms.installed.titleNo")
          }
        >
          {installed ? t("agentPlatforms.installed.yes") : t("agentPlatforms.installed.no")}
        </span>
      )}
      {installed && platform?.version ? (
        <span
          className="tag-chip agent-platform__version"
          data-compat={platform.compat}
          title={tested ? t("agentPlatforms.version.title", { tested }) : undefined}
        >
          {platform.version}
        </span>
      ) : null}
      {tested && !untested ? (
        <span className="agent-platform__tested">{t("agentPlatforms.version.tested", { tested })}</span>
      ) : null}
      {action ? <span className="agent-platform__action">{action}</span> : null}
    </li>
  );
}

/** A warning while the installed app's version is outside the tested range. */
function PlatformCompat({ platform }: { platform?: AgentPlatform }): ReactNode {
  if (!platform?.version || (platform.compat !== "new" && platform.compat !== "old")) return null;
  return (
    <p className="agent-platform__compat" data-compat={platform.compat}>
      <Icon name="warning" size={12} />
      {platform.compat === "new"
        ? t("agentPlatforms.version.newer", { version: platform.version, tested: testedRange(platform.tested) })
        : t("agentPlatforms.version.older", { version: platform.version, min: platform.tested?.min ?? "" })}
    </p>
  );
}
