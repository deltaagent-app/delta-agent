-- Webhook delivery log.
--
-- Additive, in-place upgrade: one new table, nothing existing changes. Before
-- this migration every task transition was one fire-and-forget POST with no
-- record. Now each (event, destination) pair is a row written before the
-- first attempt, so a delivery that fails is retried with backoff and a
-- pending retry survives a server restart. A database upgraded from an older
-- version simply starts with an empty log.
--
--   * destination is the configured destination's name ("default" for the
--     legacy [notifications] webhook_url). The URL is never stored: its path
--     and query are usually the secret (a Slack incoming-webhook token).
--   * payload is the exact JSON body, so a retry or a redelivery sends the
--     same bytes even if the task changed meanwhile.
--   * state is pending|delivered|failed. next_attempt_at is set only while
--     pending; a pending row whose time has passed is due.
--   * last_status is the HTTP status of the last attempt (NULL when no
--     response arrived); last_error is a short reason without the URL.
--   * redelivery_of points at the row a human asked to send again.
--
-- The log is capped: settled rows older than 30 days, and settled rows beyond
-- the newest 1000, are pruned by the delivery loop. Pending rows are never
-- pruned. No foreign keys, like the other per-task logs: tasks are deleted
-- independently and retention removes a task's deliveries with it.

CREATE TABLE IF NOT EXISTS webhook_delivery (
  id              TEXT PRIMARY KEY,
  project_id      TEXT,
  destination     TEXT NOT NULL,
  event           TEXT NOT NULL,
  task_id         TEXT NOT NULL,
  run_id          TEXT,
  task_title      TEXT NOT NULL DEFAULT '',
  format          TEXT NOT NULL,
  payload         TEXT NOT NULL,
  state           TEXT NOT NULL DEFAULT 'pending',
  attempts        INTEGER NOT NULL DEFAULT 0,
  max_attempts    INTEGER NOT NULL DEFAULT 4,
  last_status     INTEGER,
  last_error      TEXT NOT NULL DEFAULT '',
  next_attempt_at INTEGER,
  redelivery_of   TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL,
  delivered_at    INTEGER
);

CREATE INDEX IF NOT EXISTS idx_webhook_delivery_due ON webhook_delivery(state, next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_webhook_delivery_created ON webhook_delivery(created_at);
CREATE INDEX IF NOT EXISTS idx_webhook_delivery_destination ON webhook_delivery(destination, created_at);
CREATE INDEX IF NOT EXISTS idx_webhook_delivery_task ON webhook_delivery(task_id);
