import { Banner } from "@astryxdesign/core/Banner";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { TextArea } from "@astryxdesign/core/TextArea";
import type { ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { getProjectContainerImage, getProjectSandbox, type SandboxView } from "../lib/api";
import { TextInput } from "../lib/astryx";
import { sandboxLevelText, type SandboxDraft } from "../lib/sandbox";
import { isAdmin, useViewer } from "../lib/viewer";

/** The limit that holds while a field is empty, with its level, and the most it takes. */
function limitHint(above: string | undefined, level: string, maximum: string | undefined): string {
  const now = above
    ? t("sandbox.from.value", { value: above, from: sandboxLevelText(level) })
    : t("sandboxField.limit.none");
  return maximum
    ? t("sandboxField.limit.hintMax", { value: now, maximum })
    : t("sandboxField.limit.hint", { value: now });
}

/** CPUs and memory side by side; empty follows the level above. */
export function SandboxLimitFields({ cpus, memory, onChange, above, levels, maximum, disabled }: {
  cpus: string;
  memory: string;
  onChange: (next: { cpus?: string; memory?: string }) => void;
  above?: { cpus?: string; memory?: string };
  /** Where each limit of above comes from. */
  levels: { cpus: string; memory: string };
  maximum?: SandboxView["maximum"];
  disabled: boolean;
}): ReactNode {
  return (
    <div className="sandbox-field__limits">
      <TextInput
        label={t("sandboxField.cpus.label")}
        description={above ? limitHint(above.cpus, levels.cpus, maximum?.cpus) : undefined}
        isOptional
        value={cpus}
        onChange={(value) => onChange({ cpus: value })}
        placeholder={above?.cpus}
        isDisabled={disabled}
      />
      <TextInput
        label={t("sandboxField.memory.label")}
        description={above ? limitHint(above.memory, levels.memory, maximum?.memory) : undefined}
        isOptional
        value={memory}
        onChange={(value) => onChange({ memory: value })}
        placeholder={above?.memory}
        isDisabled={disabled}
      />
    </div>
  );
}

/**
 * Whether the project's new tasks run in the sandbox, and the hosts and limits
 * they get there on top of the server's. An admin changes them; everyone else
 * reads them. Without containers a start needs bubblewrap on the server itself
 * and a network through the gateway, and fails elsewhere, so the field says
 * when they are off.
 */
export function SandboxField({ projectId, value, onChange, personal, onPersonalChange, disabled }: {
  projectId: string;
  value: SandboxDraft;
  onChange: (value: SandboxDraft) => void;
  /** The person's own instructions and skills come along, read-only. */
  personal: boolean;
  onPersonalChange: (value: boolean) => void;
  disabled: boolean;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const options = { enabled: value.enabled, scope: projectId };
  const image = useApi((signal) => getProjectContainerImage(projectId, signal), [], options);
  const view = useApi((signal) => getProjectSandbox(projectId, signal), [], options);
  const off = disabled || !admin;
  const set = (next: Partial<SandboxDraft>) => onChange({ ...value, ...next });
  const server = view.data?.server;
  return (
    <div className="sandbox-field">
      <CheckboxInput
        size="sm"
        label={t("sandboxField.label")}
        description={admin ? t("sandboxField.description") : t("sandboxField.descriptionAdmin")}
        value={value.enabled}
        onChange={(enabled) => set({ enabled })}
        isDisabled={off}
        className="checkbox-row"
      />
      {value.enabled ? (
        <CheckboxInput
          size="sm"
          label={t("sandboxField.personal.label")}
          description={t("sandboxField.personal.description")}
          value={personal}
          onChange={onPersonalChange}
          isDisabled={disabled || !admin}
          className="checkbox-row"
        />
      ) : null}
      <div aria-live="polite">
        {value.enabled && image.data && !image.data.enabled ? (
          <p className="sandbox-field__warning">{t("sandboxField.noContainers")}</p>
        ) : null}
      </div>
      {value.enabled ? (
        <div className="sandbox-field__settings">
          <Selector
            label={t("sandboxField.network.label")}
            description={value.direct ? undefined : t("sandboxField.network.gatewayHint")}
            value={value.direct ? "direct" : "gateway"}
            onChange={(next) => set({ direct: next === "direct" })}
            isDisabled={off}
            options={[
              { value: "gateway", label: t("sandboxField.network.gateway") },
              { value: "direct", label: t("sandboxField.network.direct") },
            ]}
          />
          {value.direct ? (
            <Banner
              status="warning"
              title={t("sandboxField.network.directTitle")}
              description={image.data && !image.data.enabled
                ? t("sandboxField.network.directNoContainers")
                : t("sandboxField.network.directHint")}
            />
          ) : null}
          <TextArea
            label={t("sandboxField.hosts.label")}
            description={t("sandboxField.hosts.description")}
            isOptional
            rows={3}
            value={value.hosts}
            onChange={(hosts) => set({ hosts })}
            placeholder={"registry.example.com\ndb.internal:5432"}
            isDisabled={off}
          />
          {server ? (
            <p className="form-hint form-hint--fixed sandbox-field__from">
              {server.hosts.length
                ? t("sandboxField.hosts.server", { hosts: server.hosts.join(", ") })
                : t("sandboxField.hosts.serverNone")}
            </p>
          ) : null}
          <SandboxLimitFields
            cpus={value.cpus}
            memory={value.memory}
            onChange={set}
            above={server}
            levels={{ cpus: "server", memory: "server" }}
            maximum={view.data?.maximum}
            disabled={off}
          />
        </div>
      ) : null}
    </div>
  );
}
