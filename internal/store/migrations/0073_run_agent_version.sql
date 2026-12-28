-- The agent CLI's version on each run.
--
-- Additive, in-place upgrade: two columns that default to "not read".
--
--   * run.agent_version is the version the run's agent CLI reported when the
--     run started ("2.1.346", "0.177.3"): the binary on this machine, the
--     container image's, or what a runner announced for its own. Empty when
--     it was not read (a custom agent, a probe that failed, runs from before
--     this version).
--   * run.agent_compat is where that version fell in the range the Platform
--     build that started the run was tested with: 'ok', 'old' (older than
--     the oldest supported), 'new' (newer than the newest tested) or
--     'unknown'. It is written with the version and never recomputed, so an
--     old run keeps what its own build knew.

ALTER TABLE run ADD COLUMN agent_version TEXT NOT NULL DEFAULT '';
ALTER TABLE run ADD COLUMN agent_compat TEXT NOT NULL DEFAULT '';
