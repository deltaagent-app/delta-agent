-- How far an unfinished one-time data backfill got.
--
-- Additive, in-place upgrade: one new table, nothing existing changes.
--
-- A backfill that scans rows by rowid saves the last rowid it finished, so a
-- pass cut short by a restart resumes after it instead of scanning from the
-- start. needs_merge marks a pass that left search rows to purge with a later
-- index merge. data_backfill still records only completed backfills, and
-- MarkBackfillDone drops the progress row.
CREATE TABLE IF NOT EXISTS data_backfill_progress (
  name        TEXT PRIMARY KEY,
  cursor      INTEGER NOT NULL,
  needs_merge INTEGER NOT NULL DEFAULT 0,
  updated_at  INTEGER NOT NULL
);
