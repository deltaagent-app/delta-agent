import { t } from "../i18n";
import type { SandboxSettings } from "./api";
import { parseHosts } from "./taskSandbox";

/** Where a host or limit comes from. A word of a newer server is shown as is. */
export function sandboxLevelText(level: string): string {
  switch (level) {
    case "server": return t("sandbox.from.server");
    case "project": return t("sandbox.from.project");
    case "task": return t("sandbox.from.task");
    case "maximum": return t("sandbox.from.maximum");
    case "agent": return t("sandbox.from.agent");
  }
  return level;
}

/** A project's sandbox settings as its form holds them. */
export interface SandboxDraft {
  enabled: boolean;
  hosts: string;
  cpus: string;
  memory: string;
  direct: boolean;
}

export function sandboxDraft(enabled: boolean, settings?: SandboxSettings): SandboxDraft {
  return {
    enabled,
    hosts: (settings?.hosts ?? []).join("\n"),
    cpus: settings?.cpus ?? "",
    memory: settings?.memory ?? "",
    direct: settings?.network === "direct",
  };
}

/** What the draft changes, null for nothing. */
export function sandboxChange(
  draft: SandboxDraft,
  saved: SandboxDraft,
): (Partial<SandboxSettings> & { enabled?: boolean }) | null {
  const hosts = parseHosts(draft.hosts);
  const change = {
    ...(draft.enabled === saved.enabled ? {} : { enabled: draft.enabled }),
    ...(hosts.join("\n") === parseHosts(saved.hosts).join("\n") ? {} : { hosts }),
    ...(draft.cpus.trim() === saved.cpus ? {} : { cpus: draft.cpus.trim() }),
    ...(draft.memory.trim() === saved.memory ? {} : { memory: draft.memory.trim() }),
    ...(draft.direct === saved.direct ? {} : { network: draft.direct ? "direct" : "" }),
  };
  return Object.keys(change).length ? change : null;
}
