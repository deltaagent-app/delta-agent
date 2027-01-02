import { useState, type ReactNode } from "react";
import type { Dashboard, SubtaskSummary, TaskStatus } from "../lib/api";
import { t } from "../i18n";
import { formatList } from "../lib/format";
import { Link } from "../lib/router";
import { subtaskBreakdown, subtaskNoun } from "../lib/subtasks";

/**
 * The line: the task lifecycle drawn as a signal-box track diagram, one row
 * under the headline. Each block section is a lifecycle stage with its lamp,
 * label and count, and every task occupying it is a marker on the rail. Task
 * titles live on the markers (tooltip and accessible name), not as text
 * lines. Failed work leaves the main line on a siding. At 760px and narrower
 * the line becomes a row of eight lamps with counts.
 *
 * Subtasks ride coupled to their family: within a section, a task's subtasks
 * follow it (or each other) as smaller cars on a coupling, and pointing at
 * any marker lights up the rest of its family wherever it is on the line.
 *
 * Nothing here flashes: only a waiting item's own lamp does.
 */

type Occupant = {
  id: string;
  title: string;
  /** The delegating task, on a subtask. */
  parentId?: string;
  parentTitle?: string;
  /** What this task's agent delegated, on a parent. */
  subtasks?: SubtaskSummary[];
};

/** An occupant placed on the rail: its family and how it reads. */
type Placed = Occupant & {
  /** The top task of its delegation family; its own id when it has none. */
  family: string;
  /** Rides right behind a car of the same family. */
  coupled: boolean;
  label: string;
};

type Section = {
  key: string;
  status: TaskStatus;
  label: string;
  count: number;
  occupants: Occupant[];
  to: string;
  /** Lit sections draw filled markers; others draw hollow ones. */
  lit: boolean;
  siding?: boolean;
};

/** Markers that wrap past the rail's width are hidden; the count stays exact. */
const MAX_MARKERS = 8;

/** The marker's name: its title, and its place in a delegation family. */
function occupantLabel(occupant: Occupant): string {
  if (occupant.parentId) {
    return occupant.parentTitle
      ? t("lineDiagram.marker.subtaskOf", { title: occupant.title, parent: occupant.parentTitle })
      : t("lineDiagram.marker.subtaskOfOther", { title: occupant.title });
  }
  if (occupant.subtasks?.length) {
    return t("lineDiagram.marker.family", {
      title: occupant.title,
      noun: subtaskNoun(occupant.subtasks.length),
      breakdown: subtaskBreakdown(occupant.subtasks),
    });
  }
  return occupant.title;
}

/**
 * Each occupant's family is the top task above it that is known to the line
 * (its own id when nothing is above it). The walk is bounded: subtasks nest
 * two deep.
 */
function familyOf(all: Map<string, Occupant>): (occupant: Occupant) => string {
  return (occupant) => {
    let current = occupant;
    for (let depth = 0; depth < 4 && current.parentId; depth += 1) {
      const parent = all.get(current.parentId);
      if (!parent) return current.parentId;
      current = parent;
    }
    return current.id;
  };
}

/**
 * A section's occupants with each family kept together, in the order its
 * first member appears, the family's top task first.
 */
function place(occupants: Occupant[], family: (occupant: Occupant) => string): Placed[] {
  const order = new Map<string, number>();
  occupants.forEach((occupant) => {
    const key = family(occupant);
    if (!order.has(key)) order.set(key, order.size);
  });
  const sorted = occupants
    .map((occupant, index) => ({ occupant, index, key: family(occupant) }))
    .sort(
      (a, b) =>
        (order.get(a.key) ?? 0) - (order.get(b.key) ?? 0) ||
        Number(a.occupant.id !== a.key) - Number(b.occupant.id !== b.key) ||
        a.index - b.index,
    );
  return sorted.map(({ occupant, key }, index) => ({
    ...occupant,
    family: key,
    coupled: Boolean(occupant.parentId) && index > 0 && sorted[index - 1].key === key,
    label: occupantLabel(occupant),
  }));
}

function sectionName(section: Section): string {
  const titles = section.occupants.slice(0, MAX_MARKERS).map((occupant) => occupantLabel(occupant));
  const unnamed = section.count - titles.length;
  const values = { label: section.label, count: section.count, titles: formatList(titles, { type: "unit" }), more: unnamed };
  if (!titles.length) return t("lineDiagram.section.name", values);
  return unnamed > 0
    ? t("lineDiagram.section.nameWithMore", values)
    : t("lineDiagram.section.nameWithTitles", values);
}

