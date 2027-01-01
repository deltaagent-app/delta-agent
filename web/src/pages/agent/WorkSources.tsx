import { memo, useCallback, useId, useMemo, useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { DateInput } from "@astryxdesign/core/DateInput";
import type { ISODateString } from "@astryxdesign/core/Calendar";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { VStack } from "@astryxdesign/core/VStack";
import { Dialog } from "../../components/Dialog";
import { usePhone } from "../../hooks/usePhone";
import { Icon } from "../../components/Icon";
import { Markdown } from "../../components/Markdown";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import {
  errorMessage,
  setThreadSources,
  type Project,
  type SourceAccess,
  type SourcePreset,
  type SourceRange,
  type SourceWindow,
  type ThreadSourcesView,
  type TurnSources,
} from "../../lib/api";
import { browserTimeZone, formatDateTime, formatDayRange, formatList } from "../../lib/format";
import { useProject } from "../../lib/project";
import { agentProjects, type LinkedProjects } from "../../lib/threadAgents";
import { Link } from "../../lib/router";
import { personZone, TIME_ZONE_SECTION } from "../../lib/timeZone";
import { useViewer } from "../../lib/viewer";
import {
  MAX_SOURCE_PROJECTS,
  MAX_SOURCE_RANGE_DAYS,
  SOURCE_PRESETS,
  citeOf,
  citeTargets,
  customRangeProblem,
  dayIn,
  linkCitations,
  sourceRange,
} from "../../lib/workSources";

/* Work sources: read-only Work data a private thread attaches.
   The server re-checks every project at each turn; this is only the picker,
   the chips by the composer and the links in a reply. */

/** A selection for a chat that does not exist yet; applied once it does. */
export interface PendingSources {
  projects: string[];
  range: SourceRange;
}

/** Attaches a new chat's selection before its first message is sent. */
export function attachSources(threadId: string, pending: PendingSources | null): Promise<unknown> {
  if (!pending?.projects.length) return Promise.resolve();
  return setThreadSources(threadId, pending.projects, pending.range);
}

function presetLabel(preset: SourcePreset): string {
  switch (preset) {
    case "today":
      return t("workSources.preset.today");
    case "this_week":
      return t("workSources.preset.thisWeek");
    case "last_week":
      return t("workSources.preset.lastWeek");
    case "last_7_days":
      return t("workSources.preset.last7Days");
    case "last_30_days":
      return t("workSources.preset.last30Days");
    default:
      return t("workSources.preset.custom");
  }
}

function accessLabel(access: SourceAccess | undefined): string {
  switch (access) {
    case "archived":
      return t("workSources.access.archived");
    case "missing":
      return t("workSources.access.missing");
    case "not_linked":
      return t("workSources.access.notLinked");
    default:
      return t("workSources.access.none");
  }
}

function droppedReason(reason: string): string {
  switch (reason) {
    case "archived":
      return t("workSources.dropped.archived");
    case "missing":
      return t("workSources.dropped.missing");
    case "budget":
      return t("workSources.dropped.budget");
    case "unavailable":
      return t("workSources.dropped.unavailable");
    case "not_linked":
      return t("workSources.dropped.notLinked");
    default:
      return t("workSources.dropped.noAccess");
  }
}

/**
 * The person's timezone, as the server cuts their days: their account's
 * choice, else this browser's (contracts/api.md, A person's timezone).
 */
export function usePersonZone(): { zone: string; own: boolean; account: boolean } {
  const { user } = useViewer();
  return { ...personZone(user, browserTimeZone()), account: Boolean(user) };
}

/**
 * The range as the chip and a reply's note name it. The zone is always in a
 * reply's note; the chip names it only when it is not the person's.
 */
function rangeText(range: SourceRange, window?: SourceWindow, zone: "always" | "foreign" = "always", own = browserTimeZone()): string {
  const days = window ? formatDayRange(window.from, window.to)
    : range.preset === "custom" && range.from && range.to ? formatDayRange(range.from, range.to) : "";
  const label = range.preset === "custom" ? days : days ? t("workSources.range.preset", { preset: presetLabel(range.preset), days }) : presetLabel(range.preset);
  const used = window?.timezone || range.timezone;
  const named = used && (zone === "always" || used !== own);
  return named ? t("workSources.range.zone", { range: label, zone: used }) : label;
}

/** What the composer shows for Work sources: its slots and the picker. */
export interface WorkSourcesSlots {
  /** The attached projects and range as removable chips, for ChatComposer's drawer. */
  drawer?: ReactNode;
  /** The button that opens the picker, for the composer's footer. */
  button: ReactNode;
  /** The picker while it is open. */
  dialog: ReactNode;
}

/**
 * Work sources by the composer. A thread saves through the owner-only route;
 * a new chat keeps the choice until its first message creates the thread.
 */
export function useWorkSources({
  threadId,
  view,
  pending,
  onPending,
  onSaved,
  disabled,
  linked,
}: {
  threadId?: string;
  /** The thread's selection as the server last described it. */
  view?: ThreadSourcesView;
  pending: PendingSources | null;
  onPending: (next: PendingSources | null) => void;
  onSaved: () => void;
  disabled?: boolean;
  /** The projects the thread's agent works with. */
  linked: LinkedProjects;
}): WorkSourcesSlots {
  const { activeProjects: readable } = useProject();
  const activeProjects = useMemo(() => agentProjects(readable, linked), [readable, linked]);
  const personZone = usePersonZone().zone;
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);

  const shown: ThreadSourcesView | undefined = useMemo(() => {
    if (threadId) return view;
    if (!pending) return undefined;
    return {
      projects: pending.projects.map((id) => ({
        id, name: activeProjects.find((p) => p.id === id)?.name, access: "ok" as const,
      })),
      range: pending.range,
    };
  }, [threadId, view, pending, activeProjects]);

  const save = useCallback(
    async (projects: string[], range: SourceRange): Promise<boolean> => {
      if (!threadId) {
        onPending(projects.length ? { projects, range } : null);
        return true;
      }
      setBusy(true);
      try {
        await setThreadSources(threadId, projects, range);
        onSaved();
        return true;
      } catch (error) {
        toast.error(errorMessage(error));
        return false;
      } finally {
        setBusy(false);
      }
    },
    [threadId, onPending, onSaved],
  );

  const phone = usePhone();
  const attached = Boolean(shown?.projects.length);
  const dialog = open ? <SourcesDialog initial={shown} activeProjects={activeProjects} limited={linked !== "all"} onClose={() => setOpen(false)} save={save} busy={busy} /> : null;
  const button = attached || activeProjects.length ? (
    <Button
      label={t("workSources.label")}
      tooltip={attached ? t("workSources.change") : t("workSources.attach")}
      aria-label={attached ? t("workSources.change") : t("workSources.attach")}
      size="sm"
      variant="ghost"
      icon={<Icon name="folder" size={13} />}
      isIconOnly={phone}
      isDisabled={disabled || busy}
      onClick={() => setOpen(true)}
    />
  ) : null;
  if (!shown || !attached) return { button, dialog };

  // Only projects the person still reads and the agent is linked to can be
  // sent back: the server refuses the rest, and drops them from every turn
  // anyway.
  const kept = shown.projects.filter((p) => p.access === "ok").map((p) => p.id);
  const remove = (id: string) => void save(kept.filter((other) => other !== id), shown.range);

  const drawer = (
    <div className="agent-worksources" role="group" aria-label={t("workSources.label")}>
      {shown.projects.map((project) => {
        const name = project.access === "ok" ? project.name ?? project.id
          : project.access === "not_linked" && project.name ? t("workSources.access.notLinkedName", { name: project.name })
            : accessLabel(project.access);
        return (
          <span key={project.id} className="tag-chip agent-worksources__chip" data-access={project.access}>
            <Icon name="folder" size={12} />
            <span className="agent-worksources__name">{name}</span>
            <button
              type="button"
              className="agent-worksources__remove"
              aria-label={t("workSources.remove", { name })}
              title={t("workSources.remove", { name })}
              disabled={disabled || busy}
              onClick={() => remove(project.id)}
            >
              <Icon name="close" size={11} />
            </button>
          </span>
        );
      })}
      <button
        type="button"
        className="tag-chip tag-chip--button agent-worksources__range"
        aria-label={`${rangeText(shown.range, shown.window)}. ${t("workSources.change")}`}
        title={rangeText(shown.range, shown.window)}
        disabled={disabled || busy}
        onClick={() => setOpen(true)}
      >
        <Icon name="clock" size={12} />
        {rangeText(shown.range, shown.window, "foreign", personZone)}
      </button>
    </div>
  );
  return { drawer, button, dialog };
}

