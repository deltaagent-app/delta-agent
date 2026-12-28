-- Who accepted or rejected the card of an action of Agent mode, and when. NULL
-- while it waits and for one that needed nobody. A sensitive action is carried
-- out only with decided_at set.
ALTER TABLE agent_action ADD COLUMN decided_at INTEGER;
ALTER TABLE agent_action ADD COLUMN decided_by TEXT NOT NULL DEFAULT '';
ALTER TABLE agent_action ADD COLUMN decided_name TEXT NOT NULL DEFAULT '';
