-- Bake-offs.
--
-- Additive, in-place upgrade. A bake-off sends one brief to two or three
-- contenders (different agent kinds, models, efforts or Claude accounts),
-- each in its own git worktree, so a human can compare their diffs, cost and
-- duration side by side and keep one.
--
--   * Every contender is an ordinary task row: its own runs, timeline,
--     conversation, checks and rubric. task.bake_off_id links it to the
--     bake-off and forces its worktree on whatever [git] worktrees says. Like
--     schedule_id it has no foreign key.
--   * bake_off keeps what the contenders share (title, brief, repository,
--     issue), task_ids (the contenders in creation order, JSON) so the
--     comparison keeps its columns after a contender is deleted, and the
--     human's decision: kept_task_id, kept_at and decision (JSON: merged,
--     branch, base branch and what was stopped and discarded). kept_task_id
--     is NULL until a human keeps one; nothing ever picks a winner.
--   * The bake-off row is deleted with its last contender (DELETE
--     /api/tasks/{id} or retention).

CREATE TABLE IF NOT EXISTS bake_off (
  id           TEXT PRIMARY KEY,
  project_id   TEXT,
  title        TEXT NOT NULL,
  prompt       TEXT NOT NULL,
  repo_path    TEXT NOT NULL,
  issue_id     TEXT,
  task_ids     TEXT NOT NULL,
  kept_task_id TEXT,
  kept_at      INTEGER,
  decision     TEXT,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_bake_off_project ON bake_off(project_id, created_at);

ALTER TABLE task ADD COLUMN bake_off_id TEXT;

CREATE INDEX IF NOT EXISTS idx_task_bake_off ON task(bake_off_id) WHERE bake_off_id IS NOT NULL;
