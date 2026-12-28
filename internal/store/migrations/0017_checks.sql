-- Project checks.
--
-- Additive, in-place upgrade. A check is a command the operator defines for a
-- project (for this repository, `make verify`). Platform runs it in a task's
-- working directory when a turn settles into review, or when a human asks,
-- and shows the result beside the rubric. A check never changes task status,
-- never ticks a rubric criterion and never marks a task done.
--
--   * project_check holds the definition. The table is not called "check"
--     because CHECK is an SQL keyword. Checks run in created_at order.
--   * check_run is one execution. name and command are snapshotted when the
--     run is queued, so editing or deleting a definition keeps history
--     readable. output is the last 64 KiB of combined stdout and stderr.
--     status is queued|running|passed|failed|timeout|error|cancelled; a row
--     left queued or running by a stopped process is marked error with reason
--     "interrupted" at boot. Only the newest few rows per (task, check) are
--     kept.
--   * rubric.check_ids binds criteria to checks: a JSON array aligned with
--     rubric.criteria, "" for an unbound criterion. task.rubric_check_ids is
--     the same snapshot taken with task.rubric. Both are NULL on existing rows,
--     which keeps every older rubric snapshot working unbound.
--
-- No hard foreign keys, like the rest of the review tables: definitions, tasks
-- and runs are deleted independently and history must stay readable.

CREATE TABLE IF NOT EXISTS project_check (
  id              TEXT PRIMARY KEY,
  project_id      TEXT,
  name            TEXT NOT NULL,
  command         TEXT NOT NULL,
  timeout_seconds INTEGER NOT NULL DEFAULT 600,
  enabled         INTEGER NOT NULL DEFAULT 1,
  run_on_review   INTEGER NOT NULL DEFAULT 1,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_project_check_project ON project_check(project_id, created_at);

CREATE TABLE IF NOT EXISTS check_run (
  id               TEXT PRIMARY KEY,
  task_id          TEXT NOT NULL,
  run_id           TEXT,
  check_id         TEXT NOT NULL,
  name             TEXT NOT NULL,
  command          TEXT NOT NULL,
  dir              TEXT NOT NULL DEFAULT '',
  source           TEXT NOT NULL DEFAULT 'review', -- review|manual
  status           TEXT NOT NULL,
  exit_code        INTEGER,
  output           TEXT NOT NULL DEFAULT '',
  output_truncated INTEGER NOT NULL DEFAULT 0,
  reason           TEXT NOT NULL DEFAULT '',
  duration_ms      INTEGER NOT NULL DEFAULT 0,
  created_at       INTEGER NOT NULL,
  started_at       INTEGER,
  finished_at      INTEGER
);

CREATE INDEX IF NOT EXISTS idx_check_run_task   ON check_run(task_id, check_id, created_at);
CREATE INDEX IF NOT EXISTS idx_check_run_status ON check_run(status);

ALTER TABLE rubric ADD COLUMN check_ids        TEXT;
ALTER TABLE task   ADD COLUMN rubric_check_ids TEXT;
