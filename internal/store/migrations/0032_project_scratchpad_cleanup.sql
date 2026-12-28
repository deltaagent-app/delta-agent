-- Per-project Claude scratchpad cleanup.
--
-- A human marking a task done, or retention removing a terminal task, removes
-- each Claude run's /tmp/claude-<uid>/<project>/<session> scratchpad only after
-- conservative liveness and project-reference checks. Projects that use a
-- scratchpad as an external render/output folder can opt out. Existing and new
-- projects default to enabled; false is an explicit opt-out.

ALTER TABLE project ADD COLUMN cleanup_claude_scratchpads INTEGER NOT NULL DEFAULT 1;
