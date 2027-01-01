import { TextArea } from "@astryxdesign/core/TextArea";
import type { ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { getProjectSandbox, type Project } from "../lib/api";
import { formatList } from "../lib/format";
import { sandboxLevelText, type TaskSandboxDraft } from "../lib/sandbox";
import { SandboxLimitFields } from "./SandboxField";

/**
 * What one new task changes about its project's sandbox: hosts on top, and
 * limits of its own. It says what the task gets without a change and where
 * that comes from. It renders nothing in a project without the sandbox.
 */
export function TaskSandboxFields({ project, value, onChange, disabled }: {
  project: Project | null | undefined;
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
      {data ? (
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
        above={data?.effective}
        levels={{ cpus: level("cpus"), memory: level("memory") }}
        maximum={data?.maximum}
        disabled={disabled}
      />
    </fieldset>
  );
}
