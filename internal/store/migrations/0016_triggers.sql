-- Inbound triggers.
--
-- Additive, in-place upgrade. A trigger lets something outside Platform (a CI
-- job, a git hook, a script) start a task with one HTTP call to
-- POST /api/triggers/{id}/fire, authenticated by the trigger's own secret.
--
--   * task_trigger holds the definition. It mirrors a schedule's task fields
--     (prompt, profile/template, repo/agent/model/effort/worktree) plus the
--     fire guards (enabled, skip_while_active, min_interval_seconds) and the
--     run state Platform owns (last_fired_at, last_task_id, fire_count).
--     The table is not called "trigger" because TRIGGER is an SQL keyword.
--   * secret_hash is the lowercase hex SHA-256 of the secret. The secret
--     itself is never stored; it is returned once, on create and on rotate.
--   * task_trigger_fire remembers an Idempotency-Key for 24 hours so a retried
--     call returns the first task instead of creating another. Rows older than
--     24 hours are pruned whenever a trigger fires.
--   * task.trigger_id records the trigger that created a task, next to
--     schedule_id. Like schedule_id it has no foreign key: deleting a trigger
--     keeps the tasks it created, and existing rows stay NULL.

CREATE TABLE IF NOT EXISTS task_trigger (
  id                   TEXT PRIMARY KEY,
  project_id           TEXT,
  name                 TEXT NOT NULL,
  prompt               TEXT NOT NULL,
  profile_id           TEXT,
  template_id          TEXT,
  repo_path            TEXT,
  agent_kind           TEXT,
  agent_model          TEXT,
  agent_effort         TEXT,
  worktree             INTEGER NOT NULL DEFAULT 0,
  enabled              INTEGER NOT NULL DEFAULT 1,
  secret_hash          TEXT NOT NULL,
  skip_while_active    INTEGER NOT NULL DEFAULT 1,
  min_interval_seconds INTEGER NOT NULL DEFAULT 0,
  last_fired_at        INTEGER,
  last_task_id         TEXT,
  fire_count           INTEGER NOT NULL DEFAULT 0,
  created_at           INTEGER NOT NULL,
  updated_at           INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_task_trigger_project ON task_trigger(project_id);

CREATE TABLE IF NOT EXISTS task_trigger_fire (
  trigger_id      TEXT NOT NULL,
  idempotency_key TEXT NOT NULL,
  task_id         TEXT NOT NULL,
  created_at      INTEGER NOT NULL,
  PRIMARY KEY (trigger_id, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_task_trigger_fire_created ON task_trigger_fire(created_at);

ALTER TABLE task ADD COLUMN trigger_id TEXT;
