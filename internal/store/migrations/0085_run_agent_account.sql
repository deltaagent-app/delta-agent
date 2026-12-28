-- The agent account each run used: "default" or a Claude account id for
-- Claude, empty for the other agent kinds. Older Claude runs have an empty
-- value and count as the default account when task usage is grouped by
-- subscription.
ALTER TABLE run ADD COLUMN agent_account TEXT NOT NULL DEFAULT '';
