-- An agent of Agent mode may close an issue when it judges that the issue is
-- done (close_issue), without asking. A setting of its own beside close_tasks,
-- off for every agent, also where close_tasks is on: only its owner switches it
-- on, and each person for the built-in one. On a shared agent it holds for the
-- owner alone.
ALTER TABLE thread_agent ADD COLUMN close_issues INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_builtin ADD COLUMN close_issues INTEGER NOT NULL DEFAULT 0;
