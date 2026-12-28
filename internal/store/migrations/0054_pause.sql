-- A pause holds new agent work back.
--
-- Additive, in-place upgrade: one new table, nothing existing changes. A
-- database upgraded from an older version starts with no row, so nothing is
-- paused.
--
-- While a row exists the queue admits no task in its scope, schedules skip
-- their occurrences, task-starting triggers skip their fires, subtask blocks
-- are refused and a manual start or retry is refused. Agents already running
-- finish their turn. The row is the durable state: the server reads it at
-- start-up, so a pause survives a restart.
--
--   * project_id is the paused project, or '' for the whole instance. A
--     project's row is removed with the project.
--   * paused_at is when the pause began (Unix milliseconds UTC).
--   * reason is the optional note the human gave.
--   * source is where it came from: ui, cli or api.
--
-- Each pause, resume and stop-all is also an event row with no task (types
-- platform.paused, platform.resumed, platform.stopped), written in the same
-- transaction as the row change.

CREATE TABLE IF NOT EXISTS pause (
  project_id TEXT PRIMARY KEY,
  paused_at  INTEGER NOT NULL,
  reason     TEXT NOT NULL DEFAULT '',
  source     TEXT NOT NULL DEFAULT ''
);
