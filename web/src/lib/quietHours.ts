import { QUIET_DAYS, type QuietDay, type QuietHours } from "./api";
import { formatDate, formatList } from "./format";
import { t } from "../i18n";

/*
 * Quiet hours as a person reads and edits them: the server's in Settings ›
 * Notifications, and a signed-in person's own.
 */

/** A time of day as quiet hours take it: "22:00". */
export const TIME_PATTERN = /^([01]\d|2[0-3]):[0-5]\d$/;

/** A weekday's name in the format locale ("Monday", or "Mon" when short). */
export function dayName(day: QuietDay, style: "long" | "short" = "long"): string {
  // 1 January 2024 was a Monday; read in UTC, it stays one in every zone.
  const offset = QUIET_DAYS.indexOf(day);
  return formatDate(Date.UTC(2024, 0, 1 + offset), { weekday: style, timeZone: "UTC" });
}

/** "Quiet from 22:00 to 07:00 every day and all day on Sunday, on Europe/Amsterdam time." */
export function quietSummary(quiet: QuietHours): string {
  if (!quiet.enabled) return t("notificationSettings.quiet.summary.off");
  const parts: string[] = [];
  if (quiet.start && quiet.end) {
    parts.push(
      t("notificationSettings.quiet.summary.range", {
        start: quiet.start,
        end: quiet.end,
        nextMorning: quiet.end <= quiet.start ? "yes" : "no",
      }),
    );
  }
  if (quiet.all_day.length) {
    const days = QUIET_DAYS.filter((day) => quiet.all_day.includes(day)).map((day) => dayName(day));
    parts.push(t("notificationSettings.quiet.summary.days", { days: formatList(days) }));
  }
  return t("notificationSettings.quiet.summary.when", {
    when: parts.length ? formatList(parts) : t("notificationSettings.quiet.summary.never"),
    zoned: quiet.timezone ? "yes" : "no",
    timezone: quiet.timezone,
  });
}

/** IANA zones the browser knows, for the zone field's suggestions. */
export function knownTimeZones(): string[] {
  try {
    const zones = Intl.supportedValuesOf("timeZone");
    return zones.includes("UTC") ? zones : ["UTC", ...zones];
  } catch {
    return ["UTC"];
  }
}

export function validTimeZone(zone: string): boolean {
  try {
    new Intl.DateTimeFormat("en", { timeZone: zone });
    return true;
  } catch {
    return false;
  }
}

export interface QuietDraft {
  start: string;
  end: string;
  allDay: QuietDay[];
  timezone: string;
}

export function quietDraft(value: QuietHours): QuietDraft {
  return { start: value.start, end: value.end, allDay: [...value.all_day], timezone: value.timezone };
}

export function sameQuietDraft(a: QuietDraft, b: QuietDraft): boolean {
  return (
    a.start === b.start &&
    a.end === b.end &&
    a.timezone.trim() === b.timezone.trim() &&
    a.allDay.length === b.allDay.length &&
    a.allDay.every((day) => b.allDay.includes(day))
  );
}

export function quietDraftError(draft: QuietDraft, enabled: boolean): string | null {
  const hasStart = Boolean(draft.start);
  const hasEnd = Boolean(draft.end);
  if (hasStart !== hasEnd) return t("notificationSettings.quiet.error.bothTimes");
  if (hasStart && (!TIME_PATTERN.test(draft.start) || !TIME_PATTERN.test(draft.end))) {
    return t("notificationSettings.quiet.error.format");
  }
  if (hasStart && draft.start === draft.end) return t("notificationSettings.quiet.error.same");
  if (draft.allDay.length === QUIET_DAYS.length) {
    return t("notificationSettings.quiet.error.everyDay");
  }
  if (enabled && !hasStart && draft.allDay.length === 0) {
    return t("notificationSettings.quiet.error.nothing");
  }
  const zone = draft.timezone.trim();
  if (zone && !validTimeZone(zone)) return t("notificationSettings.quiet.error.zone", { zone });
  return null;
}
