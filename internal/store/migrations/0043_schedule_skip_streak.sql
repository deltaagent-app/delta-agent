-- A schedule held behind a task that never ends.
--
-- The scheduler skips an occurrence while the schedule's previous task is
-- still queued, starting, running, needs_input or waiting. Until now it only
-- wrote a schedule.skipped timeline row, so a run that hung for a day left the
-- schedule looking healthy: enabled, with a next_run_at that kept advancing.
-- These columns hold the current run of consecutive skips (the streak):
--
--   * skipped_since is the due time of the first skipped occurrence.
--   * skipped_count counts the skipped occurrences.
--   * blocked_by_task_id is the live task they were skipped for.
--   * skip_alerted_at is when the schedule_blocked notification went out for
--     this streak, so it is sent once per blocking task.
--
-- All four are cleared when the schedule creates a task again. Additive and
-- safe on an existing database: every existing row starts with no streak.

ALTER TABLE schedule ADD COLUMN skipped_since INTEGER;
ALTER TABLE schedule ADD COLUMN skipped_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE schedule ADD COLUMN blocked_by_task_id TEXT;
ALTER TABLE schedule ADD COLUMN skip_alerted_at INTEGER;
