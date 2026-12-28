-- Connections and secrets.
--
-- Additive, in-place upgrade: four new tables, nothing existing changes.
--
--   * connection is an instance-wide link to a third-party service, like
--     config.toml and setting_override it has no project_id. kind is mcp (an
--     MCP server every agent CLI loads at launch: transport stdio, http or
--     sse) or api (an HTTP API whose credentials reach the agent's shell as
--     environment variables). env and headers are JSON objects of credential
--     values, sealed with the instance key (see internal/secretbox): they are
--     never returned by the API, never exported and never on the timeline.
--     Only their names are.
--   * connection_opt_out lists the projects that switched a connection off.
--     Every project uses every enabled connection unless it has a row here.
--   * secret belongs to one project. name and description are rendered into a
--     task's context; value is sealed and handed to the task's agent only when
--     it asks for it through the API. always_ask makes that wait for the
--     human's consent. Names are unique per project, ignoring case.
--   * secret_request is one consent request for an always_ask secret: the
--     agent asks (pending), the human approves or denies, and may revoke an
--     approval later. An approved request lets that task read the secret
--     until it is revoked. secret_name is a snapshot, so history stays
--     readable after a rename or delete.
--
-- No hard foreign keys, like the rest of the newer tables: projects, tasks and
-- secrets are deleted independently, and the store removes dependent rows.

CREATE TABLE IF NOT EXISTS connection (
  id          TEXT PRIMARY KEY,
  name        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  kind        TEXT NOT NULL,              -- mcp|api
  transport   TEXT NOT NULL DEFAULT '',   -- stdio|http|sse for mcp
  command     TEXT NOT NULL DEFAULT '',
  args        TEXT NOT NULL DEFAULT '[]', -- JSON array of strings
  url         TEXT NOT NULL DEFAULT '',
  env         TEXT NOT NULL DEFAULT '',   -- sealed JSON object
  headers     TEXT NOT NULL DEFAULT '',   -- sealed JSON object
  enabled     INTEGER NOT NULL DEFAULT 1,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_connection_name ON connection(name);

CREATE TABLE IF NOT EXISTS connection_opt_out (
  project_id    TEXT NOT NULL,
  connection_id TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  PRIMARY KEY (project_id, connection_id)
);

CREATE INDEX IF NOT EXISTS idx_connection_opt_out_connection ON connection_opt_out(connection_id);

CREATE TABLE IF NOT EXISTS secret (
  id          TEXT PRIMARY KEY,
  project_id  TEXT NOT NULL,
  name        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  value       TEXT NOT NULL,              -- sealed
  always_ask  INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_secret_project_name ON secret(project_id, name COLLATE NOCASE);

CREATE TABLE IF NOT EXISTS secret_request (
  id          TEXT PRIMARY KEY,
  project_id  TEXT NOT NULL DEFAULT '',
  task_id     TEXT NOT NULL,
  run_id      TEXT NOT NULL DEFAULT '',
  secret_id   TEXT NOT NULL,
  secret_name TEXT NOT NULL,
  reason      TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL,              -- pending|approved|denied|revoked
  created_at  INTEGER NOT NULL,
  decided_at  INTEGER
);

CREATE INDEX IF NOT EXISTS idx_secret_request_task   ON secret_request(task_id, secret_id, created_at);
CREATE INDEX IF NOT EXISTS idx_secret_request_status ON secret_request(status);
