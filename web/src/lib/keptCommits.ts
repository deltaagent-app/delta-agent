import type { KeptCommit, KeptCommits } from "./api";

/** A commit id as Delta Agent shows it. */
export const shortCommit = (id?: string): string => (id ?? "").slice(0, 8);

/** What a person can do with a kept commit now. */
export function keptChoices(kept: KeptCommits, operates: boolean): { use: boolean; drop: boolean } {
  const free = operates && !kept.busy;
  return { use: free && !kept.refused, drop: free };
}

/** How many kept commits hold the task back. */
export const waitingKept = (kept: KeptCommits | null): number =>
  kept?.commits.filter(({ waiting }) => waiting).length ?? 0;

/** The commit that the keyboard goes on to once another is settled. */
export function nextKept(commits: KeptCommit[], settled: string): string | undefined {
  const at = commits.findIndex(({ commit }) => commit === settled);
  return (commits[at + 1] ?? commits[at - 1])?.commit;
}
