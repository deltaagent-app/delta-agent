/** Fired after a schedule is created, edited, deleted, paused or resumed. */
export const SCHEDULES_CHANGED_EVENT = "platform:schedules-changed";

export function notifySchedulesChanged(): void {
  if (typeof window === "undefined") return;
  window.dispatchEvent(new Event(SCHEDULES_CHANGED_EVENT));
}
