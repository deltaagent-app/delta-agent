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
import { Selector } from "@astryxdesign/core/Selector";

const KEY = "agents.allowed";

/*
 * The agent platforms tasks may use. Nothing is linked because it happens to
 * be installed: a platform is added here (or listed in config.toml's
 * [agents] allowed), and only added platforms run tasks and show their usage
 * in the top bar. Each change is a live settings override.
 */
export function AgentPlatformsRow({
  settings,
  agents,
  platforms,
  onSettings,
  onChanged,
}: {
  settings: Settings;
  /** GET /api/agents: the configured agents, for a custom kind's PATH state. */
  agents?: AgentInfo[];
  /** GET /api/agents platforms; undefined on an older server or while loading. */
  platforms?: AgentPlatform[];
  onSettings: (settings: Settings) => void;
  /** A platform was added or removed: refetch what depends on the list. */
  onChanged: () => void;
}): ReactNode {
  const id = useId();
  const writer = useSettingsWriter(onSettings);
  const setting = settings.editable?.[KEY];
  const configured = setting?.value ?? settings.allowed_agents;
  // Custom kinds come from [[agents.custom]]: configured by definition.
  const custom = settings.allowed_agents.filter((kind) => !configured.includes(kind));
  const addable = (platforms ?? []).filter((platform) => !configured.includes(platform.kind));

  const [choice, setChoice] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [toRemove, setToRemove] = useState<string | null>(null);
  const [removeError, setRemoveError] = useState<string | null>(null);

  // The picker stays on a platform that can still be added.
  const selected = addable.some((platform) => platform.kind === choice)
    ? choice
    : (addable[0]?.kind ?? "");

  const label = (kind: string) =>
    platforms?.find((platform) => platform.kind === kind)?.label ??
    agents?.find((agent) => agent.kind === kind)?.label ??
    agentLabel(kind);
  const installed = (kind: string): boolean | undefined =>
    platforms?.find((platform) => platform.kind === kind)?.installed ??
    agents?.find((agent) => agent.kind === kind)?.installed;
  const platformOf = (kind: string): AgentPlatform | undefined =>
    platforms?.find((platform) => platform.kind === kind);

  const add = async () => {
    if (!selected || writer.busy) return;
    const name = label(selected);
    const message = await writer.apply(
      KEY,
      { [KEY]: [...configured, selected] },
      t("agentPlatforms.toast.added", { name }),
    );
    setError(message);
    if (!message) onChanged();
  };

  const remove = async () => {
    if (!toRemove || writer.busy) return;
    const name = label(toRemove);
    const message = await writer.apply(
      KEY,
      { [KEY]: configured.filter((kind) => kind !== toRemove) },
      t("agentPlatforms.toast.removed", { name }),
    );
    if (message) {
      setRemoveError(message);
      return;
    }
    setToRemove(null);
    setRemoveError(null);
    onChanged();
  };

  const reset = async () => {
    const message = await writer.reset(KEY, [KEY], t("agentPlatforms.toast.reset"));
    setError(message);
    if (!message) onChanged();
  };

  const fileValue = setting?.file_value ?? [];
  const saving = writer.busy === KEY;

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
                action={
                  setting ? (
                    <PlainButton
                      label={t("common.remove")}
                      className="link-button"
                      isDisabled={writer.busy !== null}
                      aria-label={t("agentPlatforms.remove.aria", { name: label(kind) })}
                      onClick={() => {
                        setRemoveError(null);
                        setToRemove(kind);
                      }}
                    />
                  ) : null
                }
              />
            ))}
            {custom.map((kind) => (
              <PlatformItem
                key={kind}
                kind={kind}
                label={label(kind)}
                installed={installed(kind)}
                action={
                  <span
                    className="tag-chip"
                    title={t("agentPlatforms.custom.title")}
                  >
                    {t("agentPlatforms.custom.label")}
                  </span>
                }
              />
            ))}
          </ul>
        ) : (
          <p className="agent-platforms__empty">
            {t("agentPlatforms.empty")}
          </p>
        )}

        {setting ? (
          <div className="agent-platforms__controls">
            {addable.length ? (
              <form
                className="agent-platforms__add"
                onSubmit={(event) => {
                  event.preventDefault();
                  void add();
                }}
              >
                <Selector
                  label={t("agentPlatforms.add.selectLabel")}
                  isLabelHidden
                  size="sm"
                  containerClassName="agent-platforms__select"
                  value={selected}
                  isDisabled={writer.busy !== null}
                  onChange={(value) => {
                    setChoice(value);
                    setError(null);
                  }}
                  options={addable.map((platform) => ({
                    value: platform.kind,
                    label: platform.installed
                      ? platform.label
                      : t("agentPlatforms.option.notOnPath", { label: platform.label }),
                  }))}
                />
                <Button
                  label={saving ? t("common.saving") : t("agentPlatforms.add.button")}
                  variant={configured.length ? "secondary" : "primary"}
                  size="sm"
                  type="submit"
                  isDisabled={!selected || writer.busy !== null}
                  aria-busy={saving}
                />
              </form>
            ) : platforms ? (
              <span className="agent-platforms__all">{t("agentPlatforms.add.all")}</span>
            ) : null}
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

      <ConfirmDialog
        open={Boolean(toRemove)}
        title={
          toRemove
            ? t("agentPlatforms.confirm.title", { name: label(toRemove) })
            : t("agentPlatforms.confirm.titleFallback")
        }
        description={t("agentPlatforms.confirm.description")}
        confirmLabel={t("agentPlatforms.confirm.confirm")}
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
  action: ReactNode;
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
      <span className="agent-platform__action">{action}</span>
      {untested && platform?.version ? (
        <p className="agent-platform__compat" data-compat={platform.compat}>
          <Icon name="warning" size={12} />
          {platform.compat === "new"
            ? t("agentPlatforms.version.newer", { version: platform.version, tested })
            : t("agentPlatforms.version.older", { version: platform.version, min: platform.tested?.min ?? "" })}
        </p>
      ) : null}
    </li>
  );
}