function SourcesDialog({
  initial,
  activeProjects,
  limited,
  onClose,
  save,
  busy,
}: {
  initial?: ThreadSourcesView;
  activeProjects: readonly Project[];
  /** The projects are limited to the ones linked to the agent. */
  limited: boolean;
  onClose: () => void;
  save: (projects: string[], range: SourceRange) => Promise<boolean>;
  busy: boolean;
}): ReactNode {
  const formId = useId();
  const zoneId = useId();
  const { zone, own, account } = usePersonZone();
  const today = dayIn(new Date(), zone);
  const [chosen, setChosen] = useState<string[]>(() =>
    (initial?.projects ?? []).filter((p) => p.access === "ok" && activeProjects.some((a) => a.id === p.id)).map((p) => p.id),
  );
  const [preset, setPreset] = useState<SourcePreset>(initial?.range.preset ?? "this_week");
  const [from, setFrom] = useState<string | undefined>(initial?.range.from ?? initial?.window?.from);
  const [to, setTo] = useState<string | undefined>(initial?.range.to ?? initial?.window?.to);
  const [tried, setTried] = useState(false);
  const lost = (initial?.projects ?? []).filter((p) => p.access !== "ok").length;

  const problem = preset === "custom" ? customRangeProblem(from, to) : "";
  const rangeError =
    problem === "order" ? t("workSources.dialog.rangeOrder")
      : problem === "long" ? t("workSources.dialog.rangeLong", { max: MAX_SOURCE_RANGE_DAYS })
        : problem === "missing" && tried ? t("workSources.dialog.rangeMissing")
          : "";
  const tooMany = chosen.length > MAX_SOURCE_PROJECTS;

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    setTried(true);
    if (problem || tooMany) return;
    if (await save(chosen, sourceRange(preset, zone, from, to))) onClose();
  };

  return (
    <Dialog
      open
      onClose={onClose}
      title={t("workSources.dialog.title")}
      description={t("workSources.dialog.description")}
      footer={
        <>
          {initial?.projects.length ? (
            <Button
              label={t("workSources.dialog.detach")}
              variant="ghost"
              isDisabled={busy}
              onClick={() => void save([], initial.range).then((ok) => ok && onClose())}
            />
          ) : null}
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : t("workSources.dialog.save")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy || !chosen.length || tooMany}
          />
        </>
      }
    >
      <form id={formId} onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={5}>
          <CheckboxList
            label={t("workSources.dialog.projects")}
            description={
              !limited ? t("workSources.dialog.projectsHint", { max: MAX_SOURCE_PROJECTS })
                : activeProjects.length ? t("workSources.dialog.projectsLinked", { max: MAX_SOURCE_PROJECTS })
                  : t("workSources.dialog.projectsNone")
            }
            density="compact"
            value={chosen}
            onChange={setChosen}
            status={tooMany ? { type: "error", message: t("workSources.dialog.tooMany", { max: MAX_SOURCE_PROJECTS }) } : undefined}
          >
            {activeProjects.map((project) => (
              <CheckboxListItem
                key={project.id}
                value={project.id}
                label={project.name}
                isDisabled={!chosen.includes(project.id) && chosen.length >= MAX_SOURCE_PROJECTS}
              />
            ))}
          </CheckboxList>
          {lost ? <p className="agent-worksources__hint">{t("workSources.dialog.lost", { count: lost })}</p> : null}
          <RadioList
            label={t("workSources.dialog.range")}
            aria-describedby={zoneId}
            value={preset}
            onChange={(next) => {
              const value = SOURCE_PRESETS.find((p) => p === next) ?? "this_week";
              setPreset(value);
              if (value === "custom") {
                setFrom((v) => v ?? today);
                setTo((v) => v ?? today);
              }
            }}
          >
            {SOURCE_PRESETS.map((value) => (
              <RadioListItem key={value} value={value} label={presetLabel(value)} />
            ))}
          </RadioList>
          {preset === "custom" ? (
            <div className="agent-worksources__days">
              <DateInput
                label={t("workSources.dialog.from")}
                width="100%"
                value={from as ISODateString | undefined}
                max={today as ISODateString}
                onChange={(value) => setFrom(value)}
              />
              <DateInput
                label={t("workSources.dialog.to")}
                width="100%"
                value={to as ISODateString | undefined}
                max={today as ISODateString}
                onChange={(value) => setTo(value)}
                status={rangeError ? { type: "error", message: rangeError } : undefined}
              />
            </div>
          ) : null}
          {/* The zone the range is cut in: the person's, else this browser's. */}
          <p id={zoneId} className="agent-worksources__hint">
            {own ? t("workSources.dialog.zoneOwn", { zone }) : t("workSources.dialog.zoneBrowser", { zone })}
            {account ? (
              <>
                {" "}
                <Link to={`/settings#${TIME_ZONE_SECTION}`} onClick={onClose}>
                  {t("workSources.dialog.zoneChange")}
                </Link>
              </>
            ) : null}
          </p>
        </VStack>
      </form>
    </Dialog>
  );
}

