import { t } from "../i18n";
import type { SandboxInput, SandboxSettings } from "./api";

/** Hosts as people type them: one per line, or with commas or spaces. */
export function parseHosts(text: string): string[] {
  return [...new Set(text.split(/[\s,]+/).filter(Boolean))];
}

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

/** What one new task changes, as its form holds it. */
export interface TaskSandboxDraft {
  hosts: string;
  cpus: string;
  memory: string;
}

export const emptyTaskSandbox: TaskSandboxDraft = { hosts: "", cpus: "", memory: "" };

/** The draft as a request takes it, undefined where it changes nothing. */
export function taskSandboxInput(draft: TaskSandboxDraft): SandboxInput | undefined {
  const hosts = parseHosts(draft.hosts);
  const input = {
    ...(hosts.length ? { hosts } : {}),
    ...(draft.cpus.trim() ? { cpus: draft.cpus.trim() } : {}),
    ...(draft.memory.trim() ? { memory: draft.memory.trim() } : {}),
  };
  return Object.keys(input).length ? input : undefined;
}
