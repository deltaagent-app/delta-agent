-- Spend limits across projects, per task and for automations.
--
-- Additive, in-place upgrade.
--
--   * spend_policy is one row (id 1): the limits that apply to all projects
--     together, as JSON like project.cost_policy, with a revision for
--     optimistic writes. It starts with an early warning at 80% and no limit.
--   * spend_alert remembers which spend alerts went out, keyed by scope,
--     period and level (platform:day:2026-12-08:warning), so a restart never
--     sends one twice. Rows older than 60 days are pruned.
--   * task.spend_base_usd is the task's recorded spend when a person last
--     replied to it, started it again or handed work back. The task limit
--     counts the spend above it, so a reply lets the agent continue for one
--     more limit.

CREATE TABLE IF NOT EXISTS spend_policy (
  id       INTEGER PRIMARY KEY CHECK (id = 1),
  policy   TEXT NOT NULL DEFAULT '{}',
  revision INTEGER NOT NULL DEFAULT 1
);
INSERT OR IGNORE INTO spend_policy (id, policy) VALUES (1, '{"alert_percent":80}');

CREATE TABLE IF NOT EXISTS spend_alert (
  key        TEXT PRIMARY KEY,
  created_at INTEGER NOT NULL
);

ALTER TABLE task ADD COLUMN spend_base_usd REAL NOT NULL DEFAULT 0;

CREATE INDEX IF NOT EXISTS idx_task_created_by ON task(created_by_task_id)
  WHERE created_by_task_id IS NOT NULL;