/** Under a reply: the Work data its turn carried, and what was left out. */
export function UsedSources({ sources }: { sources?: TurnSources }): ReactNode {
  if (!sources) return null;
  // An archived project still reads; one out of reach or deleted keeps only its id.
  const visible = sources.projects.filter((p) => p.access !== "no_access" && p.access !== "missing");
  const hidden = sources.projects.filter((p) => p.access === "no_access").length;
  const deleted = sources.projects.filter((p) => p.access === "missing").length;
  const names = visible.map((p) =>
    p.access === "archived" ? t("workSources.used.archivedName", { name: p.name ?? p.id }) : p.name ?? p.id,
  );
  const flags: string[] = [];
  if (sources.truncated || visible.some((p) => p.truncated)) flags.push(t("workSources.used.truncated"));
  for (const p of visible) {
    const name = p.name ?? p.id;
    if (p.usage === "missing") flags.push(t("workSources.used.usageMissing", { name }));
    else if (p.usage === "partial") flags.push(t("workSources.used.usagePartial", { name }));
    else if (p.usage === "unavailable") flags.push(t("workSources.used.usageUnavailable", { name }));
    if (p.stale) flags.push(t("workSources.used.stale", { name }));
    if (p.partial) flags.push(t("workSources.used.partial", { name }));
  }
  for (const d of sources.dropped ?? []) {
    flags.push(d.name ? t("workSources.used.dropped", { name: d.name, reason: droppedReason(d.reason) })
      : t("workSources.used.droppedUnnamed", { reason: droppedReason(d.reason) }));
  }
  const range = rangeText(
    { preset: sources.window.preset, timezone: sources.window.timezone, from: sources.window.from, to: sources.window.to },
    sources.window,
  );
  return (
    <section className="agent-worksources-used" aria-label={t("workSources.used.label")}>
      <p className="agent-worksources-used__line">
        <Icon name="folder" size={12} />
        <span>
          {names.length
            ? t("workSources.used.summary", { projects: formatList(names, { type: "conjunction" }), range })
            : t("workSources.used.none", { range })}
          {" · "}
          {t("workSources.used.asOf", { time: formatDateTime(sources.generated_at) })}
        </span>
      </p>
      {hidden ? <p className="agent-worksources-used__line">{t("workSources.used.noAccess", { count: hidden })}</p> : null}
      {deleted ? <p className="agent-worksources-used__line">{t("workSources.used.deleted", { count: deleted })}</p> : null}
      {flags.length ? (
        <ul className="agent-worksources-used__flags">
          {flags.map((flag, index) => (
            <li key={`${index}:${flag}`}>{flag}</li>
          ))}
        </ul>
      ) : null}
    </section>
  );
}

