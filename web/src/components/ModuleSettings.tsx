import { useId, useState, type ReactNode } from "react";
import { Selector } from "@astryxdesign/core/Selector";
import { Switch } from "@astryxdesign/core/Switch";
import {
  errorMessage,
  updateProject,
  type ModuleInfo,
  type ModuleKey,
  type Project,
  type Settings,
} from "../lib/api";
import { moduleAgentsNote, moduleDescription, moduleLabel, moduleOn } from "../lib/modules";
import { t } from "../i18n";
import { formatList } from "../lib/format";
import { useProject } from "../lib/project";
import { toast } from "../hooks/useToasts";
import { Icon } from "./Icon";
import { SettingSourceTag, useSettingsWriter } from "./LiveSettings";
import { PlainButton } from "../lib/astryx";
import { ErrorText } from "./ErrorText";

const KEY = "modules.enabled";

type ProjectChoice = "" | "on" | "off";

/**
 * Settings › Modules: one switch per optional module for every
 * project, and the selected project's own choice beside it. A module that is
 * off disappears from the rail and the dialogs, its instructions are not
 * sent to agents and it starts no work. Nothing is deleted.
 */
export function ModulesPanel({
  settings,
  onSettings,
}: {
  settings: Settings;
  onSettings: (settings: Settings) => void;
}): ReactNode {
  const { project, reload } = useProject();
  const writer = useSettingsWriter(onSettings);
  const [projectBusy, setProjectBusy] = useState<ModuleKey | null>(null);
  const [error, setError] = useState<string | null>(null);
  const setting = settings.editable?.[KEY];
  const catalog = settings.modules ?? [];
  if (!setting || catalog.length === 0) return null;

  const everywhere = new Set<ModuleKey>(setting.value);
  const switches = project?.modules ?? {};
  const onHere = catalog.filter((module) => moduleOn(project, module.key)).length;
  const busy = writer.busy !== null || projectBusy !== null;

  const setEverywhere = async (module: ModuleInfo, on: boolean) => {
    const next = catalog
      .map((item) => item.key)
      .filter((key) => (key === module.key ? on : everywhere.has(key)));
    const message = await writer.apply(
      KEY,
      { [KEY]: next },
      t("moduleSettings.toast.everywhere", {
        module: moduleLabel(module.key),
        state: on ? "on" : "off",
      }),
    );
    setError(message);
    // The rail reads the project's effective set: fetch it now rather than
    // at the next debounced refresh.
    if (!message) void reload();
  };

  const setHere = async (current: Project, module: ModuleInfo, choice: ProjectChoice) => {
    const next: Partial<Record<ModuleKey, boolean>> = { ...switches };
    if (choice === "") delete next[module.key];
    else next[module.key] = choice === "on";
    setProjectBusy(module.key);
    setError(null);
    try {
      await updateProject(current.id, { modules: next });
      await reload();
      toast.success(
        choice === ""
          ? t("moduleSettings.toast.follows", { module: moduleLabel(module.key), project: current.name })
          : t("moduleSettings.toast.here", {
              module: moduleLabel(module.key),
              state: choice,
              project: current.name,
            }),
      );
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setProjectBusy(null);
    }
  };

  const reset = async () => {
    const message = await writer.reset(KEY, [KEY], t("moduleSettings.toast.reset"));
    setError(message);
    if (!message) void reload();
  };

  return (
    <section className="settings-panel" id="modules" aria-labelledby="settings-modules">
      <div className="settings-panel__head">
        <h2 className="settings-panel__title" id="settings-modules" tabIndex={-1}>
          {t("moduleSettings.title")}
        </h2>
        <span className="settings-panel__tag">
          {project
            ? t("moduleSettings.tag.project", { on: onHere, total: catalog.length, project: project.name })
            : t("moduleSettings.tag.all", { on: everywhere.size, total: catalog.length })}
        </span>
      </div>
      <p className="settings-note settings-note--lead">
        {t("moduleSettings.lead")}
      </p>
      <div className="modules-source">
        <span>{t("moduleSettings.everywhere.label")}</span>
        <SettingSourceTag source={setting.source} updatedAt={setting.updated_at} />
        {setting.source === "override" ? (
          <PlainButton
            className="link-button setting-reset"
            isDisabled={busy}
            onClick={() => void reset()}
            tooltip={
              setting.file_value.length
                ? t("moduleSettings.reset.tooltip", {
                    list: formatList(setting.file_value.map((key) => moduleLabel(key))),
                  })
                : t("moduleSettings.reset.tooltipNone")
            }
          >
            {t("moduleSettings.reset.label")}
          </PlainButton>
        ) : null}
      </div>
      {error ? (
        <p className="field-error" role="alert">
          <ErrorText message={error} />
        </p>
      ) : null}
      <ul className="modules-list">
        {catalog.map((module) => (
          <ModuleRow
            key={module.key}
            module={module}
            project={project}
            everywhere={everywhere.has(module.key)}
            choice={module.key in switches ? (switches[module.key] ? "on" : "off") : ""}
            savingEverywhere={writer.busy === KEY}
            savingHere={projectBusy === module.key}
            disabled={busy}
            onEverywhere={(on) => void setEverywhere(module, on)}
            onHere={(choice) => (project ? void setHere(project, module, choice) : undefined)}
          />
        ))}
      </ul>
    </section>
  );
}

