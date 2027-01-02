import { movedPath } from "./namedAgents";
import type { Route } from "./router";

export type Mode = "agent" | "work";

export function threadHref(id: string): string {
  return `/agent/${encodeURIComponent(id)}`;
}

export type NavigationScope = Mode | "setup";

/** Only an unqualified launch chooses where to start. Replace it once so
 * refresh and history never consult a later preference. */
export function resolveEntry(
  route: Route,
  session: ModeSession,
  preferred: string | null,
  projects: "loading" | "empty" | "available" | "error",
  admin: boolean,
  demo: boolean,
): { scope: NavigationScope; replace?: string } {
  if (route.name === "conversation") return { scope: "agent" };
  // A retired Work address forwards before anything else is decided. What it
  // was about lives in Agent mode now, so Work never opens for it.
  if (route.name === "moved") return { scope: "agent", replace: route.to };
  if (route.name === "launch") {
    if (demo) return { scope: "setup", replace: "/work" };
    // Setup comes first until there is a project, also in a browser that
    // remembers a mode: it may be from an earlier installation.
    if (admin && projects === "loading") return { scope: "setup" };
    if (admin && projects === "empty") return { scope: "setup", replace: "/work/setup" };
    if (preferred === "agent" || preferred === "work") {
      return { scope: "setup", replace: session[preferred] };
    }
    if (projects === "loading") return { scope: "setup" };
    return { scope: "setup", replace: projects === "available" ? "/work" : "/agent" };
  }
  if (route.name === "setup") {
    return admin ? { scope: "setup" } : { scope: "setup", replace: "/work" };
  }
  if (projects === "loading") return { scope: "setup" };
  // A direct detail link keeps its URL, even if the project's unavailable.
  if (admin && projects === "empty" && route.name !== "task" &&
      route.name !== "issue" && route.name !== "projects-insights") {
    return { scope: "setup", replace: "/work/setup" };
  }
  return { scope: "work" };
}

export function userKey(key: string, userId?: string): string {
  return userId ? `${key}.${userId}` : key;
}

/** A message the person sent that the server has not confirmed yet. Its
 * client ID makes sending it again a safe retry, never a second turn. */
export interface OutboxEntry {
  client_id: string;
  content: string;
  /** The stopped turn this message goes on from. */
  continue_turn?: number;
}

export interface ModeSession {
  agent: string;
  /** The agent new chats are with; "" is the built-in general one. */
  agentId: string;
  work: string;
  title: string;
  drafts: Record<string, string>;
  /** Per thread ID: the send that has not been confirmed. */
  outbox: Record<string, OutboxEntry>;
}

/** Tab-local return addresses and unsent text. Keep a working copy even
 * when private browsing or a full storage quota prevents writes. */
export function readSession(key: string): ModeSession {
  const session: ModeSession = {
    agent: "/agent", agentId: "", work: "/work", title: "", drafts: Object.create(null), outbox: Object.create(null),
  };
  try {
    const saved = JSON.parse(window.sessionStorage.getItem(key) ?? "{}");
    if (typeof saved.agent === "string" && /^\/agent(\/[^/?#]+(\/reports\/[^/?#]+)?)?$/.test(saved.agent)) {
      session.agent = saved.agent;
    }
    if (typeof saved.work === "string" && /^\/[a-z-]+(\/|[?#]|$)/.test(saved.work) &&
        !/^\/agent(\/|[?#]|$)/.test(saved.work)) {
      // An address that forwards to Agent mode is no way back to Work.
      const { pathname, hash } = new URL(saved.work, "http://localhost");
      if (!movedPath(pathname, hash)) session.work = saved.work;
    }
    if (typeof saved.agentId === "string") session.agentId = saved.agentId;
    if (typeof saved.title === "string") session.title = saved.title;
    for (const [id, draft] of Object.entries(saved.drafts ?? {})) {
      if (typeof draft === "string") session.drafts[id] = draft;
    }
    for (const [id, entry] of Object.entries(saved.outbox ?? {})) {
      const { client_id, content, continue_turn } = (entry ?? {}) as Partial<OutboxEntry>;
      if (typeof client_id === "string" && client_id && typeof content === "string" && content) {
        session.outbox[id] = { client_id, content, ...(Number.isInteger(continue_turn) ? { continue_turn } : {}) };
      }
    }
  } catch {
    // An unreadable session starts fresh.
  }
  return session;
}