/**
 * A reply whose [ABC-12] and [task:…] references open the record in its
 * Work project. A reference the reader no longer reaches stays plain text,
 * a record id reading as "task" or "issue".
 */
export const CitedMarkdown = memo(function CitedMarkdown({
  content,
  sources,
  className,
}: {
  content: string;
  sources?: TurnSources;
  className?: string;
}): ReactNode {
  const { select } = useProject();
  const targets = useMemo(() => citeTargets(sources), [sources]);
  const linked = useMemo(
    () => linkCitations(content, targets, { task: t("workSources.cite.task"), issue: t("workSources.cite.issue") }),
    [content, targets],
  );
  const renderLink = useCallback(
    (href: string | undefined, children: ReactNode) => {
      const cite = citeOf(href);
      if (cite === null) return undefined;
      const target = targets.get(cite);
      if (!target) return <>{children}</>;
      const label = target.kind === "task" ? t("workSources.cite.task") : cite.startsWith("issue:") ? t("workSources.cite.issue") : children;
      return (
        <Link
          to={target.href}
          className="agent-cite"
          title={cite}
          onClick={() => select(target.projectId)}
        >
          {label}
        </Link>
      );
    },
    [targets, select],
  );
  return <Markdown content={linked} className={className} renderLink={targets.size ? renderLink : undefined} />;
});
