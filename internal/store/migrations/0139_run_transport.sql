-- How Delta Agent drives a run's agent.
--
-- Additive, in-place upgrade. '' is the agent's terminal app, which every
-- earlier run used; 'app-server' the messages of `codex app-server`. A server
-- that restarts needs it to find the agent again.
ALTER TABLE run ADD COLUMN transport TEXT NOT NULL DEFAULT '';
