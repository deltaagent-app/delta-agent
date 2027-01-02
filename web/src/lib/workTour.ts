import type { MessageKey } from "../i18n";
import type { ModuleKey } from "./api";

/**
 * The tour of Work that follows the first setup. Each stop lights one area of
 * a page of the person's own and says what it is for. SetupState.tour
 * (lib/setup.ts) holds the stop's key while the tour is open;
 * components/WorkTour.tsx shows it. The demo has a tour of its own, on
 * fixtures (lib/demo.ts).
 */
export interface WorkTourStop {
  key: string;
  /** The page it opens; none leaves the person where setup ended. */
  path?: string;
  /** Opens the task setup started, and is left out without one. */
  needsTask?: boolean;
  /** Left out while this module is off. */
  module?: ModuleKey;
  /** Left out without user accounts. */
  accounts?: boolean;
  /** The area to light: the first of these data-tour values on screen. None,
   *  or none on screen, puts the words in the middle. */
  areas: string[];
  title: MessageKey;
  body: MessageKey;
}

const STOPS: readonly WorkTourStop[] = [
  { key: "welcome", areas: [], title: "workTour.welcome.title", body: "workTour.welcome.body" },

  { key: "line", path: "/work", areas: ["line"], title: "workTour.line.title", body: "workTour.line.body" },
  { key: "needsYou", path: "/work", areas: ["needs-you"], title: "workTour.needsYou.title", body: "workTour.needsYou.body" },
  { key: "brief", path: "/work", areas: ["brief"], title: "workTour.brief.title", body: "workTour.brief.body" },
  { key: "subtasks", path: "/work", module: "fleet", areas: ["brief"], title: "workTour.subtasks.title", body: "workTour.subtasks.body" },
  { key: "waiting", path: "/waiting-on-me", accounts: true, areas: ["waiting", "empty"], title: "workTour.waiting.title", body: "workTour.waiting.body" },

  { key: "tasks", path: "/tasks", areas: ["tasks"], title: "workTour.tasks.title", body: "workTour.tasks.body" },
  { key: "newTask", path: "/tasks", areas: ["new-task"], title: "workTour.newTask.title", body: "workTour.newTask.body" },
  { key: "reply", needsTask: true, areas: ["reply"], title: "workTour.reply.title", body: "workTour.reply.body" },
  { key: "review", needsTask: true, areas: ["task-tabs"], title: "workTour.review.title", body: "workTour.review.body" },
  { key: "bakeOffs", path: "/bake-offs", module: "bake_offs", areas: ["bake-offs", "empty"], title: "workTour.bakeOffs.title", body: "workTour.bakeOffs.body" },

  { key: "issues", path: "/issues", module: "issues", areas: ["issues"], title: "workTour.issues.title", body: "workTour.issues.body" },
  { key: "automations", path: "/automations", module: "automations", areas: ["schedules"], title: "workTour.automations.title", body: "workTour.automations.body" },
  { key: "library", path: "/library", module: "library", areas: ["library"], title: "workTour.library.title", body: "workTour.library.body" },
  { key: "artifacts", path: "/artifacts", module: "artifacts", areas: ["artifacts", "empty"], title: "workTour.artifacts.title", body: "workTour.artifacts.body" },
  { key: "connections", path: "/connections", module: "connections", areas: ["connections"], title: "workTour.connections.title", body: "workTour.connections.body" },
  { key: "branches", path: "/branches", module: "git_review", areas: ["branches", "empty"], title: "workTour.branches.title", body: "workTour.branches.body" },
  { key: "pullRequests", path: "/pull-requests", module: "git_review", areas: ["pull-requests", "empty"], title: "workTour.pullRequests.title", body: "workTour.pullRequests.body" },
  { key: "insights", path: "/insights", module: "insights", areas: ["spend", "empty"], title: "workTour.insights.title", body: "workTour.insights.body" },
  { key: "settings", path: "/settings", areas: ["settings"], title: "workTour.settings.title", body: "workTour.settings.body" },

  { key: "project", path: "/work", areas: ["project"], title: "workTour.project.title", body: "workTour.project.body" },
  { key: "search", path: "/work", areas: ["search"], title: "workTour.search.title", body: "workTour.search.body" },
  { key: "pause", path: "/work", areas: ["pause"], title: "workTour.pause.title", body: "workTour.pause.body" },
  { key: "finish", path: "/work", areas: ["help"], title: "workTour.finish.title", body: "workTour.finish.body" },
];

/** The first stop: it asks before it takes the person anywhere. */
export const WORK_TOUR_START = STOPS[0].key;

export const taskPath = (id: string) => `/tasks/${encodeURIComponent(id)}`;

/** The stops for this project, in order. */
export function workTourStops(
  on: (module: ModuleKey) => boolean,
  accounts: boolean,
  firstTaskId?: string,
): WorkTourStop[] {
  const task = firstTaskId ? taskPath(firstTaskId) : undefined;
  return STOPS.filter(
    (stop) => (!stop.module || on(stop.module)) && (!stop.accounts || accounts) && (!stop.needsTask || task),
  ).map((stop) => (stop.needsTask ? { ...stop, path: task } : stop));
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
