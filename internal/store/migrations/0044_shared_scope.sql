-- Which projects an instance-wide connection or shared secret reaches.
--
-- Additive, in-place upgrade: two new columns with a default that keeps every
-- existing row as it was, and two new tables.
--
--   * connection.scope is all (every project, the default and what every
--     existing connection did) or projects (only the projects listed in
--     connection_project). A project's opt-out (connection_opt_out) still
--     applies on top of either.
--   * secret.scope does the same for a shared secret: a secret defined in the
--     global settings, stored with an empty project_id, that projects use as
--     if it were their own. A project secret of the same name wins inside that
--     project. A project secret ignores the column and keeps 'all'.
--   * connection_project and secret_project are the allow-lists of a scope of
--     projects. Setting the scope back to all clears the list.
--
-- No hard foreign keys, like the rest of the newer tables: deleting a project,
-- connection or secret removes its rows here in the store.

ALTER TABLE connection ADD COLUMN scope TEXT NOT NULL DEFAULT 'all';   -- all|projects

CREATE TABLE IF NOT EXISTS connection_project (
  connection_id TEXT NOT NULL,
  project_id    TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  PRIMARY KEY (connection_id, project_id)
);

CREATE INDEX IF NOT EXISTS idx_connection_project_project ON connection_project(project_id);

ALTER TABLE secret ADD COLUMN scope TEXT NOT NULL DEFAULT 'all';       -- all|projects

CREATE TABLE IF NOT EXISTS secret_project (
  secret_id  TEXT NOT NULL,
  project_id TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (secret_id, project_id)
);

CREATE INDEX IF NOT EXISTS idx_secret_project_project ON secret_project(project_id);
