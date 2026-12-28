-- Registry logins for devcontainer features.
--
-- Additive, in-place upgrade: two new tables.
--
--   * registry_login holds a username and a password (or token) for one
--     container registry, by its host and port in lower case (ghcr.io,
--     registry.example.com:5000), one login per registry. The server
--     downloads a project's private devcontainer features with it; it never
--     reaches an agent, the engine or an image. password is sealed with the
--     secrets key, like secret.value.
--   * scope is all (every project, the default) or projects (only those in
--     registry_login_project), as for a connection or a shared secret.
--
-- No foreign keys, like the other share tables: deleting a project or a
-- login removes its rows here in the store.

CREATE TABLE IF NOT EXISTS registry_login (
  id         TEXT PRIMARY KEY,
  registry   TEXT NOT NULL UNIQUE,
  username   TEXT NOT NULL,
  password   TEXT NOT NULL,             -- sealed
  scope      TEXT NOT NULL DEFAULT 'all', -- all|projects
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS registry_login_project (
  registry_login_id TEXT NOT NULL,
  project_id        TEXT NOT NULL,
  created_at        INTEGER NOT NULL,
  PRIMARY KEY (registry_login_id, project_id)
);

CREATE INDEX IF NOT EXISTS idx_registry_login_project_project ON registry_login_project(project_id);
