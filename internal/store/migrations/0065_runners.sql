-- Remote runners.
--
-- Additive, in-place upgrade: one new table and four columns that default
-- to "this machine".
--
--   * runner is a machine that runs agents for this server: the same
--     binary started as `platform runner`, which dials in with its token.
--     token_sha256 is the hex SHA-256 of the token (plr_…), which is shown
--     once and never stored. max_concurrent is the runner's own queue
--     limit; 0 uses [queue] max_concurrent. hostname, os, version, backend,
--     agents (a JSON array) and last_seen_at are what the runner said when
--     it last connected.
--   * project.runner_id names the runner the project's new tasks run on
--     ('' = this machine) and project.runner_path the checkout's path on
--     it ('' = the project's own path).
--   * task.runner_id is where the task runs, fixed when it is created; its
--     repo_path is the path on that machine.
--   * run.runner_id is where the run ran. Its workspace and pane ids carry
--     the runner id as a prefix ("<runner id>/<herdr id>").

CREATE TABLE IF NOT EXISTS runner (
  id             TEXT PRIMARY KEY,
  name           TEXT NOT NULL UNIQUE,
  token_sha256   TEXT NOT NULL,
  max_concurrent INTEGER NOT NULL DEFAULT 0,
  hostname       TEXT NOT NULL DEFAULT '',
  os             TEXT NOT NULL DEFAULT '',
  version        TEXT NOT NULL DEFAULT '',
  backend        TEXT NOT NULL DEFAULT '',
  agents         TEXT NOT NULL DEFAULT '[]',
  last_seen_at   INTEGER NOT NULL DEFAULT 0,
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS runner_token ON runner (token_sha256);

ALTER TABLE project ADD COLUMN runner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE project ADD COLUMN runner_path TEXT NOT NULL DEFAULT '';
ALTER TABLE task ADD COLUMN runner_id TEXT NOT NULL DEFAULT '';
ALTER TABLE run ADD COLUMN runner_id TEXT NOT NULL DEFAULT '';
