import type { SandboxChange } from "./api";

/* What changes when a project goes to the sandbox or the host, without words (sandboxMove.ts has those). */

/** The order groups of changes are shown in. */
const KINDS = ["project", "template", "profile", "schedule", "trigger", "rule", "settled"] as const;
export type ChangeGroupKind = (typeof KINDS)[number];

function groupOf(kind: string): ChangeGroupKind {
  switch (kind) {
    case "template":
    case "profile":
    case "schedule":
    case "trigger":
    case "rule":
      return kind;
    case "folder_trust":
    case "agent_notice":
      return "settled";
  }
  return "project";
}

/** The changes by what they are about, each group in the order the server sent. */
export function changeGroups(changes: SandboxChange[]): { kind: ChangeGroupKind; changes: SandboxChange[] }[] {
  return KINDS.map((kind) => ({ kind, changes: changes.filter((change) => groupOf(change.kind) === kind) }))
    .filter((group) => group.changes.length > 0);
}

/** One row's key; a rule can give both itself and its host or tools. */
export const changeKey = (change: SandboxChange): string => [change.kind, change.id, change.agent, change.effect].join(" ");

/** The mode a stored value stands for: an empty one is the kind's own default. */
export function storedMode(kind: string, mode: string): string {
  if (mode) return mode;
  if (kind === "project_unattended") return "sandbox";
  return kind === "project_default" || kind === "schedule" || kind === "trigger" ? "cli" : "";
}

/** Whether the row holds a permission mode. */
export const hasMode = (change: SandboxChange): boolean => !["rule", "folder_trust", "agent_notice"].includes(change.kind);

/** The rows that still need a mode from the admin. */
export function openChoices(changes: SandboxChange[], chosen: Record<string, string>): SandboxChange[] {
  return changes.filter((change) => change.choose && !chosen[changeKey(change)]);
}

/** The rows that work in Full auto on the host after this change, where nothing holds them. */
export function fullOnHost({ from, to, changes }: { from: string; to: string; changes: SandboxChange[] }): number {
  return to === "host" && from !== to ? changes.filter((change) => hasMode(change) && !change.off && change.to === "full").length : 0;
}
