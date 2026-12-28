import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { Selector } from "@astryxdesign/core/Selector";
import { useId, type ReactNode } from "react";
import { NOTIFICATION_EVENTS, type Project } from "../lib/api";
import { formatList } from "../lib/format";
import { t, type MessageKey } from "../i18n";
import { useProject } from "../lib/project";

/*
 * Routing shared by webhook destinations and push devices: which events,
 * which projects, sent at once or as a digest, and whether quiet hours hold
 * it back. The desktop alerts reuse the project field.
 */

/** What each event name means, for tooltips and screen readers. */
export function eventLabel(event: string): string | undefined {
  switch (event) {
    case "needs_input":
      return t("notificationRouting.event.needsInput");
    case "review":
      return t("notificationRouting.event.review");
    case "done":
      return t("notificationRouting.event.done");
    case "failed":
      return t("notificationRouting.event.failed");
    case "schedule_blocked":
      return t("notificationRouting.event.scheduleBlocked");
    case "pause":
      return t("notificationRouting.event.pause");
    case "spend_alert":
      return t("notificationRouting.event.spendAlert");
    case "bake_off_ready":
      return t("notificationRouting.event.bakeOffReady");
    case "agent_schedule":
      return t("notificationRouting.event.agentSchedule");
    case "agent_waiting":
      return t("notificationRouting.event.agentWaiting");
    case "digest":
      return t("notificationRouting.event.digest");
    case "test":
      return t("notificationRouting.event.test");
    default:
      return undefined;
  }
}

/** The digest intervals offered; "" sends each notification at once. */
function digestChoices(): { value: string; label: string }[] {
  return [
    { value: "", label: t("notificationRouting.digest.off") },
    { value: "15m", label: t("notificationRouting.digest.m15") },
    { value: "30m", label: t("notificationRouting.digest.m30") },
    { value: "1h", label: t("notificationRouting.digest.h1") },
    { value: "3h", label: t("notificationRouting.digest.h3") },
    { value: "12h", label: t("notificationRouting.digest.h12") },
    { value: "24h", label: t("notificationRouting.digest.h24") },
  ];
}

/** Each offered interval as the routing summary's chip says it. */
const DIGEST_SUMMARY: Record<string, MessageKey> = {
  "15m": "notificationRouting.summary.digest.m15",
  "30m": "notificationRouting.summary.digest.m30",
  "1h": "notificationRouting.summary.digest.h1",
  "3h": "notificationRouting.summary.digest.h3",
  "12h": "notificationRouting.summary.digest.h12",
  "24h": "notificationRouting.summary.digest.h24",
};

export interface RoutingDraft {
  events: string[];
  /** False: only the projects in `projects`. */
  allProjects: boolean;
  projects: string[];
  digest: string;
  ignoreQuietHours: boolean;
}

export interface Routing {
  events: string[];
  projects: string[];
  digest: string;
  ignore_quiet_hours: boolean;
}

export function routingDraft(
  current?: Partial<Routing> | null,
  defaultEvents: readonly string[] = NOTIFICATION_EVENTS,
): RoutingDraft {
  const projects = current?.projects ?? [];
  return {
    events: current?.events?.length ? [...current.events] : [...defaultEvents],
    allProjects: projects.length === 0,
    projects: [...projects],
    digest: current?.digest ?? "",
    ignoreQuietHours: current?.ignore_quiet_hours ?? false,
  };
}

/** The routing a draft saves as, in the API's shape. */
export function routingPatch(draft: RoutingDraft): Routing {
  return {
    events: NOTIFICATION_EVENTS.filter((event) => draft.events.includes(event)),
    projects: draft.allProjects ? [] : [...draft.projects],
    digest: draft.digest,
    ignore_quiet_hours: draft.ignoreQuietHours,
  };
}

export function routingErrors(draft: RoutingDraft): { events?: string; projects?: string } {
  return {
    events: draft.events.length === 0 ? t("notificationRouting.error.events") : undefined,
    projects:
      !draft.allProjects && draft.projects.length === 0
        ? t("notificationRouting.error.projects")
        : undefined,
  };
}

/** "Every hour" for "1h"; the raw value for one config.toml chose. */
export function digestLabel(digest: string | undefined): string {
  if (!digest) return t("notificationRouting.digest.atOnce");
  return (
    digestChoices().find((choice) => choice.value === digest)?.label ??
    t("notificationRouting.digest.every", { interval: digest })
  );
}

function projectName(projects: Project[], id: string): string {
  return projects.find((project) => project.id === id)?.name ?? id;
}

/**
 * The project filter of a routing form: every project, or only the chosen
 * ones. The error shows as given (once the form was submitted).
 */
