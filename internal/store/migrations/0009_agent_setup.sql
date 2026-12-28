-- Phase 10: project setup.
--
-- agent_setup is one project-setup session. A Claude Code task reads the
-- project and ends its reply with a platform:agents block; the parsed roster is
-- stored here as JSON and replaced by each revision. A human approves a subset
-- and the platform creates those profiles, recording their ids.
--
-- fingerprints lists the proposal blocks already captured, so re-reading a
-- transcript after a restart cannot replay an old revision over a newer one.
--
-- task_id is unique: a task is the setup run for at most one session. It is not
-- a foreign key, matching learning and artifact; the row is deleted with its
-- task by retention and with its project on project delete.

CREATE TABLE IF NOT EXISTS agent_setup (
  id                  TEXT PRIMARY KEY,
  project_id          TEXT NOT NULL,
  task_id             TEXT NOT NULL,
  status              TEXT NOT NULL DEFAULT 'scanning', -- scanning|proposed|applied|discarded
  focus               TEXT NOT NULL DEFAULT '',
  summary             TEXT NOT NULL DEFAULT '',
  proposals           TEXT NOT NULL DEFAULT '[]',
  revision            INTEGER NOT NULL DEFAULT 0,
  created_profile_ids TEXT NOT NULL DEFAULT '[]',
  fingerprints        TEXT NOT NULL DEFAULT '[]', -- blocks already captured
  created_at          INTEGER NOT NULL,
  updated_at          INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_setup_task
  ON agent_setup(task_id);
CREATE INDEX IF NOT EXISTS idx_agent_setup_project
  ON agent_setup(project_id, created_at);
