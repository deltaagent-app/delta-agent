import { useSyncExternalStore } from "react";
import { fileThreadProposals } from "../../lib/api";
import { newClientId } from "../../lib/agentChat";
import { createFilingStore, proposalKey, type Filing, type FilingAnchor } from "../../lib/agentProposals";
import { demoScopedKey } from "../../lib/demo";
import { userKey } from "../../lib/modes";

/*
 * The issue drafts a person opened from Agent replies, kept per tab
 * (sessionStorage) so leaving for Work and coming back finds them as they
 * were. Like sends (lib/agentSend.ts), a filing outlives the page that
 * started it: the undo window's timer and the request live in the store
 * (createFilingStore), not in a component. A reload drops both, and the
 * stored filing reads back as an unsent draft, so nothing is ever sent
 * silently.
 */

const BOOK_KEY = "platform.agent-proposals";
const DESTINATION_KEY = "platform.agent-file-project";

export function filingStorageKey(userId?: string): string {
  return userKey(demoScopedKey(BOOK_KEY), userId);
}

export function destinationStorageKey(userId?: string): string {
  return userKey(demoScopedKey(DESTINATION_KEY), userId);
}

const store = createFilingStore({
  read: (owner) => window.sessionStorage.getItem(filingStorageKey(owner || undefined)),
  write: (owner, raw) => window.sessionStorage.setItem(filingStorageKey(owner || undefined), raw),
  file: fileThreadProposals,
  now: () => Date.now(),
  setTimer: (run, ms) => window.setTimeout(run, ms),
  clearTimer: (timer) => window.clearTimeout(timer as number),
});

// A page the browser froze or kept in the back-forward cache runs its
// timers late: file what came due as soon as it is back.
if (typeof window !== "undefined") {
  window.addEventListener("pageshow", () => store.sweep());
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible") store.sweep();
  });
}

/** Forgets the book in memory; the caller clears the stored copy (sign-out). */
export function resetFilings(): void {
  store.reset();
}

/** Renders again whenever a filing changes; loads the person's book first. */
export function useFilings(userId: string | undefined): number {
  store.load(userId ?? "");
  return useSyncExternalStore(store.subscribe, store.version);
}

/** Changes when an answer may have filed something. */
export function useFiledTick(): number {
  return useSyncExternalStore(store.subscribe, store.filedTick);
}

export function filingOf(thread: string, reply: FilingAnchor): Filing | undefined {
  return store.filingOf(thread, reply);
}

export function threadFilings(thread: string): Filing[] {
  return store.threadFilings(thread);
}

/** Stores a filing; null or an empty one drops it. */
export function putFiling(thread: string, reply: FilingAnchor, filing: Filing | null): void {
  store.put(thread, reply, filing);
}

export function newProposalKey(reply: FilingAnchor): string {
  return proposalKey(reply, newClientId().replace(/-/g, "").slice(0, 16));
}

/** Starts the undo window of the single path; the request goes when it ends. */
export function holdFiling(thread: string, reply: FilingAnchor): void {
  store.hold(thread, reply);
}

/** Undo inside the window: the timer stops and nothing was sent. */
export function undoFiling(thread: string, reply: FilingAnchor): void {
  store.undo(thread, reply);
}

/**
 * Sends the selected drafts with the keys they were given: a retry after a
 * partial failure is the failed ones alone, a retry after a lost answer
 * gets the issues already filed back instead of new ones.
 */
export function sendFiling(thread: string, reply: FilingAnchor): Promise<void> {
  return store.send(thread, reply);
}

/** Drops all filings of a thread that is gone. */
export function forgetFilings(thread: string): void {
  store.forget(thread);
}

export function rememberedDestination(userId: string | undefined): string | null {
  try {
    return window.localStorage.getItem(destinationStorageKey(userId));
  } catch {
    return null;
  }
}

export function rememberDestination(userId: string | undefined, projectId: string): void {
  try {
    window.localStorage.setItem(destinationStorageKey(userId), projectId);
  } catch {
    // Not remembered: the first eligible project is offered next time.
  }
}
