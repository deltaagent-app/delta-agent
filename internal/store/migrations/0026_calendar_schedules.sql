-- Calendar schedules and the missed-run policy.
--
-- Additive, in-place upgrade of the schedule table. Before this migration a
-- schedule could only repeat every interval_minutes, so "nightly at 02:00" or
-- "weekdays at 09:00" could not be expressed.
--
--   * kind is 'interval' (every interval_minutes, as before) or 'calendar'
--     (at one or more times of day on a set of weekdays in an IANA time zone).
--     Every existing row is an interval schedule.
--   * times is the calendar's local times of day, "HH:MM" joined by commas,
--     sorted and unique ("02:00,14:30"). NULL for an interval schedule.
--   * weekdays is the calendar's days, three-letter English names joined by
--     commas in Monday-first order ("mon,tue,wed,thu,fri"). NULL for an
--     interval schedule.
--   * timezone is the calendar's IANA zone ("Europe/Amsterdam"). The
--     orchestrator stores the server's zone when a request leaves it empty,
--     so a row never depends on where the server runs later. NULL for an
--     interval schedule.
--   * interval_minutes stays NOT NULL; a calendar schedule stores 0.
--   * missed_run decides what happens to occurrences that came due while the
--     server was down or too busy to run them on time: 'skip' (jump to the
--     next future occurrence and record schedule.missed) or 'run_once' (one
--     catch-up run, never a burst). New schedules default to 'skip'.
--
-- Existing rows keep the behaviour they had: an interval schedule that came
-- back from downtime always ran one task and then advanced past now, which is
-- 'run_once'. The UPDATE pins those rows to it; it runs once, with this
-- migration, so it never touches a schedule created later.

ALTER TABLE schedule ADD COLUMN kind TEXT NOT NULL DEFAULT 'interval';
ALTER TABLE schedule ADD COLUMN times TEXT;
ALTER TABLE schedule ADD COLUMN weekdays TEXT;
ALTER TABLE schedule ADD COLUMN timezone TEXT;
ALTER TABLE schedule ADD COLUMN missed_run TEXT NOT NULL DEFAULT 'skip';

UPDATE schedule SET missed_run = 'run_once';
