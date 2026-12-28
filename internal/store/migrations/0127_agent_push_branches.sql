-- An agent of Agent mode may push the branch of a task it started and open its
-- pull or merge request (push_task), without asking. A setting of its own beside
-- close_tasks and close_issues, off for every agent: only its owner switches it
-- on, and each person for the built-in one. On a shared agent it holds for the
-- owner alone.
ALTER TABLE thread_agent ADD COLUMN push_branches INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_builtin ADD COLUMN push_branches INTEGER NOT NULL DEFAULT 0;
