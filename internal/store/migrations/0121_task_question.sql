-- A task that only answers a question about the code of a project
-- (model.TaskQuestion as JSON): the question, what it read, and how it ended
-- or why it did not. NULL for every other task.
--
-- An agent of Agent mode is the only one that starts such a task, so nothing
-- that exists is one.
ALTER TABLE task ADD COLUMN question TEXT;

-- Its rows are few among all tasks: finds them without reading every task.
CREATE INDEX task_question ON task(status, updated_at) WHERE question IS NOT NULL;
