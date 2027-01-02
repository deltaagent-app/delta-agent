import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";
import type { ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { getProjectSandbox, type Project, type TaskSandbox } from "../lib/api";
import { formatList } from "../lib/format";
import { sandboxLevelText } from "../lib/sandbox";
import { holdsBelow, taskSandboxHold, type TaskSandboxDraft } from "../lib/taskSandbox";
import { Icon } from "./Icon";
import { KeptFact } from "./KeptSettings";
import { SandboxLimitFields } from "./SandboxField";

/**
 * What one new or queued task changes about its project's sandbox: hosts on
 * top, and limits of its own. It says what the task gets without a change and
 * where that comes from, and for a queued task what it was held down to, which
 * a person takes off here. It renders nothing in a project without the sandbox.
 */
export function TaskSandboxFields({ project, saved, value, onChange, disabled }: {
  project: Project | null | undefined;
  /** What a queued task changes now. */
  saved?: TaskSandbox;
  value: TaskSandboxDraft;
  onChange: (value: TaskSandboxDraft) => void;
  disabled: boolean;
}): ReactNode {
  const id = project?.sandbox ? project.id : "";
  const { data } = useApi((signal) => getProjectSandbox(id, signal), [], { enabled: id !== "", scope: id });
  if (!id) return null;
  /** The effective limit's level: a lowered maximum cuts the project's. */
  const level = (limit: "cpus" | "memory") => {
    const own = data?.settings[limit];
    if (own && own !== data?.effective[limit]) return "maximum";
    return own ? "project" : "server";
  };
  const hold = taskSandboxHold(saved, value);
  const held = Boolean(saved && taskSandboxHold(saved, { ...value, freed: false }));
  /** The limits that count while the fields are empty. */
  const above = data ? { ...data.effective } : undefined;
  const levels = { cpus: level("cpus"), memory: level("memory") };
  for (const limit of ["cpus", "memory"] as const) {
    // Emptying a field that has a value is a change, which ends the hold.
    const most = value.freed || saved?.[limit] ? undefined : saved?.[`max_${limit}`];
    if (above && most && holdsBelow(most, above[limit])) {
      above[limit] = most;
      levels[limit] = "agent";
    }
  }
  const direct = data?.effective.network === "direct";
  const hosts = data?.effective.hosts.map((host) =>
    t("sandbox.from.value", {
      value: host,
      from: sandboxLevelText(data.server.hosts.includes(host) ? "server" : "project"),
    }),
  );
  return (
    <fieldset className="task-sandbox">
      <legend className="form-label">
        {t("taskSandbox.title")} <span className="form-optional">{t("newTaskDialog.optional")}</span>
      </legend>
      <p className="form-hint">{t("taskSandbox.hint")}</p>
      {held ? (
        <div className="task-sandbox__held">
          {hold ? (
            <>
              <p className="form-hint">{t("taskSandbox.held")}</p>
              <dl className="kept-facts">
                <KeptFact label={t("taskSandbox.held.hosts")}>
                  {hold.hosts
                    ? hold.hosts.length
                      ? t("taskSandbox.held.hosts.only", { hosts: formatList(hold.hosts) })
                      : t("taskSandbox.held.hosts.none")
                    : null}
                </KeptFact>
                <KeptFact label={t("sandboxField.cpus.label")}>
                  {hold.cpus ? t("taskSandbox.held.most", { value: hold.cpus }) : null}
                </KeptFact>
                <KeptFact label={t("sandboxField.memory.label")}>
                  {hold.memory ? t("taskSandbox.held.most", { value: hold.memory }) : null}
                </KeptFact>
              </dl>
            </>
          ) : null}
          <div className="kept-settings__foot">
            <p className="form-hint" role="status">
              {value.freed ? t("taskSandbox.held.removed") : t("taskSandbox.held.hint")}
            </p>
            {/* One button, so the focus stays where it was pressed. */}
            <Button
              label={value.freed ? t("taskSandbox.held.undo") : t("taskSandbox.held.remove")}
              variant="ghost"
              size="sm"
              icon={<Icon name={value.freed ? "retry" : "trash"} size={12} />}
              isDisabled={disabled}
              onClick={() => onChange({ ...value, freed: !value.freed })}
            />
          </div>
        </div>
      ) : null}
      {data && !hold?.hosts ? (
        <p className="form-hint form-hint--fixed sandbox-field__from">
          {direct
            ? t("taskSandbox.direct")
            : hosts?.length
              ? t("taskSandbox.hosts", { hosts: formatList(hosts) })
              : t("taskSandbox.noHosts")}
        </p>
      ) : null}
      <TextArea
        label={t("taskSandbox.more.label")}
        description={t("sandboxField.hosts.description")}
        isOptional
        rows={2}
        value={value.hosts}
        onChange={(next) => onChange({ ...value, hosts: next })}
        placeholder="staging.internal:8443"
        isDisabled={disabled}
      />
      <SandboxLimitFields
        cpus={value.cpus}
        memory={value.memory}
        onChange={(next) => onChange({ ...value, ...next })}
        above={above}
        levels={levels}
        maximum={data?.maximum}
        disabled={disabled}
      />
    </fieldset>
  );
}
