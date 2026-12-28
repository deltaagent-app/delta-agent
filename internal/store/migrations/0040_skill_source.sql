-- External skill sources.
--
-- A skill_source is one GitHub repository (optionally one ref and one folder
-- inside it) a project loaded skills from. Each imported skill points at its
-- source through skill.source_id and remembers the folder that held its
-- SKILL.md in skill.source_path, so "update" can pull the repository again
-- and refresh exactly those skills.
--
--   * owner and repo are compared case-insensitively, as GitHub does.
--   * ref is the branch, tag or commit the human asked for; empty means the
--     default branch. path narrows the scan to one folder; empty is the root.
--   * commit_sha is the commit the skills were last read from, and pulled_at
--     when that happened.
--
-- No hard foreign keys, like the other newer tables: the store removes a
-- project's sources with the project. Additive and safe on an existing
-- database; existing skills keep a NULL source.

CREATE TABLE IF NOT EXISTS skill_source (
  id          TEXT PRIMARY KEY,
  project_id  TEXT NOT NULL,
  owner       TEXT NOT NULL COLLATE NOCASE,
  repo        TEXT NOT NULL COLLATE NOCASE,
  ref         TEXT NOT NULL DEFAULT '',
  path        TEXT NOT NULL DEFAULT '',
  commit_sha  TEXT NOT NULL DEFAULT '',
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL,
  pulled_at   INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_skill_source_identity
  ON skill_source (project_id, owner, repo, ref, path);

ALTER TABLE skill ADD COLUMN source_id TEXT;
ALTER TABLE skill ADD COLUMN source_path TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_skill_source_id ON skill (source_id)
  WHERE source_id IS NOT NULL;
