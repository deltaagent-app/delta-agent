import type { AgentSchedule, AgentScheduleInput, ScheduleWeekday, ThreadSourcesView } from "./api";
import { CHOICE_PROBLEMS } from "./chatChoice";

/* Pure helpers for schedules of an Agent thread: no React, no i18n, so
   node --test can import them (scripts/agentSchedules.test.mjs). */

/** The server's caps (contracts/api.md, Schedules). */
export const MAX_SCHEDULE_QUESTION_BYTES = 8 * 1024;
export const MAX_AGENT_SCHEDULE_TIMES = 6;

/** Where Settings lists every schedule the person has. */
export const AGENT_SCHEDULES_SECTION = "agent-schedules";

const TIME = /^([01]\d|2[0-3]):[0-5]\d$/;

/** Failure codes of a run that was skipped: nothing was asked. */
const SKIPS = new Set<string>(["paused", "agent_paused", "missed", "busy", "account_off", "reports_full", "agent_off", "platform_budget_reached", "automation_budget_reached", ...CHOICE_PROBLEMS]);

export function runSkipped(failure: string | undefined): boolean {
  return SKIPS.has(failure ?? "");
}

export type ScheduleState = "running" | "stopped" | "paused" | "archived" | "waiting";

/** What a schedule is doing, the most telling first. */
export function scheduleState(schedule: AgentSchedule): ScheduleState {
  if (schedule.last_run?.state === "pending") return "running";
  if (!schedule.enabled) return schedule.stopped ? "stopped" : "paused";
  return schedule.thread_archived ? "archived" : "waiting";
}

/** What the form holds. */
export interface ScheduleDraft {
  question: string;
  output: AgentSchedule["output"];
  times: string[];
  weekdays: ScheduleWeekday[];
  timezone: string;
  missed_run: AgentSchedule["missed_run"];
  notify: boolean;
  notify_text: boolean;
}

/** A schedule's fields for the form; a new one is a report on Monday at 09:00 in the person's zone. */
export function scheduleDraft(schedule: AgentSchedule | null, zone: string): ScheduleDraft {
  if (!schedule) {
    return {
      question: "", output: "report", times: ["09:00"], weekdays: ["mon"], timezone: zone,
      missed_run: "run_once", notify: true, notify_text: false,
    };
  }
  return {
    question: schedule.question, output: schedule.output, times: [...schedule.times],
    // Stored empty means every day.
    weekdays: schedule.weekdays.length ? [...schedule.weekdays] : ["mon", "tue", "wed", "thu", "fri", "sat", "sun"],
    timezone: schedule.timezone, missed_run: schedule.missed_run, notify: schedule.notify, notify_text: schedule.notify_text,
  };
}

/** Why a draft cannot be saved, or "" when it can. */
export function draftProblem(draft: ScheduleDraft): "" | "question" | "long" | "times" {
  const question = draft.question.trim();
  if (!question) return "question";
  if (new TextEncoder().encode(question).length > MAX_SCHEDULE_QUESTION_BYTES) return "long";
  return draft.times.length && draft.times.every((time) => TIME.test(time)) ? "" : "times";
}

/** The request body of a draft. The answer goes into a notification only while there is one. */
export function draftInput(draft: ScheduleDraft): AgentScheduleInput {
  return {
    ...draft,
    question: draft.question.trim(),
    timezone: draft.timezone.trim(),
    notify_text: draft.notify && draft.notify_text,
  };
}

/** What a schedule's runs will read, judged by the thread's Work sources now. */
export function sourcesNote(sources: ThreadSourcesView | undefined): "none" | "fixed" | "moving" {
  if (!sources?.projects.length) return "none";
  return sources.range.preset === "custom" ? "fixed" : "moving";
}