export function ProjectsField({
  allProjects,
  projects: chosen,
  onChange,
  error,
  disabled = false,
}: {
  allProjects: boolean;
  projects: string[];
  onChange: (next: { allProjects?: boolean; projects?: string[] }) => void;
  error?: string;
  disabled?: boolean;
}): ReactNode {
  const id = useId();
  const { projects } = useProject();
  // Active projects, plus an archived or removed one it still names.
  const choices = [
    ...projects.filter((project) => !project.archived || chosen.includes(project.id)),
    ...chosen
      .filter((projectId) => !projects.some((project) => project.id === projectId))
      .map((projectId) => ({ id: projectId, name: projectId, path: "", archived: true }) as Project),
  ];

  return (
    <div className="routing-fields__projects" role="group" aria-labelledby={`${id}-projects`}>
      <span className="form-label routing-fields__label" id={`${id}-projects`}>
        {t("notificationRouting.projects.label")}
      </span>
      <SegmentedControl
        label={t("notificationRouting.projects.label")}
        size="sm"
        value={allProjects ? "all" : "chosen"}
        isDisabled={disabled}
        onChange={(next) => onChange({ allProjects: next === "all" })}
      >
        <SegmentedControlItem value="all" label={t("notificationRouting.projects.all")} />
        <SegmentedControlItem value="chosen" label={t("notificationRouting.projects.chosen")} />
      </SegmentedControl>
      {allProjects ? (
        <p className="routing-fields__hint">{t("notificationRouting.projects.allHint")}</p>
      ) : (
        <CheckboxList
          label={t("notificationRouting.projects.listLabel")}
          isLabelHidden
          density="compact"
          controlClassName="routing-fields__project-list"
          value={chosen}
          isDisabled={disabled}
          onChange={(next) => onChange({ projects: next })}
          status={error ? { type: "error", message: error } : undefined}
        >
          {choices.map((project) => (
            <CheckboxListItem
              key={project.id}
              value={project.id}
              label={
                project.archived
                  ? t("notificationRouting.projects.archived", { name: project.name })
                  : project.name
              }
            />
          ))}
        </CheckboxList>
      )}
    </div>
  );
}

/**
 * The routing fields of a destination or device form. Errors show once the
 * form was submitted (showErrors).
 */
export function RoutingFields({
  value,
  onChange,
  showErrors,
  disabled = false,
}: {
  value: RoutingDraft;
  onChange: (next: RoutingDraft) => void;
  showErrors: boolean;
  disabled?: boolean;
}): ReactNode {
  const errors = routingErrors(value);
  const offered = digestChoices();
  const choices = offered.some((choice) => choice.value === value.digest)
    ? offered
    : [...offered, { value: value.digest, label: t("notificationRouting.digest.every", { interval: value.digest }) }];
  const set = (patch: Partial<RoutingDraft>) => onChange({ ...value, ...patch });

  return (
    <div className="routing-fields">
      <CheckboxList
        label={t("notificationRouting.events.label")}
        density="compact"
        controlClassName="routing-fields__events"
        value={value.events}
        isDisabled={disabled}
        onChange={(events) => set({ events })}
        status={showErrors && errors.events ? { type: "error", message: errors.events } : undefined}
      >
        {NOTIFICATION_EVENTS.map((event) => (
          <CheckboxListItem
            key={event}
            value={event}
            aria-label={t("notificationRouting.events.itemLabel", { event, meaning: eventLabel(event) ?? "" })}
            label={
              <span className="mono" title={eventLabel(event)}>
                {event}
              </span>
            }
          />
        ))}
      </CheckboxList>

      <ProjectsField
        allProjects={value.allProjects}
        projects={value.projects}
        disabled={disabled}
        error={showErrors ? errors.projects : undefined}
        onChange={set}
      />

      <div className="routing-fields__row">
        <Selector
          label={t("notificationRouting.digest.label")}
          description={t("notificationRouting.digest.description")}
          value={value.digest}
          isDisabled={disabled}
          onChange={(next) => set({ digest: next ?? "" })}
          options={choices.map((choice) => ({ value: choice.value, label: choice.label }))}
        />
        <CheckboxInput
          label={t("notificationRouting.quiet.label")}
          description={t("notificationRouting.quiet.description")}
          value={value.ignoreQuietHours}
          isDisabled={disabled}
          onChange={(checked) => set({ ignoreQuietHours: checked })}
        />
      </div>
    </div>
  );
}

/** A destination's or device's routing as chips: events, projects, timing. */
export function RoutingSummary({ routing }: { routing: Partial<Routing> }): ReactNode {
  const { projects } = useProject();
  const chosen = routing.projects ?? [];
  return (
    <span className="routing-summary">
      <span className="webhook-events" aria-label={t("notificationRouting.events.label")}>
        {(routing.events ?? []).map((event) => (
          <span className="tag-chip" key={event} title={eventLabel(event)}>
            {event}
          </span>
        ))}
      </span>
      <span className="routing-summary__item">
        {chosen.length === 0
          ? t("notificationRouting.projects.all")
          : formatList(
              chosen.map((projectId) => projectName(projects, projectId)),
              { type: "unit" },
            )}
      </span>
      <span className="routing-summary__item">
        {routing.digest
          ? DIGEST_SUMMARY[routing.digest]
            ? t(DIGEST_SUMMARY[routing.digest])
            : t("notificationRouting.summary.digest.other", { interval: routing.digest })
          : t("notificationRouting.summary.atOnce")}
      </span>
      {routing.ignore_quiet_hours ? (
        <span className="routing-summary__item">{t("notificationRouting.summary.duringQuiet")}</span>
      ) : null}
    </span>
  );
}
