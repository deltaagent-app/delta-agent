import { useSyncExternalStore } from "react";
import { startThreadTurn, type AgentMessage } from "./api";
import { newClientId } from "./agentChat";
import type { ModeSession, OutboxEntry } from "./modes";

/*
 * Sends outlive the page that started them: a person can switch to Work or
 * another thread while a send is on the wire. The unconfirmed text waits in
 * the tab's session outbox (modes.ts), so a reload or a failure keeps it,
 * and sending it again reuses its client ID: the server answers a repeat
 * with the turn it already started instead of a second paid request.
 */

const sending = new Set<string>();
const failures = new Map<string, unknown>();
/** The opener a send returned, until the thread's own read includes it. */
const landed = new Map<string, AgentMessage>();
const listeners = new Set<() => void>();
let version = 0;

function changed(): void {
  version++;
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

/** Renders again whenever a send starts, lands or fails. */
export function useSends(): number {
  return useSyncExternalStore(subscribe, () => version);
}

export type OutboxState = OutboxEntry & ({ kind: "sending" } | { kind: "failed"; error: unknown });

/** The thread's unconfirmed send, unless its messages already hold it. */
export function outboxState(
  session: ModeSession,
  threadId: string,
  messages: readonly AgentMessage[] | undefined,
): OutboxState | null {
  const entry = session.outbox[threadId];
  if (!entry) return null;
  if (messages?.some((message) => message.client_id === entry.client_id)) return null;
  if (sending.has(entry.client_id)) return { kind: "sending", ...entry };
  return { kind: "failed", ...entry, error: failures.get(entry.client_id) };
}

/** Drops a confirmed or abandoned entry. */
export function clearOutbox(session: ModeSession, save: () => void, threadId: string, clientId?: string): void {
  const entry = session.outbox[threadId];
  if (!entry || (clientId && entry.client_id !== clientId)) return;
  delete session.outbox[threadId];
  failures.delete(entry.client_id);
  save();
  changed();
}

/** Drops the unsent text and the sends of a thread that is gone. */
export function forgetThread(session: ModeSession, save: () => void, threadId: string): void {
  delete session.drafts[threadId];
  landed.delete(threadId);
  clearOutbox(session, save, threadId);
  save();
}

/** The opener the server returned for this thread, while its read lags. */
export function landedOpener(threadId: string, messages: readonly AgentMessage[] | undefined): AgentMessage | null {
  const opener = landed.get(threadId);
  if (!opener) return null;
  if (messages?.some((message) => message.seq >= opener.seq)) {
    landed.delete(threadId);
    return null;
  }
  return opener;
}

/**
 * Sends one message. Pass the client ID of an unconfirmed entry to retry it
 * safely; leave it out for a new message (a retry of a failed or stopped
 * turn is a new message too). `continueTurn` names a stopped turn to go on from.
 */
export async function sendMessage(
  session: ModeSession,
  save: () => void,
  threadId: string,
  content: string,
  clientId: string = newClientId(),
  continueTurn?: number,
): Promise<AgentMessage> {
  const entry: OutboxEntry = { client_id: clientId, content, ...(continueTurn ? { continue_turn: continueTurn } : {}) };
  session.outbox[threadId] = entry;
  save();
  sending.add(clientId);
  failures.delete(clientId);
  changed();
  try {
    const opener = await startThreadTurn(threadId, entry);
    landed.set(threadId, opener);
    if (session.outbox[threadId]?.client_id === clientId) {
      delete session.outbox[threadId];
      save();
    }
    return opener;
  } catch (error) {
    failures.set(clientId, error);
    throw error;
  } finally {
    sending.delete(clientId);
    changed();
  }
}
