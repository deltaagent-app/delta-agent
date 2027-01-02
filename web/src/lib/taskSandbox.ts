import type { SandboxInput, TaskSandbox } from "./api";

/** Hosts as people type them: one per line, or with commas or spaces. */
export function parseHosts(text: string): string[] {
  return [...new Set(text.split(/[\s,]+/).filter(Boolean))];
}

/** What one task changes, as its form holds it. */
export interface TaskSandboxDraft {
  hosts: string;
  cpus: string;
  memory: string;
  /** Takes off what a queued task was held down to. */
  freed?: boolean;
}

export const emptyTaskSandbox: TaskSandboxDraft = { hosts: "", cpus: "", memory: "" };

/** What a queued task changes now, as its edit form starts. */
export function taskSandboxDraft(saved: TaskSandbox | undefined): TaskSandboxDraft {
  return { hosts: (saved?.hosts ?? []).join("\n"), cpus: saved?.cpus ?? "", memory: saved?.memory ?? "" };
}

/** What a task is held down to, below its project. */
export interface TaskSandboxHold {
  /** No more than these hosts; empty is none. */
  hosts?: string[];
  cpus?: string;
  memory?: string;
}

/**
 * What still holds the task down when the draft is saved, null for nothing. A
 * limit that somebody sets takes the place of the one it was held down to.
 */
export function taskSandboxHold(saved: TaskSandbox | undefined, draft: TaskSandboxDraft): TaskSandboxHold | null {
  if (!saved || draft.freed) return null;
  const hold = {
    ...(saved.only_hosts ? { hosts: saved.only_hosts } : {}),
    ...(saved.max_cpus && draft.cpus.trim() === (saved.cpus ?? "") ? { cpus: saved.max_cpus } : {}),
    ...(saved.max_memory && draft.memory.trim() === (saved.memory ?? "") ? { memory: saved.max_memory } : {}),
  };
  return Object.keys(hold).length ? hold : null;
}

/** What the edit form of a queued task changes, undefined for nothing. */
export function taskSandboxChange(saved: TaskSandbox | undefined, draft: TaskSandboxDraft): SandboxInput | undefined {
  const before = taskSandboxDraft(saved);
  const hosts = parseHosts(draft.hosts);
  const cpus = draft.cpus.trim();
  const memory = draft.memory.trim();
  const change = {
    ...(draft.freed && saved?.only_hosts ? { all_hosts: true } : {}),
    ...(hosts.join("\n") === parseHosts(before.hosts).join("\n") ? {} : { hosts }),
    // Naming a limit, also the same one, takes off what held it down.
    ...(cpus !== before.cpus || (draft.freed && saved?.max_cpus) ? { cpus } : {}),
    ...(memory !== before.memory || (draft.freed && saved?.max_memory) ? { memory } : {}),
  };
  return Object.keys(change).length ? change : undefined;
}

/** A limit as a number to compare: CPUs, or bytes for 512M and 8G. */
function limitSize(limit: string): number {
  const unit = "KMGT".indexOf(limit.trim().slice(-1).toUpperCase());
  return Number.parseFloat(limit) * 1024 ** (unit + 1);
}

/** Whether a task held down to hold gets less than limit; no limit is the most. */
export function holdsBelow(hold: string, limit: string | undefined): boolean {
  return !limit || limitSize(hold) < limitSize(limit);
}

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