export function LineDiagram({ data }: { data: Dashboard }): ReactNode {
  const counts = data.counts;
  const [hoverFamily, setHoverFamily] = useState<string | null>(null);
  const asOccupant = (run: Dashboard["active"][number]): Occupant => ({
    id: run.task_id,
    title: run.title,
    parentId: run.parent_id || undefined,
    parentTitle: run.parent_title,
    subtasks: run.subtasks,
  });

  // One whose sandbox asks something waits for a person, and is still at work.
  const working = [...data.active, ...data.needs_input];

  const sections: Section[] = [
    {
      key: "queued",
      status: "queued",
      label: t("lineDiagram.label.queued"),
      count: counts.queued ?? 0,
      occupants: (data.queued ?? []).map((task) => ({
        id: task.id,
        title: task.title,
        parentId: task.subtask_key ? task.parent_id : undefined,
        parentTitle: task.parent_title,
      })),
      to: "/tasks?status=queued",
      lit: false,
    },
    {
      key: "starting",
      status: "starting",
      label: t("lineDiagram.label.starting"),
      count: counts.starting ?? 0,
      occupants: working.filter((run) => run.status === "starting").map(asOccupant),
      to: "/tasks?status=starting",
      lit: true,
    },
    {
      key: "running",
      status: "running",
      label: t("lineDiagram.label.running"),
      count: counts.running ?? 0,
      occupants: working.filter((run) => run.status === "running").map(asOccupant),
      to: "/tasks?status=running",
      lit: true,
    },
    {
      key: "waiting",
      status: "waiting",
      label: t("lineDiagram.label.waiting"),
      count: counts.waiting ?? 0,
      occupants: working.filter((run) => run.status === "waiting").map(asOccupant),
      to: "/tasks?status=waiting",
      lit: true,
    },
    {
      key: "needs",
      status: "needs_input",
      label: t("lineDiagram.label.needsInput"),
      count: counts.needs_input ?? 0,
      occupants: data.needs_input.filter((run) => run.status === "needs_input").map(asOccupant),
      to: "/tasks?status=needs_input",
      lit: true,
    },
    {
      key: "review",
      status: "review",
      label: t("lineDiagram.label.review"),
      count: counts.review ?? 0,
      occupants: data.needs_input.filter((run) => run.status === "review").map(asOccupant),
      to: "/tasks?status=review",
      lit: true,
    },
    {
      key: "done",
      status: "done",
      label: t("lineDiagram.label.doneToday"),
      count: counts.done_today ?? counts.done ?? 0,
      occupants: data.recently_done.filter((run) => run.status === "done").map(asOccupant),
      to: "/tasks?status=done",
      lit: false,
    },
    {
      key: "failed",
      status: "failed",
      label: t("lineDiagram.label.failed"),
      count: counts.failed ?? 0,
      occupants: data.recently_done.filter((run) => run.status === "failed").map(asOccupant),
      to: "/tasks?status=failed",
      lit: true,
      siding: true,
    },
  ];

  const everyone = new Map<string, Occupant>();
  for (const section of sections) {
    for (const occupant of section.occupants) everyone.set(occupant.id, occupant);
  }
  const family = familyOf(everyone);
  // A family is worth lighting up only when it has more than one member.
  const families = new Map<string, number>();
  for (const occupant of everyone.values()) {
    const key = family(occupant);
    families.set(key, (families.get(key) ?? 0) + 1);
  }

  return (
    <ol
      className="line"
      data-tour="line"
      aria-label={t("lineDiagram.aria")}
      data-family-hover={hoverFamily ? "true" : undefined}
      onMouseLeave={() => setHoverFamily(null)}
    >
      {sections.map((section) => {
        const occupied = section.count > 0;
        const markers = Math.min(section.count, MAX_MARKERS);
        const placed = place(section.occupants, family);
        return (
          <li
            key={section.key}
            className="line__section"
            data-status={section.status}
            data-occupied={occupied}
            data-siding={section.siding ? "true" : undefined}
          >
            <Link
              to={section.to}
              className="line__link"
              aria-label={sectionName(section)}
              title={t("lineDiagram.section.title", { label: section.label, count: section.count })}
            >
              <span className="line__head">
                <span
                  className="lamp line__lamp"
                  data-status={section.status}
                  data-lit={occupied && section.lit}
                  data-hollow={occupied && !section.lit}
                  aria-hidden="true"
                />
                <span className="line__label">{section.label}</span>
                <span className="line__count tabular">{section.count}</span>
              </span>

              <span className="line__rail">
                {section.siding ? (
                  <svg
                    className="line__turnout"
                    viewBox="0 0 24 24"
                    preserveAspectRatio="none"
                    aria-hidden="true"
                  >
                    <path d="M0 2 L24 22" />
                  </svg>
                ) : null}
                <span className="line__track" aria-hidden="true" />
                <span className="line__markers">
                  {Array.from({ length: markers }, (_, index) => {
                    const occupant = placed[index];
                    const related = (families.get(occupant?.family ?? "") ?? 0) > 1;
                    return occupant ? (
                      <span
                        key={occupant.id}
                        className="line__marker"
                        data-lit={section.lit}
                        data-subtask={occupant.parentId ? "true" : undefined}
                        data-coupled={occupant.coupled ? "true" : undefined}
                        data-family-match={
                          hoverFamily ? String(occupant.family === hoverFamily) : undefined
                        }
                        role="img"
                        aria-label={occupant.label}
                        title={occupant.label}
                        onMouseEnter={() => setHoverFamily(related ? occupant.family : null)}
                      />
                    ) : (
                      <span
                        key={`marker-${index}`}
                        className="line__marker"
                        data-lit={section.lit}
                        aria-hidden="true"
                      />
                    );
                  })}
                </span>
              </span>
            </Link>
          </li>
        );
      })}
    </ol>
  );
}
