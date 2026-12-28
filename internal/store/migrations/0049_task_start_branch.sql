-- A task started from the Branches page continues an existing branch or
-- worktree instead of branching a new one. start_branch names the branch
-- ('' for a worktree on a detached HEAD); start_worktree is the existing
-- checkout's path when there is one. Both stay '' on every other task.
ALTER TABLE task ADD COLUMN start_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE task ADD COLUMN start_worktree TEXT NOT NULL DEFAULT '';
