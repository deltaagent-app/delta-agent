-- Record which task's agent created a task.
--
-- A run token may stop, retry or delete only the tasks its own task created
-- (through POST /api/tasks or a platform:subtask block). Rows created by the
-- human, a schedule or a trigger, and rows that predate this migration, keep
-- NULL and are outside every agent's reach. Additive and safe on an existing
-- database.

ALTER TABLE task ADD COLUMN created_by_task_id TEXT;
