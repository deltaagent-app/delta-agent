-- Task changes without a worktree, and pull requests for worktree branches.
--
-- run.base_tree is the git tree object that snapshots a shared checkout
-- (tracked edits and untracked, non-ignored files) before the task's first
-- agent starts. It is taken with a temporary index, so the real index and the
-- working tree are never touched, and it is carried to every later run of the
-- task. The Changes view diffs it against a fresh snapshot. NULL for worktree
-- runs, a directory that is not a git checkout, a snapshot that failed, and
-- every run that predates this migration.
--
-- run.pr_url is the pull request a human opened for the run's worktree branch
-- (POST /api/tasks/{id}/pr). It is carried with the worktree to later runs.

ALTER TABLE run ADD COLUMN base_tree TEXT;
ALTER TABLE run ADD COLUMN pr_url    TEXT;
