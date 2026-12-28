-- Phase 6: projects.
--
-- A project is a named working directory. It is the tenant for everything the
-- operator works on: tasks, agent profiles, skills, memories, schedules and
-- templates all belong to exactly one project. The dashboard, task list,
-- fleet, automations and library read through the selected project's id.
--
-- project_id is nullable on every table: rows written before projects existed
-- carry NULL and are adopted by the first project created (see
-- store.AdoptUnfiled). A NULL project_id therefore means "unfiled", not
-- "shared".

CREATE TABLE IF NOT EXISTS project (
  id          TEXT PRIMARY KEY,
  name        TEXT NOT NULL,
  path        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  archived    INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

ALTER TABLE task          ADD COLUMN project_id TEXT;
ALTER TABLE agent_profile ADD COLUMN project_id TEXT;
ALTER TABLE skill         ADD COLUMN project_id TEXT;
ALTER TABLE memory        ADD COLUMN project_id TEXT;
ALTER TABLE schedule      ADD COLUMN project_id TEXT;
ALTER TABLE template      ADD COLUMN project_id TEXT;

CREATE INDEX IF NOT EXISTS idx_project_path       ON project(path);
CREATE INDEX IF NOT EXISTS idx_task_project       ON task(project_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_profile_project    ON agent_profile(project_id, archived);
CREATE INDEX IF NOT EXISTS idx_skill_project      ON skill(project_id, archived);
CREATE INDEX IF NOT EXISTS idx_memory_project     ON memory(project_id, archived);
CREATE INDEX IF NOT EXISTS idx_schedule_project   ON schedule(project_id, enabled);
CREATE INDEX IF NOT EXISTS idx_template_project   ON template(project_id);
