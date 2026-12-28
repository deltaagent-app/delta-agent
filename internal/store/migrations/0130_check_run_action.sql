-- The action of an Agent thread that asked for a check execution, so that the
-- thread hears when its checks are finished (agent_follow_up, event
-- checks:<action>). Empty for a settled turn's checks and for a person's.
ALTER TABLE check_run ADD COLUMN action_id TEXT NOT NULL DEFAULT '';
CREATE INDEX check_run_action ON check_run(action_id) WHERE action_id <> '';
