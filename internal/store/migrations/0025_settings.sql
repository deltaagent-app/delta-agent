-- Runtime settings overrides.
--
-- Additive, in-place upgrade: one new table, nothing existing changes. Before
-- this migration every setting came from config.toml and a change meant
-- editing the file and restarting. Now the settings page can change a small,
-- fixed set of them live. config.toml stays the base: the server layers these
-- rows over it at start-up and after each change, and never rewrites the file
-- (the TOML encoder would drop its comments). A database upgraded from an
-- older version starts with no overrides, so every value is the file's.
--
--   * key is the config.toml path it overrides: queue.max_concurrent,
--     queue.max_per_repo, git.worktrees, ui.notifications,
--     storage.retention_days, or notifications.webhooks.<name> for one
--     webhook destination.
--   * value is JSON: a number or boolean for the scalar keys; for a
--     destination {url, format, events} or {removed: true}, a tombstone that
--     hides a destination config.toml defines. A destination's URL is the
--     secret (a Slack incoming-webhook path is the credential): it lives here
--     because the file cannot be rewritten, is never returned by the API, is
--     not exported and never appears on the timeline.
--   * Deleting a row is "reset to the file value".
--
-- Settings are instance-wide, like config.toml, so the table has no
-- project_id. Each change is also an event row with no task
-- (type settings.changed), written in the same transaction.

CREATE TABLE IF NOT EXISTS setting_override (
  key        TEXT PRIMARY KEY,
  value      TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);
