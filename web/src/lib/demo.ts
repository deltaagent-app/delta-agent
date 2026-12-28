import { useSyncExternalStore } from "react";
import type { MessageKey } from "../i18n";
import { isMockMode, mockModeBuiltIn, setMockMode } from "./api";

/**
 * The demo: the panel running on its built-in fixtures (mock mode,
 * lib/mock.ts) in this browser tab, with a guided tour of the main flows. It
 * needs no agent CLI, no repository and nothing from the server: every
 * request is answered in the tab, and nothing it does leaves it. The
 * fixtures are a made-up team's projects (atlas-api, pulse-web).
 *
 * ?demo=1 opens it with the tour; the setup wizard and the sign-in screen
 * link there. It stays on for the tab until it is left. `npm run build:demo`
 * makes a build that is only the demo, for static hosting: it has no server
 * to leave the demo for, and its tour opens on arrival.
 */

export interface TourStop {
  key: string;
  /** Where the stop takes the panel. */
  path: string;
  title: MessageKey;
  body: MessageKey;
}

/**
 * The tour's stops, in order. Their paths name fixtures of lib/mock.ts: the
 * OAuth task held on an approval (TASK_IDS.oauth), the CLI flags task in
 * review with a worktree (TASK_IDS.flags) and its launch page artifact.
 */
export const TOUR_STOPS: readonly TourStop[] = [
  { key: "board", path: "/work", title: "demoTour.board.title", body: "demoTour.board.body" },
  {
    key: "dialog",
    path: "/tasks/tsk_01JCN3K7QW4M2Z9V6B8X1A5D7F#approval",
    title: "demoTour.dialog.title",
    body: "demoTour.dialog.body",
  },
  {
    key: "review",
    path: "/tasks/tsk_01JCN6QATZ7Q5C2Y9E1A4D8G0J#changes",
    title: "demoTour.review.title",
    body: "demoTour.review.body",
  },
  { key: "branches", path: "/branches", title: "demoTour.branches.title", body: "demoTour.branches.body" },
  {
    key: "artifact",
    path: "/artifacts/art_01JCT1A2B3C4D5E6F7G8H9J0K1",
    title: "demoTour.artifact.title",
    body: "demoTour.artifact.body",
  },
  { key: "issues", path: "/issues", title: "demoTour.issues.title", body: "demoTour.issues.body" },
  {
    key: "automations",
    path: "/automations",
    title: "demoTour.automations.title",
    body: "demoTour.automations.body",
  },
  { key: "next", path: "/work", title: "demoTour.next.title", body: "demoTour.next.body" },
];

export interface TourState {
  open: boolean;
  /** Index into TOUR_STOPS. */
  step: number;
}

const TOUR_KEY = "platform.demo-tour";
const CLOSED: TourState = { open: false, step: 0 };

let tour: TourState = readTour();
const listeners = new Set<() => void>();

function readTour(): TourState {
  if (typeof window === "undefined") return CLOSED;
  try {
    const raw = window.sessionStorage.getItem(TOUR_KEY);
    if (raw) {
      const parsed = JSON.parse(raw) as Partial<TourState>;
      const step = Number(parsed.step);
      return {
        open: parsed.open === true,
        step: Number.isInteger(step) && step >= 0 && step < TOUR_STOPS.length ? step : 0,
      };
    }
    // Arriving through ?demo=1, or at the hosted demo build, starts the
    // tour; a reload keeps its place.
    if (
      import.meta.env.VITE_DEMO === "1" ||
      new URLSearchParams(window.location.search).get("demo") === "1"
    ) {
      const opened = { open: true, step: 0 };
      window.sessionStorage.setItem(TOUR_KEY, JSON.stringify(opened));
      return opened;
    }
  } catch {
    // Without storage the tour still works for this page load.
  }
  return CLOSED;
}

function writeTour(next: TourState): void {
  tour = next;
  try {
    window.sessionStorage.setItem(TOUR_KEY, JSON.stringify(next));
  } catch {
    // The tour keeps its place in memory.
  }
  for (const listener of listeners) listener();
}

export function useDemoTour(): TourState {
  return useSyncExternalStore(
    (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    () => tour,
    () => CLOSED,
  );
}

/** Show the tour at step (default: where it was). */
export function openTour(step?: number): void {
  writeTour({ open: true, step: step ?? tour.step });
}

export function closeTour(): void {
  writeTour({ ...tour, open: false });
}

export function goToStop(step: number): void {
  writeTour({ open: true, step: Math.max(0, Math.min(TOUR_STOPS.length - 1, step)) });
}

/** The panel is the demo. */
export function inDemo(): boolean {
  return isMockMode();
}

/** Open the demo in this tab, with the tour at its first stop. */
export function enterDemo(): void {
  writeTour({ open: true, step: 0 });
  setMockMode(true, "/work");
}

/** The demo can be left: it was entered in a panel that has a server. */
export function canLeaveDemo(): boolean {
  return !mockModeBuiltIn();
}

/** Leave the demo for the real panel, at its dashboard. */
export function leaveDemo(): void {
  try {
    window.sessionStorage.removeItem(TOUR_KEY);
  } catch {
    // Nothing to forget.
  }
  setMockMode(false, "/work");
}

/**
 * A localStorage key of its own for the demo, so its choices (the selected
 * project, the setup wizard's place) never replace the real panel's.
 */
export function demoScopedKey(key: string): string {
  return isMockMode() ? key.replace(/^platform\./, "platform.demo.") : key;
}
