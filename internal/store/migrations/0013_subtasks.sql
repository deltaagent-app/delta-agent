-- Subtasks.
--
-- An agent can hand part of its task to another agent of the project with a
-- platform:subtask block. The child task links to the delegating task through
-- the existing parent_id column; subtask_key is the block's key and tells a
-- subtask apart from a human follow-up (which leaves it NULL). The unique index
-- makes delegation idempotent: re-reading the same reply cannot start the same
-- subtask twice.

ALTER TABLE task ADD COLUMN subtask_key TEXT;

CREATE UNIQUE INDEX IF NOT EXISTS idx_task_subtask_key
  ON task(parent_id, subtask_key) WHERE subtask_key IS NOT NULL;
