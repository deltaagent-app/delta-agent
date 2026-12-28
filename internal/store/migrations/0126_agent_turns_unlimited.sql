-- A person may lift the limit on the turns an agent begins by itself in a day.
-- It is a choice of its own beside turns_per_day, which keeps its number for
-- when they switch it off again, and 0 there still means none. Off for
-- everyone: nothing changes until somebody chooses it.
ALTER TABLE agent_limit ADD COLUMN turns_unlimited INTEGER NOT NULL DEFAULT 0 CHECK (turns_unlimited IN (0, 1));
