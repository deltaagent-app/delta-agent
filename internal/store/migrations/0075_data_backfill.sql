-- One-time data backfills that rewrite stored rows in batches.
--
-- Additive, in-place upgrade: one new table, nothing existing changes.
--
-- name identifies the backfill, completed_at is when its last batch finished
-- (and the backfill is not to run again). A pass interrupted before that has
-- no row and resumes on the next boot. Backups taken before a backfill still
-- hold what it rewrote.
CREATE TABLE IF NOT EXISTS data_backfill (
  name         TEXT PRIMARY KEY,
  completed_at INTEGER NOT NULL
);
