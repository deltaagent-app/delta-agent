-- An agent of Agent mode may mark a task it started done when it judges that
-- the task is done (close_task), without asking. Off for every agent: only its
-- owner switches it on, and each person for the built-in one. On a shared
-- agent it holds for the owner alone.
ALTER TABLE thread_agent ADD COLUMN close_tasks INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_builtin ADD COLUMN close_tasks INTEGER NOT NULL DEFAULT 0;
