-- Phase 5: knowledge layer and schedule storage.
--
-- Additive, in-place upgrade from v3:
--   * named agent profiles with optional agent/repo/worktree defaults
--   * reusable skills and the profile <-> skill join table
--   * scoped memories (global/profile/repo) with importance and pins
--   * schedule rows (created now; the scheduler/fleet workstream owns the API)
--   * task profile/context/schedule references
--
-- There are no hard foreign keys on the new task columns: a profile, skill or
-- template can be archived or deleted without orphaning durable work history.
-- profile_skill is cleaned up by the store when a profile or skill is deleted.

ALTER TABLE task ADD COLUMN profile_id  TEXT;
ALTER TABLE task ADD COLUMN context     TEXT;
ALTER TABLE task ADD COLUMN schedule_id TEXT;

CREATE TABLE IF NOT EXISTS agent_profile (
  id           TEXT PRIMARY KEY,
  name         TEXT NOT NULL,
  role         TEXT NOT NULL DEFAULT '',
  instructions TEXT NOT NULL DEFAULT '',
  emoji        TEXT NOT NULL DEFAULT '',
  accent       TEXT NOT NULL DEFAULT '',
  agent_kind   TEXT,
  repo_path    TEXT,
  worktree     INTEGER NOT NULL DEFAULT 0,
  archived     INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS skill (
  id           TEXT PRIMARY KEY,
  name         TEXT NOT NULL,
  description  TEXT NOT NULL DEFAULT '',
  when_to_use  TEXT NOT NULL DEFAULT '',
  instructions TEXT NOT NULL DEFAULT '',
  tags         TEXT NOT NULL DEFAULT '',
  archived     INTEGER NOT NULL DEFAULT 0,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS profile_skill (
  profile_id TEXT NOT NULL,
  skill_id   TEXT NOT NULL,
  PRIMARY KEY (profile_id, skill_id)
);

CREATE TABLE IF NOT EXISTS memory (
  id          TEXT PRIMARY KEY,
  content     TEXT NOT NULL,
  category    TEXT NOT NULL DEFAULT 'project',
  importance  INTEGER NOT NULL DEFAULT 3,
  pinned      INTEGER NOT NULL DEFAULT 0,
  tags        TEXT NOT NULL DEFAULT '',
  when_to_use TEXT NOT NULL DEFAULT '',
  scope       TEXT NOT NULL DEFAULT 'global',
  profile_id  TEXT,
  repo_path   TEXT,
  source      TEXT NOT NULL DEFAULT 'user',
  archived    INTEGER NOT NULL DEFAULT 0,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS schedule (
  id               TEXT PRIMARY KEY,
  name             TEXT NOT NULL,
  prompt           TEXT NOT NULL,
  profile_id       TEXT,
  template_id      TEXT,
  repo_path        TEXT,
  agent_kind       TEXT,
  worktree         INTEGER NOT NULL DEFAULT 0,
  interval_minutes INTEGER NOT NULL,
  enabled          INTEGER NOT NULL DEFAULT 1,
  next_run_at      INTEGER,
  last_run_at      INTEGER,
  last_task_id     TEXT,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_task_profile_id     ON task(profile_id);
CREATE INDEX IF NOT EXISTS idx_schedule_enabled_next ON schedule(enabled, next_run_at);
CREATE INDEX IF NOT EXISTS idx_memory_scope        ON memory(scope, profile_id, repo_path, archived);
CREATE INDEX IF NOT EXISTS idx_profile_skill_skill ON profile_skill(skill_id);
