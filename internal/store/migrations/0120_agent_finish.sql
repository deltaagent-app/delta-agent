-- What an agent on Autopilot needs to finish a task by itself.
--
-- commit_id is the commit the folder of a check was on when it started, and
-- tree says how the folder was from start to end:
--
--   ''       not recorded: a check from before this migration, one on a runner
--            that does not report it, or a folder that could not be read;
--   'clean'  on that commit, with nothing uncommitted, at both moments;
--   'dirty'  with something uncommitted at one of them;
--   'moved'  on another commit at the end.
--
-- Only 'clean' says that the check was about the commit.
ALTER TABLE check_run ADD COLUMN commit_id TEXT NOT NULL DEFAULT '';
ALTER TABLE check_run ADD COLUMN tree TEXT NOT NULL DEFAULT '';

-- The branches of a project that no agent merges into, as a JSON array of
-- names in which * stands for any text.
ALTER TABLE project ADD COLUMN protected_branches TEXT NOT NULL DEFAULT '[]';
