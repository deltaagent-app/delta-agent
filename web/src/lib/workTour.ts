import type { MessageKey } from "../i18n";
import type { ModuleKey } from "./api";

/**
 * The tour of Work that follows the first setup: one stop per feature, each
 * on the person's own page for it. SetupState.tour (lib/setup.ts) holds the
 * stop's key while it is open; components/WorkTour.tsx shows it. The demo has
 * a tour of its own, on fixtures (lib/demo.ts).
 */
export interface WorkTourStop {
  key: string;
  /** The page it opens; none leaves the person where setup ended. */
  path?: string;
  /** Opens the task setup started instead, when there is one. */
  firstTask?: boolean;
  /** Left out while this module is off. */
  module?: ModuleKey;
  /** Left out without user accounts. */
  accounts?: boolean;
  title: MessageKey;
  body: MessageKey;
  /** What the person can do there. */
  points: MessageKey[];
}

const STOPS: readonly WorkTourStop[] = [
  {
    key: "welcome",
    title: "workTour.welcome.title", body: "workTour.welcome.body",
    points: [],
  },
  {
    key: "dashboard", path: "/work",
    title: "workTour.dashboard.title", body: "workTour.dashboard.body",
    points: ["workTour.dashboard.point1", "workTour.dashboard.point2", "workTour.dashboard.point3"],
  },
  {
    key: "waiting", path: "/waiting-on-me", accounts: true,
    title: "workTour.waiting.title", body: "workTour.waiting.body",
    points: ["workTour.waiting.point1", "workTour.waiting.point2", "workTour.waiting.point3"],
  },
  {
    key: "tasks", path: "/tasks",
    title: "workTour.tasks.title", body: "workTour.tasks.body",
    points: ["workTour.tasks.point1", "workTour.tasks.point2", "workTour.tasks.point3"],
  },
  {
    key: "review", path: "/tasks", firstTask: true,
    title: "workTour.review.title", body: "workTour.review.body",
    points: ["workTour.review.point1", "workTour.review.point2", "workTour.review.point3"],
  },
  {
    key: "subtasks", path: "/tasks", module: "fleet",
    title: "workTour.subtasks.title", body: "workTour.subtasks.body",
    points: ["workTour.subtasks.point1", "workTour.subtasks.point2"],
  },
  {
    key: "bakeOffs", path: "/bake-offs", module: "bake_offs",
    title: "workTour.bakeOffs.title", body: "workTour.bakeOffs.body",
    points: ["workTour.bakeOffs.point1", "workTour.bakeOffs.point2"],
  },
  {
    key: "issues", path: "/issues", module: "issues",
    title: "workTour.issues.title", body: "workTour.issues.body",
    points: ["workTour.issues.point1", "workTour.issues.point2", "workTour.issues.point3"],
  },
  {
    key: "automations", path: "/automations", module: "automations",
    title: "workTour.automations.title", body: "workTour.automations.body",
    points: ["workTour.automations.point1", "workTour.automations.point2"],
  },
  {
    key: "insights", path: "/insights", module: "insights",
    title: "workTour.insights.title", body: "workTour.insights.body",
    points: ["workTour.insights.point1", "workTour.insights.point2"],
  },
  {
    key: "library", path: "/library", module: "library",
    title: "workTour.library.title", body: "workTour.library.body",
    points: ["workTour.library.point1", "workTour.library.point2", "workTour.library.point3"],
  },
  {
    key: "artifacts", path: "/artifacts", module: "artifacts",
    title: "workTour.artifacts.title", body: "workTour.artifacts.body",
    points: ["workTour.artifacts.point1", "workTour.artifacts.point2", "workTour.artifacts.point3"],
  },
  {
    key: "connections", path: "/connections", module: "connections",
    title: "workTour.connections.title", body: "workTour.connections.body",
    points: ["workTour.connections.point1", "workTour.connections.point2", "workTour.connections.point3"],
  },
  {
    key: "branches", path: "/branches", module: "git_review",
    title: "workTour.branches.title", body: "workTour.branches.body",
    points: ["workTour.branches.point1", "workTour.branches.point2", "workTour.branches.point3"],
  },
  {
    key: "pullRequests", path: "/pull-requests", module: "git_review",
    title: "workTour.pullRequests.title", body: "workTour.pullRequests.body",
    points: ["workTour.pullRequests.point1", "workTour.pullRequests.point2"],
  },
  {
    key: "handy", path: "/work",
    title: "workTour.handy.title", body: "workTour.handy.body",
    points: ["workTour.handy.point1", "workTour.handy.point2", "workTour.handy.point3", "workTour.handy.point4"],
  },
  {
    key: "settings", path: "/settings",
    title: "workTour.settings.title", body: "workTour.settings.body",
    points: ["workTour.settings.point1", "workTour.settings.point2", "workTour.settings.point3"],
  },
  {
    key: "finish", path: "/work", firstTask: true,
    title: "workTour.finish.title", body: "workTour.finish.body",
    points: [],
  },
];

/** The first stop: it asks before it takes the person anywhere. */
export const WORK_TOUR_START = STOPS[0].key;

/** The stops for this project, in order. */
export function workTourStops(
  on: (module: ModuleKey) => boolean,
  accounts: boolean,
  firstTaskId?: string,
): WorkTourStop[] {
  return STOPS.filter((stop) => (!stop.module || on(stop.module)) && (!stop.accounts || accounts)).map((stop) =>
    stop.firstTask && firstTaskId ? { ...stop, path: `/tasks/${encodeURIComponent(firstTaskId)}` } : stop,
  );
}

/** Where key is among stops. A stop that went away, as its module was switched
 *  off, gives way to the last one before it. */
export function workTourIndex(stops: readonly WorkTourStop[], key: string): number {
  const place = STOPS.findIndex((stop) => stop.key === key);
  for (let i = place; i > 0; i--) {
    const index = stops.findIndex((stop) => stop.key === STOPS[i].key);
    if (index >= 0) return index;
  }
  return 0;
}
