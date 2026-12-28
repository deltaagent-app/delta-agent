/* A person's timezone (contracts/api.md, A person's timezone): Agent Work
   sources count their days and Insights its weeks in it. No React, no
   i18n, so node --test can import it (scripts/timeZone.test.mjs). */

/** Where Settings › Your account › Time zone lands; the Work sources picker links here. */
export const TIME_ZONE_SECTION = "time-zone";

/** The zone the server cuts a person's days in, and whether they chose it. */
export interface PersonZone {
  zone: string;
  /** The account names it; false follows the browser. */
  own: boolean;
}

/**
 * Their account's choice, else this browser's zone, else UTC: the order
 * the server follows with the X-Platform-Timezone header.
 */
export function personZone(user: { timezone?: string } | null | undefined, browser: string): PersonZone {
  const chosen = user?.timezone?.trim() ?? "";
  if (chosen) return { zone: chosen, own: true };
  return { zone: browser || "UTC", own: false };
}
