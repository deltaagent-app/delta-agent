-- Supporting files of skills loaded from GitHub.
--
-- A skill folder holds SKILL.md and often scripts or references beside it
-- (scripts/fill.py, reference.md). Import and update copy those files, within
-- a size cap, into skill_file at the pulled commit; a run that uses the skill
-- gets them written under .platform-artifacts/skill-files/<skill id>/.
--
--   * path is relative to the skill's folder, slash separated.
--   * executable keeps the checkout's executable bit.
--   * sha256 lets an update tell whether the set changed.
--
-- Rows go with their skill and with the project; additive and safe on an
-- existing database.

CREATE TABLE IF NOT EXISTS skill_file (
  skill_id    TEXT NOT NULL,
  path        TEXT NOT NULL,
  executable  INTEGER NOT NULL DEFAULT 0,
  size        INTEGER NOT NULL,
  sha256      TEXT NOT NULL,
  data        BLOB NOT NULL,
  PRIMARY KEY (skill_id, path)
);
