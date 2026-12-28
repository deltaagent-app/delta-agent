import { useEffect, useId, useMemo, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { TimeInput, type ISOTimeString } from "@astryxdesign/core/TimeInput";
import { t } from "../i18n";
import {
  errorMessage,
  previewSchedule,
  type ScheduleMissedRun,
  type SchedulePreview,
  type SchedulePreviewInput,
  type ScheduleWeekday,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { browserTimeZone, formatDate, formatRunTime, formatRunTimeIn } from "../lib/format";
import { knownTimeZones, TIME_PATTERN } from "../lib/quietHours";
import { Icon } from "./Icon";

/*
 * When a schedule runs: the fields a Work schedule (ScheduleDialog) and a
 * schedule of an Agent thread (pages/agent/Schedules.tsx) share. The server
 * reads both calendars by one set of rules and previews them.
 */

export const ALL_DAYS: ScheduleWeekday[] = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"];

/** The days of the week with their names in the format locale (2024-01-01 was a Monday). */
function weekdayList(): { value: ScheduleWeekday; label: string; name: string }[] {
  return ALL_DAYS.map((value, index) => {
    const noon = Date.UTC(2024, 0, 1 + index, 12);
    return {
      value,
      label: formatDate(noon, { weekday: "short", timeZone: "UTC" }),
      name: formatDate(noon, { weekday: "long", timeZone: "UTC" }),
    };
  });
}

function dayPresets(): { key: string; label: string; days: ScheduleWeekday[] }[] {
  return [
    { key: "every", label: t("scheduleDialog.days.everyDay"), days: ALL_DAYS },
    {
      key: "weekdays",
      label: t("scheduleDialog.days.weekdays"),
      days: ["mon", "tue", "wed", "thu", "fri"],
    },
    { key: "weekends", label: t("scheduleDialog.days.weekends"), days: ["sat", "sun"] },
  ];
}

function sameDays(a: readonly string[], b: readonly string[]): boolean {
  return a.length === b.length && a.every((day) => b.includes(day));
}

export interface Calendar {
  times: string[];
  weekdays: ScheduleWeekday[];
  /** "" is the server's zone. */
  timezone: string;
}

/** Times of day, days of the week and the zone they are read in. */
export function CalendarFields({
  value,
  onChange,
  maxTimes,
  serverZone,
}: {
  value: Calendar;
  onChange: (next: Calendar) => void;
  /** Mirrors the server's cap. */
  maxTimes: number;
  /** The zone an empty field stands for, once a preview named it. */
  serverZone?: string;
}): ReactNode {
  const { times, weekdays, timezone } = value;
  const zones = useMemo(knownTimeZones, []);
  const zoneList = useId();

  const setTime = (index: number, next: string) =>
    onChange({ ...value, times: times.map((item, at) => (at === index ? next : item)) });
  const addTime = () => {
    if (times.length >= maxTimes) return;
    // Suggest the hour after the latest time, so a new row is never a duplicate.
    const latest = [...times].filter((time) => TIME_PATTERN.test(time)).sort().at(-1);
    const hour = latest ? (Number(latest.slice(0, 2)) + 1) % 24 : 9;
    onChange({ ...value, times: [...times, `${String(hour).padStart(2, "0")}:00`] });
  };
  const removeTime = (index: number) => {
    if (times.length > 1) onChange({ ...value, times: times.filter((_, at) => at !== index) });
  };
  const toggleDay = (day: ScheduleWeekday) => {
    // At least one day stays lit: an empty set would mean every day.
    if (weekdays.includes(day) && weekdays.length === 1) return;
    const next = weekdays.includes(day)
      ? weekdays.filter((item) => item !== day)
      : ALL_DAYS.filter((item) => item === day || weekdays.includes(item));
    onChange({ ...value, weekdays: next });
  };

  return (
    <div className="schedule-calendar">
      <fieldset className="form-field schedule-calendar__times">
        <legend className="form-label">
          {t("scheduleDialog.times.legend")}{" "}
          <span className="form-required">{t("scheduleDialog.required")}</span>
        </legend>
        <div className="schedule-times">
          {times.map((time, index) => (
            <div className="schedule-time" key={index}>
              <TimeInput
                label={t("scheduleDialog.time.label", { number: index + 1 })}
                isLabelHidden
                hourFormat="24h"
                width={128}
                controlClassName="schedule-time__input"
                value={TIME_PATTERN.test(time) ? (time as ISOTimeString) : undefined}
                onChange={(next) => setTime(index, next ?? "")}
              />
              <IconButton
                label={
                  time
                    ? t("scheduleDialog.time.remove", { time })
                    : t("scheduleDialog.time.removeNth", { number: index + 1 })
                }
                icon={<Icon name="close" size={12} />}
                variant="ghost"
                size="sm"
                tooltip={t("scheduleDialog.time.remove.tooltip")}
                onClick={() => removeTime(index)}
                isDisabled={times.length <= 1}
              />
            </div>
          ))}
          <Button
            label={t("scheduleDialog.time.add")}
            variant="ghost"
            icon={<Icon name="plus" size={12} />}
            isDisabled={times.length >= maxTimes}
            onClick={addTime}
          />
        </div>
      </fieldset>
      <fieldset className="form-field">
        <legend className="form-label">{t("scheduleDialog.days.label")}</legend>
        <div className="chips schedule-days" role="group" aria-label={t("scheduleDialog.days.group")}>
          {weekdayList().map((day) => {
            const active = weekdays.includes(day.value);
            const last = active && weekdays.length === 1;
            return (
              <PlainButton
                key={day.value}
                className="chip schedule-day"
                data-active={active}
                aria-pressed={active}
                aria-label={day.name}
                tooltip={last ? t("scheduleDialog.days.lastOn", { day: day.name }) : day.name}
                aria-disabled={last || undefined}
                onClick={() => toggleDay(day.value)}
              >
                {day.label}
              </PlainButton>
            );
          })}
        </div>
        <div className="schedule-day-presets">
          {dayPresets().map((item) => (
            <PlainButton
              key={item.key}
              className="link-button"
              aria-pressed={sameDays(weekdays, item.days)}
              onClick={() => onChange({ ...value, weekdays: item.days })}
            >
              {item.label}
            </PlainButton>
          ))}
        </div>
      </fieldset>
      <TextInput
        label={t("scheduleDialog.zone.label")}
        description={t("scheduleDialog.zone.description")}
        list={zoneList}
        controlClassName="input--mono schedule-zone__input"
        value={timezone}
        onChange={(next) => onChange({ ...value, timezone: next })}
        placeholder={
          serverZone && !timezone.trim()
            ? t("scheduleDialog.zone.serverNamed", { zone: serverZone })
            : t("scheduleDialog.zone.server")
        }
        autoComplete="off"
        hasSpellCheck={false}
      />
      <datalist id={zoneList}>
        {zones.map((zone) => (
          <option key={zone} value={zone} />
        ))}
      </datalist>
    </div>
  );
}

/** What happens to runs that were due while the server was down. */
export function MissedRunField({
  value,
  onChange,
  hint,
}: {
  value: ScheduleMissedRun;
  onChange: (next: ScheduleMissedRun) => void;
  hint: string;
}): ReactNode {
  const label = useId();
  return (
    <div className="form-field">
      <span className="form-label" id={label}>
        {t("scheduleDialog.missed.label")}
      </span>
      <SegmentedControl
        label={t("scheduleDialog.missed.label")}
        aria-labelledby={label}
        size="sm"
        className="schedule-missed"
        value={value}
        onChange={(next) => onChange(next === "run_once" ? "run_once" : "skip")}
      >
        <SegmentedControlItem value="skip" label={t("scheduleDialog.missed.skip")} />
        <SegmentedControlItem value="run_once" label={t("scheduleDialog.missed.runOnce")} />
      </SegmentedControl>
      <span className="form-hint">{hint}</span>
    </div>
  );
}

/**
 * Asks the server when a cadence would run, by the scheduler's own rules.
 * null while the fields do not hold one yet.
 */
export function useSchedulePreview(input: SchedulePreviewInput | null): {
  preview: SchedulePreview | null;
  error: string | null;
} {
  const [preview, setPreview] = useState<SchedulePreview | null>(null);
  const [error, setError] = useState<string | null>(null);
  const key = input ? JSON.stringify(input) : "";
  useEffect(() => {
    if (!key) {
      setPreview(null);
      setError(null);
      return;
    }
    const controller = new AbortController();
    const timer = window.setTimeout(() => {
      previewSchedule(JSON.parse(key) as SchedulePreviewInput, controller.signal)
        .then((result) => {
          setPreview(result);
          setError(null);
        })
        .catch((failure: unknown) => {
          if (controller.signal.aborted) return;
          setPreview(null);
          setError(errorMessage(failure));
        });
    }, 250);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [key]);
  return { preview, error };
}

/** The next runs in the reader's time, with the schedule's own zone beside them. */
export function SchedulePreviewList({
  preview,
  error,
  zone,
  empty,
}: {
  preview: SchedulePreview | null;
  error: string | null;
  /** The calendar's zone; "" for an interval. */
  zone: string;
  /** What to fill in while there is nothing to preview. */
  empty: string;
}): ReactNode {
  const label = useId();
  const viewerZone = useMemo(browserTimeZone, []);
  const showZoneTimes = Boolean(zone && viewerZone && zone !== viewerZone);
  return (
    <div className="schedule-preview" aria-live="polite">
      <span className="form-label" id={label}>
        {t("scheduleDialog.preview.label")}
        {viewerZone ? (
          <span className="schedule-preview__zone"> · {t("scheduleDialog.preview.yourTime")}</span>
        ) : null}
      </span>
      {preview && preview.next_runs.length ? (
        <ol className="schedule-preview__list" aria-labelledby={label}>
          {preview.next_runs.map((iso) => (
            <li key={iso} className="schedule-preview__run">
              <time dateTime={iso}>{formatRunTime(iso)}</time>
              {showZoneTimes ? (
                <span className="schedule-preview__zone">
                  {t("scheduleDialog.preview.inZone", { time: formatRunTimeIn(iso, zone), zone })}
                </span>
              ) : null}
            </li>
          ))}
        </ol>
      ) : error ? (
        <span className="form-hint schedule-preview__error">{error}</span>
      ) : (
        <span className="form-hint">{empty}</span>
      )}
    </div>
  );
}
