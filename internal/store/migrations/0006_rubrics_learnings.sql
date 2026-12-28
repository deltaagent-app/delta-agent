-- Phase 7: rubrics and learnings.
--
-- Rubrics are reusable definitions of done. A rubric carries an ordered list of
-- criteria (a JSON array of strings). A profile may name a default rubric, and a
-- task snapshots the criteria at creation time so editing the library cannot
-- rewrite the standard a finished turn was reviewed against.
--
-- rubric_check records the human sign-off per criterion. It is deliberately a
-- separate row per (task, position): the criteria snapshot stays immutable, and
-- the review state has its own timestamps. A missing row means "open".
--
-- learning is the inbox of memories and skills an agent proposed at the end of a
-- run. Rows are keyed by (task_id, fingerprint) so re-reading the same transcript
-- cannot duplicate a proposal. Accepting a proposal creates a library row through
-- the normal memory/skill path and records its id in accepted_id.
--
-- No hard foreign keys: rubrics, profiles, tasks and library rows are archived or
-- deleted independently, and history must stay readable.

CREATE TABLE IF NOT EXISTS rubric (
  id          TEXT PRIMARY KEY,
  project_id  TEXT,
  name        TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  criteria    TEXT NOT NULL DEFAULT '[]',
  archived    INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

ALTER TABLE agent_profile ADD COLUMN rubric_id TEXT;
ALTER TABLE task          ADD COLUMN rubric_id TEXT;
ALTER TABLE task          ADD COLUMN rubric    TEXT; -- JSON criteria snapshot

CREATE TABLE IF NOT EXISTS rubric_check (
  task_id    TEXT NOT NULL,
  position   INTEGER NOT NULL,
  state      TEXT NOT NULL DEFAULT 'open', -- open|pass
  note       TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (task_id, position)
);

CREATE TABLE IF NOT EXISTS learning (
  id          TEXT PRIMARY KEY,
  project_id  TEXT,
  task_id     TEXT NOT NULL,
  run_id      TEXT NOT NULL,
  profile_id  TEXT,
  kind        TEXT NOT NULL,             -- memory|skill
  title       TEXT NOT NULL DEFAULT '',
  summary     TEXT NOT NULL DEFAULT '',
  content     TEXT NOT NULL,
  category    TEXT NOT NULL DEFAULT '',
  importance  INTEGER NOT NULL DEFAULT 3,
  when_to_use TEXT NOT NULL DEFAULT '',
  tags        TEXT NOT NULL DEFAULT '',
  fingerprint TEXT NOT NULL,
  status      TEXT NOT NULL DEFAULT 'proposed', -- proposed|accepted|dismissed
  accepted_id TEXT,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL,
  UNIQUE (task_id, fingerprint)
);

CREATE INDEX IF NOT EXISTS idx_rubric_project       ON rubric(project_id, archived);
CREATE INDEX IF NOT EXISTS idx_rubric_check_task    ON rubric_check(task_id);
CREATE INDEX IF NOT EXISTS idx_learning_project     ON learning(project_id, status, created_at);
CREATE INDEX IF NOT EXISTS idx_learning_task        ON learning(task_id, status);
CREATE INDEX IF NOT EXISTS idx_task_rubric_id       ON task(rubric_id);
