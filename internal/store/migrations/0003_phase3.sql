-- Phase 3: workflow depth.
--
-- Every change is additive so an existing v2 database upgrades in place:
--   * task parent/dependency links plus the queue and worktree intent flags
--   * the git worktree recorded on a run
--   * reusable task templates
--   * FTS5 search over task titles/prompts and message content
--
-- The FTS tables store their own content (regular FTS5 tables, not contentless
-- ones). The rows are maintained explicitly by the store on create/update, and
-- the INSERT ... SELECT statements below backfill databases created before this
-- migration.

ALTER TABLE task ADD COLUMN parent_id  TEXT;
ALTER TABLE task ADD COLUMN depends_on TEXT;
ALTER TABLE task ADD COLUMN auto_start INTEGER NOT NULL DEFAULT 0;
ALTER TABLE task ADD COLUMN worktree   INTEGER NOT NULL DEFAULT 0;

ALTER TABLE run ADD COLUMN worktree_path TEXT;
ALTER TABLE run ADD COLUMN branch        TEXT;
ALTER TABLE run ADD COLUMN base_commit   TEXT;
ALTER TABLE run ADD COLUMN base_branch   TEXT;

CREATE TABLE IF NOT EXISTS template (
  id         TEXT PRIMARY KEY,
  name       TEXT NOT NULL,
  prompt     TEXT NOT NULL,
  repo_path  TEXT,
  agent_kind TEXT,
  worktree   INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_task_parent_id  ON task(parent_id);
CREATE INDEX IF NOT EXISTS idx_task_depends_on ON task(depends_on);
CREATE INDEX IF NOT EXISTS idx_run_branch      ON run(branch);

CREATE VIRTUAL TABLE task_fts USING fts5(id UNINDEXED, title, prompt);
CREATE VIRTUAL TABLE message_fts USING fts5(id UNINDEXED, run_id UNINDEXED, content);

INSERT INTO task_fts(id, title, prompt) SELECT id, title, prompt FROM task;
INSERT INTO message_fts(id, run_id, content) SELECT id, run_id, content FROM message;
