-- Subtask handback.
--
-- A human can send a finished subtask's outcome (its final reply, artifacts,
-- changed files and rubric verdicts) to the delegating task's live agent with
-- POST /api/tasks/{parent}/handback. task.handed_back_at records the latest
-- such send on the subtask row, so the parent's Subtasks panel can show which
-- outcomes went back and a second send asks for confirmation. Every send is
-- also a subtask.handed_back event on both tasks' timelines. NULL means the
-- outcome was never sent; existing rows stay NULL.

ALTER TABLE task ADD COLUMN handed_back_at INTEGER;