function ModuleRow({
  module,
  project,
  everywhere,
  choice,
  savingEverywhere,
  savingHere,
  disabled,
  onEverywhere,
  onHere,
}: {
  module: ModuleInfo;
  project: Project | null;
  everywhere: boolean;
  choice: ProjectChoice;
  savingEverywhere: boolean;
  savingHere: boolean;
  disabled: boolean;
  onEverywhere: (on: boolean) => void;
  onHere: (choice: ProjectChoice) => void;
}): ReactNode {
  const id = useId();
  const on = project ? moduleOn(project, module.key) : everywhere;
  return (
    <li className="module-row" data-on={on}>
      <div className="module-row__copy">
        <p className="module-row__title" id={`${id}-title`}>
          <span className="runtime-state" data-on={on}>
            {on ? (
              <Icon name="check" size={14} className="runtime-state__mark" />
            ) : (
              <span className="runtime-state__mark runtime-state__mark--off" aria-hidden="true">
                —
              </span>
            )}
            {moduleLabel(module.key)}
          </span>
          <span className="sr-only">
            {t("moduleSettings.row.state", {
              state: on ? "on" : "off",
              hasProject: project ? "yes" : "no",
              project: project?.name ?? "",
            })}
          </span>
        </p>
        <p className="module-row__description" id={`${id}-description`}>
          {moduleDescription(module)}
        </p>
        {moduleAgentsNote(module) ? (
          <p className="module-row__agents">
            <Icon name="agents" size={12} />
            <span>{moduleAgentsNote(module)}</span>
          </p>
        ) : null}
      </div>
      <div className="module-row__controls">
        <div className="module-row__control">
          <span className="module-row__control-label" id={`${id}-everywhere`}>
            {t("moduleSettings.row.everywhere")}
          </span>
          <Switch
            label={t("moduleSettings.row.switchLabel", { module: moduleLabel(module.key) })}
            isLabelHidden
            size="sm"
            value={everywhere}
            aria-describedby={`${id}-description`}
            isLoading={savingEverywhere}
            isDisabled={disabled}
            onChange={onEverywhere}
          />
        </div>
        {project ? (
          <Selector
            label={t("moduleSettings.row.inProject", { project: project.name })}
            size="sm"
            containerClassName="module-row__here"
            value={choice}
            isDisabled={disabled}
            isLoading={savingHere}
            onChange={(value) => onHere(value as ProjectChoice)}
            options={[
              {
                value: "",
                label: t("moduleSettings.row.same", { state: everywhere ? "on" : "off" }),
              },
              { value: "on", label: t("moduleSettings.row.on") },
              { value: "off", label: t("moduleSettings.row.off") },
            ]}
          />
        ) : null}
      </div>
    </li>
  );
}
