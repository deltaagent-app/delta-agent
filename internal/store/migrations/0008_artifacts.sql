-- Phase 9: project artifacts.
--
-- An artifact is a self-contained HTML deliverable produced by an agent or a
-- human: a page, document, slide deck, design board or whiteboard. The HTML is
-- stored in SQLite so backups/exports carry deliverables, and it is always
-- rendered in a sandboxed iframe rather than as trusted application code.
--
-- artifacts are project-scoped and may reference the task/run that produced
-- them. task_id/run_id are deliberately not foreign keys: a deliverable can
-- outlive task retention, and history must stay readable.

CREATE TABLE IF NOT EXISTS artifact (
  id           TEXT PRIMARY KEY,
  project_id   TEXT,
  task_id      TEXT,
  run_id       TEXT,
  artifact_key TEXT,
  type         TEXT NOT NULL,
  title        TEXT NOT NULL,
  description  TEXT NOT NULL DEFAULT '',
  html         TEXT NOT NULL,
  version      INTEGER NOT NULL DEFAULT 1,
  created_by   TEXT NOT NULL DEFAULT 'user', -- user|agent
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

-- A keyed artifact is revised in place within one task. Human-created and
-- unkeyed artifacts are always new rows.
CREATE UNIQUE INDEX IF NOT EXISTS idx_artifact_task_key
  ON artifact(task_id, artifact_key)
  WHERE task_id IS NOT NULL AND artifact_key IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_artifact_project
  ON artifact(project_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_artifact_task
  ON artifact(task_id, updated_at);
