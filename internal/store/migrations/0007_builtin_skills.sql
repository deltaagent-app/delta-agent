-- Phase 8: built-in platform skills.
--
-- Every project ships with a small library of skills that explain how to use
-- Platform itself. They are ordinary skill rows with a stable builtin_key so
-- seeding is idempotent per project. builtin_key is nullable: user-created
-- skills keep NULL and never collide with the seeded set.
--
-- Seeding only inserts a missing key. It never overwrites an edited row and
-- never unarchives one: the operator may edit or hide a built-in skill, and
-- that decision survives a restart.

ALTER TABLE skill ADD COLUMN builtin_key TEXT;
ALTER TABLE skill ADD COLUMN builtin_version INTEGER NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX IF NOT EXISTS idx_skill_builtin_key
  ON skill(project_id, builtin_key)
  WHERE builtin_key IS NOT NULL;
