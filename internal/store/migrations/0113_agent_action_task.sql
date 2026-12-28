-- Agents of Agent mode start and steer tasks.
--
-- task_id is the task an action starts or is about, '' for the others. It is
-- the only link between a private thread and a task, and it is kept here, on
-- the thread's side: a task never says which thread started it. No foreign
-- key on purpose, as for target_id: the task may be deleted in Work.
ALTER TABLE agent_action ADD COLUMN task_id TEXT NOT NULL DEFAULT '';
CREATE INDEX agent_action_task ON agent_action(task_id) WHERE task_id <> '';

-- How many tasks an agent on the level manage may have open for a person
-- before its next start waits for them; 0 is every start. The owner sets it
-- for their agent and each person for the built-in one. On a shared agent it
-- is each member's own, like the level: NULL is the default, not the owner's.
ALTER TABLE thread_agent ADD COLUMN tasks_before_asking INTEGER NOT NULL DEFAULT 3
    CHECK (tasks_before_asking BETWEEN 0 AND 50);
ALTER TABLE agent_builtin ADD COLUMN tasks_before_asking INTEGER NOT NULL DEFAULT 3
    CHECK (tasks_before_asking BETWEEN 0 AND 50);
ALTER TABLE thread_agent_choice ADD COLUMN tasks_before_asking INTEGER
    CHECK (tasks_before_asking BETWEEN 0 AND 50);
